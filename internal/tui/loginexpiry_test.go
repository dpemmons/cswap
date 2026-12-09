// Tests for the login hard-expiry marker in the TUI (DESIGN A30). The expiry
// arrives on reporting.AccountSnapshot (no tui.Facade change) and is worded by
// AccountSnapshot.LoginExpiryMarker, so the account card and the dashboard's
// menu notes say exactly what `cswap list` says, in the warning color, dated by
// the render clock and windowed by $CSWAP_LOGIN_WARN_DAYS.
package tui

import (
	"strings"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// expiringAt returns a pointer to testNow shifted by d.
func expiringAt(d time.Duration) *time.Time {
	e := unixToTime(testNow).Add(d)
	return &e
}

// TestAccountCardLoginExpiryMarker: the card carries the marker in the warning
// color in both tenses, none for an unknown expiry, and the env window hides
// the expiring marker but not the expired one.
func TestAccountCardLoginExpiryMarker(t *testing.T) {
	t.Setenv(reporting.LoginWarnDaysEnv, "7")
	lg := map[string]any{"seven_day": map[string]any{"pct": 40.0}}
	acc := reporting.AccountSnapshot{
		Number: "2", Email: "b@x.com",
		LoginExpiresAt: expiringAt(3*24*time.Hour + time.Hour),
		Usage:          usage.UsageEntry{LastGood: lg},
	}

	card := accountCardText(acc, 120, nil, testNow)
	found := false
	for _, s := range card.segs {
		if strings.Contains(s.Text, "(login expires in 3d)") {
			found = true
			if s.Style.Fg != colSevWarn {
				t.Errorf("login marker color = %q, want SEV_WARN", s.Style.Fg)
			}
		}
	}
	if !found {
		t.Errorf("card has no expiring-login marker: %q", card.plain())
	}

	acc.LoginExpiresAt = expiringAt(-2 * 24 * time.Hour)
	if got := accountCardText(acc, 120, nil, testNow).plain(); !strings.Contains(got, "(login expired 2d ago)") {
		t.Errorf("card has no expired-login marker: %q", got)
	}

	acc.LoginExpiresAt = nil
	if got := accountCardText(acc, 120, nil, testNow).plain(); strings.Contains(got, "login") {
		t.Errorf("unknown login expiry shows a marker: %q", got)
	}

	t.Setenv(reporting.LoginWarnDaysEnv, "2")
	acc.LoginExpiresAt = expiringAt(3 * 24 * time.Hour)
	if got := accountCardText(acc, 120, nil, testNow).plain(); strings.Contains(got, "login") {
		t.Errorf("a 3-day expiry is marked under a 2-day window: %q", got)
	}
	acc.LoginExpiresAt = expiringAt(-2 * 24 * time.Hour)
	if got := accountCardText(acc, 120, nil, testNow).plain(); !strings.Contains(got, "(login expired 2d ago)") {
		t.Errorf("the window hid the expired marker: %q", got)
	}
}

// TestStateNotesLoginExpiry: the dashboard's per-account menu rows carry the
// login marker last (after active, disabled and set aside), in the warning
// color, and nothing when the expiry is unknown or outside the window.
func TestStateNotesLoginExpiry(t *testing.T) {
	t.Setenv(reporting.LoginWarnDaysEnv, "7")
	acc := reporting.AccountSnapshot{
		Number: "3", Email: "c@x.com", IsActive: true, Disabled: true, SetAside: true, SetAsideOwner: "owner@x.com",
		LoginExpiresAt: expiringAt(5 * time.Hour),
	}
	notes := stateNotes(acc, testNow)
	if len(notes) != 4 {
		t.Fatalf("notes = %+v, want active, disabled, set aside, login", notes)
	}
	if last := notes[3]; last.text != "   (login expires in 5h)" || last.style.Fg != colSevWarn {
		t.Errorf("login note = %+v", last)
	}

	acc.LoginExpiresAt = expiringAt(30 * 24 * time.Hour)
	if got := stateNotes(acc, testNow); len(got) != 3 {
		t.Errorf("a login outside the window adds a note: %+v", got)
	}
	acc.LoginExpiresAt = nil
	if got := stateNotes(acc, testNow); len(got) != 3 {
		t.Errorf("an unknown login expiry adds a note: %+v", got)
	}
}
