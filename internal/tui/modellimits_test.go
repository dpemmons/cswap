// modellimits_test.go — the auto screen's per-model limit toggle (DESIGN A34):
// the m key SAVES autoswitch.model ("all" on, unset off), rebuilds the engine
// in its current mode on the new model axis while keeping any session threshold
// override, leaves everything unchanged when the write fails, and states the
// toggle's state on the summary line and in the footer. Every settings write
// lands in a t.TempDir() backup root.
package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
	"git.dpemmons.com/dpemmons/cswap/internal/settings"
)

// pressM is the real "m" keypress, dispatched through the screen's update so
// the binding itself is exercised.
func pressM(m *Model, a *autoScreen) tea.Cmd {
	return a.update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
}

// mountAuto opens the auto screen over a temp backup root with a recording
// engine factory, optionally seeding settings.json's autoswitch.model first.
func mountAuto(t *testing.T, model string) (*Model, *autoScreen, *engineHost, string) {
	t.Helper()
	dir := t.TempDir()
	if model != "" {
		if _, err := settings.SetSetting(dir, modelLimitsKey, model); err != nil {
			t.Fatalf("seed %s=%q: %v", modelLimitsKey, model, err)
		}
	}
	host := &engineHost{}
	m := newModel(&fakeFacade{backupDir: dir}, "dashboard", WithEngineFactory(host.factory()))
	m.pushScreen(newAutoScreen())
	a := m.top().(*autoScreen)
	if len(host.built) != 1 {
		t.Fatalf("mount must build one engine, built=%d", len(host.built))
	}
	return m, a, host, dir
}

// savedModel reads autoswitch.model back from the temp settings.json: whether
// the key is present in the file, and its effective value.
func savedModel(t *testing.T, dir string) (value any, isSet bool) {
	t.Helper()
	for _, e := range settings.EffectiveSettings(dir) {
		if e.Spec.Dotted() == modelLimitsKey {
			return e.Value, e.IsSet
		}
	}
	t.Fatalf("no %s in EffectiveSettings", modelLimitsKey)
	return nil, false
}

