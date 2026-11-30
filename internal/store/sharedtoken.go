// sharedtoken.go — the shared-token refresh guard (DESIGN A29): an INACTIVE
// slot whose stored credential the live login, or a slot under a different
// label, also holds. Derived from the credentials on every read, never
// persisted: it lasts exactly as long as the tokens are shared.
//
// Such a slot is never fetched or refreshed. Its usage collector sentinel
// (reporting's staticUsageSentinel) keeps the fetch, and the refresh inside the
// fetch, from running; its nil headroom keeps it out of the engine's candidates
// (autoswitch/tick.go), so the engine's pre-switch freshen never reaches it; and
// `cswap run` / `cswap env` bootstrap refuse it, pointing at `cswap doctor`
// (session/bootstrap.go): a session seeded from it would be a second holder of
// the refresh token, and its Claude Code would refresh it. A refresh would
// rotate the lineage another holder relies on: Claude Code's live login, or the
// token the other label holds, with no way to tell offline which label is
// right.
//
// The guard is NEVER put on the active row. The engine reads a sentinel on the
// current account as nil headroom and fails over ungated (autoswitch/tick.go),
// and the active row's credential is the live login, which only its owner
// (Claude Code) refreshes anyway.
package store

import (
	"strconv"

	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
)

// TokenHolder is one slot as SharedTokenSlots reads it: its key, its recorded
// label (the roster's email and organizationUuid) and the credential it holds.
// Live marks the active row, whose credential is the live login's (reporting
// reads the active row's credential from Claude Code's store, not its backup).
type TokenHolder struct {
	Num   string
	Email string
	Org   string
	Creds string
	Live  bool
}

// SharedTokenSlots returns the inactive slots whose credential is shared
// (DESIGN A29): another holder of its fingerprint is the live login or carries a
// different label (ownership.SharesToken). live is the live credential, which
// joins as a holder of its own only when no row is marked Live — an unmanaged or
// mislabelled live login still counts. The result never contains the active
// row. It is pure over already-read credentials, so the per-pass reporting
// collector pays no extra credential reads for it.
func SharedTokenSlots(rows []TokenHolder, live string) map[string]bool {
	members := make([]ownership.Member, 0, len(rows)+1)
	hasLive := false
	for _, r := range rows {
		members = append(members, ownership.Member{Key: r.Num, Live: r.Live, Email: r.Email, Org: r.Org, Creds: r.Creds})
		hasLive = hasLive || r.Live
	}
	if !hasLive && live != "" {
		members = append(members, ownership.Member{Live: true, Creds: live})
	}
	out := map[string]bool{}
	for i, shared := range ownership.SharesToken(members) {
		// Never the active row, and never the live holder itself.
		if shared && !members[i].Live {
			out[members[i].Key] = true
		}
	}
	return out
}

// HoldsSharedToken reports whether slot num is an inactive slot holding a shared
// token (SharedTokenSlots), reading the roster, the live login and every slot's
// stored credential afresh. It is what `cswap run` / `cswap env` bootstrap asks
// before it writes a session profile; reporting derives the same set from the
// credentials its collector has already read (reporting.BuildAccountsInfo).
//
// The rows mirror BuildAccountsInfo's: sequence order, the active slot found by
// the live login's (email, organizationUuid) and read as the live credential,
// every other slot read from its backup under the record's email ("unknown"
// when the record has none).
func (s *Store) HoldsSharedToken(num string) bool {
	// A plain read, not SequenceMigrated: bootstrap calls this under the
	// FileLock, and the org backfill would write the roster from there.
	data, _ := s.ReadSequence()
	if data == nil {
		return false
	}
	activeNum := ""
	if email, org, ok := s.GetCurrentAccount(); ok {
		activeNum = s.FindAccountSlot(data, email, org)
	}
	live, _, _ := s.Creds.ReadActive()
	rows := make([]TokenHolder, 0, len(data.Sequence))
	for _, n := range data.Sequence {
		key := strconv.Itoa(n)
		rec, _ := recordFor(data, key)
		email := "unknown"
		if v, present := rec["email"]; present {
			email, _ = v.(string)
		}
		creds := live
		if key != activeNum {
			creds, _ = s.ReadAccountCredentials(key, email)
		}
		rows = append(rows, TokenHolder{
			Num:   key,
			Email: email,
			Org:   strField(rec, "organizationUuid"),
			Creds: creds,
			Live:  key == activeNum,
		})
	}
	return SharedTokenSlots(rows, live)[num]
}
