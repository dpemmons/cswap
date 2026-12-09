// login_test.go — pins for the `cswap login` orchestrator (DESIGN A30).
//
// No test runs claude or touches the real Keychain: FakeRunner stands in for
// `claude auth login` and writes a fake login into the CLAUDE_CONFIG_DIR it is
// handed, and the store is built over keychain.NewFake(). Each test names the
// rule it pins; the rule's guard reddens it.
package login

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/lifecycle"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/reporting"
	"git.dpemmons.com/dpemmons/cswap/internal/sessprofile"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

// loginTestNow is every login test's wall clock.
var loginTestNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

const fakeClaude = "/fake/bin/claude"

// lwAcct is one seeded managed account.
type lwAcct struct {
	num                       int
	email, org, orgName, kind string
	creds                     string // "" = no backup credential
}

// loginWorld is a store over a fresh $HOME and a fake Keychain, a FakeRunner
// standing in for claude, a scripted prompter, and captured output.
type loginWorld struct {
	t       *testing.T
	s       *store.Store
	kc      *keychain.Fake
	runner  *FakeRunner
	prompts *scriptPrompter
	out     bytes.Buffer
	errb    bytes.Buffer
	lcOut   bytes.Buffer // lifecycle's human output (add's "Updated …" lines)

	hooks []TermHooks // recorded by the WatchTermination seam
	stops int
}

func newLoginWorld(t *testing.T) *loginWorld {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("cswap login is refused on Windows")
	}
	testutil.Setenv(t, "HOME", t.TempDir())
	testutil.Unsetenv(t, "CLAUDE_CONFIG_DIR")
	testutil.Unsetenv(t, "XDG_DATA_HOME")
	testutil.Setenv(t, "NO_COLOR", "1")
	kc := keychain.NewFake()
	s, err := store.New(store.Options{
		Clock:    testutil.FixedClock(t, loginTestNow.Format(time.RFC3339)),
		Keychain: kc,
		Stderr:   &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	if err := s.SetupDirectories(); err != nil {
		t.Fatal(err)
	}
	w := &loginWorld{t: t, s: s, kc: kc, runner: &FakeRunner{Paths: map[string]string{"claude": fakeClaude}}}
	prevOut := lifecycle.Output
	lifecycle.Output = &w.lcOut
	t.Cleanup(func() { lifecycle.Output = prevOut })
	return w
}

// credsAt is an OAuth credential with an unexpired access token and the given
// hard login expiry.
func credsAt(token string, loginExpires time.Time) string {
	b, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken":           "at-" + token,
		"refreshToken":          "rt-" + token,
		"expiresAt":             loginTestNow.Add(time.Hour).UnixMilli(),
		"refreshTokenExpiresAt": loginExpires.UnixMilli(),
		"scopes":                []string{"user:inference"},
	}})
	return string(b)
}

func days(n int) time.Time { return loginTestNow.Add(time.Duration(n) * 24 * time.Hour) }

// configFor is a Claude config text carrying an oauthAccount identity.
func configFor(email, org, orgName string) string {
	acct := map[string]any{"emailAddress": email, "accountUuid": "uuid-" + email,
		"organizationUuid": nil, "organizationName": nil}
	if org != "" {
		acct["organizationUuid"] = org
	}
	if orgName != "" {
		acct["organizationName"] = orgName
	}
	b, _ := json.Marshal(map[string]any{"oauthAccount": acct})
	return string(b)
}

// seed writes sequence.json (activeAccountNumber = active) and each account's
// backups.
func (w *loginWorld) seed(active int, accts ...lwAcct) {
	w.t.Helper()
	records := map[string]any{}
	var seq []int
	for _, a := range accts {
		rec := map[string]any{"email": a.email, "uuid": "uuid-" + a.email,
			"organizationUuid": a.org, "organizationName": a.orgName, "added": "2026-11-01T00:00:00Z"}
		if a.kind != "" {
			rec["kind"] = a.kind
		}
		records[strconv.Itoa(a.num)] = rec
		seq = append(seq, a.num)
		if a.creds != "" {
			if err := w.s.Creds.WriteBackup(strconv.Itoa(a.num), a.email, a.creds); err != nil {
				w.t.Fatal(err)
			}
		}
		if err := w.s.WriteAccountConfig(strconv.Itoa(a.num), a.email, configFor(a.email, a.org, a.orgName)); err != nil {
			w.t.Fatal(err)
		}
	}
	sort.Ints(seq)
	b, _ := json.Marshal(map[string]any{"activeAccountNumber": active, "lastUpdated": "",
		"sequence": seq, "accounts": records})
	if err := os.WriteFile(w.s.SequenceFile, b, 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// live writes the live login: ~/.claude.json and ~/.claude/.credentials.json.
func (w *loginWorld) live(email, org, orgName, creds string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.s.Home, ".claude.json"), []byte(configFor(email, org, orgName)), 0o600); err != nil {
		w.t.Fatal(err)
	}
	dir := filepath.Join(w.s.Home, ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(creds), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// Default world: slot 1 dp (live, recorded active, login expiring in 5d),
// slot 2 bob (personal, login expiring in 3d), slot 3 alice (Corp, login
// expired 2d ago).
var (
	dpCreds    = credsAt("dp", days(5))
	bobCreds   = credsAt("bob", days(3))
	aliceCreds = credsAt("alice", days(-2))
)

func (w *loginWorld) seedDefault() {
	w.t.Helper()
	w.seed(1,
		lwAcct{num: 1, email: "dp@x.com", creds: dpCreds},
		lwAcct{num: 2, email: "bob@x.com", creds: bobCreds},
		lwAcct{num: 3, email: "alice@corp.com", org: "org-corp", orgName: "Corp", creds: aliceCreds},
	)
	w.live("dp@x.com", "", "", dpCreds)
}

// signsInAs is a fake claude that leaves a completed login in its profile.
func signsInAs(email, org, orgName, creds string) func(InteractiveCall) (int, error) {
	return func(c InteractiveCall) (int, error) {
		writeFakeLogin(c, configFor(email, org, orgName), creds)
		return 0, nil
	}
}

// writeFakeLogin writes a config and a credentials file into the call's
// CLAUDE_CONFIG_DIR (either may be "" to leave it out).
func writeFakeLogin(c InteractiveCall, config, creds string) {
	cfg := c.Getenv("CLAUDE_CONFIG_DIR")
	if config != "" {
		_ = os.WriteFile(filepath.Join(cfg, ".claude.json"), []byte(config), 0o600)
	}
	if creds != "" {
		_ = os.WriteFile(filepath.Join(cfg, sessprofile.CredentialsFileName), []byte(creds), 0o600)
	}
}

// sequence returns the claude calls' behaviours in turn.
func sequence(fns ...func(InteractiveCall) (int, error)) func(InteractiveCall) (int, error) {
	i := 0
	return func(c InteractiveCall) (int, error) {
		fn := fns[min(i, len(fns)-1)]
		i++
		return fn(c)
	}
}

// scriptPrompter answers prompts from a script and records each question;
// past the script it reports EOF.
type scriptPrompter struct {
	answers []string
	asked   []string
	onAsk   func(msg string)
}

func (p *scriptPrompter) Prompt(msg string) (string, bool) {
	p.asked = append(p.asked, msg)
	if p.onAsk != nil {
		p.onAsk(msg)
	}
	if len(p.answers) == 0 {
		return "", false
	}
	a := p.answers[0]
	p.answers = p.answers[1:]
	return a, true
}
func (p *scriptPrompter) Secret(string) (string, bool) { return "", false }
func (p *scriptPrompter) StdinLine() (string, bool)    { return "", false }

// opts is the world's Run options for target. The environment carries an auth
// override and a foreign CLAUDE_CONFIG_DIR that the child must never see.
func (w *loginWorld) opts(target string, answers ...string) Options {
	w.prompts = &scriptPrompter{answers: answers}
	return Options{
		Store:    w.s,
		Runner:   w.runner,
		Prompter: w.prompts,
		Out:      &w.out,
		Err:      &w.errb,
		Target:   target,
		WarnDays: 7,
		Environ:  []string{"PATH=/usr/bin", "ANTHROPIC_API_KEY=sk-ant-api-leak", "CLAUDE_CONFIG_DIR=/elsewhere"},
		Platform: platform.Detect(),
		WatchTermination: func(_ Runner, h TermHooks) func() {
			w.hooks = append(w.hooks, h)
			return func() { w.stops++ }
		},
	}
}

func (w *loginWorld) run(target string, answers ...string) error {
	return Run(w.opts(target, answers...))
}

func (w *loginWorld) backup(num int, email string) string {
	w.t.Helper()
	c, _ := w.s.ReadAccountCredentials(strconv.Itoa(num), email)
	return c
}

func (w *loginWorld) roster() *store.SequenceData {
	w.t.Helper()
	data, err := w.s.ReadSequence()
	if err != nil || data == nil {
		w.t.Fatalf("ReadSequence = %v, %v", data, err)
	}
	return data
}

func (w *loginWorld) activeNumber() int {
	w.t.Helper()
	data := w.roster()
	if data.ActiveAccountNumber == nil {
		w.t.Fatal("activeAccountNumber is null")
	}
	return *data.ActiveAccountNumber
}

func (w *loginWorld) slotOf(email, org string) string {
	return w.s.FindAccountSlot(w.roster(), email, org)
}

// leftoverDirs lists the sign-in profiles still under login-tmp.
func (w *loginWorld) leftoverDirs() []string {
	entries, _ := os.ReadDir(filepath.Join(w.s.BackupDir(), "login-tmp"))
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "r-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// storeBytes snapshots sequence.json, every backup file and every item in the
// fake Keychain, for "nothing was written" checks. The Keychain matters on
// macOS, where slot backups (and the retained previous generation) live there
// rather than under CredentialsDir.
func (w *loginWorld) storeBytes() map[string]string {
	w.t.Helper()
	out := map[string]string{}
	for _, dir := range []string{filepath.Dir(w.s.SequenceFile), w.s.ConfigsDir, w.s.CredentialsDir} {
		_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err != nil || fi.IsDir() || strings.Contains(p, "login-tmp") || strings.HasSuffix(p, ".lock") {
				return nil
			}
			b, _ := os.ReadFile(p)
			out[p] = string(b)
			return nil
		})
	}
	for k, v := range w.kc.Snapshot() {
		out["keychain:"+k[0]+"/"+k[1]] = v
	}
	return out
}

func (w *loginWorld) liveFiles() [2]string {
	a, _ := os.ReadFile(filepath.Join(w.s.Home, ".claude.json"))
	b, _ := os.ReadFile(filepath.Join(w.s.Home, ".claude", ".credentials.json"))
	return [2]string{string(a), string(b)}
}

func wantKind(t *testing.T, err error, kind cerr.Kind, substr string) {
	t.Helper()
	var ce *cerr.Error
	if !errors.As(err, &ce) || ce.Kind != kind {
		t.Fatalf("err = %v (%T), want a %s", err, err, kind)
	}
	if !strings.Contains(ce.Msg, substr) {
		t.Errorf("err = %q, want it to contain %q", ce.Msg, substr)
	}
}

func envHas(env []string, key string) bool {
	return slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, key+"=") })
}

