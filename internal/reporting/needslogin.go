// needslogin.go — the needs-login list: which managed accounts want a fresh
// login, and why (DESIGN A30). `cswap login` offers it as its menu and
// `cswap login --check` reports it, human or --json.
//
// The list is derived from one AccountsSnapshot taken with an empty fetch set
// (Snapshot(s, map[string]bool{})), so building it makes no network call and
// refreshes nothing: every reason is read from state the snapshot already
// carries — the derived usage sentinels and the login's hard expiry from the
// credential the row holds (the live login for the active row, the backup
// otherwise). API-key slots have no login and are never listed.
package reporting

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/jsonout"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
)

// Needs-login reason codes, in the order a row lists them. They are login's own
// codes for `cswap login --check`, not usageStatus values: login_expired and
// login_expiring have no usageStatus counterpart (an inactive expired login
// reads usageStatus relogin_required, DESIGN A30).
const (
	// NeedsLoginReloginRequired: the slot carries the re-login-needed sentinel
	// for a reason other than an expired login — its refresh token is dead.
	NeedsLoginReloginRequired = "relogin_required"
	// NeedsLoginExpired: the login is past its hard expiry plus
	// oauth.LoginExpirySlack. It subsumes relogin_required on the same row: the
	// expiry is the reason the token is dead.
	NeedsLoginExpired = "login_expired"
	// NeedsLoginNoCredentials: the slot has no usable stored credential.
	NeedsLoginNoCredentials = "no_credentials"
	// NeedsLoginSetAside: the slot's stored credential holds another account's
	// token (DESIGN A29).
	NeedsLoginSetAside = "set_aside"
	// NeedsLoginSharedToken: another login holds the slot's token too (DESIGN
	// A29).
	NeedsLoginSharedToken = "shared_token"
	// NeedsLoginExpiring: the login expires within the warn window. The only
	// reason that is not broken now.
	NeedsLoginExpiring = "login_expiring"
)

// NeedsLoginRow is one account on the needs-login list.
type NeedsLoginRow struct {
	// Account is the snapshot row the reasons were read from.
	Account AccountSnapshot
	// Reasons holds at least one NeedsLogin* code, in declaration order.
	Reasons []string
	// LoginExpiresAt is the login's hard expiry, or nil when unknown — and nil
	// on a set-aside row, whose stored credential is another account's token,
	// so its expiry says nothing about this account's login.
	LoginExpiresAt *time.Time
	// Note is the human wording of the reasons, joined with "; ": "re-login
	// needed (refresh token dead)", "login expired 2d ago", "login expires in
	// 3d" (the same words as the list marker), "no stored credentials", "set
	// aside: holds <owner>'s token", "shared token (another login holds this
	// token)".
	Note string
}

// Loginable reports whether `cswap login` will sign this account in. The active
// account is listed but refused: its credential is the live login, which
// cswap login never touches (renew it with /login in Claude Code, then cswap
// add).
func (r NeedsLoginRow) Loginable() bool { return !r.Account.IsActive }

// BrokenNow reports whether any reason is a present fault rather than the
// warn-window login_expiring.
func (r NeedsLoginRow) BrokenNow() bool {
	for _, reason := range r.Reasons {
		if reason != NeedsLoginExpiring {
			return true
		}
	}
	return false
}

// NeedsLogin derives the needs-login list from a snapshot at now, with warnDays
// the login-expiry warn window (LoginWarnDays or a --warn-days value; 0 turns
// login_expiring off). An account is listed when it has at least one reason:
//
//   - relogin_required: its usage carries the re-login-needed sentinel and its
//     login is not expired (an expired login reports login_expired instead);
//   - login_expired: its known hard expiry plus slack has passed — whether or
//     not a fresh session profile kept the sentinel off (the backup is still
//     expired, and a switch would install it);
//   - no_credentials, set_aside, shared_token: the matching usage sentinel;
//   - login_expiring: a known hard expiry inside the warn window, not yet past.
//
// API-key slots are never listed. A set-aside row reports no expiry reason and
// no expiry (its credential is another account's). Rows with a broken-now
// reason come first, in slot-number order; then login_expiring-only rows,
// soonest expiry first (ties in slot-number order). The active account is
// listed like any other; NeedsLoginRow.Loginable marks it as not loginable.
// A nil snapshot yields an empty list.
func NeedsLogin(snap *AccountsSnapshot, now time.Time, warnDays int) []NeedsLoginRow {
	if snap == nil {
		return []NeedsLoginRow{}
	}
	rows := make([]NeedsLoginRow, 0, len(snap.Accounts))
	for _, acc := range snap.Accounts {
		if row, ok := needsLoginRow(acc, now, warnDays); ok {
			rows = append(rows, row)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.BrokenNow() != b.BrokenNow() {
			return a.BrokenNow()
		}
		if !a.BrokenNow() && !a.LoginExpiresAt.Equal(*b.LoginExpiresAt) {
			return a.LoginExpiresAt.Before(*b.LoginExpiresAt)
		}
		return slotLess(a.Account.Number, b.Account.Number)
	})
	return rows
}

