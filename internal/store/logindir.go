// logindir.go — the throwaway sign-in profile cswap login runs
// `claude auth login` in (DESIGN A30).
//
// A round of cswap login never touches the live login or CLAUDE_CONFIG_DIR.
// It creates a private directory under the backup root,
//
//	<backupRoot>/login-tmp/r-<random>/      0700, held by owner.lock
//	                          cfg/          0700, the child's CLAUDE_CONFIG_DIR
//	                          work/         0700, the child's cwd
//
// hands cfg to Claude Code, reads the login Claude Code left there with
// directory-explicit readers (LoginDir.Read), and discards the directory and
// the per-directory Keychain items Claude Code made for it (LoginDir.Discard).
// Claude Code's own "<cfg>.lock" lands inside the root, so one RemoveAll of
// the root covers it.
//
// Liveness. The round holds an exclusive flock on <root>/owner.lock for its
// whole life; the descriptor is close-on-exec, so neither claude nor anything
// it spawns can keep a dead round alive. The lock file is created and locked
// under a temporary name and only then renamed to owner.lock, so a probe can
// never take a just-created lock before its owner does. Every probe opens the
// existing file read-only without following a symlink, and never creates,
// truncates or MkdirAlls anything (filelock does all three, which a probe
// racing a removal must not).
//
// Creation and the sweep's claim phase both run under <login-tmp>/.lock, so
// the sweep never sees a half-created directory: a directory found there with
// no owner.lock crashed before its lock existed (or is in its owner's final
// RemoveAll) and is dead. Outside that lock (excludedLoginServices, the
// doctor --keychain scan) a missing or unopenable owner.lock reads as live —
// the conservative side, since excluding a service only hides it from prune.
//
// The Keychain items are addressed only by a service derived from a directory
// this code created: sessprofile.KeychainServiceName(<root>/cfg), with cfg
// built by filepath.Join from the root's path and never EvalSymlinks'd, so it
// is byte-identical to the CLAUDE_CONFIG_DIR value Claude Code hashed. The
// sweep recomputes it from the path, never from anything inside the directory.
// These are not the doctor accessors of keychainlogins.go: those refuse a live
// login directory's service, and the managed-key twin never matches their
// allowlist.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"git.dpemmons.com/dpemmons/cswap/internal/ccfile"
	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/filelock"
	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/sessprofile"
)

const (
	// loginTmpDirName is the sign-in profiles' parent under the backup root.
	loginTmpDirName = "login-tmp"
	// loginDirPrefix is os.MkdirTemp's pattern prefix for one profile.
	loginDirPrefix = "r-"
	// loginOwnerLockName is the liveness lock inside a profile's root.
	loginOwnerLockName = "owner.lock"
	// loginCreateLockName serialises creation against the sweep's claim phase.
	loginCreateLockName = ".lock"
	// loginCfgName and loginWorkName are the child's config dir and cwd.
	loginCfgName  = "cfg"
	loginWorkName = "work"
)

// loginDirName is the only entry name under login-tmp the sweep and the
// exclusion scan consider: os.MkdirTemp's "r-" plus its decimal random suffix.
// Anything else there is foreign and left alone.
var loginDirName = regexp.MustCompile(`^r-[0-9]+$`)

// ErrNoLogin reports a sign-in profile with no usable login in it: no
// credential, or no oauthAccount identity. The sign-in did not complete (or
// was signed out again); nothing is added.
var ErrNoLogin = errors.New("no login found in the sign-in profile")

// ErrLoginIsAPIKey reports a sign-in profile holding an API key — a managed
// key Keychain item, a primaryApiKey in its config, or an sk-ant-api
// credential. cswap login adds OAuth logins only; keys go through add-token.
var ErrLoginIsAPIKey = errors.New("the sign-in produced an API-key login")

// LoginDir is one round's throwaway sign-in profile (DESIGN A30). Root, Cfg
// and Work are fixed at creation; Cfg is the exact string to hand the child
// as CLAUDE_CONFIG_DIR. Discard is idempotent and safe to call from any
// goroutine, including the signal goroutine: it touches no environment.
type LoginDir struct {
	Root string
	Cfg  string
	Work string

	s    *Store
	lock *os.File

	mu     sync.Mutex
	expect *loginKeychainExpect // set by MarkAdded

	once       sync.Once
	discardErr error
}

