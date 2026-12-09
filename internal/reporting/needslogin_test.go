// Tests for the derived login-expiry sentinel and the needs-login list (DESIGN
// A30): an INACTIVE slot whose stored login is past its hard expiry is
// sentinelled re-login-needed and never fetched, unless a same-identity session
// profile still holds a live login; the active row, an unknown expiry and a
// login inside the slack never are. NeedsLogin's reasons, exclusions and
// ordering, and the --check --json document, are pinned over hand-built and
// store-built snapshots.
package reporting

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/jsonout"
	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/sessprofile"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// expiringCreds is an OAuth credential with an access token, a refresh token,
// an access expiry far in the future (so a fetch never refreshes first) and the
// given login hard expiry (refreshTokenExpiresAt, epoch ms).
func expiringCreds(accessToken, refreshToken string, loginExp time.Time) string {
	return expiringCredsAt(accessToken, refreshToken, farFutureMS, loginExp)
}

// expiringCredsAt is expiringCreds with an explicit access-token expiresAt
// (epoch ms), for fixtures whose access token has already aged out so a fetch
// through them would refresh first.
func expiringCredsAt(accessToken, refreshToken string, expiresAtMS int64, loginExp time.Time) string {
	b, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken":           accessToken,
		"refreshToken":          refreshToken,
		"expiresAt":             expiresAtMS,
		"refreshTokenExpiresAt": loginExp.UnixMilli(),
	}})
	return string(b)
}

// fakeReportKC swaps the session-profile Keychain reader for an empty fake for
// the test's duration, so ReadSessionCredentials reads the profile's plaintext
// file on every platform and never reaches /usr/bin/security.
func fakeReportKC(t *testing.T) {
	t.Helper()
	prev := reportKC
	reportKC = keychain.NewFake()
	t.Cleanup(func() { reportKC = prev })
}

