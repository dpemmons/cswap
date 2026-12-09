// Tests for the set-aside surfaces in the TUI (DESIGN A29). The state arrives
// on reporting.AccountSnapshot (no tui.Facade change): the account card and the
// per-account menu notes carry the "(set aside: holds <owner>'s token)" marker
// in the warning color, and a set-aside slot's sentinel shows no "last seen"
// line, because whatever reading it has is another account's quota.
package tui

import (
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/jsonout"
	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

const setAsideMarkerText = "(set aside: holds owner@x.com's token)"

// TestSetAsideCardMarker: the card names the owner in the warning color; a slot
// that is not set aside carries no marker.
func TestSetAsideCardMarker(t *testing.T) {
	lg := map[string]any{"seven_day": map[string]any{"pct": 40.0}}
	acc := reporting.AccountSnapshot{
		Number: "1", Email: "a@x.com", IsActive: true, SetAside: true, SetAsideOwner: "owner@x.com",
		Usage: usage.UsageEntry{LastGood: lg},
	}
	card := accountCardText(acc, 120, nil, 0)
	found := false
	for _, s := range card.segs {
		if strings.Contains(s.Text, setAsideMarkerText) {
			found = true
			if s.Style.Fg != colSevWarn {
				t.Errorf("set-aside marker color = %q, want SEV_WARN", s.Style.Fg)
			}
		}
	}
	if !found {
		t.Errorf("card has no set-aside marker: %q", card.plain())
	}

	acc.SetAside, acc.SetAsideOwner = false, ""
	if got := accountCardText(acc, 120, nil, 0).plain(); strings.Contains(got, "set aside") {
		t.Errorf("a slot that is not set aside shows the marker: %q", got)
	}
}

// TestSetAsideSentinelHasNoLastSeen: an inactive set-aside card states the
// sentinel note and does not echo the stored reading as "last seen".
func TestSetAsideSentinelHasNoLastSeen(t *testing.T) {
	fetched := 1000.0
	age := 3600.0
	acc := reporting.AccountSnapshot{
		Number: "2", Email: "b@x.com", SetAside: true, SetAsideOwner: "owner@x.com",
		Usage: usage.UsageEntry{
			Sentinel:  jsonout.UsageSetAside,
			LastGood:  map[string]any{"five_hour": map[string]any{"pct": 53.0}},
			FetchedAt: &fetched, AgeS: &age,
		},
	}
	got := accountCardText(acc, 120, nil, 0).plain()
	if !strings.Contains(got, sentinelLabel(jsonout.UsageSetAside)) {
		t.Errorf("card does not state the set-aside sentinel: %q", got)
	}
	if strings.Contains(got, "last seen") {
		t.Errorf("set-aside card shows a last-seen line (another account's quota): %q", got)
	}
}

// TestStateNotesSetAside: the remove and refresh menus mark a set-aside row, in
// the card's order (after active and disabled) and color.
func TestStateNotesSetAside(t *testing.T) {
	notes := stateNotes(reporting.AccountSnapshot{
		Number: "3", Email: "c@x.com", IsActive: true, Disabled: true, SetAside: true, SetAsideOwner: "owner@x.com",
	}, 0)
	if len(notes) != 3 {
		t.Fatalf("notes = %+v, want active, disabled, set aside", notes)
	}
	last := notes[2]
	if last.text != "   "+setAsideMarkerText || last.style.Fg != colSevWarn {
		t.Errorf("set-aside note = %+v", last)
	}
	if got := stateNotes(reporting.AccountSnapshot{Number: "4", Email: "d@x.com"}, 0); len(got) != 0 {
		t.Errorf("plain row has notes: %+v", got)
	}
}
