// The active credential (Claude Code's own store): the ordered OAuth-then-
// managed-key read with the bounded Keychain retry, and the single-axis write
// that clears the opposite axis. macOS routes through the Keychain while usable;
// every other platform uses the plaintext .credentials.json / primaryApiKey.
//
// Implements spec 03§5.4–5.6 (reading/writing the active credential and the
// key-scoped ~/.claude.json RMW), delegating the file I/O to internal/ccfile,
// plus the split-source OAuth read cswap doctor uses (DESIGN A29).

package credstore

import (
	"errors"
	"io/fs"
	"os"
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/ccfile"
	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/paths"
	"git.dpemmons.com/dpemmons/cswap/internal/sessprofile"
)

// activeOAuthService is the Keychain service holding the live login Claude Code
// would use under this process's environment. With CLAUDE_CONFIG_DIR set, Claude
// Code keeps that config dir's OAuth credential under a service suffixed with a
// hash of the env value, not under the default service, while the identity
// (.claude.json) lives inside the dir. Reading the default service here would
// pair the dir's identity with whatever account is logged in by default — which
// is how `CLAUDE_CONFIG_DIR=<dir> cswap add` once stored one account's token
// under ten other accounts' names. A cswap session pin never reaches this: the
// CLI unsets a session-profile CLAUDE_CONFIG_DIR before any command runs.
func activeOAuthService() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return sessprofile.KeychainServiceName(dir)
	}
	return claudeCodeKeychainService
}

// activeManagedService is activeOAuthService's twin for the managed API key:
// under a custom CLAUDE_CONFIG_DIR Claude Code keeps that dir's key under the
// hashed service, so reading, writing or clearing the default one would pair
// the dir's identity with, or delete, the default login's key.
func activeManagedService() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return sessprofile.ManagedKeychainServiceName(dir)
	}
	return managedKeychainService
}

// ReadActive reads Claude Code's active credential, classifying the outcome
// (spec 03§5.4). It tries the OAuth credential fully first (Keychain then the
// plaintext file) so a Keychain-empty OAuth-file login is never misread as an
// API key, then the managed-key locations. A present-but-unreadable plaintext
// credentials file returns a non-nil error (Python's None outcome, which the
// caller maps to a CredentialReadError); "nothing anywhere" returns "" with the
// keychainUnavailable flag set when the OAuth Keychain read failed uncovered.
func (s *FileKeychainStore) ReadActive() (string, bool, error) {
	keychainFailed := false
	// 1. OAuth Keychain (macOS, when usable), with a bounded retry.
	if s.useKeychain() {
		val, failed := s.readActiveOAuthKeychain()
		keychainFailed = failed
		if val != "" {
			return val, false, nil
		}
	} else if s.macOS() {
		// Keychain already known unusable this process: absence below is
		// "keychain unavailable", not a genuinely empty slot.
		keychainFailed = true
	}

	// 2. OAuth plaintext file (Claude Code's own fallback; every platform).
	raw, existsFile, rerr := ccfile.ReadCredentialsFile()
	if rerr != nil {
		// A present credentials file that could not be read → Python's None.
		s.log.Errorf("Failed to read credentials file: %v", rerr)
		return "", false, rerr
	}
	if existsFile && strings.TrimSpace(raw) != "" {
		return raw, false, nil // raw text, NOT stripped
	}

	// 3. Managed API key.
	if key := s.readManagedKey(); key != "" {
		return key, false, nil
	}
	return "", keychainFailed, nil
}

// ActiveOAuthSources is the live OAuth credential as each of Claude Code's two
// stores holds it, read separately (DESIGN A29, cswap doctor). ReadActive
// returns only the winner — the Keychain item on macOS while it is usable, else
// the plaintext file — so a shadow .credentials.json that has drifted from the
// Keychain item is invisible through it. Doctor reads both to report that drift.
type ActiveOAuthSources struct {
	// Keychain is the active OAuth Keychain item ("" when absent, when every
	// bounded attempt failed, or off macOS / with the Keychain unusable).
	Keychain string
	// KeychainFailed reports, on macOS, that the item could not be read: every
	// bounded attempt raised, or the Keychain was already known unusable this
	// process (ReadActive's keychainUnavailable). Keychain is then "" without
	// meaning the item is absent, and File is not the login Claude Code reads.
	KeychainFailed bool
	// File is the plaintext .credentials.json text, verbatim ("" when absent,
	// blank or unreadable).
	File string
	// FileErr is the error reading a present .credentials.json, set only when
	// the Keychain item was read: the item is then the live credential, and
	// the shadow file's drift could not be checked. With no Keychain item the
	// error is ReadActiveOAuthSources' own.
	FileErr error
}

// Winner is the OAuth credential ReadActive would return: the Keychain item
// when present, else the file ("" when neither holds one).
func (a ActiveOAuthSources) Winner() string {
	if a.Keychain != "" {
		return a.Keychain
	}
	if strings.TrimSpace(a.File) != "" {
		return a.File
	}
	return ""
}

