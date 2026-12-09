// login.go — the `cswap login` pre-dispatched subcommand (Go-side extension,
// DESIGN A30; no Python counterpart).
//
// `cswap login [SLOT|EMAIL|ALIAS] [--check [--json]] [--warn-days N] [--sso]
// [--debug]` signs a managed account in again in a throwaway profile, leaving
// the live login and running sessions untouched (internal/login). Without an
// account it offers the accounts that need a login as a menu. --check lists
// them instead, with no terminal and no network: exit 0 when none does, 4 when
// any does (DESIGN A30 decision 2), and --json makes it one document on stdout.
//
// The interactive form needs a terminal on stdin and stdout and refuses with
// exit 2 before anything reads stdin, so piped bytes are never swallowed by the
// shared prompt reader. It is refused on Windows. While claude runs, the SIGINT
// handler is suspended (suspendSigint): the child owns the terminal and Ctrl-C.
// Exit status: 0 ok, 1 error or the named account not signed in, 2 usage or no
// terminal, 4 (--check) accounts need a login, 130 interrupted.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/lifecycle"
	"git.dpemmons.com/dpemmons/cswap/internal/login"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/printer"
	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
)

// newLoginRunner builds the process seam login launches claude through. A
// package var so tests inject login.FakeRunner and never run the real claude.
var newLoginRunner = func() login.Runner { return login.NewOSRunner() }

// loginPlatform is the host platform login checks for Windows (a test seam).
var loginPlatform = platform.Detect

// loginArgs is the parsed `cswap login` command line.
type loginArgs struct {
	target           string
	check, jsonMode  bool
	sso, debug       bool
	warnDays         int
	warnDaysExplicit bool
}

// loginCommand handles `cswap login ...` (DESIGN A30). argv excludes "login";
// stdinTTY/stdoutTTY are run()'s terminal state.
func loginCommand(prog string, argv []string, s ioStreams, stdinTTY, stdoutTTY bool) int {
	loginProg := prog + " login"
	a, code, done := parseLoginArgs(prog, argv, s)
	if done {
		return code
	}
	if !a.warnDaysExplicit {
		a.warnDays = reporting.LoginWarnDays()
	}
	if a.check {
		return runLoginCheck(a, s)
	}

	// Refused before the switcher is built and before anything reads stdin:
	// the shared prompt reader would otherwise swallow piped bytes.
	if !stdinTTY || !stdoutTTY {
		errorTo(s.err, "Error: "+loginProg+" needs an interactive terminal. To list accounts that need a login: "+loginProg+" --check")
		return 2
	}

	sw, err := constructSwitcher(a.debug, s.err)
	if err != nil {
		return renderDomainError(err, false, s.out, s.err)
	}
	if code, blocked := guardRoot(s.err); blocked {
		return code
	}
	setSigintJSON(false)
	err = login.Run(login.Options{
		Store:         sw.Store,
		Runner:        newLoginRunner(),
		Prompter:      lifecycle.ActivePrompter,
		Out:           s.out,
		Err:           s.err,
		Target:        a.target,
		SSO:           a.sso,
		WarnDays:      a.warnDays,
		Environ:       os.Environ(),
		Platform:      loginPlatform(),
		SuspendSigint: suspendSigint,
	})
	switch {
	case err == nil:
		return 0
	case errors.Is(err, login.ErrNotAdded):
		return 1
	default:
		return renderDomainError(err, false, s.out, s.err)
	}
}