// ---- named target -----------------------------------------------------------

// A named account is signed in with `claude auth login --email <its email>` in
// a throwaway profile — cwd <root>/work, CLAUDE_CONFIG_DIR <root>/cfg, the auth
// overrides scrubbed — and its slot is refreshed in place with exactly the
// login read back. The recorded active slot stays where it was
// (KeepRecordedActive), the live login is untouched, and the profile is gone.
func TestRunNamedAccountRefreshesInPlace(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	fresh := credsAt("alice-new", days(30))
	w.runner.OnInteractive = signsInAs("alice@corp.com", "org-corp", "Corp", fresh)
	liveBefore := w.liveFiles()

	if err := w.run("3"); err != nil {
		t.Fatalf("Run = %v\nout:\n%s", err, w.out.String())
	}
	calls := w.runner.Calls()
	if len(calls) != 1 {
		t.Fatalf("claude ran %d times, want 1", len(calls))
	}
	c := calls[0]
	if c.Bin != fakeClaude {
		t.Errorf("bin = %q, want the LookPath result %q", c.Bin, fakeClaude)
	}
	if want := []string{"claude", "auth", "login", "--email", "alice@corp.com"}; !slices.Equal(c.Argv, want) {
		t.Errorf("argv = %q, want %q", c.Argv, want)
	}
	root := filepath.Dir(c.Dir)
	if filepath.Base(c.Dir) != "work" || filepath.Dir(root) != filepath.Join(w.s.BackupDir(), "login-tmp") {
		t.Errorf("cwd = %q, want <backup>/login-tmp/r-*/work", c.Dir)
	}
	if got := c.Getenv("CLAUDE_CONFIG_DIR"); got != filepath.Join(root, "cfg") {
		t.Errorf("CLAUDE_CONFIG_DIR = %q, want %q", got, filepath.Join(root, "cfg"))
	}
	if envHas(c.Env, "ANTHROPIC_API_KEY") {
		t.Errorf("the child env carries ANTHROPIC_API_KEY: %q", c.Env)
	}
	if got := w.backup(3, "alice@corp.com"); got != fresh {
		t.Errorf("slot 3 backup = %q, want the new login", got)
	}
	if got := w.activeNumber(); got != 1 {
		t.Errorf("activeAccountNumber = %d, want 1 (kept)", got)
	}
	if w.liveFiles() != liveBefore {
		t.Error("the live login files changed")
	}
	if left := w.leftoverDirs(); len(left) != 0 {
		t.Errorf("sign-in profiles left behind: %v", left)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("profile root %s still exists (err %v)", root, err)
	}
	exp := days(30)
	for _, want := range []string{
		"Opening Claude Code's sign-in for alice@corp.com in a throwaway profile.",
		"Your live login and running sessions are not touched.",
		"Logged in as alice@corp.com [Corp].",
		fmt.Sprintf("Login expires %s (in 30d).", exp.Local().Format("2006-01-02")),
	} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, w.out.String())
		}
	}
	if !strings.Contains(w.lcOut.String(), "Updated credentials for Account 3") {
		t.Errorf("add output = %q, want the refresh line", w.lcOut.String())
	}
	if len(w.prompts.asked) != 0 {
		t.Errorf("a matched named account asked %q, want no question", w.prompts.asked)
	}
}

