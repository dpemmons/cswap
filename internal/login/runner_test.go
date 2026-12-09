// runner_test.go — pins for the `cswap login` launch seam and the
// SIGHUP/SIGTERM plan (DESIGN A30). No test runs claude: the plan and its
// execution are driven through FakeRunner/FakeChild, and the production
// OSRunner is exercised only with /bin/sh one-liners.
package login

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// eventLog is an ordered, goroutine-safe record of what the termination
// sequence did.
type eventLog struct {
	mu sync.Mutex
	ev []string
}

func (l *eventLog) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ev = append(l.ev, s)
}

func (l *eventLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.ev)
}

// loggedChild wraps a FakeChild so its signals and kills land in the same
// ordered log as the hooks.
type loggedChild struct {
	*FakeChild
	log *eventLog
}

func (c loggedChild) Signal(sig os.Signal) error {
	c.log.add("signal:" + sig.String())
	return c.FakeChild.Signal(sig)
}

func (c loggedChild) Kill() error {
	c.log.add("kill")
	return c.FakeChild.Kill()
}

// hooksInto returns TermHooks that log into l. discard also records whether
// child had already exited at that moment, and after records each wait bound
// and fires immediately (a grace that always expires) unless child exits first.
func hooksInto(l *eventLog, child Child) TermHooks {
	return TermHooks{
		Silence: func() { l.add("silence") },
		Discard: func() {
			exited := "no-child"
			if child != nil {
				select {
				case <-child.Exited():
					exited = "child-exited"
				default:
					exited = "child-alive"
				}
			}
			l.add("discard:" + exited)
		},
		Exit: func(code int) { l.add(fmt.Sprintf("exit:%d", code)) },
		After: func(d time.Duration) <-chan time.Time {
			l.add("after:" + d.String())
			c := make(chan time.Time, 1)
			c <- time.Time{}
			return c
		},
	}
}

// TestPlanTerminationWithChild: DESIGN A30. With a child running the plan is
// silence → forward SIGTERM → wait TermGrace (3s) → kill → discard → exit
// 128+signal; discard comes only after the child is dealt with.
func TestPlanTerminationWithChild(t *testing.T) {
	for _, tc := range []struct {
		sig  syscall.Signal
		code int
	}{{syscall.SIGTERM, 143}, {syscall.SIGHUP, 129}} {
		p := PlanTermination(tc.sig, true)
		want := []TermStep{StepSilence, StepForward, StepWait, StepKill, StepDiscard, StepExit}
		if !slices.Equal(p.Steps, want) {
			t.Errorf("%v: steps = %v, want %v", tc.sig, p.Steps, want)
		}
		if p.Forward != syscall.SIGTERM {
			t.Errorf("%v: forwards %v, want SIGTERM", tc.sig, p.Forward)
		}
		if p.Grace != 3*time.Second {
			t.Errorf("%v: grace = %v, want 3s", tc.sig, p.Grace)
		}
		if p.ExitCode != tc.code {
			t.Errorf("%v: exit code = %d, want %d", tc.sig, p.ExitCode, tc.code)
		}
	}
}

// TestPlanTerminationWithoutChild: at a cswap prompt (no child) the plan is
// silence → discard → exit; nothing is forwarded or killed.
func TestPlanTerminationWithoutChild(t *testing.T) {
	p := PlanTermination(syscall.SIGHUP, false)
	want := []TermStep{StepSilence, StepDiscard, StepExit}
	if !slices.Equal(p.Steps, want) {
		t.Errorf("steps = %v, want %v", p.Steps, want)
	}
	if p.ExitCode != 129 {
		t.Errorf("exit code = %d, want 129", p.ExitCode)
	}
}

// TestExecuteChildExitsWithinGrace: a child that honours the forwarded SIGTERM
// is never killed, and the directory is discarded only after it has exited.
func TestExecuteChildExitsWithinGrace(t *testing.T) {
	var l eventLog
	child := loggedChild{FakeChild: &FakeChild{ExitOnSignal: true}, log: &l}
	PlanTermination(syscall.SIGTERM, true).Execute(child, hooksInto(&l, child))
	got := l.get()
	// The child had already exited when the wait began, so no timer is armed.
	want := []string{"silence", "signal:terminated", "discard:child-exited", "exit:143"}
	if !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
	if child.Kills() != 0 {
		t.Errorf("child killed %d time(s) after exiting within the grace", child.Kills())
	}
}