// needsLoginRow classifies one snapshot row; ok=false when it needs no login.
func needsLoginRow(acc AccountSnapshot, now time.Time, warnDays int) (NeedsLoginRow, bool) {
	if acc.Kind == "api_key" || acc.Usage.Sentinel == jsonout.UsageAPIKey {
		return NeedsLoginRow{}, false
	}
	setAside := acc.Usage.Sentinel == jsonout.UsageSetAside
	exp := acc.LoginExpiresAt
	if setAside {
		exp = nil
	}
	expired := exp != nil && oauth.LoginExpiredAt(*exp, now)
	// The window test is the marker's own rule, so a row is login_expiring
	// exactly when the list marker reads "login expires in …".
	marker := loginExpiryMarker(exp, now, warnDays)

	var reasons, notes []string
	add := func(reason, note string) {
		reasons = append(reasons, reason)
		notes = append(notes, note)
	}
	if acc.Usage.Sentinel == jsonout.UsageReloginRequired && !expired {
		add(NeedsLoginReloginRequired, "re-login needed (refresh token dead)")
	}
	if expired {
		add(NeedsLoginExpired, marker)
	}
	switch acc.Usage.Sentinel {
	case jsonout.UsageNoCredentials:
		add(NeedsLoginNoCredentials, "no stored credentials")
	case jsonout.UsageSetAside:
		add(NeedsLoginSetAside, strings.TrimSuffix(strings.TrimPrefix(acc.SetAsideMarker(), "("), ")"))
	case jsonout.UsageSharedToken:
		add(NeedsLoginSharedToken, "shared token (another login holds this token)")
	}
	if !expired && marker != "" {
		add(NeedsLoginExpiring, marker)
	}
	if len(reasons) == 0 {
		return NeedsLoginRow{}, false
	}
	return NeedsLoginRow{
		Account:        acc,
		Reasons:        reasons,
		LoginExpiresAt: exp,
		Note:           strings.Join(notes, "; "),
	}, true
}

// slotLess orders slot numbers numerically, falling back to string order for a
// number that does not parse (never produced by the store).
func slotLess(a, b string) bool {
	ai, aErr := strconv.Atoi(a)
	bi, bErr := strconv.Atoi(b)
	if aErr != nil || bErr != nil {
		return a < b
	}
	return ai < bi
}

// NeedsLoginPayload is the `cswap login --check --json` document (schemaVersion
// 1, additive): {schemaVersion, warnDays, needsLogin: [row…]}, rows in
// NeedsLogin order. needsLogin is an empty array, never null, when nothing
// needs a login.
func NeedsLoginPayload(rows []NeedsLoginRow, warnDays int) map[string]any {
	list := make([]any, 0, len(rows))
	for _, r := range rows {
		list = append(list, r.JSON())
	}
	return map[string]any{
		"schemaVersion": jsonout.SchemaVersion,
		"warnDays":      warnDays,
		"needsLogin":    list,
	}
}

// JSON is the row's --check --json object: number (int), email,
// organizationName, organizationUuid, active, reasons, plus alias only when
// set and loginExpiresAt only when known (jsonout.LoginExpiryFields — the same
// key and format as list --json).
func (r NeedsLoginRow) JSON() map[string]any {
	number, _ := strconv.Atoi(r.Account.Number)
	row := map[string]any{
		"number":           number,
		"email":            r.Account.Email,
		"organizationName": r.Account.OrgName,
		"organizationUuid": r.Account.OrgUUID,
		"active":           r.Account.IsActive,
		"reasons":          append([]string{}, r.Reasons...),
	}
	if r.Account.Alias != "" {
		row["alias"] = r.Account.Alias
	}
	for k, v := range jsonout.LoginExpiryFields(r.LoginExpiresAt) {
		row[k] = v
	}
	return row
}
