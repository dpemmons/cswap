// Tests for the estimated subscription renewal `cswap list` shows (DESIGN A33):
// the pure next-renewal rule (month-end clamping, leap years, the exact-now
// boundary, year rollover, a now before the anchor, the UTC time of day), the
// oauthAccount reader's identity and parse guards, the per-row source (the live
// config for the active row, honouring CLAUDE_CONFIG_DIR; the stored config
// copy otherwise; none for API-key and inactive set-aside rows), the optional
// estimatedRenewalAt key on list --json rows, the human list's dim line, and
// its absence from status --json.
package reporting

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

// mustTime parses an RFC 3339 timestamp (fractional seconds allowed).
func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// checkNext asserts nextRenewal(anchor, now) == want, all RFC 3339 strings.
func checkNext(t *testing.T, anchor, now, want string) {
	t.Helper()
	got := nextRenewal(mustTime(t, anchor), mustTime(t, now))
	if w := mustTime(t, want); !got.Equal(w) {
		t.Errorf("nextRenewal(%s, now %s) = %s, want %s", anchor, now, got.Format(time.RFC3339Nano), want)
	}
}

// pinLocal pins time.Local to a fixed zone for the test (as oauth's
// withFixedLocal does), so local-date rendering is deterministic.
func pinLocal(t *testing.T, offsetHours int) {
	t.Helper()
	orig := time.Local
	time.Local = time.FixedZone("TST", offsetHours*3600)
	t.Cleanup(func() { time.Local = orig })
}

const subAnchor = "2026-03-14T03:16:17.755145Z"

func TestNextRenewal_LaterThisMonth(t *testing.T) {
	checkNext(t, subAnchor, "2026-07-09T00:00:00Z", "2026-07-14T03:16:17.755145Z")
}

func TestNextRenewal_PassedThisMonthRollsToNext(t *testing.T) {
	checkNext(t, subAnchor, "2026-07-17T12:00:00Z", "2026-08-14T03:16:17.755145Z")
	// Same day, later time of day: this month's renewal has passed.
	checkNext(t, subAnchor, "2026-07-14T03:16:18Z", "2026-08-14T03:16:17.755145Z")
}

// TestNextRenewal_MonthEndClamp: a 31st renews on the month's last day, and
// the clamp is taken from the anchor each month, never carried forward.
func TestNextRenewal_MonthEndClamp(t *testing.T) {
	const a = "2026-01-31T10:00:00Z"
	checkNext(t, a, "2026-02-05T00:00:00Z", "2026-02-28T10:00:00Z")
	checkNext(t, a, "2026-04-02T00:00:00Z", "2026-04-30T10:00:00Z")
	checkNext(t, a, "2026-02-28T11:00:00Z", "2026-03-31T10:00:00Z")
	checkNext(t, "2026-01-30T10:00:00Z", "2026-02-01T00:00:00Z", "2026-02-28T10:00:00Z")
}

func TestNextRenewal_LeapYear(t *testing.T) {
	checkNext(t, "2026-01-31T10:00:00Z", "2028-02-05T00:00:00Z", "2028-02-29T10:00:00Z")
	checkNext(t, "2024-02-29T08:00:00Z", "2025-02-01T00:00:00Z", "2025-02-28T08:00:00Z")
	checkNext(t, "2024-02-29T08:00:00Z", "2025-03-01T00:00:00Z", "2025-03-29T08:00:00Z")
}

// TestNextRenewal_ExactNowIsNotNext: the renewal is strictly after now.
func TestNextRenewal_ExactNowIsNotNext(t *testing.T) {
	checkNext(t, subAnchor, "2026-07-14T03:16:17.755145Z", "2026-08-14T03:16:17.755145Z")
	checkNext(t, subAnchor, "2026-07-14T03:16:17.755144999Z", "2026-07-14T03:16:17.755145Z")
}

func TestNextRenewal_YearRollover(t *testing.T) {
	checkNext(t, subAnchor, "2026-12-20T00:00:00Z", "2027-01-14T03:16:17.755145Z")
	checkNext(t, "2025-12-31T23:59:59Z", "2026-12-31T23:59:59Z", "2027-01-31T23:59:59Z")
}

