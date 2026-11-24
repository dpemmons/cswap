// Tests for lockstepUsageWarnings (spec 02§13, issue #117): two slots whose
// usage moves in perfect lockstep are flagged as possibly the same account,
// including slots on a plan with no 5h window (Go-side extension).
package reporting

import (
	"strconv"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// lockstepRows runs lockstepUsageWarnings over slots 1..n holding the given
// lastGood maps, each fresh enough to be decision-grade.
func lockstepRows(lastGoods ...map[string]any) []string {
	age := 10.0
	var infos []AccountInfo
	entries := map[string]usage.UsageEntry{}
	for i, lg := range lastGoods {
		n := i + 1
		infos = append(infos, AccountInfo{Number: n})
		entries[strconv.Itoa(n)] = usage.UsageEntry{LastGood: lg, AgeS: &age}
	}
	return lockstepUsageWarnings(infos, entries)
}

func win(pct float64, resetsAt string) map[string]any {
	w := map[string]any{"pct": pct}
	if resetsAt != "" {
		w["resets_at"] = resetsAt
	}
	return w
}

const (
	reset5h = "2026-10-31T02:50:00.229823+00:00"
	reset7d = "2026-11-05T16:59:59.523980+00:00"
)

func TestLockstepFlagsIdenticalFiveHourAndSevenDay(t *testing.T) {
	lg := map[string]any{"five_hour": win(4, reset5h), "seven_day": win(59, reset7d)}
	got := lockstepRows(lg, lg)
	if len(got) != 1 || !strings.Contains(got[0], "Account-1 and Account-2") {
		t.Fatalf("warnings = %q, want one Account-1/Account-2 warning", got)
	}
}

func TestLockstepSkipsIdleFiveHourWindow(t *testing.T) {
	// A 5h window with nothing scheduled cannot tell two accounts apart, so a
	// row that has one is never compared, even though its 7d matches.
	lg := map[string]any{"five_hour": win(0, ""), "seven_day": win(59, reset7d)}
	if got := lockstepRows(lg, lg); len(got) != 0 {
		t.Fatalf("warnings = %q, want none for idle 5h rows", got)
	}
}

func TestLockstepComparesRowsWithoutFiveHourOnSevenDay(t *testing.T) {
	// A verified Ultra account reports no 5h window at all; two slots holding
	// it are still caught on their 7d window.
	lg := map[string]any{"seven_day": win(69, reset7d)}
	got := lockstepRows(lg, lg)
	if len(got) != 1 || !strings.Contains(got[0], "issue #117") {
		t.Fatalf("warnings = %q, want one lockstep warning", got)
	}
	other := map[string]any{"seven_day": win(70, reset7d)}
	if got := lockstepRows(lg, other); len(got) != 0 {
		t.Fatalf("warnings = %q, want none for differing 7d pct", got)
	}
}

func TestLockstepNeverMatchesFiveHourRowAgainstSevenDayOnlyRow(t *testing.T) {
	withFive := map[string]any{"five_hour": win(4, reset5h), "seven_day": win(69, reset7d)}
	sevenOnly := map[string]any{"seven_day": win(69, reset7d)}
	if got := lockstepRows(withFive, sevenOnly); len(got) != 0 {
		t.Fatalf("warnings = %q, want none across the two row kinds", got)
	}
}
