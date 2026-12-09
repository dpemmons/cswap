// Tests for cswap login's throwaway sign-in profile (DESIGN A30): the layout
// and modes, the owner-lock liveness probe that never creates, truncates or
// follows, Read's config precedence and Keychain-first credential with its
// file fallback and API-key refusal, Discard's compare-and-act versus
// delete-if-present Keychain cleanup (managed twin only if present, once, from
// any goroutine), and the sweep that removes dead profiles and nothing else.
// The Keychain is always a recording keychain.Fake; nothing here runs claude.
package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/sessprofile"
)

// recKC is a keychain.Fake that records Get/Exists/Delete calls by service and
// can fail Get with getErr.
type recKC struct {
	*keychain.Fake
	mu      sync.Mutex
	getErr  error
	calls   []string // "get <svc>", "exists <svc>", "delete <svc>"
	deletes map[string]int
}

func (r *recKC) note(op, svc string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, op+" "+svc)
	if op == "delete" {
		r.deletes[svc]++
	}
}

func (r *recKC) Get(svc, acct string) (string, bool, error) {
	r.note("get", svc)
	r.mu.Lock()
	err := r.getErr
	r.mu.Unlock()
	if err != nil {
		return "", false, err
	}
	return r.Fake.Get(svc, acct)
}

func (r *recKC) Exists(svc, acct string) bool {
	r.note("exists", svc)
	return r.Fake.Exists(svc, acct)
}

func (r *recKC) Delete(svc, acct string) error {
	r.note("delete", svc)
	return r.Fake.Delete(svc, acct)
}

// reset forgets the calls recorded so far (store construction's migrations
// may touch the Keychain).
func (r *recKC) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = nil
	r.deletes = map[string]int{}
}

func (r *recKC) deleteCount(svc string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deletes[svc]
}

func (r *recKC) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// loginStore is kcStore with a recording Keychain and the given platform.
func loginStore(t *testing.T, plat platform.Platform) (*Store, *recKC) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("cswap login is refused on Windows")
	}
	s, fake := kcStore(t)
	rec := &recKC{Fake: fake, deletes: map[string]int{}}
	s.kc = rec
	s.Platform = plat
	return s, rec
}

// newLoginDir creates a profile and discards it at test end.
func newLoginDir(t *testing.T, s *Store) *LoginDir {
	t.Helper()
	d, err := s.NewLoginDir()
	if err != nil {
		t.Fatalf("NewLoginDir: %v", err)
	}
	t.Cleanup(func() { _ = d.Discard() })
	return d
}

func writeLoginFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

const (
	loginCfgAlice = `{"oauthAccount": {"emailAddress": "alice@corp.com", "organizationUuid": "org-a", "organizationName": "Corp"}}`
	loginCfgBob   = `{"oauthAccount": {"emailAddress": "bob@x.com", "organizationUuid": null}}`
	loginCredFile = `{"claudeAiOauth": {"accessToken": "AT-file", "refreshToken": "RT-file"}}`
	loginCredKC   = `{"claudeAiOauth": {"accessToken": "AT-kc", "refreshToken": "RT-kc"}}`
)

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("%s mode = %o, want %o", path, got, want)
	}
}