// parseLoginArgs parses the login grammar. done=true means return code now
// (help printed, or a usage error, exit 2).
func parseLoginArgs(prog string, argv []string, s ioStreams) (loginArgs, int, bool) {
	loginProg := prog + " login"
	var a loginArgs
	var targets []string
	setWarnDays := func(v string) (int, bool) {
		n, err := reporting.ParseLoginWarnDays(v)
		if err != nil {
			return subError(loginProg, s.err, "argument --warn-days: "+err.Error()), true
		}
		a.warnDays, a.warnDaysExplicit = n, true
		return 0, false
	}
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		switch {
		case tok == "--check":
			a.check = true
		case tok == "--json":
			a.jsonMode = true
		case tok == "--sso":
			a.sso = true
		case tok == "--debug":
			a.debug = true
		case tok == "-h" || tok == "--help":
			printer.ForceUTF8Output()
			return a, renderLoginHelp(prog, s.out), true
		case tok == "--warn-days":
			if i+1 >= len(argv) {
				return a, subError(loginProg, s.err, "argument --warn-days: expected one argument"), true
			}
			i++
			if code, bad := setWarnDays(argv[i]); bad {
				return a, code, true
			}
		case strings.HasPrefix(tok, "--warn-days="):
			if code, bad := setWarnDays(strings.TrimPrefix(tok, "--warn-days=")); bad {
				return a, code, true
			}
		case strings.HasPrefix(tok, "-") && tok != "-":
			return a, subError(loginProg, s.err, "unrecognized arguments: "+tok), true
		default:
			targets = append(targets, tok)
		}
	}
	switch {
	case len(targets) > 1:
		return a, subError(loginProg, s.err, "unrecognized arguments: "+strings.Join(targets[1:], " ")), true
	case a.jsonMode && !a.check:
		return a, subError(loginProg, s.err, "argument --json: requires --check"), true
	case a.check && len(targets) == 1:
		return a, subError(loginProg, s.err, "argument --check: not allowed with an account argument"), true
	case a.check && a.sso:
		return a, subError(loginProg, s.err, "argument --sso: not allowed with --check"), true
	}
	if len(targets) == 1 {
		a.target = targets[0]
	}
	return a, 0, false
}

// runLoginCheck is `cswap login --check [--json]`: the needs-login list from
// one no-fetch snapshot, human or one JSON document on stdout; exit 0 when the
// list is empty, 4 otherwise, 1 on a handled error.
func runLoginCheck(a loginArgs, s ioStreams) int {
	sw, err := constructSwitcher(a.debug, s.err)
	if err != nil {
		return renderDomainError(err, a.jsonMode, s.out, s.err)
	}
	if code, blocked := guardRoot(s.err); blocked {
		return code
	}
	setSigintJSON(a.jsonMode)
	rows, err := login.Check(sw.Store, a.warnDays)
	if err != nil {
		// A corrupt or unreadable roster: exit 1 (the JSON error envelope under
		// --json), never "No account needs a login." and exit 0.
		return renderDomainError(err, a.jsonMode, s.out, s.err)
	}
	if a.jsonMode {
		writeJSONIndent(s.out, reporting.NeedsLoginPayload(rows, a.warnDays))
	} else {
		login.WriteCheck(s.out, rows)
	}
	return login.CheckExitCode(rows)
}

// renderLoginHelp writes `cswap login --help` and returns 0.
func renderLoginHelp(prog string, out io.Writer) int {
	fmt.Fprintf(out, `usage: %[1]s login [-h] [--check [--json]] [--warn-days N] [--sso] [--debug] [SLOT|EMAIL|ALIAS]

Sign a managed account in again without touching the live login. Claude Code's
sign-in ('claude auth login') runs in a throwaway profile; the login it leaves
there is checked against the account you asked for and saved as that account's
stored credential. The live login, the active account and running sessions are
not changed, and the throwaway profile is deleted afterwards.

With no account, the accounts that need a login are listed to choose from
(their login expired, their refresh token is dead, or their login expires
within the warn window), or n signs in an account cswap does not manage yet.
A number with no account in it adds the sign-in there.

The live account is never signed in here: renew it with /login in Claude Code,
then run %[1]s add.

positional arguments:
  SLOT|EMAIL|ALIAS  The account to sign in again (or an empty slot number)

options:
  -h, --help        show this help message and exit
  --check           List the accounts that need a login and exit; needs no
                    terminal and makes no network call
  --json            With --check: emit one JSON document on stdout
  --warn-days N     Count a login expiring within N days (0-90) as needing a
                    login (default: $%[2]s, else %[3]d)
  --sso             Sign in with single sign-on (passed to claude auth login)
  --debug           Enable debug logging

exit status: 0 ok, 1 error or the account was not signed in, 2 usage error or
no terminal, 4 (--check) at least one account needs a login.
`, prog, reporting.LoginWarnDaysEnv, reporting.DefaultLoginWarnDays)
	return 0
}
