// app.go — the bubbletea application shell: the snapshot poll loop, the
// single-flight mutating-action pipeline, the screen stack, and toasts.
//
// Implements spec 09§1 (entry: run/start), 09§2 (app shell: POLL_INTERVAL_S,
// snapshot poll single-flight, worker error routing, mutating actions and
// their exact _action_done dispatch order, account operations, navigation) and
// the concurrency mapping of DESIGN §4 / 09§11.1 (Textual workers → tea.Cmd
// typed messages; single-flight = plain bool fields mutated only on the Update
// goroutine). Deviation #7: mutating ops use structured results, not ANSI
// capture.
package tui

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"git.dpemmons.com/dpemmons/cswap/internal/autoswitch"
	"git.dpemmons.com/dpemmons/cswap/internal/lifecycle"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
)

// pollIntervalS is the main snapshot poll cadence (09§2.1 POLL_INTERVAL_S).
const pollIntervalS = 3 * time.Second

// flashS is how long a just-refreshed row stays highlighted (09§3.5 FLASH_S).
const flashS = 1500 * time.Millisecond

// screen is one entry in the app's screen stack. The top screen receives key
// messages; every screen's view may be rendered (only the top is shown here).
type screen interface {
	update(m *Model, msg tea.Msg) tea.Cmd
	view(m *Model) string
}

// snapshotObserver is a screen that reacts to a fresh AccountsSnapshot
// (Textual's self.watch(app, "snapshot", cb); watch fires immediately on mount
// and on every assignment — 09§3.4/§11.3).
type snapshotObserver interface {
	onSnapshot(m *Model) tea.Cmd
}

// screenExiter is a screen with on_unmount cleanup (the Auto screen).
type screenExiter interface {
	onExit(m *Model) tea.Cmd
}

// screenMounter is a screen with an on_mount step run once when it is pushed
// (the Auto screen's engine/store-only setup).
type screenMounter interface {
	onMount(m *Model) tea.Cmd
}

// toast is one transient notification (Textual's app.notify).
type toast struct {
	id       int
	message  string
	title    string
	severity string // "" | "warning" | "error"
}

// Model is the whole bubbletea application. Single-flight guards (busy,
// refreshing) are plain bools, safe because Update is single-goroutine; the
// I/O goroutines only ever send messages (09§2.3/§11.1).
type Model struct {
	facade    Facade
	newEngine EngineFactory
	source    snapshotSource
	start     string

	snapshot         *reporting.AccountsSnapshot
	busy             bool
	refreshing       bool
	forceNext        map[string]bool // accounts a refresh key queued (DESIGN A27)
	storeOnly        bool
	lastRefreshError string
	thresholdPct     *float64

	stack   []screen
	toasts  []toast
	notices *noticeCollector

	width, height int
	toastSeq      int
	flashSeq      int
	returnCode    int
	quitting      bool
}

// Option customizes the Model at construction.
type Option func(*Model)

// WithEngineFactory injects the auto-switch engine factory (09§4.3). Without
// it, the Auto screen opens but its engine is inert.
func WithEngineFactory(fn EngineFactory) Option { return func(m *Model) { m.newEngine = fn } }

// newModel builds the application model (09§2.1 constructor). threshold_pct is
// loaded once from settings; any load failure falls back to nil (bare except).
func newModel(f Facade, start string, opts ...Option) *Model {
	m := &Model{
		facade:  f,
		source:  snapshotSource{facade: f},
		start:   start,
		notices: &noticeCollector{},
	}
	for _, o := range opts {
		o(m)
	}
	if t := loadThreshold(f.BackupDir()); t != nil {
		m.thresholdPct = t
	}
	// Mount sequence (09§2.2): push the dashboard, then stack Watch when
	// start=="watch" so Esc lands on the dashboard, not exit.
	m.stack = []screen{newDashboardScreen()}
	if start == "watch" {
		m.pushScreen(newWatchScreen())
	}
	return m
}

