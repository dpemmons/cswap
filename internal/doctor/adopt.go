// adopt.go — repair R2, adoption (DESIGN A29, macOS, --keychain): giving a slot
// that holds the wrong token, or a dead one, the login that is verifiably its
// own.
//
// The Nov-27 incident left nine slots holding one account's token while each
// account's own login sat in the Keychain under the hashed service of a
// CLAUDE_CONFIG_DIR used once (`CLAUDE_CONFIG_DIR=<dir> cswap add` read the
// default login, not the dir's). Those per-directory logins are the repair:
// the scan (keychain.go) reads them, the grouping profiles each distinct
// fingerprint once, and the plan here matches them to slots under rules strict
// enough that a wrong adoption needs the profile endpoint to be wrong:
//
//   - The target is a slot judged this run to hold another account's token
//     (a ProfileOK mismatch) or a dead one (the endpoint answered 401, or under
//     --refresh the server rejected its refresh token: ReasonTokenDead).
//   - A source is a scanned login whose token nobody else holds (its
//     fingerprint group is itself alone) with a ProfileOK owner, or the
//     target's own previous generation (.prev) when that is held nowhere else
//     and profiles ok — the slot's credential from before a bad write.
//   - A source suits a target only on ownership.Adoptable: email equal, org
//     equal exactly ("" only to ""), uuid equal when both are present.
//   - A target adopts only when it has exactly one suitable source and that
//     source suits no other target. Anything else is an ambiguous-adoption
//     finding, and a mismatched target is set aside (R3) instead.
//
// The plan is computed in report mode too: an adoptable pair is an
// orphan-login finding whose remedy is `cswap doctor --fix --keychain`. The
// write itself is lifecycle.AdoptCredential (the .prev stash, the read-back,
// the setAside and dead-token clears, the usage drop), behind an in-lock
// re-check that the slot and the source still hold the verified bytes. The
// adopted Keychain item stays where it is unless --prune-keychain, which
// re-reads it and deletes it only while it still holds exactly the adopted
// bytes: a Claude Code still running in that directory may have rotated it,
// and cswap cannot see that process.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/lifecycle"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/switching"
)

// Source kinds.
const (
	sourceKeychain = "keychain"
	sourcePrev     = "prev"
)

// source is one credential a slot could adopt.
type source struct {
	kind   string
	holder int // the orphan's holder index, or the target's own for a .prev
	creds  string
	fp     string
	owner  *Owner
	slots  []int // holder indices of the targets it suits
}

// label names a source in a report: the Keychain service, or "Account-N's
// previous generation".
func (src *source) label(a *assessment) string {
	h := a.in.holders[src.holder]
	if src.kind == sourceKeychain {
		return "the Keychain login " + h.login.Service
	}
	return fmt.Sprintf("Account-%d's previous generation", h.num)
}

// service is the Keychain service a source came from, "" for a .prev.
func (src *source) service(a *assessment) string {
	if src.kind == sourceKeychain {
		return a.in.holders[src.holder].login.Service
	}
	return ""
}

// adoption is one planned landing: target (a holder index) takes src.
type adoption struct {
	target int
	src    *source
}

// ambiguity is a target with suitable sources but no unambiguous one.
type ambiguity struct {
	target int
	cands  []*source
}

// orphanState is one scanned login's place in the plan: its source, when it is
// one, or the verdict and reason that keep it from being one.
type orphanState struct {
	holder  int
	src     *source
	verdict string
	reason  string
}

// adoptionPlan is R2's plan for one assessment. It is empty unless the
// Keychain was scanned.
type adoptionPlan struct {
	targets   []int
	orphans   []orphanState
	adopt     []adoption
	ambiguous []ambiguity
}