// TestNextRenewal_NowBeforeAnchor: the anchor instant is the purchase, so a
// skewed now before it still yields the first renewal a month later.
func TestNextRenewal_NowBeforeAnchor(t *testing.T) {
	checkNext(t, "2026-07-14T03:16:17Z", "2026-07-01T00:00:00Z", "2026-08-14T03:16:17Z")
}

// TestNextRenewal_UsesUTCTimeOfDay: an offset anchor renews on its UTC day.
func TestNextRenewal_UsesUTCTimeOfDay(t *testing.T) {
	checkNext(t, "2026-03-14T23:30:00-05:00", "2026-07-01T00:00:00Z", "2026-07-15T04:30:00Z")
}

// subConfig is a config text whose oauthAccount names (email, org) and carries
// sub as subscriptionCreatedAt (omitted when nil).
func subConfig(email string, org any, sub any) string {
	acct := map[string]any{"emailAddress": email, "organizationUuid": org, "billingType": "stripe_subscription"}
	if sub != nil {
		acct["subscriptionCreatedAt"] = sub
	}
	b, _ := json.Marshal(map[string]any{"oauthAccount": acct, "numStartups": 3})
	return string(b)
}

func TestSubscriptionAnchor_ParsesFractionalUTC(t *testing.T) {
	got, ok := subscriptionAnchor(subConfig("a@example.com", nil, subAnchor), "a@example.com", "")
	if !ok || !got.Equal(mustTime(t, subAnchor)) {
		t.Errorf("subscriptionAnchor = %v, %v; want %s", got, ok, subAnchor)
	}
	got, ok = subscriptionAnchor(subConfig("a@example.com", "org-1", "2026-03-14T03:16:17Z"), "a@example.com", "org-1")
	if !ok || !got.Equal(mustTime(t, "2026-03-14T03:16:17Z")) {
		t.Errorf("whole-second anchor = %v, %v", got, ok)
	}
}

func TestSubscriptionAnchor_RejectsMissingOrBad(t *testing.T) {
	cases := map[string]string{
		"field absent":    subConfig("a@example.com", nil, nil),
		"empty string":    subConfig("a@example.com", nil, ""),
		"number":          subConfig("a@example.com", nil, 1752462977),
		"not a timestamp": subConfig("a@example.com", nil, "Dec 14"),
		"no oauthAccount": `{"numStartups": 3}`,
		"null account":    `{"oauthAccount": null}`,
		"not JSON":        `{"oauthAccount": `,
		"top-level array": `[1, 2]`,
		"top-level null":  `null`,
		"empty text":      ``,
	}
	for name, text := range cases {
		if got, ok := subscriptionAnchor(text, "a@example.com", ""); ok {
			t.Errorf("%s: subscriptionAnchor = %v, true; want no anchor", name, got)
		}
	}
}

func TestSubscriptionAnchor_EmailMismatch(t *testing.T) {
	if got, ok := subscriptionAnchor(subConfig("b@example.com", nil, subAnchor), "a@example.com", ""); ok {
		t.Errorf("another email's oauthAccount gave an anchor: %v", got)
	}
}

func TestSubscriptionAnchor_OrgMismatch(t *testing.T) {
	if got, ok := subscriptionAnchor(subConfig("a@example.com", "org-2", subAnchor), "a@example.com", "org-1"); ok {
		t.Errorf("another organization's oauthAccount gave an anchor: %v", got)
	}
	if got, ok := subscriptionAnchor(subConfig("a@example.com", "org-2", subAnchor), "a@example.com", ""); ok {
		t.Errorf("an organization oauthAccount matched a personal row: %v", got)
	}
}

