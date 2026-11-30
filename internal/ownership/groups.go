// Package ownership holds cswap's pure token-ownership detectors (DESIGN A29):
// the offline fingerprint grouping of the live login and every slot backup, and
// the identity predicates that compare a recorded label against a verified
// owner. Nothing here reads a file, takes a lock or makes a network call; the
// callers (the duplicate-credential warning in reporting, and cswap doctor)
// gather the inputs and act on the answers.
//
// Two facts shape the package. A credential's fingerprint
// (oauth.CredentialFingerprint, spec 04§1.5) is provable offline, so a token
// held in two places is a fact; but the label a slot carries is self-reported,
// so which holder is right is not. Grouping therefore never decides an owner —
// it only says which holders share a token and whether they disagree about who
// it belongs to. The owner comes from a profile verdict fed to Match.
package ownership

import (
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
)

// Member is one holder of a stored credential: the live login or a slot
// backup. Key names it for the caller (a slot key such as "3"; anything for the
// live login, which Live marks). Email and Org are the holder's recorded label
// — the roster record's email and organizationUuid for a slot, ~/.claude.json's
// oauthAccount for the live login. Creds is the raw stored credential; it is
// read here only to fingerprint it and is never copied into a Group's output
// beyond the Member itself.
type Member struct {
	Key   string
	Live  bool
	Email string
	Org   string
	UUID  string
	Creds string
}

// Label is a holder's recorded (email, organizationUuid) pair, with the email
// case-folded so two spellings of one address are one label.
type Label struct {
	Email string
	Org   string
}

// LabelOf returns m's recorded label.
func LabelOf(m Member) Label {
	return Label{Email: foldEmail(m.Email), Org: m.Org}
}

// Group is every Member whose credential carries one fingerprint. Members keep
// input order, and Indices holds each member's position in the slice handed to
// Groups (parallel to Members), so a caller can map a group back onto its own
// rows.
type Group struct {
	Fingerprint string
	Members     []Member
	Indices     []int
}

// Duplicate reports whether two or more holders carry this fingerprint — the
// existing "hold the same credential" warning, whatever their labels say
// (spec 02§13).
func (g Group) Duplicate() bool {
	return len(g.Members) >= 2
}

// Labels returns the group's distinct labels in first-appearance order.
func (g Group) Labels() []Label {
	var out []Label
	seen := map[Label]bool{}
	for _, m := range g.Members {
		l := LabelOf(m)
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

// Shared reports whether the group's holders disagree about who the token
// belongs to: two or more distinct (email, org) labels hold one fingerprint, so
// at least one label is wrong (DESIGN A29's shared-token finding). A group whose
// holders all carry the same label is a same-label duplicate — Duplicate, but
// not Shared — and stays the plain duplicate warning.
//
// Labels compare exactly on org: a slot whose org is unrecorded ("") and one
// whose org is set are distinct labels here even under one email. Grouping is
// conservative on purpose — a shared token is never refreshed — and the profile
// verdict (Match) is what later tells an unrecorded org from a wrong one.
func (g Group) Shared() bool {
	return len(g.Labels()) >= 2
}

// Groups partitions members by credential fingerprint. A member with no stored
// credential has no fingerprint and joins no group. Every fingerprint present
// yields a group, singletons included (a doctor verifies singletons too);
// groups appear in the order their fingerprint is first seen.
func Groups(members []Member) []Group {
	var out []Group
	at := map[string]int{}
	for i, m := range members {
		fp := oauth.CredentialFingerprint(m.Creds)
		if fp == nil {
			continue
		}
		gi, ok := at[*fp]
		if !ok {
			gi = len(out)
			at[*fp] = gi
			out = append(out, Group{Fingerprint: *fp})
		}
		out[gi].Members = append(out[gi].Members, m)
		out[gi].Indices = append(out[gi].Indices, i)
	}
	return out
}

// foldEmail is the email comparison key: surrounding space trimmed and case
// folded. An address's domain is case-insensitive and in practice so is its
// local part at the identity provider, so two spellings name one account.
func foldEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}