// planAdoptions builds the plan: the targets, the sources (profiling a
// target's .prev when it is a candidate; cache carries verdicts by
// fingerprint), and the unambiguous pairs.
func planAdoptions(ctx context.Context, s *store.Store, a *assessment, cache map[string]groupVerdict) *adoptionPlan {
	p := &adoptionPlan{}
	if !a.in.scanned {
		return p
	}
	holders := a.in.holders
	for idx, h := range holders {
		if h.kind == kindSlot && isTarget(h, a.groupOf[idx], a.verdicts) {
			p.targets = append(p.targets, idx)
		}
	}

	var sources []*source
	for idx, h := range holders {
		if h.kind != kindOrphan {
			continue
		}
		st := orphanState{holder: idx}
		gi := a.groupOf[idx]
		switch {
		case gi < 0:
			st.verdict, st.reason = OrphanUnverified, ReasonNoCredential
		case len(a.groups[gi].Indices) > 1:
			st.verdict = OrphanHeld
		case a.verdicts[gi].owner == nil:
			st.verdict, st.reason = OrphanUnverified, a.verdicts[gi].outcome
		default:
			src := &source{kind: sourceKeychain, holder: idx, creds: h.member.Creds,
				fp: a.groups[gi].Fingerprint, owner: a.verdicts[gi].owner}
			for _, t := range p.targets {
				if adoptable(holders[t], src.owner) {
					src.slots = append(src.slots, t)
				}
			}
			st.src = src
			sources = append(sources, src)
		}
		p.orphans = append(p.orphans, st)
	}
	sources = append(sources, prevSources(ctx, s, a, p.targets, cache)...)

	cands := map[int][]*source{}
	for _, src := range sources {
		for _, t := range src.slots {
			cands[t] = append(cands[t], src)
		}
	}
	for _, t := range p.targets {
		c := cands[t]
		switch {
		case len(c) == 1 && len(c[0].slots) == 1:
			p.adopt = append(p.adopt, adoption{target: t, src: c[0]})
		case len(c) > 0:
			p.ambiguous = append(p.ambiguous, ambiguity{target: t, cands: c})
		}
	}
	return p
}

// prevSources reads each target's .prev and keeps the ones that are a source:
// a credential no holder and no other target's .prev carries, whose token
// profiles ok to the target's own label. Each distinct fingerprint is profiled
// once (cache).
func prevSources(ctx context.Context, s *store.Store, a *assessment, targets []int, cache map[string]groupVerdict) []*source {
	held := map[string]bool{}
	for _, g := range a.groups {
		held[g.Fingerprint] = true
	}
	var prevs []*source
	seen := map[string]int{}
	for _, t := range targets {
		h := a.in.holders[t]
		prev, _ := s.Creds.ReadPrev(h.member.Key, h.backupEmail)
		fp := fingerprintOf(prev)
		if fp == nil || held[*fp] {
			continue
		}
		seen[*fp]++
		prevs = append(prevs, &source{kind: sourcePrev, holder: t, creds: prev, fp: *fp})
	}
	var out []*source
	for _, src := range prevs {
		if seen[src.fp] > 1 {
			continue
		}
		v, ok := cache[src.fp]
		if !ok {
			v = verifyGroup(ctx, s, ownership.Group{
				Fingerprint: src.fp,
				Members:     []ownership.Member{{Key: "prev", Creds: src.creds}},
			})
			cache[src.fp] = v
		}
		if v.owner == nil {
			continue
		}
		src.owner = v.owner
		if adoptable(a.in.holders[src.holder], v.owner) {
			src.slots = []int{src.holder}
		}
		out = append(out, src)
	}
	return out
}

// isTarget reports whether a slot needs a login: its token was verified to be
// another account's, or the endpoint rejected it outright, or its refresh
// token was found dead this run.
func isTarget(h holder, gi int, verdicts []groupVerdict) bool {
	if gi < 0 {
		return false
	}
	verdict, _, _ := judge(h, gi, verdicts)
	outcome := verdicts[gi].outcome
	return verdict == VerdictMismatch || outcome == oauth.ProfileUnauthorized.String() || outcome == ReasonTokenDead
}

// adoptable is ownership.Adoptable between a slot's label and an owner.
func adoptable(h holder, owner *Owner) bool {
	return ownership.Adoptable(
		ownership.Identity{Email: h.member.Email, Org: h.member.Org, UUID: h.member.UUID},
		ownership.Identity{Email: owner.Email, Org: owner.Org, UUID: owner.UUID},
	)
}

