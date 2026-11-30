// refresh.go — `cswap doctor --refresh` (DESIGN A29, LEAD DECISIONS item 1):
// the one opt-in way doctor refreshes a token, so that a holder whose access
// token has expired can be verified at all.
//
// A refresh is not a read. The grant consumes the stored generation: whoever
// still holds the old refresh token holds a used one afterwards, and whether
// the server then revokes the whole lineage is unmeasured. So doctor refreshes
// only a holder that nothing else could be relying on, and keeps the result
// before it uses it:
//
//   - never the live credential (it is Claude Code's), and nothing at all
//     when the live credential could not be read (a macOS Keychain read
//     that failed): no fingerprint can then be shown not to be the live one;
//   - only a token whose fingerprint is unique: no other slot, the live login
//     or another scanned Keychain login holds it (a fingerprint group of one);
//   - for a slot backup, never the live login's own account — the roster's
//     active slot, or a slot labelled as ~/.claude.json's oauthAccount — and
//     only with no live `cswap run` session on the slot and the slot not set
//     aside. The live login's account is refused whether or not Claude Code is
//     running: its backup is the generation the live login had when it was
//     saved, and once Claude Code refreshes in place that generation is used
//     and the backup is a group of one, which no fingerprint rule can tell
//     from a login nobody holds. A running Claude Code on the live login (or a
//     probe that cannot rule one out) is named as the reason when there is one;
//   - only a holder that still holds the bytes read: each is re-read just
//     before its grant, and a changed one is not refreshed. A slot is re-read
//     under the roster lock, and the live-account rule is checked again there
//     against the roster and ~/.claude.json as they are then, so a switch onto
//     the slot since collect read it refuses the grant too;
//   - only an expired access token with a refresh token beside it;
//   - persist first: the rotated credential is written back where it came from
//     — the slot backup (WriteAccountCredentials, which keeps .prev), or the
//     same Keychain item, as Claude Code itself writes it on refresh — before
//     anything uses it. The write-back is compare-and-act against the bytes
//     refreshed; if it fails or the holder changed meanwhile, the rotated
//     credential is stashed as unclaimed, the report says so loudly, and that
//     holder is not processed further.
//
// A refresh token the server rejects (invalid_grant) is dead, and so is the
// holder: it reads unverified (token dead) for the rest of the run — a slot so
// judged is an adoption target, like one whose token got a 401 — and is never
// asked again. A slot's death is also recorded as the usage store's dead-token
// quarantine, exactly as the poller records it, so no later run or poll
// refreshes it either until a credential lands; doctor skips a slot already so
// quarantined. A Keychain login has no such record: its death is reported.
// The verdict is compare-and-act too: a rejection is about the bytes granted,
// so it marks the holder dead only while the holder still holds them — for a
// slot, checked and recorded inside one roster-lock scope, so a poller that
// refreshed the slot meanwhile (its write-back takes the same lock) is never
// answered with a quarantine of the generation it just saved.
//
// The holders are then read again, and the refreshed ones are verified like
// any unexpired token. Every refresh attempted is a "refreshed" repair. The
// refresh-grant's own account block is not used as evidence (decision 5).
package doctor

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/procdetect"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/switching"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// refreshExpired refreshes every eligible holder of in and returns one repair
// per attempt, and the fingerprints whose refresh token the server rejected
// (dead). No lock is held across a grant: the network call is made first, and
// the write-back takes its own scope.
func refreshExpired(ctx context.Context, s *store.Store, in *inputs) (out []Repair, dead map[string]bool) {
	out, dead = []Repair{}, map[string]bool{}
	// With the live login unread (inputs.liveUnreadable) it joins no
	// fingerprint group, so "a group of one" no longer means "not the live
	// login's": a slot holding the live generation would be granted, consuming
	// the refresh token Claude Code's Keychain item still holds. Nothing is
	// refreshed (Run says so).
	if s.OAuth == nil || in.liveUnreadable {
		return out, dead
	}
	members := make([]ownership.Member, len(in.holders))
	for i, h := range in.holders {
		members[i] = h.member
	}
	now := s.Clk.Now()
	ownAccount := liveAccountGuard(s, in)
	for _, g := range ownership.Groups(members) {
		if len(g.Indices) != 1 {
			continue
		}
		h := in.holders[g.Indices[0]]
		if h.kind == kindLive || !refreshable(h.member.Creds, now) {
			continue
		}
		if h.kind == kindSlot {
			if h.setAside != nil {
				continue
			}
			if why := ownAccount(h); why != "" {
				out = append(out, Repair{Kind: RepairRefreshed, Slot: h.num, Result: RepairRefused,
					Detail: fmt.Sprintf("Did not refresh %s: %s.", holderName(h), why)})
				continue
			}
			if pids := s.LiveSessionPidsFor(h.member.Key, h.backupEmail); len(pids) > 0 {
				out = append(out, Repair{Kind: RepairRefreshed, Slot: h.num, Result: RepairRefused,
					Detail: fmt.Sprintf("Did not refresh %s: a `cswap run` session is using it.", holderName(h))})
				continue
			}
			if quarantinedDead(s, h) {
				dead[g.Fingerprint] = true
				out = append(out, Repair{Kind: RepairRefreshed, Slot: h.num, Result: RepairRefused,
					Detail: fmt.Sprintf("Did not refresh %s: its refresh token was already rejected by the server, and a dead token is never retried. "+
						"Log in to Claude Code as %s and run `cswap add --slot %d`.", holderName(h), labelText(h.member.Email), h.num)})
				continue
			}
		}
		r, rejected := refreshOne(ctx, s, h)
		if rejected {
			dead[g.Fingerprint] = true
		}
		out = append(out, r)
	}
	return out, dead
}