// TestExecuteKillsAfterGrace: a child that ignores SIGTERM is killed once the
// 3s grace expires, and is reaped before the directory is discarded.
func TestExecuteKillsAfterGrace(t *testing.T) {
	var l eventLog
	child := loggedChild{FakeChild: &FakeChild{}, log: &l}
	PlanTermination(syscall.SIGHUP, true).Execute(child, hooksInto(&l, child))
	got := l.get()
	want := []string{"silence", "signal:terminated", "after:3s", "kill", "discard:child-exited", "exit:129"}
	// After Kill the fake exits at once, so the KillGrace wait may or may not
	// consult after(); drop that one entry if present.
	got = slices.DeleteFunc(got, func(s string) bool { return s == "after:"+KillGrace.String() })
	if !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
	if child.Kills() != 1 {
		t.Errorf("child killed %d time(s), want 1", child.Kills())
	}
}

// TestHandleTerminationNoChild: outside Interactive the FakeRunner reports no
// child (even with Running set), so the handler only silences, discards and
// exits — it signals nothing.
func TestHandleTerminationNoChild(t *testing.T) {
	var l eventLog
	fc := &FakeChild{ExitOnSignal: true}
	r := &FakeRunner{Running: fc}
	HandleTermination(syscall.SIGTERM, r, hooksInto(&l, nil))
	want := []string{"silence", "discard:no-child", "exit:143"}
	if got := l.get(); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
	if len(fc.Signals()) != 0 || fc.Kills() != 0 {
		t.Errorf("idle child touched: signals=%v kills=%d", fc.Signals(), fc.Kills())
	}
}