// rows renders the scanned logins for the report.
func (p *adoptionPlan) rows(a *assessment) []Orphan {
	adopted := map[*source]bool{}
	for _, ad := range p.adopt {
		adopted[ad.src] = true
	}
	out := []Orphan{}
	for _, st := range p.orphans {
		h := a.in.holders[st.holder]
		row := Orphan{
			Service:        h.login.Service,
			Fingerprint:    deref(fingerprintOf(h.member.Creds)),
			Verdict:        st.verdict,
			Reason:         st.reason,
			CandidateSlots: []int{},
			Created:        h.login.Created,
			Modified:       h.login.Modified,
		}
		if src := st.src; src != nil {
			row.Owner = src.owner
			for _, t := range src.slots {
				row.CandidateSlots = append(row.CandidateSlots, a.in.holders[t].num)
			}
			switch {
			case adopted[src]:
				row.Verdict = OrphanAdoptable
			case len(src.slots) == 0:
				row.Verdict = OrphanNoTarget
			default:
				row.Verdict = OrphanAmbiguous
			}
		}
		out = append(out, row)
	}
	return out
}

// findings are the plan's findings: orphan-login for every adoptable pair, and
// ambiguous-adoption for every target with candidates but no unambiguous one —
// except a target already set aside, which every surface refuses already (its
// verdict is listed, and counting it would fail every later run).
func (p *adoptionPlan) findings(a *assessment) []Finding {
	out := []Finding{}
	for _, ad := range p.adopt {
		t := a.in.holders[ad.target]
		remedy := fmt.Sprintf("%s holds %s; %s is %s's own login and nothing else holds it. "+
			"`cswap doctor --fix --keychain` writes it into Account-%d (keeping what Account-%d holds now as its previous generation).",
			describe(t), targetState(a, ad.target), ad.src.label(a), ad.src.owner.Email, t.num, t.num)
		if a.in.liveUnreadable {
			// "Nothing else holds it" left the live login out: --fix refuses
			// the adoption (fix.go, liveUnreadableRefusal) until it is read.
			remedy = fmt.Sprintf("%s holds %s; %s is %s's own login and no account or other Keychain login holds it, "+
				"but Claude Code's Keychain item could not be read, so whether the live login holds it is unknown. "+
				"Re-run `cswap doctor --fix --keychain` when the Keychain is available.",
				describe(t), targetState(a, ad.target), ad.src.label(a), ad.src.owner.Email)
		}
		out = append(out, Finding{
			Kind:        KindOrphanLogin,
			Slots:       []int{t.num},
			Fingerprint: ad.src.fp,
			Owner:       ad.src.owner,
			Evidence:    Evidence{Via: "profile", Outcome: oauth.ProfileOK.String()},
			Remedy:      remedy,
		})
	}
	for _, amb := range p.ambiguous {
		t := a.in.holders[amb.target]
		if t.setAside != nil {
			continue
		}
		var names []string
		for _, c := range amb.cands {
			names = append(names, c.label(a))
		}
		sort.Strings(names)
		out = append(out, Finding{
			Kind:        KindAmbiguousAdoption,
			Slots:       []int{t.num},
			Fingerprint: deref(fingerprintOf(t.member.Creds)),
			// The evidence is about the target's own token, as the
			// fingerprint is: ok for a mismatch, unauthorized or token dead
			// for a rejected one (isTarget; a target always has a group).
			Evidence: Evidence{Via: "profile", Outcome: a.verdicts[a.groupOf[amb.target]].outcome},
			Remedy: fmt.Sprintf("%s holds %s, and %s could each be its login, or one of them suits another account too; "+
				"doctor adopts only an unambiguous match. `cswap doctor --fix` sets it aside meanwhile if it holds another account's token. "+
				"Log in to Claude Code as %s, then run: cswap add --slot %d.",
				describe(t), targetState(a, amb.target), joinNames(names), labelText(t.member.Email), t.num),
		})
	}
	return out
}

// targetState says what is wrong with a target's token, for a remedy.
func targetState(a *assessment, t int) string {
	h := a.in.holders[t]
	gi := a.groupOf[t]
	if verdict, _, owner := judge(h, gi, a.verdicts); verdict == VerdictMismatch {
		return ownerName(owner) + "'s token"
	}
	if gi >= 0 && a.verdicts[gi].outcome == ReasonTokenDead {
		return "a token whose refresh token the server rejected"
	}
	return "a token the profile endpoint rejects"
}