// loginKeychainExpect is the hashed OAuth item as Read saw it, the bytes the
// after-add compare-and-act delete must still find.
type loginKeychainExpect struct {
	item  string
	found bool
}

// LoginSnapshot is the login a sign-in profile held when Read looked: plain
// data for lifecycle's add source (slice 6 adapts it), so what the user
// confirmed is exactly what is stored.
type LoginSnapshot struct {
	// Email, OrganizationUUID and OrganizationName are the config text's
	// oauthAccount identity (ccfile.ParseOAuthIdentity; null org fields "").
	Email            string
	OrganizationUUID string
	OrganizationName string
	// Credential is the OAuth credential, verbatim.
	Credential string
	// ConfigText is the profile's config file text, verbatim.
	ConfigText string
	// FromKeychain reports that Credential came from the hashed Keychain item
	// rather than <cfg>/.credentials.json.
	FromKeychain bool

	kc loginKeychainExpect
}

// loginTmpDir is <backupRoot>/login-tmp.
func (s *Store) loginTmpDir() string { return filepath.Join(s.backupDir, loginTmpDirName) }

// NewLoginDir creates a fresh sign-in profile and takes its owner lock, which
// it holds until Discard. The caller must Discard it on every path (defer it
// and register it with lifecycle.RegisterCleanup). It is refused on Windows.
func (s *Store) NewLoginDir() (*LoginDir, error) {
	if platform.IsWindows() {
		return nil, cerr.Session("cswap login is not supported on Windows")
	}
	parent := s.loginTmpDir()
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	if err := requireRealDir(parent); err != nil {
		return nil, err
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		return nil, err
	}
	var d *LoginDir
	err := withLoginCreateLock(parent, func() error {
		var err error
		d, err = s.createLoginDir(parent)
		return err
	})
	if err != nil {
		return nil, err
	}
	return d, nil
}

// createLoginDir is NewLoginDir's body under the creation lock. Any failure
// removes the half-made root.
func (s *Store) createLoginDir(parent string) (*LoginDir, error) {
	root, err := os.MkdirTemp(parent, loginDirPrefix) // 0700
	if err != nil {
		return nil, err
	}
	lock, err := createOwnerLock(root)
	if err != nil {
		_ = os.RemoveAll(root)
		return nil, err
	}
	d := &LoginDir{
		Root: root,
		Cfg:  filepath.Join(root, loginCfgName),
		Work: filepath.Join(root, loginWorkName),
		s:    s,
		lock: lock,
	}
	if err := makePrivateDirs(root, d.Cfg, d.Work); err != nil {
		releaseLoginLock(lock)
		_ = os.RemoveAll(root)
		return nil, err
	}
	return d, nil
}

