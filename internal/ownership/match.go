// match.go — the identity predicates (DESIGN A29): Match, the three-valued
// comparison of a recorded label against a verified owner, and Adoptable, the
// stricter test a credential must pass before doctor writes it into a slot.
//
// Match exists because a wrong "mismatch" is expensive — doctor sets a slot
// aside on it — so a mismatch needs positive evidence, and every gap in the
// record (an unrecorded org, an add-token placeholder email, a blank uuid) reads
// as "no evidence", never as disagreement. Add-token slots always record org ""
// and a placeholder email (spec 01§6.2, 01§6.6); strict equality would set aside
// good slots.
package ownership

import (
	"regexp"
	"strings"
)

// Identity is one side of an ownership comparison: a recorded label (a roster
// record, or ~/.claude.json's oauthAccount) or a verified owner (a profile
// response). Empty fields are unrecorded.
type Identity struct {
	Email string
	Org   string
	UUID  string
}

// Verdict is Match's three-valued answer. The zero value is Inconclusive, so a
// Verdict nobody set can never be read as evidence either way.
type Verdict int

const (
	// Inconclusive: no positive evidence for or against the label.
	Inconclusive Verdict = iota
	// Matched: positive evidence the label names the owner (equal emails, or
	// equal account uuids under emails that do not disagree) and none against
	// it.
	Matched
	// Mismatched: positive evidence the label names someone else.
	Mismatched
)

// String renders a Verdict for reports and test failures.
func (v Verdict) String() string {
	switch v {
	case Matched:
		return "match"
	case Mismatched:
		return "mismatch"
	default:
		return "inconclusive"
	}
}

// Result is Match's verdict with the evidence behind it. For Mismatched, Notes
// names every disagreement found; otherwise it records what was missing or
// tolerated (for instance "org unrecorded").
type Result struct {
	Verdict Verdict
	Notes   []string
}

// Notes Match attaches to its Result, exported so callers and tests compare
// against one spelling.
const (
	NoteUUIDDiffers          = "account uuid differs"
	NoteEmailDiffers         = "email differs"
	NoteOrgDiffers           = "organization differs"
	NoteOrgUnrecorded        = "org unrecorded"
	NoteEmailUnrecorded      = "email unrecorded"
	NotePlaceholderEmail     = "placeholder email"
	NoteEmailChangedSameUUID = "email differs but account uuid matches"
)

// Match compares a recorded label against a verified owner (DESIGN A29).
//
// A mismatch needs positive evidence, any one of:
//   - both uuids present and different;
//   - both emails present, the label's not an add-token placeholder, and
//     different case-folded, with no uuid match to explain it;
//   - both orgs present and different.
//
// Otherwise the answer is Matched when the emails agree case-folded, or when the
// uuids agree and the emails do not disagree; and Inconclusive when neither
// holds — which is where a placeholder or missing email with no uuid lands, and
// where two real emails that differ under one uuid land. That last case is
// noted "email differs but account uuid matches" and is no mismatch, since an
// account whose email changed keeps its uuid; but it is no match either. A
// slot's uuid is not always its own: a blank one is backfilled from the token
// the slot holds (autoswitch's freshen), so a foreign token can lend the slot
// its owner's uuid, and the uuid must not outvote the email that says
// otherwise. One org empty is tolerated and noted "org unrecorded": add-token
// slots, and records that predate the org fields, carry "" against a real org.
func Match(label, owner Identity) Result {
	var mismatch, notes []string

	lu, ou := strings.TrimSpace(label.UUID), strings.TrimSpace(owner.UUID)
	uuidMatch := false
	if lu != "" && ou != "" {
		if lu == ou {
			uuidMatch = true
		} else {
			mismatch = append(mismatch, NoteUUIDDiffers)
		}
	}

	le, oe := foldEmail(label.Email), foldEmail(owner.Email)
	emailMatch, emailConflict := false, false
	switch {
	case le == "" || oe == "":
		notes = append(notes, NoteEmailUnrecorded)
	case IsPlaceholderEmail(le):
		notes = append(notes, NotePlaceholderEmail)
	case le == oe:
		emailMatch = true
	case uuidMatch:
		// Two real emails disagree under one uuid: no mismatch (a renamed
		// account keeps its uuid), but the uuid alone is no match either.
		emailConflict = true
		notes = append(notes, NoteEmailChangedSameUUID)
	default:
		mismatch = append(mismatch, NoteEmailDiffers)
	}

	lo, oo := strings.TrimSpace(label.Org), strings.TrimSpace(owner.Org)
	switch {
	case lo != "" && oo != "" && lo != oo:
		mismatch = append(mismatch, NoteOrgDiffers)
	case (lo == "") != (oo == ""):
		notes = append(notes, NoteOrgUnrecorded)
	}

	switch {
	case len(mismatch) > 0:
		return Result{Verdict: Mismatched, Notes: mismatch}
	case emailMatch || (uuidMatch && !emailConflict):
		return Result{Verdict: Matched, Notes: notes}
	default:
		return Result{Verdict: Inconclusive, Notes: notes}
	}
}

// Adoptable is the stricter predicate a verified owner must pass before doctor
// writes its credential into a slot (DESIGN A29, repair R2): the emails are
// present and equal case-folded, the orgs are equal exactly — "" equals only
// "" — and the uuids are equal whenever both are present. Unlike Match, an
// unrecorded org is not tolerated: adopting writes a credential, and the slot's
// label must name exactly the account that credential authenticates as.
func Adoptable(slot, owner Identity) bool {
	se, oe := foldEmail(slot.Email), foldEmail(owner.Email)
	if se == "" || se != oe || IsPlaceholderEmail(se) {
		return false
	}
	if strings.TrimSpace(slot.Org) != strings.TrimSpace(owner.Org) {
		return false
	}
	su, ou := strings.TrimSpace(slot.UUID), strings.TrimSpace(owner.UUID)
	return su == "" || ou == "" || su == ou
}

// placeholderEmail is the shape of add-token's default email,
// <label>-<slot>@token.local (spec 01§6.2, lifecycle.tokenPlaceholderEmail). It
// names a slot, not an account, so it is no evidence about the token's owner.
var placeholderEmail = regexp.MustCompile(`^(setup-token|api-key)-[0-9]+@token\.local$`)

// IsPlaceholderEmail reports whether email is an add-token placeholder.
func IsPlaceholderEmail(email string) bool {
	return placeholderEmail.MatchString(foldEmail(email))
}