// Run launches the TUI over a Facade and returns the process exit code (09§1
// run). start is "dashboard" or "watch".
func Run(f Facade, start string, opts ...Option) int {
	m := newModel(f, start, opts...)
	// While bubbletea holds the raw-mode alt-screen, silence the human-output
	// seams the mutating lifecycle ops and the oauth persist-failure path write
	// to; otherwise their stdout text corrupts the display. The facade already
	// returns structured results the TUI renders itself (spec 09§11.4 /
	// Deviation #7), so this printed text is redundant here.
	restore := redirectHumanOutput(m.notices)
	defer restore()
	p := tea.NewProgram(m, tea.WithAltScreen())
	final, err := p.Run()
	if err != nil {
		return 1
	}
	return final.(*Model).returnCode
}

// redirectHumanOutput retargets the package-level human-output seams for the
// duration of a TUI session and returns a closure that restores them. It uses
// each package's RedirectOutput, which swaps the destination atomically, so the
// redirect/restore never races the auto-switch engine goroutine writing a
// warning concurrently (FINDING 5: Engine.Stop does not join its goroutine).
//
// lifecycle output goes to io.Discard: its lines are the human CLI echoes of the
// mutating ops, redundant here because the facade returns structured results the
// TUI renders itself (spec 09§11.4 / Deviation #7) and every lifecycle warning
// also reaches the persistent log. oauth output is NOT discarded (FINDING 6):
// the persist-failure warning is the only user-visible surface for a lost-
// refresh-token condition (04§1.25), so it is routed into notices, whose lines
// the Update goroutine drains into warning toasts.
func redirectHumanOutput(notices *noticeCollector) func() {
	restoreLifecycle := lifecycle.RedirectOutput(io.Discard)
	restoreOAuth := oauth.RedirectOutput(notices)
	return func() {
		restoreOAuth()
		restoreLifecycle()
	}
}

// drainNotices turns any collected human-output warnings (the oauth persist-
// failure line) into warning toasts. Called on the Update goroutine.
func (m *Model) drainNotices() []tea.Cmd {
	if m.notices == nil {
		return nil
	}
	var cmds []tea.Cmd
	for _, line := range m.notices.drain() {
		cmds = append(cmds, m.notify(line, "", "warning"))
	}
	return cmds
}

// Init fires the immediate refresh and arms the periodic poll (09§2.2: the
// interval plus one immediate _tick).
func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.tickRefresh(), pollTickCmd())
}

// Update is the single message dispatcher (09§11.1). App-level messages mutate
// shared state here; key messages route to the top screen.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case pollTickMsg:
		cmds := []tea.Cmd{m.tickRefresh(), pollTickCmd()}
		cmds = append(cmds, m.drainNotices()...)
		return m, tea.Batch(cmds...)

	case refreshDoneMsg:
		return m, m.applySnapshot(msg.snap)

	case actionDoneMsg:
		cmds := append([]tea.Cmd{m.actionDone(msg)}, m.drainNotices()...)
		return m, tea.Batch(cmds...)

	case flashClearMsg:
		return m, m.routeToObservers(msg)

	case toastExpireMsg:
		m.removeToast(msg.id)
		return m, nil

	case engineEventMsg, engineStoppedMsg:
		return m, m.routeEngine(msg)

	case tea.KeyMsg:
		return m, m.top().update(m, msg)
	}
	return m, nil
}

// View renders the top screen, its keybinding footer, and any active toasts.
// The footer bar sits on the last row (with toasts stacked just above it) when
// the terminal height is known; a primary screen supplies its footer bindings
// via footerScreen, while modals — which cover the footer and carry their own
// inline hints — do not.
func (m *Model) View() string {
	if m.quitting {
		return ""
	}
	body := m.top().view(m)
	var bottom []string
	for _, t := range m.toasts {
		bottom = append(bottom, renderToast(t))
	}
	if fs, ok := m.top().(footerScreen); ok {
		bottom = append(bottom, m.renderFooter(fs.footerBindings(m)))
	}
	if len(bottom) == 0 {
		return body
	}
	bottomBlock := strings.Join(bottom, "\n")
	sep := "\n"
	if m.height > 0 {
		if gap := m.height - lipgloss.Height(body) - lipgloss.Height(bottomBlock); gap > 0 {
			sep = strings.Repeat("\n", gap+1)
		}
	}
	return body + sep + bottomBlock
}