func pathGone(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

// TestNewLoginDirLayout pins the layout <backupRoot>/login-tmp/r-<digits>/
// {cfg,work} with login-tmp, the root, cfg and work all 0700, Cfg and Work
// built by filepath.Join from the root, an owner.lock in place (and no
// leftover temporary lock name), a root name the sweep recognises, and a
// distinct root per call.
func TestNewLoginDirLayout(t *testing.T) {
	s, _ := loginStore(t, platform.Linux)
	d := newLoginDir(t, s)
	parent := filepath.Join(s.BackupDir(), "login-tmp")
	if filepath.Dir(d.Root) != parent {
		t.Fatalf("root %s not directly under %s", d.Root, parent)
	}
	if !loginDirName.MatchString(filepath.Base(d.Root)) {
		t.Errorf("root name %q does not match the sweep's pattern %s", filepath.Base(d.Root), loginDirName)
	}
	if d.Cfg != filepath.Join(d.Root, "cfg") || d.Work != filepath.Join(d.Root, "work") {
		t.Errorf("Cfg/Work = %s, %s", d.Cfg, d.Work)
	}
	for _, p := range []string{parent, d.Root, d.Cfg, d.Work} {
		assertMode(t, p, 0o700)
	}
	if fi, err := os.Lstat(filepath.Join(d.Root, "owner.lock")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("owner.lock: %v", err)
	}
	if !pathGone(t, filepath.Join(d.Root, "owner.lock.tmp")) {
		t.Error("owner.lock.tmp left behind")
	}
	d2 := newLoginDir(t, s)
	if d2.Root == d.Root {
		t.Errorf("two profiles share root %s", d.Root)
	}
}

// TestLoginDirOwnerLockLiveness pins the liveness probe: a held profile is
// live (and listed by liveLoginDirs), an unheld owner.lock is dead and is
// neither truncated nor recreated by the probe, a missing owner.lock is not
// created, a symlinked owner.lock is not followed, and Discard removes the
// root and releases the lock.
func TestLoginDirOwnerLockLiveness(t *testing.T) {
	s, _ := loginStore(t, platform.Linux)
	d := newLoginDir(t, s)
	if _, state := probeLoginDir(d.Root); state != loginDirLive {
		t.Fatalf("held profile probes %v, want live", state)
	}
	parent := filepath.Dir(d.Root)

	dead := filepath.Join(parent, "r-1")
	writeLoginFile(t, filepath.Join(dead, "owner.lock"), "CONTENT")
	f, state := probeLoginDir(dead)
	if state != loginDirDead {
		t.Fatalf("unheld owner.lock probes %v, want dead", state)
	}
	releaseLoginLock(f)
	if b, _ := os.ReadFile(filepath.Join(dead, "owner.lock")); string(b) != "CONTENT" {
		t.Errorf("probe truncated owner.lock: %q", b)
	}

	nolock := filepath.Join(parent, "r-2")
	if err := os.MkdirAll(nolock, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, state := probeLoginDir(nolock); state != loginDirNoLock {
		t.Errorf("missing owner.lock probes %v, want no-lock", state)
	}
	if !pathGone(t, filepath.Join(nolock, "owner.lock")) {
		t.Error("probe created owner.lock")
	}

	linked := filepath.Join(parent, "r-3")
	target := filepath.Join(t.TempDir(), "elsewhere.lock")
	writeLoginFile(t, target, "")
	if err := os.MkdirAll(linked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(linked, "owner.lock")); err != nil {
		t.Fatal(err)
	}
	if _, state := probeLoginDir(linked); state != loginDirUnknown {
		t.Errorf("symlinked owner.lock probes %v, want unknown", state)
	}

	live := s.liveLoginDirs()
	want := map[string]bool{d.Root: true, nolock: true, linked: true}
	if len(live) != len(want) {
		t.Fatalf("liveLoginDirs = %v, want %v", live, want)
	}
	for _, r := range live {
		if !want[r] {
			t.Errorf("liveLoginDirs lists %s", r)
		}
	}

	if err := d.Discard(); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if !pathGone(t, d.Root) {
		t.Error("Discard left the root")
	}
}

// TestLoginDirReadConfigPrecedence pins the config precedence: <cfg>/.config.json
// when present, else <cfg>/.claude.json, with ConfigText verbatim and the
// identity (org name included) parsed from it.
func TestLoginDirReadConfigPrecedence(t *testing.T) {
	s, _ := loginStore(t, platform.Linux)
	d := newLoginDir(t, s)
	writeLoginFile(t, filepath.Join(d.Cfg, ".credentials.json"), loginCredFile)
	writeLoginFile(t, filepath.Join(d.Cfg, ".claude.json"), loginCfgBob)
	writeLoginFile(t, filepath.Join(d.Cfg, ".config.json"), loginCfgAlice)

	snap, err := d.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if snap.Email != "alice@corp.com" || snap.OrganizationUUID != "org-a" || snap.OrganizationName != "Corp" || snap.ConfigText != loginCfgAlice {
		t.Errorf("with .config.json: %+v", snap)
	}

	if err := os.Remove(filepath.Join(d.Cfg, ".config.json")); err != nil {
		t.Fatal(err)
	}
	snap, err = d.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if snap.Email != "bob@x.com" || snap.OrganizationUUID != "" || snap.ConfigText != loginCfgBob {
		t.Errorf("with .claude.json only: %+v", snap)
	}
	if snap.Credential != loginCredFile || snap.FromKeychain {
		t.Errorf("credential = %q (keychain %v), want the file", snap.Credential, snap.FromKeychain)
	}
}

// TestLoginDirReadKeychainFirst pins the macOS credential order: the hashed
// Keychain item wins over <cfg>/.credentials.json; an absent item or an
// unusable Keychain falls back to the file; any other Keychain error fails the
// read as a CredentialRead error.
func TestLoginDirReadKeychainFirst(t *testing.T) {
	s, kc := loginStore(t, platform.MacOS)
	d := newLoginDir(t, s)
	writeLoginFile(t, filepath.Join(d.Cfg, ".claude.json"), loginCfgAlice)
	writeLoginFile(t, filepath.Join(d.Cfg, ".credentials.json"), loginCredFile)
	svc := sessprofile.KeychainServiceName(d.Cfg)
	_ = kc.Set(svc, keychain.AccountName(), loginCredKC)

	snap, err := d.Read()
	if err != nil || snap.Credential != loginCredKC || !snap.FromKeychain {
		t.Fatalf("item present: cred %q keychain %v err %v, want the Keychain item", snap.Credential, snap.FromKeychain, err)
	}

	_ = kc.Fake.Delete(svc, keychain.AccountName())
	snap, err = d.Read()
	if err != nil || snap.Credential != loginCredFile || snap.FromKeychain {
		t.Errorf("item absent: cred %q keychain %v err %v, want the file", snap.Credential, snap.FromKeychain, err)
	}

	_ = kc.Set(svc, keychain.AccountName(), loginCredKC)
	kc.getErr = &keychain.KeychainError{Msg: "keychain locked"}
	snap, err = d.Read()
	if err != nil || snap.Credential != loginCredFile {
		t.Errorf("unusable Keychain: cred %q err %v, want the file", snap.Credential, err)
	}

	kc.getErr = errors.New("programming bug")
	if _, err := d.Read(); err == nil {
		t.Error("a non-unusable Keychain error was swallowed")
	} else if ce := (*cerr.Error)(nil); !errors.As(err, &ce) || ce.Kind != cerr.KindCredentialRead {
		t.Errorf("err = %v, want a CredentialRead error", err)
	}
}

// TestLoginDirReadUnusableKeychainNoFile pins the unusable-Keychain report: on
// macOS with the identity present, an unusable Keychain and no credentials
// file fail the read with a CredentialRead error that names the Keychain and
// is NOT ErrNoLogin (so cswap login does not say the sign-in did not complete
// and offer a retry). Without an identity it stays ErrNoLogin, so an abandoned
// sign-in on a host whose Keychain is persistently unusable still retries.
func TestLoginDirReadUnusableKeychainNoFile(t *testing.T) {
	t.Run("identity present", func(t *testing.T) {
		s, kc := loginStore(t, platform.MacOS)
		d := newLoginDir(t, s)
		writeLoginFile(t, filepath.Join(d.Cfg, ".claude.json"), loginCfgAlice)
		kcErr := &keychain.KeychainError{Msg: "security timed out"}
		kc.getErr = kcErr
		snap, err := d.Read()
		if err == nil {
			t.Fatal("Read succeeded with no readable credential")
		}
		if errors.Is(err, ErrNoLogin) {
			t.Fatalf("err = %v, wraps ErrNoLogin; want the Keychain cause", err)
		}
		if ce := (*cerr.Error)(nil); !errors.As(err, &ce) || ce.Kind != cerr.KindCredentialRead {
			t.Errorf("err = %v, want a CredentialRead error", err)
		}
		if !errors.Is(err, kcErr) {
			t.Errorf("err = %v, does not wrap the Keychain error", err)
		}
		if !strings.Contains(err.Error(), "Keychain") || !strings.Contains(err.Error(), "security timed out") {
			t.Errorf("message %q does not name the Keychain and its cause", err.Error())
		}
		if snap != (LoginSnapshot{}) {
			t.Errorf("snapshot = %+v, want zero", snap)
		}
	})
	t.Run("no identity", func(t *testing.T) {
		s, kc := loginStore(t, platform.MacOS)
		d := newLoginDir(t, s)
		kc.getErr = &keychain.KeychainError{Msg: "security timed out"}
		if _, err := d.Read(); !errors.Is(err, ErrNoLogin) {
			t.Fatalf("err = %v, want ErrNoLogin", err)
		}
	})
}

// TestLoginDirReadOffMacOSNoKeychain pins that off macOS Read never consults
// the Keychain: the credential is the file even with an item seeded under the
// profile's hashed service.
func TestLoginDirReadOffMacOSNoKeychain(t *testing.T) {
	s, kc := loginStore(t, platform.Linux)
	d := newLoginDir(t, s)
	writeLoginFile(t, filepath.Join(d.Cfg, ".claude.json"), loginCfgAlice)
	writeLoginFile(t, filepath.Join(d.Cfg, ".credentials.json"), loginCredFile)
	_ = kc.Set(sessprofile.KeychainServiceName(d.Cfg), keychain.AccountName(), loginCredKC)
	_ = kc.Set(sessprofile.ManagedKeychainServiceName(d.Cfg), keychain.AccountName(), "sk-ant-api03-x")
	kc.reset()

	snap, err := d.Read()
	if err != nil || snap.Credential != loginCredFile || snap.FromKeychain {
		t.Fatalf("cred %q keychain %v err %v, want the file", snap.Credential, snap.FromKeychain, err)
	}
	if n := kc.callCount(); n != 0 {
		t.Errorf("Read made %d Keychain calls off macOS: %v", n, kc.calls)
	}
}

// TestLoginDirReadRefusesAPIKey pins the API-key refusal: a managed-key twin
// item, a primaryApiKey in the config, or an sk-ant-api credential each fail
// the read with ErrLoginIsAPIKey as a Validation error, even beside a valid
// OAuth login.
func TestLoginDirReadRefusesAPIKey(t *testing.T) {
	cases := map[string]func(t *testing.T, d *LoginDir, kc *recKC){
		"managed twin item": func(t *testing.T, d *LoginDir, kc *recKC) {
			_ = kc.Set(sessprofile.ManagedKeychainServiceName(d.Cfg), keychain.AccountName(), "sk-ant-api03-managed")
		},
		"primaryApiKey in config": func(t *testing.T, d *LoginDir, kc *recKC) {
			writeLoginFile(t, filepath.Join(d.Cfg, ".claude.json"),
				`{"primaryApiKey": "sk-ant-api03-k", "oauthAccount": {"emailAddress": "alice@corp.com"}}`)
		},
		"api-key credential": func(t *testing.T, d *LoginDir, kc *recKC) {
			writeLoginFile(t, filepath.Join(d.Cfg, ".credentials.json"), "sk-ant-api03-plain")
		},
	}
	for name, seed := range cases {
		t.Run(name, func(t *testing.T) {
			s, kc := loginStore(t, platform.MacOS)
			d := newLoginDir(t, s)
			writeLoginFile(t, filepath.Join(d.Cfg, ".claude.json"), loginCfgAlice)
			writeLoginFile(t, filepath.Join(d.Cfg, ".credentials.json"), loginCredFile)
			seed(t, d, kc)
			snap, err := d.Read()
			if !errors.Is(err, ErrLoginIsAPIKey) {
				t.Fatalf("err = %v, want ErrLoginIsAPIKey", err)
			}
			if ce := (*cerr.Error)(nil); !errors.As(err, &ce) || ce.Kind != cerr.KindValidation {
				t.Errorf("err kind: %v, want a Validation error", err)
			}
			if snap != (LoginSnapshot{}) {
				t.Errorf("refused read returned %+v, want zero", snap)
			}
		})
	}
}

// TestLoginDirReadNoLogin pins ErrNoLogin: an empty profile, an identity with
// no credential, a blank credentials file, and a credential with no
// oauthAccount identity are all "no login", never a partial snapshot.
func TestLoginDirReadNoLogin(t *testing.T) {
	cases := map[string]struct{ config, creds string }{
		"empty profile":           {},
		"identity, no credential": {config: loginCfgAlice},
		"blank credentials file":  {config: loginCfgAlice, creds: " \n"},
		"credential, no identity": {config: `{"projects": {}}`, creds: loginCredFile},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := loginStore(t, platform.MacOS)
			d := newLoginDir(t, s)
			if c.config != "" {
				writeLoginFile(t, filepath.Join(d.Cfg, ".claude.json"), c.config)
			}
			if c.creds != "" {
				writeLoginFile(t, filepath.Join(d.Cfg, ".credentials.json"), c.creds)
			}
			snap, err := d.Read()
			if !errors.Is(err, ErrNoLogin) {
				t.Fatalf("err = %v, want ErrNoLogin", err)
			}
			if snap != (LoginSnapshot{}) {
				t.Errorf("snapshot = %+v, want zero", snap)
			}
		})
	}
}