// ReadActiveOAuthSources reads the active OAuth credential from the Keychain
// item and the plaintext file independently (see ActiveOAuthSources). The
// Keychain half is ReadActive's own step 1 — same service (activeOAuthService,
// so a custom CLAUDE_CONFIG_DIR reads that dir's hashed item), same bounded
// retry, and KeychainFailed set exactly where ReadActive would flag the
// Keychain unavailable — and the file half its step 2, read whether or not the
// Keychain answered. A present-but-unreadable file returns a non-nil error only
// when the Keychain gave no credential, which is exactly when ReadActive fails
// on it too; beside a Keychain item it is FileErr, since the item is the live
// credential and the file only its shadow. The managed API key is not read: it
// has no OAuth identity to verify.
func (s *FileKeychainStore) ReadActiveOAuthSources() (ActiveOAuthSources, error) {
	var out ActiveOAuthSources
	if s.useKeychain() {
		out.Keychain, out.KeychainFailed = s.readActiveOAuthKeychain()
	} else if s.macOS() {
		// Keychain already known unusable this process: the item was not
		// read, which is not the same as there being none (ReadActive).
		out.KeychainFailed = true
	}
	raw, existsFile, rerr := ccfile.ReadCredentialsFile()
	if rerr != nil {
		if out.Keychain != "" {
			s.log.Warningf("Could not read the shadow credentials file: %v", rerr)
			out.FileErr = rerr
			return out, nil
		}
		s.log.Errorf("Failed to read credentials file: %v", rerr)
		return out, rerr
	}
	if existsFile && strings.TrimSpace(raw) != "" {
		out.File = raw
	}
	return out, nil
}

// readActiveOAuthKeychain reads the active OAuth Keychain item with a bounded
// retry (spec 03§5.4). Returns (value, failed): value is "" when absent (rc-44,
// not retried) or after every attempt failed; failed is true only when every
// attempt raised.
func (s *FileKeychainStore) readActiveOAuthKeychain() (string, bool) {
	var lastErr error
	for attempt := 0; attempt < activeReadAttempts; attempt++ {
		v, _, err := s.kcGet(activeOAuthService(), keychain.AccountName())
		if err == nil {
			return v, false
		}
		lastErr = err
		if attempt+1 < activeReadAttempts {
			s.sleep(activeReadRetryDelay)
		}
	}
	s.log.Warningf("Keychain read failed after %d attempt(s), trying file: %v", activeReadAttempts, lastErr)
	return "", true
}

// readManagedKey reads the active managed API key, "" when absent (spec 03§5.4):
// macOS Keychain "Claude Code" first, then ~/.claude.json primaryApiKey.
func (s *FileKeychainStore) readManagedKey() string {
	if s.useKeychain() {
		v, _, err := s.kcGet(activeManagedService(), keychain.AccountName())
		if err != nil {
			s.log.Warningf("Managed-key Keychain read failed: %v", err)
		} else if v != "" {
			return v
		}
	}
	if cfg := s.readGlobalConfig(); cfg != nil {
		if k, ok := cfg["primaryApiKey"].(string); ok && k != "" {
			return k
		}
	}
	return ""
}

// readGlobalConfig is the lenient ~/.claude.json read (spec 03§5.4): absent or
// unreadable → nil (with a warning on a genuine error, mirroring Python's
// swallow-to-None). A non-object top level also reads as nil (ccfile surfaces it
// as an error, so it is logged here — a log-only difference from Python).
func (s *FileKeychainStore) readGlobalConfig() map[string]any {
	m, err := ccfile.ReadGlobalConfig()
	if err != nil {
		s.log.Warningf("Failed to read global config: %v", err)
		return nil
	}
	return m
}

// WriteActive writes Claude Code's active credential, enforcing a single auth
// axis (spec 03§5.5): a managed key clears OAuth and vice-versa.
func (s *FileKeychainStore) WriteActive(creds string) error {
	if LooksLikeAPIKey(creds) {
		return s.writeManagedCredentials(strings.TrimSpace(creds))
	}
	if err := s.writeOAuthCredentials(creds); err != nil {
		return err
	}
	s.clearManagedKey()
	return nil
}

// writeOAuthCredentials writes Claude Code's active OAuth credential (spec
// 03§5.5). macOS writes the Keychain when usable and bumps an already-present
// shadow .credentials.json (#86 hot-reload); on failure or off macOS it writes
// the plaintext file, best-effort clears any stale Keychain entry, and pins file
// mode.
func (s *FileKeychainStore) writeOAuthCredentials(creds string) error {
	if s.useKeychain() {
		err := s.kcSet(activeOAuthService(), keychain.AccountName(), creds)
		if err == nil {
			s.refreshStaleCredentialsFile(creds)
			s.setBackend("keychain")
			return nil
		}
		if !keychain.IsUnusable(err) {
			return err // a programming error propagates
		}
		s.log.Warningf("Keychain write failed, falling back to file: %v", err)
	}
	// File mode: non-macOS, Keychain known unusable, or a just-failed write.
	if err := ccfile.WriteCredentialsFile(creds); err != nil {
		return cerr.CredentialWrite("Failed to write credentials: %v", err)
	}
	s.deleteActiveKeychainEntry()
	if s.macOS() {
		s.pinFileMode()
	}
	s.setBackend("file")
	return nil
}

