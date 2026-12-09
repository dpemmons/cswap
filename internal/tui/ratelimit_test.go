// The rate-limited usage surfaces in the TUI (DESIGN A31): the account card's
// note above the last reading, its width ladder, and the refresh keys' toasts
// and submenu note for an account inside the server's Retry-After window. The
// TUI words the window; the store decides (a forced reserve refuses inside
// it), so every refresh here still queues its accounts.

package tui

import (
	"strings"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// rlCard is an account card fixture whose latest recorded fetch was a 429:
// a weekly-only 41% reading two hours old, the server window retryIn seconds
// past now (none when retryIn is 0), and the snapshot's derived RateLimit.
func rlCard(active bool, est *float64, now, retryIn float64, withReading bool) reporting.AccountSnapshot {
	age := 2 * 3600.0
	fetched := now - age
	e := usage.UsageEntry{LastError: "http-429", ConsecutiveFailures: 5}
	if withReading {
		e.LastGood = map[string]any{"seven_day": map[string]any{"pct": 41.0}}
		e.FetchedAt, e.AgeS = &fetched, &age
	}
	if retryIn != 0 {
		until := now + retryIn
		e.RetryAfterUntil = &until
	}
	return reporting.AccountSnapshot{
		Number: "1", Email: "a@x.com", IsActive: active, Switchable: true,
		Usage:     e,
		RateLimit: &reporting.RateLimit{BySessions: active, Estimate: est},
	}
}

func f64(v float64) *float64 { return &v }

// T1: the active card says it is rate-limited by the running sessions, with
// the engine's estimate and the server window, and still draws its bars.
func TestAccountCardRateLimitedActive(t *testing.T) {
	card := accountCardText(rlCard(true, f64(62), testNow, 170, true), 80, nil, testNow).plain()
	if !strings.Contains(card, "\n    rate-limited by your running sessions · estimated ~62% · retry in 3m") {
		t.Fatalf("active rate-limited card lacks the full note:\n%s", card)
	}
	if !strings.Contains(card, barFilled) || !strings.Contains(card, "7d") {
		t.Fatalf("active rate-limited card dropped its bars:\n%s", card)
	}
	if strings.Contains(card, "usage unavailable") {
		t.Fatalf("a rate-limited card read as unavailable:\n%s", card)
	}
}

// T2: with no reading the note stands alone — no "usage unavailable · http-429".
func TestAccountCardRateLimitedNoReading(t *testing.T) {
	card := accountCardText(rlCard(true, nil, testNow, 170, false), 80, nil, testNow).plain()
	if !strings.HasSuffix(card, "\n    rate-limited by your running sessions · retry in 3m") {
		t.Fatalf("no-reading card = %q, want the note as its last line", card)
	}
	if strings.Contains(card, "usage unavailable") || strings.Contains(card, "http-429") {
		t.Fatalf("no-reading card still reads as a failure: %q", card)
	}
}

// T3: a card too narrow for the full note drops the cause, keeping the other
// clauses.
func TestAccountCardRateLimitedShortForm(t *testing.T) {
	card := accountCardText(rlCard(true, f64(62), testNow, 170, true), 50, nil, testNow).plain()
	if !strings.Contains(card, "\n    rate-limited · estimated ~62% · retry in 3m") {
		t.Fatalf("narrow card lacks the short note:\n%s", card)
	}
	if strings.Contains(card, "running sessions") {
		t.Fatalf("narrow card kept the full head:\n%s", card)
	}
}

// T4: an inactive card names the endpoint, not the sessions, and has no
// estimate.
func TestAccountCardRateLimitedInactive(t *testing.T) {
	card := accountCardText(rlCard(false, nil, testNow, 0, true), 80, nil, testNow).plain()
	if !strings.Contains(card, "\n    rate-limited by the usage endpoint") {
		t.Fatalf("inactive card lacks the endpoint note:\n%s", card)
	}
	if strings.Contains(card, "running sessions") || strings.Contains(card, "estimated") || strings.Contains(card, "retry in") {
		t.Fatalf("inactive card without a window has a sessions head, estimate or retry clause:\n%s", card)
	}
}

// windowed puts snapshot account i (0-based) inside a server window retryIn
// seconds past the wall clock, as the TUI's nowSeconds reads it.
func windowed(m *Model, i int, retryIn float64) {
	acc := &m.snapshot.Accounts[i]
	until := float64(time.Now().UnixNano())/1e9 + retryIn
	acc.Usage.LastError = "http-429"
	acc.Usage.RetryAfterUntil = &until
	acc.RateLimit = &reporting.RateLimit{BySessions: acc.IsActive}
}

func lastToast(t *testing.T, m *Model) string {
	t.Helper()
	if len(m.toasts) == 0 {
		t.Fatal("no toast")
	}
	return m.toasts[len(m.toasts)-1].message
}

// T5: r on a windowed account says when to retry instead of promising a
// fetch, and still queues the account — the store refuses it while the window
// holds, and a window lifted since the snapshot must not cost the refresh.
func TestRefreshKeySwitchScreenNotesServerRetryWindow(t *testing.T) {
	m, _ := refreshModel(t)
	windowed(m, 1, 170)
	s := newSwitchScreen()
	s.onSnapshot(m)
	s.update(m, runeKey("j"))
	s.update(m, runeKey("r"))
	if got := lastToast(t, m); got != "b@x.com is rate-limited · retry in 3m" {
		t.Fatalf("toast = %q", got)
	}
	wantQueued(t, m, "2")
}

// T6: the refresh-all toast in each of its variants; every variant queues
// every account.
func TestRefreshAllNotesServerRetryWindow(t *testing.T) {
	cases := []struct {
		name    string
		windows map[int]float64
		want    string
	}{
		{"none", nil, "Refreshing usage for all accounts…"},
		{"one", map[int]float64{1: 170}, "Refreshing usage for all accounts… (skipping b@x.com: retry in 3m)"},
		{"several", map[int]float64{1: 170, 2: 400}, "Refreshing usage for all accounts… (skipping 2 rate-limited accounts)"},
		{"all", map[int]float64{0: 500, 1: 170, 2: 400}, "Every account is rate-limited · retry in 3m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := refreshModel(t)
			for i, in := range tc.windows {
				windowed(m, i, in)
			}
			m.top().(*dashboardScreen).update(m, runeKey("r"))
			if got := lastToast(t, m); got != tc.want {
				t.Fatalf("toast = %q, want %q", got, tc.want)
			}
			wantQueued(t, m, "1", "2", "3")
		})
	}
	t.Run("the only account", func(t *testing.T) {
		m, _ := refreshModel(t)
		m.snapshot = snapshotOf("1", acct("1", "a@x.com", true, nil))
		windowed(m, 0, 170)
		m.top().(*dashboardScreen).update(m, runeKey("r"))
		if got := lastToast(t, m); got != "a@x.com is rate-limited · retry in 3m" {
			t.Fatalf("toast = %q", got)
		}
		wantQueued(t, m, "1")
	})
}

