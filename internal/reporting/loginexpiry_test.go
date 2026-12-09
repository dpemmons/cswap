// Tests for the login hard-expiry surfaces in reporting (DESIGN A30): the warn
// window's resolution (LoginWarnDays / ParseLoginWarnDays), the one marker rule
// (AccountSnapshot.LoginExpiryMarker), the optional loginExpiresAt key on
// list --json rows and the status --json active object, the human list marker
// and --token-status clause, the status view's dim line, and the snapshot field
// — each read from the credential the row already holds (the live login for the
// active row, the backup otherwise).
package reporting

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

// loginCreds is an OAuth credential whose claudeAiOauth carries a known
// refreshTokenExpiresAt (epoch milliseconds) — the login's hard expiry.
func loginCreds(accessToken, refreshToken string, loginExp time.Time) string {
	b, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken":           accessToken,
		"refreshToken":          refreshToken,
		"refreshTokenExpiresAt": loginExp.UnixMilli(),
	}})
	return string(b)
}

// mustNow is fixedNow as a time.Time.
func mustNow(t *testing.T) time.Time {
	t.Helper()
	now, err := time.Parse(time.RFC3339, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	return now
}

// seedLoginExpiryStore builds a three-slot roster at fixedNow: alice (1) is the
// live, active account; bob (2) is inactive and expires in 3 days; carol (3) is
// inactive with no refreshTokenExpiresAt at all. aliceLive is the live login's
// credential, aliceBackup her slot backup's — they differ on purpose, so a test
// can tell which one the active row read.
func seedLoginExpiryStore(t *testing.T, aliceLive, aliceBackup, bob string) *store.Store {
	t.Helper()
	s := newStore(t, testutil.FixedClock(t, fixedNow), nil) // no client: nothing is fetched
	testutil.Unsetenv(t, LoginWarnDaysEnv)
	writeSequenceRaw(t, s, `{
  "activeAccountNumber": 1, "lastUpdated": "x", "sequence": [1, 2, 3],
  "accounts": {
    "1": {"email": "alice@example.com", "organizationUuid": "", "organizationName": ""},
    "2": {"email": "bob@example.com", "organizationUuid": "", "organizationName": ""},
    "3": {"email": "carol@example.com", "organizationUuid": "", "organizationName": ""}
  }
}`)
	writeLiveConfig(t, s, "alice@example.com", "")
	writeActiveCreds(t, s, aliceLive)
	writeBackup(t, s, "1", "alice@example.com", aliceBackup, `{"oauthAccount":{"emailAddress":"alice@example.com"}}`)
	writeBackup(t, s, "2", "bob@example.com", bob, `{"oauthAccount":{"emailAddress":"bob@example.com"}}`)
	writeBackup(t, s, "3", "carol@example.com", oauthCreds("at3", "rt3", 0), `{"oauthAccount":{"emailAddress":"carol@example.com"}}`)
	return s
}

// TestLoginWarnDays pins the env resolution: unset or invalid falls back to 7;
// 0–90 is honoured; out of range falls back rather than clamping.
func TestLoginWarnDays(t *testing.T) {
	testutil.Unsetenv(t, LoginWarnDaysEnv)
	if got := LoginWarnDays(); got != 7 {
		t.Errorf("LoginWarnDays unset = %d, want 7", got)
	}
	cases := []struct {
		env  string
		want int
	}{
		{"14", 14},
		{" 3 ", 3},
		{"0", 0},
		{"90", 90},
		{"91", 7},
		{"-1", 7},
		{"", 7},
		{"7d", 7},
		{"abc", 7},
	}
	for _, tc := range cases {
		testutil.Setenv(t, LoginWarnDaysEnv, tc.env)
		if got := LoginWarnDays(); got != tc.want {
			t.Errorf("LoginWarnDays with %s=%q = %d, want %d", LoginWarnDaysEnv, tc.env, got, tc.want)
		}
	}
}

// TestParseLoginWarnDays pins the shared 0–90 range rule a --warn-days flag
// validates with.
func TestParseLoginWarnDays(t *testing.T) {
	for _, ok := range []string{"0", "7", "90"} {
		if _, err := ParseLoginWarnDays(ok); err != nil {
			t.Errorf("ParseLoginWarnDays(%q) = %v, want ok", ok, err)
		}
	}
	for _, bad := range []string{"-1", "91", "x", "", "1.5"} {
		if _, err := ParseLoginWarnDays(bad); err == nil {
			t.Errorf("ParseLoginWarnDays(%q) succeeded, want an error", bad)
		}
	}
}

// TestLoginExpiryMarker pins the marker's wording in both tenses, the warn
// window's edge, warnDays 0 turning the warning (not the expired marker) off,
// the 2-minute slack, and unknown → no marker.
func TestLoginExpiryMarker(t *testing.T) {
	now := mustNow(t)
	at := func(d time.Duration) *time.Time { e := now.Add(d); return &e }
	day := 24 * time.Hour

	cases := []struct {
		name     string
		exp      *time.Time
		warnDays int
		want     string
	}{
		{"unknown", nil, 7, ""},
		{"outside the window", at(8 * day), 7, ""},
		{"at the window edge", at(7 * day), 7, "login expires in 7d"},
		{"inside the window", at(4*day + 12*time.Hour), 7, "login expires in 4d"},
		{"hours away", at(5*time.Hour + 30*time.Minute), 7, "login expires in 5h"},
		{"window off hides expiring", at(time.Hour), 0, ""},
		{"inside the slack still expiring", at(-time.Minute), 7, "login expires in <1m"},
		{"past the slack is expired", at(-loginSlackForTest), 7, "login expired 2m ago"},
		{"expired days ago", at(-2*day - 5*time.Hour), 7, "login expired 2d ago"},
		{"window off still shows expired", at(-2 * day), 0, "login expired 2d ago"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acc := AccountSnapshot{Number: "1", LoginExpiresAt: tc.exp}
			if got := acc.LoginExpiryMarker(now, tc.warnDays); got != tc.want {
				t.Errorf("LoginExpiryMarker = %q, want %q", got, tc.want)
			}
		})
	}
}

