// setaside.go — the writer for the roster's setAside key, and the clear every
// credential-landing site runs.
//
// Implements DESIGN A29 ("State and surfaces", repair R3): MarkSetAside records
// that a slot's stored credential was verified to hold ANOTHER account's token,
// so every surface refuses the slot (store.SetAside).
//
// The one rule for lifting the key: a credential lands in the slot that is
// evidence of the slot's own login. Either it is a credential other than the
// one the verdict was reached on, landed explicitly — add, add --slot,
// add-token, import, doctor adopt — or the profile endpoint has just verified
// it as the slot label's own (ownership.Match says Matched): add with a
// ProfileOK owner check for exactly the bytes landing, doctor adopt, and a
// switch's own-rotated outgoing backup (switching.liftSetAsideIfOwn). So:
//
//   - add refuses (rejectSetAsideRelanding) to land the verdict's own
//     credential — same fingerprint — without that verification: an expired
//     access token or a profile outage fails the owner check open, and the
//     offline fingerprint is then the only evidence there is, and it says the
//     bytes are still the foreign ones;
//   - add --slot N that displaces the set-aside record in N (the live login
//     is labelled as another identity, or the same email under another org)
//     is refused the same way (rejectSetAsideDisplacement): the verdict would
//     go with the record, and the same foreign bytes would land under the
//     new label. The one exemption is a live login labelled as the verdict's
//     own owner: the verdict is itself a ProfileOK answer that these bytes
//     are that owner's, so the owner taking the slot with them is the repair;
//   - nothing else lifts it: not a refresh rotation (a new fingerprint of the
//     same foreign lineage), not a switch's unverified or same-lineage
//     outgoing backup, and not a relabel, which lands no credential and never
//     targets a set-aside slot.
//
// The verdict also answers rejectTokenHeldElsewhere's "which side is wrong"
// (setAsideNamesLabel): a set-aside slot holding exactly the live login's bytes,
// verified as the live label's own, is the mislabelled side, so it does not
// block saving that login into the label's own slot — the remedy doctor prints
// after relabelling onto a slot it set aside. The set-aside slot keeps its
// verdict and its bytes.
//
// The landings that build a fresh record (a new add or add-token, an add
// --slot, import's buildRecord) drop the key by construction; the two
// refresh-in-place landings keep the record they found, and call clearSetAside
// on it. add-token and import land a credential the user supplied by hand (a
// token, an archive), not the live login, so they keep the plain rule.
package lifecycle