// TestLoginDirDiscardAfterAddCompareAndDelete pins the after-add delete: with
// the item still holding the bytes Read returned it is deleted; once it holds
// anything else — rotated, or present where Read found none — it is left in
// place with an ErrKeychainLoginChanged error, and the directory is removed
// either way.
func TestLoginDirDiscardAfterAddCompareAndDelete(t *testing.T) {
	user := keychain.AccountName()
	t.Run("match deletes", func(t *testing.T) {
		s, kc := loginStore(t, platform.MacOS)
		d := newLoginDir(t, s)
		writeLoginFile(t, filepath.Join(d.Cfg, ".claude.json"), loginCfgAlice)
		svc := sessprofile.KeychainServiceName(d.Cfg)
		_ = kc.Set(svc, user, loginCredKC)
		snap, err := d.Read()
		if err != nil {
			t.Fatal(err)
		}
		d.MarkAdded(snap)
		if err := d.Discard(); err != nil {
			t.Fatalf("Discard: %v", err)
		}
		if kc.Fake.Exists(svc, user) {
			t.Error("matching item survived the after-add delete")
		}
		if !pathGone(t, d.Root) {
			t.Error("root survived")
		}
	})
	t.Run("rotated item is left", func(t *testing.T) {
		s, kc := loginStore(t, platform.MacOS)
		d := newLoginDir(t, s)
		writeLoginFile(t, filepath.Join(d.Cfg, ".claude.json"), loginCfgAlice)
		svc := sessprofile.KeychainServiceName(d.Cfg)
		_ = kc.Set(svc, user, loginCredKC)
		snap, err := d.Read()
		if err != nil {
			t.Fatal(err)
		}
		_ = kc.Set(svc, user, "GEN-2")
		d.MarkAdded(snap)
		if err := d.Discard(); !errors.Is(err, ErrKeychainLoginChanged) {
			t.Fatalf("Discard err = %v, want ErrKeychainLoginChanged", err)
		}
		if v, found, _ := kc.Fake.Get(svc, user); !found || v != "GEN-2" {
			t.Errorf("item = %q (found %v), want GEN-2 left in place", v, found)
		}
		if kc.deleteCount(svc) != 0 {
			t.Error("a mismatched item was deleted")
		}
		if !pathGone(t, d.Root) {
			t.Error("root survived a Keychain mismatch")
		}
	})
	t.Run("item appeared after a file read is left", func(t *testing.T) {
		s, kc := loginStore(t, platform.MacOS)
		d := newLoginDir(t, s)
		writeLoginFile(t, filepath.Join(d.Cfg, ".claude.json"), loginCfgAlice)
		writeLoginFile(t, filepath.Join(d.Cfg, ".credentials.json"), loginCredFile)
		snap, err := d.Read()
		if err != nil || snap.FromKeychain {
			t.Fatalf("Read: %+v %v", snap, err)
		}
		svc := sessprofile.KeychainServiceName(d.Cfg)
		_ = kc.Set(svc, user, "LATE")
		d.MarkAdded(snap)
		if err := d.Discard(); !errors.Is(err, ErrKeychainLoginChanged) {
			t.Fatalf("Discard err = %v, want ErrKeychainLoginChanged", err)
		}
		if !kc.Fake.Exists(svc, user) {
			t.Error("an item Read never saw was deleted after the add")
		}
	})
}

