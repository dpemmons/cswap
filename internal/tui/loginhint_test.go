// Tests for the renewal hint on the TUI's needs-login sentinel notes (DESIGN
// A32): an inactive slot's note names `cswap login N` with its own slot number
// and "in another terminal"; the active account's names Claude Code's /login
// then cswap add and never cswap login; and a narrow row sheds the cause, then
// "in another terminal", before the command — on the card, the shared table's
// span row and both per-row layouts.
package tui

import (
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/jsonout"
	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// sentinelAcct is an inactive OAuth slot carrying sentinel.
func sentinelAcct(number, email, sentinel string) reporting.AccountSnapshot {
	return reporting.AccountSnapshot{Number: number, Email: email, Switchable: true, RotationEligible: true,
		Usage: usage.UsageEntry{Sentinel: sentinel}}
}

// cardPlain is the account card at width, ANSI-free.
func cardPlain(acc reporting.AccountSnapshot, width int) string {
	return accountCardText(acc, width, nil, testNow).plain()
}

// TestReloginHintNamesSlotInAnotherTerminal: an inactive re-login slot's card
// names its own slot number and another terminal, with the cause after it.
func TestReloginHintNamesSlotInAnotherTerminal(t *testing.T) {
	acc := sentinelAcct("18", "relogin@x.com", jsonout.UsageReloginRequired)
	want := []string{
		"re-login needed — run cswap login 18 in another terminal (login expired or refresh token dead)",
		"re-login needed — run cswap login 18 in another terminal",
		"re-login needed — run cswap login 18",
	}
	if got := sentinelLadder(acc); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("ladder = %q, want %q", got, want)
	}
	if got := cardPlain(acc, 200); !strings.Contains(got, "⚠ "+want[0]) {
		t.Errorf("wide card does not state %q:\n%s", want[0], got)
	}
}

// TestNoCredentialsHintNamesSlot: an inactive slot with no credentials gets the
// same command; it has no cause to shed.
func TestNoCredentialsHintNamesSlot(t *testing.T) {
	acc := sentinelAcct("7", "nocreds@x.com", jsonout.UsageNoCredentials)
	want := []string{
		"no credentials — run cswap login 7 in another terminal",
		"no credentials — run cswap login 7",
	}
	if got := sentinelLadder(acc); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("ladder = %q, want %q", got, want)
	}
	if got := cardPlain(acc, 200); !strings.Contains(got, want[0]) {
		t.Errorf("card does not state %q:\n%s", want[0], got)
	}
}

// TestSetAsideAndSharedTokenHintNamesSlot: cswap login lists and signs in a
// set-aside or shared-token slot too, so their notes carry the command, their
// explanation kept whole behind it.
func TestSetAsideAndSharedTokenHintNamesSlot(t *testing.T) {
	for _, tc := range []struct{ sentinel, want string }{
		{jsonout.UsageSetAside, "set aside — run cswap login 5 in another terminal (holds another account's token; not fetched or switched to)"},
		{jsonout.UsageSharedToken, "shared token — run cswap login 5 in another terminal (another login holds this token; not fetched or refreshed)"},
	} {
		acc := sentinelAcct("5", "held@x.com", tc.sentinel)
		if got := cardPlain(acc, 200); !strings.Contains(got, tc.want) {
			t.Errorf("%s card does not state %q:\n%s", tc.sentinel, tc.want, got)
		}
	}
}

// TestActiveAccountNeverSuggestsCswapLogin: cswap login refuses the active
// account, so its note names Claude Code's /login then cswap add — at every
// width, on every rung.
func TestActiveAccountNeverSuggestsCswapLogin(t *testing.T) {
	relogin := sentinelAcct("1", "active@x.com", jsonout.UsageReloginRequired)
	relogin.IsActive = true
	nocreds := sentinelAcct("1", "active@x.com", jsonout.UsageNoCredentials)
	nocreds.IsActive = true
	for _, tc := range []struct {
		acc  reporting.AccountSnapshot
		want string
	}{
		{relogin, "re-login needed — /login in Claude Code, then cswap add (login expired or refresh token dead)"},
		{nocreds, "no credentials — /login in Claude Code, then cswap add"},
	} {
		for _, rung := range sentinelLadder(tc.acc) {
			if strings.Contains(rung, "cswap login") || strings.Contains(rung, "another terminal") {
				t.Errorf("active %s rung %q suggests cswap login", tc.acc.Usage.Sentinel, rung)
			}
		}
		if got := cardPlain(tc.acc, 200); !strings.Contains(got, tc.want) {
			t.Errorf("active card does not state %q:\n%s", tc.want, got)
		}
		for width := 1; width <= 200; width++ {
			if got := cardPlain(tc.acc, width); strings.Contains(got, "cswap login") {
				t.Fatalf("at width %d the active card suggests cswap login:\n%s", width, got)
			}
		}
	}
}