// seedRenewalStore builds a three-slot roster at fixedNow: alice (1) active,
// bob (2) and carol (3) inactive. aliceLive is the live ~/.claude.json text;
// alice's, bob's and carol's stored config copies are given.
func seedRenewalStore(t *testing.T, aliceLive, aliceStored, bobStored, carolStored string) *store.Store {
	t.Helper()
	s := newStore(t, testutil.FixedClock(t, fixedNow), nil) // no client: nothing is fetched
	writeSequenceRaw(t, s, `{
  "activeAccountNumber": 1, "lastUpdated": "x", "sequence": [1, 2, 3],
  "accounts": {
    "1": {"email": "alice@example.com", "organizationUuid": "", "organizationName": ""},
    "2": {"email": "bob@example.com", "organizationUuid": "", "organizationName": ""},
    "3": {"email": "carol@example.com", "organizationUuid": "", "organizationName": ""}
  }
}`)
	if err := os.WriteFile(filepath.Join(s.Home, ".claude.json"), []byte(aliceLive), 0o600); err != nil {
		t.Fatal(err)
	}
	writeActiveCreds(t, s, oauthCreds("at1", "rt1", 0))
	writeBackup(t, s, "1", "alice@example.com", oauthCreds("at1b", "rt1b", 0), aliceStored)
	writeBackup(t, s, "2", "bob@example.com", oauthCreds("at2", "rt2", 0), bobStored)
	writeBackup(t, s, "3", "carol@example.com", oauthCreds("at3", "rt3", 0), carolStored)
	return s
}

// checkEstimate asserts renewalEstimate's result: want "" means none.
func checkEstimate(t *testing.T, s *store.Store, info AccountInfo, kind, want string) {
	t.Helper()
	got := renewalEstimate(s, info, kind, mustNow(t))
	switch {
	case want == "" && got != nil:
		t.Errorf("slot %d: estimate = %s, want none", info.Number, got.Format(time.RFC3339Nano))
	case want != "" && got == nil:
		t.Errorf("slot %d: no estimate, want %s", info.Number, want)
	case want != "" && !got.Equal(mustTime(t, want)):
		t.Errorf("slot %d: estimate = %s, want %s", info.Number, got.Format(time.RFC3339Nano), want)
	}
}

var (
	aliceRow = AccountInfo{Number: 1, Email: "alice@example.com", IsActive: true}
	bobRow   = AccountInfo{Number: 2, Email: "bob@example.com"}
)

// TestRenewalEstimate_ActiveReadsLiveConfig: the active row's date comes from
// the live config, not its (older) stored copy.
func TestRenewalEstimate_ActiveReadsLiveConfig(t *testing.T) {
	s := seedRenewalStore(t,
		subConfig("alice@example.com", nil, subAnchor),
		subConfig("alice@example.com", nil, "2026-03-03T00:00:00Z"),
		subConfig("bob@example.com", nil, nil), subConfig("carol@example.com", nil, nil))
	checkEstimate(t, s, aliceRow, "", "2026-08-14T03:16:17.755145Z")
}

func TestRenewalEstimate_InactiveReadsSlotConfig(t *testing.T) {
	s := seedRenewalStore(t,
		subConfig("alice@example.com", nil, nil), subConfig("alice@example.com", nil, nil),
		subConfig("bob@example.com", nil, "2026-01-31T10:00:00Z"), subConfig("carol@example.com", nil, nil))
	checkEstimate(t, s, bobRow, "", "2026-07-31T10:00:00Z")
	// A stored copy naming another account gives nothing.
	s = seedRenewalStore(t,
		subConfig("alice@example.com", nil, nil), subConfig("alice@example.com", nil, nil),
		subConfig("carol@example.com", nil, "2026-01-31T10:00:00Z"), subConfig("carol@example.com", nil, nil))
	checkEstimate(t, s, bobRow, "", "")
}

// TestRenewalEstimate_HonorsClaudeConfigDir: under CLAUDE_CONFIG_DIR the active
// row reads that directory's .claude.json, as active detection does.
func TestRenewalEstimate_HonorsClaudeConfigDir(t *testing.T) {
	s := seedRenewalStore(t,
		subConfig("alice@example.com", nil, subAnchor), subConfig("alice@example.com", nil, nil),
		subConfig("bob@example.com", nil, nil), subConfig("carol@example.com", nil, nil))
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(subConfig("alice@example.com", nil, "2026-03-20T09:00:00Z")), 0o600); err != nil {
		t.Fatal(err)
	}
	testutil.Setenv(t, "CLAUDE_CONFIG_DIR", dir)
	checkEstimate(t, s, aliceRow, "", "2026-07-20T09:00:00Z")
}

