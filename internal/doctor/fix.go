// fix.go — `cswap doctor --fix` (DESIGN A29, "Repairs"): act on what the run
// verified, and on nothing else.
//
// The repairs run in this order, after every profile call has been made:
//
//   - R1, relabel live. When the profile endpoint says the live token is not
//     its label's, switching.RelabelLive labels the login as the token's owner
//     — ~/.claude.json's oauthAccount from the owner's one slot, and the
//     roster's active slot — and never writes the credential.
//   - R2, adopt (macOS, --keychain; adopt.go). A slot verified to hold the
//     wrong token, or a dead one, takes the one login the scan found that is
//     unambiguously its own: an orphaned per-directory Keychain login, or the
//     slot's own previous generation.
//   - R3, set aside. Every other slot the endpoint says holds another
//     account's token gets the roster's setAside verdict
//     (lifecycle.MarkSetAside), so no surface switches to, runs or fetches it
//     until the right login lands. A slot whose adoption was ambiguous lands
//     here too, and so does the slot R1 just relabelled the live login onto
//     when its backup holds a foreign token: R1 runs first all the same (a
//     live login left mislabelled spreads on the next switch), and the verdict
//     on that slot is lifted by `cswap add --slot N` or by the first switch
//     away that verifies the live login as its own.
//   - --prune-keychain: each Keychain login adopted this run is deleted, if it
//     still holds exactly the bytes adopted.
//
// Then housekeeping drops the usage readings that were never the slot's own
// (usage.Store.DropReading): a set-aside slot's, and the reading recorded under
// the live login's old label, both of them the owner's quota. An adoption drops
// its slot's reading itself, inside its lock.
//
// The rules every repair keeps:
//   - Evidence is a ProfileOK verdict this run: only a mismatch acts, and an
//     adoption besides needs an unauthorized answer, a mismatch or (under
//     --refresh) a refresh token the server rejected for the slot, and a
//     ProfileOK for its source. An unverified holder (rate-limited,
//     transient, expired) and an inconclusive one are never repaired, and a
//     matching member never set aside.
//   - Each repair takes its own lock scope, and none is nested in another: the
//     store FileLock is non-reentrant, and re-entering it blocks forever. The
//     usage store's lock is a separate file.
//   - No network call is made inside a lock: the verdicts are all in hand
//     before the first repair starts.
//   - Inside its lock each repair re-reads the credential it acts on and
//     refuses with "state changed, re-run" when the fingerprint is not the one
//     verified — the login rotated, or a credential landed, since.
//   - Nothing is refreshed (refresh.go is --refresh's, before any of this) or
//     written to the live credential, and nothing is deleted but an adopted
//     Keychain login under --prune-keychain.
package doctor

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/lifecycle"
	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/switching"
)

// Repair kinds and results (DESIGN A29, Output: repairs[].kind / .result).
const (
	RepairRelabelLive   = "relabel-live"
	RepairSetAside      = "set-aside"
	RepairAdopt         = "adopt"
	RepairPruneKeychain = "prune-keychain"
	RepairRefreshed     = "refreshed"

	RepairApplied = "applied"
	RepairRefused = "refused"
	RepairFailed  = "failed"
)

// SetAsideVia is the oracle a doctor set-aside verdict names.
const SetAsideVia = "profile"

// errStateChanged aborts a set-aside whose slot no longer holds the credential
// that was verified.
var errStateChanged = errors.New(switching.StateChanged)

