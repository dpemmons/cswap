// runner.go — the launch seam and SIGHUP/SIGTERM plan for `cswap login`
// (DESIGN A30).
//
// Implements DESIGN A30's process seam: Runner resolves claude on PATH and runs
// `claude auth login` as an ordinary child that inherits cswap's terminal and
// RETURNS (session.Runner.Exec cannot be reused: on POSIX it replaces the cswap
// process image, leaving nobody to inspect and discard the throwaway login).
// The child's exit code is reported but never trusted; the orchestrator always
// inspects the login directory afterwards.
//
// It also holds the login-scoped SIGHUP/SIGTERM handling, split into a pure
// plan (PlanTermination: which steps run, the grace, the exit code) and its
// execution against a Child and caller-supplied hooks, so the whole sequence is
// unit-testable with FakeRunner. SIGINT is handled elsewhere (cli's suspendable
// SIGINT loop); nothing here ever calls signal.Ignore, because an ignored
// disposition survives exec into the child.
package login

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// TermGrace is how long a forwarded SIGTERM gets to end the claude child before
// it is killed (DESIGN A30: "wait up to 3s then kill").
const TermGrace = 3 * time.Second

// KillGrace bounds the wait for a killed child to be reaped before the login
// directory is discarded, so a dying child cannot write into it afterwards.
const KillGrace = 1 * time.Second

// Runner is the process seam for `cswap login` (DESIGN A30). Production is
// NewOSRunner; tests inject FakeRunner, so no test ever runs the real claude.
type Runner interface {
	// LookPath resolves a binary on PATH; a non-nil error means not found.
	LookPath(name string) (string, error)
	// Interactive runs bin with argv (argv[0] is the program name the child
	// sees) and env, in working directory dir, with cswap's stdin, stdout and
	// stderr inherited, and waits for it. exitCode is the child's exit status
	// (128+signal when a signal ended it). err is non-nil only when the child
	// could not be started or waited for; a non-zero exit is not an error.
	Interactive(bin string, argv, env []string, dir string) (exitCode int, err error)
	// Child returns the child Interactive is currently running, or nil when
	// none is.
	Child() Child
	// Terminate latches the runner shut and returns the child Interactive is
	// currently running, or nil. Once it has returned, Interactive never starts
	// a child: it refuses with ErrRunnerTerminated. The SIGHUP/SIGTERM handler
	// uses it, so "read the child" and "no child will start after this" are one
	// atomic step and a signal that lands just before claude starts cannot leave
	// an orphaned child behind.
	Terminate() Child
}

// ErrRunnerTerminated is Interactive's refusal once Terminate has latched the
// runner shut: the termination handler is ending the run, so no child starts.
var ErrRunnerTerminated = errors.New("login: terminating; child not started")

// Child is a running interactive child, as the termination handler sees it.
type Child interface {
	// Signal sends sig to the child.
	Signal(sig os.Signal) error
	// Kill ends the child unconditionally (SIGKILL on POSIX).
	Kill() error
	// Exited returns a channel that is closed once the child has exited and
	// been reaped.
	Exited() <-chan struct{}
}

// ---- production runner ------------------------------------------------------

// OSRunner is the production Runner: exec.LookPath and exec.Command with the
// terminal inherited. It tracks the one child it is running so Child can hand
// it to the termination handler.
type OSRunner struct {
	mu     sync.Mutex
	child  *osChild
	closed bool // latched by Terminate; Interactive then starts nothing
}

// NewOSRunner returns the production Runner.
func NewOSRunner() *OSRunner { return &OSRunner{} }

// LookPath resolves name on PATH.
func (r *OSRunner) LookPath(name string) (string, error) { return exec.LookPath(name) }