// refreshStaleCredentialsFile bumps an already-present .credentials.json's mtime
// after a Keychain write (rewrite-when-present / never-create, #86). Best-effort.
func (s *FileKeychainStore) refreshStaleCredentialsFile(creds string) {
	if !exists(paths.GetCredentialsPath()) {
		return
	}
	if err := ccfile.WriteCredentialsFile(creds); err != nil {
		s.log.Warningf("Could not refresh .credentials.json after Keychain write (%v); a running session may not hot-reload until restart", err)
	}
}

// writeManagedCredentials activates a managed API key, then clears OAuth (spec
// 03§5.6). It records the approved form on every platform (even on Keychain
// success) and stores the key in the Keychain when usable, else primaryApiKey.
func (s *FileKeychainStore) writeManagedCredentials(apiKey string) error {
	wroteToKeychain := false
	if s.useKeychain() {
		err := s.kcSet(activeManagedService(), keychain.AccountName(), apiKey)
		if err == nil {
			wroteToKeychain = true
		} else if !keychain.IsUnusable(err) {
			return err // a programming error propagates
		} else {
			s.log.Warningf("Managed-key Keychain write failed, falling back to config: %v", err)
		}
	}

	approved := ApprovedForm(apiKey)
	mutate := func(cfg map[string]any) {
		responses, ok := cfg["customApiKeyResponses"].(map[string]any)
		if !ok {
			responses = map[string]any{}
		}
		approvedList, ok := responses["approved"].([]any)
		if !ok {
			approvedList = []any{}
		}
		found := false
		for _, v := range approvedList {
			if str, _ := v.(string); str == approved {
				found = true
				break
			}
		}
		if !found {
			approvedList = append(approvedList, approved)
		}
		responses["approved"] = approvedList
		if _, ok := responses["rejected"]; !ok {
			responses["rejected"] = []any{}
		}
		cfg["customApiKeyResponses"] = responses
		if wroteToKeychain {
			delete(cfg, "primaryApiKey") // keep the key out of plaintext
		} else {
			cfg["primaryApiKey"] = apiKey
		}
	}
	if err := ccfile.UpdateGlobalConfig(mutate); err != nil {
		return cerr.CredentialWrite("Failed to write managed API key: %v", err)
	}

	// Mutual exclusion: drop the OAuth credential so it can't shadow the key.
	s.clearOAuthCredential()
	if s.macOS() && !wroteToKeychain {
		// The key fell back to primaryApiKey while a stale "Claude Code" Keychain
		// item may remain (read before primaryApiKey). Pin so a cooldown re-probe
		// can't read that residual over the fresh fallback value.
		s.pinFileMode()
	}
	if wroteToKeychain {
		s.setBackend("keychain")
	} else {
		s.setBackend("file")
	}
	return nil
}

// clearManagedKey clears any active managed API key (Claude Code removeApiKey
// semantics, spec 03§5.6): deletes the macOS Keychain item (best-effort, not
// through the usability cache) and drops primaryApiKey, leaving
// customApiKeyResponses.approved intact. A no-op when no key is present.
func (s *FileKeychainStore) clearManagedKey() {
	if s.macOS() {
		_ = s.kc.Delete(activeManagedService(), keychain.AccountName())
	}
	cfg := s.readGlobalConfig()
	if cfg != nil {
		if v, ok := cfg["primaryApiKey"]; ok && v != nil {
			if err := ccfile.UpdateGlobalConfig(func(c map[string]any) { delete(c, "primaryApiKey") }); err != nil {
				s.log.Warningf("Failed to clear primaryApiKey: %v", err)
			}
		}
	}
}

// clearOAuthCredential clears the active OAuth credential — Keychain item and
// plaintext file (best-effort, spec 03§5.6).
func (s *FileKeychainStore) clearOAuthCredential() {
	s.deleteActiveKeychainEntry()
	p := paths.GetCredentialsPath()
	if exists(p) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.log.Warningf("Failed to remove credentials file: %v", err)
		}
	}
}

// deleteActiveKeychainEntry best-effort removes the active OAuth Keychain item
// (macOS only, not through the usability cache) so Claude Code's Keychain-first
// read can't resurrect a stale entry after a file fallback (#30337).
func (s *FileKeychainStore) deleteActiveKeychainEntry() {
	if !s.macOS() {
		return
	}
	_ = s.kc.Delete(activeOAuthService(), keychain.AccountName())
}
