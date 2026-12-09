// info.go — _build_accounts_info: the single place the active slot is detected
// and every slot's credentials are read (spec 02§13).
//
// Implements spec 02§13 (_build_accounts_info): the active account's credential
// comes from Claude Code's live store (with the OAuth-Keychain-unavailable flag
// captured for the static sentinel), every other slot reads its backup copy;
// the org-field backfill runs first via SequenceMigrated. Go-side, each row also
// carries its setAside verdict and the derived shared-token flag (DESIGN A29),
// and exposes its login's hard expiry from the credential it already holds
// (DESIGN A30).
package reporting

import (
	"strconv"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// BuildAccountsInfo builds the ordered per-account info rows (spec 02§13). Rows
// follow sequence order. The active slot is found by the composite (email,
// organizationUuid) identity of the live login; its credential and the
// OAuth-Keychain-unavailable flag come from the active store, every other slot's
// from its backup. Absence of a live login or a managed match leaves all rows
// inactive.
func BuildAccountsInfo(s *store.Store) []AccountInfo {
	data, _ := s.SequenceMigrated()
	if data == nil {
		return nil
	}

	var activeNum string
	if email, org, ok := s.GetCurrentAccount(); ok {
		activeNum = s.FindAccountSlot(data, email, org)
	}

	infos := make([]AccountInfo, 0, len(data.Sequence))
	for _, n := range data.Sequence {
		num := strconv.Itoa(n)
		rec, _ := recordFor(data, num)

		// account.get("email", "unknown"): absent → "unknown"; present (even
		// non-string/null) → the value coerced to a string ("").
		email := "unknown"
		if v, present := rec["email"]; present {
			email, _ = v.(string)
		}
		orgName := recStr(rec, "organizationName")
		orgUUID := recStr(rec, "organizationUuid")
		alias := recStr(rec, "alias")

		isActive := activeNum != "" && num == activeNum
		creds := ""
		keychainUnavailable := false
		if isActive {
			// active.value or "" — a genuine read error degrades to "" for
			// display, matching Python's _read_active_credentials contract.
			val, kcUnavail, _ := s.Creds.ReadActive()
			creds = val
			keychainUnavailable = kcUnavail
		} else {
			creds, _ = s.ReadAccountCredentials(num, email)
		}

		var setAside *store.SetAside
		if sa, ok := store.SetAsideFromData(data, num); ok {
			setAside = &sa
		}

		infos = append(infos, AccountInfo{
			Number:              n,
			Email:               email,
			OrgName:             orgName,
			OrgUUID:             orgUUID,
			IsActive:            isActive,
			Creds:               creds,
			Alias:               alias,
			KeychainUnavailable: keychainUnavailable,
			SetAside:            setAside,
		})
	}
	markSharedTokens(s, infos, activeNum)
	return infos
}

// LoginExpiresAt is the row's login hard expiry (claudeAiOauth.
// refreshTokenExpiresAt, DESIGN A30), or nil when unknown. It reads only the
// credential the row already carries — the live login for the active row, the
// slot's backup otherwise — so it costs no Keychain or file read. It is nil on
// an inactive set-aside row: that backup holds another account's token (DESIGN
// A29), so its expiry says nothing about this account. This one guard keeps
// list, list --json and the snapshot (TUI card, dashboard notes) agreeing with
// NeedsLogin, which reports no expiry for a set-aside row either. An active
// set-aside row's credential is the live login, so it keeps its expiry.
func (i AccountInfo) LoginExpiresAt() *time.Time {
	if i.SetAside != nil && !i.IsActive {
		return nil
	}
	exp, ok := oauth.RefreshTokenExpiresAt(i.Creds)
	if !ok {
		return nil
	}
	return &exp
}

// markSharedTokens sets SharedToken on every inactive row whose credential is
// shared (store.SharedTokenSlots, DESIGN A29), from the credentials the rows
// already carry: the active row's is the live login. Only when no row is active
// is the live credential read once more, so an unmanaged or mislabelled live
// login still counts as a holder.
func markSharedTokens(s *store.Store, infos []AccountInfo, activeNum string) {
	rows := make([]store.TokenHolder, 0, len(infos))
	for _, info := range infos {
		rows = append(rows, store.TokenHolder{
			Num:   strconv.Itoa(info.Number),
			Email: info.Email,
			Org:   info.OrgUUID,
			Creds: info.Creds,
			Live:  info.IsActive,
		})
	}
	live := ""
	if activeNum == "" {
		live, _, _ = s.Creds.ReadActive()
	}
	shared := store.SharedTokenSlots(rows, live)
	for i := range infos {
		infos[i].SharedToken = shared[strconv.Itoa(infos[i].Number)]
	}
}