// adopt is R2 for one planned pair. Inside the roster lock AdoptCredential
// takes, the confirm hook re-reads the slot and the source and refuses when
// either no longer holds the bytes verified.
func adopt(s *store.Store, a *assessment, ad adoption) Repair {
	t := a.in.holders[ad.target]
	src := ad.src
	r := Repair{Kind: RepairAdopt, Slot: t.num, Service: src.service(a)}
	slotFP := deref(fingerprintOf(t.member.Creds))
	slotOK := slotUnchanged(s, t, slotFP)
	confirm := func(data *store.SequenceData) error {
		if err := slotOK(data); err != nil {
			return err
		}
		var now string
		switch src.kind {
		case sourceKeychain:
			v, found, err := s.ReadKeychainLogin(src.service(a))
			if err != nil || !found {
				return errStateChanged
			}
			now = v
		default:
			now, _ = s.Creds.ReadPrev(t.member.Key, t.backupEmail)
		}
		if now != src.creds {
			return errStateChanged
		}
		return nil
	}
	res, err := lifecycle.AdoptCredential(s, lifecycle.AdoptRequest{
		Num:     t.member.Key,
		Creds:   src.creds,
		Confirm: confirm,
		StashContext: map[string]any{
			"reason":     "doctor-adopt",
			"configSlot": t.member.Key,
			"email":      t.member.Email,
		},
	})
	switch {
	case errors.Is(err, errStateChanged), cerr.TypeName(err) == string(cerr.KindAccountNotFound):
		r.Result = RepairRefused
		r.Detail = fmt.Sprintf("Account-%d not adopted: %s (it or %s changed since it was verified).",
			t.num, switching.StateChanged, src.label(a))
		return r
	case err != nil:
		r.Result, r.Detail = RepairFailed, fmt.Sprintf("Adopting %s into Account-%d failed: %v.", src.label(a), t.num, err)
		return r
	}
	r.Result = RepairApplied
	var b strings.Builder
	fmt.Fprintf(&b, "Account-%d (%s) now holds %s, verified as %s's. What it held before (%s) is kept as its previous generation.",
		t.num, labelText(t.member.Email), src.label(a), src.owner.Email, targetState(a, ad.target))
	if res.StashID != "" {
		fmt.Fprintf(&b, " Its earlier previous generation was stashed as unclaimed entry %s.", res.StashID)
	}
	if t.setAside != nil {
		b.WriteString(" Its set-aside verdict is lifted.")
	}
	if res.PrevWarning != "" {
		b.WriteString(" Warning: " + res.PrevWarning + ".")
	}
	if res.UsageErr != nil {
		fmt.Fprintf(&b, " Its old usage reading could not be dropped (%v).", res.UsageErr)
	}
	if src.kind == sourceKeychain {
		b.WriteString(" The Keychain login is kept (--prune-keychain deletes it).")
	}
	r.Detail = b.String()
	return r
}

// prune deletes a Keychain login adopted this run, only while it still holds
// exactly the bytes adopted (store.DeleteKeychainLogin re-reads and compares
// immediately before the delete).
func prune(s *store.Store, a *assessment, ad adoption) Repair {
	t := a.in.holders[ad.target]
	svc := ad.src.service(a)
	r := Repair{Kind: RepairPruneKeychain, Slot: t.num, Service: svc}
	err := s.DeleteKeychainLogin(svc, ad.src.creds)
	switch {
	case errors.Is(err, store.ErrKeychainLoginChanged):
		r.Result = RepairRefused
		r.Detail = fmt.Sprintf("Kept the Keychain login %s: it changed after Account-%d adopted it "+
			"(a Claude Code still using that directory may have rotated it), so it is not a copy of what Account-%d holds.",
			svc, t.num, t.num)
	case err != nil:
		r.Result, r.Detail = RepairFailed, fmt.Sprintf("Deleting the Keychain login %s failed: %v.", svc, err)
	default:
		r.Result = RepairApplied
		r.Detail = fmt.Sprintf("Deleted the Keychain login %s; Account-%d holds the same credential.", svc, t.num)
	}
	return r
}