// Interactive runs the child with stdio inherited and waits for it (see
// Runner). One child at a time: a second concurrent call is refused.
func (r *OSRunner) Interactive(bin string, argv, env []string, dir string) (int, error) {
	if len(argv) == 0 {
		return -1, errors.New("login: Interactive needs a non-empty argv")
	}
	cmd := exec.Command(bin)
	cmd.Args = append([]string(nil), argv...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return -1, ErrRunnerTerminated
	}
	if r.child != nil {
		r.mu.Unlock()
		return -1, errors.New("login: an interactive child is already running")
	}
	if err := cmd.Start(); err != nil {
		r.mu.Unlock()
		return -1, err
	}
	c := &osChild{p: cmd.Process, done: make(chan struct{})}
	r.child = c
	r.mu.Unlock()

	err := cmd.Wait()
	close(c.done)
	r.mu.Lock()
	r.child = nil
	r.mu.Unlock()
	return interactiveExit(err)
}

// Child returns the running child, or nil.
func (r *OSRunner) Child() Child {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.child == nil {
		return nil
	}
	return r.child
}

// Terminate latches the runner shut and returns the running child, or nil
// (see Runner). The latch and the read share r.mu with Interactive's start, so
// a child is either already running (and returned here) or never started.
func (r *OSRunner) Terminate() Child {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.child == nil {
		return nil
	}
	return r.child
}

// interactiveExit maps cmd.Wait's result to Interactive's (exitCode, err)
// contract: nil is 0; an exit status is that status, or 128+signal when a
// signal ended the child; any other error (the wait itself failed) is -1 and
// the error.
func interactiveExit(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return ee.ExitCode(), nil
	}
	return -1, err
}

// osChild adapts the started *os.Process to Child.
type osChild struct {
	p    *os.Process
	done chan struct{}
}

func (c *osChild) Signal(sig os.Signal) error { return c.p.Signal(sig) }
func (c *osChild) Kill() error                { return c.p.Kill() }
func (c *osChild) Exited() <-chan struct{}    { return c.done }

// ---- SIGHUP / SIGTERM -------------------------------------------------------

// TermStep is one step of the login-scoped SIGHUP/SIGTERM sequence.
type TermStep string

// The steps, in the order PlanTermination emits them (DESIGN A30).
const (
	// StepSilence stops all prompting and printing.
	StepSilence TermStep = "silence"
	// StepForward sends TermPlan.Forward (SIGTERM) to the running child.
	StepForward TermStep = "forward"
	// StepWait waits up to TermPlan.Grace for the child to exit.
	StepWait TermStep = "wait"
	// StepKill kills the child if StepWait found it still running, then waits
	// up to KillGrace for it to be reaped.
	StepKill TermStep = "kill"
	// StepDiscard discards the throwaway login directory.
	StepDiscard TermStep = "discard"
	// StepExit exits with TermPlan.ExitCode.
	StepExit TermStep = "exit"
)

// TermPlan is what the SIGHUP/SIGTERM handler does for one signal.
type TermPlan struct {
	Signal   os.Signal     // the signal cswap received
	Steps    []TermStep    // executed in order
	Forward  os.Signal     // what StepForward sends the child (always SIGTERM)
	Grace    time.Duration // StepWait's bound
	ExitCode int           // 128+signal
}

// PlanTermination is the pure SIGHUP/SIGTERM plan (DESIGN A30): stop prompting
// and printing; when a child is running, forward SIGTERM to it, wait up to
// TermGrace, and kill it if it is still there; only then discard the login
// directory (so the child cannot write into it afterwards); and exit 128+signal.
func PlanTermination(sig os.Signal, childRunning bool) TermPlan {
	steps := []TermStep{StepSilence}
	if childRunning {
		steps = append(steps, StepForward, StepWait, StepKill)
	}
	steps = append(steps, StepDiscard, StepExit)
	return TermPlan{
		Signal:   sig,
		Steps:    steps,
		Forward:  syscall.SIGTERM,
		Grace:    TermGrace,
		ExitCode: signalExitCode(sig),
	}
}

// signalExitCode is the shell convention 128+signal number; 1 for a signal
// with no number.
func signalExitCode(sig os.Signal) int {
	if s, ok := sig.(syscall.Signal); ok {
		return 128 + int(s)
	}
	return 1
}