// makePrivateDirs creates cfg and work under root and sets all three to 0700
// exactly, whatever the umask.
func makePrivateDirs(root, cfg, work string) error {
	for _, dir := range []string{cfg, work} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	for _, dir := range []string{root, cfg, work} {
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// createOwnerLock creates <root>/owner.lock already locked: the file is made
// and flocked under a temporary name, then renamed into place, so no probe
// can ever open owner.lock unlocked while its owner lives.
func createOwnerLock(root string) (*os.File, error) {
	tmp := filepath.Join(root, loginOwnerLockName+".tmp")
	f, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := tryLockLoginFile(f)
	if err == nil && !ok {
		err = errors.New("could not lock a freshly created sign-in profile")
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(root, loginOwnerLockName))
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// releaseLoginLock unlocks and closes an owner-lock descriptor (nil is a no-op).
func releaseLoginLock(f *os.File) {
	if f == nil {
		return
	}
	unlockLoginFile(f)
	_ = f.Close()
}

// withLoginCreateLock runs fn under <parent>/.lock. parent must already exist
// (filelock MkdirAlls the lock's parent, and login-tmp is never removed).
func withLoginCreateLock(parent string, fn func() error) error {
	return filelock.New(filepath.Join(parent, loginCreateLockName), 0).With(fn)
}

// requireRealDir refuses a path that is a symlink or not a directory: a
// symlinked login-tmp could send plaintext logins somewhere cswap did not make.
func requireRealDir(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return cerr.Session("%s is not a directory cswap created; remove it and try again", path)
	}
	return nil
}

// Read reads the login the sign-in left in the profile (DESIGN A30):
//
//   - the config text from <cfg>/.config.json if present, else
//     <cfg>/.claude.json — paths.GetGlobalConfigPath's precedence with
//     CLAUDE_CONFIG_DIR=cfg — and its identity via ccfile.ParseOAuthIdentity;
//   - on macOS the credential from the hashed Keychain item first, then
//     <cfg>/.credentials.json (Claude Code's own fallback, and the only store
//     elsewhere); an unusable Keychain falls through to the file, and if the
//     file is empty too while the identity is present the read fails with a
//     CredentialRead error naming the Keychain (not ErrNoLogin);
//   - a managed key under the hashed managed service, a primaryApiKey in the
//     config, or an sk-ant-api credential is refused with ErrLoginIsAPIKey;
//   - no credential or no identity is ErrNoLogin.
//
// It never writes. On error the snapshot is zero.
func (d *LoginDir) Read() (LoginSnapshot, error) {
	var snap LoginSnapshot
	configText, err := readLoginConfigText(d.Cfg)
	if err != nil {
		return LoginSnapshot{}, err
	}
	snap.ConfigText = configText
	email, org, orgName, ok := ccfile.ParseOAuthIdentity(configText)
	snap.Email, snap.OrganizationUUID, snap.OrganizationName = email, org, orgName

	macOS := d.s.Platform == platform.MacOS
	account := keychain.AccountName()
	// kcErr remembers an unusable Keychain so an empty file fallback can name
	// it rather than report a sign-in that did not complete.
	var kcErr error
	if macOS {
		v, found, err := d.s.kc.Get(sessprofile.KeychainServiceName(d.Cfg), account)
		switch {
		case err == nil:
			snap.kc = loginKeychainExpect{item: v, found: found}
			if found && strings.TrimSpace(v) != "" {
				snap.Credential, snap.FromKeychain = v, true
			}
		case keychain.IsUnusable(err):
			kcErr = err
			d.s.Log.Warningf("Keychain unusable reading the sign-in profile's login, trying its file: %v", err)
		default:
			return LoginSnapshot{}, cerr.CredentialRead("Failed to read the sign-in profile's Keychain login").Wrap(err)
		}
	}
	if snap.Credential == "" {
		raw, err := os.ReadFile(filepath.Join(d.Cfg, sessprofile.CredentialsFileName))
		switch {
		case err == nil:
			if strings.TrimSpace(string(raw)) != "" {
				snap.Credential = string(raw)
			}
		case !errors.Is(err, fs.ErrNotExist):
			return LoginSnapshot{}, cerr.CredentialRead("Failed to read the sign-in profile's credentials file").Wrap(err)
		}
	}

	if (macOS && d.s.kc.Exists(sessprofile.ManagedKeychainServiceName(d.Cfg), account)) ||
		configHasPrimaryAPIKey(configText) || credstore.LooksLikeAPIKey(snap.Credential) {
		return LoginSnapshot{}, cerr.Validation(
			"This sign-in produced an API-key login, which cswap login does not add. Add an API key with 'cswap add-token' instead.").Wrap(ErrLoginIsAPIKey)
	}
	if ok && snap.Credential == "" && kcErr != nil {
		// The identity is there, so the sign-in completed; its credential is
		// most likely in the Keychain cswap could not read. Not ErrNoLogin:
		// "did not complete / try again" would hide the real cause.
		return LoginSnapshot{}, cerr.CredentialRead(
			"The sign-in completed, but its login could not be read from the Keychain (%v) and it left no credentials file. Nothing was saved.", kcErr).Wrap(kcErr)
	}
	if !ok || snap.Credential == "" {
		return LoginSnapshot{}, cerr.CredentialRead("No login found: the sign-in did not complete").Wrap(ErrNoLogin)
	}
	return snap, nil
}

// readLoginConfigText reads the profile's config text with Claude Code's
// precedence: the legacy <cfg>/.config.json when it exists, else
// <cfg>/.claude.json. Absent is "" (no identity), not an error.
func readLoginConfigText(cfg string) (string, error) {
	path := filepath.Join(cfg, ".config.json")
	if _, err := os.Stat(path); err != nil {
		path = filepath.Join(cfg, ".claude.json")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", cerr.Config("Failed to read the sign-in profile's config").Wrap(err)
	}
	return string(raw), nil
}

// configHasPrimaryAPIKey reports a non-empty primaryApiKey in a config text.
func configHasPrimaryAPIKey(text string) bool {
	var m map[string]any
	if json.Unmarshal([]byte(text), &m) != nil {
		return false
	}
	k, _ := m["primaryApiKey"].(string)
	return k != ""
}

// MarkAdded records that snap — a Read of this profile — was stored. Discard
// then deletes the hashed OAuth Keychain item only while it still holds
// exactly the bytes Read saw (compare-and-act), instead of deleting it
// whatever it holds. A call after Discard has run changes nothing.
func (d *LoginDir) MarkAdded(snap LoginSnapshot) {
	d.mu.Lock()
	defer d.mu.Unlock()
	kc := snap.kc
	d.expect = &kc
}

// Discard removes the profile: on macOS its per-directory Keychain items
// first, then the directory, then its owner lock. It runs once (sync.Once);
// every later or concurrent call waits for that run and returns its result.
// It touches no environment, so the signal goroutine may call it.
//
// After MarkAdded the hashed OAuth item is deleted only if it still holds the
// bytes Read returned; otherwise it is left in place (doctor --keychain will
// list it once this directory is gone) and the error wraps
// ErrKeychainLoginChanged. On every other path (retry, quit, signal) the item
// is deleted if present — deliberate, as its service derives only from a
// directory this code created. The managed-key twin is deleted only if
// present. The directory is removed even when a Keychain step fails.
func (d *LoginDir) Discard() error {
	d.once.Do(func() {
		d.mu.Lock()
		expect := d.expect
		d.mu.Unlock()
		d.discardErr = d.s.removeLoginDir(d.Root, d.lock, expect)
	})
	return d.discardErr
}

// removeLoginDir is Discard's and the sweep's shared teardown. lock (may be
// nil) is released last, after the directory is gone.
func (s *Store) removeLoginDir(root string, lock *os.File, expect *loginKeychainExpect) error {
	var errs []error
	if s.Platform == platform.MacOS {
		errs = append(errs, s.deleteLoginKeychainItems(filepath.Join(root, loginCfgName), expect))
	}
	for _, p := range []string{filepath.Join(root, loginCfgName), filepath.Join(root, loginWorkName), root} {
		if err := os.RemoveAll(p); err != nil {
			errs = append(errs, err)
		}
	}
	releaseLoginLock(lock)
	return errors.Join(errs...)
}

// deleteLoginKeychainItems deletes the profile's hashed OAuth item —
// compare-and-act against expect when non-nil, else if present — and its
// managed-key twin if present. Presence is checked with Exists, which reads
// attributes only.
func (s *Store) deleteLoginKeychainItems(cfg string, expect *loginKeychainExpect) error {
	account := keychain.AccountName()
	svc := sessprofile.KeychainServiceName(cfg)
	var errs []error
	if expect != nil {
		now, found, err := s.kc.Get(svc, account)
		switch {
		case err != nil:
			errs = append(errs, err)
		case !found:
		case expect.found && now == expect.item:
			errs = append(errs, s.kc.Delete(svc, account))
		default:
			errs = append(errs, fmt.Errorf("%w: left %q in place", ErrKeychainLoginChanged, svc))
		}
	} else if s.kc.Exists(svc, account) {
		errs = append(errs, s.kc.Delete(svc, account))
	}
	if managed := sessprofile.ManagedKeychainServiceName(cfg); s.kc.Exists(managed, account) {
		errs = append(errs, s.kc.Delete(managed, account))
	}
	return errors.Join(errs...)
}

// loginDirState is a liveness probe's verdict on one profile root.
type loginDirState int

const (
	// loginDirLive: another description holds owner.lock.
	loginDirLive loginDirState = iota
	// loginDirDead: the probe took owner.lock (and holds it).
	loginDirDead
	// loginDirNoLock: there is no owner.lock.
	loginDirNoLock
	// loginDirUnknown: owner.lock is a symlink or not a regular file, or could
	// not be opened or locked.
	loginDirUnknown
)

// probeLoginDir try-locks <root>/owner.lock without creating, truncating or
// following it. On loginDirDead the returned descriptor holds the lock and the
// caller must release it.
func probeLoginDir(root string) (*os.File, loginDirState) {
	path := filepath.Join(root, loginOwnerLockName)
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, loginDirNoLock
	}
	if err != nil || !fi.Mode().IsRegular() {
		return nil, loginDirUnknown
	}
	f, err := openLoginLock(path)
	if err != nil {
		return nil, loginDirUnknown
	}
	ok, err := tryLockLoginFile(f)
	switch {
	case err != nil:
		f.Close()
		return nil, loginDirUnknown
	case !ok:
		f.Close()
		return nil, loginDirLive
	}
	return f, loginDirDead
}

// loginDirRoots lists the real (non-symlink) directories under parent whose
// names match loginDirName. A missing parent is no roots.
func loginDirRoots(parent string) ([]string, error) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var roots []string
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink != 0 || !e.IsDir() || !loginDirName.MatchString(e.Name()) {
			continue
		}
		roots = append(roots, filepath.Join(parent, e.Name()))
	}
	return roots, nil
}

