// login.go — the `cswap login` orchestrator (DESIGN A30).
//
// `cswap login [SLOT|EMAIL|ALIAS]` signs a managed account in again without
// touching the live login. Each round runs `claude auth login` in a throwaway
// sign-in profile (store.LoginDir: its own CLAUDE_CONFIG_DIR and cwd under the
// backup root), reads back the login Claude Code left there with
// directory-explicit readers, checks its identity against what the user asked
// for, and stores it through lifecycle.AddAccountWith with a snapshot source —
// so what the user confirmed is exactly what is saved, the recorded active slot
// never moves, and the live login and running sessions are never read for it
// or written. The profile and its per-directory Keychain items are discarded on
// every path: the deferred Discard, the SIGINT cleanup registry, the SIGHUP /
// SIGTERM handler, and the next interactive run's sweep after a crash.
//
// Untargeted, it offers the needs-login list (reporting.NeedsLogin) as a menu
// and loops until the user quits; with a named target it runs one round. Check,
// WriteCheck and CheckExitCode are `cswap login --check`: the same list, no
// terminal needed, no network.
//
// Identity rules (DESIGN A30), checked after the sign-in and before any write:
//
//   - The live account is refused on every path. Its credential is the live
//     login; recording a second lineage for it would make the next switch-away
//     classify the live login as rotated and write it over the fresh backup.
//   - An identity held by more than one slot is refused.
//   - A named or chosen account signed in as somebody else asks r/a/q: retry,
//     accept this login for its own account instead, or discard it.
//   - A numeric empty slot whose sign-in is already managed elsewhere offers to
//     refresh that account in place, never to move it (that is cswap move).
//   - A sign-in whose identity an API-key account holds is never offered as a
//     refresh of it: an OAuth login cannot replace an API key (add-token does).
//   - A same-email login in a different organization is a new account, and is
//     worded as one.
//
// Locks: nothing is held while claude runs. AddAccountWith takes the roster
// lock itself; this file never calls it inside WithRosterLocked.
package login

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/lifecycle"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/printer"
	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
	"git.dpemmons.com/dpemmons/cswap/internal/session"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// ErrNotAdded is Run's result when nothing was added and the reason has
// already been printed: a named account whose sign-in did not complete or was
// discarded, or a menu session in which a round failed. The CLI exits 1
// without printing anything more.
var ErrNotAdded = errors.New("login: nothing was added")

// CheckExitNeedsLogin is `cswap login --check`'s exit status when at least one
// account needs a login (DESIGN A30 decision 2: 4, shared with doctor's
// "findings remain").
const CheckExitNeedsLogin = 4

// Options are Run's inputs. Store, Runner and Prompter are required; every
// other field has a production default.
type Options struct {
	// Store is the cswap store the login is added to.
	Store *store.Store
	// Runner launches `claude auth login` (NewOSRunner in production).
	Runner Runner
	// Prompter asks the menu and confirmation questions (lifecycle's
	// ActivePrompter in production, so its prompts land where add's do).
	Prompter lifecycle.Prompter
	// Out receives the human output; Err the error lines of a menu round.
	// nil is os.Stdout / os.Stderr.
	Out, Err io.Writer
	// Target is the SLOT|EMAIL|ALIAS argument; "" runs the menu.
	Target string
	// SSO passes --sso through to `claude auth login`.
	SSO bool
	// WarnDays is the login-expiry warn window for the menu (0–90).
	WarnDays int
	// Environ is the environment the child starts from; nil is os.Environ().
	// session.ChildEnv scrubs the auth overrides from it and sets
	// CLAUDE_CONFIG_DIR to the sign-in profile.
	Environ []string
	// Platform is the host platform; Windows is refused.
	Platform platform.Platform
	// SuspendSigint makes the process's SIGINT handler swallow Ctrl-C until
	// the returned resume runs; it brackets each claude child (cli's
	// suspendSigint). nil suspends nothing.
	SuspendSigint func() (resume func())
	// WatchTermination installs the round's SIGHUP/SIGTERM handler; nil is
	// this package's WatchTermination. A test seam.
	WatchTermination func(r Runner, h TermHooks) (stop func())
}