// liveAccountGuard returns the check refreshExpired runs on every slot holder:
// the reason a slot is the live login's own account, and so never refreshed,
// or "" when it is not. The live login's account is the roster's active slot
// and every slot labelled exactly as the live label (store.FindAccountSlots).
// Its backup is the generation the live login held when it was saved; after
// Claude Code refreshes in place that generation is used, and granting it
// either fails (and a dead mark would quarantine the account in use) or forks
// the lineage Claude Code is on. Whether Claude Code is running is asked once,
// and only when some slot is the live login's account: it names the reason,
// and a probe that cannot rule one out counts as running.
func liveAccountGuard(s *store.Store, in *inputs) func(h holder) string {
	active := 0
	if in.data != nil && in.data.ActiveAccountNumber != nil {
		active = *in.data.ActiveAccountNumber
	}
	labelled := map[int]bool{}
	if in.label.Email != "" {
		for _, key := range s.FindAccountSlots(in.data, in.label.Email, in.label.Org) {
			if n, err := strconv.Atoi(key); err == nil {
				labelled[n] = true
			}
		}
	}
	probed, running := false, false
	return func(h holder) string {
		if h.kind != kindSlot || (h.num != active && !labelled[h.num]) {
			return ""
		}
		if !probed {
			probed, running = true, claudeRunning()
		}
		what := "it is the account the live login is labelled as"
		if h.num == active {
			what = "it is the active account"
		}
		if running {
			return what + ", and Claude Code is running on that login (or cswap could not tell whether it is). " +
				"Claude Code keeps the live login refreshed itself; this stored copy is an older generation of the " +
				"same login, and refreshing it would either fail or split the login in two"
		}
		return what + ". Its stored copy is the generation the live login had when it was saved, used once " +
			"Claude Code refreshes in place, and the live login is Claude Code's; `cswap add` saves the current one into it"
	}
}

// claudeRunning reports whether a Claude Code instance may be running on the
// live login's config directory. Like the relabel's probe it fails closed: a
// probe that cannot complete counts as running.
func claudeRunning() bool {
	sessions, ides, err := procdetect.GetRunningInstancesErr(procdetect.GetClaudeDir())
	return err != nil || len(sessions) > 0 || len(ides) > 0
}

// slotIdentity is the usage-store identity of a slot holder.
func slotIdentity(h holder) map[string]usage.Identity {
	return map[string]usage.Identity{h.member.Key: {Email: h.member.Email, OrgUUID: h.member.Org}}
}

// quarantinedDead reports whether the usage store already holds a slot's
// token dead (an invalid_grant seen by the poller or an earlier doctor).
func quarantinedDead(s *store.Store, h holder) bool {
	if s.Usage == nil {
		return false
	}
	return s.Usage.Entries(slotIdentity(h))[h.member.Key].TokenDead()
}

// markDead records a slot's rejected refresh token as the usage store's
// dead-token quarantine — the record the poller writes on invalid_grant — so
// nothing refreshes it again until a credential lands. A Keychain login has no
// usage row; its death is the repair's report alone.
func markDead(s *store.Store, h holder) error {
	if h.kind != kindSlot || s.Usage == nil {
		return nil
	}
	return s.Usage.Record(map[string]usage.FetchRecord{h.member.Key: {Error: oauth.ErrInvalidGrant}}, slotIdentity(h))
}

// refreshable reports whether creds is an OAuth credential with an expired
// access token and a refresh token to renew it with.
func refreshable(creds string, now time.Time) bool {
	data := oauth.ExtractOAuthData(creds)
	access, _ := data["accessToken"].(string)
	rt, _ := data["refreshToken"].(string)
	return access != "" && rt != "" && oauth.IsOAuthTokenExpired(data["expiresAt"], now)
}