// writeSessionProfile seeds slot num's session profile with a plaintext
// credential and, when identityEmail is non-empty, the .claude.json identity
// SessionIdentityDrifted compares against.
func writeSessionProfile(t *testing.T, s *store.Store, num, email, creds, identityEmail string) {
	t.Helper()
	dir := s.SessionDir(num, email)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sessprofile.CredentialsFileName), []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	if identityEmail == "" {
		return
	}
	body, _ := json.Marshal(map[string]any{"oauthAccount": map[string]any{"emailAddress": identityEmail}})
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestCollect_ExpiredLoginSentinel pins the derived sentinel's scope. Slot 2
// (inactive, login expired 3 days ago) is sentinelled re-login-needed and is
// neither fetched nor refreshed, even when forced by name. Slot 1 (the active
// account, its live login also expired) keeps its headroom. Slot 3 (inactive,
// no refreshTokenExpiresAt) and slot 4 (inactive, expired one minute ago —
// inside the 2-minute slack) are fetched normally.
func TestCollect_ExpiredLoginSentinel(t *testing.T) {
	fakeReportKC(t)
	now := mustNow(t)
	rec := newTokenRecorder()
	s := newStore(t, testutil.FixedClock(t, fixedNow), rec.client())
	writeSequenceRaw(t, s, `{
  "activeAccountNumber": 1, "lastUpdated": "x", "sequence": [1, 2, 3, 4],
  "accounts": {
    "1": {"email": "alice@example.com", "organizationUuid": "", "organizationName": ""},
    "2": {"email": "bob@example.com", "organizationUuid": "", "organizationName": ""},
    "3": {"email": "carol@example.com", "organizationUuid": "", "organizationName": ""},
    "4": {"email": "dave@example.com", "organizationUuid": "", "organizationName": ""}
  }
}`)
	writeLiveConfig(t, s, "alice@example.com", "")
	writeActiveCreds(t, s, expiringCreds("at-live", "rt-live", now.Add(-72*time.Hour)))
	writeBackup(t, s, "1", "alice@example.com", expiringCreds("at-1", "rt-1", now.Add(-72*time.Hour)), `{"oauthAccount":{"emailAddress":"alice@example.com"}}`)
	writeBackup(t, s, "2", "bob@example.com", expiringCreds("at-2", "rt-2", now.Add(-72*time.Hour)), `{"oauthAccount":{"emailAddress":"bob@example.com"}}`)
	writeBackup(t, s, "3", "carol@example.com", oauthCreds("at-3", "rt-3", farFutureMS), `{"oauthAccount":{"emailAddress":"carol@example.com"}}`)
	writeBackup(t, s, "4", "dave@example.com", expiringCreds("at-4", "rt-4", now.Add(-time.Minute)), `{"oauthAccount":{"emailAddress":"dave@example.com"}}`)

	infos := BuildAccountsInfo(s)
	if !infos[0].IsActive {
		t.Fatalf("slot 1 is not the active row")
	}
	entries := collectUsageEntries(s, infos, nil, map[string]bool{"2": true})
	if got := entries["2"].Sentinel; got != jsonout.UsageReloginRequired {
		t.Errorf("inactive expired slot 2 sentinel = %q, want %q", got, jsonout.UsageReloginRequired)
	}
	for _, num := range []string{"1", "3", "4"} {
		if got := entries[num].Sentinel; got != "" {
			t.Errorf("slot %s sentinel = %q, want none", num, got)
		}
	}
	if n := rec.fetched["at-2"]; n != 0 {
		t.Errorf("slot 2 fetched %d times, want 0: its login is past its hard expiry", n)
	}
	if n := rec.refreshes(); n != 0 {
		t.Errorf("RefreshFn called %d times (%v), want 0", n, rec.refreshed)
	}
	for _, at := range []string{"at-live", "at-3", "at-4"} {
		if n := rec.fetched[at]; n != 1 {
			t.Errorf("%s fetched %d times, want 1", at, n)
		}
	}
	// The decision value the switch strategies and the auto-switch engine read
	// is the sentinel string, i.e. no headroom: the slot is not a candidate.
	if v := UsageByAccount(s)["2"]; v != jsonout.UsageReloginRequired {
		t.Errorf("UsageByAccount[2] = %#v, want the %q sentinel", v, jsonout.UsageReloginRequired)
	}
}