// --sso is passed through to `claude auth login`, after --email.
func TestRunPassesSSOThrough(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	w.runner.OnInteractive = signsInAs("alice@corp.com", "org-corp", "Corp", credsAt("a2", days(30)))
	o := w.opts("alice@corp.com")
	o.SSO = true
	if err := Run(o); err != nil {
		t.Fatal(err)
	}
	want := []string{"claude", "auth", "login", "--email", "alice@corp.com", "--sso"}
	if got := w.runner.Calls()[0].Argv; !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

// The live account is refused on every path: named (before claude runs), and
// captured — whether the round was untargeted or for another account — with
// nothing written. Its credential is the live login cswap login never touches.
func TestRunRefusesTheLiveAccount(t *testing.T) {
	t.Run("named", func(t *testing.T) {
		w := newLoginWorld(t)
		w.seedDefault()
		err := w.run("1")
		wantKind(t, err, cerr.KindValidation, "is the live login")
		if !strings.Contains(err.Error(), "/login in Claude Code") || !strings.Contains(err.Error(), "cswap add") {
			t.Errorf("refusal %q lacks the renewal guidance", err)
		}
		if n := len(w.runner.Calls()); n != 0 {
			t.Errorf("claude ran %d times for the live account, want 0", n)
		}
	})
	t.Run("captured on the menu", func(t *testing.T) {
		w := newLoginWorld(t)
		w.seedDefault()
		before := w.storeBytes()
		w.runner.OnInteractive = signsInAs("dp@x.com", "", "", credsAt("dp-new", days(30)))
		err := w.run("", "n", "")
		if !errors.Is(err, ErrNotAdded) {
			t.Fatalf("Run = %v, want ErrNotAdded (a round failed)", err)
		}
		if !strings.Contains(w.errb.String(), "is the live login") {
			t.Errorf("stderr = %q, want the live-account refusal", w.errb.String())
		}
		if after := w.storeBytes(); !mapsEqual(before, after) {
			t.Error("the store changed")
		}
	})
	t.Run("captured for another account", func(t *testing.T) {
		w := newLoginWorld(t)
		w.seedDefault()
		before := w.storeBytes()
		w.runner.OnInteractive = signsInAs("dp@x.com", "", "", credsAt("dp-new", days(30)))
		err := w.run("3", "a")
		wantKind(t, err, cerr.KindValidation, "is the live login")
		if len(w.prompts.asked) != 0 {
			t.Errorf("asked %q before refusing, want the refusal first", w.prompts.asked)
		}
		if after := w.storeBytes(); !mapsEqual(before, after) {
			t.Error("the store changed")
		}
	})
}

// An identity two slots hold is refused: a named target before claude runs,
// and a captured login before anything is written.
func TestRunRefusesADuplicatedIdentity(t *testing.T) {
	seedDup := func(w *loginWorld) {
		w.seed(1,
			lwAcct{num: 1, email: "dp@x.com", creds: dpCreds},
			lwAcct{num: 3, email: "alice@corp.com", org: "org-corp", orgName: "Corp", creds: aliceCreds},
			lwAcct{num: 5, email: "alice@corp.com", org: "org-corp", orgName: "Corp", creds: credsAt("alice5", days(20))},
		)
		w.live("dp@x.com", "", "", dpCreds)
	}
	t.Run("named", func(t *testing.T) {
		w := newLoginWorld(t)
		seedDup(w)
		wantKind(t, w.run("3"), cerr.KindConfig, "held by more than one account (3, 5)")
		if n := len(w.runner.Calls()); n != 0 {
			t.Errorf("claude ran %d times, want 0", n)
		}
	})
	t.Run("captured", func(t *testing.T) {
		w := newLoginWorld(t)
		seedDup(w)
		before := w.storeBytes()
		w.runner.OnInteractive = signsInAs("alice@corp.com", "org-corp", "Corp", credsAt("alice-new", days(30)))
		if err := w.run("", "n", ""); !errors.Is(err, ErrNotAdded) {
			t.Fatalf("Run = %v, want ErrNotAdded", err)
		}
		if !strings.Contains(w.errb.String(), "held by more than one account (3, 5)") {
			t.Errorf("stderr = %q, want the duplicate refusal", w.errb.String())
		}
		if after := w.storeBytes(); !mapsEqual(before, after) {
			t.Error("the store changed")
		}
	})
}

// An unknown email or alias is refused before claude runs, pointing at the
// menu's n.
func TestRunUnknownTargetPointsAtTheMenu(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	wantKind(t, w.run("nobody@x.com"), cerr.KindAccountNotFound, "run 'cswap login' and choose n")
	if n := len(w.runner.Calls()); n != 0 {
		t.Errorf("claude ran %d times, want 0", n)
	}
}

// An API-key account is not signed in by cswap login.
func TestRunRefusesAnAPIKeyAccount(t *testing.T) {
	w := newLoginWorld(t)
	w.seed(1,
		lwAcct{num: 1, email: "dp@x.com", creds: dpCreds},
		lwAcct{num: 4, email: "key@x.com", kind: "api_key", creds: "sk-ant-api03-xyz"},
	)
	w.live("dp@x.com", "", "", dpCreds)
	wantKind(t, w.run("4"), cerr.KindValidation, "API-key account")
	if n := len(w.runner.Calls()); n != 0 {
		t.Errorf("claude ran %d times, want 0", n)
	}
}

// ---- the mismatch prompt ----------------------------------------------------

// Signed in as someone else for a named account, r retries — as the target
// again, with --email, in a FRESH profile (the first one is gone) — and the
// second sign-in is added. Nothing of the wrong login is saved.
func TestRunMismatchRetryUsesAFreshProfile(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	fresh := credsAt("alice-new", days(30))
	w.runner.OnInteractive = sequence(
		signsInAs("eve@x.com", "", "", credsAt("eve", days(30))),
		signsInAs("alice@corp.com", "org-corp", "Corp", fresh),
	)
	if err := w.run("3", "r"); err != nil {
		t.Fatalf("Run = %v\n%s", err, w.out.String())
	}
	calls := w.runner.Calls()
	if len(calls) != 2 {
		t.Fatalf("claude ran %d times, want 2", len(calls))
	}
	for i, c := range calls {
		if want := []string{"claude", "auth", "login", "--email", "alice@corp.com"}; !slices.Equal(c.Argv, want) {
			t.Errorf("call %d argv = %q, want %q", i, c.Argv, want)
		}
	}
	if calls[0].Dir == calls[1].Dir {
		t.Errorf("the retry reused profile %s", calls[0].Dir)
	}
	for _, want := range []string{
		"Logged in as eve@x.com [personal], not alice@corp.com [Corp].",
		"r) retry as alice@corp.com (sign out of eve@x.com in the browser first)",
		"a) add eve@x.com [personal] as a new account (Account 4) instead",
		"q) discard this login\n",
	} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, w.out.String())
		}
	}
	if got := w.slotOf("eve@x.com", ""); got != "" {
		t.Errorf("eve was saved as Account %s", got)
	}
	if got := w.backup(3, "alice@corp.com"); got != fresh {
		t.Errorf("slot 3 backup = %q, want the retried login", got)
	}
	if left := w.leftoverDirs(); len(left) != 0 {
		t.Errorf("sign-in profiles left behind: %v", left)
	}
}

// a accepts the login for its own account: a managed one is refreshed in place
// (the named account is not touched) and the recorded active slot stays.
func TestRunMismatchAcceptRefreshesTheLoginsOwnAccount(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	freshBob := credsAt("bob-new", days(30))
	w.runner.OnInteractive = signsInAs("bob@x.com", "", "", freshBob)
	if err := w.run("3", "a"); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if !strings.Contains(w.out.String(), "a) refresh Account 2 (bob@x.com [personal]) with this login instead") {
		t.Errorf("output lacks the refresh option:\n%s", w.out.String())
	}
	if got := w.backup(2, "bob@x.com"); got != freshBob {
		t.Errorf("slot 2 backup = %q, want bob's new login", got)
	}
	if got := w.backup(3, "alice@corp.com"); got != aliceCreds {
		t.Errorf("slot 3 backup changed to %q", got)
	}
	if got := w.activeNumber(); got != 1 {
		t.Errorf("activeAccountNumber = %d, want 1", got)
	}
}

