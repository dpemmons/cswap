// Tests for the rate-limited usage surfaces (DESIGN A31): the derived state
// (rateLimitOf), the one wording (Head / EstimateText / RetryIn / Note), the
// human list and status lines, the optional usageRateLimited JSON key, the
// snapshot field the TUI renders, and the forced collection that waits out the
// server's Retry-After window.
package reporting

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/clock"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// rlReadAt is the epoch the pure-entry readings below were taken at.
const rlReadAt = 1_000_000.0

// rlEntry is a 429 entry over a weekly-only reading of sevenD%, ageS old, with
// this machine's most recent 7d burn (rate %/h) a minute before the reading.
func rlEntry(sevenD, ageS, rate float64) usage.UsageEntry {
	fetched := rlReadAt
	return usage.UsageEntry{
		LastGood:            map[string]any{"seven_day": map[string]any{"pct": sevenD}},
		AgeS:                &ageS,
		FetchedAt:           &fetched,
		LastError:           "http-429",
		ConsecutiveFailures: 5,
		Burns:               []usage.BurnRecord{{At: rlReadAt - 60, Acct: "9", Label: "7d", Rate: rate}},
	}
}

var rlBurn = usage.BurnOpts{Percentile: 90, HistoryS: 4 * 3600}

// P1: the state is nil unless the latest recorded fetch was a 429; the active
// account is BySessions and carries the engine's projection, an inactive one
// neither, whatever the machine's rate (DESIGN A31).
func TestRateLimitOf(t *testing.T) {
	e := rlEntry(40, 2*3600, 10)

	active := rateLimitOf(e, true, nil, rlBurn)
	if active == nil || !active.BySessions || active.Estimate == nil || math.Abs(*active.Estimate-60) > 1e-9 {
		t.Errorf("active = %+v, want BySessions and Estimate 60", active)
	}

	inactive := rateLimitOf(e, false, nil, rlBurn)
	if inactive == nil || inactive.BySessions || inactive.Estimate != nil {
		t.Errorf("inactive = %+v, want neither BySessions nor an Estimate", inactive)
	}

	fiveHour := e
	fiveHour.LastGood = map[string]any{"seven_day": map[string]any{"pct": 40.0}, "five_hour": map[string]any{"pct": 20.0}}
	if rl := rateLimitOf(fiveHour, true, nil, rlBurn); rl == nil || rl.Estimate != nil {
		t.Errorf("active with a 5h window = %+v, want rate-limited with no Estimate", rl)
	}

	if rl := rateLimitOf(usage.WithSentinel(e, "token expired"), true, nil, rlBurn); rl != nil {
		t.Errorf("sentinel = %+v, want nil", rl)
	}
	other := e
	other.LastError = "http-500"
	if rl := rateLimitOf(other, true, nil, rlBurn); rl != nil {
		t.Errorf("http-500 = %+v, want nil", rl)
	}
}

