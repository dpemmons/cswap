package usage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// rawRow reads slot num's raw usage.json row, so a test can pin the persisted
// key itself rather than what Entries makes of it.
func rawRow(t *testing.T, dir, num string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "usage.json"))
	if err != nil {
		t.Fatal(err)
	}
	var top struct {
		Accounts map[string]map[string]any `json:"accounts"`
	}
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	return top.Accounts[num]
}

// forcedWins reports whether a forced reserve of slot 1 wins over a usage.json
// row written as body, at now.
func forcedWins(t *testing.T, row string, now float64) bool {
	t.Helper()
	ids := map[string]Identity{"1": {Email: "a@x.com"}}
	dir := t.TempDir()
	writeUsageFile(t, dir, `{"schemaVersion":2,"accounts":{"1":{"email":"a@x.com","organizationUuid":"",`+row+`}}}`)
	won, err := NewStore(dir, fakeAt(now)).ReserveForced([]string{"1"}, ids)
	if err != nil {
		t.Fatal(err)
	}
	return len(won) == 1
}

// U1: a 429 with a Retry-After keeps the server's window as retryAfterUntil
// (capped at RetryAfterFloorCapS), beside an unchanged backoffUntil (DESIGN
// A31).
func TestRecordKeepsServerRetryWindow(t *testing.T) {
	ids := map[string]Identity{"1": {Email: "a@x.com"}}
	cases := []struct {
		name        string
		ra          float64
		wantUntil   float64
		wantBackoff float64
	}{
		{"within the cap", 180, 1180, 1000 + 180},
		{"capped at 900s", 5000, 1900, 1000 + 900},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := storeAt(t, 1000)
			if err := s.Record(map[string]FetchRecord{"1": {Error: "http-429", RetryAfterS: fp(tc.ra)}}, ids); err != nil {
				t.Fatal(err)
			}
			row := rawRow(t, dir, "1")
			if got := numPtr(row["retryAfterUntil"]); got == nil || *got != tc.wantUntil {
				t.Errorf("retryAfterUntil = %v, want %v", row["retryAfterUntil"], tc.wantUntil)
			}
			if got := numPtr(row["backoffUntil"]); got == nil || *got != tc.wantBackoff {
				t.Errorf("backoffUntil = %v, want %v (failureBackoffS unchanged)", row["backoffUntil"], tc.wantBackoff)
			}
		})
	}
}

// U2: every other Record outcome drops the window: a success, a non-429 even
// with a Retry-After, a 429 without one, and Retry-After 0 (DESIGN A31).
func TestRecordDropsServerRetryWindow(t *testing.T) {
	ids := map[string]Identity{"1": {Email: "a@x.com"}}
	cases := []struct {
		name string
		rec  FetchRecord
	}{
		{"success", FetchRecord{Usage: map[string]any{}}},
		{"http-500 with RA 60", FetchRecord{Error: "http-500", RetryAfterS: fp(60)}},
		{"429 without RA", FetchRecord{Error: "http-429"}},
		{"429 RA 0", FetchRecord{Error: "http-429", RetryAfterS: fp(0)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, dir := storeAt(t, 1000)
			if err := NewStore(dir, fakeAt(1000)).Record(map[string]FetchRecord{"1": {Error: "http-429", RetryAfterS: fp(300)}}, ids); err != nil {
				t.Fatal(err)
			}
			if _, ok := rawRow(t, dir, "1")["retryAfterUntil"]; !ok {
				t.Fatal("precondition: the first 429 must leave a window")
			}
			if err := NewStore(dir, fakeAt(1010)).Record(map[string]FetchRecord{"1": tc.rec}, ids); err != nil {
				t.Fatal(err)
			}
			if v, ok := rawRow(t, dir, "1")["retryAfterUntil"]; ok {
				t.Errorf("retryAfterUntil = %v after %s, want the key gone", v, tc.name)
			}
		})
	}
}

// U3: a forced reserve waits out the server's window and nothing more: inside
// it the slot is refused; past it, though still inside cswap's own longer
// backoff, it is won; at the window's end exactly it is won (DESIGN A31).
func TestReserveForcedHonorsServerRetryWindow(t *testing.T) {
	cases := []struct {
		name  string
		until int
		want  bool
	}{
		{"inside", 1120, false},
		{"past the server window but inside cswap's backoff", 999, true},
		{"boundary", 1000, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := `"fetchedAt":500,"lastError":"http-429","consecutiveFailures":4,"backoffUntil":1600,"retryAfterUntil":` + itoa(tc.until)
			if got := forcedWins(t, row, 1000); got != tc.want {
				t.Errorf("forced reserve won=%v, want %v", got, tc.want)
			}
		})
	}
}

// U4: a window whose latest recorded outcome is not a 429 is inert — what a
// claude-swap (Python) success or other failure leaves behind, since it sets
// lastError but never clears retryAfterUntil (DESIGN A31).
func TestReserveForcedIgnoresAWindowWithoutA429(t *testing.T) {
	for name, lastError := range map[string]string{"lastError null": `null`, "http-500": `"http-500"`} {
		t.Run(name, func(t *testing.T) {
			row := `"fetchedAt":500,"lastError":` + lastError + `,"backoffUntil":1600,"retryAfterUntil":1120`
			if !forcedWins(t, row, 1000) {
				t.Error("a window left beside a non-429 outcome refused the forced reserve")
			}
		})
	}
}

// U5: a replaced credential is a new token with its own request budget, so
// ClearDeadToken drops the window. Asserted on the raw row: the lastError
// guard already makes a cleared row's window inert, so only the file shows
// the deletion (DESIGN A31, redundant by design).
func TestClearDeadTokenDropsServerRetryWindow(t *testing.T) {
	ids := map[string]Identity{"1": {Email: "a@x.com"}}
	s, dir := storeAt(t, 1000)
	if err := s.Record(map[string]FetchRecord{"1": {Error: "http-429", RetryAfterS: fp(300)}}, ids); err != nil {
		t.Fatal(err)
	}
	if _, ok := rawRow(t, dir, "1")["retryAfterUntil"]; !ok {
		t.Fatal("precondition: the 429 must leave a window")
	}
	if err := s.ClearDeadToken([]string{"1"}, ids); err != nil {
		t.Fatal(err)
	}
	if v, ok := rawRow(t, dir, "1")["retryAfterUntil"]; ok {
		t.Errorf("retryAfterUntil = %v after ClearDeadToken, want the key gone", v)
	}
}

// U7: a window more than RetryAfterFloorCapS ahead cannot have been written by
// Record at this clock (a clock stepped back, a corrupt file): it is inert and
// the slot forcible. Exactly the cap ahead is still honoured (DESIGN A31).
func TestReserveForcedIgnoresAnImplausibleWindow(t *testing.T) {
	cases := []struct {
		until int
		want  bool
	}{
		{1901, true},
		{1900, false},
	}
	for _, tc := range cases {
		row := `"fetchedAt":500,"lastError":"http-429","backoffUntil":1600,"retryAfterUntil":` + itoa(tc.until)
		if got := forcedWins(t, row, 1000); got != tc.want {
			t.Errorf("retryAfterUntil=%d: forced reserve won=%v, want %v", tc.until, got, tc.want)
		}
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