// q discards the login: nothing is written, the named run reports not-added
// (exit 1), and the profile is gone.
func TestRunMismatchQuitWritesNothing(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	before := w.storeBytes()
	w.runner.OnInteractive = signsInAs("bob@x.com", "", "", credsAt("bob-new", days(30)))
	if err := w.run("3", "q"); !errors.Is(err, ErrNotAdded) {
		t.Fatalf("Run = %v, want ErrNotAdded", err)
	}
	if after := w.storeBytes(); !mapsEqual(before, after) {
		t.Error("the store changed")
	}
	if left := w.leftoverDirs(); len(left) != 0 {
		t.Errorf("sign-in profiles left behind: %v", left)
	}
}

// From the menu, the mismatch prompt's q ends only the round (the menu asks
// "Another login?" next), so its label must not promise to quit.
func TestRunMenuMismatchQuitLabelDoesNotPromiseQuit(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	w.runner.OnInteractive = signsInAs("bob@x.com", "", "", credsAt("bob-new", days(30)))
	if err := w.run("", "1", "q", ""); err != nil {
		t.Fatalf("Run = %v\n%s", err, w.out.String())
	}
	out := w.out.String()
	if !strings.Contains(out, "  q) discard this login\n") {
		t.Errorf("output lacks the q) option:\n%s", out)
	}
	if strings.Contains(out, "discard this login and quit") {
		t.Errorf("the menu's mismatch q) promises to quit, but the menu continues:\n%s", out)
	}
	if !slices.Contains(w.prompts.asked, "Another login? [y/N] ") {
		t.Errorf("asked %q, want the menu to continue after q", w.prompts.asked)
	}
}

// Same email, wrong organization: the r) hint names the organization to choose,
// never "sign out of <the same email>" (which would sign the same user back in).
func TestRunSameEmailOtherOrgRetryHintNamesTheOrganization(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	w.runner.OnInteractive = signsInAs("alice@corp.com", "org-other", "Other", credsAt("alice-other", days(30)))
	if err := w.run("3", "q"); !errors.Is(err, ErrNotAdded) {
		t.Fatalf("Run = %v, want ErrNotAdded", err)
	}
	out := w.out.String()
	if !strings.Contains(out, "r) retry as alice@corp.com [Corp] (choose that organization when signing in)") {
		t.Errorf("output lacks the organization retry hint:\n%s", out)
	}
	if strings.Contains(out, "sign out of alice@corp.com") {
		t.Errorf("the hint tells the user to sign out of the account they must sign in as:\n%s", out)
	}
}

// A sign-in whose identity an API-key account holds is never offered as a
// refresh of it (the add would refuse it, and the key must survive): from the
// menu's n and a numeric empty slot it is refused before any question; on a
// mismatch the accept option is withheld. The API key is never overwritten.
func TestRunNeverOffersARefreshOfAnAPIKeyAccount(t *testing.T) {
	const apiKey = "sk-ant-api03-xyz"
	setup := func(t *testing.T) *loginWorld {
		w := newLoginWorld(t)
		w.seed(1,
			lwAcct{num: 1, email: "dp@x.com", creds: dpCreds},
			lwAcct{num: 3, email: "alice@corp.com", org: "org-corp", orgName: "Corp", creds: aliceCreds},
			lwAcct{num: 4, email: "key@x.com", kind: "api_key", creds: apiKey},
		)
		w.live("dp@x.com", "", "", dpCreds)
		w.runner.OnInteractive = signsInAs("key@x.com", "", "", credsAt("key-oauth", days(30)))
		return w
	}
	keyKept := func(t *testing.T, w *loginWorld) {
		t.Helper()
		if got := w.backup(4, "key@x.com"); got != apiKey {
			t.Errorf("slot 4 (API key) backup = %q, want the key kept", got)
		}
		if rec, _ := recordFields(w.roster(), "4"); rec.kind != "api_key" {
			t.Errorf("slot 4 kind = %q, want api_key", rec.kind)
		}
	}
	t.Run("menu n", func(t *testing.T) {
		w := setup(t)
		if err := w.run("", "n", "", ""); !errors.Is(err, ErrNotAdded) {
			t.Fatalf("Run = %v, want ErrNotAdded", err)
		}
		for _, q := range w.prompts.asked {
			if strings.Contains(q, "Refresh") {
				t.Errorf("asked %q: an API-key account is never offered a refresh", q)
			}
		}
		if !strings.Contains(w.errb.String(), "is Account 4, an API-key account; an OAuth login cannot refresh it") {
			t.Errorf("stderr lacks the API-key refusal:\n%s", w.errb.String())
		}
		keyKept(t, w)
	})
	t.Run("numeric empty slot", func(t *testing.T) {
		w := setup(t)
		wantKind(t, w.run("7", "a"), cerr.KindValidation, "an API-key account; an OAuth login cannot refresh it")
		if strings.Contains(w.out.String(), "a) refresh Account 4") {
			t.Errorf("offered a refresh of the API-key account:\n%s", w.out.String())
		}
		keyKept(t, w)
	})
	t.Run("mismatch", func(t *testing.T) {
		w := setup(t)
		if err := w.run("3", "a", "q"); !errors.Is(err, ErrNotAdded) {
			t.Fatalf("Run = %v, want ErrNotAdded", err)
		}
		if strings.Contains(w.out.String(), "a) refresh Account 4") {
			t.Errorf("offered a refresh of the API-key account:\n%s", w.out.String())
		}
		if !slices.Contains(w.prompts.asked, "Choose r or q: ") {
			t.Errorf("asked %q, want the r/q choice", w.prompts.asked)
		}
		keyKept(t, w)
	})
}

// A same-email login in another organization is a different account: on a
// named target the accept option adds it as a new account (never "refresh"),
// and from the menu's n it is confirmed and added as a new slot, the existing
// account untouched.
func TestRunSameEmailOtherOrgIsANewAccount(t *testing.T) {
	other := credsAt("alice-other", days(30))
	t.Run("named target", func(t *testing.T) {
		w := newLoginWorld(t)
		w.seedDefault()
		w.runner.OnInteractive = signsInAs("alice@corp.com", "org-other", "Other", other)
		if err := w.run("3", "a"); err != nil {
			t.Fatalf("Run = %v", err)
		}
		out := w.out.String()
		if !strings.Contains(out, "the same email in a different organization than Account 3") ||
			!strings.Contains(out, "a) add alice@corp.com [Other] as a new account (Account 4) instead") {
			t.Errorf("output does not word it as a new account:\n%s", out)
		}
		if got := w.slotOf("alice@corp.com", "org-other"); got != "4" {
			t.Errorf("the other-org login is in slot %q, want 4", got)
		}
		if got := w.backup(3, "alice@corp.com"); got != aliceCreds {
			t.Errorf("slot 3 changed to %q", got)
		}
	})
	t.Run("menu n", func(t *testing.T) {
		w := newLoginWorld(t)
		w.seedDefault()
		w.runner.OnInteractive = signsInAs("alice@corp.com", "org-other", "Other", other)
		if err := w.run("", "n", "", ""); err != nil {
			t.Fatalf("Run = %v", err)
		}
		if !slices.Contains(w.prompts.asked, "Add alice@corp.com [Other] as Account 4? [Y/n] ") {
			t.Errorf("asked %q, want the add confirmation", w.prompts.asked)
		}
		for _, q := range w.prompts.asked {
			if strings.Contains(q, "Refresh") {
				t.Errorf("asked %q: a different organization is never a refresh", q)
			}
		}
		if !strings.Contains(w.out.String(), "alice@corp.com [Corp] is already Account 3; this login is in a different organization") {
			t.Errorf("output lacks the other-organization note:\n%s", w.out.String())
		}
		if got := w.slotOf("alice@corp.com", "org-other"); got != "4" {
			t.Errorf("slot = %q, want 4", got)
		}
		if got := w.backup(3, "alice@corp.com"); got != aliceCreds {
			t.Errorf("slot 3 changed")
		}
	})
}