// TermHooks are the orchestrator's side of the termination sequence. Every
// hook is optional; Exit defaults to os.Exit and After to time.After.
type TermHooks struct {
	// Silence stops all prompting and printing (StepSilence).
	Silence func()
	// Discard discards the login directory (StepDiscard). It must be the
	// idempotent LoginDir.Discard: the deferred call on the main goroutine
	// may run too.
	Discard func()
	// Exit ends the process (StepExit).
	Exit func(code int)
	// After is the timer StepWait and StepKill wait on (injected by tests).
	After func(time.Duration) <-chan time.Time
}

// Execute runs p against child (nil when none is running) and h. StepKill is
// skipped when StepWait saw the child exit within the grace.
func (p TermPlan) Execute(child Child, h TermHooks) {
	after := h.After
	if after == nil {
		after = time.After
	}
	exited := false
	for _, step := range p.Steps {
		switch step {
		case StepSilence:
			call(h.Silence)
		case StepForward:
			if child != nil {
				_ = child.Signal(p.Forward)
			}
		case StepWait:
			exited = child == nil || waitExited(child, p.Grace, after)
		case StepKill:
			if child != nil && !exited {
				_ = child.Kill()
				exited = waitExited(child, KillGrace, after)
			}
		case StepDiscard:
			call(h.Discard)
		case StepExit:
			if h.Exit != nil {
				h.Exit(p.ExitCode)
			} else {
				os.Exit(p.ExitCode)
			}
		}
	}
}

// HandleTermination plans and executes the response to one SIGHUP/SIGTERM
// against r's running child, if any. It latches r shut (Runner.Terminate) in
// the same step that reads the child, so a claude the main goroutine was about
// to start is refused rather than started after the plan was made without it.
func HandleTermination(sig os.Signal, r Runner, h TermHooks) {
	child := r.Terminate()
	PlanTermination(sig, child != nil).Execute(child, h)
}

// WatchTermination installs the login-scoped SIGHUP/SIGTERM handler for the
// span of a `cswap login` run (DESIGN A30) and returns stop, which removes it.
// The first such signal runs HandleTermination. stop waits for a handler that
// is already running to finish, so the main goroutine cannot print or prompt
// past a termination in progress — which is also why no hook may call stop.
// The handler is registered with signal.Notify, never signal.Ignore, so the
// claude child still starts with the default SIGHUP/SIGTERM dispositions.
func WatchTermination(r Runner, h TermHooks) (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP, syscall.SIGTERM)
	stopWatch := watchTermination(ch, r, h)
	return func() {
		signal.Stop(ch)
		stopWatch()
	}
}

// watchTermination is WatchTermination with the signal channel injected.
func watchTermination(ch <-chan os.Signal, r Runner, h TermHooks) (stop func()) {
	quit := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case sig := <-ch:
			HandleTermination(sig, r, h)
		case <-quit:
			// A signal already delivered when the round ends still wins:
			// select picks randomly between ready cases, and a dropped
			// SIGTERM would be swallowed (Notify suppressed its default).
			select {
			case sig := <-ch:
				HandleTermination(sig, r, h)
			default:
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(quit) })
		<-done
	}
}

// waitExited reports whether c exits within d. An already-exited child wins
// over an already-expired timer, so the answer never depends on select's
// random choice between two ready cases.
func waitExited(c Child, d time.Duration, after func(time.Duration) <-chan time.Time) bool {
	select {
	case <-c.Exited():
		return true
	default:
	}
	select {
	case <-c.Exited():
		return true
	case <-after(d):
		return false
	}
}

func call(fn func()) {
	if fn != nil {
		fn()
	}
}

// ---- test double ------------------------------------------------------------

// InteractiveCall records one FakeRunner.Interactive invocation.
type InteractiveCall struct {
	Bin  string
	Argv []string
	Env  []string
	Dir  string
}