// refreshOne refreshes one holder and writes the rotated credential back.
// rejected is whether the server refused its refresh token (invalid_grant)
// while the holder still held it: the holder is dead, and is marked so
// (markDeadIfHeld). The holder is re-read just before the grant, and a holder
// that changed since collect read it is not granted at all: whatever replaced
// the bytes (the poller's own refresh, a landing) is unverified by this run.
func refreshOne(ctx context.Context, s *store.Store, h holder) (r Repair, rejected bool) {
	r = Repair{Kind: RepairRefreshed, Slot: h.num, Service: h.login.Service}
	name := holderName(h)
	if err := stillHeld(s, h); err != nil {
		r.Result = RepairRefused
		switch {
		case errors.Is(err, errBecameLive):
			r.Detail = fmt.Sprintf("Did not refresh %s: %s (since it was read it has become the live login's account, "+
				"the active one or the one the live login is labelled as, and the live login is Claude Code's).",
				name, switching.StateChanged)
		case errors.Is(err, errStateChanged):
			r.Detail = fmt.Sprintf("Did not refresh %s: %s (it holds another credential than the one read a moment ago).",
				name, switching.StateChanged)
		default:
			r.Detail = fmt.Sprintf("Did not refresh %s: it could not be read again just before the grant (%v).", name, err)
		}
		return r, false
	}
	res := s.OAuth.Refresh(ctx, h.member.Creds)
	if res.Error == oauth.ErrInvalidGrant {
		r.Result = RepairFailed
		err := markDeadIfHeld(s, h)
		if errors.Is(err, errStateChanged) {
			r.Detail = fmt.Sprintf("Could not refresh %s's expired token: the server rejected the refresh token it held when it was read, "+
				"but it holds another credential now (refreshed or replaced while the grant was in flight), so it was not "+
				"recorded dead: %s.", name, switching.StateChanged)
			return r, false
		}
		r.Detail = fmt.Sprintf("Could not refresh %s's expired token: the server rejected its refresh token, so this login is dead "+
			"and needs a fresh one.", name)
		// Only a slot's death is recorded (markDead), so only a slot is never
		// asked again; a Keychain login's is this report alone.
		if h.kind == kindSlot {
			r.Detail += fmt.Sprintf(" It will not be retried. Log in to Claude Code as %s and run `cswap add --slot %d`.",
				labelText(h.member.Email), h.num)
		} else {
			r.Detail += " Nothing records a Keychain login as dead, so a later --refresh run will try it again."
		}
		if err != nil {
			r.Detail += fmt.Sprintf(" Recording it as dead failed (%v).", err)
		}
		return r, true
	}
	if res.Error != "" || res.Credentials == "" {
		r.Result = RepairFailed
		r.Detail = fmt.Sprintf("Could not refresh %s's expired token (%s); nothing was written.", name, res.Error)
		return r, false
	}
	if err := persistRefreshed(s, h, res.Credentials); err != nil {
		r.Result = RepairFailed
		kept := "and it could not be stashed either"
		if id, serr := s.Creds.WriteUnclaimed(res.Credentials, map[string]any{
			"reason":      "doctor-refresh-unsaved",
			"configSlot":  h.member.Key,
			"fingerprint": deref(fingerprintOf(res.Credentials)),
		}); serr == nil {
			kept = "it is stashed as unclaimed entry " + id
		}
		// A holder that changed while the grant was in flight holds whatever
		// replaced the bytes granted, which the write-back left alone; only a
		// write that failed leaves it holding the used generation.
		state := fmt.Sprintf("%s now holds a used generation and will need a fresh login", name)
		if errors.Is(err, errStateChanged) {
			state = fmt.Sprintf("%s holds another credential now (refreshed or replaced while the grant was in flight), "+
				"which was left untouched; re-run doctor to check it", name)
		}
		r.Detail = fmt.Sprintf("REFRESHED BUT NOT SAVED: refreshing %s consumed the generation it stored, and writing the new one back failed (%v). "+
			"%s; the rotated credential was not used, and %s.",
			name, err, state, kept)
		return r, false
	}
	r.Result = RepairApplied
	r.Detail = fmt.Sprintf("Refreshed %s's expired token and saved the rotated credential back to it before using it.", name)
	return r, false
}