// liveLoginDirs is every profile root under login-tmp not provably dead: the
// probe could not take its owner lock, or it has none (outside the creation
// lock that may be a profile mid-creation). A dead root's lock is released at
// once.
func (s *Store) liveLoginDirs() []string {
	parent := s.loginTmpDir()
	if requireRealDir(parent) != nil {
		return nil
	}
	roots, _ := loginDirRoots(parent)
	var live []string
	for _, root := range roots {
		f, state := probeLoginDir(root)
		if state == loginDirDead {
			releaseLoginLock(f)
			continue
		}
		live = append(live, root)
	}
	return live
}

// SweepLoginDirs discards every dead sign-in profile a crashed or killed
// cswap login left behind (DESIGN A30; run at interactive start). It returns
// how many it removed.
//
// Only real directories named r-<digits> directly under login-tmp are
// considered; symlinks and foreign names are left alone. Under the creation
// lock it claims each one whose owner lock it can take (the owner is dead) or
// that has no owner lock at all (it died before its lock existed), holding the
// taken locks; then, outside it, it deletes each claimed profile's hashed
// Keychain item and managed twin if present — the services recomputed from
// the path — and the directory. A held lock is a live round and is skipped.
// The leftovers are discarded, never offered for adding.
func (s *Store) SweepLoginDirs() (int, error) {
	if platform.IsWindows() {
		return 0, nil
	}
	parent := s.loginTmpDir()
	if _, err := os.Lstat(parent); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err := requireRealDir(parent); err != nil {
		return 0, err
	}
	type claim struct {
		root string
		lock *os.File
	}
	var claims []claim
	err := withLoginCreateLock(parent, func() error {
		roots, err := loginDirRoots(parent)
		if err != nil {
			return err
		}
		for _, root := range roots {
			switch f, state := probeLoginDir(root); state {
			case loginDirDead:
				claims = append(claims, claim{root, f})
			case loginDirNoLock:
				claims = append(claims, claim{root, nil})
			}
		}
		return nil
	})
	if err != nil {
		for _, c := range claims {
			releaseLoginLock(c.lock)
		}
		return 0, err
	}
	var errs []error
	removed := 0
	for _, c := range claims {
		if err := s.removeLoginDir(c.root, c.lock, nil); err != nil {
			errs = append(errs, err)
		}
		if _, err := os.Lstat(c.root); errors.Is(err, fs.ErrNotExist) {
			removed++
		}
	}
	return removed, errors.Join(errs...)
}