// Getenv returns the value of key in the call's Env ("" when absent).
func (c InteractiveCall) Getenv(key string) string {
	v := ""
	for _, e := range c.Env {
		if len(e) > len(key) && e[len(key)] == '=' && e[:len(key)] == key {
			v = e[len(key)+1:]
		}
	}
	return v
}

// FakeRunner is an in-memory Runner for tests: it never starts a process.
// OnInteractive stands in for claude — a test writes fake login files into the
// config dir from it — and Running, when set, is the Child reported while an
// Interactive call is in progress (or always, when tests drive the termination
// handler directly with AlwaysRunning).
type FakeRunner struct {
	// Paths maps names LookPath resolves; any other name is exec.ErrNotFound.
	Paths map[string]string
	// OnInteractive runs in place of the child; nil exits 0.
	OnInteractive func(call InteractiveCall) (int, error)
	// Running is the Child that Child reports.
	Running *FakeChild
	// AlwaysRunning makes Child report Running outside Interactive too.
	AlwaysRunning bool

	mu     sync.Mutex
	calls  []InteractiveCall
	inside bool
	closed bool // latched by Terminate
}

// LookPath resolves name from Paths.
func (f *FakeRunner) LookPath(name string) (string, error) {
	if p, ok := f.Paths[name]; ok {
		return p, nil
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

// Interactive records the call and runs OnInteractive. Once Terminate has
// latched the fake shut it refuses with ErrRunnerTerminated, recording nothing
// and never calling OnInteractive (OSRunner's latch).
func (f *FakeRunner) Interactive(bin string, argv, env []string, dir string) (int, error) {
	call := InteractiveCall{
		Bin:  bin,
		Argv: append([]string(nil), argv...),
		Env:  append([]string(nil), env...),
		Dir:  dir,
	}
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return -1, ErrRunnerTerminated
	}
	f.calls = append(f.calls, call)
	f.inside = true
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inside = false
		f.mu.Unlock()
	}()
	if f.OnInteractive == nil {
		return 0, nil
	}
	return f.OnInteractive(call)
}

// Child reports Running while Interactive is in progress (or always, with
// AlwaysRunning), else nil.
func (f *FakeRunner) Child() Child {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Running == nil || !(f.inside || f.AlwaysRunning) {
		return nil
	}
	return f.Running
}

// Terminate latches the fake shut and returns what Child would.
func (f *FakeRunner) Terminate() Child {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	if f.Running == nil || !(f.inside || f.AlwaysRunning) {
		return nil
	}
	return f.Running
}

// Calls returns a copy of the recorded Interactive calls.
func (f *FakeRunner) Calls() []InteractiveCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]InteractiveCall(nil), f.calls...)
}

// FakeChild is an in-memory Child. With ExitOnSignal it exits as soon as it is
// signalled; otherwise only Kill ends it.
type FakeChild struct {
	ExitOnSignal bool

	mu      sync.Mutex
	signals []os.Signal
	kills   int
	done    chan struct{}
	closed  bool
}

func (c *FakeChild) doneLocked() chan struct{} {
	if c.done == nil {
		c.done = make(chan struct{})
	}
	return c.done
}

func (c *FakeChild) exitLocked() {
	if !c.closed {
		close(c.doneLocked())
		c.closed = true
	}
}

// Signal records sig and, with ExitOnSignal, exits.
func (c *FakeChild) Signal(sig os.Signal) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.signals = append(c.signals, sig)
	if c.ExitOnSignal {
		c.exitLocked()
	}
	return nil
}

// Kill records the kill and exits.
func (c *FakeChild) Kill() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kills++
	c.exitLocked()
	return nil
}

// Exited is closed once the fake has exited.
func (c *FakeChild) Exited() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.doneLocked()
}

// Signals returns the signals sent so far.
func (c *FakeChild) Signals() []os.Signal {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]os.Signal(nil), c.signals...)
}

// Kills returns how many times Kill was called.
func (c *FakeChild) Kills() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.kills
}

var (
	_ Runner = (*OSRunner)(nil)
	_ Runner = (*FakeRunner)(nil)
	_ Child  = (*FakeChild)(nil)
)