import (
	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// MarkSetAside writes the setAside verdict onto slot num, under the roster lock
// it takes itself (the caller must NOT hold s.Lock; it is non-reentrant). confirm,
// when non-nil, runs inside that same lock scope before anything is written and
// aborts the write with its error — the hook doctor uses to re-check that the
// slot still holds the fingerprint it verified, so a credential that landed
// meanwhile is never marked. It must make no network call.
//
// The verdict's At is stamped from the store clock when empty. Marking a slot
// that is already set aside overwrites the earlier verdict (the newer
// verification wins). Nothing else in the record is touched.
func MarkSetAside(s *store.Store, num string, verdict store.SetAside, confirm func(data *store.SequenceData) error) error {
	return s.WithRosterLocked(func(data *store.SequenceData) error {
		rec, ok := recordAt(data, num)
		if !ok {
			return cerr.AccountNotFound("Account-%s does not exist", num)
		}
		if confirm != nil {
			if err := confirm(data); err != nil {
				return err
			}
		}
		if verdict.At == "" {
			verdict.At = timestamp(s)
		}
		rec.set(store.SetAsideKey, verdict)
		if err := putRecord(data, num, rec); err != nil {
			return err
		}
		data.LastUpdated = timestamp(s)
		if err := s.WriteSequence(data); err != nil {
			return err
		}
		if s.Log != nil {
			s.Log.Infof("Set aside account %s: holds %s token (%s via %s)", num, verdict.Holder(), verdict.Reason, verdict.Via)
		}
		return nil
	})
}

// rejectSetAsideRelanding refuses an add that would land, in the set-aside
// record rec (slot num), the very credential the verdict was reached on — the
// same oauth.CredentialFingerprint as the verdict's — unless verified says the
// profile endpoint has just named these bytes' owner as the slot's own. It
// returns nil for a record that is not set aside, a verdict that recorded no
// fingerprint, and any other credential.
func rejectSetAsideRelanding(rec *record, num, creds string, verified bool) error {
	if rec == nil || verified {
		return nil
	}
	a, ok := store.SetAsideFromRecord(rec.vals)
	if !ok || a.Fingerprint == "" {
		return nil
	}
	if fp := oauth.CredentialFingerprint(creds); fp == nil || *fp != a.Fingerprint {
		return nil
	}
	email := rec.str("email")
	return cerr.Validation("Account-%s (%s) is set aside because this same login was verified to hold %s token, "+
		"and it has not changed since. Nothing was saved. Log in to Claude Code as %s (/login), then re-run; "+
		"'cswap doctor' shows whose token each slot holds.",
		num, email, a.Holder(), email)
}

// rejectSetAsideDisplacement is rejectSetAsideRelanding for an add --slot num
// that displaces the set-aside record rec: the live label is another identity
// than rec's, so landing creds deletes rec and its verdict with it. It refuses
// when creds is the very credential the verdict was reached on, unless verified
// (the profile endpoint has just named these bytes the live label's own) or the
// live label (email, orgUUID) is the verdict's own owner (setAsideNamesLabel):
// that owner taking the slot with their own token is the repair. It returns nil
// for a record that is not set aside, a verdict that recorded no fingerprint,
// and any other credential.
func rejectSetAsideDisplacement(rec *record, num, creds, email, orgUUID string, verified bool) error {
	if rec == nil || verified {
		return nil
	}
	a, ok := store.SetAsideFromRecord(rec.vals)
	if !ok || a.Fingerprint == "" {
		return nil
	}
	if fp := oauth.CredentialFingerprint(creds); fp == nil || *fp != a.Fingerprint {
		return nil
	}
	if setAsideNamesLabel(a, creds, email, orgUUID) {
		return nil
	}
	return cerr.Validation("Account-%s (%s) is set aside because its credential was verified to hold %s token, "+
		"and the current login, labelled %s, carries that same credential. Overwriting the slot would file that "+
		"token under %s's name, so nothing was saved. Log in to Claude Code as %s (/login), then re-run; "+
		"'cswap doctor' shows whose token each slot holds.",
		num, rec.str("email"), a.Holder(), email, email, email)
}

// setAsideNamesLabel reports whether the set-aside verdict a was reached on
// exactly creds (its fingerprint) and named, as their owner, the label (email,
// orgUUID): ownership.Match calls it Matched. The verdict is a ProfileOK answer
// bound to these bytes, so it is positive evidence that creds is that label's
// own login.
func setAsideNamesLabel(a store.SetAside, creds, email, orgUUID string) bool {
	if a.Fingerprint == "" || a.OwnerEmail == "" {
		return false
	}
	if fp := oauth.CredentialFingerprint(creds); fp == nil || *fp != a.Fingerprint {
		return false
	}
	return ownership.Match(
		ownership.Identity{Email: email, Org: orgUUID},
		ownership.Identity{Email: a.OwnerEmail, Org: a.OwnerOrg},
	).Verdict == ownership.Matched
}

// clearSetAside drops the setAside key from a record a fresh credential has
// just landed in, reporting whether there was one to drop. The caller commits
// the record (putRecord + WriteSequence) as part of its own landing.
func clearSetAside(rec *record) bool {
	if rec == nil || !rec.has(store.SetAsideKey) {
		return false
	}
	rec.del(store.SetAsideKey)
	return true
}
