// sigint.go — SIGINT (Ctrl-C) reproduction (DESIGN A7, spec 08§5/§7).
//
// Implements DESIGN A7: Python has no SIGINT handler and relies on
// KeyboardInterrupt unwinding to the exit-130 paths; in Go, default SIGINT
// delivery kills the process before the cancel note / JSON-vs-plain routing can
// run, so cli installs a notifier that REPRODUCES (never extends) Python's
// semantics — print the cancelled note, route stderr-vs-stdout by JSON mode,
// exit 130. Installed only from Main() (the real entry), so run()-driven tests
// never trip it.
//
// DESIGN A30 (`cswap login`) adds suspension: the handler is a loop over every
// SIGINT that swallows the ones arriving while an interactive claude child owns
// the terminal (suspendSigint), and cancels on the first one outside that span.
package cli

import (
	"fmt"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"

	"git.dpemmons.com/dpemmons/cswap/internal/lifecycle"
	"git.dpemmons.com/dpemmons/cswap/internal/printer"
)

// sigintJSON reports whether the active command is in JSON mode (routes the
// cancel note to stderr instead of stdout, spec 08§5).
var sigintJSON atomic.Bool

// sigintNote is the cancellation text; "Operation cancelled" for the main path,
// swapped to "Auto-switch stopped" by the auto loop (spec 08§5/§7.7).
var sigintNote atomic.Value // string

// sigintCancelToStderr, when true, forces the cancel note to stderr regardless
// of JSON mode — the per-command stream selector `cswap env` sets because its
// stdout is a pure eval stream (a cancel note on stdout would corrupt the
// `eval "$(cswap env)"` the user runs). It is a separate flag from JSON mode so
// the JSON-vs-plain routing every other command relies on is untouched.
var sigintCancelToStderr atomic.Bool

// setSigintJSON records JSON mode AND clears the per-command stderr override, so
// the override never leaks across commands (run() drives many commands per
// process in tests). Every command calls this; `cswap env` re-asserts the
// override with setSigintCancelToStderr immediately after.
func setSigintJSON(v bool) {
	sigintJSON.Store(v)
	sigintCancelToStderr.Store(false)
}

// setSigintCancelToStderr forces the SIGINT cancel note to stderr for the active
// command (see sigintCancelToStderr).
func setSigintCancelToStderr() { sigintCancelToStderr.Store(true) }

func setSigintNote(note string) { sigintNote.Store(note) }

func currentSigintNote() string {
	if v, ok := sigintNote.Load().(string); ok && v != "" {
		return v
	}
	return "Operation cancelled"
}

// sigintSuspended, while true, makes the SIGINT handler swallow Ctrl-C instead
// of cancelling. `cswap login` (DESIGN A30) sets it for exactly the span an
// interactive `claude auth login` child owns the terminal: the child sits in
// cswap's foreground process group, so the same Ctrl-C reaches it and the child
// decides what it means; cswap must stay alive to inspect and discard the
// throwaway login directory afterwards.
//
// This is a flag the handler consults, never signal.Ignore: an ignored
// disposition (SIG_IGN) survives exec, so the child would inherit a SIGINT it
// can never receive. A caught signal is reset to the default in the child.
var sigintSuspended atomic.Bool

// suspendSigint makes the SIGINT handler swallow Ctrl-C until the returned
// resume func runs (DESIGN A30). resume restores the state suspendSigint found,
// so suspensions nest when resumed in LIFO order, and calling resume more than
// once is harmless. The login orchestrator brackets each interactive child with
// it: `resume := suspendSigint(); defer resume()`.
func suspendSigint() (resume func()) {
	prev := sigintSuspended.Swap(true)
	var once sync.Once
	return func() { once.Do(func() { sigintSuspended.Store(prev) }) }
}

// installSigint wires SIGINT to the reproduced cancel-note + exit-130 path.
func installSigint(s ioStreams) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT)
	go sigintLoop(ch, &sigintSuspended, func() {
		// Restore any terminal state a live prompt left off (echo disabled by a
		// no-echo Secret prompt); exiting from this goroutine skips the prompt's
		// deferred restore, so run the registered cleanups first (spec 08§5).
		lifecycle.RunCleanups()
		writeSigintNote(s)
	}, os.Exit)
}

// sigintLoop is installSigint's handler, with the signal channel, suspension
// flag, cancel action and exit injected so tests drive it without os.Exit. It
// handles every SIGINT in turn: one delivered while suspended is swallowed and
// the loop keeps listening (DESIGN A30); the first one delivered while not
// suspended runs cancel, then exit(130), and ends the loop. The loop also ends
// when ch is closed.
func sigintLoop(ch <-chan os.Signal, suspended *atomic.Bool, cancel func(), exit func(int)) {
	for range ch {
		if suspended.Load() {
			continue
		}
		cancel()
		exit(130)
		return
	}
}

// writeSigintNote writes the cancel note to the stream the active command's
// routing selects: stderr in JSON mode (spec 08§5) or when a command forced it
// there (env, FINDING 9), stdout otherwise. Extracted from installSigint's
// handler so the routing is unit-testable without the os.Exit that follows it.
func writeSigintNote(s ioStreams) {
	note := "\n" + printer.Dimmed(currentSigintNote())
	if sigintJSON.Load() || sigintCancelToStderr.Load() {
		fmt.Fprintln(s.err, note)
	} else {
		fmt.Fprintln(s.out, note)
	}
}