// ---- numeric empty slot -----------------------------------------------------

// A number with no account in it: claude runs without --email; an unmanaged
// login is confirmed and lands in exactly that slot; a login already managed
// elsewhere is offered as a refresh of its own slot (pointing at cswap move),
// never moved; q writes nothing.
func TestRunNumericEmptySlot(t *testing.T) {
	t.Run("new account lands in that slot", func(t *testing.T) {
		w := newLoginWorld(t)
		w.seedDefault()
		w.runner.OnInteractive = signsInAs("carol@x.com", "org-c", "Carol Org", credsAt("carol", days(30)))
		if err := w.run("7", ""); err != nil {
			t.Fatalf("Run = %v", err)
		}
		if want := []string{"claude", "auth", "login"}; !slices.Equal(w.runner.Calls()[0].Argv, want) {
			t.Errorf("argv = %q, want %q", w.runner.Calls()[0].Argv, want)
		}
		if !slices.Contains(w.prompts.asked, "Add carol@x.com [Carol Org] as Account 7? [Y/n] ") {
			t.Errorf("asked %q, want the add confirmation", w.prompts.asked)
		}
		if got := w.slotOf("carol@x.com", "org-c"); got != "7" {
			t.Errorf("carol is in slot %q, want 7", got)
		}
		if got := w.activeNumber(); got != 1 {
			t.Errorf("activeAccountNumber = %d, want 1", got)
		}
	})
	t.Run("managed login refreshes its own slot", func(t *testing.T) {
		w := newLoginWorld(t)
		w.seedDefault()
		fresh := credsAt("bob-new", days(30))
		w.runner.OnInteractive = signsInAs("bob@x.com", "", "", fresh)
		if err := w.run("7", "a"); err != nil {
			t.Fatalf("Run = %v", err)
		}
		if !strings.Contains(w.out.String(), "run 'cswap move 2 7'") {
			t.Errorf("output lacks the cswap move pointer:\n%s", w.out.String())
		}
		if got := w.slotOf("bob@x.com", ""); got != "2" {
			t.Errorf("bob is in slot %q, want 2 (never moved)", got)
		}
		if _, held := w.roster().Accounts["7"]; held {
			t.Error("slot 7 was created")
		}
		if got := w.backup(2, "bob@x.com"); got != fresh {
			t.Errorf("slot 2 backup = %q, want the new login", got)
		}
	})
	t.Run("quit writes nothing", func(t *testing.T) {
		w := newLoginWorld(t)
		w.seedDefault()
		before := w.storeBytes()
		w.runner.OnInteractive = signsInAs("bob@x.com", "", "", credsAt("bob-new", days(30)))
		if err := w.run("7", "q"); !errors.Is(err, ErrNotAdded) {
			t.Fatalf("Run = %v, want ErrNotAdded", err)
		}
		if after := w.storeBytes(); !mapsEqual(before, after) {
			t.Error("the store changed")
		}
	})
}

// ---- the menu ---------------------------------------------------------------

// The untargeted run lists the accounts that need a login — broken first, then
// expiring soonest first; the active account listed with "-" and its renewal
// guidance and not offered as a choice — and the chosen account is signed in
// with --email.
func TestRunMenuOffersTheNeedsLoginList(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	fresh := credsAt("alice-new", days(30))
	w.runner.OnInteractive = signsInAs("alice@corp.com", "org-corp", "Corp", fresh)
	if err := w.run("", "1", ""); err != nil {
		t.Fatalf("Run = %v\n%s", err, w.out.String())
	}
	out := w.out.String()
	wantLines := []string{
		"Accounts that need a login:",
		"  1)  3  alice@corp.com [Corp]  login expired 2d ago",
		"  2)  2  bob@x.com [personal]   login expires in 3d",
		"  -   1  dp@x.com [personal]    login expires in 5d — active account: renew with /login in Claude Code, then 'cswap add'",
		"(or switch to another account first, then 'cswap login 1')",
	}
	at := 0
	for _, want := range wantLines {
		i := strings.Index(out[at:], want)
		if i < 0 {
			t.Fatalf("menu missing (or out of order) %q:\n%s", want, out)
		}
		at += i + len(want)
	}
	if len(w.prompts.asked) < 2 || w.prompts.asked[0] != "Choose 1-2, n = new account, q = quit: " {
		t.Errorf("asked %q, want the 1-2 choice prompt first", w.prompts.asked)
	}
	if w.prompts.asked[len(w.prompts.asked)-1] != "Another login? [y/N] " {
		t.Errorf("last question = %q, want Another login?", w.prompts.asked[len(w.prompts.asked)-1])
	}
	if want := []string{"claude", "auth", "login", "--email", "alice@corp.com"}; !slices.Equal(w.runner.Calls()[0].Argv, want) {
		t.Errorf("argv = %q, want %q", w.runner.Calls()[0].Argv, want)
	}
	if got := w.backup(3, "alice@corp.com"); got != fresh {
		t.Errorf("slot 3 backup = %q, want the new login", got)
	}
}

// The menu's n signs in an account cswap does not manage: no --email, an
// "Add … as Account N?" confirmation, a new slot, the active slot kept.
func TestRunMenuNewAccount(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	w.runner.OnInteractive = signsInAs("carol@x.com", "org-c", "Carol Org", credsAt("carol", days(30)))
	if err := w.run("", "n", "", "n"); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if want := []string{"claude", "auth", "login"}; !slices.Equal(w.runner.Calls()[0].Argv, want) {
		t.Errorf("argv = %q, want %q (no --email for a new account)", w.runner.Calls()[0].Argv, want)
	}
	if !slices.Contains(w.prompts.asked, "Add carol@x.com [Carol Org] as Account 4? [Y/n] ") {
		t.Errorf("asked %q, want the add confirmation", w.prompts.asked)
	}
	if got := w.slotOf("carol@x.com", "org-c"); got != "4" {
		t.Errorf("carol is in slot %q, want 4", got)
	}
	if got := w.activeNumber(); got != 1 {
		t.Errorf("activeAccountNumber = %d, want 1", got)
	}
}

// Declining the new-account confirmation writes nothing.
func TestRunMenuNewAccountDeclinedWritesNothing(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	before := w.storeBytes()
	w.runner.OnInteractive = signsInAs("carol@x.com", "org-c", "Carol Org", credsAt("carol", days(30)))
	if err := w.run("", "n", "n", "n"); err != nil {
		t.Fatalf("Run = %v (a declined add is not a failure)", err)
	}
	if after := w.storeBytes(); !mapsEqual(before, after) {
		t.Error("the store changed")
	}
}