// Run is one interactive `cswap login` (DESIGN A30). It returns nil when the
// run succeeded (a named account was signed in, or the menu was left without
// a failed round), ErrNotAdded when nothing was added and the reason has been
// printed, and a cerr domain error otherwise. The caller must already have
// refused a run without a terminal: Run prompts.
func Run(o Options) error {
	if o.Platform == platform.Windows {
		return cerr.Session("cswap login is not supported on Windows. Sign in with /login in Claude Code, then run 'cswap add'.")
	}
	x := newOrchestrator(o)
	x.sweep()
	bin, err := o.Runner.LookPath("claude")
	if err != nil {
		return cerr.Session("Claude Code ('claude') was not found on PATH. Install it, or add it to PATH, and run cswap login again.")
	}
	x.bin = bin
	if ident := strings.TrimSpace(o.Target); ident != "" {
		t, err := x.resolveTarget(ident)
		if err != nil {
			return err
		}
		added, err := x.round(t)
		if err != nil {
			return err
		}
		if !added {
			return ErrNotAdded
		}
		return nil
	}
	return x.menu()
}

// orchestrator is one Run's state.
type orchestrator struct {
	o      Options
	s      *store.Store
	out    *gatedWriter
	err    *gatedWriter
	prompt lifecycle.Prompter
	bin    string

	silenceOnce sync.Once
}

func newOrchestrator(o Options) *orchestrator {
	out, errw := o.Out, o.Err
	if out == nil {
		out = os.Stdout
	}
	if errw == nil {
		errw = os.Stderr
	}
	if o.Environ == nil {
		o.Environ = os.Environ()
	}
	if o.WatchTermination == nil {
		o.WatchTermination = WatchTermination
	}
	return &orchestrator{
		o:      o,
		s:      o.Store,
		out:    &gatedWriter{w: out},
		err:    &gatedWriter{w: errw},
		prompt: o.Prompter,
	}
}

// gatedWriter is a writer the SIGHUP/SIGTERM handler can silence: once off,
// every write is dropped (DESIGN A30: stop prompting and printing).
type gatedWriter struct {
	w   io.Writer
	off atomic.Bool
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	if g.off.Load() {
		return len(p), nil
	}
	return g.w.Write(p)
}

// silence is the termination handler's StepSilence: this run's output and
// lifecycle's human output (where prompts are written) go quiet for good —
// the handler exits the process next.
func (x *orchestrator) silence() {
	x.silenceOnce.Do(func() {
		x.out.off.Store(true)
		x.err.off.Store(true)
		_ = lifecycle.RedirectOutput(io.Discard)
	})
}

// terminating reports whether the SIGHUP/SIGTERM handler has started: its
// first step (silence) runs before SIGTERM is forwarded to claude, so a child
// that exited because of it is always seen here as terminating.
func (x *orchestrator) terminating() bool { return x.out.off.Load() }

func (x *orchestrator) println(s string) { fmt.Fprintln(x.out, s) }
func (x *orchestrator) warn(s string)    { fmt.Fprintln(x.out, printer.Yellowed(s)) }
func (x *orchestrator) dim(s string)     { fmt.Fprintln(x.out, printer.Dimmed(s)) }
func (x *orchestrator) now() time.Time   { return x.s.Clk.Now() }

// errorLine prints a failed menu round's error; a named run returns it to the
// CLI instead.
func (x *orchestrator) errorLine(err error) { fmt.Fprintln(x.err, "Error: "+err.Error()) }

// ask prompts once; ok=false on EOF or interrupt.
func (x *orchestrator) ask(msg string) (string, bool) {
	ans, ok := x.prompt.Prompt(msg)
	if !ok {
		x.println("")
	}
	return strings.ToLower(strings.TrimSpace(ans)), ok
}

// confirm asks a yes/no question; an empty answer takes def, EOF is no.
func (x *orchestrator) confirm(msg string, def bool) bool {
	ans, ok := x.ask(msg)
	switch {
	case !ok:
		return false
	case ans == "":
		return def
	default:
		return ans == "y" || ans == "yes"
	}
}

// sweep discards the sign-in profiles a crashed or killed cswap login left
// behind (DESIGN A30 decision 9: discarded, never offered for adding).
func (x *orchestrator) sweep() {
	n, err := x.s.SweepLoginDirs()
	if n > 0 {
		noun := "profile"
		if n != 1 {
			noun = "profiles"
		}
		x.dim(fmt.Sprintf("Discarded %d leftover sign-in %s from an interrupted cswap login.", n, noun))
	}
	if err != nil {
		x.warn("Could not discard every leftover sign-in profile: " + err.Error())
	}
}