// repair runs R1, R2, R3, the prune and the housekeeping over a's verdicts and
// plan's adoptions, and returns every repair attempted plus any notice the
// housekeeping leaves.
func repair(s *store.Store, a *assessment, plan *adoptionPlan, opts Options) ([]Repair, []string) {
	out := []Repair{}
	var notices []string
	var drop []string

	relabelled := 0 // the slot R1 made the live login's, when it applied
	if r, prev, ok := relabelLive(s, a); ok {
		out = append(out, r)
		if r.Result == RepairApplied {
			relabelled = r.Slot
			if prev != "" && prev != strconv.Itoa(r.Slot) {
				drop = append(drop, prev)
			}
		}
	}

	adopted := map[int]bool{} // holder indices of slots that took a login
	var landed []adoption     // applied adoptions from the Keychain, for the prune
	for _, ad := range plan.adopt {
		if a.in.liveUnreadable {
			out = append(out, liveUnreadableRefusal(a, ad))
			continue
		}
		r := adopt(s, a, ad)
		out = append(out, r)
		if r.Result == RepairApplied {
			adopted[ad.target] = true
			if ad.src.kind == sourceKeychain {
				landed = append(landed, ad)
			}
		}
	}

	for idx, h := range a.in.holders {
		if h.kind != kindSlot || h.setAside != nil || adopted[idx] {
			continue
		}
		verdict, _, owner := judge(h, a.groupOf[idx], a.verdicts)
		if verdict != VerdictMismatch {
			continue
		}
		r := setAside(s, h, owner, h.num == relabelled)
		out = append(out, r)
		if r.Result == RepairApplied {
			drop = append(drop, h.member.Key)
		}
	}

	if opts.PruneKeychain && opts.Keychain {
		for _, ad := range landed {
			out = append(out, prune(s, a, ad))
		}
	}

	if err := s.Usage.DropReading(drop); err != nil {
		notices = append(notices, fmt.Sprintf(
			"Could not drop the usage readings of Account-%s (%v); they show another account's quota until the next successful fetch.",
			strings.Join(drop, ", Account-"), err))
	}
	return out, notices
}

// relabelLive is R1: it relabels a live login the profile endpoint says holds
// another account's token. ok is false when there is nothing to relabel. prev
// is the slot the old label named, whose reading is the owner's quota.
func relabelLive(s *store.Store, a *assessment) (r Repair, prev string, ok bool) {
	live := a.in.holders[0]
	verdict, _, owner := judge(live, a.groupOf[0], a.verdicts)
	if verdict != VerdictMismatch {
		return Repair{}, "", false
	}
	r = Repair{Kind: RepairRelabelLive}
	res, err := switching.RelabelLive(s, switching.RelabelRequest{
		Owner:           ownership.Identity{Email: owner.Email, Org: owner.Org, UUID: owner.UUID},
		LiveFingerprint: deref(fingerprintOf(live.member.Creds)),
	})
	var refusal *switching.RelabelRefusal
	switch {
	case errors.As(err, &refusal):
		r.Result, r.Detail = RepairRefused, "Not relabelled: "+refusal.Reason+"."
		return r, "", true
	case err != nil:
		r.Result, r.Detail = RepairFailed, "Relabel failed: "+err.Error()+"."
		return r, "", true
	}
	r.Slot, _ = strconv.Atoi(res.Slot)
	r.Result = RepairApplied
	r.Detail = fmt.Sprintf("Relabelled the live login from %s to Account-%s (%s); its token was not touched.",
		labelText(live.member.Email), res.Slot, owner.Email)
	if res.ClaudeRunning {
		r.Detail += " Claude Code is running and keeps its own copy of the label, which it may write back: " +
			"re-run doctor after restart."
	}
	return r, res.PreviousSlot, true
}