// With nothing to offer the menu says so and still offers n; q quits cleanly.
// A roster that cannot be read is refused by the menu, not listed as "No
// account needs a login." (the snapshot reads it as empty): nothing is offered
// or asked and claude never runs.
func TestRunMenuRefusesACorruptRoster(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	if err := os.WriteFile(w.s.SequenceFile, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantKind(t, w.run("", "n"), cerr.KindConfig, "cannot be read")
	if strings.Contains(w.out.String(), "No account needs a login.") {
		t.Errorf("the corrupt roster was listed as empty:\n%s", w.out.String())
	}
	if len(w.prompts.asked) != 0 || len(w.runner.Calls()) != 0 {
		t.Errorf("asked %q, ran claude %d times; want neither", w.prompts.asked, len(w.runner.Calls()))
	}
}

func TestRunMenuEmptyList(t *testing.T) {
	w := newLoginWorld(t)
	w.seed(1, lwAcct{num: 1, email: "dp@x.com", creds: credsAt("dp", days(60))})
	w.live("dp@x.com", "", "", credsAt("dp", days(60)))
	if err := w.run("", "q"); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if !strings.Contains(w.out.String(), "No account needs a login.") {
		t.Errorf("output = %q", w.out.String())
	}
	if want := []string{"Choose n = new account, q = quit: "}; !slices.Equal(w.prompts.asked, want) {
		t.Errorf("asked %q, want %q", w.prompts.asked, want)
	}
	if n := len(w.runner.Calls()); n != 0 {
		t.Errorf("claude ran %d times", n)
	}
}

// ---- incomplete sign-ins ----------------------------------------------------

// A profile with no login (the sign-in was abandoned or signed out) saves
// nothing, says so with claude's non-zero exit, and offers a retry; declining
// is not-added. Accepting retries in a fresh profile.
func TestRunNoLoginFoundOffersARetry(t *testing.T) {
	t.Run("declined", func(t *testing.T) {
		w := newLoginWorld(t)
		w.seedDefault()
		before := w.storeBytes()
		w.runner.OnInteractive = func(InteractiveCall) (int, error) { return 1, nil }
		if err := w.run("3", ""); !errors.Is(err, ErrNotAdded) {
			t.Fatalf("Run = %v, want ErrNotAdded", err)
		}
		if !strings.Contains(w.out.String(), "No login found: the sign-in did not complete (claude exited 1). Nothing was saved.") {
			t.Errorf("output = %q", w.out.String())
		}
		if !slices.Equal(w.prompts.asked, []string{"Try again? [y/N] "}) {
			t.Errorf("asked %q, want the retry question", w.prompts.asked)
		}
		if after := w.storeBytes(); !mapsEqual(before, after) {
			t.Error("the store changed")
		}
		if left := w.leftoverDirs(); len(left) != 0 {
			t.Errorf("sign-in profiles left behind: %v", left)
		}
	})
	t.Run("accepted", func(t *testing.T) {
		w := newLoginWorld(t)
		w.seedDefault()
		fresh := credsAt("alice-new", days(30))
		w.runner.OnInteractive = sequence(
			func(InteractiveCall) (int, error) { return 0, nil },
			signsInAs("alice@corp.com", "org-corp", "Corp", fresh),
		)
		if err := w.run("3", "y"); err != nil {
			t.Fatalf("Run = %v", err)
		}
		if strings.Contains(w.out.String(), "claude exited") {
			t.Errorf("a zero exit was reported: %q", w.out.String())
		}
		calls := w.runner.Calls()
		if len(calls) != 2 || calls[0].Dir == calls[1].Dir {
			t.Fatalf("calls = %d (dirs %v), want 2 in distinct profiles", len(calls), calls)
		}
		if got := w.backup(3, "alice@corp.com"); got != fresh {
			t.Errorf("slot 3 backup = %q", got)
		}
	})
}

// claude's exit code is never trusted: a non-zero exit that left a complete
// login still adds it.
func TestRunNonZeroClaudeExitStillAdds(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	fresh := credsAt("alice-new", days(30))
	w.runner.OnInteractive = func(c InteractiveCall) (int, error) {
		writeFakeLogin(c, configFor("alice@corp.com", "org-corp", "Corp"), fresh)
		return 1, nil
	}
	if err := w.run("3"); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if got := w.backup(3, "alice@corp.com"); got != fresh {
		t.Errorf("slot 3 backup = %q, want the login", got)
	}
	if !strings.Contains(w.out.String(), "claude exited 1, but the sign-in completed.") {
		t.Errorf("output = %q", w.out.String())
	}
}

// An API-key sign-in is refused, pointing at add-token, with nothing written.
func TestRunRefusesAnAPIKeySignIn(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	before := w.storeBytes()
	w.runner.OnInteractive = func(c InteractiveCall) (int, error) {
		writeFakeLogin(c, `{"primaryApiKey":"sk-ant-api03-k","oauthAccount":{"emailAddress":"alice@corp.com","organizationUuid":"org-corp"}}`, "")
		return 0, nil
	}
	err := w.run("3")
	if !errors.Is(err, store.ErrLoginIsAPIKey) || !strings.Contains(err.Error(), "add-token") {
		t.Fatalf("Run = %v, want the API-key refusal", err)
	}
	if after := w.storeBytes(); !mapsEqual(before, after) {
		t.Error("the store changed")
	}
}

// ---- the add ----------------------------------------------------------------

// The refresh is bound to the slot the user chose: when that account is
// removed while claude runs, the add refuses (AddOptions.Expect.Slot) rather
// than quietly creating a new account.
func TestRunTargetRemovedWhileSigningIn(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	w.runner.OnInteractive = func(c InteractiveCall) (int, error) {
		// A concurrent `cswap remove 3`.
		w.seed(1,
			lwAcct{num: 1, email: "dp@x.com", creds: dpCreds},
			lwAcct{num: 2, email: "bob@x.com", creds: bobCreds},
		)
		writeFakeLogin(c, configFor("alice@corp.com", "org-corp", "Corp"), credsAt("alice-new", days(30)))
		return 0, nil
	}
	wantKind(t, w.run("3"), cerr.KindConfig, "no longer holds")
	if got := w.slotOf("alice@corp.com", "org-corp"); got != "" {
		t.Errorf("alice was added as Account %s", got)
	}
}

// A login the profile endpoint already rejects (signed out before it was
// saved) is refused (AddOptions.RefuseUnauthorized), with nothing written.
func TestRunRefusesARevokedLogin(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	w.s.OAuth = &oauth.FakeClient{ProfileDetailedFn: func(_ context.Context, _ string) oauth.ProfileResult {
		return oauth.ProfileResult{Status: oauth.ProfileUnauthorized, Detail: "http-401"}
	}}
	before := w.storeBytes()
	w.runner.OnInteractive = signsInAs("alice@corp.com", "org-corp", "Corp", credsAt("alice-new", days(30)))
	err := w.run("3")
	wantKind(t, err, cerr.KindValidation, "rejected the new login's access token as unauthorized")
	if after := w.storeBytes(); !mapsEqual(before, after) {
		t.Error("the store changed")
	}
}

// ---- cleanup ----------------------------------------------------------------

// Every way a round ends removes its profile and the per-directory Keychain
// item claude made for it (macOS): added (compare-and-act delete), discarded at
// the mismatch prompt, an incomplete sign-in, an API-key sign-in, a refused
// live account, and claude failing to start.
func TestRunCleansUpOnEveryPath(t *testing.T) {
	keychainLogin := func(email, org, orgName, creds string) func(InteractiveCall) (int, error) {
		return func(c InteractiveCall) (int, error) {
			writeFakeLogin(c, configFor(email, org, orgName), "")
			return 0, nil
		}
	}
	cases := []struct {
		name    string
		target  string
		answers []string
		claude  func(*loginWorld) func(InteractiveCall) (int, error)
		wantErr bool
	}{
		{name: "added", target: "3",
			claude: func(w *loginWorld) func(InteractiveCall) (int, error) {
				return w.inKeychain(keychainLogin("alice@corp.com", "org-corp", "Corp", ""), credsAt("alice-new", days(30)))
			}},
		{name: "mismatch discarded", target: "3", answers: []string{"q"}, wantErr: true,
			claude: func(w *loginWorld) func(InteractiveCall) (int, error) {
				return w.inKeychain(keychainLogin("eve@x.com", "", "", ""), credsAt("eve", days(30)))
			}},
		{name: "incomplete sign-in", target: "3", answers: []string{""}, wantErr: true,
			claude: func(w *loginWorld) func(InteractiveCall) (int, error) {
				return w.inKeychain(func(InteractiveCall) (int, error) { return 0, nil }, credsAt("half", days(30)))
			}},
		{name: "api key", target: "3", wantErr: true,
			claude: func(w *loginWorld) func(InteractiveCall) (int, error) {
				return w.inKeychain(func(c InteractiveCall) (int, error) {
					writeFakeLogin(c, `{"primaryApiKey":"sk-ant-api03-k","oauthAccount":{"emailAddress":"alice@corp.com"}}`, "")
					return 0, nil
				}, credsAt("k", days(30)))
			}},
		{name: "live account refused", target: "3", wantErr: true,
			claude: func(w *loginWorld) func(InteractiveCall) (int, error) {
				return w.inKeychain(keychainLogin("dp@x.com", "", "", ""), credsAt("dp-new", days(30)))
			}},
		{name: "claude failed to start", target: "3", wantErr: true,
			claude: func(w *loginWorld) func(InteractiveCall) (int, error) {
				return func(InteractiveCall) (int, error) { return -1, errors.New("exec: permission denied") }
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newLoginWorld(t)
			w.s.Platform = platform.MacOS // exercise the Keychain discard on any host
			w.seedDefault()
			w.runner.OnInteractive = tc.claude(w)
			err := w.run(tc.target, tc.answers...)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Run = %v, wantErr %v", err, tc.wantErr)
			}
			if left := w.leftoverDirs(); len(left) != 0 {
				t.Errorf("sign-in profiles left behind: %v", left)
			}
			for _, c := range w.runner.Calls() {
				svc := sessprofile.KeychainServiceName(c.Getenv("CLAUDE_CONFIG_DIR"))
				if w.kc.Exists(svc, keychain.AccountName()) {
					t.Errorf("Keychain item %s left behind", svc)
				}
			}
			if len(w.hooks) != len(w.runner.Calls()) || w.stops != len(w.hooks) {
				t.Errorf("termination watch installed %d times, stopped %d, for %d rounds", len(w.hooks), w.stops, len(w.runner.Calls()))
			}
		})
	}
}