// ---- targets ----------------------------------------------------------------

// targetKind is what a round signs in for.
type targetKind int

const (
	// targetNew is the menu's "n": whichever account the user signs in as.
	targetNew targetKind = iota
	// targetAccount is a managed account (named, or chosen from the menu).
	targetAccount
	// targetEmptySlot is a numeric argument naming a slot with no record.
	targetEmptySlot
)

// target is one round's goal.
type target struct {
	kind                targetKind
	num                 string // the slot (targetAccount, targetEmptySlot)
	email, org, orgName string // targetAccount only
}

// label is "email [org]" for a managed account.
func (t target) label() string { return identityLabel(t.email, t.orgName) }

// identityLabel renders an account as "email [org name]", "personal" for a
// personal account (the add lines' tag).
func identityLabel(email, orgName string) string {
	tag := orgName
	if tag == "" {
		tag = "personal"
	}
	return email + " [" + tag + "]"
}

// resolveTarget resolves the SLOT|EMAIL|ALIAS argument (store.ResolveAccount's
// precedence). A number with no record is a new account for that slot; an
// unknown email or alias is refused, pointing at the menu.
func (x *orchestrator) resolveTarget(ident string) (target, error) {
	data, err := x.s.SequenceMigrated()
	if err != nil {
		return target{}, err
	}
	if isDigits(ident) {
		n, err := strconv.Atoi(ident)
		if err != nil || n < 1 {
			return target{}, cerr.Config("Slot number must be >= 1")
		}
		ident = strconv.Itoa(n)
		if _, held := recordFields(data, ident); !held {
			return target{kind: targetEmptySlot, num: ident}, nil
		}
	}
	num, email, org, err := x.s.ResolveAccount(ident)
	if err != nil {
		var ce *cerr.Error
		if errors.As(err, &ce) && ce.Kind == cerr.KindAccountNotFound {
			return target{}, cerr.AccountNotFound(
				"No account found with identifier: %s. To sign in an account cswap does not manage yet, run 'cswap login' and choose n.", ident)
		}
		return target{}, err
	}
	data, _ = x.s.ReadSequence()
	rec, _ := recordFields(data, num)
	return target{kind: targetAccount, num: num, email: email, org: org, orgName: rec.orgName}, nil
}

// preflight refuses, before claude is launched, a managed target cswap login
// will never sign in: an API-key account, the live account, or an identity
// held by more than one slot.
func (x *orchestrator) preflight(t target) error {
	if t.kind != targetAccount {
		return nil
	}
	data, _ := x.s.ReadSequence()
	if rec, _ := recordFields(data, t.num); rec.kind == "api_key" {
		return cerr.Validation("Account %s (%s) is an API-key account; cswap login signs in OAuth accounts only. Replace its key with 'cswap add-token'.",
			t.num, t.email)
	}
	if x.isLive(t.email, t.org) {
		return liveRefusal(t.num, t.label())
	}
	if slots := x.s.FindAccountSlots(data, t.email, t.org); len(slots) > 1 {
		return duplicateRefusal(t.label(), slots)
	}
	return nil
}

// isLive reports whether (email, org) is the live login's identity — read from
// the untouched environment, at the moment of the check.
func (x *orchestrator) isLive(email, org string) bool {
	le, lo, ok := x.s.GetCurrentAccount()
	return ok && le == email && lo == org
}

// liveRefusal is the refusal for the live account (DESIGN A30 decision 4).
func liveRefusal(num, label string) error {
	switchAway := ""
	if num != "" {
		switchAway = fmt.Sprintf(" (or switch to another account first, then run 'cswap login %s')", num)
	}
	return cerr.Validation("%s is the live login, which cswap login never touches. Renew it with /login in Claude Code, then run 'cswap add'%s. Nothing was saved.",
		label, switchAway)
}

// duplicateRefusal refuses an identity more than one slot holds.
func duplicateRefusal(label string, slots []string) error {
	return cerr.Config("%s is held by more than one account (%s). Remove the duplicate with 'cswap remove' first. Nothing was saved.",
		label, strings.Join(slots, ", "))
}

// ---- the menu ---------------------------------------------------------------