// contentHeight is the number of rows a primary screen's body may occupy before
// View's bottom chrome (toasts + footer) would push its top off the alt-screen.
// It equals the terminal height minus the exact height of that bottom block, so
// a screen that caps its flexing region to this value can never overflow. A
// return of -1 means the terminal size is not yet known — screens fall back to
// rendering everything (their pre-size behavior). See viewport.go for the per-
// screen flex/pin discipline that consumes this budget.
func (m *Model) contentHeight() int {
	if m.height <= 0 {
		return -1
	}
	reserved := 0
	for _, t := range m.toasts {
		reserved += lipgloss.Height(renderToast(t))
	}
	if _, ok := m.top().(footerScreen); ok {
		reserved++ // the footer bar is always one row
	}
	h := m.height - reserved
	if h < 0 {
		h = 0
	}
	return h
}

// -- screen stack ------------------------------------------------------------

// top returns the active (top-of-stack) screen.
func (m *Model) top() screen { return m.stack[len(m.stack)-1] }

// pushScreen pushes a screen (Textual push_screen). A snapshotObserver is
// immediately handed the current snapshot (Textual watch init=True).
func (m *Model) pushScreen(s screen) tea.Cmd {
	m.stack = append(m.stack, s)
	var cmds []tea.Cmd
	if mnt, ok := s.(screenMounter); ok {
		if c := mnt.onMount(m); c != nil {
			cmds = append(cmds, c)
		}
	}
	if obs, ok := s.(snapshotObserver); ok && m.snapshot != nil {
		if c := obs.onSnapshot(m); c != nil {
			cmds = append(cmds, c)
		}
	}
	return tea.Batch(cmds...)
}

// popScreen pops the top screen (Textual pop_screen), running its on_unmount if
// it has one. Never pops the last (dashboard) screen.
func (m *Model) popScreen() tea.Cmd {
	if len(m.stack) <= 1 {
		return nil
	}
	top := m.stack[len(m.stack)-1]
	m.stack = m.stack[:len(m.stack)-1]
	if ex, ok := top.(screenExiter); ok {
		return ex.onExit(m)
	}
	return nil
}

// dismissModal pops the current modal and runs an optional follow-up
// (push_screen(modal, callback) → the callback on dismissal).
func (m *Model) dismissModal(after func(m *Model) tea.Cmd) tea.Cmd {
	cmd := m.popScreen()
	if after != nil {
		if a := after(m); a != nil {
			return tea.Batch(cmd, a)
		}
	}
	return cmd
}

// routeToObservers hands a message to every stacked snapshot observer (Textual
// watchers fire regardless of which screen is on top).
func (m *Model) routeToObservers(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	for _, s := range m.stack {
		if obs, ok := s.(interface {
			onMessage(m *Model, msg tea.Msg) tea.Cmd
		}); ok {
			if c := obs.onMessage(m, msg); c != nil {
				cmds = append(cmds, c)
			}
		}
	}
	return tea.Batch(cmds...)
}

// routeEngine hands an engine message to the Auto screen if one is stacked.
func (m *Model) routeEngine(msg tea.Msg) tea.Cmd {
	for _, s := range m.stack {
		if a, ok := s.(*autoScreen); ok {
			return a.onEngineMsg(m, msg)
		}
	}
	return nil
}

// -- snapshot poll loop (09§2.3) ---------------------------------------------

// pollTickCmd re-arms the periodic poll.
func pollTickCmd() tea.Cmd {
	return tea.Tick(pollIntervalS, func(time.Time) tea.Msg { return pollTickMsg{} })
}

// tickRefresh is the _tick body: start a refresh pass unless one is in flight
// (09§2.3). The queued force set is consumed here; a set queued while a pass
// is in flight waits for that pass to land (applySnapshot re-ticks for it).
func (m *Model) tickRefresh() tea.Cmd {
	if m.refreshing {
		return nil
	}
	m.refreshing = true
	force := m.forceNext
	m.forceNext = nil
	return m.refreshCmd(force, m.storeOnly)
}