// persistRefreshed writes a rotated credential back to the holder it came
// from, only while that holder still holds the bytes refreshed: a slot under
// the roster lock, a Keychain login by compare-and-set.
func persistRefreshed(s *store.Store, h holder, rotated string) error {
	if h.kind == kindOrphan {
		err := s.WriteKeychainLogin(h.login.Service, h.member.Creds, rotated)
		if errors.Is(err, store.ErrKeychainLoginChanged) {
			return errStateChanged
		}
		return err
	}
	return s.WithRosterLocked(func(data *store.SequenceData) error {
		if err := slotHolds(s, data, h); err != nil {
			return err
		}
		return s.WriteAccountCredentials(h.member.Key, h.backupEmail, rotated)
	})
}

// markDeadIfHeld is the act half of a rejected grant: it marks h dead only
// while h still holds the bytes that were granted, and returns errStateChanged
// when it does not. A slot is compared and marked inside one roster-lock scope
// (the usage store's lock is a separate file, taken inside it as adoption
// does), so a write-back that landed a newer generation before this scope is
// seen here. One that lands after the mark is not, and does not undo it: the
// poller's PersistBackupCredentials does not touch the usage store, so the
// mark stands until the poller's own usage fetch with the new generation
// succeeds (Record zeroes the strike) or a credential lands (ClearDeadToken:
// add, import, doctor's adoption). If that fetch fails, a live slot stays
// quarantined — an accepted residual window (DESIGN A29). A Keychain login is
// re-read; it has no mark to write.
func markDeadIfHeld(s *store.Store, h holder) error {
	if h.kind != kindSlot {
		return stillHeld(s, h)
	}
	return s.WithRosterLocked(func(data *store.SequenceData) error {
		if err := slotHolds(s, data, h); err != nil {
			return err
		}
		return markDead(s, h)
	})
}

// errBecameLive is the pre-grant refusal of a slot that has become the live
// login's account since collect read it (a switch onto it landed meanwhile).
// It is a state change: errors.Is(errBecameLive, errStateChanged).
var errBecameLive = fmt.Errorf("%w: the slot became the live login's account", errStateChanged)

// stillHeld re-reads a holder and returns errStateChanged when it no longer
// holds the bytes collect read: the pre-grant check, so no grant is made with
// a generation somebody has already replaced. A Keychain login is re-read with
// no lock held. A slot is re-read inside one roster-lock scope, the scope a
// switch holds while it moves the live login onto a slot, and there the
// live-account rule (liveAccountGuard) is checked again against the roster
// and the live label as they are now: a slot that has become the active one or
// the live label's since collect returns errBecameLive, so a switch landing
// between collect and the grant never has doctor spend the generation the live
// login was just given. No lock is held across the grant itself, so a switch
// that lands while it is in flight is not seen (DESIGN A29).
func stillHeld(s *store.Store, h holder) error {
	if h.kind == kindOrphan {
		now, found, err := s.ReadKeychainLogin(h.login.Service)
		if err != nil {
			return err
		}
		if !found || now != h.member.Creds {
			return errStateChanged
		}
		return nil
	}
	return s.WithRosterLocked(func(data *store.SequenceData) error {
		if err := slotHolds(s, data, h); err != nil {
			return err
		}
		if isLiveAccountNow(s, data, h) {
			return errBecameLive
		}
		return nil
	})
}

// isLiveAccountNow reports whether slot holder h is, in data and the live
// label read now, the live login's own account: the roster's active slot, or a
// slot labelled exactly as ~/.claude.json's oauthAccount. It is the grant-time
// half of liveAccountGuard, which judged the same from collect's read.
func isLiveAccountNow(s *store.Store, data *store.SequenceData, h holder) bool {
	if data.ActiveAccountNumber != nil && *data.ActiveAccountNumber == h.num {
		return true
	}
	label := readLiveLabel()
	if label.Email == "" {
		return false
	}
	for _, key := range s.FindAccountSlots(data, label.Email, label.Org) {
		if key == h.member.Key {
			return true
		}
	}
	return false
}

// slotHolds is the compare half for a slot holder, over roster data the
// caller read: the record still names the backup files read, and the backup
// still holds exactly the bytes read. Either changed is errStateChanged.
func slotHolds(s *store.Store, data *store.SequenceData, h holder) error {
	raw, ok := data.Accounts[h.member.Key]
	if !ok || backupEmail(decodeRecord(raw)) != h.backupEmail {
		return errStateChanged
	}
	if now, _ := s.ReadAccountCredentials(h.member.Key, h.backupEmail); now != h.member.Creds {
		return errStateChanged
	}
	return nil
}

// holderName names a holder in a repair detail: "Account-3 (a@x.com)" or "the
// Keychain login <service>".
func holderName(h holder) string {
	if h.kind == kindOrphan {
		return "the Keychain login " + h.login.Service
	}
	return describe(h)
}