func modelOf(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func lastLog(a *autoScreen) string {
	if len(a.log) == 0 {
		return ""
	}
	return a.log[len(a.log)-1].body
}

func TestModelLimitsToggleOnSavesAllAndRebuildsEngine(t *testing.T) {
	m, a, host, dir := mountAuto(t, "")
	m.snapshot = snapshotOf("1",
		candAcct("1", "active@x", windows(10, 20, scopedWindow{"Fable", 30})))
	m.refreshing = false

	pressM(m, a)

	if v, set := savedModel(t, dir); !set || v != "all" {
		t.Fatalf("settings.json autoswitch.model = %v (set=%v), want \"all\" saved", v, set)
	}
	if got := modelOf(a.settings.Model); got != "all" {
		t.Fatalf("a.settings.Model = %s, want all", got)
	}
	if len(host.built) != 2 {
		t.Fatalf("toggle must rebuild the engine, built=%d", len(host.built))
	}
	if !host.built[0].stopped {
		t.Fatal("the old engine must be stopped")
	}
	if got := modelOf(host.built[1].settingsAt.Model); got != "all" {
		t.Fatalf("rebuilt engine Model = %s, want all", got)
	}
	if !host.built[1].dryRun {
		t.Fatal("a dry-run screen must rebuild a dry-run engine")
	}
	want := "— per-model limits on (saved): switching also when a model's weekly limit (Fable) reaches the threshold —"
	if got := lastLog(a); got != want {
		t.Fatalf("log line = %q, want %q", got, want)
	}
	if !m.refreshing {
		t.Fatal("a saved toggle must request a refresh so at-limit markers re-read the setting")
	}
	// The candidates header reads a.settings.Model on the next render.
	m.snapshot = snapshotOf("1", acct("1", "active@x", true, nil),
		candAcct("2", "c@x", windows(10, 20, scopedWindow{"Fable", 30})))
	if head := a.candidatesText(m.snapshot, 100, testNow).plain(); !strings.Contains(head, "counting 5h, 7d, all models") {
		t.Fatalf("candidates header after toggle = %q, want it counting all models", head)
	}
}

func TestModelLimitsToggleOffUnsets(t *testing.T) {
	m, a, host, dir := mountAuto(t, "all")
	if !a.modelLimitsOn() {
		t.Fatal("fixture: a saved \"all\" must mount as on")
	}
	pressM(m, a)
	if v, set := savedModel(t, dir); set || v != nil {
		t.Fatalf("settings.json autoswitch.model = %v (set=%v), want the key removed", v, set)
	}
	if a.settings.Model != nil {
		t.Fatalf("a.settings.Model = %s, want nil", modelOf(a.settings.Model))
	}
	if len(host.built) != 2 || host.built[1].settingsAt.Model != nil {
		t.Fatalf("rebuilt engine must run on the account-wide axis, built=%d", len(host.built))
	}
	want := "— per-model limits off (saved): switching on account-wide 5h/7d only —"
	if got := lastLog(a); got != want {
		t.Fatalf("log line = %q, want %q", got, want)
	}
}

// A configured name list counts as ON: the first press turns it OFF (unset),
// the second writes "all" — never back to the list (DESIGN A34).
func TestModelLimitsToggleFromNamedList(t *testing.T) {
	m, a, host, dir := mountAuto(t, "Fable,Opus")
	if !a.modelLimitsOn() {
		t.Fatal("a configured name list must read as on")
	}
	pressM(m, a)
	if _, set := savedModel(t, dir); set {
		t.Fatal("first press from a name list must unset autoswitch.model")
	}
	if a.settings.Model != nil || host.built[1].settingsAt.Model != nil {
		t.Fatalf("first press: settings=%s engine=%s, want both nil",
			modelOf(a.settings.Model), modelOf(host.built[1].settingsAt.Model))
	}
	pressM(m, a)
	if v, set := savedModel(t, dir); !set || v != "all" {
		t.Fatalf("second press saved %v (set=%v), want \"all\"", v, set)
	}
	if len(host.built) != 3 || modelOf(host.built[2].settingsAt.Model) != "all" {
		t.Fatalf("second press must rebuild on \"all\", built=%d", len(host.built))
	}
}

func TestModelLimitsSaveFailureChangesNothing(t *testing.T) {
	cases := []struct {
		name  string
		model *string // in-memory state before the press
	}{
		{"turning on", nil},
		{"turning off", modelPtr("all")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, a, host, dir := mountAuto(t, "")
			// A corrupt settings.json makes the strict write path refuse
			// (settings' readRawForWrite), as settings' own tests force it.
			path := filepath.Join(dir, settings.Filename)
			const corrupt = "{not json"
			if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
				t.Fatal(err)
			}
			a.settings.Model = tc.model
			m.refreshing = false
			toasts := len(m.toasts)

			pressM(m, a)

			if modelOf(a.settings.Model) != modelOf(tc.model) {
				t.Fatalf("a.settings.Model = %s after a failed save, want %s unchanged",
					modelOf(a.settings.Model), modelOf(tc.model))
			}
			if len(host.built) != 1 || host.built[0].stopped {
				t.Fatalf("a failed save must not touch the engine, built=%d stopped=%v",
					len(host.built), host.built[0].stopped)
			}
			if got := lastLog(a); !strings.Contains(got, "per-model limits unchanged: could not save autoswitch.model") {
				t.Fatalf("log line = %q, want the save error", got)
			}
			if len(m.toasts) != toasts+1 || m.toasts[len(m.toasts)-1].severity != "error" {
				t.Fatalf("a failed save must raise one error toast, toasts=%+v", m.toasts)
			}
			if m.refreshing {
				t.Fatal("a failed save must not request a refresh")
			}
			if b, _ := os.ReadFile(path); string(b) != corrupt {
				t.Fatalf("settings.json rewritten to %q, want it untouched", b)
			}
		})
	}
}

