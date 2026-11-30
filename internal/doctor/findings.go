// findings.go — turning holders, groups and verdicts into the actionable
// findings (DESIGN A29): live-mislabelled and foreign-token from a profile
// answer, shared-token from the fingerprint alone. The Keychain scan's two
// kinds, orphan-login and ambiguous-adoption, come from the adoption plan
// (adopt.go). An orphaned Keychain login carries no label, so it takes no part
// in the findings here.
//
// A slot already set aside is listed in the report but takes no part in a
// finding: its verdict is recorded and every surface already refuses it, so
// counting it would fail every later run until the right login lands there.
package doctor

import (
	"fmt"
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
)

// findings builds the run's findings: the live login's first, then, group by
// group in fingerprint order, shared-token and foreign-token.
func findings(holders []holder, groups []ownership.Group, groupOf []int, verdicts []groupVerdict) []Finding {
	out := []Finding{}
	if f, ok := liveMislabelled(holders, groupOf[0], verdicts); ok {
		out = append(out, f)
	}
	for gi, g := range groups {
		v := verdicts[gi]
		var active []int // indices into holders: the live login and slots not set aside
		for _, idx := range g.Indices {
			if h := holders[idx]; h.kind != kindOrphan && h.setAside == nil {
				active = append(active, idx)
			}
		}
		if f, ok := sharedToken(holders, active, g.Fingerprint, v); ok {
			out = append(out, f)
		}
		if f, ok := foreignToken(holders, active, g.Fingerprint, v); ok {
			out = append(out, f)
		}
	}
	return out
}

// liveMislabelled reports a live login whose token the profile endpoint says
// belongs to someone other than its label names.
func liveMislabelled(holders []holder, gi int, verdicts []groupVerdict) (Finding, bool) {
	verdict, _, owner := judge(holders[0], gi, verdicts)
	if verdict != VerdictMismatch {
		return Finding{}, false
	}
	var ownerSlots []int
	for _, h := range holders[1:] {
		if h.kind != kindSlot || h.setAside != nil {
			continue
		}
		res := ownership.Match(
			ownership.Identity{Email: h.member.Email, Org: h.member.Org, UUID: h.member.UUID},
			ownership.Identity{Email: owner.Email, Org: owner.Org, UUID: owner.UUID},
		)
		if res.Verdict == ownership.Matched {
			ownerSlots = append(ownerSlots, h.num)
		}
	}
	label := holders[0].member.Email
	remedy := fmt.Sprintf(
		"Claude Code is logged in as %s, but its config labels the login %s. "+
			"Do not switch away or run `cswap add` until this is fixed: either would save %s's token under %s's name. "+
			"Log in to Claude Code again (/login) as the account you mean to use.",
		owner.Email, label, owner.Email, label)
	if len(ownerSlots) == 1 {
		remedy += fmt.Sprintf(" %s's own slot is Account-%d: `cswap doctor --fix` relabels the login as it, without touching the token.",
			owner.Email, ownerSlots[0])
	}
	return Finding{
		Kind:        KindLiveMislabelled,
		Slots:       nonNil(ownerSlots),
		Live:        true,
		Fingerprint: deref(fingerprintOf(holders[0].member.Creds)),
		Owner:       owner,
		Evidence:    Evidence{Via: "profile", Outcome: verdicts[gi].outcome},
		Remedy:      remedy,
	}, true
}

