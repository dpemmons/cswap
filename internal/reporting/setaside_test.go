// Tests for the set-aside surfaces in reporting (DESIGN A29): the usage
// sentinel that keeps an inactive set-aside slot from ever being fetched — and
// is never put on the active row — and the `cswap list` text marker, JSON row
// object and usageStatus.
package reporting

import (
	"bytes"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/jsonout"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

// farFutureMS keeps a fixture token unexpired, so the active row never takes the
// owned-and-expired sentinel (which would consult the machine's real processes).
const farFutureMS = 4102444800000

// TestCollect_SetAsideSentinelInactiveOnly pins both halves of the sentinel
// rule. An INACTIVE set-aside slot is sentinelled and never fetched: its stored
// credential holds another account's token. The ACTIVE row never carries the
// sentinel, set aside or not: the engine reads a sentinel on the current account
// as nil headroom and fails over ungated, and the active row's usage is the live
// login's, not the stored backup's.
func TestCollect_SetAsideSentinelInactiveOnly(t *testing.T) {
	verdict := &store.SetAside{Reason: "foreign-token", OwnerEmail: "owner@example.com"}

	t.Run("inactive set-aside slot is sentinelled and not fetched", func(t *testing.T) {
		calls := 0
		s := newStore(t, testutil.FixedClock(t, fixedNow), recordingUsage(&calls, map[string]any{"five_hour": map[string]any{"utilization": 50.0}}))
		infos := []AccountInfo{{Number: 5, Email: "label@example.com", Creds: oauthCreds("at", "rt", farFutureMS), SetAside: verdict}}

		entries := CollectUsageEntries(s, infos, nil)
		if got := entries["5"].Sentinel; got != jsonout.UsageSetAside {
			t.Errorf("sentinel = %q, want %q", got, jsonout.UsageSetAside)
		}
		if calls != 0 {
			t.Errorf("set-aside slot fetched %d times, want 0 (it holds another account's token)", calls)
		}
		// Forcing a refresh by name does not reach it either.
		_ = collectUsageEntries(s, infos, nil, map[string]bool{"5": true})
		if calls != 0 {
			t.Errorf("forced refresh fetched a set-aside slot %d times, want 0", calls)
		}
	})

	t.Run("active row never carries the set-aside sentinel", func(t *testing.T) {
		calls := 0
		s := newStore(t, testutil.FixedClock(t, fixedNow), recordingUsage(&calls, map[string]any{"five_hour": map[string]any{"utilization": 50.0}}))
		infos := []AccountInfo{{Number: 5, Email: "label@example.com", IsActive: true, Creds: oauthCreds("at", "rt", farFutureMS), SetAside: verdict}}

		entries := CollectUsageEntries(s, infos, nil)
		if got := entries["5"].Sentinel; got == jsonout.UsageSetAside {
			t.Fatalf("the active row carries the %q sentinel: the engine would fail over ungated", got)
		}
		if calls != 1 {
			t.Errorf("active row fetched %d times, want 1 (its usage is the live login's)", calls)
		}
	})
}

// setAsideListStore seeds slot 1 (active, live login) and slot 2 set aside with a
// switchable backup, and returns the store.
func setAsideListStore(t *testing.T) *store.Store {
	t.Helper()
	s := newStore(t, testutil.FixedClock(t, fixedNow), nil)
	writeLiveConfig(t, s, "alice@example.com", "")
	writeSequenceRaw(t, s, `{
  "activeAccountNumber": 1, "lastUpdated": "x", "sequence": [1, 2],
  "accounts": {
    "1": {"email": "alice@example.com", "organizationUuid": "", "organizationName": ""},
    "2": {"email": "bob@example.com", "organizationUuid": "", "organizationName": "", "setAside": {"reason": "foreign-token", "ownerEmail": "carol@example.com", "ownerOrg": "org-c", "fingerprint": "fp2", "at": "2026-11-29T10:00:00Z", "via": "profile"}}
  }
}`)
	writeActiveCreds(t, s, oauthCreds("at1", "rt1", farFutureMS))
	writeBackup(t, s, "2", "bob@example.com", oauthCreds("at2", "rt2", farFutureMS), `{"oauthAccount":{"emailAddress":"bob@example.com"}}`)
	return s
}

// TestBuildListPayload_SetAsideRow pins the --list --json row: the setAside
// object carries the roster's verdict fields verbatim, usageStatus is set_aside,
// and a row that is not set aside omits the key.
func TestBuildListPayload_SetAsideRow(t *testing.T) {
	s := setAsideListStore(t)
	got, err := ListAccounts(s, false, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := got.(map[string]any)["accounts"].([]any)
	byNum := map[int]map[string]any{}
	for _, r := range rows {
		row := r.(map[string]any)
		byNum[row["number"].(int)] = row
	}

	aside := byNum[2]
	if aside["usageStatus"] != "set_aside" {
		t.Errorf("usageStatus = %v, want set_aside", aside["usageStatus"])
	}
	want := map[string]any{
		"reason": "foreign-token", "ownerEmail": "carol@example.com", "ownerOrg": "org-c",
		"fingerprint": "fp2", "at": "2026-11-29T10:00:00Z", "via": "profile",
	}
	if !jsonEqual(t, aside["setAside"], want) {
		t.Errorf("setAside = %#v, want %#v", aside["setAside"], want)
	}
	if _, present := byNum[1]["setAside"]; present {
		t.Errorf("a row that is not set aside must omit setAside: %#v", byNum[1])
	}
}

// TestRenderAccounts_SetAsideMarker pins the human list marker and the
// sentinel note on the set-aside row.
func TestRenderAccounts_SetAsideMarker(t *testing.T) {
	s := setAsideListStore(t)
	infos := BuildAccountsInfo(s)
	entries := CollectUsageEntries(s, infos, nil)
	var buf bytes.Buffer
	renderAccounts(&buf, s, infos, entries, false)
	out := buf.String()

	if !strings.Contains(out, "2: bob@example.com [personal] (set aside: holds carol@example.com's token)") {
		t.Errorf("set-aside row marker missing:\n%s", out)
	}
	if !strings.Contains(out, sentinelNotes[jsonout.UsageSetAside]) {
		t.Errorf("set-aside sentinel note missing:\n%s", out)
	}
	if strings.Contains(out, "1: alice@example.com [personal] (active) (set aside") {
		t.Errorf("the active row is not set aside:\n%s", out)
	}
}
