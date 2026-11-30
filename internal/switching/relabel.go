// relabel.go — RelabelLive, doctor's repair R1 (DESIGN A29, "Repairs"): give
// the live login the label of the account whose token it verifiably holds,
// without touching the token.
//
// The 2026-11-29 incident left Claude Code logged in with one account's token
// under another account's label in ~/.claude.json. A switch cannot repair that:
// it writes the target's stored credential over the live one (WriteActive), and
// on the normal path it first saves the live token into the outgoing slot —
// under the wrong label, which is how the incident spread. The live credential
// is right; only the label is wrong. So the relabel rewrites exactly what names
// the login — ~/.claude.json's oauthAccount, spliced from the owner slot's saved
// config, and the roster's activeAccountNumber — and never the credential.
//
// Under the switch lock stack (withTripleLock, spec 03§7.4) it re-reads the live
// credential and confirms the fingerprint doctor verified, so a login that
// rotated or changed hands since is never relabelled on a stale verdict;
// snapshots the config text; writes; re-reads the config to verify; and restores
// the snapshot on any failure. Nothing inside the lock touches the network, and
// nothing inside calls back into s.Lock (non-reentrant: a nested acquire blocks
// forever on its in-process mutex).
package switching

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/procdetect"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// RelabelRequest is what doctor verified: the owner of the live token, from a
// ProfileOK answer, and the live credential's fingerprint at the time it asked.
type RelabelRequest struct {
	Owner ownership.Identity
	// LiveFingerprint is the oauth.CredentialFingerprint of the live
	// credential the profile answer was had for.
	LiveFingerprint string
}

// RelabelResult describes an applied relabel.
type RelabelResult struct {
	// Slot is the owner's slot, which the live login is now labelled as.
	Slot string
	// PreviousSlot is the slot the live label named before (the first match),
	// or "" when the login was unmanaged. Every usage reading recorded under it
	// while the label was wrong is the owner's quota.
	PreviousSlot string
	// ClaudeRunning reports a running Claude Code (or a probe that could not
	// rule one out). The relabel still applies, but a running Claude Code holds
	// its own copy of oauthAccount and may write it back.
	ClaudeRunning bool
}

// RelabelRefusal is a relabel that was not attempted: Reason says why, and
// nothing was changed. Any other error from RelabelLive is a failure.
type RelabelRefusal struct {
	Reason string
}

func (r *RelabelRefusal) Error() string { return r.Reason }

// StateChanged is the refusal reason when a fingerprint doctor verified no
// longer matches what is stored (DESIGN A29: "state changed, re-run").
const StateChanged = "state changed, re-run"

// RelabelLive relabels the live login as the account that owns its token. It
// refuses — a *RelabelRefusal, nothing written — when:
//   - the live credential's fingerprint is not the one verified (StateChanged);
//   - not exactly one slot that is not set aside is labelled as the owner;
//   - ~/.claude.json is missing or does not parse (a rewrite would lose every
//     other key in it);
//   - the owner slot's saved config is missing, has no oauthAccount, or names
//     an email other than the owner's.
//
// It never writes the live credential. The caller must not hold s.Lock.
func RelabelLive(s *store.Store, req RelabelRequest) (RelabelResult, error) {
	// A read-only, local probe, before the lock like every pre-lock step.
	res := RelabelResult{ClaudeRunning: claudeRunning()}

	err := withTripleLock(s, func() error {
		live, ok := readActive(s)
		if !ok {
			return fmt.Errorf("failed to read the live credential")
		}
		if fp := oauth.CredentialFingerprint(live); fp == nil || *fp != req.LiveFingerprint {
			return &RelabelRefusal{Reason: StateChanged + ": the live login's token changed since it was verified"}
		}

		data, err := s.ReadSequence()
		if err != nil {
			return err
		}
		slots := ownerSlots(data, req.Owner)
		if len(slots) != 1 {
			return &RelabelRefusal{Reason: ownerSlotsReason(req.Owner.Email, slots)}
		}
		slot := slots[0]
		rec, _ := accountRec(data, slot)
		slotEmail := recStr(rec, "email")

		text, exists, err := readConfigText()
		if err != nil {
			return configReadError(err)
		}
		if !exists {
			return &RelabelRefusal{Reason: claudeConfigPath() + " does not exist; nothing to relabel"}
		}
		cfg, parsed := parseConfigObject(text)
		if !parsed {
			return &RelabelRefusal{Reason: claudeConfigPath() + " does not parse as a JSON object; rewriting it would lose its other settings"}
		}

		saved, _ := s.ReadAccountConfig(slot, slotEmail)
		savedCfg, _ := parseConfigObject(saved)
		oauthSec, ok := oauthSection(savedCfg)
		if !ok {
			return &RelabelRefusal{Reason: fmt.Sprintf("Account-%s has no saved oauthAccount to relabel the live login with; re-add it with: cswap add --slot %s", slot, slot)}
		}
		if got := recStr(oauthSec, "emailAddress"); !sameEmail(got, req.Owner.Email) {
			return &RelabelRefusal{Reason: fmt.Sprintf("Account-%s's saved config names %s, not the token's owner %s", slot, got, req.Owner.Email)}
		}

		res.Slot = slot
		res.PreviousSlot = previousSlot(s, data, cfg)

		// The writes. The config first: it is the label, and its snapshot is
		// the rollback; the roster's active slot follows it.
		cfg["oauthAccount"] = oauthSec
		if werr := writeConfigJSON(cfg); werr != nil {
			return restoreConfig(s, text, fmt.Errorf("writing %s: %w", claudeConfigPath(), werr))
		}
		back, _ := parseConfigObject(readConfigTextOrEmpty())
		backSec, _ := oauthSection(back)
		if !sameEmail(recStr(backSec, "emailAddress"), req.Owner.Email) {
			return restoreConfig(s, text, fmt.Errorf("%s did not read back with the new label", claudeConfigPath()))
		}
		n, _ := strconv.Atoi(slot)
		data.ActiveAccountNumber = &n
		data.LastUpdated = storeTimestamp(s)
		if werr := s.WriteSequence(data); werr != nil {
			return restoreConfig(s, text, fmt.Errorf("recording Account-%s as active: %w", slot, werr))
		}
		if s.Log != nil {
			s.Log.Infof("Relabelled the live login as account %s (%s); its credential was not touched", slot, slotEmail)
		}
		return nil
	})
	if err != nil {
		return RelabelResult{}, err
	}
	return res, nil
}

