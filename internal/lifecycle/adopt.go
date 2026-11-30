// adopt.go — the credential landing cswap doctor's adoption makes (DESIGN A29,
// repair R2): writing a verified login into a slot that holds the wrong one.
//
// Adoption is a landing like add --slot, so it clears the slot's setAside
// verdict and its dead-token quarantine, and it drops the usage reading the
// slot's old credential produced (another account's quota, or a dead token's
// last answer). What makes it more than WriteAccountCredentials is the .prev
// generation: a backup write keeps exactly one previous generation and every
// changed write overwrites it (credstore/backup.go retainPreviousBackup), so
// the slot's current credential displacing an older, different .prev would
// lose that older one for good. AdoptCredential stashes such a .prev with
// WriteUnclaimed before anything is written, and writes nothing if the stash
// fails.
package lifecycle

import (
	"fmt"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// AdoptRequest is one adoption: the slot, the credential to land in it, and
// the hooks doctor supplies.
type AdoptRequest struct {
	Num   string
	Creds string
	// Confirm runs inside the roster lock before anything is written and
	// aborts the adoption with its error: doctor's re-check that the slot and
	// the source still hold the bytes it verified. It must make no network
	// call.
	Confirm func(data *store.SequenceData) error
	// StashContext is the manifest row recorded with a displaced .prev; the
	// displaced credential's fingerprint is added to it.
	StashContext map[string]any
}

// AdoptResult says what the adoption did besides the write. StashID is the
// unclaimed entry the displaced .prev went to ("" when none was displaced).
// PrevWarning is set when the slot's .prev does not read back as the credential
// the adoption displaced: a warning only, because the write has committed and a
// .enc.prev shadowing the Keychain copy wins the read (backup.go ReadPrev).
// UsageErr is a failure to clear the slot's usage row, also after the commit.
type AdoptResult struct {
	StashID     string
	PrevWarning string
	UsageErr    error
}

// AdoptCredential lands req.Creds in slot req.Num under the roster lock it
// takes itself (the caller must NOT hold s.Lock). In order: Confirm; stash a
// .prev that is neither the slot's current credential nor the one landing;
// WriteAccountCredentials; read the slot back and require the landed
// credential's fingerprint; clear the dead-token quarantine and the setAside
// verdict; commit the roster; drop the slot's usage reading. An error before
// the write leaves everything as it was.
func AdoptCredential(s *store.Store, req AdoptRequest) (AdoptResult, error) {
	var res AdoptResult
	want := oauth.CredentialFingerprint(req.Creds)
	if want == nil {
		return res, cerr.Validation("Account-%s: the credential to adopt is empty", req.Num)
	}
	err := s.WithRosterLocked(func(data *store.SequenceData) error {
		rec, ok := recordAt(data, req.Num)
		if !ok {
			return cerr.AccountNotFound("Account-%s does not exist", req.Num)
		}
		if req.Confirm != nil {
			if err := req.Confirm(data); err != nil {
				return err
			}
		}
		email := backupEmailOf(rec)
		current, _ := s.ReadAccountCredentials(req.Num, email)
		prev, _ := s.Creds.ReadPrev(req.Num, email)
		if prev != "" && prev != current && prev != req.Creds {
			ctx := map[string]any{}
			for k, v := range req.StashContext {
				ctx[k] = v
			}
			if fp := oauth.CredentialFingerprint(prev); fp != nil {
				ctx["fingerprint"] = *fp
			}
			id, err := s.Creds.WriteUnclaimed(prev, ctx)
			if err != nil {
				return fmt.Errorf("could not stash Account-%s's previous credential before overwriting it (%v); nothing was written", req.Num, err)
			}
			res.StashID = id
		}
		if err := s.WriteAccountCredentials(req.Num, email, req.Creds); err != nil {
			return err
		}
		got, _ := s.ReadAccountCredentials(req.Num, email)
		if fp := oauth.CredentialFingerprint(got); fp == nil || *fp != *want {
			return fmt.Errorf("Account-%s does not read back the adopted credential after the write", req.Num)
		}
		if current != "" && current != req.Creds {
			if p, _ := s.Creds.ReadPrev(req.Num, email); p != current {
				res.PrevWarning = fmt.Sprintf("Account-%s's previous generation does not read back as the credential it held before; a .enc.prev file may be shadowing it", req.Num)
			}
		}
		clearDeadToken(s, req.Num, email, rec.str("organizationUuid"))
		if clearSetAside(rec) {
			if err := putRecord(data, req.Num, rec); err != nil {
				return err
			}
		}
		data.LastUpdated = timestamp(s)
		if err := s.WriteSequence(data); err != nil {
			return err
		}
		res.UsageErr = s.Usage.DropReading([]string{req.Num})
		if s.Log != nil {
			s.Log.Infof("Adopted a verified login into account %s: %s", req.Num, email)
		}
		return nil
	})
	return res, err
}

// backupEmailOf is the email a slot's backup files are named by: the record's
// email, or "unknown" when the record has no email key.
func backupEmailOf(rec *record) string {
	if !rec.has("email") {
		return "unknown"
	}
	return rec.str("email")
}