// TestAPIKeySlotGetsNoLoginHint: cswap login refuses an API-key account, so an
// API-key slot with no credentials names no command.
func TestAPIKeySlotGetsNoLoginHint(t *testing.T) {
	acc := sentinelAcct("4", "key@x.com", jsonout.UsageNoCredentials)
	acc.Kind = "api_key"
	if got := sentinelLadder(acc); len(got) != 1 || got[0] != sentinelLabel(jsonout.UsageNoCredentials) {
		t.Errorf("API-key slot ladder = %q, want the bare %q", got, sentinelLabel(jsonout.UsageNoCredentials))
	}
}

// TestReloginHintNarrowCardShedsCauseFirst: on a narrow card the cause goes
// first, then "in another terminal"; the command stays.
func TestReloginHintNarrowCardShedsCauseFirst(t *testing.T) {
	acc := sentinelAcct("18", "relogin@x.com", jsonout.UsageReloginRequired)
	ladder := sentinelLadder(acc)
	// The note line is "    ⚠ " (6 or 7 columns) + the note; the rungs are 94,
	// 56 and 36 columns.
	for _, tc := range []struct {
		width int
		want  string
	}{{120, ladder[0]}, {80, ladder[1]}, {50, ladder[2]}} {
		got := cardPlain(acc, tc.width)
		if !strings.HasSuffix(got, "⚠ "+tc.want) {
			t.Errorf("at width %d the card's note line is not %q:\n%s", tc.width, tc.want, got)
		}
	}
}

// TestReloginHintNarrowSpanKeepsIdentityAndCommand: on the shared table a
// narrow span row draws a narrower rung WHOLE beside its whole identity rather
// than cutting the widest rung into a narrowed identity; only the narrowest
// rung is ever cut. Swept on both surfaces.
func TestReloginHintNarrowSpanKeepsIdentityAndCommand(t *testing.T) {
	acc := sentinelAcct("18", "relogin@x.com", jsonout.UsageReloginRequired)
	ladder := sentinelLadder(acc)
	monitorRows := []tableRow{monitorRow(monitorAcct("2", "windows@x.com", windows(10, 20))), monitorRow(acc)}
	panelRows := candidateTableRows(panelEntriesOf(&reporting.AccountsSnapshot{ActiveNumber: "1",
		Accounts: []reporting.AccountSnapshot{candAcct("2", "windows@x.com", windows(10, 20)), acc}}, nil, nil))
	for _, surface := range []struct {
		what string
		rows []tableRow
		opts tableOpts
	}{{"the accounts monitor", monitorRows, monitorTableOpts}, {"the Next best panel", panelRows, candidateTableOpts}} {
		sawNarrower := false
		for width := 1; width <= 200; width++ {
			tbl, ok := renderWindowTable(surface.rows, width, testNow, surface.opts)
			if !ok {
				continue
			}
			line := stripANSI(tbl.Lines[1].render())
			i := strings.Index(line, "re-login")
			if i < 0 {
				t.Fatalf("%s at width %d: the span row states no reason: %q", surface.what, width, line)
			}
			msg := line[i:]
			assertLadderTruncation(t, surface.what+" span", msg, ladder, width)
			// The middle rung is drawn only where it fits beside the whole identity;
			// the narrowest is the one rung that may narrow it.
			if msg == ladder[1] {
				sawNarrower = true
				if !strings.Contains(line, "relogin@x.com") {
					t.Fatalf("%s at width %d: rung %q drawn with a cut identity: %q", surface.what, width, msg, line)
				}
			}
		}
		if !sawNarrower {
			t.Fatalf("%s: no width drew the middle rung; the sweep proves nothing", surface.what)
		}
	}
}

// TestReloginHintNarrowPanelRowKeepsEmailAndCommand: the panel's per-row label
// row chooses its rung against the whole email, as the table does: a width that
// holds the middle rung beside the email draws both whole.
func TestReloginHintNarrowPanelRowKeepsEmailAndCommand(t *testing.T) {
	acc := sentinelAcct("18", "relogin@x.com", jsonout.UsageReloginRequired)
	ladder := sentinelLadder(acc)
	// "  18  " + "relogin@x.com" + "  " is 21 columns; 21 + the middle rung (56)
	// = 77 fits at 90, the widest (94) would not.
	line, _ := candidateLadderRowPriced("18", "relogin@x.com", ladder, colMuted, 90)
	email, label := rowParts(t, panelRowOf(t, line, "18"), "18")
	if email != "relogin@x.com" || label != ladder[1] {
		t.Errorf("panel row at 90 = %q + %q, want the whole email and %q", email, label, ladder[1])
	}
}

// TestReloginHintNarrowMiniLineKeepsCommand: the monitor's per-row mini line
// draws the widest rung that fits whole rather than cutting the widest.
func TestReloginHintNarrowMiniLineKeepsCommand(t *testing.T) {
	acc := sentinelAcct("18", "relogin@x.com", jsonout.UsageReloginRequired)
	ladder := sentinelLadder(acc)
	// "18  " + "relogin@x.com  [personal]" + "   " is 32 columns; 32 + 56 = 88
	// fits at 100, 32 + 94 would not.
	mini := stripANSI(miniAccountText(acc, 100, testNow).render())
	if !strings.HasSuffix(mini, ladder[1]) || !strings.Contains(mini, "relogin@x.com") {
		t.Errorf("mini line at 100 = %q, want the whole identity and %q", mini, ladder[1])
	}
}