// menu is the untargeted run: offer the needs-login list, run the chosen
// round, and ask for another until the user quits. It returns ErrNotAdded when
// any round failed (each failure was printed as it happened), else nil.
func (x *orchestrator) menu() error {
	var failed bool
	for {
		// A roster that cannot be read is refused, not listed as "No account
		// needs a login": the snapshot below reads it as empty.
		if _, err := x.s.SequenceMigrated(); err != nil {
			return err
		}
		rows := reporting.NeedsLogin(reporting.Snapshot(x.s, map[string]bool{}), x.now(), x.o.WarnDays)
		t, ok := x.choose(rows)
		if !ok {
			break
		}
		if _, err := x.round(t); err != nil {
			x.errorLine(err)
			failed = true
		}
		if !x.confirm("Another login? [y/N] ", false) {
			break
		}
	}
	if failed {
		return ErrNotAdded
	}
	return nil
}

// choose prints the menu and reads a choice: a listed account, n for a new
// account, or q (or EOF) to quit.
func (x *orchestrator) choose(rows []reporting.NeedsLoginRow) (target, bool) {
	var choices []reporting.NeedsLoginRow
	if len(rows) == 0 {
		x.println("No account needs a login.")
	} else {
		x.println("Accounts that need a login:")
		lines, picks := menuLines(rows)
		for _, l := range lines {
			x.println(l)
		}
		choices = picks
	}
	prompt := "Choose n = new account, q = quit: "
	switch len(choices) {
	case 0:
	case 1:
		prompt = "Choose 1, n = new account, q = quit: "
	default:
		prompt = fmt.Sprintf("Choose 1-%d, n = new account, q = quit: ", len(choices))
	}
	for {
		ans, ok := x.ask(prompt)
		if !ok || ans == "q" || ans == "quit" {
			return target{}, false
		}
		if ans == "n" || ans == "new" {
			return target{kind: targetNew}, true
		}
		if i, err := strconv.Atoi(ans); err == nil && i >= 1 && i <= len(choices) {
			a := choices[i-1].Account
			return target{kind: targetAccount, num: a.Number, email: a.Email, org: a.OrgUUID, orgName: a.OrgName}, true
		}
		x.println("Not a choice: " + ans)
	}
}

// menuLines renders the needs-login rows: a loginable row is numbered for the
// choice prompt; the active account is listed with "-" and its renewal
// guidance. It returns the lines and the numbered rows in order.
func menuLines(rows []reporting.NeedsLoginRow) ([]string, []reporting.NeedsLoginRow) {
	numW, labelW := 0, 0
	for _, r := range rows {
		numW = max(numW, len(r.Account.Number))
		labelW = max(labelW, len(identityLabel(r.Account.Email, r.Account.OrgName)))
	}
	var lines []string
	var picks []reporting.NeedsLoginRow
	for _, r := range rows {
		label := identityLabel(r.Account.Email, r.Account.OrgName)
		idx := "-"
		note := r.Note
		if r.Loginable() {
			picks = append(picks, r)
			idx = strconv.Itoa(len(picks)) + ")"
		} else {
			note += " — active account: renew with /login in Claude Code, then 'cswap add'"
		}
		line := fmt.Sprintf("  %-3s %*s  %-*s  %s", idx, numW, r.Account.Number, labelW, label, note)
		lines = append(lines, strings.TrimRight(line, " "))
		if !r.Loginable() {
			indent := strings.Repeat(" ", 2+3+1+numW+2+labelW+2)
			lines = append(lines, indent+fmt.Sprintf("(or switch to another account first, then 'cswap login %s')", r.Account.Number))
		}
	}
	return lines, picks
}

// ---- one round --------------------------------------------------------------

// verdict is how one sign-in attempt ended.
type verdict int

const (
	verdictQuit  verdict = iota // nothing added; the round is over
	verdictRetry                // nothing added; sign in again in a fresh profile
	verdictAdded                // the login was stored
)

// round signs t in, retrying in a fresh profile as often as the user asks.
// added reports whether a login was stored.
func (x *orchestrator) round(t target) (added bool, err error) {
	if err := x.preflight(t); err != nil {
		return false, err
	}
	for {
		v, err := x.attempt(t)
		if err != nil {
			return false, err
		}
		switch v {
		case verdictAdded:
			return true, nil
		case verdictQuit:
			return false, nil
		}
	}
}

