// Tests for the shared-token sentinel in the TUI (DESIGN A29). The sentinel
// arrives on the snapshot's usage entry like any other; the card states it and,
// as for a set-aside slot, shows no "last seen" line, because whose quota the
// stored reading is was never proven.
package tui

import (
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/jsonout"
	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// TestSharedTokenSentinelHasNoLastSeen: an inactive shared-token card states
// the sentinel note and does not echo the stored reading. The same entry under
// token_expired does show it, so the reading is one lastSeenNote would print.
func TestSharedTokenSentinelHasNoLastSeen(t *testing.T) {
	fetched := 1000.0
	age := 3600.0
	acc := reporting.AccountSnapshot{
		Number: "2", Email: "b@x.com",
		Usage: usage.UsageEntry{
			Sentinel:  jsonout.UsageSharedToken,
			LastGood:  map[string]any{"five_hour": map[string]any{"pct": 53.0}},
			FetchedAt: &fetched, AgeS: &age,
		},
	}
	got := accountCardText(acc, 120, nil, 0).plain()
	if note := sentinelNotes[jsonout.UsageSharedToken]; note == "" || !strings.Contains(got, sentinelLabel(jsonout.UsageSharedToken)) {
		t.Errorf("card does not state the shared-token note %q: %q", note, got)
	}
	if strings.Contains(got, "last seen") {
		t.Errorf("shared-token card shows a last-seen line: %q", got)
	}

	acc.Usage.Sentinel = jsonout.UsageTokenExpired
	if got := accountCardText(acc, 120, nil, 0).plain(); !strings.Contains(got, "last seen") {
		t.Errorf("control: token_expired card shows no last-seen line: %q", got)
	}
}