// TestHandleTerminationForwardsToRunningChild: during Interactive the handler
// finds the running child through Runner.Child and forwards SIGTERM to it.
func TestHandleTerminationForwardsToRunningChild(t *testing.T) {
	var l eventLog
	fc := &FakeChild{ExitOnSignal: true}
	r := &FakeRunner{Running: fc}
	r.OnInteractive = func(InteractiveCall) (int, error) {
		HandleTermination(syscall.SIGHUP, r, hooksInto(&l, fc))
		return 143, nil
	}
	if _, err := r.Interactive("/bin/claude", []string{"claude", "auth", "login"}, nil, "/w"); err != nil {
		t.Fatal(err)
	}
	if sigs := fc.Signals(); !slices.Equal(sigs, []os.Signal{syscall.SIGTERM}) {
		t.Errorf("child got %v, want [SIGTERM]", sigs)
	}
	got := slices.DeleteFunc(l.get(), func(s string) bool { return strings.HasPrefix(s, "after:") })
	want := []string{"silence", "discard:child-exited", "exit:129"}
	if !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

// TestHandleTerminationLatchesTheRunner: a SIGHUP/SIGTERM that lands before
// claude has started (no child yet) latches the runner shut in the same step
// that reads the child, so the main goroutine's Interactive — about to start
// claude — is refused instead of starting a child the handler planned without
// (which os.Exit would then orphan). The guard is HandleTermination calling
// Runner.Terminate rather than Runner.Child.
func TestHandleTerminationLatchesTheRunner(t *testing.T) {
	var l eventLog
	started := false
	r := &FakeRunner{OnInteractive: func(InteractiveCall) (int, error) {
		started = true
		return 0, nil
	}}
	HandleTermination(syscall.SIGTERM, r, hooksInto(&l, nil))
	code, err := r.Interactive("/bin/claude", []string{"claude", "auth", "login"}, nil, "/w")
	if !errors.Is(err, ErrRunnerTerminated) || code != -1 {
		t.Errorf("Interactive after termination = %d, %v; want -1, ErrRunnerTerminated", code, err)
	}
	if started || len(r.Calls()) != 0 {
		t.Errorf("a child started after the termination handler ran (calls %d)", len(r.Calls()))
	}
}

// TestWatchTerminationHandlesFirstSignal: the login-scoped watcher runs the
// handler for the first SIGHUP/SIGTERM, and stop waits for it to finish.
func TestWatchTerminationHandlesFirstSignal(t *testing.T) {
	var l eventLog
	ch := make(chan os.Signal, 1)
	stop := watchTermination(ch, &FakeRunner{}, hooksInto(&l, nil))
	ch <- syscall.SIGTERM
	stop()
	want := []string{"silence", "discard:no-child", "exit:143"}
	if got := l.get(); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

// TestWatchTerminationStopIsQuiet: stopping the watcher with no signal runs no
// hook, and a second stop is harmless.
func TestWatchTerminationStopIsQuiet(t *testing.T) {
	var l eventLog
	stop := watchTermination(make(chan os.Signal), &FakeRunner{}, hooksInto(&l, nil))
	stop()
	stop()
	if got := l.get(); len(got) != 0 {
		t.Errorf("hooks ran without a signal: %q", got)
	}
}

// TestInteractiveExitMapping: a clean wait is 0; a failure that is not an exit
// status is -1 with the error.
func TestInteractiveExitMapping(t *testing.T) {
	if code, err := interactiveExit(nil); code != 0 || err != nil {
		t.Errorf("interactiveExit(nil) = %d, %v; want 0, nil", code, err)
	}
	boom := errors.New("boom")
	if code, err := interactiveExit(boom); code != -1 || !errors.Is(err, boom) {
		t.Errorf("interactiveExit(boom) = %d, %v; want -1, boom", code, err)
	}
}

// TestFakeRunnerRecordsCalls: the fake records bin, argv, env and dir, and its
// LookPath reports exec.ErrNotFound for unknown names.
func TestFakeRunnerRecordsCalls(t *testing.T) {
	r := &FakeRunner{Paths: map[string]string{"claude": "/opt/claude"}}
	if p, err := r.LookPath("claude"); err != nil || p != "/opt/claude" {
		t.Errorf("LookPath(claude) = %q, %v", p, err)
	}
	if _, err := r.LookPath("nope"); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("LookPath(nope) err = %v, want exec.ErrNotFound", err)
	}
	env := []string{"CLAUDE_CONFIG_DIR=/r/cfg", "PATH=/bin"}
	if _, err := r.Interactive("/opt/claude", []string{"claude", "auth", "login"}, env, "/r/work"); err != nil {
		t.Fatal(err)
	}
	calls := r.Calls()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	c := calls[0]
	if c.Bin != "/opt/claude" || c.Dir != "/r/work" || !slices.Equal(c.Argv, []string{"claude", "auth", "login"}) {
		t.Errorf("recorded call = %+v", c)
	}
	if c.Getenv("CLAUDE_CONFIG_DIR") != "/r/cfg" || c.Getenv("MISSING") != "" {
		t.Errorf("Getenv mismatch: %q", c.Env)
	}
}

func requirePOSIXShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
}

// TestOSRunnerInteractiveCwdEnvExit: the production runner runs the child in
// dir with exactly env, and reports its exit status (a non-zero exit is not an
// error). The child is /bin/sh, never claude.
func TestOSRunnerInteractiveCwdEnvExit(t *testing.T) {
	requirePOSIXShell(t)
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	script := `[ "$(pwd -P)" = "$WANT" ] || exit 10; [ "$CLAUDE_CONFIG_DIR" = /x/cfg ] || exit 11; [ -z "$ANTHROPIC_API_KEY" ] || exit 12; exit 3`
	r := NewOSRunner()
	code, err := r.Interactive("/bin/sh", []string{"sh", "-c", script},
		[]string{"WANT=" + resolved, "CLAUDE_CONFIG_DIR=/x/cfg"}, dir)
	if err != nil {
		t.Fatalf("Interactive err = %v", err)
	}
	if code != 3 {
		t.Errorf("exit code = %d, want 3 (10: wrong cwd, 11: wrong env, 12: env leaked)", code)
	}
	if r.Child() != nil {
		t.Error("Child() non-nil after Interactive returned")
	}
}