// T7: a 429 whose server window has passed, and a 429 with no window at all
// (cswap's own backoff still running), get the ordinary refresh toast.
func TestRefreshKeyForcesOnceTheServerWindowEnds(t *testing.T) {
	m, _ := refreshModel(t)
	windowed(m, 1, -1)
	c := &m.snapshot.Accounts[2]
	backoff := float64(time.Now().Unix()) + 600
	c.Usage.LastError, c.Usage.BackoffUntil = "http-429", &backoff
	c.RateLimit = &reporting.RateLimit{}

	m.refreshAccount("2")
	if got := lastToast(t, m); got != "Refreshing usage for b@x.com…" {
		t.Fatalf("window elapsed: toast = %q", got)
	}
	m.refreshAccount("3")
	if got := lastToast(t, m); got != "Refreshing usage for c@x.com…" {
		t.Fatalf("no window: toast = %q", got)
	}
	wantQueued(t, m, "2", "3")
}

// T8: the Refresh usage… submenu notes a windowed account's row, and selecting
// it gives the retry toast.
func TestRefreshMenuNotesServerRetryWindow(t *testing.T) {
	m, _ := refreshModel(t)
	windowed(m, 1, 170)
	d := m.top().(*dashboardScreen)
	d.dispatch(m, "refresh-menu")
	var row *menuEntry
	entries := d.currentEntries()
	for i := range entries {
		if entries[i].actionID == "refresh:2" {
			row = &entries[i]
		}
	}
	if row == nil {
		t.Fatal("no refresh:2 row")
	}
	found := false
	for _, n := range row.notes {
		if n.text == "   (rate-limited · retry in 3m)" {
			found = true
		}
	}
	if !found {
		t.Fatalf("refresh:2 notes = %#v, want the rate-limited note", row.notes)
	}
	for _, e := range entries {
		if e.actionID == "refresh:3" {
			for _, n := range e.notes {
				if strings.Contains(n.text, "rate-limited") {
					t.Fatalf("refresh:3 (no window) has a rate-limited note: %#v", e.notes)
				}
			}
		}
	}
	d.dispatch(m, "refresh:2")
	if got := lastToast(t, m); got != "b@x.com is rate-limited · retry in 3m" {
		t.Fatalf("toast = %q", got)
	}
	wantQueued(t, m, "2")
}