// refreshCmd runs one blocking snapshot pass off the Update goroutine.
func (m *Model) refreshCmd(force map[string]bool, storeOnly bool) tea.Cmd {
	src := m.source
	return func() tea.Msg {
		return refreshDoneMsg{snap: src.take(force, storeOnly)}
	}
}

// requestRefresh triggers a plain, store-paced pass (09§2.3). A refresh that
// must reach the network whatever the pacing goes through requestForced.
func (m *Model) requestRefresh() tea.Cmd {
	return m.tickRefresh()
}

// requestForced queues accounts to be fetched whatever the store's pacing says
// (DESIGN A27) and triggers a pass; a pass already in flight picks them up when
// it lands.
func (m *Model) requestForced(nums []string) tea.Cmd {
	if m.forceNext == nil {
		m.forceNext = map[string]bool{}
	}
	for _, n := range nums {
		m.forceNext[n] = true
	}
	return m.tickRefresh()
}

// setStoreOnly switches the poller between network-eligible and store-only and
// refreshes immediately (09§2.3, used by the Auto screen).
func (m *Model) setStoreOnly(value bool) tea.Cmd {
	m.storeOnly = value
	return m.requestRefresh()
}

// applySnapshot lands a completed pass and fans it out to observers (09§2.3
// _apply_snapshot + the reactive watch).
func (m *Model) applySnapshot(snap *reporting.AccountsSnapshot) tea.Cmd {
	m.refreshing = false
	m.lastRefreshError = ""
	m.snapshot = snap
	var cmds []tea.Cmd
	if len(m.forceNext) > 0 {
		// A refresh key pressed while this pass was in flight.
		cmds = append(cmds, m.tickRefresh())
	}
	for _, s := range m.stack {
		if obs, ok := s.(snapshotObserver); ok {
			if c := obs.onSnapshot(m); c != nil {
				cmds = append(cmds, c)
			}
		}
	}
	return tea.Batch(cmds...)
}

// -- mutating actions (09§2.6) -----------------------------------------------

// startAction funnels every mutating operation through the single-flight busy
// gate (09§2.6). A second concurrent action is refused with a warning toast.
func (m *Model) startAction(label string, fn func() (map[string]any, error), showOutput bool) tea.Cmd {
	if m.busy {
		return m.notify("Another action is still running", "", "warning")
	}
	m.busy = true
	return func() tea.Msg {
		return actionDoneMsg{label: label, result: runAction(fn), showOutput: showOutput}
	}
}

// actionDone is the exact _action_done dispatch order (09§2.6, load-bearing).
func (m *Model) actionDone(msg actionDoneMsg) tea.Cmd {
	m.busy = false
	cmds := []tea.Cmd{m.requestRefresh()}

	if !msg.result.OK {
		m.pushScreen(&outputModal{title: msg.label + " — failed", output: msg.result.Message})
		return tea.Batch(cmds...)
	}
	payload := msg.result.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	if _, isSwitch := payload["switched"]; isSwitch {
		if truthy(payload["switched"]) {
			target := switchTarget(payload)
			cmds = append(cmds, m.notify("Switched to "+target, "Switch", ""))
		} else {
			reason := reasonString(payload)
			cmds = append(cmds, m.notify(reason, "No switch", "warning"))
		}
		return tea.Batch(cmds...)
	}
	if fl := msg.result.firstLine(); fl != "" && !msg.showOutput {
		cmds = append(cmds, m.notify(fl, "", ""))
	} else {
		// Deviation #7 for showOutput: no captured stdout to display, so a plain
		// completion toast built from the structured result stands in for an output
		// modal over empty text.
		//
		// The same toast now also covers the silent case, which is remove and disable:
		// neither carries a switch payload, neither asks for output, and runAction
		// returns an empty message on success, so both used to succeed with no
		// acknowledgement at all. The list they act on refreshing one poll later is
		// not an acknowledgement — it is a second thing to interpret (issue #3).
		cmds = append(cmds, m.notify(msg.label+" completed", "", ""))
	}
	return tea.Batch(cmds...)
}