// sharedToken reports a fingerprint held under two or more labels. It needs no
// network: at least one of the labels is wrong whatever the token's owner is. A
// holder with no recorded email (an unlabelled live login) makes no claim and
// adds no label.
func sharedToken(holders []holder, active []int, fp string, v groupVerdict) (Finding, bool) {
	labels := map[ownership.Label]bool{}
	for _, idx := range active {
		if m := holders[idx].member; strings.TrimSpace(m.Email) != "" {
			labels[ownership.LabelOf(m)] = true
		}
	}
	if len(labels) < 2 {
		return Finding{}, false
	}
	f := Finding{
		Kind:        KindSharedToken,
		Slots:       []int{},
		Fingerprint: fp,
		Owner:       v.owner,
		Evidence:    Evidence{Via: "fingerprint", Outcome: v.outcome, RetryAfterS: v.retryAfterS},
	}
	var names []string
	for _, idx := range active {
		h := holders[idx]
		if h.member.Live {
			f.Live = true
		} else {
			f.Slots = append(f.Slots, h.num)
		}
		names = append(names, describe(h))
	}
	remedy := fmt.Sprintf("%s hold one token under different labels, so at least one label is wrong. "+
		"cswap does not fetch usage for or refresh the inactive holders while it is shared.", joinNames(names))
	switch {
	case v.owner != nil:
		remedy += fmt.Sprintf(" The token is %s's; see the other findings for the holders labelled otherwise.", v.owner.Email)
	case v.outcome == ReasonExpired:
		remedy += " Every holder's access token is expired and doctor does not refresh, so it could not ask whose token it is. " +
			"Log in to Claude Code as each account in turn and re-add it with `cswap add --slot N`."
	case v.outcome == ReasonNoOAuthToken:
		remedy += " It carries no OAuth access token, so doctor cannot ask whose it is. Re-add each account with `cswap add --slot N`."
	default:
		remedy += " The profile check did not answer (" + v.outcome + retryHint(v.retryAfterS) + "); re-run `cswap doctor` later."
	}
	f.Remedy = remedy
	return f, true
}

// foreignToken reports the slots in a verified group whose labels the profile
// answer contradicts: each holds another account's token.
func foreignToken(holders []holder, active []int, fp string, v groupVerdict) (Finding, bool) {
	if v.owner == nil {
		return Finding{}, false
	}
	var slots []int
	var names []string
	for _, idx := range active {
		h := holders[idx]
		if h.member.Live {
			continue // the live login's mismatch is live-mislabelled
		}
		res := ownership.Match(
			ownership.Identity{Email: h.member.Email, Org: h.member.Org, UUID: h.member.UUID},
			ownership.Identity{Email: v.owner.Email, Org: v.owner.Org, UUID: v.owner.UUID},
		)
		if res.Verdict == ownership.Mismatched {
			slots = append(slots, h.num)
			names = append(names, describe(h))
		}
	}
	if len(slots) == 0 {
		return Finding{}, false
	}
	verb, own, them := "holds", "its", "it"
	if len(slots) > 1 {
		verb, own, them = "hold", "their", "them"
	}
	return Finding{
		Kind:        KindForeignToken,
		Slots:       slots,
		Fingerprint: fp,
		Owner:       v.owner,
		Evidence:    Evidence{Via: "profile", Outcome: v.outcome},
		Remedy: fmt.Sprintf("%s %s %s's token, not %s own. Switching to it would log you in as %s. "+
			"`cswap doctor --fix` sets %s aside so nothing switches to %s meanwhile. "+
			"For each, log in to Claude Code as the account it is labelled, then run: cswap add --slot N.",
			joinNames(names), verb, v.owner.Email, own, v.owner.Email, them, them),
	}, true
}

// describe names a holder in a remedy: "Account-3 (a@x.com)" or "the live
// login (a@x.com)".
func describe(h holder) string {
	email := h.member.Email
	if email == "" {
		email = "unlabelled"
	}
	if h.member.Live {
		return "the live login (" + email + ")"
	}
	return fmt.Sprintf("Account-%d (%s)", h.num, email)
}

// joinNames joins names as English prose: "a", "a and b", "a, b and c".
func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	default:
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
}

// retryHint renders a server Retry-After for a remedy, "" when absent.
func retryHint(s *float64) string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf(", retry after %.0fs", *s)
}

// nonNil returns s, or an empty slice for nil, so it serialises as [].
func nonNil(s []int) []int {
	if s == nil {
		return []int{}
	}
	return s
}