// attempt is one sign-in in one fresh profile. The profile is discarded on
// every return path: deferred here, registered for the SIGINT path, and handed
// to the SIGHUP/SIGTERM handler.
func (x *orchestrator) attempt(t target) (verdict, error) {
	d, err := x.s.NewLoginDir()
	if err != nil {
		return verdictQuit, err
	}
	cleanup := lifecycle.RegisterCleanup(func() { _ = d.Discard() })
	defer func() {
		lifecycle.Unregister(cleanup)
		_ = d.Discard()
	}()
	stop := x.o.WatchTermination(x.o.Runner, TermHooks{
		Silence: x.silence,
		Discard: func() {
			_ = d.Discard()
			lifecycle.RunCleanups() // terminal echo, should a prompt have left it off
		},
	})
	defer stop()

	x.announce(t)
	code, err := x.launch(d, t)
	if x.terminating() {
		// A SIGHUP/SIGTERM arrived while claude ran: the handler silenced this
		// run before forwarding SIGTERM to the child, and is discarding the
		// profile and exiting. Nothing past it is read, asked or written
		// (DESIGN A30: stop prompting and printing); the deferred stop waits
		// for the handler, which ends the process.
		return verdictQuit, nil
	}
	if err != nil {
		return verdictQuit, err
	}
	snap, err := d.Read()
	switch {
	case errors.Is(err, store.ErrNoLogin):
		msg := "No login found: the sign-in did not complete"
		if code != 0 {
			msg += fmt.Sprintf(" (claude exited %d)", code)
		}
		x.warn(msg + ". Nothing was saved.")
		if x.confirm("Try again? [y/N] ", false) {
			return verdictRetry, nil
		}
		return verdictQuit, nil
	case err != nil:
		return verdictQuit, err
	}
	if code != 0 {
		x.dim(fmt.Sprintf("claude exited %d, but the sign-in completed.", code))
	}
	x.println("Logged in as " + identityLabel(snap.Email, snap.OrganizationName) + ".")

	plan, v, err := x.decide(t, snap)
	if err != nil || v != verdictAdded {
		return v, err
	}
	return x.add(d, snap, plan)
}

// announce is the text shown before claude starts (DESIGN A30 decision 1).
func (x *orchestrator) announce(t target) {
	who := "a new account"
	switch t.kind {
	case targetAccount:
		who = t.email
	case targetEmptySlot:
		who = "a new account (Account " + t.num + ")"
	}
	x.println("")
	x.println("Opening Claude Code's sign-in for " + who + " in a throwaway profile.")
	x.println("Your live login and running sessions are not touched.")
}

// launch runs `claude auth login` in the profile: --email for a named or
// chosen account, --sso when asked, the auth overrides scrubbed from the
// environment and CLAUDE_CONFIG_DIR set to the profile's cfg, cwd the
// profile's work dir (so a project .claude/ in the user's cwd cannot run hooks
// or MCP servers under the new login). SIGINT is suspended while it runs: the
// child owns the terminal and Ctrl-C is its to handle. The exit code is
// returned for the message only; the profile is always inspected.
func (x *orchestrator) launch(d *store.LoginDir, t target) (int, error) {
	argv := []string{"claude", "auth", "login"}
	if t.kind == targetAccount && t.email != "" {
		argv = append(argv, "--email", t.email)
	}
	if x.o.SSO {
		argv = append(argv, "--sso")
	}
	env := session.ChildEnv(x.o.Environ, d.Cfg)
	code, err := func() (int, error) {
		if x.o.SuspendSigint != nil {
			defer x.o.SuspendSigint()() // resumed even if the runner panics
		}
		return x.o.Runner.Interactive(x.bin, argv, env, d.Work)
	}()
	if err != nil {
		return code, cerr.Session("Could not run claude: %v", err)
	}
	return code, nil
}

// addPlan is what a confirmed login is stored as.
type addPlan struct {
	// refresh is the managed slot refreshed in place ("" for a new account).
	refresh string
	// slot is the empty slot a new account is put in (nil: the next free one).
	slot *int
}

// wantSlot is the slot the identity must hold after a successful add, or ""
// when any slot will do.
func (p addPlan) wantSlot() string {
	if p.refresh != "" {
		return p.refresh
	}
	if p.slot != nil {
		return strconv.Itoa(*p.slot)
	}
	return ""
}