// rotateOnWrite is a lifecycle output writer that, on the add's
// "Updated credentials" line, rotates the Keychain item — Claude Code
// rewriting it after cswap read it.
type rotateOnWrite struct {
	buf    bytes.Buffer
	rotate func()
}

func (r *rotateOnWrite) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "Updated credentials") && r.rotate != nil {
		r.rotate()
		r.rotate = nil
	}
	return r.buf.Write(p)
}

// After a successful add the profile's Keychain item is deleted only if it
// still holds the bytes that were read and saved (LoginDir.MarkAdded's
// compare-and-act): an item rewritten after the read is left in place with a
// warning, while the profile directory is still removed.
func TestRunAfterAddDeletesOnlyTheItemItRead(t *testing.T) {
	w := newLoginWorld(t)
	w.s.Platform = platform.MacOS
	w.seedDefault()
	var svc string
	w.runner.OnInteractive = func(c InteractiveCall) (int, error) {
		svc = sessprofile.KeychainServiceName(c.Getenv("CLAUDE_CONFIG_DIR"))
		_ = w.kc.Set(svc, keychain.AccountName(), credsAt("alice-read", days(30)))
		writeFakeLogin(c, configFor("alice@corp.com", "org-corp", "Corp"), "")
		return 0, nil
	}
	rot := &rotateOnWrite{rotate: func() { _ = w.kc.Set(svc, keychain.AccountName(), credsAt("alice-rotated", days(30))) }}
	lifecycle.Output = rot
	if err := w.run("3"); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if rot.rotate != nil {
		t.Fatal("the add never wrote its Updated line; the rotation did not happen")
	}
	if got := w.backup(3, "alice@corp.com"); got != credsAt("alice-read", days(30)) {
		t.Errorf("slot 3 backup = %q, want the bytes that were read", got)
	}
	if v, ok, _ := w.kc.Get(svc, keychain.AccountName()); !ok || v != credsAt("alice-rotated", days(30)) {
		t.Errorf("the rotated Keychain item was deleted (present %v)", ok)
	}
	if !strings.Contains(w.out.String(), "changed after cswap read it") {
		t.Errorf("output lacks the left-in-place warning:\n%s", w.out.String())
	}
	if left := w.leftoverDirs(); len(left) != 0 {
		t.Errorf("sign-in profiles left behind: %v", left)
	}
}

// inKeychain wraps a fake claude so it also leaves creds in the profile's
// hashed Keychain item, as Claude Code does on macOS.
func (w *loginWorld) inKeychain(fn func(InteractiveCall) (int, error), creds string) func(InteractiveCall) (int, error) {
	return func(c InteractiveCall) (int, error) {
		svc := sessprofile.KeychainServiceName(c.Getenv("CLAUDE_CONFIG_DIR"))
		_ = w.kc.Set(svc, keychain.AccountName(), creds)
		return fn(c)
	}
}

// The SIGHUP/SIGTERM handler gets the round's discard: running it removes the
// profile and its Keychain item while claude is still "running", and the round
// then finds no login. The handler is installed for each round and stopped
// when it ends; its Exit is the default (os.Exit).
func TestRunTerminationHandlerDiscardsTheProfile(t *testing.T) {
	w := newLoginWorld(t)
	w.s.Platform = platform.MacOS
	w.seedDefault()
	var rootGone bool
	w.runner.OnInteractive = func(c InteractiveCall) (int, error) {
		svc := sessprofile.KeychainServiceName(c.Getenv("CLAUDE_CONFIG_DIR"))
		_ = w.kc.Set(svc, keychain.AccountName(), credsAt("x", days(30)))
		if len(w.hooks) != 1 || w.hooks[0].Discard == nil || w.hooks[0].Silence == nil {
			t.Fatalf("hooks = %+v, want Silence and Discard installed before claude runs", w.hooks)
		}
		if w.hooks[0].Exit != nil {
			t.Error("the handler's Exit is overridden; want the default os.Exit")
		}
		w.hooks[0].Discard()
		_, err := os.Stat(filepath.Dir(c.Dir))
		rootGone = os.IsNotExist(err)
		if w.kc.Exists(svc, keychain.AccountName()) {
			t.Error("the handler's discard left the Keychain item")
		}
		return 143, nil
	}
	if err := w.run("3", ""); !errors.Is(err, ErrNotAdded) {
		t.Fatalf("Run = %v, want ErrNotAdded", err)
	}
	if !rootGone {
		t.Error("the handler's discard did not remove the profile")
	}
	if w.stops != 1 {
		t.Errorf("the termination watch was stopped %d times, want 1", w.stops)
	}
}

// A SIGHUP/SIGTERM that arrives while claude runs ends the round: once the
// handler has silenced the run (its first step, before SIGTERM reaches the
// child), a completed login left in the profile is not read, nothing is asked
// and nothing is written (DESIGN A30: stop prompting and printing). The
// terminating() check after launch is the guard.
func TestRunStopsAfterATerminationSignal(t *testing.T) {
	// silence points lifecycle's output seam at io.Discard for good; put the
	// seam back for the rest of the package's tests.
	t.Cleanup(lifecycle.RedirectOutput(os.Stdout))
	w := newLoginWorld(t)
	w.seedDefault()
	before := w.storeBytes()
	w.runner.OnInteractive = func(c InteractiveCall) (int, error) {
		writeFakeLogin(c, configFor("alice@corp.com", "org-corp", "Corp"), credsAt("alice-new", days(30)))
		w.hooks[0].Silence() // the handler's first step
		return 143, nil
	}
	if err := w.run("3", "y", "y"); !errors.Is(err, ErrNotAdded) {
		t.Fatalf("Run = %v, want ErrNotAdded", err)
	}
	if len(w.prompts.asked) != 0 {
		t.Errorf("asked %q after the termination signal, want nothing", w.prompts.asked)
	}
	if after := w.storeBytes(); !maps.Equal(after, before) {
		t.Error("the store changed after the termination signal")
	}
	if got := w.backup(3, "alice@corp.com"); got != aliceCreds {
		t.Errorf("slot 3 backup = %q, want the old login kept", got)
	}
	if w.stops != 1 {
		t.Errorf("the termination watch was stopped %d times, want 1", w.stops)
	}
}