// loginSlackForTest restates oauth.LoginExpirySlack so the marker test pins
// the instant independently of the constant it is checking.
const loginSlackForTest = 2 * time.Minute

// TestBuildListPayload_LoginExpiresAt pins the optional list --json key: present
// as an ISO-8601 UTC string on rows whose login expiry is known, absent
// otherwise, and read from the LIVE login for the active row (not its backup).
func TestBuildListPayload_LoginExpiresAt(t *testing.T) {
	now := mustNow(t)
	live := now.Add(20 * 24 * time.Hour)
	backup := now.Add(-5 * 24 * time.Hour)
	bob := now.Add(3*24*time.Hour + 30*time.Second + 400*time.Millisecond)
	s := seedLoginExpiryStore(t, loginCreds("at1", "rt1", live), loginCreds("at1b", "rt1b", backup), loginCreds("at2", "rt2", bob))

	got, err := ListAccounts(s, false, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := got.(map[string]any)["accounts"].([]any)
	want := map[int]string{0: isoAt(float64(live.Unix())), 1: "2026-07-20T12:00:30Z"}
	for i, raw := range rows {
		row := raw.(map[string]any)
		v, present := row["loginExpiresAt"]
		w, wantPresent := want[i]
		if present != wantPresent {
			t.Errorf("row %d loginExpiresAt present = %v, want %v (%v)", i+1, present, wantPresent, v)
			continue
		}
		if present && v != w {
			t.Errorf("row %d loginExpiresAt = %#v, want %q", i+1, v, w)
		}
	}
}

// TestStatusPayload_LoginExpiresAt pins the same key on the status --json active
// object, read from the live login, and its absence when the expiry is unknown.
func TestStatusPayload_LoginExpiresAt(t *testing.T) {
	now := mustNow(t)
	live := now.Add(20 * 24 * time.Hour)
	s := seedLoginExpiryStore(t, loginCreds("at1", "rt1", live), loginCreds("at1b", "rt1b", now.Add(-5*24*time.Hour)), oauthCreds("at2", "rt2", 0))
	active := buildStatusPayload(s)["active"].(map[string]any)
	if active["loginExpiresAt"] != isoAt(float64(live.Unix())) {
		t.Errorf("status loginExpiresAt = %#v, want %q (the live login's)", active["loginExpiresAt"], isoAt(float64(live.Unix())))
	}

	s = seedLoginExpiryStore(t, oauthCreds("at1", "rt1", 0), loginCreds("at1b", "rt1b", live), oauthCreds("at2", "rt2", 0))
	active = buildStatusPayload(s)["active"].(map[string]any)
	if v, present := active["loginExpiresAt"]; present {
		t.Errorf("status with an unknown live login expiry has loginExpiresAt = %#v", v)
	}
}

// rowLine returns the account-list header line for slot num.
func rowLine(t *testing.T, out, num string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "  "+num+": ") {
			return line
		}
	}
	t.Fatalf("no row line for slot %s in:\n%s", num, out)
	return ""
}