// decide applies the identity rules to the captured login (DESIGN A30) and
// returns how to store it. verdictAdded means "proceed to add"; retry and quit
// end the attempt with nothing written.
func (x *orchestrator) decide(t target, snap store.LoginSnapshot) (addPlan, verdict, error) {
	email, org := snap.Email, snap.OrganizationUUID
	label := identityLabel(email, snap.OrganizationName)
	data, err := x.s.SequenceMigrated()
	if err != nil {
		return addPlan{}, verdictQuit, err
	}
	slots := x.s.FindAccountSlots(data, email, org)

	if x.isLive(email, org) {
		held := ""
		if len(slots) == 1 {
			held = slots[0]
		}
		return addPlan{}, verdictQuit, liveRefusal(held, label)
	}
	if len(slots) > 1 {
		return addPlan{}, verdictQuit, duplicateRefusal(label, slots)
	}
	managed := ""
	if len(slots) == 1 {
		managed = slots[0]
	}
	// An API-key account holding this identity is never offered as a refresh:
	// the add would refuse it (an OAuth login cannot replace an API key).
	managedRec, _ := recordFields(data, managed)
	managedAPIKey := managed != "" && managedRec.kind == "api_key"

	if t.kind == targetAccount {
		if email == t.email && org == t.org {
			return addPlan{refresh: t.num}, verdictAdded, nil
		}
		return x.mismatch(t, label, email, managed, managedAPIKey, data)
	}
	// Signing in a new account (menu n, or a numeric empty slot), the only
	// store for an identity an API-key account holds would be that refresh.
	if managedAPIKey {
		return addPlan{}, verdictQuit, apiKeyHeldRefusal(label, managed)
	}
	switch t.kind {
	case targetEmptySlot:
		if managed != "" {
			x.println(fmt.Sprintf("%s is already Account %s. cswap login does not move accounts; to put it in slot %s afterwards, run 'cswap move %s %s'.",
				label, managed, t.num, managed, t.num))
			x.println("  a) refresh Account " + managed + " with this login")
			x.println("  q) discard this login and quit") // a named run: q ends the command
			if x.pick("Choose a or q: ", "a", "q") == "a" {
				return addPlan{refresh: managed}, verdictAdded, nil
			}
			return addPlan{}, verdictQuit, nil
		}
		x.noteOtherOrg(email, org, data)
		if !x.confirm(fmt.Sprintf("Add %s as Account %s? [Y/n] ", label, t.num), true) {
			x.dim("Discarded this login. Nothing was saved.")
			return addPlan{}, verdictQuit, nil
		}
		n, _ := strconv.Atoi(t.num)
		return addPlan{slot: &n}, verdictAdded, nil
	default: // targetNew
		if managed != "" {
			if !x.confirm(fmt.Sprintf("%s is already Account %s. Refresh it with this login? [Y/n] ", label, managed), true) {
				x.dim("Discarded this login. Nothing was saved.")
				return addPlan{}, verdictQuit, nil
			}
			return addPlan{refresh: managed}, verdictAdded, nil
		}
		x.noteOtherOrg(email, org, data)
		next := x.s.NextAccountNumberFrom(data)
		if !x.confirm(fmt.Sprintf("Add %s as Account %d? [Y/n] ", label, next), true) {
			x.dim("Discarded this login. Nothing was saved.")
			return addPlan{}, verdictQuit, nil
		}
		return addPlan{}, verdictAdded, nil
	}
}

