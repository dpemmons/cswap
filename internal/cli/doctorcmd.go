// doctorcmd.go — the `cswap doctor` pre-dispatched subcommand (Go-side
// extension, DESIGN A29; no Python counterpart).
//
// `cswap doctor [--json] [--fix] [--keychain] [--refresh] [--prune-keychain]`
// checks that every login cswap knows — Claude Code's live login and every slot
// backup — holds its own label's token, and reports the ones that do not.
// --keychain (macOS) also scans the Keychain for logins Claude Code keeps per
// CLAUDE_CONFIG_DIR. With --fix it relabels a mislabelled live login, adopts an
// unambiguous Keychain login (or a slot's own previous generation) into a slot
// holding the wrong or a dead token (with --keychain), sets aside the other
// slots holding another account's token, and reports what remains.
// --prune-keychain (needs --fix and --keychain) deletes the adopted Keychain
// logins; --refresh opts into refreshing a token nothing else can verify.
// Exit status: 0 no actionable finding, 1 handled error, 2 usage, 4 actionable
// findings remain (DESIGN A29, Output).
//
// Output discipline: --json writes exactly one indent-2 document to stdout —
// the report, or a handled error's envelope — and nothing to stderr, so a
// script can read stdout alone; the human report also goes to stdout. As for
// every command, a usage error (subError) and the root refusal (guardRoot)
// are plain text on stderr even under --json.
package cli

import (
	"context"
	"fmt"
	"io"

	"git.dpemmons.com/dpemmons/cswap/internal/core"
	"git.dpemmons.com/dpemmons/cswap/internal/doctor"
	"git.dpemmons.com/dpemmons/cswap/internal/printer"
)

// doctorCommand handles `cswap doctor ...` (DESIGN A29). argv excludes
// "doctor".
func doctorCommand(prog string, argv []string, s ioStreams) int {
	doctorProg := prog + " doctor"
	var opts doctor.Options
	var jsonMode, debug bool
	for _, tok := range argv {
		switch tok {
		case "--json":
			jsonMode = true
		case "--fix":
			opts.Fix = true
		case "--keychain":
			opts.Keychain = true
		case "--refresh":
			opts.Refresh = true
		case "--prune-keychain":
			opts.PruneKeychain = true
		case "--debug":
			debug = true
		case "-h", "--help":
			printer.ForceUTF8Output()
			return renderDoctorHelp(prog, s.out)
		default:
			return subError(doctorProg, s.err, "unrecognized arguments: "+tok)
		}
	}

	if opts.PruneKeychain && (!opts.Fix || !opts.Keychain) {
		return subError(doctorProg, s.err, "argument --prune-keychain: requires --fix and --keychain")
	}

	sw, err := constructSwitcher(debug, s.err)
	if err != nil {
		return renderDomainError(err, jsonMode, s.out, s.err)
	}
	if code, blocked := guardRoot(s.err); blocked {
		return code
	}
	setSigintJSON(jsonMode)
	return runDoctor(sw, opts, jsonMode, s)
}

// runDoctor runs the report and writes it: the JSON document or the human
// report on stdout, or a handled error (the JSON envelope on stdout in JSON
// mode, a red line on stderr otherwise). Returns the exit status.
func runDoctor(sw *core.Switcher, opts doctor.Options, jsonMode bool, s ioStreams) int {
	rep, err := sw.Doctor(context.Background(), opts)
	if err != nil {
		return renderDomainError(err, jsonMode, s.out, s.err)
	}
	if jsonMode {
		writeJSONIndent(s.out, rep)
	} else {
		doctor.WriteText(s.out, rep)
	}
	return rep.ExitCode()
}

// renderDoctorHelp writes `cswap doctor --help` and returns 0.
func renderDoctorHelp(prog string, out io.Writer) int {
	fmt.Fprintf(out, `usage: %[1]s doctor [-h] [--json] [--debug] [--fix] [--keychain] [--refresh] [--prune-keychain]

Check that Claude Code's live login and every account's stored credential hold
their own account's token. Tokens held under two labels are found offline; the
owner of each token is asked of the profile endpoint once per token, and only
with an unexpired access token. Without --fix and --refresh nothing is changed.

With --fix, only what the profile endpoint answered for is repaired: a live
login labelled as the wrong account is relabelled as its token's owner (its
token is never rewritten), and an account holding another account's token is
set aside, so nothing switches to, runs or fetches it until the right login is
added back with cswap add --slot N. No account is deleted.

With --keychain (macOS), doctor also reads the logins Claude Code keeps in the
Keychain for each CLAUDE_CONFIG_DIR it has been run with. With --fix, an
account holding the wrong or a dead token adopts the one such login that is
verifiably its own and held nowhere else (or its own previous credential); an
ambiguous match is reported and the account set aside instead. The adopted
login stays in the Keychain unless --prune-keychain.

With --refresh, an expired token that no other account and not the live login
holds (nor, with --keychain, a Keychain login it could read) is refreshed so it
can be verified: never the live login's or its account's (the active one, or
the one it is labelled as), a set-aside account's, or one a cswap run session
is using, and nothing while the live login cannot be read. The new credential
is saved back where it came from before it is used. An account's refresh token
the server rejects is recorded dead and never retried; a Keychain login's is
reported, and tried again on a later run.

options:
  -h, --help        show this help message and exit
  --json            Emit the report as one JSON document on stdout
  --debug           Enable debug logging
  --fix             Relabel the live login, adopt verified logins (with
                    --keychain), and set aside accounts holding another
                    account's token
  --keychain        Scan the macOS Keychain for Claude Code's per-directory
                    logins
  --refresh         Refresh an expired token no other holder read this run
                    holds, saving it back before use, so it can be verified
                    (never the live login's)
  --prune-keychain  Delete each Keychain login adopted this run, if unchanged
                    since (requires --fix and --keychain)

exit status: 0 nothing to act on, 1 error, 2 usage error, 4 findings remain
(after --fix: findings its repairs did not resolve).
`, prog)
	return 0
}