// TestOSRunnerInteractiveSignalledExit: a child ended by a signal reports
// 128+signal, not -1.
func TestOSRunnerInteractiveSignalledExit(t *testing.T) {
	requirePOSIXShell(t)
	code, err := NewOSRunner().Interactive("/bin/sh", []string{"sh", "-c", "kill -TERM $$"}, nil, t.TempDir())
	if err != nil {
		t.Fatalf("Interactive err = %v", err)
	}
	if code != 143 {
		t.Errorf("exit code = %d, want 143", code)
	}
}

// TestOSRunnerRefusesEmptyArgv: argv must carry at least the program name.
func TestOSRunnerRefusesEmptyArgv(t *testing.T) {
	if _, err := NewOSRunner().Interactive("/bin/sh", nil, nil, ""); err == nil {
		t.Error("Interactive accepted an empty argv")
	}
}

// TestOSRunnerRefusesToStartAfterTerminate: once Terminate has latched the
// production runner shut (no child was running, so it returns nil), Interactive
// starts nothing — the /bin/sh child that would create the marker never runs.
// The guard is OSRunner.Interactive's closed check before cmd.Start.
func TestOSRunnerRefusesToStartAfterTerminate(t *testing.T) {
	requirePOSIXShell(t)
	r := NewOSRunner()
	if c := r.Terminate(); c != nil {
		t.Fatalf("Terminate with no child = %v, want nil", c)
	}
	marker := filepath.Join(t.TempDir(), "started")
	code, err := r.Interactive("/bin/sh", []string{"sh", "-c", `: > "$MARK"`},
		[]string{"MARK=" + marker}, t.TempDir())
	if !errors.Is(err, ErrRunnerTerminated) || code != -1 {
		t.Errorf("Interactive after Terminate = %d, %v; want -1, ErrRunnerTerminated", code, err)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("the child ran after Terminate")
	}
	if r.Child() != nil {
		t.Error("Child() non-nil after a refused start")
	}
}

// TestOSRunnerTerminationReachesRealChild: end to end with a real (sh) child,
// HandleTermination finds it through Child, forwards SIGTERM, and Interactive
// returns 143 before the directory is discarded.
func TestOSRunnerTerminationReachesRealChild(t *testing.T) {
	requirePOSIXShell(t)
	r := NewOSRunner()
	type result struct {
		code int
		err  error
	}
	res := make(chan result, 1)
	go func() {
		code, err := r.Interactive("/bin/sh", []string{"sh", "-c", "while :; do sleep 1; done"},
			[]string{"PATH=" + os.Getenv("PATH")}, t.TempDir())
		res <- result{code, err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for r.Child() == nil {
		if time.Now().After(deadline) {
			t.Fatal("child never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var l eventLog
	child := r.Child()
	HandleTermination(syscall.SIGTERM, r, TermHooks{
		Silence: func() { l.add("silence") },
		Discard: func() {
			select {
			case <-child.Exited():
				l.add("discard:child-exited")
			default:
				l.add("discard:child-alive")
			}
		},
		Exit: func(code int) { l.add(fmt.Sprintf("exit:%d", code)) },
	})
	want := []string{"silence", "discard:child-exited", "exit:143"}
	if got := l.get(); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
	select {
	case got := <-res:
		if got.err != nil || got.code != 143 {
			t.Errorf("Interactive = %d, %v; want 143, nil", got.code, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Interactive did not return after termination")
	}
}

// TestLoginNeverIgnoresSignals: DESIGN A30. No non-test file in package login
// calls signal.Ignore — an ignored disposition survives exec into the claude
// child.
func TestLoginNeverIgnoresSignals(t *testing.T) {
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
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "signal" && sel.Sel.Name == "Ignore" {
					t.Errorf("%s: signal.Ignore is forbidden", fset.Position(sel.Pos()))
				}
			}
			return true
		})
	}
	if scanned == 0 {
		t.Fatal("scanned no source files; the guard is vacuous")
	}
}