// switchTarget builds the "Switched to X" target (09§2.6): to.email, else
// "account <number>".
func switchTarget(payload map[string]any) string {
	to, _ := payload["to"].(map[string]any)
	if to != nil {
		if email, ok := to["email"].(string); ok && email != "" {
			return email
		}
		if num := to["number"]; num != nil {
			// number arrives as a *int (jsonout.AccountRef) for a real switch or
			// a plain int (dry-run refOf); AccountNumberStr renders both, where
			// the naive %v of the local helper printed a *int's pointer address.
			return "account " + autoswitch.AccountNumberStr(num)
		}
	}
	return "account <nil>"
}

// reasonString reads payload.reason, defaulting to "no switch performed".
func reasonString(payload map[string]any) string {
	if r, ok := payload["reason"].(string); ok && r != "" {
		return r
	}
	return "no switch performed"
}

// -- account operations (09§2.7) ---------------------------------------------

// doSwitch switches to a specific account (09§2.7 do_switch).
func (m *Model) doSwitch(number string) tea.Cmd {
	return m.startAction("Switch to account "+number, func() (map[string]any, error) {
		return m.facade.SwitchTo(number, true)
	}, false)
}

// switchBest runs the best-pick strategy (09§2.7 action_switch_best).
func (m *Model) switchBest() tea.Cmd {
	best := "best"
	return m.startAction("Switch (best)", func() (map[string]any, error) {
		return m.facade.Switch(&best, true, nil, nil)
	}, false)
}

// toggleDisabled holds an account out of rotation or returns it, reading the
// direction from the live snapshot (09§2.7 do_toggle_disabled). A number not in
// the snapshot is silently dropped.
func (m *Model) toggleDisabled(number string) tea.Cmd {
	acc := m.accountByNumber(number)
	if acc == nil {
		return nil
	}
	target := !acc.Disabled
	verb := "Enable"
	if target {
		verb = "Disable"
	}
	return m.startAction(fmt.Sprintf("%s account %s", verb, number), func() (map[string]any, error) {
		return nil, m.facade.SetAccountDisabled(number, target)
	}, false)
}

// confirmRemove pushes the remove-confirmation modal (09§2.7) for an account read
// from the live snapshot, and re-checks that account's identity before firing.
func (m *Model) confirmRemove(acc reporting.AccountSnapshot) tea.Cmd {
	number, email, orgUUID := acc.Number, acc.Email, acc.OrgUUID
	return m.pushScreen(&confirmModal{
		title:    "Remove account",
		yesLabel: "Remove",
		focusYes: true,
		message: fmt.Sprintf("Remove account %s (%s)?\n\nIts stored credentials and config backup are deleted.",
			number, email),
		onDone: func(m *Model, confirmed bool) tea.Cmd {
			if !confirmed {
				return nil
			}
			// The identity the user agreed to, re-checked against the roster as it is
			// now. The poll keeps running while the modal is up — Update handles
			// pollTickMsg whatever screen is top — so the sentence on screen can go
			// stale before it is answered, and a slot is re-fillable. The test is the
			// composite (email, organizationUuid), the same one
			// lifecycle.RemoveAccount applies under its own lock and for the same
			// reason: an email alone cannot tell two same-email accounts apart
			// (issue #2).
			live := m.accountByNumber(number)
			switch {
			case live == nil:
				return m.vanishedToast(number)
			case live.Email != email || live.OrgUUID != orgUUID:
				return m.notify(fmt.Sprintf("Account %s is now %s — nothing removed", number, live.Email),
					"Remove account", "warning")
			}
			return m.startAction("Remove account "+number, func() (map[string]any, error) {
				return nil, m.facade.RemoveAccount(number, true)
			}, false)
		},
	})
}

// vanishedToast reports a per-account action whose target left the roster between
// the keypress and the dispatch (issue #2).
func (m *Model) vanishedToast(number string) tea.Cmd {
	return m.notify("Account "+number+" is no longer managed", "", "warning")
}