// mismatch is the named/chosen account signed in as someone else: retry as the
// target, accept this login for its own account instead, or discard it. The
// accept option is withheld when an API-key account holds the login's identity
// (managedAPIKey): the add would refuse it. Nothing is written before the
// answer.
func (x *orchestrator) mismatch(t target, label, email, managed string, managedAPIKey bool, data *store.SequenceData) (addPlan, verdict, error) {
	if email == t.email {
		// The email was right and the organization wrong: signing out would
		// sign the same user back in; the fix is the organization choice.
		x.println(fmt.Sprintf("Logged in as %s: the same email in a different organization than Account %s (%s).", label, t.num, t.label()))
		x.println(fmt.Sprintf("  r) retry as %s (choose that organization when signing in)", t.label()))
	} else {
		x.println(fmt.Sprintf("Logged in as %s, not %s.", label, t.label()))
		x.println(fmt.Sprintf("  r) retry as %s (sign out of %s in the browser first)", t.email, email))
	}
	opts := []string{"r", "a", "q"}
	switch {
	case managedAPIKey:
		x.dim(fmt.Sprintf("     (%s is API-key Account %s; an OAuth login cannot refresh it, so it is not offered)", label, managed))
		opts = []string{"r", "q"}
	case managed != "":
		x.println(fmt.Sprintf("  a) refresh Account %s (%s) with this login instead", managed, label))
	default:
		x.println(fmt.Sprintf("  a) add %s as a new account (Account %d) instead", label, x.s.NextAccountNumberFrom(data)))
	}
	// Not "and quit": from the menu, q ends only this round.
	x.println("  q) discard this login")
	msg := "Choose r, a or q: "
	if managedAPIKey {
		msg = "Choose r or q: "
	}
	switch x.pick(msg, opts...) {
	case "r":
		return addPlan{}, verdictRetry, nil
	case "a":
		return addPlan{refresh: managed}, verdictAdded, nil
	default:
		x.dim("Discarded this login. Nothing was saved.")
		return addPlan{}, verdictQuit, nil
	}
}

// apiKeyHeldRefusal refuses a sign-in whose identity an API-key account holds:
// the only store for it would be a refresh of that account, which an OAuth
// login cannot be (lifecycle's refreshInPlace refuses it too).
func apiKeyHeldRefusal(label, num string) error {
	return cerr.Validation("%s is Account %s, an API-key account; an OAuth login cannot refresh it. Replace its key with 'cswap add-token', or remove the account first. Nothing was saved.",
		label, num)
}

// pick asks until the answer is one of opts; EOF is the last option (quit).
func (x *orchestrator) pick(msg string, opts ...string) string {
	for {
		ans, ok := x.ask(msg)
		if !ok {
			return opts[len(opts)-1]
		}
		for _, o := range opts {
			if ans == o {
				return o
			}
		}
		x.println("Not a choice: " + ans)
	}
}

// noteOtherOrg explains, before a same-email login in another organization is
// added, that it becomes a separate account rather than refreshing the one
// already managed (DESIGN A30: never worded as a refresh).
func (x *orchestrator) noteOtherOrg(email, org string, data *store.SequenceData) {
	if data == nil {
		return
	}
	for _, num := range sortedNums(data) {
		rec, _ := recordFields(data, num)
		if rec.email == email && rec.org != org {
			x.dim(fmt.Sprintf("%s is already Account %s; this login is in a different organization, so it is added as a new account.",
				identityLabel(email, rec.orgName), num))
			return
		}
	}
}

// add stores the confirmed login through AddAccountWith with a snapshot
// source: exactly the bytes read, the recorded active slot kept, the identity
// re-checked under the lock (and the refreshed slot with it), and a login the
// profile endpoint already rejects refused. After a successful add the
// profile's Keychain item is deleted only if it still holds what was read.
func (x *orchestrator) add(d *store.LoginDir, snap store.LoginSnapshot, plan addPlan) (verdict, error) {
	opts := lifecycle.AddOptions{
		Slot:               plan.slot,
		Source:             lifecycle.NewSnapshotSource(snap.Email, snap.OrganizationUUID, snap.Credential, snap.ConfigText),
		KeepRecordedActive: true,
		Expect:             &lifecycle.ExpectedAccount{Email: snap.Email, OrgUUID: snap.OrganizationUUID, Slot: plan.refresh},
		RefuseUnauthorized: true,
	}
	if err := lifecycle.AddAccountWith(x.s, opts); err != nil {
		return verdictQuit, err
	}
	// AddAccountWith returns nil for a cancelled overwrite question too, so the
	// roster says whether the login landed where it was meant to.
	data, _ := x.s.ReadSequence()
	held := x.s.FindAccountSlot(data, snap.Email, snap.OrganizationUUID)
	if held == "" || (plan.wantSlot() != "" && held != plan.wantSlot()) {
		x.dim("Nothing was saved.")
		return verdictQuit, nil
	}
	d.MarkAdded(snap)
	if err := d.Discard(); err != nil {
		if errors.Is(err, store.ErrKeychainLoginChanged) {
			x.warn("The sign-in's Keychain login changed after cswap read it, so it was left in place; 'cswap doctor --keychain' lists it.")
		} else {
			x.warn("Could not fully remove the sign-in profile: " + err.Error())
		}
	}
	if exp, ok := oauth.RefreshTokenExpiresAt(snap.Credential); ok {
		x.dim(fmt.Sprintf("Login expires %s (in %s).", exp.Local().Format("2006-01-02"), oauth.LoginCountdown(exp.Sub(x.now()))))
	}
	return verdictAdded, nil
}

