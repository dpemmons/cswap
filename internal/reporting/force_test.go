// A forced collection fetches the named accounts even when a plain pass would
// serve them from the store, and leaves every other account to the plain rule.
package reporting

import (
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/clock"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

// parkedRow is the state that kept repaired slots on stale numbers for days: a
// 100% reading with a poll plan parked until the window resets.
func parkedRow(email string, now float64) map[string]any {
	return map[string]any{
		"email":            email,
		"organizationUuid": "",
		"lastGood":         map[string]any{"seven_day": map[string]any{"pct": 100.0}},
		"fetchedAt":        now - 400,
		"nextPollAt":       now + 5*86400,
	}
}

func TestCollect_ForcedFetchesParkedAccountsOnly(t *testing.T) {
	clk := testutil.FixedClock(t, fixedNow)
	now := clock.Seconds(clk)
	calls := 0
	s := newStore(t, clk, recordingUsage(&calls, map[string]any{"seven_day": map[string]any{"utilization": 12.0}}))
	writeUsageRows(t, s, map[string]any{
		"1": parkedRow("a@example.com", now),
		"2": parkedRow("b@example.com", now),
	})
	infos := []AccountInfo{
		{Number: 1, Email: "a@example.com", Creds: oauthCreds("at-a", "rt-a", 0)},
		{Number: 2, Email: "b@example.com", Creds: oauthCreds("at-b", "rt-b", 0)},
	}

	if CollectUsageEntries(s, infos, nil); calls != 0 {
		t.Fatalf("precondition: a plain pass fetched %d parked accounts, want 0", calls)
	}

	entries := collectUsageEntries(s, infos, nil, map[string]bool{"1": true})
	if calls != 1 {
		t.Fatalf("forced pass made %d fetches, want 1 (account 1 only)", calls)
	}
	if got := sevenDayPct(t, entries["1"].DecisionValue()); got != 12.0 {
		t.Errorf("account 1 seven_day = %v, want the fresh 12", got)
	}
	if got := sevenDayPct(t, entries["2"].DecisionValue()); got != 100.0 {
		t.Errorf("account 2 seven_day = %v, want its stored 100 (not forced)", got)
	}
}

// A dead token stays a sentinel under force: there is nothing to fetch with.
func TestCollect_ForcedSkipsDeadToken(t *testing.T) {
	clk := testutil.FixedClock(t, fixedNow)
	calls := 0
	s := newStore(t, clk, recordingUsage(&calls, map[string]any{"seven_day": map[string]any{"utilization": 12.0}}))
	writeUsageRows(t, s, map[string]any{
		"1": map[string]any{"email": "a@example.com", "organizationUuid": "", "authDeadStrikes": 1},
	})
	infos := []AccountInfo{{Number: 1, Email: "a@example.com", Creds: oauthCreds("at-a", "rt-a", 0)}}
	collectUsageEntries(s, infos, nil, map[string]bool{"1": true})
	if calls != 0 {
		t.Errorf("forced pass fetched a dead token %d times, want 0", calls)
	}
}

func sevenDayPct(t *testing.T, dv any) float64 {
	t.Helper()
	m, ok := dv.(map[string]any)
	if !ok {
		t.Fatalf("decision value = %#v, want a usage map", dv)
	}
	w, _ := m["seven_day"].(map[string]any)
	got, _ := asFloat(w["pct"])
	return got
}

// Under a store-only fetch set, a forced pass fetches the forced accounts and
// nothing else, even accounts a plain pass would consider due.
func TestCollect_ForcedRespectsStoreOnlyForTheRest(t *testing.T) {
	clk := testutil.FixedClock(t, fixedNow)
	now := clock.Seconds(clk)
	calls := 0
	s := newStore(t, clk, recordingUsage(&calls, map[string]any{"seven_day": map[string]any{"utilization": 12.0}}))
	writeUsageRows(t, s, map[string]any{
		"1": parkedRow("a@example.com", now),
		// Stale and with no plan: due for any network-eligible pass.
		"2": map[string]any{"email": "b@example.com", "organizationUuid": "", "fetchedAt": now - 400,
			"lastGood": map[string]any{"seven_day": map[string]any{"pct": 50.0}}},
	})
	infos := []AccountInfo{
		{Number: 1, Email: "a@example.com", Creds: oauthCreds("at-a", "rt-a", 0)},
		{Number: 2, Email: "b@example.com", Creds: oauthCreds("at-b", "rt-b", 0)},
	}
	collectUsageEntries(s, infos, map[string]bool{}, map[string]bool{"1": true})
	if calls != 1 {
		t.Fatalf("store-only forced pass made %d fetches, want 1 (the forced account only)", calls)
	}
}