func TestRenewalEstimate_APIKeyRecordHasNone(t *testing.T) {
	s := seedRenewalStore(t,
		subConfig("alice@example.com", nil, nil), subConfig("alice@example.com", nil, nil),
		subConfig("bob@example.com", nil, subAnchor), subConfig("carol@example.com", nil, nil))
	checkEstimate(t, s, bobRow, "api_key", "")
	checkEstimate(t, s, bobRow, "oauth", "2026-08-14T03:16:17.755145Z")
}

// TestRenewalEstimate_InactiveSetAsideHasNone: an inactive set-aside row gets
// no estimate; an active set-aside row keeps the live config's.
func TestRenewalEstimate_InactiveSetAsideHasNone(t *testing.T) {
	s := seedRenewalStore(t,
		subConfig("alice@example.com", nil, subAnchor), subConfig("alice@example.com", nil, nil),
		subConfig("bob@example.com", nil, subAnchor), subConfig("carol@example.com", nil, nil))
	sa := &store.SetAside{Reason: "foreign-token"}
	bob := bobRow
	bob.SetAside = sa
	checkEstimate(t, s, bob, "", "")
	alice := aliceRow
	alice.SetAside = sa
	checkEstimate(t, s, alice, "", "2026-08-14T03:16:17.755145Z")
}

// TestBuildListPayload_EstimatedRenewalAt pins the optional list --json key:
// an ISO-8601 UTC string at seconds precision where an estimate exists, absent
// otherwise.
func TestBuildListPayload_EstimatedRenewalAt(t *testing.T) {
	s := seedRenewalStore(t,
		subConfig("alice@example.com", nil, subAnchor), subConfig("alice@example.com", nil, nil),
		subConfig("bob@example.com", nil, "2026-01-31T10:00:00Z"), subConfig("carol@example.com", nil, nil))
	got, err := ListAccounts(s, false, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := got.(map[string]any)["accounts"].([]any)
	want := map[int]string{0: "2026-08-14T03:16:17Z", 1: "2026-07-31T10:00:00Z"}
	for i, raw := range rows {
		v, present := raw.(map[string]any)["estimatedRenewalAt"]
		w, wantPresent := want[i]
		if present != wantPresent || (present && v != w) {
			t.Errorf("row %d estimatedRenewalAt = %#v (present %v), want %q (present %v)", i+1, v, present, w, wantPresent)
		}
	}
}

// stanza returns slot num's block of the human list: its row line and the
// indented lines under it, up to the blank separator.
func stanza(t *testing.T, out, num string) string {
	t.Helper()
	lines := strings.Split(out, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "  "+num+": ") {
			continue
		}
		end := i + 1
		for end < len(lines) && strings.HasPrefix(lines[end], "     ") {
			end++
		}
		return strings.Join(lines[i:end], "\n") + "\n"
	}
	t.Fatalf("no stanza for slot %s in:\n%s", num, out)
	return ""
}

// TestRenderAccounts_RenewalLine pins the human list's dim line under the
// usage lines, its wording, and its absence when there is no estimate.
func TestRenderAccounts_RenewalLine(t *testing.T) {
	pinLocal(t, 0)
	s := seedRenewalStore(t,
		subConfig("alice@example.com", nil, subAnchor), subConfig("alice@example.com", nil, nil),
		subConfig("bob@example.com", nil, "2026-01-31T10:00:00Z"), subConfig("carol@example.com", nil, nil))
	infos := BuildAccountsInfo(s)
	var buf bytes.Buffer
	renderAccounts(&buf, s, infos, CollectUsageEntries(s, infos, map[string]bool{}), true)
	out := buf.String()
	for _, c := range []struct{ num, want string }{
		{"1", "     renews ~Aug 14 (estimated from subscription date)"},
		{"2", "     renews ~Jul 31 (estimated from subscription date)"},
	} {
		// Row, one or more usage lines, the renewal line, then the token line.
		lines := strings.Split(strings.TrimSuffix(stanza(t, out, c.num), "\n"), "\n")
		n := len(lines)
		if n < 4 || lines[n-2] != c.want || !strings.HasPrefix(lines[n-1], "     • oauth: ") {
			t.Errorf("slot %s: want the renewal line after the usage lines and directly above the token line:\n%s", c.num, strings.Join(lines, "\n"))
		}
	}
	if st := stanza(t, out, "3"); strings.Contains(st, "renews") {
		t.Errorf("carol (no subscription date) has a renewal line:\n%s", st)
	}
}

