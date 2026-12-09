package cli

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestSigintRoutingDefault: in plain (non-JSON) mode the cancel note goes to
// stdout — the behavior every non-env command relies on.
func TestSigintRoutingDefault(t *testing.T) {
	setSigintJSON(false)
	var out, errb bytes.Buffer
	writeSigintNote(ioStreams{out: &out, err: &errb})
	if !strings.Contains(out.String(), "Operation cancelled") {
		t.Errorf("plain-mode note missing from stdout: out=%q err=%q", out.String(), errb.String())
	}
	if errb.Len() != 0 {
		t.Errorf("plain-mode note leaked to stderr: %q", errb.String())
	}
}

// TestSigintRoutingJSON: JSON mode routes the note to stderr (spec 08§5),
// unchanged by the new env selector.
func TestSigintRoutingJSON(t *testing.T) {
	setSigintJSON(true)
	t.Cleanup(func() { setSigintJSON(false) })
	var out, errb bytes.Buffer
	writeSigintNote(ioStreams{out: &out, err: &errb})
	if out.Len() != 0 {
		t.Errorf("JSON-mode note leaked to stdout: %q", out.String())
	}
	if !strings.Contains(errb.String(), "Operation cancelled") {
		t.Errorf("JSON-mode note missing from stderr: %q", errb.String())
	}
}

// TestSigintRoutingEnvForcesStderr: FINDING 9. env selects stderr-only routing
// (via setSigintCancelToStderr) even in plain mode, so a cancel writes NOTHING
// to its pure eval stdout.
func TestSigintRoutingEnvForcesStderr(t *testing.T) {
	setSigintJSON(false) // plain mode
	setSigintCancelToStderr()
	t.Cleanup(func() { setSigintJSON(false) })
	var out, errb bytes.Buffer
	writeSigintNote(ioStreams{out: &out, err: &errb})
	if out.Len() != 0 {
		t.Errorf("env cancel note leaked to stdout (would corrupt eval): %q", out.String())
	}
	if !strings.Contains(errb.String(), "Operation cancelled") {
		t.Errorf("env cancel note missing from stderr: %q", errb.String())
	}
}

// TestSigintStderrOverrideResetByNextCommand: the per-command stderr override
// must not leak — the next command's setSigintJSON clears it (run() drives many
// commands per process in tests).
func TestSigintStderrOverrideResetByNextCommand(t *testing.T) {
	setSigintJSON(false)
	setSigintCancelToStderr() // env's command
	setSigintJSON(false)      // a following plain command
	var out, errb bytes.Buffer
	writeSigintNote(ioStreams{out: &out, err: &errb})
	if !strings.Contains(out.String(), "Operation cancelled") {
		t.Errorf("override leaked past the command: out=%q err=%q", out.String(), errb.String())
	}
	if errb.Len() != 0 {
		t.Errorf("override leaked to stderr for a plain command: %q", errb.String())
	}
}

// sigintProbe records what sigintLoop did: how many times cancel ran, the exit
// codes it asked for, and when the loop returned.
type sigintProbe struct {
	cancels atomic.Int32
	exits   chan int
	done    chan struct{}
}

// startSigintLoop runs sigintLoop on ch with suspended, recording into the
// returned probe. exit records instead of exiting.
func startSigintLoop(ch <-chan os.Signal, suspended *atomic.Bool) *sigintProbe {
	p := &sigintProbe{exits: make(chan int, 4), done: make(chan struct{})}
	go func() {
		defer close(p.done)
		sigintLoop(ch, suspended,
			func() { p.cancels.Add(1) },
			func(code int) { p.exits <- code })
	}()
	return p
}