// P2: the wording table of DESIGN A31, verbatim, and the clause helpers.
func TestRateLimitNoteWording(t *testing.T) {
	est := 62.0
	cases := []struct {
		name    string
		rl      RateLimit
		left    float64
		waiting bool
		short   bool
		want    string
	}{
		{"active, projection, window ahead", RateLimit{BySessions: true, Estimate: &est}, 170, true, false,
			"rate-limited by your running sessions · estimated ~62% · retry in 3m"},
		{"active, no projection, window ahead", RateLimit{BySessions: true}, 170, true, false,
			"rate-limited by your running sessions · retry in 3m"},
		{"active, projection, window elapsed", RateLimit{BySessions: true, Estimate: &est}, 0, false, false,
			"rate-limited by your running sessions · estimated ~62%"},
		{"active, no projection, window elapsed", RateLimit{BySessions: true}, 0, false, false,
			"rate-limited by your running sessions"},
		{"inactive, window ahead", RateLimit{}, 170, true, false,
			"rate-limited by the usage endpoint · retry in 3m"},
		{"inactive, window elapsed", RateLimit{}, 0, false, false,
			"rate-limited by the usage endpoint"},
		{"short form", RateLimit{BySessions: true, Estimate: &est}, 170, true, true,
			"rate-limited · estimated ~62% · retry in 3m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rl.Note(tc.left, tc.waiting, tc.short); got != tc.want {
				t.Errorf("Note = %q, want %q", got, tc.want)
			}
		})
	}
	for in, want := range map[float64]string{179: "retry in 3m", 181: "retry in 4m", 20: "retry in 1m", 120: "retry in 2m"} {
		if got := RetryIn(in); got != want {
			t.Errorf("RetryIn(%v) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[float64]string{130: "estimated ~100%", 61.6: "estimated ~62%", -3: "estimated ~0%"} {
		if got := EstimateText(in); got != want {
			t.Errorf("EstimateText(%v) = %q, want %q", in, got, want)
		}
	}
}

// P3: a rate-limited row prints the note first, then its last reading as the
// tree; with no reading the note stands alone, never "usage unavailable
// (http-429)" (DESIGN A31).
func TestAccountUsageLines_RateLimitedNoteThenBars(t *testing.T) {
	e := rlEntry(41, 2*3600, 10)
	until := rlReadAt + 2*3600 + 170
	e.RetryAfterUntil = &until
	now := rlReadAt + 2*3600
	est := 62.0
	rl := &RateLimit{BySessions: true, Estimate: &est}

	got := accountUsageLines(e, rl, now, noteSlot{})
	if len(got) != 2 {
		t.Fatalf("lines = %q, want the note and one bar line", got)
	}
	if got[0] != "rate-limited by your running sessions · estimated ~62% · retry in 3m" {
		t.Errorf("note = %q", got[0])
	}
	if !strings.HasPrefix(got[1], "└ 7d:  41%") || !strings.Contains(got[1], " ago") {
		t.Errorf("bar line = %q, want the 7d reading with its age note", got[1])
	}

	bare := usage.UsageEntry{LastError: "http-429", RetryAfterUntil: &until}
	got = accountUsageLines(bare, &RateLimit{}, now, noteSlot{})
	if len(got) != 1 || got[0] != "rate-limited by the usage endpoint · retry in 3m" {
		t.Errorf("no reading: lines = %q, want the note alone", got)
	}
	if strings.Contains(strings.Join(got, "\n"), "usage unavailable") {
		t.Errorf("a rate-limited row read as unavailable: %q", got)
	}
}

// seedRateLimitStore builds a three-slot roster at fixedNow — alice (1) the
// live, active account, bob (2) and carol (3) inactive — with no oauth client
// (nothing is fetched), and writes usage.json with rows plus a burn log whose
// one 7d record (10%/h) sits a minute before ratedReadAt.
func seedRateLimitStore(t *testing.T, rows map[string]any, ratedReadAt float64) *store.Store {
	t.Helper()
	s := newStore(t, testutil.FixedClock(t, fixedNow), nil)
	writeSequenceRaw(t, s, `{
  "activeAccountNumber": 1, "lastUpdated": "x", "sequence": [1, 2, 3],
  "accounts": {
    "1": {"email": "alice@example.com", "organizationUuid": "", "organizationName": ""},
    "2": {"email": "bob@example.com", "organizationUuid": "", "organizationName": ""},
    "3": {"email": "carol@example.com", "organizationUuid": "", "organizationName": ""}
  }
}`)
	writeLiveConfig(t, s, "alice@example.com", "")
	writeActiveCreds(t, s, oauthCreds("at1", "rt1", 0))
	writeBackup(t, s, "1", "alice@example.com", oauthCreds("at1b", "rt1b", 0), `{"oauthAccount":{"emailAddress":"alice@example.com"}}`)
	writeBackup(t, s, "2", "bob@example.com", oauthCreds("at2", "rt2", 0), `{"oauthAccount":{"emailAddress":"bob@example.com"}}`)
	writeBackup(t, s, "3", "carol@example.com", oauthCreds("at3", "rt3", 0), `{"oauthAccount":{"emailAddress":"carol@example.com"}}`)
	cacheDir := filepath.Join(s.BackupDir(), "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"accounts":      rows,
		"burnLog":       []any{map[string]any{"at": ratedReadAt - 60, "acct": "9", "label": "7d", "tier": "", "rate": 10.0}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "usage.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// row429 is a stored 429 row over a weekly-only sevenD% reading fetched ageS
// before now; retryIn > 0 adds the server window that far ahead.
func row429(email string, now, ageS, sevenD, retryIn float64) map[string]any {
	r := map[string]any{
		"email": email, "organizationUuid": "",
		"lastGood":            map[string]any{"seven_day": map[string]any{"pct": sevenD}},
		"fetchedAt":           now - ageS,
		"lastError":           "http-429",
		"consecutiveFailures": 5,
		"backoffUntil":        now + 600,
		"last429At":           now - 10,
	}
	if retryIn > 0 {
		r["retryAfterUntil"] = now + retryIn
	}
	return r
}

// fixedNowS is fixedNow in epoch seconds.
func fixedNowS(t *testing.T) float64 {
	t.Helper()
	return clock.Seconds(testutil.FixedClock(t, fixedNow))
}

// P4: the human list words the active 429 row "by your running sessions" with
// the engine's estimate and the server window, an inactive one "by the usage
// endpoint" (DESIGN A31).
func TestRenderAccounts_RateLimitedRows(t *testing.T) {
	now := fixedNowS(t)
	s := seedRateLimitStore(t, map[string]any{
		"1": row429("alice@example.com", now, 2*3600, 40, 170),
		"2": row429("bob@example.com", now, 2*3600, 30, 0),
	}, now-2*3600)
	infos := BuildAccountsInfo(s)
	var buf bytes.Buffer
	renderAccounts(&buf, s, infos, CollectUsageEntries(s, infos, map[string]bool{}), false)
	out := buf.String()
	if !strings.Contains(out, "     rate-limited by your running sessions · estimated ~60% · retry in 3m\n") {
		t.Errorf("alice's row lacks the active rate-limit note:\n%s", out)
	}
	if !strings.Contains(out, "     rate-limited by the usage endpoint\n") {
		t.Errorf("bob's row lacks the inactive rate-limit note:\n%s", out)
	}
	if strings.Contains(out, "usage unavailable (http-429)") {
		t.Errorf("a 429 row still reads as unavailable:\n%s", out)
	}
	if !strings.Contains(out, "     └ 7d:  40%") {
		t.Errorf("alice's last reading is missing under the note:\n%s", out)
	}
}

// P5: the status view prints the active account's rate-limit note.
func TestRenderStatus_RateLimited(t *testing.T) {
	now := fixedNowS(t)
	s := seedRateLimitStore(t, map[string]any{"1": row429("alice@example.com", now, 2*3600, 40, 170)}, now-2*3600)
	var buf bytes.Buffer
	renderStatus(&buf, s)
	if out := buf.String(); !strings.Contains(out, "  rate-limited by your running sessions · estimated ~60% · retry in 3m\n") {
		t.Errorf("status lacks the rate-limit note:\n%s", out)
	}
}

// P6: list --json carries usageRateLimited on a 429 row whatever usageStatus
// says (ok inside trust, unavailable past it), and leaves usageStatus as it
// was; a non-429 row has no such key (DESIGN A31).
func TestBuildListPayload_RateLimitedKeys(t *testing.T) {
	now := fixedNowS(t)
	s := seedRateLimitStore(t, map[string]any{
		"1": row429("alice@example.com", now, 400, 40, 170), // inside trust (failures extend it)
		"2": row429("bob@example.com", now, 2*3600, 30, 0),  // past trust
		"3": map[string]any{"email": "carol@example.com", "organizationUuid": "",
			"lastGood": map[string]any{"seven_day": map[string]any{"pct": 20.0}}, "fetchedAt": now - 400,
			"lastError": "http-500", "consecutiveFailures": 1, "backoffUntil": now + 30},
	}, now-400)
	infos := BuildAccountsInfo(s)
	payload := buildListPayload(s, infos, CollectUsageEntries(s, infos, map[string]bool{}))
	rows := payload["accounts"].([]any)
	want := []struct {
		status  string
		limited bool
	}{{"ok", true}, {"unavailable", true}, {"ok", false}}
	for i, w := range want {
		row := rows[i].(map[string]any)
		if row["usageStatus"] != w.status {
			t.Errorf("row %d usageStatus = %v, want %s", i+1, row["usageStatus"], w.status)
		}
		v, present := row["usageRateLimited"]
		if present != w.limited || (present && v != true) {
			t.Errorf("row %d usageRateLimited = %#v (present %v), want present=%v", i+1, v, present, w.limited)
		}
		for _, k := range []string{"usageRetryAt", "rateLimited"} {
			if _, ok := row[k]; ok {
				t.Errorf("row %d has unexpected key %q", i+1, k)
			}
		}
	}
}

// P7: status --json carries the same key on the active object.
func TestBuildStatusPayload_RateLimitedKeys(t *testing.T) {
	now := fixedNowS(t)
	s := seedRateLimitStore(t, map[string]any{"1": row429("alice@example.com", now, 400, 40, 170)}, now-400)
	active := buildStatusPayload(s)["active"].(map[string]any)
	if active["usageRateLimited"] != true {
		t.Errorf("status active usageRateLimited = %#v, want true", active["usageRateLimited"])
	}
	if active["usageStatus"] != "ok" {
		t.Errorf("status active usageStatus = %v, want ok", active["usageStatus"])
	}
}

// P8: the snapshot carries the derived state the TUI renders — the estimate on
// the active row only — and the server window through RetryWait.
func TestSnapshotCarriesRateLimit(t *testing.T) {
	now := fixedNowS(t)
	s := seedRateLimitStore(t, map[string]any{
		"1": row429("alice@example.com", now, 2*3600, 40, 170),
		"2": row429("bob@example.com", now, 2*3600, 30, 0),
	}, now-2*3600)
	snap := Snapshot(s, map[string]bool{})
	byNum := map[string]AccountSnapshot{}
	for _, a := range snap.Accounts {
		byNum[a.Number] = a
	}
	alice, bob, carol := byNum["1"], byNum["2"], byNum["3"]
	if alice.RateLimit == nil || !alice.RateLimit.BySessions || alice.RateLimit.Estimate == nil ||
		math.Abs(*alice.RateLimit.Estimate-60) > 1e-9 {
		t.Errorf("alice RateLimit = %+v, want BySessions with Estimate 60", alice.RateLimit)
	}
	if left, ok := alice.RetryWait(now); !ok || left != 170 {
		t.Errorf("alice RetryWait = %v, %v; want 170, true", left, ok)
	}
	if bob.RateLimit == nil || bob.RateLimit.BySessions || bob.RateLimit.Estimate != nil {
		t.Errorf("bob RateLimit = %+v, want inactive with no Estimate", bob.RateLimit)
	}
	if _, ok := bob.RetryWait(now); ok {
		t.Error("bob has no server window but RetryWait reports one")
	}
	if carol.RateLimit != nil {
		t.Errorf("carol (no row) RateLimit = %+v, want nil", carol.RateLimit)
	}
}

// P9: a forced collection does not fetch a slot inside the server's
// Retry-After window, and does fetch a 429 slot with no window though cswap's
// own backoff still runs (DESIGN A31).
func TestCollect_ForcedSkipsServerRetryWindow(t *testing.T) {
	clk := testutil.FixedClock(t, fixedNow)
	now := clock.Seconds(clk)
	calls := 0
	s := newStore(t, clk, recordingUsage(&calls, map[string]any{"seven_day": map[string]any{"utilization": 12.0}}))
	writeUsageRows(t, s, map[string]any{
		"1": row429("a@example.com", now, 400, 40, 120),
		"2": row429("b@example.com", now, 400, 40, 0),
	})
	infos := []AccountInfo{
		{Number: 1, Email: "a@example.com", Creds: oauthCreds("at-a", "rt-a", 0)},
		{Number: 2, Email: "b@example.com", Creds: oauthCreds("at-b", "rt-b", 0)},
	}
	entries := collectUsageEntries(s, infos, map[string]bool{}, map[string]bool{"1": true, "2": true})
	if calls != 1 {
		t.Fatalf("forced pass made %d fetches, want 1 (account 2 only)", calls)
	}
	if entries["1"].LastError != "http-429" {
		t.Errorf("account 1 LastError = %q, want its stored http-429 (not fetched)", entries["1"].LastError)
	}
	if entries["2"].LastError != "" || sevenDayPct(t, entries["2"].DecisionValue()) != 12.0 {
		t.Errorf("account 2 was not refreshed: %+v", entries["2"])
	}
}
