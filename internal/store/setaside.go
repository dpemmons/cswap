// setaside.go — the roster's setAside key: a slot whose stored credential was
// verified to hold ANOTHER account's token, and which no surface may therefore
// switch to, run, fetch or rotate onto until a fresh credential lands there.
//
// Implements DESIGN A29 (cswap doctor, "State and surfaces"): one optional
// record key, setAside {reason, ownerEmail, ownerOrg, fingerprint, at, via},
// written by lifecycle.MarkSetAside and lifted only by a credential landing
// that is evidence of the slot's own login (lifecycle/setaside.go has the
// rule): an explicit landing (add, add --slot, add-token, import, doctor adopt)
// of a credential other than the verdict's fingerprint, or one the profile
// endpoint has just verified as the slot's own (add, adopt, a switch's
// own-rotated outgoing backup) — never by a fingerprint change alone. Unknown
// record keys already survive every read/mutate/rewrite (sequence.go), so the
// key costs no schema change and no new file.
//
// The key is deliberately NOT a reuse of `disabled`. Disabled is the user's own
// choice and still a valid explicit target (01§8.4); a set-aside slot is refused
// everywhere, `switch N --force` included, because the credential in it would
// log the user in as the wrong account (and --force also skips the outgoing
// stash, perform.go). There is no override flag: the remedy is to land the right
// credential, which clears the key.
package store

import (
	"fmt"
	"strings"
)

// SetAsideKey is the roster record key carrying a slot's set-aside verdict.
const SetAsideKey = "setAside"

// SetAside is a slot's set-aside verdict as stored under SetAsideKey. Field
// order is the on-disk key order. The verdict itself is the key's presence (see
// SetAsideFromRecord). Every field is display material, except that add compares
// Fingerprint to refuse re-landing the verdict's own credential unverified.
type SetAside struct {
	// Reason is the machine token for why the slot was set aside (doctor
	// writes "foreign-token").
	Reason string `json:"reason"`
	// OwnerEmail / OwnerOrg are the verified owner of the token the slot holds
	// (the oauth profile's account email and organization uuid).
	OwnerEmail string `json:"ownerEmail"`
	OwnerOrg   string `json:"ownerOrg"`
	// Fingerprint is the oauth.CredentialFingerprint of the credential the
	// verdict was reached on — never the token itself.
	Fingerprint string `json:"fingerprint"`
	// At is the store timestamp the verdict was written; Via names the oracle
	// ("profile").
	At  string `json:"at"`
	Via string `json:"via"`
}

// Holder is the possessive the surfaces print for the token's owner: "<email>'s"
// or, when the owner was not recorded, "another account's".
func (a SetAside) Holder() string {
	if e := strings.TrimSpace(a.OwnerEmail); e != "" {
		return e + "'s"
	}
	return "another account's"
}

// Marker is the row marker `cswap list` and the TUI print after a set-aside
// slot's label (DESIGN A29): "(set aside: holds <owner>'s token)".
func (a SetAside) Marker() string {
	return "(set aside: holds " + a.Holder() + " token)"
}

// SetAsideFromRecord reads the set-aside verdict out of a decoded record. A JSON
// object is a verdict, its string fields read best-effort. Absent, null and
// false are not. Any other value — a hand-edited `true`, a string — fails
// CLOSED to "set aside" with no detail: the key exists only to refuse, and a
// refusal on a malformed key costs a re-add, where ignoring it could switch the
// user onto a credential that logs them in as somebody else.
func SetAsideFromRecord(rec map[string]any) (SetAside, bool) {
	v, present := rec[SetAsideKey]
	if !present || v == nil {
		return SetAside{}, false
	}
	switch t := v.(type) {
	case bool:
		return SetAside{}, t
	case map[string]any:
		return SetAside{
			Reason:      strOrEmpty(t["reason"]),
			OwnerEmail:  strOrEmpty(t["ownerEmail"]),
			OwnerOrg:    strOrEmpty(t["ownerOrg"]),
			Fingerprint: strOrEmpty(t["fingerprint"]),
			At:          strOrEmpty(t["at"]),
			Via:         strOrEmpty(t["via"]),
		}, true
	default:
		return SetAside{}, true
	}
}

// SetAsideFromData reports a slot's set-aside verdict from already-loaded
// roster data. A nil roster or an unknown slot is not set aside: the callers
// that must fail closed on a missing roster (RotationEligible) already do so on
// their own.
func SetAsideFromData(data *SequenceData, num string) (SetAside, bool) {
	rec, ok := recordFor(data, num)
	if !ok {
		return SetAside{}, false
	}
	return SetAsideFromRecord(rec)
}

// IsSetAside is SetAsideFromData's verdict alone, for the predicates that AND it
// into a rule (RotationEligible and its inlined copy in reporting/snapshot.go).
func IsSetAside(data *SequenceData, num string) bool {
	_, ok := SetAsideFromData(data, num)
	return ok
}

// AccountSetAside reports a slot's set-aside verdict from a fresh roster read.
func (s *Store) AccountSetAside(num string) (SetAside, bool) {
	data, _ := s.ReadSequence()
	return SetAsideFromData(data, num)
}

// SetAsideRefusalFrom is the one refusal message every explicit surface prints
// for a set-aside slot (switch N, switch N --force, run N, env N), or "" when the
// slot is not set aside. Each caller wraps it in its own error kind.
func SetAsideRefusalFrom(data *SequenceData, num string) string {
	a, ok := SetAsideFromData(data, num)
	if !ok {
		return ""
	}
	rec, _ := recordFor(data, num)
	email := strField(rec, "email")
	return fmt.Sprintf("Account-%s (%s) is set aside: its stored credential holds %s token, not its own. "+
		"It cannot be switched to or run until the right login lands there — log in to Claude Code as %s, then run: cswap add --slot %s",
		num, email, a.Holder(), email, num)
}

// SetAsideRefusal is SetAsideRefusalFrom over a fresh roster read. It is the
// method session.Accounts names (DESIGN A2 seam; *core.Switcher gets it by
// promotion), so `cswap run N` / `cswap env N` refuse in setupPreamble before
// bootstrap — which refreshes unconditionally — can touch the foreign token.
func (s *Store) SetAsideRefusal(num string) string {
	data, _ := s.ReadSequence()
	return SetAsideRefusalFrom(data, num)
}