// TestLoginDirDiscardDeletesIfPresent pins the discard paths (no MarkAdded):
// the hashed item is deleted whatever it holds, and an absent item draws no
// Delete call.
func TestLoginDirDiscardDeletesIfPresent(t *testing.T) {
	user := keychain.AccountName()
	s, kc := loginStore(t, platform.MacOS)
	d := newLoginDir(t, s)
	svc := sessprofile.KeychainServiceName(d.Cfg)
	_ = kc.Set(svc, user, "ANY BYTES")
	if err := d.Discard(); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if kc.Fake.Exists(svc, user) {
		t.Error("item survived a discard")
	}

	d2 := newLoginDir(t, s)
	svc2 := sessprofile.KeychainServiceName(d2.Cfg)
	if err := d2.Discard(); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if n := kc.deleteCount(svc2); n != 0 {
		t.Errorf("absent item drew %d Delete calls", n)
	}
}

// TestLoginDirDiscardManagedTwinOnlyIfPresent pins the managed-key twin: it is
// deleted when present and draws no Delete when absent, and Claude Code's
// default "Claude Code" service is never touched.
func TestLoginDirDiscardManagedTwinOnlyIfPresent(t *testing.T) {
	user := keychain.AccountName()
	s, kc := loginStore(t, platform.MacOS)
	_ = kc.Set("Claude Code", user, "DEFAULT-MANAGED")

	absent := newLoginDir(t, s)
	twinAbsent := sessprofile.ManagedKeychainServiceName(absent.Cfg)
	if err := absent.Discard(); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if n := kc.deleteCount(twinAbsent); n != 0 {
		t.Errorf("absent twin drew %d Delete calls", n)
	}

	present := newLoginDir(t, s)
	twin := sessprofile.ManagedKeychainServiceName(present.Cfg)
	_ = kc.Set(twin, user, "sk-ant-api03-twin")
	if err := present.Discard(); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if kc.Fake.Exists(twin, user) {
		t.Error("present twin survived")
	}
	if v, _, _ := kc.Fake.Get("Claude Code", user); v != "DEFAULT-MANAGED" || kc.deleteCount("Claude Code") != 0 {
		t.Error("the default managed-key service was touched")
	}
}