// The session threshold (adjust in progress) survives the rebuild and is never
// written; the toggle ends the adjust first (DESIGN A34, 09§4.5).
func TestModelLimitsToggleKeepsSessionThreshold(t *testing.T) {
	m, a, host, dir := mountAuto(t, "")
	a.adjustThreshold(m)
	a.thresholdStep(m, 5) // 90 → 95, still adjusting
	pressM(m, a)
	if !a.adjusting || len(host.built) != 1 || a.settings.Model != nil {
		t.Fatalf("m while adjusting must be inert (adjusting=%v built=%d model=%v)", a.adjusting, len(host.built), a.settings.Model)
	}
	a.endAdjust(m)
	pressM(m, a)
	if a.settings.Threshold != 95 {
		t.Fatalf("session threshold = %v, want 95", a.settings.Threshold)
	}
	if len(host.built) != 2 || host.built[1].settingsAt.Threshold != 95 {
		t.Fatalf("rebuilt engine must carry the session threshold 95, built=%d", len(host.built))
	}
	if m.thresholdPct == nil || *m.thresholdPct != 95 {
		t.Fatalf("app threshold tick = %v, want 95", m.thresholdPct)
	}
	for _, e := range settings.EffectiveSettings(dir) {
		if e.Spec.Dotted() == "autoswitch.threshold" && e.IsSet {
			t.Fatalf("the session threshold must never be saved, file has %v", e.Value)
		}
	}
	if got := a.summaryText(nil, 0).plain(); !strings.Contains(got, "threshold 95% (session)") {
		t.Fatalf("summary = %q, want the session threshold still marked", got)
	}
}

func TestModelLimitsToggleWhileLiveStaysLive(t *testing.T) {
	m, a, host, _ := mountAuto(t, "")
	a.restartEngine(m, false) // as a confirmed "Go live" does
	pressM(m, a)
	if len(host.built) != 3 {
		t.Fatalf("built=%d, want mount + live + toggle", len(host.built))
	}
	if host.built[2].dryRun || a.dryRun {
		t.Fatal("toggling while LIVE must rebuild a live engine")
	}
}

// With no engine in the build the toggle still saves and updates the display.
func TestModelLimitsToggleWithoutEngine(t *testing.T) {
	dir := t.TempDir()
	m := newModel(&fakeFacade{backupDir: dir}, "dashboard")
	m.pushScreen(newAutoScreen())
	a := m.top().(*autoScreen)
	lines := len(a.log)
	pressM(m, a)
	if v, set := savedModel(t, dir); !set || v != "all" {
		t.Fatalf("saved %v (set=%v), want \"all\"", v, set)
	}
	if modelOf(a.settings.Model) != "all" || a.engine != nil {
		t.Fatalf("settings=%s engine=%v, want all and no engine", modelOf(a.settings.Model), a.engine)
	}
	if len(a.log) != lines+1 {
		t.Fatalf("want exactly the toggle line logged (no engine restart lines), got %v", a.log[lines:])
	}
	if !strings.Contains(a.summaryText(nil, 0).plain(), "model limits on") {
		t.Fatal("summary must show the new state")
	}
}

func TestSummaryTextModelLimitsState(t *testing.T) {
	a := newAutoScreen()
	a.settings = settings.Default()
	if got := a.summaryText(nil, 0).plain(); !strings.Contains(got, " · model limits off") {
		t.Fatalf("default summary = %q, want ' · model limits off'", got)
	}
	snap := snapshotOf("1", candAcct("2", "c@x", windows(10, 20, scopedWindow{"Fable", 30})))
	a.settings.Model = modelPtr("all")
	full := a.summaryText(snap, 0).plain()
	if want := "auto-switch · threshold 90% · model limits on (Fable) · poll every 60s"; full != want {
		t.Fatalf("summary = %q, want %q", full, want)
	}
	// "all" with nothing polled: generic wording, no empty parenthetical.
	if got := a.summaryText(nil, 0).plain(); !strings.Contains(got, " · model limits on · ") {
		t.Fatalf("unpolled summary = %q, want a bare 'model limits on'", got)
	}
	// An explicit list with nothing polled names the configured models.
	a.settings.Model = modelPtr("Fable,Opus")
	if got := a.summaryText(nil, 0).plain(); !strings.Contains(got, "model limits on (Fable, Opus)") {
		t.Fatalf("list summary = %q, want the configured names", got)
	}
	// Narrow: the names go first, then the line is cut — never wrapped — and the
	// state, which precedes the poll cadence, survives the cut.
	a.settings.Model = modelPtr("all")
	narrow := a.summaryText(snap, 50).plain()
	if w := lipgloss.Width(narrow); w > 50 {
		t.Fatalf("summary at 50 = %q (%d columns), want <= 50", narrow, w)
	}
	if !strings.Contains(narrow, "model limits on") || strings.Contains(narrow, "(") {
		t.Fatalf("summary at 50 = %q, want the state kept and the names shed", narrow)
	}
	// At the short wording's own width the names are shed and nothing is cut.
	short := "auto-switch · threshold 90% · model limits on · poll every 60s"
	if got := a.summaryText(snap, lipgloss.Width(short)).plain(); got != short {
		t.Fatalf("summary at %d = %q, want %q", lipgloss.Width(short), got, short)
	}
	if fits := a.summaryText(snap, lipgloss.Width(full)).plain(); fits != full {
		t.Fatalf("summary at its own width = %q, want the full wording %q", fits, full)
	}
}