// setAside is R3 for one slot verified to hold owner's token. Inside the roster
// lock MarkSetAside takes, the confirm hook re-reads the slot and refuses when
// its label or its credential's fingerprint is no longer the one verified.
//
// relabelled is whether R1 has just made this slot the live login's: the live
// token was verified as the slot's own, but its backup still holds the foreign
// token, so it is set aside all the same (`cswap run N` would start the
// foreign login). The detail then says the remedy is already in hand — the
// user is logged in as the slot's account — and that the first switch away
// that verifies the login lifts it too (switching.liftSetAsideIfOwn). The add
// works even when the mislabelled login had spread into the old label's slot:
// that slot holds the live login's bytes, so R3 sets it aside too, with a
// verdict naming this login as the slot's owner's, and add's token-clash check
// skips a set-aside slot whose verdict says exactly that
// (lifecycle.rejectTokenHeldElsewhere).
func setAside(s *store.Store, h holder, owner *Owner, relabelled bool) Repair {
	r := Repair{Kind: RepairSetAside, Slot: h.num}
	fp := deref(fingerprintOf(h.member.Creds))
	verdict := store.SetAside{
		Reason:      KindForeignToken,
		OwnerEmail:  owner.Email,
		OwnerOrg:    owner.Org,
		Fingerprint: fp,
		Via:         SetAsideVia,
	}
	err := lifecycle.MarkSetAside(s, h.member.Key, verdict, slotUnchanged(s, h, fp))
	switch {
	case errors.Is(err, errStateChanged), cerr.TypeName(err) == string(cerr.KindAccountNotFound):
		r.Result = RepairRefused
		r.Detail = fmt.Sprintf("Account-%d not set aside: %s (its credential or label changed since it was verified).", h.num, switching.StateChanged)
	case err != nil:
		r.Result, r.Detail = RepairFailed, fmt.Sprintf("Setting Account-%d aside failed: %v.", h.num, err)
	case relabelled:
		r.Result = RepairApplied
		r.Detail = fmt.Sprintf("Set Account-%d (%s) aside: its stored copy holds %s's token. The live login was just relabelled "+
			"to it and is %s's own, so save it there now with: cswap add --slot %d. A switch away that can verify the "+
			"login saves it and lifts this too; until then it will not be switched to, run or fetched.",
			h.num, labelText(h.member.Email), owner.Email, labelText(h.member.Email), h.num)
	default:
		r.Result = RepairApplied
		r.Detail = fmt.Sprintf("Set Account-%d (%s) aside: it holds %s's token. It will not be switched to, run or fetched until "+
			"you log in to Claude Code as %s and run: cswap add --slot %d.",
			h.num, labelText(h.member.Email), owner.Email, labelText(h.member.Email), h.num)
	}
	return r
}

// slotUnchanged is the in-lock re-check a slot repair runs before writing: the
// record still carries the email verified, and the slot's credential still has
// fingerprint fp. Either changed is errStateChanged. (The org is not compared:
// the locked read backfills a missing org, so it can differ from the unlocked
// read without anything having landed.)
func slotUnchanged(s *store.Store, h holder, fp string) func(*store.SequenceData) error {
	return func(data *store.SequenceData) error {
		rec := decodeRecord(data.Accounts[h.member.Key])
		if str(rec["email"]) != h.member.Email {
			return errStateChanged
		}
		creds, _ := s.ReadAccountCredentials(h.member.Key, backupEmail(rec))
		if now := fingerprintOf(creds); now == nil || *now != fp {
			return errStateChanged
		}
		return nil
	}
}

// liveUnreadableRefusal is the refused R2 for a planned adoption when the live
// login could not be read (inputs.liveUnreadable): "nothing else holds this
// token" was established without the live login, which may hold it, and an
// adoption would then make the slot a second holder of Claude Code's lineage.
// A target holding another account's token is set aside by R3 meanwhile; a
// later run with the Keychain readable adopts it (an adoption lifts the
// verdict).
func liveUnreadableRefusal(a *assessment, ad adoption) Repair {
	t := a.in.holders[ad.target]
	return Repair{Kind: RepairAdopt, Slot: t.num, Service: ad.src.service(a), Result: RepairRefused,
		Detail: fmt.Sprintf("Account-%d not adopted: Claude Code's Keychain item could not be read, so it is unknown "+
			"whether the live login holds %s too. Re-run when the Keychain is available.", t.num, ad.src.label(a))}
}

// anyApplied reports whether any repair changed something.
func anyApplied(repairs []Repair) bool {
	for _, r := range repairs {
		if r.Result == RepairApplied {
			return true
		}
	}
	return false
}

// labelText is an email for a repair detail, "an unlabelled login" when empty.
func labelText(email string) string {
	if strings.TrimSpace(email) == "" {
		return "an unlabelled login"
	}
	return email
}