// TestLoginDirDiscardOnceConcurrent pins Discard's sync.Once: concurrent calls
// (the deferred one racing the signal goroutine's) and a later call all return
// the one run's result, and the Keychain delete happens exactly once.
func TestLoginDirDiscardOnceConcurrent(t *testing.T) {
	user := keychain.AccountName()
	s, kc := loginStore(t, platform.MacOS)
	d := newLoginDir(t, s)
	svc := sessprofile.KeychainServiceName(d.Cfg)
	_ = kc.Set(svc, user, "X")

	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = d.Discard()
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("call %d: %v", i, err)
		}
	}
	_ = kc.Set(svc, user, "RECREATED")
	if err := d.Discard(); err != nil {
		t.Errorf("later call: %v", err)
	}
	if n := kc.deleteCount(svc); n != 1 {
		t.Errorf("Delete ran %d times, want 1", n)
	}
	if !kc.Fake.Exists(svc, user) {
		t.Error("a second Discard ran its body again")
	}
}

// TestLoginDirDiscardOffMacOSNoKeychain pins that off macOS Discard makes no
// Keychain call at all and still removes the directory.
func TestLoginDirDiscardOffMacOSNoKeychain(t *testing.T) {
	s, kc := loginStore(t, platform.Linux)
	d := newLoginDir(t, s)
	kc.reset()
	if err := d.Discard(); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if n := kc.callCount(); n != 0 {
		t.Errorf("Discard made %d Keychain calls off macOS: %v", n, kc.calls)
	}
	if !pathGone(t, d.Root) {
		t.Error("root survived")
	}
}

