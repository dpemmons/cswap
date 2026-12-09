// Tests for the `cswap login` pre-dispatched subcommand (DESIGN A30): the
// pre-dispatch registration and flag grammar, the no-terminal refusal before
// anything reads stdin, --check's exit status, human and JSON output and warn
// window precedence, the Windows refusal, and the wiring into the orchestrator
// (the injected runner, SIGINT suspended while claude runs). claude never runs:
// newLoginRunner is swapped for login.FakeRunner, and the store uses the fake
// Keychain.
package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/core"
	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/lifecycle"
	"git.dpemmons.com/dpemmons/cswap/internal/login"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
	"git.dpemmons.com/dpemmons/cswap/internal/sessprofile"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

var loginCLINow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// loginCreds is an OAuth credential with an unexpired access token whose login
// expires at exp.
func loginCreds(token string, exp time.Time) string {
	b, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken": "at-" + token, "refreshToken": "rt-" + token,
		"expiresAt":             loginCLINow.Add(time.Hour).UnixMilli(),
		"refreshTokenExpiresAt": exp.UnixMilli(),
	}})
	return string(b)
}

func loginConfig(email string) string {
	return `{"oauthAccount": {"emailAddress": "` + email + `", "organizationUuid": null, "organizationName": null}}`
}

// loginSwitcher builds a switcher over a fresh $HOME with the fake Keychain and
// makes newSwitcher return it: slot 1 a@x.com (live, active, login far off)
// and slot 2 b@x.com whose stored login expires at bExp.
func loginSwitcher(t *testing.T, bExp time.Time) *core.Switcher {
	t.Helper()
	cleanHome(t)
	testutil.Unsetenv(t, reporting.LoginWarnDaysEnv)
	s, err := store.New(store.Options{
		Clock:    testutil.FixedClock(t, loginCLINow.Format(time.RFC3339)),
		Keychain: keychain.NewFake(), Stderr: &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	if err := s.SetupDirectories(); err != nil {
		t.Fatal(err)
	}
	roster := `{"activeAccountNumber": 1, "lastUpdated": "", "sequence": [1, 2], "accounts": {` +
		`"1": {"email": "a@x.com", "organizationUuid": "", "uuid": "u-a"},` +
		`"2": {"email": "b@x.com", "organizationUuid": "", "uuid": "u-b"}}}`
	if err := os.WriteFile(s.SequenceFile, []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	aCreds := loginCreds("a", loginCLINow.Add(60*24*time.Hour))
	for _, slot := range []struct{ num, email, creds string }{
		{"1", "a@x.com", aCreds},
		{"2", "b@x.com", loginCreds("b", bExp)},
	} {
		if err := s.Creds.WriteBackup(slot.num, slot.email, slot.creds); err != nil {
			t.Fatal(err)
		}
		if err := s.WriteAccountConfig(slot.num, slot.email, loginConfig(slot.email)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.Home, ".claude.json"), []byte(loginConfig("a@x.com")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.Home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Home, ".claude", ".credentials.json"), []byte(aCreds), 0o600); err != nil {
		t.Fatal(err)
	}
	sw := &core.Switcher{Store: s}
	prev := newSwitcher
	newSwitcher = func(store.Options) (*core.Switcher, error) { return sw, nil }
	t.Cleanup(func() { newSwitcher = prev })
	prevOut := lifecycle.Output
	lifecycle.Output = &bytes.Buffer{}
	t.Cleanup(func() { lifecycle.Output = prevOut })
	return sw
}

// withLoginRunner injects r as the runner cswap login launches claude with.
func withLoginRunner(t *testing.T, r *login.FakeRunner) {
	t.Helper()
	prev := newLoginRunner
	newLoginRunner = func() login.Runner { return r }
	t.Cleanup(func() { newLoginRunner = prev })
}

// withLoginPrompter injects p as lifecycle's prompter.
func withLoginPrompter(t *testing.T, p lifecycle.Prompter) {
	t.Helper()
	prev := lifecycle.ActivePrompter
	lifecycle.ActivePrompter = p
	t.Cleanup(func() { lifecycle.ActivePrompter = prev })
}

// failingPrompter fails the test on any question: nothing may read stdin.
type failingPrompter struct{ t *testing.T }

func (p failingPrompter) Prompt(msg string) (string, bool) {
	p.t.Errorf("prompted %q; nothing may read stdin here", msg)
	return "", false
}
func (p failingPrompter) Secret(string) (string, bool) { p.t.Error("Secret called"); return "", false }
func (p failingPrompter) StdinLine() (string, bool)    { p.t.Error("StdinLine called"); return "", false }

// eofPrompter answers every question with EOF.
type eofPrompter struct{}

func (eofPrompter) Prompt(string) (string, bool) { return "", false }
func (eofPrompter) Secret(string) (string, bool) { return "", false }
func (eofPrompter) StdinLine() (string, bool)    { return "", false }
func (r *failingReader) Read(p []byte) (int, error) {
	r.t.Error("stdin was read")
	return 0, os.ErrClosed
}

type failingReader struct{ t *testing.T }

// runLogin drives run() with the given terminal state and a stdin that fails
// the test if read.
func runLogin(t *testing.T, stdinTTY, stdoutTTY bool, argv ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run("cswap", append([]string{"login"}, argv...),
		ioStreams{in: &failingReader{t}, out: &out, err: &errb}, stdinTTY, stdoutTTY)
	return code, out.String(), errb.String()
}

// TestLoginPreDispatchRegistered: `login` is pre-dispatched with its own
// grammar — --help prints the login usage, and each usage error exits 2: an
// unknown flag, two accounts, --json without --check, --check with an account
// or --sso, and an out-of-range or missing --warn-days.
func TestLoginPreDispatchRegistered(t *testing.T) {
	code, out, errStr := runSub(t, "login", "--help")
	if code != 0 {
		t.Fatalf("login --help exit = %d (stderr %q)", code, errStr)
	}
	for _, want := range []string{"login [-h] [--check [--json]] [--warn-days N] [--sso]", "SLOT|EMAIL|ALIAS", "--check", "--warn-days N", "--sso", "CSWAP_LOGIN_WARN_DAYS"} {
		if !strings.Contains(out, want) {
			t.Errorf("login --help missing %q\n%s", want, out)
		}
	}
	for _, tc := range []struct {
		argv []string
		msg  string
	}{
		{[]string{"login", "--bogus"}, "unrecognized arguments: --bogus"},
		{[]string{"login", "1", "2"}, "unrecognized arguments: 2"},
		{[]string{"login", "--json"}, "argument --json: requires --check"},
		{[]string{"login", "--check", "2"}, "argument --check: not allowed with an account argument"},
		{[]string{"login", "--check", "--sso"}, "argument --sso: not allowed with --check"},
		{[]string{"login", "--check", "--warn-days", "91"}, "argument --warn-days:"},
		{[]string{"login", "--check", "--warn-days=-1"}, "argument --warn-days:"},
		{[]string{"login", "--check", "--warn-days"}, "argument --warn-days: expected one argument"},
	} {
		if code, _, errStr := runSub(t, tc.argv...); code != 2 || !strings.Contains(errStr, tc.msg) {
			t.Errorf("%v = exit %d stderr %q, want 2 and %q", tc.argv, code, errStr, tc.msg)
		}
	}
	var help bytes.Buffer
	renderMainHelp("cswap", &help)
	if !strings.Contains(help.String(), "cswap login [num|email]") {
		t.Errorf("main help missing the login command line:\n%s", help.String())
	}
}

// TestLoginRefusesWithoutTerminal: without a terminal on stdin and stdout the
// interactive form exits 2, pointing at --check — before the switcher is built,
// before claude, and before anything reads stdin (piped input is left alone).
func TestLoginRefusesWithoutTerminal(t *testing.T) {
	for _, tty := range [][2]bool{{false, false}, {true, false}, {false, true}} {
		cleanHome(t)
		constructed := false
		prev := newSwitcher
		newSwitcher = func(store.Options) (*core.Switcher, error) { constructed = true; return nil, nil }
		runner := &login.FakeRunner{Paths: map[string]string{"claude": "/fake/claude"}}
		withLoginRunner(t, runner)
		withLoginPrompter(t, failingPrompter{t})

		code, out, errStr := runLogin(t, tty[0], tty[1], "2")
		newSwitcher = prev
		if code != 2 {
			t.Errorf("tty %v: exit = %d, want 2", tty, code)
		}
		if !strings.Contains(errStr, "cswap login needs an interactive terminal. To list accounts that need a login: cswap login --check") {
			t.Errorf("tty %v: stderr = %q", tty, errStr)
		}
		if out != "" {
			t.Errorf("tty %v: stdout = %q, want empty", tty, out)
		}
		if constructed {
			t.Errorf("tty %v: the switcher was built", tty)
		}
		if n := len(runner.Calls()); n != 0 {
			t.Errorf("tty %v: claude ran %d times", tty, n)
		}
	}
}

// TestLoginCheckExitStatusAndJSON: --check needs no terminal; it exits 4 and
// lists an account whose login expired (human: aligned codes; --json: one
// schemaVersion-1 document), and exits 0 with "No account needs a login." /
// an empty needsLogin array when none does.
func TestLoginCheckExitStatusAndJSON(t *testing.T) {
	t.Run("needs a login", func(t *testing.T) {
		loginSwitcher(t, loginCLINow.Add(-2*24*time.Hour))
		code, out, errStr := runLogin(t, false, false, "--check")
		if code != 4 {
			t.Fatalf("exit = %d, want 4 (stderr %q)", code, errStr)
		}
		if !strings.Contains(out, "2  b@x.com [personal]  login_expired  2026-12-05T12:00:00Z") {
			t.Errorf("stdout = %q", out)
		}

		code, out, errStr = runLogin(t, false, false, "--check", "--json")
		if code != 4 || errStr != "" {
			t.Fatalf("--json exit = %d stderr %q, want 4 and nothing", code, errStr)
		}
		var doc struct {
			SchemaVersion int              `json:"schemaVersion"`
			WarnDays      int              `json:"warnDays"`
			NeedsLogin    []map[string]any `json:"needsLogin"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("stdout is not one JSON document: %v\n%s", err, out)
		}
		if doc.SchemaVersion != 1 || doc.WarnDays != 7 || len(doc.NeedsLogin) != 1 {
			t.Fatalf("doc = %+v", doc)
		}
		row := doc.NeedsLogin[0]
		if row["number"] != float64(2) || row["email"] != "b@x.com" || row["active"] != false ||
			row["loginExpiresAt"] != "2026-12-05T12:00:00Z" {
			t.Errorf("row = %v", row)
		}
		if r, _ := row["reasons"].([]any); len(r) != 1 || r[0] != "login_expired" {
			t.Errorf("reasons = %v, want [login_expired]", row["reasons"])
		}
	})
	t.Run("nothing needs a login", func(t *testing.T) {
		loginSwitcher(t, loginCLINow.Add(30*24*time.Hour))
		code, out, _ := runLogin(t, false, false, "--check")
		if code != 0 || out != "No account needs a login.\n" {
			t.Errorf("exit %d stdout %q, want 0 and the empty line", code, out)
		}
		code, out, _ = runLogin(t, false, false, "--check", "--json")
		if code != 0 || !strings.Contains(out, `"needsLogin": []`) {
			t.Errorf("--json exit %d stdout %q, want 0 and an empty needsLogin array", code, out)
		}
	})
}

// TestLoginCheckRefusesACorruptRoster: a sequence.json that cannot be read is
// an error (exit 1; the JSON error envelope under --json), never "No account
// needs a login." with exit 0 — the snapshot alone reads it as empty.
func TestLoginCheckRefusesACorruptRoster(t *testing.T) {
	sw := loginSwitcher(t, loginCLINow.Add(-2*24*time.Hour))
	if err := os.WriteFile(sw.Store.SequenceFile, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errStr := runLogin(t, false, false, "--check")
	if code != 1 || strings.Contains(out, "No account needs a login.") || !strings.Contains(errStr, "Error: ") {
		t.Errorf("--check on a corrupt roster = exit %d stdout %q stderr %q, want 1 and the error", code, out, errStr)
	}
	code, out, _ = runLogin(t, false, false, "--check", "--json")
	var doc struct {
		Error *struct {
			Type string `json:"type"`
		} `json:"error"`
		NeedsLogin []any `json:"needsLogin"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("--json stdout is not one JSON document: %v\n%s", err, out)
	}
	if code != 1 || doc.Error == nil || doc.Error.Type != "ConfigError" || doc.NeedsLogin != nil {
		t.Errorf("--check --json on a corrupt roster = exit %d stdout %q, want 1 and a ConfigError envelope", code, out)
	}
}

// TestLoginCheckWarnDaysPrecedence: the warn window is --warn-days, else
// $CSWAP_LOGIN_WARN_DAYS, else 7 — measured on a login expiring in 3 days.
func TestLoginCheckWarnDaysPrecedence(t *testing.T) {
	cases := []struct {
		name, env string
		argv      []string
		want      int
	}{
		{name: "default 7 flags it", argv: []string{"--check"}, want: 4},
		{name: "env 2 hides it", env: "2", argv: []string{"--check"}, want: 0},
		{name: "flag 2 hides it", argv: []string{"--check", "--warn-days", "2"}, want: 0},
		{name: "flag beats env", env: "2", argv: []string{"--check", "--warn-days=5"}, want: 4},
		{name: "flag 0 beats env", env: "30", argv: []string{"--check", "--warn-days", "0"}, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loginSwitcher(t, loginCLINow.Add(3*24*time.Hour))
			if tc.env != "" {
				testutil.Setenv(t, reporting.LoginWarnDaysEnv, tc.env)
			}
			code, out, errStr := runLogin(t, false, false, tc.argv...)
			if code != tc.want {
				t.Errorf("exit = %d, want %d (stdout %q stderr %q)", code, tc.want, out, errStr)
			}
		})
	}
}

// TestLoginRefusesWindows: on Windows the interactive form is refused (exit
// 1) without launching anything.
func TestLoginRefusesWindows(t *testing.T) {
	loginSwitcher(t, loginCLINow.Add(-2*24*time.Hour))
	prev := loginPlatform
	loginPlatform = func() platform.Platform { return platform.Windows }
	t.Cleanup(func() { loginPlatform = prev })
	runner := &login.FakeRunner{Paths: map[string]string{"claude": "/fake/claude"}}
	withLoginRunner(t, runner)
	withLoginPrompter(t, failingPrompter{t})

	code, _, errStr := runLogin(t, true, true, "2")
	if code != 1 || !strings.Contains(errStr, "not supported on Windows") {
		t.Errorf("exit %d stderr %q, want 1 and the Windows refusal", code, errStr)
	}
	if n := len(runner.Calls()); n != 0 {
		t.Errorf("claude ran %d times", n)
	}
}

// TestLoginRunsClaudeWithSigintSuspended: on a terminal, `cswap login 2` runs
// the injected runner's `claude auth login --email b@x.com` with the process
// SIGINT handler suspended for exactly that span and an environment free of
// auth overrides, saves the login into slot 2 and exits 0.
func TestLoginRunsClaudeWithSigintSuspended(t *testing.T) {
	sw := loginSwitcher(t, loginCLINow.Add(-2*24*time.Hour))
	testutil.Setenv(t, "ANTHROPIC_API_KEY", "sk-ant-api03-leak")
	withLoginPrompter(t, eofPrompter{})
	fresh := loginCreds("b-new", loginCLINow.Add(30*24*time.Hour))
	var suspendedInChild bool
	runner := &login.FakeRunner{Paths: map[string]string{"claude": "/fake/claude"}}
	runner.OnInteractive = func(c login.InteractiveCall) (int, error) {
		suspendedInChild = sigintSuspended.Load()
		cfg := c.Getenv("CLAUDE_CONFIG_DIR")
		_ = os.WriteFile(filepath.Join(cfg, ".claude.json"), []byte(loginConfig("b@x.com")), 0o600)
		_ = os.WriteFile(filepath.Join(cfg, sessprofile.CredentialsFileName), []byte(fresh), 0o600)
		return 0, nil
	}
	withLoginRunner(t, runner)

	code, out, errStr := runLogin(t, true, true, "2")
	if code != 0 {
		t.Fatalf("exit = %d (stdout %q stderr %q)", code, out, errStr)
	}
	calls := runner.Calls()
	if len(calls) != 1 || strings.Join(calls[0].Argv, " ") != "claude auth login --email b@x.com" {
		t.Fatalf("calls = %+v", calls)
	}
	if !suspendedInChild {
		t.Error("SIGINT was not suspended while claude ran")
	}
	if sigintSuspended.Load() {
		t.Error("SIGINT is still suspended after the run")
	}
	for _, e := range calls[0].Env {
		if strings.HasPrefix(e, "ANTHROPIC_API_KEY=") {
			t.Errorf("the child env carries %q", e)
		}
	}
	if got, _ := sw.Store.ReadAccountCredentials("2", "b@x.com"); got != fresh {
		t.Errorf("slot 2 credential = %q, want the new login", got)
	}
}

// TestLoginNamedAccountNotSignedInExitsOne: a named account whose sign-in did
// not complete exits 1, with the reason printed once and no "Error:" line.
func TestLoginNamedAccountNotSignedInExitsOne(t *testing.T) {
	loginSwitcher(t, loginCLINow.Add(-2*24*time.Hour))
	withLoginPrompter(t, eofPrompter{})
	runner := &login.FakeRunner{Paths: map[string]string{"claude": "/fake/claude"},
		OnInteractive: func(login.InteractiveCall) (int, error) { return 1, nil }}
	withLoginRunner(t, runner)

	code, out, errStr := runLogin(t, true, true, "2")
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(out, "No login found: the sign-in did not complete (claude exited 1)") {
		t.Errorf("stdout = %q", out)
	}
	if strings.Contains(errStr, "Error:") {
		t.Errorf("stderr = %q, want no second error line", errStr)
	}
}