// ownerSlots returns, in ascending order, the slots that are not set aside and
// whose label ownership.Match says names owner.
func ownerSlots(data *store.SequenceData, owner ownership.Identity) []string {
	if data == nil {
		return nil
	}
	var nums []int
	for key, raw := range data.Accounts {
		n, err := strconv.Atoi(key)
		if err != nil || store.IsSetAside(data, key) {
			continue
		}
		rec := decodeRec(raw)
		label := ownership.Identity{
			Email: recStr(rec, "email"),
			Org:   recStr(rec, "organizationUuid"),
			UUID:  strings.TrimSpace(recStr(rec, "uuid")),
		}
		if ownership.Match(label, owner).Verdict == ownership.Matched {
			nums = append(nums, n)
		}
	}
	sort.Ints(nums)
	out := make([]string, len(nums))
	for i, n := range nums {
		out[i] = strconv.Itoa(n)
	}
	return out
}

// ownerSlotsReason is the refusal for anything but exactly one owner slot.
func ownerSlotsReason(owner string, slots []string) string {
	if len(slots) == 0 {
		// Not "add <owner> with: cswap add": add files the live login under
		// the label ~/.claude.json shows, which is still not the owner's.
		return "no account is labelled " + owner + " (set-aside accounts excluded); log in to Claude Code (/login) as the account you mean to use, then save it with: cswap add"
	}
	return "several accounts are labelled " + owner + " (Account-" + strings.Join(slots, ", Account-") + "); remove the duplicates before relabelling"
}

// previousSlot is the slot the live config's current label names (the first
// match), or "" when it names none.
func previousSlot(s *store.Store, data *store.SequenceData, cfg map[string]any) string {
	acct, _ := cfg["oauthAccount"].(map[string]any)
	email := recStr(acct, "emailAddress")
	if email == "" {
		return ""
	}
	return s.FindAccountSlot(data, email, recStr(acct, "organizationUuid"))
}

// restoreConfig puts the snapshot text back after a failed relabel write and
// returns cause, or both errors when the restore fails too.
func restoreConfig(s *store.Store, snapshot string, cause error) error {
	if rerr := writeConfigText(snapshot); rerr != nil {
		if s.Log != nil {
			s.Log.Errorf("Relabel rollback of %s failed: %v", claudeConfigPath(), rerr)
		}
		return fmt.Errorf("%w; restoring %s also failed (%v) — check its oauthAccount by hand", cause, claudeConfigPath(), rerr)
	}
	return fmt.Errorf("%w; %s was restored", cause, claudeConfigPath())
}

// parseConfigObject parses text as a JSON object; false for anything else.
func parseConfigObject(text string) (map[string]any, bool) {
	var m map[string]any
	if json.Unmarshal([]byte(text), &m) != nil || m == nil {
		return nil, false
	}
	return m, true
}

// readConfigTextOrEmpty is the live config text, "" when it cannot be read.
func readConfigTextOrEmpty() string {
	text, _, _ := readConfigText()
	return text
}

// sameEmail compares two emails trimmed and case-folded; "" matches nothing.
func sameEmail(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	return a != "" && strings.EqualFold(a, b)
}

// claudeRunning reports whether a Claude Code instance on the default profile
// may be running. Like reporting's owner check it fails closed: a probe that
// cannot complete counts as running.
func claudeRunning() bool {
	sessions, ides, err := procdetect.GetRunningInstancesErr(procdetect.GetClaudeDir())
	return err != nil || len(sessions) > 0 || len(ides) > 0
}
