// The refresh keys and menu (DESIGN A27): r refreshes every account from the
// dashboard and the watch page, the highlighted account from the switch screen
// and from watch-while-selecting, and the Refresh usage… submenu does either.
// Each queues a force set that the next pass fetches whatever the store's
// pacing says.

package tui

import (
	"reflect"
	"sort"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func runeKey(r string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(r)} }

// refreshModel has three accounts and a pass already in flight, so a refresh
// request stays queued in forceNext where the test can read it.
func refreshModel(t *testing.T) (*Model, *fakeFacade) {
	t.Helper()
	f := &fakeFacade{snap: snapshotOf("1",
		acct("1", "a@x.com", true, nil), acct("2", "b@x.com", false, nil), acct("3", "c@x.com", false, nil))}
	m := newTestModel(f)
	m.snapshot = f.snap
	m.refreshing = true
	return m, f
}

func queued(m *Model) []string {
	out := make([]string, 0, len(m.forceNext))
	for n := range m.forceNext {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func wantQueued(t *testing.T, m *Model, want ...string) {
	t.Helper()
	if got := queued(m); !reflect.DeepEqual(got, want) {
		t.Fatalf("queued force set = %v, want %v", got, want)
	}
}

func TestRefreshKeyDashboardRefreshesAll(t *testing.T) {
	m, _ := refreshModel(t)
	m.top().(*dashboardScreen).update(m, runeKey("r"))
	wantQueued(t, m, "1", "2", "3")
	if len(m.toasts) != 1 || m.toasts[0].message != "Refreshing usage for all accounts…" {
		t.Fatalf("toasts = %v", m.toasts)
	}
}

func TestRefreshKeyWatchMonitorRefreshesAll(t *testing.T) {
	m, _ := refreshModel(t)
	w := newWatchScreen()
	w.update(m, runeKey("r"))
	wantQueued(t, m, "1", "2", "3")
}

func TestRefreshKeyWatchSelectingRefreshesHighlighted(t *testing.T) {
	m, _ := refreshModel(t)
	w := newWatchScreen()
	w.setSelecting(m, true) // cursor starts on the active account, 1
	w.update(m, runeKey("j"))
	w.update(m, runeKey("r"))
	wantQueued(t, m, "2")
	if m.toasts[len(m.toasts)-1].message != "Refreshing usage for b@x.com…" {
		t.Fatalf("toast = %q", m.toasts[len(m.toasts)-1].message)
	}
}

func TestRefreshKeySwitchScreenRefreshesHighlighted(t *testing.T) {
	m, _ := refreshModel(t)
	s := newSwitchScreen()
	s.onSnapshot(m) // cursor starts on the active account, 1
	s.update(m, runeKey("j"))
	s.update(m, runeKey("r"))
	wantQueued(t, m, "2")
}

func TestRefreshMenuRows(t *testing.T) {
	m, _ := refreshModel(t)
	d := m.top().(*dashboardScreen)
	d.dispatch(m, "refresh-menu")
	var ids []string
	for _, e := range d.currentEntries() {
		ids = append(ids, e.actionID)
	}
	want := []string{"refresh-all", "refresh:1", "refresh:2", "refresh:3", "back"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("refresh submenu = %v, want %v", ids, want)
	}

	d.dispatch(m, "refresh:3")
	wantQueued(t, m, "3")
	if d.topFrame().title != "refresh usage" {
		t.Fatalf("a per-account refresh left the submenu (top = %q)", d.topFrame().title)
	}
	d.dispatch(m, "refresh-all")
	wantQueued(t, m, "1", "2", "3")
}

// A refresh pressed while a pass is in flight runs as soon as that pass lands.
func TestForcedRefreshQueuedDuringPassRunsAfterIt(t *testing.T) {
	m, _ := refreshModel(t)
	m.refreshAccount("2")
	if cmd := m.applySnapshot(m.snapshot); cmd == nil {
		t.Fatal("landing a pass with a refresh queued started nothing")
	}
	if !m.refreshing || len(m.forceNext) != 0 {
		t.Fatalf("queued refresh not started: refreshing=%v queued=%v", m.refreshing, queued(m))
	}
}

// The pass a tick starts carries the queued set to the forced snapshot.
func TestTickRefreshCarriesForceSet(t *testing.T) {
	m, f := refreshModel(t)
	m.refreshing = false
	m.forceNext = map[string]bool{"2": true}
	msg := runCmd(m.tickRefresh())
	if _, ok := msg.(refreshDoneMsg); !ok {
		t.Fatalf("tick ran %T, want a refresh pass", msg)
	}
	if want := [][]string{{"2"}}; !reflect.DeepEqual(f.forcedCalls, want) {
		t.Fatalf("forced calls = %v, want %v", f.forcedCalls, want)
	}
	if len(f.fetchCalls) != 0 {
		t.Fatalf("the forced pass also ran a plain pass: %v", f.fetchCalls)
	}
}

// Unlike the remove and disable frames, the refresh frame keeps the monitor's
// per-account rows: the numbers a refresh changes have to stay on screen.
func TestRefreshFrameKeepsUsageRows(t *testing.T) {
	m, _, d := liveModel(t, "1",
		acct("1", "a@x.com", true, nil),
		acct("2", "b@x.com", false, nil),
	)
	m.height = 60
	d.dispatch(m, "refresh-menu")
	// Once in the monitor's row for account 2, once in the menu row that refreshes it.
	if got := stripANSI(d.view(m)); strings.Count(got, "b@x.com") != 2 {
		t.Fatalf("b@x.com should appear in both the monitor and the menu:\n%s", got)
	}
}