// TestRenderAccounts_LoginExpiryMarker pins the human list marker on the row
// line: expiring (bob, 3d), expired (alice's LIVE login, 2d ago — her backup is
// fresh), none for an unknown expiry (carol), and the env window hiding the
// expiring marker but never the expired one.
func TestRenderAccounts_LoginExpiryMarker(t *testing.T) {
	now := mustNow(t)
	s := seedLoginExpiryStore(t,
		loginCreds("at1", "rt1", now.Add(-2*24*time.Hour)),
		loginCreds("at1b", "rt1b", now.Add(25*24*time.Hour)),
		loginCreds("at2", "rt2", now.Add(3*24*time.Hour+time.Hour)))

	render := func() string {
		infos := BuildAccountsInfo(s)
		var buf bytes.Buffer
		renderAccounts(&buf, s, infos, CollectUsageEntries(s, infos, map[string]bool{}), false)
		return buf.String()
	}
	out := render()
	if line := rowLine(t, out, "1"); !strings.Contains(line, "(active) (login expired 2d ago)") {
		t.Errorf("alice row lacks the expired marker from her live login: %q", line)
	}
	if line := rowLine(t, out, "2"); !strings.Contains(line, "(login expires in 3d)") {
		t.Errorf("bob row lacks the expiring marker: %q", line)
	}
	if line := rowLine(t, out, "3"); strings.Contains(line, "login") {
		t.Errorf("carol (unknown expiry) has a login marker: %q", line)
	}

	testutil.Setenv(t, LoginWarnDaysEnv, "2")
	out = render()
	if line := rowLine(t, out, "2"); strings.Contains(line, "login") {
		t.Errorf("bob (3d away) is marked under a 2-day window: %q", line)
	}
	if line := rowLine(t, out, "1"); !strings.Contains(line, "(login expired 2d ago)") {
		t.Errorf("the window hid alice's expired marker: %q", line)
	}
}

// TestRenderAccounts_TokenStatusLoginClause pins that --token-status carries the
// login clause for a row with a known expiry and leaves an unknown one's line
// without it.
func TestRenderAccounts_TokenStatusLoginClause(t *testing.T) {
	now := mustNow(t)
	s := seedLoginExpiryStore(t,
		loginCreds("at1", "rt1", now.Add(20*24*time.Hour)),
		loginCreds("at1b", "rt1b", now.Add(20*24*time.Hour)),
		loginCreds("at2", "rt2", now.Add(-3*24*time.Hour)))
	infos := BuildAccountsInfo(s)
	var buf bytes.Buffer
	renderAccounts(&buf, s, infos, CollectUsageEntries(s, infos, map[string]bool{}), true)
	out := buf.String()
	if !strings.Contains(out, ", login expires ") || !strings.Contains(out, " in 20d 0h") {
		t.Errorf("token status lacks alice's future login clause:\n%s", out)
	}
	if !strings.Contains(out, ", login expired ") || !strings.Contains(out, "(3d ago)") {
		t.Errorf("token status lacks bob's past login clause:\n%s", out)
	}
	if strings.Count(out, ", login expire") != 2 {
		t.Errorf("want exactly two login clauses (carol's expiry is unknown):\n%s", out)
	}
}

// TestRenderStatus_LoginExpiryLine pins the status view's dim line: present with
// the renewal route inside the window, absent outside it and when unknown.
func TestRenderStatus_LoginExpiryLine(t *testing.T) {
	now := mustNow(t)
	cases := []struct {
		name string
		live string
		want string
	}{
		{"expiring", loginCreds("at1", "rt1", now.Add(4*24*time.Hour+time.Hour)), "Login expires in 4d — renew with /login in Claude Code, then cswap add"},
		{"expired", loginCreds("at1", "rt1", now.Add(-24*time.Hour)), "Login expired 1d ago — renew with /login in Claude Code, then cswap add"},
		{"far off", loginCreds("at1", "rt1", now.Add(20*24*time.Hour)), ""},
		{"unknown", oauthCreds("at1", "rt1", 0), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := seedLoginExpiryStore(t, tc.live, oauthCreds("at1b", "rt1b", 0), oauthCreds("at2", "rt2", 0))
			var buf bytes.Buffer
			renderStatus(&buf, s)
			out := buf.String()
			if tc.want == "" {
				if strings.Contains(out, "Login expire") {
					t.Errorf("status has a login line it should not:\n%s", out)
				}
				return
			}
			if !strings.Contains(out, "  "+tc.want+"\n") {
				t.Errorf("status lacks %q:\n%s", tc.want, out)
			}
		})
	}
}

// TestSnapshot_LoginExpiresAt pins the snapshot field the TUI renders: the live
// login's expiry for the active account, the backup's for an inactive one, nil
// when unknown.
func TestSnapshot_LoginExpiresAt(t *testing.T) {
	now := mustNow(t)
	live := now.Add(9 * 24 * time.Hour)
	bob := now.Add(3 * 24 * time.Hour)
	s := seedLoginExpiryStore(t, loginCreds("at1", "rt1", live), loginCreds("at1b", "rt1b", now.Add(-time.Hour)), loginCreds("at2", "rt2", bob))
	snap := Snapshot(s, map[string]bool{})
	want := map[string]*time.Time{"1": &live, "2": &bob, "3": nil}
	for _, acc := range snap.Accounts {
		w := want[acc.Number]
		switch {
		case w == nil && acc.LoginExpiresAt != nil:
			t.Errorf("slot %s LoginExpiresAt = %v, want nil", acc.Number, acc.LoginExpiresAt)
		case w != nil && (acc.LoginExpiresAt == nil || !acc.LoginExpiresAt.Equal(*w)):
			t.Errorf("slot %s LoginExpiresAt = %v, want %v", acc.Number, acc.LoginExpiresAt, *w)
		}
	}
}