// TestSweepLoginDirs pins the sweep: a live profile (held lock) is skipped
// with its Keychain item; a dead profile and one with no owner.lock are
// removed with their hashed item and managed twin; a symlink named like a
// profile, foreign names (another prefix, a non-numeric suffix, a regular
// file) and an unrelated orphan item are left alone; the count is the dead
// ones removed.
func TestSweepLoginDirs(t *testing.T) {
	user := keychain.AccountName()
	s, kc := loginStore(t, platform.MacOS)
	live := newLoginDir(t, s)
	liveSvc := sessprofile.KeychainServiceName(live.Cfg)
	_ = kc.Set(liveSvc, user, "LIVE")
	parent := filepath.Dir(live.Root)

	dead := filepath.Join(parent, "r-111")
	writeLoginFile(t, filepath.Join(dead, "owner.lock"), "")
	writeLoginFile(t, filepath.Join(dead, "cfg", ".credentials.json"), loginCredFile)
	deadCfg := filepath.Join(dead, "cfg")
	_ = kc.Set(sessprofile.KeychainServiceName(deadCfg), user, "DEAD")
	_ = kc.Set(sessprofile.ManagedKeychainServiceName(deadCfg), user, "DEAD-TWIN")

	nolock := filepath.Join(parent, "r-222")
	writeLoginFile(t, filepath.Join(nolock, "cfg", ".claude.json"), loginCfgAlice)
	_ = kc.Set(sessprofile.KeychainServiceName(filepath.Join(nolock, "cfg")), user, "NOLOCK")

	target := t.TempDir()
	writeLoginFile(t, filepath.Join(target, "owner.lock"), "")
	writeLoginFile(t, filepath.Join(target, "cfg", "keep"), "KEEP")
	link := filepath.Join(parent, "r-333")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	linkSvc := sessprofile.KeychainServiceName(filepath.Join(link, "cfg"))
	_ = kc.Set(linkSvc, user, "LINK")

	foreign := []string{filepath.Join(parent, "x-444"), filepath.Join(parent, "r-abc")}
	for _, f := range foreign {
		writeLoginFile(t, filepath.Join(f, "owner.lock"), "")
	}
	plainFile := filepath.Join(parent, "r-555")
	writeLoginFile(t, plainFile, "")
	orphan := sessprofile.KeychainServiceName("/Users/u/.claude-forgotten")
	_ = kc.Set(orphan, user, "ORPHAN")

	n, err := s.SweepLoginDirs()
	if err != nil {
		t.Fatalf("SweepLoginDirs: %v", err)
	}
	if n != 2 {
		t.Errorf("removed %d, want 2", n)
	}
	if !pathGone(t, dead) || !pathGone(t, nolock) {
		t.Error("a dead profile survived")
	}
	for _, svc := range []string{
		sessprofile.KeychainServiceName(deadCfg),
		sessprofile.ManagedKeychainServiceName(deadCfg),
		sessprofile.KeychainServiceName(filepath.Join(nolock, "cfg")),
	} {
		if kc.Fake.Exists(svc, user) {
			t.Errorf("dead profile's item %s survived", svc)
		}
	}
	if pathGone(t, live.Root) || !kc.Fake.Exists(liveSvc, user) {
		t.Error("the live profile or its item was swept")
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("symlink removed or replaced: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(target, "cfg", "keep")); string(b) != "KEEP" || !kc.Fake.Exists(linkSvc, user) {
		t.Error("the symlink's target or its item was touched")
	}
	for _, f := range append(foreign, plainFile) {
		if pathGone(t, f) {
			t.Errorf("foreign entry %s removed", f)
		}
	}
	if !kc.Fake.Exists(orphan, user) {
		t.Error("an unrelated orphan item was deleted")
	}
}

// TestSweepLoginDirsNoParent pins that a sweep with no login-tmp removes
// nothing and does not create it.
func TestSweepLoginDirsNoParent(t *testing.T) {
	s, _ := loginStore(t, platform.MacOS)
	n, err := s.SweepLoginDirs()
	if n != 0 || err != nil {
		t.Errorf("SweepLoginDirs = %d, %v; want 0, nil", n, err)
	}
	if !pathGone(t, filepath.Join(s.BackupDir(), "login-tmp")) {
		t.Error("the sweep created login-tmp")
	}
}