// addCurrent pushes the add-current-login confirmation (09§2.7).
func (m *Model) addCurrent() tea.Cmd {
	return m.pushScreen(&confirmModal{
		title:    "Add account",
		yesLabel: "Add",
		focusYes: true,
		message: "Back up the current Claude Code login as a managed account?\n\n" +
			"If this account is already managed, its stored credentials are refreshed in place.",
		onDone: func(m *Model, confirmed bool) tea.Cmd {
			if !confirmed {
				return nil
			}
			return m.startAction("Add current login", func() (map[string]any, error) {
				return nil, m.facade.AddAccount(nil, false, nil)
			}, true)
		},
	})
}

// addToken pushes the add-token modal, then handles its form (09§2.7).
func (m *Model) addToken() tea.Cmd {
	return m.pushScreen(&addTokenModal{
		onDone: func(m *Model, form *tokenForm) tea.Cmd {
			if form == nil {
				return nil
			}
			return m.runTokenForm(form)
		},
	})
}

// runTokenForm applies a submitted add-token form, guarding an occupied slot
// with an overwrite confirmation only when a slot was explicitly typed (09§2.7).
func (m *Model) runTokenForm(form *tokenForm) tea.Cmd {
	run := func(m *Model) tea.Cmd {
		var slotArg *string
		if form.Slot != nil {
			s := strconv.Itoa(*form.Slot)
			slotArg = &s
		}
		return m.startAction("Add account from token", func() (map[string]any, error) {
			return nil, m.facade.AddAccountFromToken(form.Token, form.Email, slotArg, true)
		}, true)
	}
	occupant := m.slotOccupant(form.Slot)
	if occupant != "" {
		return m.pushScreen(&confirmModal{
			title:    "Overwrite slot",
			yesLabel: "Overwrite",
			focusYes: true,
			message:  fmt.Sprintf("Slot %d is occupied by %s. Overwrite?", *form.Slot, occupant),
			onDone: func(m *Model, confirmed bool) tea.Cmd {
				if !confirmed {
					return nil
				}
				return run(m)
			},
		})
	}
	return run(m)
}

// slotOccupant returns the email occupying a slot, or "" (09§2.7 _slot_occupant).
// slot nil (unspecified) or a nil snapshot always returns "" (no check).
func (m *Model) slotOccupant(slot *int) string {
	if slot == nil || m.snapshot == nil {
		return ""
	}
	want := strconv.Itoa(*slot)
	for _, acc := range m.snapshot.Accounts {
		if acc.Number == want {
			return acc.Email
		}
	}
	return ""
}

// -- navigation (09§2.8) -----------------------------------------------------

// refreshAll fetches every account's usage now, whatever the store's pacing
// says (DESIGN A27, replacing 09§2.8's action_refresh_full, which was paced
// like any other pass and so could not refresh a parked account). Accounts
// with nothing to fetch with — a dead token, no credentials — keep their
// sentinel, and the store does not fetch an account inside the server's
// Retry-After window of a 429 (DESIGN A31). Every account is still queued:
// the snapshot is seconds old, and a window lifted since must not cost the
// user the refresh; the snapshot only chooses the toast (refreshAllToast).
func (m *Model) refreshAll() tea.Cmd {
	accounts := m.accounts()
	if len(accounts) == 0 {
		return m.requestRefresh()
	}
	nums := make([]string, 0, len(accounts))
	for _, acc := range accounts {
		nums = append(nums, acc.Number)
	}
	return tea.Batch(m.requestForced(nums), m.notify(refreshAllToast(accounts, m.nowSeconds()), "", ""))
}

// refreshAccount fetches one account's usage now (DESIGN A27). An account
// inside the server's Retry-After window is still queued — the store decides
// (DESIGN A31) — but the toast says when to retry instead of promising a fetch.
func (m *Model) refreshAccount(number string) tea.Cmd {
	acc := m.accountByNumber(number)
	if acc == nil {
		return m.vanishedToast(number)
	}
	msg := "Refreshing usage for " + accountName(*acc) + "…"
	if left, waiting := acc.RetryWait(m.nowSeconds()); waiting {
		msg = rateLimitedToast(*acc, left)
	}
	return tea.Batch(m.requestForced([]string{number}), m.notify(msg, "", ""))
}