// SIGINT is suspended for exactly the span claude runs: on while the child
// runs, off at every cswap prompt, resumed once per launch.
func TestRunSuspendsSigintOnlyWhileClaudeRuns(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	var suspended bool
	var suspends, resumes int
	var sawInChild []bool
	w.runner.OnInteractive = sequence(
		func(c InteractiveCall) (int, error) {
			sawInChild = append(sawInChild, suspended)
			writeFakeLogin(c, configFor("eve@x.com", "", ""), credsAt("eve", days(30)))
			return 0, nil
		},
		func(c InteractiveCall) (int, error) {
			sawInChild = append(sawInChild, suspended)
			writeFakeLogin(c, configFor("alice@corp.com", "org-corp", "Corp"), credsAt("alice-new", days(30)))
			return 0, nil
		},
	)
	o := w.opts("3", "r")
	w.prompts.onAsk = func(msg string) {
		if suspended {
			t.Errorf("SIGINT suspended while cswap asked %q", msg)
		}
	}
	o.SuspendSigint = func() func() {
		suspends++
		suspended = true
		return func() { resumes++; suspended = false }
	}
	if err := Run(o); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if !slices.Equal(sawInChild, []bool{true, true}) {
		t.Errorf("suspended inside claude = %v, want [true true]", sawInChild)
	}
	if suspends != 2 || resumes != 2 || suspended {
		t.Errorf("suspends %d resumes %d still suspended %v, want 2/2/false", suspends, resumes, suspended)
	}
	if len(w.prompts.asked) == 0 {
		t.Error("no prompt was asked; the prompt check proved nothing")
	}
}

// A crashed round's leftover profile is swept at interactive start, with one
// dim note.
func TestRunSweepsLeftoversAtStart(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	stale := filepath.Join(w.s.BackupDir(), "login-tmp", "r-123")
	if err := os.MkdirAll(filepath.Join(stale, "cfg"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := w.run("", "q"); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("leftover %s survived (err %v)", stale, err)
	}
	if !strings.Contains(w.out.String(), "Discarded 1 leftover sign-in profile from an interrupted cswap login.") {
		t.Errorf("output = %q", w.out.String())
	}
}

// ---- refusals before any round ----------------------------------------------

// Windows is refused before anything is swept, created or launched.
func TestRunRefusesWindows(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	o := w.opts("3")
	o.Platform = platform.Windows
	wantKind(t, Run(o), cerr.KindSession, "not supported on Windows")
	if n := len(w.runner.Calls()); n != 0 {
		t.Errorf("claude ran %d times", n)
	}
	if _, err := os.Stat(filepath.Join(w.s.BackupDir(), "login-tmp")); !os.IsNotExist(err) {
		t.Errorf("login-tmp exists (err %v), want nothing created", err)
	}
}

// claude missing from PATH is a Session error before any profile is made.
func TestRunClaudeNotOnPath(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	w.runner.Paths = nil
	wantKind(t, w.run("3"), cerr.KindSession, "not found on PATH")
	if left := w.leftoverDirs(); len(left) != 0 {
		t.Errorf("profiles created: %v", left)
	}
}

// ---- --check ----------------------------------------------------------------

// --check's human report is one aligned line per account — slot, label (with
// "(active)"), reason codes, ISO-8601 UTC expiry when known — or "No account
// needs a login."; the exit status is 0 for an empty list and 4 otherwise.
func TestWriteCheckAndExitCode(t *testing.T) {
	exp := time.Date(2026, 12, 5, 10, 11, 12, 500_000_000, time.FixedZone("x", 3600))
	soon := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	rows := []reporting.NeedsLoginRow{
		{Account: reporting.AccountSnapshot{Number: "3", Email: "alice@corp.com", OrgName: "Corp"},
			Reasons: []string{"relogin_required"}},
		{Account: reporting.AccountSnapshot{Number: "5", Email: "bob@example.com"},
			Reasons: []string{"login_expired"}, LoginExpiresAt: &exp},
		{Account: reporting.AccountSnapshot{Number: "12", Email: "dave@corp.com", OrgName: "Corp", IsActive: true},
			Reasons: []string{"shared_token", "login_expiring"}, LoginExpiresAt: &soon},
	}
	var b bytes.Buffer
	WriteCheck(&b, rows)
	want := "" +
		" 3  alice@corp.com [Corp]          relogin_required\n" +
		" 5  bob@example.com [personal]     login_expired                2026-12-05T09:11:12Z\n" +
		"12  dave@corp.com [Corp] (active)  shared_token,login_expiring  2026-12-09T00:00:00Z\n"
	if b.String() != want {
		t.Errorf("WriteCheck =\n%s\nwant\n%s", b.String(), want)
	}
	if got := CheckExitCode(rows); got != 4 {
		t.Errorf("CheckExitCode(3 rows) = %d, want 4", got)
	}

	b.Reset()
	WriteCheck(&b, nil)
	if b.String() != "No account needs a login.\n" {
		t.Errorf("WriteCheck(empty) = %q", b.String())
	}
	if got := CheckExitCode(nil); got != 0 {
		t.Errorf("CheckExitCode(empty) = %d, want 0", got)
	}
}

// Check reads the needs-login list from the store without a fetch: the
// expired inactive slot and the expiring ones, in NeedsLogin order.
func TestCheckListsFromTheStore(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	rows, err := Check(w.s, 7)
	if err != nil {
		t.Fatalf("Check = %v", err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Account.Number+":"+strings.Join(r.Reasons, ","))
	}
	want := []string{"3:login_expired", "2:login_expiring", "1:login_expiring"}
	if !slices.Equal(got, want) {
		t.Errorf("Check = %v, want %v", got, want)
	}
}

// Check surfaces a corrupt roster as its error rather than an empty list
// (which would print "No account needs a login." and exit 0); an absent
// sequence.json is no error and nothing to list.
func TestCheckRefusesACorruptRoster(t *testing.T) {
	w := newLoginWorld(t)
	rows, err := Check(w.s, 7)
	if err != nil || len(rows) != 0 {
		t.Fatalf("Check (no sequence.json) = %v, %v; want nothing and no error", rows, err)
	}
	if err := os.WriteFile(w.s.SequenceFile, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, err = Check(w.s, 7)
	wantKind(t, err, cerr.KindConfig, "cannot be read")
	if rows != nil {
		t.Errorf("rows = %v, want nil with the error", rows)
	}
}

// storeBytes sees the fake Keychain: on macOS slot backups land there, so a
// "nothing was written" check blind to it would miss a credential write.
func TestStoreBytesSeesKeychainWrites(t *testing.T) {
	w := newLoginWorld(t)
	w.seedDefault()
	before := w.storeBytes()
	if err := w.kc.Set("some-service", "some-account", "secret"); err != nil {
		t.Fatal(err)
	}
	if mapsEqual(before, w.storeBytes()) {
		t.Error("storeBytes did not see a Keychain write")
	}
	before = w.storeBytes()
	if err := w.s.Creds.WriteBackup("9", "new@x.com", credsAt("new", days(30))); err != nil {
		t.Fatal(err)
	}
	if mapsEqual(before, w.storeBytes()) {
		t.Error("storeBytes did not see a backup written for an unrostered slot")
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}
