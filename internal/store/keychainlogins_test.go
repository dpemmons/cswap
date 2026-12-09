// Tests for the allowlisted per-directory Keychain login accessors (DESIGN A29,
// repair R2): only ^Claude Code-credentials-[0-9a-f]{8}$ under
// keychain.AccountName(), never a session profile's or the current
// CLAUDE_CONFIG_DIR's hash, is listed, read, written or deleted; and a write or
// delete acts only while the item still holds the bytes the caller expects.
package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/sessprofile"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

// kcStore is freshStore with an injected fake Keychain.
func kcStore(t *testing.T) (*Store, *keychain.Fake) {
	t.Helper()
	testutil.Setenv(t, "HOME", t.TempDir())
	testutil.Unsetenv(t, "CLAUDE_CONFIG_DIR")
	testutil.Unsetenv(t, "XDG_DATA_HOME")
	kc := keychain.NewFake()
	s, err := New(Options{Clock: testutil.FixedClock(t, "2026-07-17T09:00:00Z"), Keychain: kc, Stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := s.SetupDirectories(); err != nil {
		t.Fatal(err)
	}
	return s, kc
}

// TestKeychainLoginAllowlist pins the allowlist on every accessor. A decoy of
// each excluded kind is seeded beside one genuine orphan: Claude Code's default
// login, a managed key, cswap's own backup service, a hash with a ninth or an
// uppercase digit, the right service under another account, a session
// profile's hash (both a profile directory on disk and a roster slot's profile
// path), and the current CLAUDE_CONFIG_DIR's hash. Only the orphan is listed;
// read, write and delete of every decoy are refused with ErrNotKeychainLogin and
// leave the decoy in place.
func TestKeychainLoginAllowlist(t *testing.T) {
	s, kc := kcStore(t)
	writeSequenceRaw(t, s, `{"activeAccountNumber": null, "lastUpdated": "", "sequence": [3], "accounts": {"3": {"email": "c@x.com"}}}`)
	user := keychain.AccountName()
	cfgDir := filepath.Join(t.TempDir(), "custom")
	testutil.Setenv(t, "CLAUDE_CONFIG_DIR", cfgDir)
	onDisk := filepath.Join(s.BackupDir(), "sessions", "7-old_x.com")
	if err := os.MkdirAll(onDisk, 0o700); err != nil {
		t.Fatal(err)
	}

	orphan := sessprofile.KeychainServiceName("/Users/u/.claude-forgotten")
	decoys := map[string][2]string{
		"default login":       {"Claude Code-credentials", user},
		"managed key":         {"Claude Code", user},
		"cswap backup":        {"claude-swap", user},
		"nine hex digits":     {orphan + "0", user},
		"uppercase hex":       {"Claude Code-credentials-260ECED8", user},
		"another account":     {orphan, user + "-other"},
		"session dir on disk": {sessprofile.KeychainServiceName(onDisk), user},
		"roster slot profile": {sessprofile.KeychainServiceName(s.SessionDir("3", "c@x.com")), user},
		"CLAUDE_CONFIG_DIR":   {sessprofile.KeychainServiceName(cfgDir), user},
	}
	_ = kc.Set(orphan, user, "ORPHAN")
	for _, d := range decoys {
		_ = kc.Set(d[0], d[1], "DECOY")
	}

	logins, err := s.KeychainLogins()
	if err != nil {
		t.Fatal(err)
	}
	if len(logins) != 1 || logins[0].Service != orphan {
		t.Fatalf("KeychainLogins = %+v, want only %s", logins, orphan)
	}
	if v, found, err := s.ReadKeychainLogin(orphan); err != nil || !found || v != "ORPHAN" {
		t.Errorf("ReadKeychainLogin(orphan) = %q %v %v", v, found, err)
	}

	for name, d := range decoys {
		if d[1] != user {
			continue // the same service under another account: the accessors only ever use AccountName()
		}
		t.Run(name, func(t *testing.T) {
			if _, _, err := s.ReadKeychainLogin(d[0]); !errors.Is(err, ErrNotKeychainLogin) {
				t.Errorf("read err = %v, want ErrNotKeychainLogin", err)
			}
			if err := s.WriteKeychainLogin(d[0], "DECOY", "NEW"); !errors.Is(err, ErrNotKeychainLogin) {
				t.Errorf("write err = %v, want ErrNotKeychainLogin", err)
			}
			if err := s.DeleteKeychainLogin(d[0], "DECOY"); !errors.Is(err, ErrNotKeychainLogin) {
				t.Errorf("delete err = %v, want ErrNotKeychainLogin", err)
			}
			if v, found, _ := kc.Get(d[0], d[1]); !found || v != "DECOY" {
				t.Errorf("decoy %s = %q (found %v), want it untouched", d[0], v, found)
			}
		})
	}
	if v, _, _ := kc.Get(orphan, user+"-other"); v != "DECOY" {
		t.Errorf("the orphan's service under another account was touched: %q", v)
	}
}

// TestKeychainLoginCompareAndAct pins compare-and-act: a delete or write-back
// whose expected bytes no longer match the item (it rotated after it was read)
// is refused with ErrKeychainLoginChanged and changes nothing; with the bytes
// matching, the delete removes the item and the write-back replaces it.
func TestKeychainLoginCompareAndAct(t *testing.T) {
	s, kc := kcStore(t)
	user := keychain.AccountName()
	svc := sessprofile.KeychainServiceName("/Users/u/.claude-forgotten")
	_ = kc.Set(svc, user, "GEN-2")

	if err := s.DeleteKeychainLogin(svc, "GEN-1"); !errors.Is(err, ErrKeychainLoginChanged) {
		t.Errorf("stale delete err = %v, want ErrKeychainLoginChanged", err)
	}
	if err := s.WriteKeychainLogin(svc, "GEN-1", "GEN-X"); !errors.Is(err, ErrKeychainLoginChanged) {
		t.Errorf("stale write err = %v, want ErrKeychainLoginChanged", err)
	}
	if v, found, _ := kc.Get(svc, user); !found || v != "GEN-2" {
		t.Fatalf("item = %q (found %v) after refused acts, want GEN-2", v, found)
	}

	if err := s.WriteKeychainLogin(svc, "GEN-2", "GEN-3"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if v, _, _ := kc.Get(svc, user); v != "GEN-3" {
		t.Errorf("item = %q after write-back, want GEN-3", v)
	}
	if err := s.DeleteKeychainLogin(svc, "GEN-3"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if kc.Exists(svc, user) {
		t.Error("item survived a matching delete")
	}
	if err := s.DeleteKeychainLogin(svc, "GEN-3"); !errors.Is(err, ErrKeychainLoginChanged) {
		t.Errorf("delete of an absent item err = %v, want ErrKeychainLoginChanged", err)
	}
}

// TestKeychainLoginsExcludeLiveLoginDir pins the cswap login exclusion (DESIGN
// A30): a live sign-in profile's hashed item is not listed and every accessor
// refuses it, so a concurrent doctor --prune-keychain cannot remove an
// in-flight login; a dead profile's leftover item stays listed as an orphan,
// and the scan's probe leaves that dead profile sweepable.
func TestKeychainLoginsExcludeLiveLoginDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cswap login is refused on Windows")
	}
	s, kc := kcStore(t)
	user := keychain.AccountName()
	live, err := s.NewLoginDir()
	if err != nil {
		t.Fatalf("NewLoginDir: %v", err)
	}
	t.Cleanup(func() { _ = live.Discard() })
	liveSvc := sessprofile.KeychainServiceName(live.Cfg)
	_ = kc.Set(liveSvc, user, "IN-FLIGHT")

	dead := filepath.Join(filepath.Dir(live.Root), "r-9")
	if err := os.MkdirAll(filepath.Join(dead, "cfg"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dead, "owner.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deadSvc := sessprofile.KeychainServiceName(filepath.Join(dead, "cfg"))
	_ = kc.Set(deadSvc, user, "LEFTOVER")

	logins, err := s.KeychainLogins()
	if err != nil {
		t.Fatal(err)
	}
	if len(logins) != 1 || logins[0].Service != deadSvc {
		t.Fatalf("KeychainLogins = %+v, want only the dead profile's %s", logins, deadSvc)
	}
	if _, _, err := s.ReadKeychainLogin(liveSvc); !errors.Is(err, ErrNotKeychainLogin) {
		t.Errorf("read of the live profile's item err = %v, want ErrNotKeychainLogin", err)
	}
	if err := s.DeleteKeychainLogin(liveSvc, "IN-FLIGHT"); !errors.Is(err, ErrNotKeychainLogin) {
		t.Errorf("delete of the live profile's item err = %v, want ErrNotKeychainLogin", err)
	}
	if v, found, _ := kc.Get(liveSvc, user); !found || v != "IN-FLIGHT" {
		t.Errorf("live item = %q (found %v), want it untouched", v, found)
	}
	if n, err := s.SweepLoginDirs(); n != 1 || err != nil {
		t.Errorf("SweepLoginDirs after the scan = %d, %v; want 1, nil", n, err)
	}
}