// rateLimitedToast is the refresh toast for one account inside the server's
// Retry-After window, left seconds from its end (DESIGN A31).
func rateLimitedToast(acc reporting.AccountSnapshot, left float64) string {
	return accountName(acc) + " is rate-limited · " + reporting.RetryIn(left)
}

// refreshAllToast words the refresh-all toast from the snapshot at now
// (DESIGN A31): the plain promise when no account is inside a server
// Retry-After window; the one or k accounts the store will skip otherwise;
// and, when every account is waiting, the soonest retry.
func refreshAllToast(accounts []reporting.AccountSnapshot, now float64) string {
	const base = "Refreshing usage for all accounts…"
	type wait struct {
		acc  reporting.AccountSnapshot
		left float64
	}
	var waiting []wait
	for _, acc := range accounts {
		if left, ok := acc.RetryWait(now); ok {
			waiting = append(waiting, wait{acc, left})
		}
	}
	switch {
	case len(waiting) == 0:
		return base
	case len(waiting) == len(accounts) && len(waiting) == 1:
		return rateLimitedToast(waiting[0].acc, waiting[0].left)
	case len(waiting) == len(accounts):
		soonest := waiting[0].left
		for _, w := range waiting[1:] {
			soonest = math.Min(soonest, w.left)
		}
		return "Every account is rate-limited · " + reporting.RetryIn(soonest)
	case len(waiting) == 1:
		return base + " (skipping " + accountName(waiting[0].acc) + ": " + reporting.RetryIn(waiting[0].left) + ")"
	default:
		return fmt.Sprintf("%s (skipping %d rate-limited accounts)", base, len(waiting))
	}
}

// openAuto pushes the Auto screen unless it is already the top (09§2.8).
func (m *Model) openAuto() tea.Cmd {
	if _, ok := m.top().(*autoScreen); ok {
		return nil
	}
	return m.pushScreen(newAutoScreen())
}

// openWatch pushes a Watch screen unless the top already is one (09§2.8).
func (m *Model) openWatch() tea.Cmd {
	if _, ok := m.top().(*watchScreen); ok {
		return nil
	}
	return m.pushScreen(newWatchScreen())
}

// quit exits the program cleanly (return code 0, 09§1).
func (m *Model) quit() tea.Cmd {
	m.quitting = true
	m.returnCode = 0
	return tea.Quit
}

// -- helpers -----------------------------------------------------------------

// accountByNumber returns the snapshot account with this number, or nil.
func (m *Model) accountByNumber(number string) *reporting.AccountSnapshot {
	if m.snapshot == nil {
		return nil
	}
	for i := range m.snapshot.Accounts {
		if m.snapshot.Accounts[i].Number == number {
			return &m.snapshot.Accounts[i]
		}
	}
	return nil
}

// notify appends a toast and schedules its expiry.
func (m *Model) notify(message, title, severity string) tea.Cmd {
	m.toastSeq++
	id := m.toastSeq
	m.toasts = append(m.toasts, toast{id: id, message: message, title: title, severity: severity})
	return tea.Tick(4*time.Second, func(time.Time) tea.Msg { return toastExpireMsg{id: id} })
}

// removeToast drops a toast by id.
func (m *Model) removeToast(id int) {
	out := m.toasts[:0]
	for _, t := range m.toasts {
		if t.id != id {
			out = append(out, t)
		}
	}
	m.toasts = out
}

// renderToast styles one toast line by severity.
func renderToast(t toast) string {
	color := colForeground
	switch t.severity {
	case "warning":
		color = colSevWarn
	case "error":
		color = colSevCrit
	}
	text := t.message
	if t.title != "" {
		text = t.title + ": " + text
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Render(text)
}

// truthy reports Python truthiness for a JSON value used in switch payloads.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case int:
		return x != 0
	}
	return true
}