// TestRenewalClause_LocalMonthDay: the date is the local calendar day.
func TestRenewalClause_LocalMonthDay(t *testing.T) {
	pinLocal(t, -5)
	at := mustTime(t, "2026-08-14T03:16:17Z")
	if got, want := renewalClause(at), "renews ~Aug 13 (estimated from subscription date)"; got != want {
		t.Errorf("renewalClause = %q, want %q", got, want)
	}
}

// TestStatusPayload_HasNoEstimatedRenewal: the estimate is list-only.
func TestStatusPayload_HasNoEstimatedRenewal(t *testing.T) {
	now := mustNow(t)
	s := seedLoginExpiryStore(t, loginCreds("at1", "rt1", now.Add(20*24*time.Hour)), oauthCreds("at1b", "rt1b", 0), oauthCreds("at2", "rt2", 0))
	if err := os.WriteFile(filepath.Join(s.Home, ".claude.json"), []byte(subConfig("alice@example.com", nil, subAnchor)), 0o600); err != nil {
		t.Fatal(err)
	}
	active := buildStatusPayload(s)["active"].(map[string]any)
	if v, present := active["estimatedRenewalAt"]; present {
		t.Errorf("status --json carries estimatedRenewalAt = %#v", v)
	}
}

// TestList_APIKeyRowHasNoRenewal pins list.go's kind wiring on both list
// surfaces: an API-key record gets no estimate even when its stored config copy
// names it and carries a subscription date. carol, the same copy under an OAuth
// record, is the control.
func TestList_APIKeyRowHasNoRenewal(t *testing.T) {
	pinLocal(t, 0)
	s := seedRenewalStore(t,
		subConfig("alice@example.com", nil, nil), subConfig("alice@example.com", nil, nil),
		subConfig("bob@example.com", nil, subAnchor), subConfig("carol@example.com", nil, subAnchor))
	writeSequenceRaw(t, s, `{
  "activeAccountNumber": 1, "lastUpdated": "x", "sequence": [1, 2, 3],
  "accounts": {
    "1": {"email": "alice@example.com", "organizationUuid": "", "organizationName": ""},
    "2": {"email": "bob@example.com", "organizationUuid": "", "organizationName": "", "kind": "api_key"},
    "3": {"email": "carol@example.com", "organizationUuid": "", "organizationName": ""}
  }
}`)

	got, err := ListAccounts(s, false, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := got.(map[string]any)["accounts"].([]any)
	if v, present := rows[1].(map[string]any)["estimatedRenewalAt"]; present {
		t.Errorf("API-key row carries estimatedRenewalAt = %#v", v)
	}
	if v := rows[2].(map[string]any)["estimatedRenewalAt"]; v != "2026-08-14T03:16:17Z" {
		t.Errorf("OAuth control row estimatedRenewalAt = %#v, want 2026-08-14T03:16:17Z", v)
	}

	infos := BuildAccountsInfo(s)
	var buf bytes.Buffer
	renderAccounts(&buf, s, infos, CollectUsageEntries(s, infos, map[string]bool{}), false)
	out := buf.String()
	if st := stanza(t, out, "2"); strings.Contains(st, "renews") {
		t.Errorf("API-key row has a renewal line:\n%s", st)
	}
	if st := stanza(t, out, "3"); !strings.Contains(st, "     renews ~Aug 14 (estimated from subscription date)\n") {
		t.Errorf("OAuth control row lacks the renewal line:\n%s", st)
	}
}