// The rendered auto view states the state on its summary line and never wraps it.
func TestAutoViewSummaryLineFitsWidth(t *testing.T) {
	m := newTestModel(&fakeFacade{})
	m.height, m.width = 40, 60
	a := newAutoScreen()
	a.settings = settings.Default()
	a.settings.Model = modelPtr("all")
	a.dryRun = true
	line := viewLine(t, a.view(m), "auto-switch")
	if w := lipgloss.Width(line); w > 60 {
		t.Fatalf("summary line %q is %d columns, want <= 60", line, w)
	}
	if !strings.Contains(line, "model limits on") {
		t.Fatalf("summary line %q, want the model-limits state", line)
	}
}

// On a terminal narrower than the mode badge the summary still gets a
// one-column budget (cut, never unbounded), so the line cannot run on.
func TestAutoViewSummaryTinyWidthStaysCut(t *testing.T) {
	m := newTestModel(&fakeFacade{})
	m.height, m.width = 40, 8
	a := newAutoScreen()
	a.settings = settings.Default()
	a.dryRun = true
	line := viewLine(t, a.view(m), "DRY-RUN")
	if w := lipgloss.Width(line); w > lipgloss.Width(" DRY-RUN "+"  ")+1 {
		t.Fatalf("tiny-width summary line %q is %d columns, want the badge plus at most 1", line, w)
	}
}

func TestFooterAutoShowsModelLimitsBinding(t *testing.T) {
	m := newTestModel(&fakeFacade{})
	a := newAutoScreen()
	mustContain(t, footerText(a.footerBindings(m), wideFooter).plain(), "m Model limits")
	a.adjusting = true
	mustOmit(t, footerText(a.footerBindings(m), wideFooter).plain(), "m Model limits")
}

// At 80 columns (also the unknown-size fallback) the footer keeps esc Back,
// uncut, both idle and while adjusting the threshold.
func TestFooterAutoFits80WithBack(t *testing.T) {
	m := newTestModel(&fakeFacade{})
	a := newAutoScreen()
	for _, adjusting := range []bool{false, true} {
		a.adjusting = adjusting
		got := footerText(a.footerBindings(m), 80).plain()
		if !strings.Contains(got, "esc Back") || strings.Contains(got, footerEllipse) {
			t.Fatalf("adjusting=%v: footer at 80 = %q, want esc Back and no cut", adjusting, got)
		}
	}
}

func TestModelLimitsLogLineFallsBackToGenericWording(t *testing.T) {
	want := "— per-model limits on (saved): switching also when any model's weekly limit reaches the threshold —"
	if got := modelLimitsLogLine(true, nil); got != want {
		t.Fatalf("generic on line = %q, want %q", got, want)
	}
}

// countedScopedNames uses the engine's matcher: only scoped windows the axis
// counts, deduplicated case-insensitively in first-seen order, never 5h/7d.
func TestCountedScopedNames(t *testing.T) {
	snap := &reporting.AccountsSnapshot{Accounts: []reporting.AccountSnapshot{
		candAcct("1", "a@x", windows(1, 2, scopedWindow{"Fable", 3}, scopedWindow{"Opus", 4})),
		candAcct("2", "b@x", windows(1, 2, scopedWindow{"fable", 3}, scopedWindow{"Sonnet", 4})),
		candAcct("3", "c@x", nil),
	}}
	if got := strings.Join(countedScopedNames(snap, []string{"all"}), ","); got != "Fable,Opus,Sonnet" {
		t.Fatalf("all = %q, want Fable,Opus,Sonnet", got)
	}
	if got := strings.Join(countedScopedNames(snap, []string{"opus"}), ","); got != "Opus" {
		t.Fatalf("opus = %q, want Opus", got)
	}
	if got := countedScopedNames(snap, nil); len(got) != 0 {
		t.Fatalf("no models = %v, want none", got)
	}
}
