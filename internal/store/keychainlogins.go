// keychainlogins.go — the allowlisted window cswap doctor's --keychain scan has
// onto Claude Code's per-directory Keychain logins (DESIGN A29, repair R2).
//
// Claude Code keeps a login per CLAUDE_CONFIG_DIR under the service
// "Claude Code-credentials-<first 8 hex of sha256(dir)>", account
// keychain.AccountName(). A directory used once and forgotten leaves its login
// there, and that login can be the one a slot holding another account's token
// should have had. Doctor may read such an item, write it back (a refresh,
// exactly as Claude Code itself does), and delete it (--prune-keychain) — and
// nothing else in the Keychain. The store's Keychain client is unexported so
// this file is the only way in, and every entry point applies one allowlist:
//
//   - the service matches ^Claude Code-credentials-[0-9a-f]{8}$, so Claude
//     Code's default login ("Claude Code-credentials"), managed keys and
//     cswap's own "claude-swap" backups are never touched;
//   - the account is keychain.AccountName(), the one Claude Code writes under;
//   - the service is not the hash of a cswap session profile directory (those
//     are cswap's own, bootstrapped from a slot), of the current
//     CLAUDE_CONFIG_DIR (that is the live login doctor inspects as such), nor
//     of a live cswap login sign-in profile (DESIGN A30: an in-flight login a
//     concurrent prune must not remove; a dead one's leftover stays visible).
//
// Deletion and write-back are compare-and-act: the item is re-read immediately
// before and the caller's expected bytes must match exactly, because a Claude
// Code still running in that directory can rotate the item at any moment and
// cswap cannot see the process.
package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/sessprofile"
)

// keychainLoginService is the only service shape the accessors act on.
var keychainLoginService = regexp.MustCompile(`^Claude Code-credentials-[0-9a-f]{8}$`)

// ErrNotKeychainLogin refuses a Keychain operation on a service outside the
// allowlist.
var ErrNotKeychainLogin = errors.New("not an allowlisted per-directory Claude Code login")

// ErrKeychainLoginChanged refuses a compare-and-act whose item no longer holds
// the bytes the caller verified.
var ErrKeychainLoginChanged = errors.New("the Keychain login changed since it was read")

// KeychainLogin is one allowlisted per-directory Claude Code login, by its
// attributes alone. Created and Modified are the Keychain's stamps as printed
// ("20261127185518Z"), "" when unknown.
type KeychainLogin struct {
	Service  string
	Created  string
	Modified string
}

// IsKeychainLoginService reports whether service has the per-directory login
// shape. It is the pattern half of the allowlist only; the accessors also
// exclude session-profile and CLAUDE_CONFIG_DIR hashes.
func IsKeychainLoginService(service string) bool {
	return keychainLoginService.MatchString(service)
}

// KeychainLogins lists the allowlisted per-directory logins, sorted by
// service. It reads attributes only: no secret is decrypted.
func (s *Store) KeychainLogins() ([]KeychainLogin, error) {
	items, err := s.kc.List()
	if err != nil {
		return nil, err
	}
	excluded := s.excludedLoginServices()
	account := keychain.AccountName()
	var out []KeychainLogin
	for _, it := range items {
		if it.Account != account || !keychainLoginService.MatchString(it.Service) || excluded[it.Service] {
			continue
		}
		out = append(out, KeychainLogin{Service: it.Service, Created: it.Created, Modified: it.Modified})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Service < out[j].Service })
	return out, nil
}

// ReadKeychainLogin reads an allowlisted login's credential. found is false
// when the item is absent.
func (s *Store) ReadKeychainLogin(service string) (creds string, found bool, err error) {
	if err := s.allowKeychainLogin(service); err != nil {
		return "", false, err
	}
	return s.kc.Get(service, keychain.AccountName())
}

// WriteKeychainLogin replaces an allowlisted login's credential with creds,
// but only while it still holds exactly expect: the write-back of a refresh
// doctor made with that item's token, which leaves the item a valid login of
// the next generation, as Claude Code's own refresh would.
func (s *Store) WriteKeychainLogin(service, expect, creds string) error {
	if err := s.confirmKeychainLogin(service, expect); err != nil {
		return err
	}
	return s.kc.Set(service, keychain.AccountName(), creds)
}

// DeleteKeychainLogin deletes an allowlisted login, but only while it still
// holds exactly expect: the item is re-read and byte-compared immediately
// before the delete.
func (s *Store) DeleteKeychainLogin(service, expect string) error {
	if err := s.confirmKeychainLogin(service, expect); err != nil {
		return err
	}
	return s.kc.Delete(service, keychain.AccountName())
}

// confirmKeychainLogin is the compare half of compare-and-act.
func (s *Store) confirmKeychainLogin(service, expect string) error {
	now, found, err := s.ReadKeychainLogin(service)
	if err != nil {
		return err
	}
	if !found || now != expect {
		return ErrKeychainLoginChanged
	}
	return nil
}

// allowKeychainLogin is the allowlist every accessor applies.
func (s *Store) allowKeychainLogin(service string) error {
	if !keychainLoginService.MatchString(service) || s.excludedLoginServices()[service] {
		return fmt.Errorf("%w: %q", ErrNotKeychainLogin, service)
	}
	return nil
}

// excludedLoginServices is the set of hashed services that have the login
// shape but are not orphans: every cswap session profile's (each directory
// under sessions/, and every roster slot's profile path whether or not it
// exists yet), the current CLAUDE_CONFIG_DIR's, and every live cswap login
// sign-in profile's cfg (DESIGN A30; liveLoginDirs — a profile whose owner
// lock the probe could take is dead and its leftover item stays an orphan).
// Claude Code hashes the unresolved directory string, so these are computed
// from the same strings cswap hands it.
func (s *Store) excludedLoginServices() map[string]bool {
	out := map[string]bool{}
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		out[sessprofile.KeychainServiceName(dir)] = true
	}
	sessions := filepath.Join(s.backupDir, "sessions")
	if entries, err := os.ReadDir(sessions); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				out[sessprofile.KeychainServiceName(filepath.Join(sessions, e.Name()))] = true
			}
		}
	}
	if data, err := s.ReadSequence(); err == nil && data != nil {
		for num := range data.Accounts {
			rec, _ := recordFor(data, num)
			out[sessprofile.KeychainServiceName(s.SessionDir(num, strField(rec, "email")))] = true
		}
	}
	for _, root := range s.liveLoginDirs() {
		out[sessprofile.KeychainServiceName(filepath.Join(root, loginCfgName))] = true
	}
	return out
}
