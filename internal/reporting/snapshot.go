// snapshot.go — the coherent one-pass AccountsSnapshot the TUI/menubar consume
// through tui.Facade (spec 09§6.1, DESIGN A11), plus the pure usage-fetch-stamp
// read the watch view diffs to flash refreshed rows.
//
// Implements spec 02§13 / models.py (accounts_snapshot, AccountSnapshot,
// AccountsSnapshot, usage_fetch_stamps): metadata, active detection, and usage
// entries all come from a single BuildAccountsInfo + CollectUsageEntries pass so
// a consumer never sees a list and usage table that disagree.
package reporting

import (
	"strconv"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/clock"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// AccountSnapshot is one managed account as seen by interactive UIs (spec
// models.py AccountSnapshot). Usage is the store-backed read model: display code
// reads Usage.LastGood/AgeS directly (may show old data, age-annotated), while
// Usage.Sentinel carries derived states that replace the bars entirely.
type AccountSnapshot struct {
	Number   string
	Email    string
	OrgName  string
	OrgUUID  string
	IsActive bool
	Kind     string // "oauth" | "api_key"
	// Switchable reports that the slot has both a stored credential and a stored
	// config backup, independent of the disabled flag (store.AccountIsSwitchable).
	Switchable bool
	Usage      usage.UsageEntry
	Alias      string
	Disabled   bool // held out of auto-rotation (still a valid explicit target)
	// SetAside reports the roster's setAside key (DESIGN A29): the slot's stored
	// credential was verified to hold another account's token, so it is refused
	// as a switch or run target and never fetched. Unlike Disabled it is NOT a
	// valid explicit target. SetAsideOwner is the verified owner's email ("" when
	// unrecorded); SetAsideMarker renders the two as the row marker.
	SetAside      bool
	SetAsideOwner string
	// RotationEligible is store.RotationEligible's rule — Switchable && !Disabled
	// && !SetAside, and false outright when the roster could not be read (see
	// rotationEligible). The snapshot carries every input so no consumer has to
	// re-derive or re-AND them (DESIGN A18); the inputs are not otherwise
	// recoverable from the conjunction. It is eligibility for AUTOMATIC selection only, and it does NOT
	// account for the auto-switch engine's transient quarantine (that lives in
	// autoswitch_state.json): it is necessary but not sufficient for "the engine
	// could pick this slot now". The per-reason skip warnings that distinguish
	// "(disabled)" from "no stored credentials/config" are produced in
	// switching/switch.go, which reads the store directly rather than this
	// snapshot.
	RotationEligible bool
	// AtLimit is set when the account's decision-grade usage sits at/over a rate
	// limit, folding in the per-model weekly windows configured via
	// autoswitch.model; LimitingWindows names the limiting windows in
	// RelevantWindows order (Go-side additive extension, DESIGN A15).
	AtLimit         bool
	LimitingWindows []string
	// LoginExpiresAt is the login's hard expiry (claudeAiOauth.
	// refreshTokenExpiresAt, DESIGN A30) read from the credential the row already
	// held — the live login for the active account, the backup otherwise — or nil
	// when unknown, and nil on an inactive set-aside row, whose backup holds
	// another account's token (AccountInfo.LoginExpiresAt). LoginExpiryMarker
	// renders it.
	LoginExpiresAt *time.Time
	// RateLimit is the row's rate-limit state (DESIGN A31): nil unless the
	// latest recorded fetch was a 429; BySessions on the active row, which
	// alone carries the auto-switch engine's estimate. The snapshot derives it
	// once so the TUI re-derives nothing (the A18 pattern).
	RateLimit *RateLimit
}

// RetryWait is the time left (seconds) in the server's Retry-After window of
// the row's latest recorded fetch at now (epoch s); ok is false outside it
// (DESIGN A31). It is Usage.RetryWait, the one rule the forced reserve also
// applies; the TUI's refresh keys and the card's retry clause read it.
func (a AccountSnapshot) RetryWait(now float64) (float64, bool) {
	return a.Usage.RetryWait(now)
}

// DisplayTag returns the org tag for display: the org name, or "personal".
func (a AccountSnapshot) DisplayTag() string { return displayTag(a.OrgName) }

// SetAsideMarker is the "(set aside: holds <owner>'s token)" row marker, the
// same words `cswap list` prints (store.SetAside.Marker), or "" when the slot is
// not set aside. The TUI card and menu notes render it through here so the two
// surfaces cannot word the state differently.
func (a AccountSnapshot) SetAsideMarker() string {
	if !a.SetAside {
		return ""
	}
	return store.SetAside{OwnerEmail: a.SetAsideOwner}.Marker()
}

// LoginExpiryMarker is the row's login hard-expiry marker (DESIGN A30): "login
// expires in 4d" inside the warnDays window, "login expired 2d ago" past the
// expiry plus slack, "" otherwise or when the expiry is unknown. The human list,
// the status line, the TUI card, and the dashboard menu notes all word the
// state through this one rule (loginExpiryMarker), so they cannot disagree; the
// caller supplies warnDays (LoginWarnDays, or a command's --warn-days).
func (a AccountSnapshot) LoginExpiryMarker(now time.Time, warnDays int) string {
	return loginExpiryMarker(a.LoginExpiresAt, now, warnDays)
}

// AccountsSnapshot is the coherent one-pass view of every managed account (spec
// models.py AccountsSnapshot). ActiveNumber is "" when there is no active
// managed account. The type name is fixed by the frozen tui.Facade interface
// (DESIGN A13), so the producing free function is Snapshot rather than a
// same-named function.
type AccountsSnapshot struct {
	ActiveNumber string
	Accounts     []AccountSnapshot
	TakenAt      float64
}

// Snapshot takes one coherent snapshot of every managed account (spec 02§13
// accounts_snapshot). fetch has CollectUsageEntries semantics: nil makes every
// stale account eligible; a set restricts which accounts may be fetched.
// *core.Switcher's frozen AccountsSnapshot method delegates here.
func Snapshot(s *store.Store, fetch map[string]bool) *AccountsSnapshot {
	infos := BuildAccountsInfo(s)
	return snapshotOf(s, infos, CollectUsageEntries(s, infos, fetch))
}

// SnapshotForced is Snapshot after fetching the accounts in force regardless of
// their poll plan, serve TTL or cswap's own backoff — the user asked for fresh
// numbers — while every other account is collected under fetch exactly as
// Snapshot would (so a store-only caller's empty set still fetches nothing
// else). Slots whose usage cannot be fetched (a dead token, no credentials)
// keep their sentinel, and a slot inside the server's Retry-After window of a
// 429 is not fetched (DESIGN A31): its row keeps the last reading and says
// when to retry.
func SnapshotForced(s *store.Store, fetch, force map[string]bool) *AccountsSnapshot {
	infos := BuildAccountsInfo(s)
	return snapshotOf(s, infos, collectUsageEntries(s, infos, fetch, force))
}

func snapshotOf(s *store.Store, infos []AccountInfo, entries map[string]usage.UsageEntry) *AccountsSnapshot {
	data, _ := s.ReadSequence()
	models := configuredModels(s)
	rlModels, burn := rateLimitInputs(s)

	var activeNumber string
	accounts := make([]AccountSnapshot, 0, len(infos))
	for _, info := range infos {
		num := strconv.Itoa(info.Number)
		if info.IsActive {
			activeNumber = num
		}
		atLimit, limiting := atLimitFor(entries[num].DecisionValue(), models)
		switchable := s.AccountIsSwitchable(num)
		disabled := recordDisabled(data, num)
		setAside, isSetAside := store.SetAsideFromData(data, num)
		accounts = append(accounts, AccountSnapshot{
			Number:           num,
			Email:            info.Email,
			OrgName:          info.OrgName,
			OrgUUID:          info.OrgUUID,
			IsActive:         info.IsActive,
			Kind:             s.AccountKindFor(num),
			Switchable:       switchable,
			Usage:            entries[num],
			Alias:            info.Alias,
			Disabled:         disabled,
			SetAside:         isSetAside,
			SetAsideOwner:    setAside.OwnerEmail,
			RotationEligible: rotationEligible(data, switchable, disabled, isSetAside),
			AtLimit:          atLimit,
			LimitingWindows:  limiting,
			LoginExpiresAt:   info.LoginExpiresAt(),
			RateLimit:        rateLimitOf(entries[num], info.IsActive, rlModels, burn),
		})
	}
	return &AccountsSnapshot{
		ActiveNumber: activeNumber,
		Accounts:     accounts,
		TakenAt:      clock.Seconds(s.Clk),
	}
}

// rotationEligible is store.RotationEligible's rule spelled out over values the
// one-pass snapshot already holds, so the field costs no second credential and
// config read per account (DESIGN A19 names this the one inlined derivation).
// Being a copy, it fails closed on the same input the owner does: data is the
// ONLY source for the disabled and set-aside halves, so a nil roster carries no
// disabled information at all — it is not "nothing is disabled" — and no slot is
// eligible. It carries the owner's set-aside clause too (DESIGN A29), so a slot
// holding another account's token never reaches the Auto panel's ranking. The two halves do not come from one read (switchable is answered by
// a per-account re-read inside store.AccountIsSwitchable, disabled from the one
// roster in hand), and rows are already in hand from BuildAccountsInfo's earlier
// read, so a nil roster here is reachable while the other half still answers
// yes. ANDing a fresh answer with a blind one would rank a slot the user
// deliberately held out of rotation.
func rotationEligible(data *store.SequenceData, switchable, disabled, setAside bool) bool {
	return data != nil && switchable && !disabled && !setAside
}

// UsageFetchStamps returns each managed slot's fetchedAt from the usage store — a
// pure file read, no fetching or credential access (spec 02§13
// usage_fetch_stamps). The TUI watch view diffs consecutive stamps to flash rows
// whose usage just refreshed. A slot with no stamp yields a nil pointer.
func UsageFetchStamps(s *store.Store) map[string]*float64 {
	data, _ := s.ReadSequence()
	if data == nil {
		return map[string]*float64{}
	}
	identities := make(map[string]usage.Identity, len(data.Accounts))
	for num, raw := range data.Accounts {
		rec := decodeRecord(raw)
		identities[num] = usage.Identity{Email: recStr(rec, "email"), OrgUUID: recStr(rec, "organizationUuid")}
	}
	out := make(map[string]*float64, len(identities))
	for num, entry := range s.Usage.Entries(identities) {
		out[num] = entry.FetchedAt
	}
	return out
}