// TestStaticSentinel_ExpiredLoginRule pins staticUsageSentinel's derived rule
// directly: inactive + expired is sentinelled; active + expired, an unknown
// expiry, and an expiry inside the slack are not.
func TestStaticSentinel_ExpiredLoginRule(t *testing.T) {
	fakeReportKC(t)
	now := mustNow(t)
	s := newStore(t, testutil.FixedClock(t, fixedNow), nil)
	expired := expiringCreds("at", "rt", now.Add(-48*time.Hour))
	cases := []struct {
		name string
		info AccountInfo
		want string
	}{
		{"inactive expired", AccountInfo{Number: 2, Email: "bob@example.com", Creds: expired}, jsonout.UsageReloginRequired},
		{"active expired", AccountInfo{Number: 2, Email: "bob@example.com", Creds: expired, IsActive: true}, ""},
		{"inactive unknown", AccountInfo{Number: 2, Email: "bob@example.com", Creds: oauthCreds("at", "rt", farFutureMS)}, ""},
		{"inactive inside slack", AccountInfo{Number: 2, Email: "bob@example.com", Creds: expiringCreds("at", "rt", now.Add(-loginSlackForTest+time.Second))}, ""},
		{"inactive at slack", AccountInfo{Number: 2, Email: "bob@example.com", Creds: expiringCreds("at", "rt", now.Add(-loginSlackForTest))}, jsonout.UsageReloginRequired},
		{"inactive far future", AccountInfo{Number: 2, Email: "bob@example.com", Creds: expiringCreds("at", "rt", now.Add(30*24*time.Hour))}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := staticUsageSentinel(s, tc.info); got != tc.want {
				t.Errorf("staticUsageSentinel = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCollect_ExpiredLoginSessionProfileException pins the session-profile
// exception: slot 2's backup login is expired, but a same-identity session
// profile holding a live login (unexpired or unknown hard expiry) that the
// fetch would use keeps the sentinel off and the fetch goes through the
// profile. A profile logged in as another account (drifted), one whose own
// login has expired, and one with no access token do not. A profile whose
// login is alive but whose access token has aged out counts only while a live
// session owns it (the fetch then answers token_expired without refreshing);
// with no live session the fetch would fall through to the dead backup, so the
// sentinel stays. The backup's own access token is expired too, so any fetch
// that reached it would refresh first and the zero-refresh assertion sees it.
func TestCollect_ExpiredLoginSessionProfileException(t *testing.T) {
	now := mustNow(t)
	liveLogin := now.Add(20 * 24 * time.Hour)
	cases := []struct {
		name         string
		profileCreds string
		identity     string
		liveSession  bool
		wantSentinel string
		wantFetched  int // fetches of the profile's access token "at-sess"
	}{
		{"fresh profile", expiringCreds("at-sess", "rt-sess", liveLogin), "bob@example.com", false, "", 1},
		{"unknown-expiry profile", oauthCreds("at-sess", "rt-sess", farFutureMS), "bob@example.com", false, "", 1},
		{"fresh profile without identity file", expiringCreds("at-sess", "rt-sess", liveLogin), "", false, "", 1},
		{"drifted profile", expiringCreds("at-sess", "rt-sess", liveLogin), "mallory@example.com", false, jsonout.UsageReloginRequired, 0},
		{"expired profile", expiringCreds("at-sess", "rt-sess", now.Add(-24*time.Hour)), "bob@example.com", false, jsonout.UsageReloginRequired, 0},
		{"profile without access token", `{"claudeAiOauth":{"refreshToken":"rt-sess"}}`, "bob@example.com", false, jsonout.UsageReloginRequired, 0},
		{"expired access token, no live session", expiringCredsAt("at-sess", "rt-sess", expiredMS, liveLogin), "bob@example.com", false, jsonout.UsageReloginRequired, 0},
		{"expired access token, live session", expiringCredsAt("at-sess", "rt-sess", expiredMS, liveLogin), "bob@example.com", true, jsonout.UsageTokenExpired, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeReportKC(t)
			rec := newTokenRecorder()
			s := newStore(t, testutil.FixedClock(t, fixedNow), rec.client())
			writeSequenceRaw(t, s, `{
  "activeAccountNumber": 1, "lastUpdated": "x", "sequence": [1, 2],
  "accounts": {
    "1": {"email": "alice@example.com", "organizationUuid": "", "organizationName": ""},
    "2": {"email": "bob@example.com", "organizationUuid": "", "organizationName": ""}
  }
}`)
			writeLiveConfig(t, s, "alice@example.com", "")
			writeActiveCreds(t, s, oauthCreds("at-live", "rt-live", farFutureMS))
			writeBackup(t, s, "1", "alice@example.com", oauthCreds("at-live", "rt-live", farFutureMS), `{"oauthAccount":{"emailAddress":"alice@example.com"}}`)
			writeBackup(t, s, "2", "bob@example.com", expiringCredsAt("at-2", "rt-2", expiredMS, now.Add(-72*time.Hour)), `{"oauthAccount":{"emailAddress":"bob@example.com"}}`)
			writeSessionProfile(t, s, "2", "bob@example.com", tc.profileCreds, tc.identity)
			if tc.liveSession {
				makeLiveSession(t, s, "2", "bob@example.com")
			}

			entries := CollectUsageEntries(s, BuildAccountsInfo(s), nil)
			if got := entries["2"].Sentinel; got != tc.wantSentinel {
				t.Errorf("slot 2 sentinel = %q, want %q", got, tc.wantSentinel)
			}
			if n := rec.fetched["at-sess"]; n != tc.wantFetched {
				t.Errorf("profile credential fetched %d times, want %d", n, tc.wantFetched)
			}
			if n := rec.fetched["at-2"]; n != 0 {
				t.Errorf("expired backup fetched %d times, want 0", n)
			}
			if n := rec.refreshes(); n != 0 {
				t.Errorf("RefreshFn called %d times (%v), want 0: no credential here may be refreshed", n, rec.refreshed)
			}
		})
	}
}

// TestStaticSentinel_ExpiredAccessProfileNoSession pins
// sessionProfileHoldsLiveLogin's access-token condition at the sentinel itself,
// independently of the fetch path's own re-check (which would otherwise mask a
// regression here in the collector test): a same-identity profile whose login
// is alive but whose access token has expired, with no live session, does not
// lift the re-login sentinel, because the fetch would not use that profile.
func TestStaticSentinel_ExpiredAccessProfileNoSession(t *testing.T) {
	fakeReportKC(t)
	now := mustNow(t)
	s := newStore(t, testutil.FixedClock(t, fixedNow), nil)
	writeSessionProfile(t, s, "2", "bob@example.com",
		expiringCredsAt("at-sess", "rt-sess", expiredMS, now.Add(20*24*time.Hour)), "bob@example.com")
	info := AccountInfo{Number: 2, Email: "bob@example.com",
		Creds: expiringCredsAt("at-2", "rt-2", expiredMS, now.Add(-72*time.Hour))}
	if got := staticUsageSentinel(s, info); got != jsonout.UsageReloginRequired {
		t.Errorf("staticUsageSentinel = %q, want %q: an expired-access profile with no live session is not used by the fetch", got, jsonout.UsageReloginRequired)
	}
}

// TestFetchAccountUsage_ExpiredBackupLoginNeverRefreshes pins the fetch path's
// own re-check of the backup's hard expiry: an inactive slot that reaches
// fetchAccountUsage (bypassing the static sentinel, as a session profile that
// aged out between the two reads would) with no usable session profile and a
// backup login past its hard expiry answers relogin_required and neither
// refreshes nor fetches, instead of spending a refresh that can only answer
// invalid_grant and record an auth-dead strike.
func TestFetchAccountUsage_ExpiredBackupLoginNeverRefreshes(t *testing.T) {
	fakeReportKC(t)
	now := mustNow(t)
	rec := newTokenRecorder()
	s := newStore(t, testutil.FixedClock(t, fixedNow), rec.client())
	writeSessionProfile(t, s, "2", "bob@example.com",
		expiringCredsAt("at-sess", "rt-sess", expiredMS, now.Add(20*24*time.Hour)), "bob@example.com")
	info := AccountInfo{Number: 2, Email: "bob@example.com",
		Creds: expiringCredsAt("at-2", "rt-2", expiredMS, now.Add(-72*time.Hour))}
	got := fetchAccountUsage(s, info)
	if got.Sentinel != jsonout.UsageReloginRequired {
		t.Errorf("fetchAccountUsage sentinel = %q (error %q), want %q", got.Sentinel, got.Error, jsonout.UsageReloginRequired)
	}
	if n := rec.refreshes(); n != 0 {
		t.Errorf("RefreshFn called %d times (%v), want 0: the backup's login is dead", n, rec.refreshed)
	}
	if n := rec.fetched["at-2"] + rec.fetched["at-sess"]; n != 0 {
		t.Errorf("usage fetched %d times, want 0", n)
	}
}

// needsLoginFixture is a hand-built snapshot covering every reason, both
// exclusions, and the ordering rules, in a deliberately scrambled sequence (so
// numeric slot order, not snapshot order or string order, is what is pinned).
func needsLoginFixture(now time.Time) *AccountsSnapshot {
	at := func(d time.Duration) *time.Time { e := now.Add(d); return &e }
	day := 24 * time.Hour
	sent := func(s string) usage.UsageEntry { return usage.UsageEntry{Sentinel: s} }
	oauthAcc := func(num, email string, u usage.UsageEntry, exp *time.Time) AccountSnapshot {
		return AccountSnapshot{Number: num, Email: email, Kind: "oauth", Usage: u, LoginExpiresAt: exp}
	}
	active := oauthAcc("1", "active@x.com", usage.UsageEntry{}, at(2*day))
	active.IsActive = true
	setAside := oauthAcc("6", "aside@x.com", sent(jsonout.UsageSetAside), at(-day))
	setAside.SetAside, setAside.SetAsideOwner = true, "owner@x.com"
	aliased := oauthAcc("2", "dead@x.com", sent(jsonout.UsageReloginRequired), nil)
	aliased.Alias, aliased.OrgName, aliased.OrgUUID = "work", "Corp", "org-1"
	return &AccountsSnapshot{
		ActiveNumber: "1",
		Accounts: []AccountSnapshot{
			oauthAcc("10", "profile@x.com", usage.UsageEntry{}, at(-2*day)), // sentinel kept off by a session profile
			aliased,
			active,
			oauthAcc("11", "later@x.com", usage.UsageEntry{}, at(5*day)),
			oauthAcc("3", "expired@x.com", sent(jsonout.UsageReloginRequired), at(-3*day)),
			{Number: "4", Email: "key@x.com", Kind: "api_key", Usage: sent(jsonout.UsageAPIKey)},
			oauthAcc("13", "tie@x.com", usage.UsageEntry{}, at(day)),
			oauthAcc("5", "soon@x.com", usage.UsageEntry{}, at(day)),
			setAside,
			oauthAcc("7", "shared@x.com", sent(jsonout.UsageSharedToken), at(3*day)),
			oauthAcc("8", "healthy@x.com", usage.UsageEntry{}, at(30*day)),
			oauthAcc("9", "nocreds@x.com", sent(jsonout.UsageNoCredentials), nil),
			oauthAcc("12", "unknown@x.com", usage.UsageEntry{}, nil),
			oauthAcc("14", "slack@x.com", usage.UsageEntry{}, at(-time.Minute)),
		},
	}
}

type needsLoginGot struct {
	Number  string
	Reasons []string
	Note    string
}

func summarize(rows []NeedsLoginRow) []needsLoginGot {
	out := make([]needsLoginGot, 0, len(rows))
	for _, r := range rows {
		out = append(out, needsLoginGot{r.Account.Number, r.Reasons, r.Note})
	}
	return out
}

// TestNeedsLogin_ReasonsAndOrder pins every reason and its wording, the
// exclusions (API key, a login far from expiry, an unknown expiry with no
// fault), that login_expired subsumes relogin_required, that a set-aside row
// reports no expiry, the slack (expired one minute ago still reads
// login_expiring), and the order: broken-now rows in numeric slot order, then
// login_expiring-only rows by soonest expiry with ties in slot order.
func TestNeedsLogin_ReasonsAndOrder(t *testing.T) {
	now := mustNow(t)
	rows := NeedsLogin(needsLoginFixture(now), now, 7)
	want := []needsLoginGot{
		{"2", []string{NeedsLoginReloginRequired}, "re-login needed (refresh token dead)"},
		{"3", []string{NeedsLoginExpired}, "login expired 3d ago"},
		{"6", []string{NeedsLoginSetAside}, "set aside: holds owner@x.com's token"},
		{"7", []string{NeedsLoginSharedToken, NeedsLoginExpiring}, "shared token (another login holds this token); login expires in 3d"},
		{"9", []string{NeedsLoginNoCredentials}, "no stored credentials"},
		{"10", []string{NeedsLoginExpired}, "login expired 2d ago"},
		{"14", []string{NeedsLoginExpiring}, "login expires in <1m"},
		{"5", []string{NeedsLoginExpiring}, "login expires in 1d"},
		{"13", []string{NeedsLoginExpiring}, "login expires in 1d"},
		{"1", []string{NeedsLoginExpiring}, "login expires in 2d"},
		{"11", []string{NeedsLoginExpiring}, "login expires in 5d"},
	}
	if got := summarize(rows); !reflect.DeepEqual(got, want) {
		t.Errorf("NeedsLogin =\n%+v\nwant\n%+v", got, want)
	}
	for _, r := range rows {
		if r.Loginable() == r.Account.IsActive {
			t.Errorf("slot %s Loginable = %v with active %v; only the active account is not loginable", r.Account.Number, r.Loginable(), r.Account.IsActive)
		}
		if r.Account.Number == "6" && r.LoginExpiresAt != nil {
			t.Errorf("set-aside slot 6 carries loginExpiresAt %v; its credential is another account's", r.LoginExpiresAt)
		}
	}
}

// TestNeedsLogin_WarnDaysZero pins that a warn window of 0 drops every
// login_expiring reason (and with it the rows that had nothing else) while the
// broken-now reasons, login_expired included, stay.
func TestNeedsLogin_WarnDaysZero(t *testing.T) {
	now := mustNow(t)
	got := summarize(NeedsLogin(needsLoginFixture(now), now, 0))
	want := []needsLoginGot{
		{"2", []string{NeedsLoginReloginRequired}, "re-login needed (refresh token dead)"},
		{"3", []string{NeedsLoginExpired}, "login expired 3d ago"},
		{"6", []string{NeedsLoginSetAside}, "set aside: holds owner@x.com's token"},
		{"7", []string{NeedsLoginSharedToken}, "shared token (another login holds this token)"},
		{"9", []string{NeedsLoginNoCredentials}, "no stored credentials"},
		{"10", []string{NeedsLoginExpired}, "login expired 2d ago"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("NeedsLogin(warnDays 0) =\n%+v\nwant\n%+v", got, want)
	}
}

// TestNeedsLogin_Empty pins the empty cases: a nil snapshot and a roster with
// nothing to renew both yield an empty, non-nil list, and the payload's
// needsLogin is then [] rather than null.
func TestNeedsLogin_Empty(t *testing.T) {
	now := mustNow(t)
	if rows := NeedsLogin(nil, now, 7); rows == nil || len(rows) != 0 {
		t.Errorf("NeedsLogin(nil) = %#v, want an empty list", rows)
	}
	healthy := &AccountsSnapshot{Accounts: []AccountSnapshot{{Number: "1", Email: "a@x.com", Kind: "oauth"}}}
	rows := NeedsLogin(healthy, now, 7)
	if len(rows) != 0 {
		t.Errorf("NeedsLogin(healthy) = %+v, want none", summarize(rows))
	}
	b, err := json.Marshal(NeedsLoginPayload(rows, 7))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"needsLogin":[],"schemaVersion":1,"warnDays":7}`; string(b) != want {
		t.Errorf("payload = %s, want %s", b, want)
	}
}

// TestNeedsLoginPayload pins the --check --json document: schemaVersion 1,
// warnDays, and per row number (int), email, organizationName,
// organizationUuid, active, reasons, with alias only when set and
// loginExpiresAt only when known (ISO-8601 UTC, seconds).
func TestNeedsLoginPayload(t *testing.T) {
	now := mustNow(t)
	rows := NeedsLogin(needsLoginFixture(now), now, 7)
	payload := NeedsLoginPayload(rows, 7)
	list, ok := payload["needsLogin"].([]any)
	if !ok || len(list) != len(rows) {
		t.Fatalf("needsLogin = %#v, want %d rows", payload["needsLogin"], len(rows))
	}
	if payload["schemaVersion"] != 1 || payload["warnDays"] != 7 {
		t.Errorf("envelope = schemaVersion %v warnDays %v, want 1 and 7", payload["schemaVersion"], payload["warnDays"])
	}
	byNum := map[int]map[string]any{}
	for _, v := range list {
		row := v.(map[string]any)
		n, isInt := row["number"].(int)
		if !isInt {
			t.Fatalf("number = %#v (%T), want an int", row["number"], row["number"])
		}
		byNum[n] = row
	}
	wantDead := map[string]any{
		"number": 2, "email": "dead@x.com", "organizationName": "Corp", "organizationUuid": "org-1",
		"active": false, "reasons": []string{"relogin_required"}, "alias": "work",
	}
	if !jsonEqual(t, byNum[2], wantDead) {
		t.Errorf("row 2 = %s\nwant %s", mustJSON(t, byNum[2]), mustJSON(t, wantDead))
	}
	wantActive := map[string]any{
		"number": 1, "email": "active@x.com", "organizationName": "", "organizationUuid": "",
		"active": true, "reasons": []string{"login_expiring"}, "loginExpiresAt": "2026-07-19T12:00:00Z",
	}
	if !jsonEqual(t, byNum[1], wantActive) {
		t.Errorf("row 1 = %s\nwant %s", mustJSON(t, byNum[1]), mustJSON(t, wantActive))
	}
	if _, has := byNum[6]["loginExpiresAt"]; has {
		t.Errorf("set-aside row 6 has loginExpiresAt %v, want the key absent", byNum[6]["loginExpiresAt"])
	}
	if got := byNum[3]["loginExpiresAt"]; got != "2026-07-14T12:00:00Z" {
		t.Errorf("row 3 loginExpiresAt = %v, want 2026-07-14T12:00:00Z", got)
	}
}

// TestNeedsLogin_FromStoreSnapshot pins the --check path end to end: a
// snapshot taken with an empty fetch set makes no network call at all, the
// inactive expired slot reads login_expired (its derived relogin sentinel is
// subsumed, not reported twice), the slot expiring in 3 days reads
// login_expiring, and a healthy slot with an unknown expiry is not listed.
func TestNeedsLogin_FromStoreSnapshot(t *testing.T) {
	fakeReportKC(t)
	now := mustNow(t)
	testutil.Unsetenv(t, LoginWarnDaysEnv)
	rec := newTokenRecorder()
	s := newStore(t, testutil.FixedClock(t, fixedNow), rec.client())
	writeSequenceRaw(t, s, `{
  "activeAccountNumber": 1, "lastUpdated": "x", "sequence": [1, 2, 3],
  "accounts": {
    "1": {"email": "alice@example.com", "organizationUuid": "", "organizationName": ""},
    "2": {"email": "bob@example.com", "organizationUuid": "", "organizationName": ""},
    "3": {"email": "carol@example.com", "organizationUuid": "", "organizationName": ""}
  }
}`)
	writeLiveConfig(t, s, "alice@example.com", "")
	writeActiveCreds(t, s, oauthCreds("at-live", "rt-live", farFutureMS))
	writeBackup(t, s, "1", "alice@example.com", oauthCreds("at-live", "rt-live", farFutureMS), `{"oauthAccount":{"emailAddress":"alice@example.com"}}`)
	writeBackup(t, s, "2", "bob@example.com", expiringCreds("at-2", "rt-2", now.Add(-72*time.Hour)), `{"oauthAccount":{"emailAddress":"bob@example.com"}}`)
	writeBackup(t, s, "3", "carol@example.com", expiringCreds("at-3", "rt-3", now.Add(3*24*time.Hour)), `{"oauthAccount":{"emailAddress":"carol@example.com"}}`)

	snap := Snapshot(s, map[string]bool{})
	got := summarize(NeedsLogin(snap, now, LoginWarnDays()))
	want := []needsLoginGot{
		{"2", []string{NeedsLoginExpired}, "login expired 3d ago"},
		{"3", []string{NeedsLoginExpiring}, "login expires in 3d"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("NeedsLogin = %+v, want %+v", got, want)
	}
	if len(rec.fetched) != 0 || rec.refreshes() != 0 {
		t.Errorf("the --check snapshot made network calls: fetched %v refreshed %v", rec.fetched, rec.refreshed)
	}
}