// ---- --check ----------------------------------------------------------------

// Check is the needs-login list `cswap login --check` reports: one snapshot
// with an empty fetch set, so no network call and no refresh (DESIGN A30). A
// roster that cannot be read (corrupt or unreadable sequence.json) is its
// error, never an empty list: the snapshot reads such a roster as no accounts,
// which would report "No account needs a login." and exit 0. An absent
// sequence.json is not an error (a fresh install has nothing to list).
func Check(s *store.Store, warnDays int) ([]reporting.NeedsLoginRow, error) {
	if _, err := s.SequenceMigrated(); err != nil {
		return nil, err
	}
	return reporting.NeedsLogin(reporting.Snapshot(s, map[string]bool{}), s.Clk.Now(), warnDays), nil
}

// CheckExitCode is --check's exit status: 0 when no account needs a login,
// CheckExitNeedsLogin (4) otherwise.
func CheckExitCode(rows []reporting.NeedsLoginRow) int {
	if len(rows) == 0 {
		return 0
	}
	return CheckExitNeedsLogin
}

// WriteCheck writes --check's human report: one aligned line per account —
// slot, "email [org]" (with "(active)" on the live account), the reason codes
// comma-joined, and the login's hard expiry in ISO-8601 UTC when known — or
// "No account needs a login." when the list is empty.
func WriteCheck(w io.Writer, rows []reporting.NeedsLoginRow) {
	if len(rows) == 0 {
		fmt.Fprintln(w, "No account needs a login.")
		return
	}
	type cols struct{ num, label, reasons, exp string }
	var lines []cols
	numW, labelW, reasonsW := 0, 0, 0
	for _, r := range rows {
		c := cols{
			num:     r.Account.Number,
			label:   identityLabel(r.Account.Email, r.Account.OrgName),
			reasons: strings.Join(r.Reasons, ","),
		}
		if r.Account.IsActive {
			c.label += " (active)"
		}
		if r.LoginExpiresAt != nil {
			c.exp = r.LoginExpiresAt.UTC().Truncate(time.Second).Format(time.RFC3339)
		}
		numW, labelW, reasonsW = max(numW, len(c.num)), max(labelW, len(c.label)), max(reasonsW, len(c.reasons))
		lines = append(lines, c)
	}
	for _, c := range lines {
		line := fmt.Sprintf("%*s  %-*s  %-*s  %s", numW, c.num, labelW, c.label, reasonsW, c.reasons, c.exp)
		fmt.Fprintln(w, strings.TrimRight(line, " "))
	}
}

// ---- roster helpers ---------------------------------------------------------

// recordInfo is the part of a roster record login reads.
type recordInfo struct{ email, org, orgName, kind string }

// recordFields decodes slot num's record; held=false when there is none.
func recordFields(data *store.SequenceData, num string) (recordInfo, bool) {
	if data == nil {
		return recordInfo{}, false
	}
	raw, ok := data.Accounts[num]
	if !ok {
		return recordInfo{}, false
	}
	var rec struct {
		Email            *string `json:"email"`
		OrganizationUUID *string `json:"organizationUuid"`
		OrganizationName *string `json:"organizationName"`
		Kind             *string `json:"kind"`
	}
	_ = json.Unmarshal(raw, &rec)
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	return recordInfo{
		email: deref(rec.Email), org: deref(rec.OrganizationUUID),
		orgName: deref(rec.OrganizationName), kind: deref(rec.Kind),
	}, true
}

// sortedNums is the roster's slot keys in numeric order.
func sortedNums(data *store.SequenceData) []string {
	nums := make([]int, 0, len(data.Accounts))
	for k := range data.Accounts {
		if n, err := strconv.Atoi(k); err == nil {
			nums = append(nums, n)
		}
	}
	slices.Sort(nums)
	out := make([]string, len(nums))
	for i, n := range nums {
		out[i] = strconv.Itoa(n)
	}
	return out
}

// isDigits reports a non-empty all-ASCII-digit string (a slot number).
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