func waitClosed(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// TestSigintLoopCancelsWhenNotSuspended: with no suspension the first SIGINT
// runs the cancel action, then exit(130), and the loop ends — the pre-A30
// one-shot behaviour, unchanged.
func TestSigintLoopCancelsWhenNotSuspended(t *testing.T) {
	var suspended atomic.Bool
	ch := make(chan os.Signal)
	p := startSigintLoop(ch, &suspended)
	ch <- syscall.SIGINT
	waitClosed(t, p.done, "sigintLoop to return after the cancel")
	if got := p.cancels.Load(); got != 1 {
		t.Errorf("cancel ran %d times, want 1", got)
	}
	select {
	case code := <-p.exits:
		if code != 130 {
			t.Errorf("exit code = %d, want 130", code)
		}
	default:
		t.Fatal("exit was not called")
	}
}

// TestSigintLoopSwallowsWhileSuspended: DESIGN A30. Every SIGINT delivered while
// suspended is swallowed — no cancel note, no exit — and the loop keeps
// listening rather than ending (a one-shot handler would consume the first
// signal and leave the next one to the default disposition, killing cswap while
// claude still owns the terminal).
func TestSigintLoopSwallowsWhileSuspended(t *testing.T) {
	var suspended atomic.Bool
	suspended.Store(true)
	ch := make(chan os.Signal) // unbuffered: each send completes only when the loop receives it
	p := startSigintLoop(ch, &suspended)
	for i := 0; i < 3; i++ {
		select {
		case ch <- syscall.SIGINT:
		case <-p.done:
			t.Fatalf("sigintLoop returned after %d suspended SIGINTs; it must keep listening", i)
		case <-time.After(5 * time.Second):
			t.Fatalf("sigintLoop stopped receiving after %d suspended SIGINTs", i)
		}
	}
	close(ch)
	waitClosed(t, p.done, "sigintLoop to return on a closed channel")
	if got := p.cancels.Load(); got != 0 {
		t.Errorf("cancel ran %d times while suspended, want 0", got)
	}
	if len(p.exits) != 0 {
		t.Errorf("exit called while suspended: %d time(s)", len(p.exits))
	}
}

// TestSigintLoopCancelsAfterResume: the installed loop, driven by the global
// flag suspendSigint raises, swallows Ctrl-C during the suspension and cancels
// (exit 130) on the first SIGINT after resume.
func TestSigintLoopCancelsAfterResume(t *testing.T) {
	sigintSuspended.Store(false)
	t.Cleanup(func() { sigintSuspended.Store(false) })

	ch := make(chan os.Signal) // unbuffered: send N+1 completing proves send N was handled
	p := startSigintLoop(ch, &sigintSuspended)
	send := func(what string) bool {
		select {
		case ch <- syscall.SIGINT:
			return true
		case <-p.done:
			return false
		case <-time.After(5 * time.Second):
			t.Fatalf("sigintLoop stopped receiving at %s", what)
			return false
		}
	}

	resume := suspendSigint()
	for _, what := range []string{"suspended #1", "suspended #2", "suspended #3"} {
		if !send(what) {
			t.Fatalf("sigintLoop returned before %s; a suspended SIGINT cancelled", what)
		}
	}
	// #1 and #2 are proven swallowed (#3 was received after them). #3 may still
	// be in flight; it is swallowed or, racing the resume, cancels — either way
	// the next SIGINT after resume must not be swallowed.
	resume()
	send("after resume")
	waitClosed(t, p.done, "sigintLoop to cancel after resume")
	if got := p.cancels.Load(); got != 1 {
		t.Errorf("cancel ran %d times, want exactly 1", got)
	}
	if code := <-p.exits; code != 130 {
		t.Errorf("exit code = %d, want 130", code)
	}
}

// TestSuspendSigintSetsAndRestores: suspendSigint raises the global flag the
// installed loop consults, and its resume func restores the state it found —
// nested suspensions unwind in LIFO order, and a repeated resume is a no-op.
func TestSuspendSigintSetsAndRestores(t *testing.T) {
	sigintSuspended.Store(false)
	t.Cleanup(func() { sigintSuspended.Store(false) })

	outer := suspendSigint()
	if !sigintSuspended.Load() {
		t.Fatal("suspendSigint did not set sigintSuspended")
	}
	inner := suspendSigint()
	inner()
	if !sigintSuspended.Load() {
		t.Error("inner resume lifted the outer suspension")
	}
	inner() // repeated resume must not disturb anything
	if !sigintSuspended.Load() {
		t.Error("a repeated inner resume lifted the outer suspension")
	}
	outer()
	if sigintSuspended.Load() {
		t.Error("outer resume left SIGINT suspended")
	}
}

// TestSigintNeverIgnored: DESIGN A30. No non-test file in package cli calls
// signal.Ignore — an ignored SIGINT survives exec into the claude child, which
// could then never be interrupted. Suspension must stay a flag the handler
// consults.
func TestSigintNeverIgnored(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	scanned := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		scanned++
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "signal" && sel.Sel.Name == "Ignore" {
				t.Errorf("%s: signal.Ignore is forbidden (SIG_IGN survives exec into claude)", fset.Position(sel.Pos()))
			}
			return true
		})
	}
	if scanned == 0 {
		t.Fatal("scanned no source files; the guard is vacuous")
	}
}
