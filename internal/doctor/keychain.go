// keychain.go — the --keychain scan (DESIGN A29, macOS): read every
// per-directory Claude Code login the store's allowlist lets doctor see
// (store.KeychainLogins: "Claude Code-credentials-<8 hex>" under
// keychain.AccountName(), never a cswap session profile's or the current
// CLAUDE_CONFIG_DIR's) and add each as an unlabelled holder.
//
// The listing decrypts nothing; each login's credential is then read on its
// own, once per run's read of the holders. A listing that fails leaves the run
// unscanned (no adoption is planned) with a notice; a login that cannot be read
// is skipped with a notice. Neither is an error: the scan is an extra, and the
// rest of the report stands without it.
package doctor

import (
	"fmt"
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// scanKeychain appends every readable allowlisted Keychain login to in's
// holders, after the live login and the slots, and marks in scanned.
func scanKeychain(s *store.Store, in *inputs) {
	logins, err := s.KeychainLogins()
	if err != nil {
		in.notices = append(in.notices, fmt.Sprintf(
			"Could not list the Keychain (%v); no Keychain login was scanned or adopted.", err))
		return
	}
	in.scanned = true
	for _, l := range logins {
		creds, found, err := s.ReadKeychainLogin(l.Service)
		if err != nil || !found || strings.TrimSpace(creds) == "" {
			why := "it is empty"
			switch {
			case err != nil:
				why = err.Error()
			case !found:
				why = "it disappeared after the listing"
			}
			in.notices = append(in.notices, fmt.Sprintf(
				"Could not read the Keychain login %s (%s); it was skipped.", l.Service, why))
			continue
		}
		in.holders = append(in.holders, holder{
			kind:   kindOrphan,
			member: ownership.Member{Key: l.Service, Creds: creds},
			login:  l,
		})
	}
}
