// add.go — AddAccount / AddAccountWith: snapshot a Claude login into a managed
// slot, with refresh-in-place, --slot displacement, same-identity slot
// migration, and alias carry-forward.
//
// Implements spec 01§5 (add_account): the refresh-in-place fast path (§5.1),
// the new/slotted add with displace/migrate decisions collected before any
// destructive op (§5.2), and the alias carry-forward rules (§13 "alias travels").
//
// Where the login comes from is a Source (source.go, DESIGN A30). AddAccount is
// `cswap add`: the live source, which reads ~/.claude.json and Claude Code's
// active credential at exactly the points the add always read them. `cswap
// login` passes a snapshot of a throwaway login instead, together with the
// options only it needs: KeepRecordedActive (the snapshot is not the live
// login, so the recorded active slot must not move onto it), Expect (the
// account the user chose, re-checked under the lock) and RefuseUnauthorized.
//
// The roster is read exactly ONCE, INSIDE the store FileLock, through
// store.WithRosterLocked: an ABSENT sequence.json yields an empty roster (fresh
// install), while a file that exists but does not parse is refused — writing a
// one-account roster over corrupt-but-repairable records would orphan every
// other slot's backups. That one in-memory roster is then threaded through the
// displace, migrate and record-write branches, and is the object every
// WriteSequence below commits. Because the read is under the lock, it is also
// the bytes on disk: no other cswap can commit between it and this call's
// writes, so the slot this record lands on is free in the file, not merely in a
// copy of it, and a record another cswap added meanwhile cannot be renamed away
// by this commit.
//
// The one human pause — "Overwrite slot N?" — is asked BEFORE the lock is taken
// (holding a lock across a question would fail every other cswap on a 10s
// budget), and the occupancy it was answered against is re-validated inside the
// lock: unchanged proceeds, vanished de-escalates to no displacement, and a
// different occupant aborts with nothing changed.
//
// The one network call — the profile check of whose token the source carries
// (ownercheck.go, DESIGN A29) — is made before the confirmation and the lock
// for the same reason, and its verdict is applied under the lock against the
// credential re-read there, before the first write.
package lifecycle

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/printer"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// AddOptions are AddAccountWith's inputs (DESIGN A30). The zero value of every
// field after Alias is `cswap add`'s behaviour.
type AddOptions struct {
	// Slot nil auto-assigns the next number (or refreshes the identity's
	// existing slot in place); a set slot may displace a different occupant
	// (after confirmation, unless AssumeYes) or migrate the same identity from
	// another slot.
	Slot *int
	// AssumeYes skips the "Overwrite slot N?" confirmation and displaces
	// whoever holds Slot when the lock is taken.
	AssumeYes bool
	// Alias nil preserves any existing alias; a set alias replaces it.
	Alias *string
	// Source supplies the login being added. nil is the live login (LiveSource).
	Source Source
	// KeepRecordedActive leaves the roster's activeAccountNumber where it is.
	// A login that is not the live one must not become the recorded active
	// slot: the next switch-away would classify the live lineage against the
	// wrong slot and write it over the fresh backup (DESIGN A30).
	KeepRecordedActive bool
	// Expect, when set, is the account the caller confirmed this add against.
	// The source must carry exactly that identity — refused before the network
	// call and the confirmation, and re-checked under the lock before the first
	// write — so a sign-in as the wrong account saves nothing.
	Expect *ExpectedAccount
	// RefuseUnauthorized refuses a credential whose unexpired access token the
	// profile endpoint answers 401 for (a login revoked before it was saved).
	// Best-effort: every other profile outcome, an expired access token and a
	// store with no OAuth client all proceed (DESIGN A30).
	RefuseUnauthorized bool
}

// ExpectedAccount is the account an add was confirmed against: its composite
// identity, and optionally the managed slot that must still hold it.
type ExpectedAccount struct {
	Email   string
	OrgUUID string
	// Slot, when non-empty, must be the slot holding (Email, OrgUUID) in the
	// roster read under the lock — the refresh the caller offered. A record
	// that was removed or moved meanwhile refuses rather than turning the
	// refresh into a new account or a refresh of a different slot number.
	Slot string
}

// beforeAddLock is a test seam: when set, it runs after the confirmation and
// immediately before the roster lock is taken — the window in which a rival
// cswap can still commit. Production leaves it nil.
var beforeAddLock func()

// AddAccount adds the current live Claude account to the managed set (spec
// 01§5). slot nil auto-assigns the next number; a set slot may displace a
// different occupant (after confirmation, unless assumeYes) or migrate the same
// identity from another slot. alias nil preserves any existing alias; a set
// alias replaces it.
func AddAccount(s *store.Store, slot *int, assumeYes bool, alias *string) error {
	return AddAccountWith(s, AddOptions{Slot: slot, AssumeYes: assumeYes, Alias: alias})
}

// AddAccountWith is AddAccount over an explicit Source and the login-only
// options (DESIGN A30). It takes the roster lock itself, so it must never be
// called inside store.WithRosterLocked (the lock is non-reentrant and nesting
// it hangs), and it may prompt, so it must not be called with any lock held.
func AddAccountWith(s *store.Store, opts AddOptions) error {
	slot, assumeYes, alias := opts.Slot, opts.AssumeYes, opts.Alias
	src := opts.Source
	if src == nil {
		src = LiveSource(s)
	}
	w := wordingFor(src)

	if err := s.SetupDirectories(); err != nil {
		return err
	}

	var normAlias string
	if alias != nil {
		na, err := normalizeAlias(*alias)
		if err != nil {
			return cerr.Validation("%s", err.Error())
		}
		normAlias = na
	}

	email, orgUUID, ok := src.Identity()
	if !ok {
		return cerr.Config("%s", w.noIdentity)
	}

	// The wrong account is refused before anything else is spent on it: no
	// profile call, no question, no lock.
	if err := opts.Expect.reject(email, orgUUID, w); err != nil {
		return err
	}

	// The slot number is a pure argument check, so it is settled before anything
	// is asked: the locked body rejects it too, but prompting first would ask the
	// user to authorize overwriting a slot the command is about to refuse.
	if slot != nil && *slot < 1 {
		return cerr.Config("Slot number must be >= 1")
	}

	// Whose token the source carries is asked of the server here, before any
	// lock: a network round trip must not hold one. The verdict is applied under
	// the lock, against the credential re-read there (ownercheck.go, DESIGN A29).
	owner := profileSourceOwner(s, src)
	if opts.RefuseUnauthorized {
		if err := owner.rejectUnauthorized(email, w); err != nil {
			return err
		}
	}

	// The confirmation, and only the confirmation, happens here — outside the
	// lock the commit below holds.
	confirmed, cancelled, err := confirmDisplacement(s, slot, assumeYes, email, orgUUID)
	if err != nil || cancelled {
		return err
	}

	if beforeAddLock != nil {
		beforeAddLock()
	}

	ad := adder{s: s, src: src, w: w, keepActive: opts.KeepRecordedActive, owner: owner}
	return s.WithRosterLocked(func(data *store.SequenceData) error {
		// The confirmed account is re-checked against the roster this call
		// commits, before any branch is chosen or anything is written.
		if err := opts.Expect.recheck(s, data, src, w); err != nil {
			return err
		}

		// Refresh-in-place: no slot given and the identity is already managed.
		if slot == nil {
			if existing := s.FindAccountSlot(data, email, orgUUID); existing != "" {
				return ad.refreshInPlace(data, existing, email, orgUUID, alias, normAlias)
			}
		}

		// New/slotted add: collect slot decision + re-validated confirmation
		// before any destructive op (the new account must be verified readable
		// first).
		var (
			accountNum   string
			displaceSlot *displaceInfo
			migrateFrom  string
		)

		if slot != nil {
			if *slot < 1 {
				return cerr.Config("Slot number must be >= 1")
			}
			accountNum = strconv.Itoa(*slot)

			if old := s.FindAccountSlot(data, email, orgUUID); old != "" && old != accountNum {
				migrateFrom = old
			}

			d, err := revalidateDisplacement(data, accountNum, email, orgUUID, confirmed, assumeYes)
			if err != nil {
				return err
			}
			displaceSlot = d
		} else {
			// The slot must be free in the roster this record is written into, so
			// it is decided from that roster — read under the lock that commits it,
			// so "free" is a fact about the file and not about a copy another cswap
			// has since moved on from.
			accountNum = strconv.Itoa(s.NextAccountNumberFrom(data))
		}

		// Alias carry-forward from the prior occupant of the same identity, or
		// from the migrate-from record (which takes precedence when set).
		existingAlias := ""
		if slot != nil {
			if rec, present := recordAt(data, accountNum); present {
				if rec.str("email") == email && rec.str("organizationUuid") == orgUUID {
					existingAlias = rec.str("alias")
				}
			}
			if migrateFrom != "" {
				if rec, present := recordAt(data, migrateFrom); present {
					if a := rec.str("alias"); a != "" {
						existingAlias = a
					}
				}
			}
		}

		if alias != nil {
			if conflict := s.AliasInUse(data, normAlias, accountNum); conflict != "" {
				return cerr.Validation("Alias '%s' is already used by account %s", normAlias, conflict)
			}
		}

		// Read the new account material BEFORE any destructive operation.
		creds, err := src.Credential()
		if err != nil {
			return err
		}
		if err := rejectLiveAPIKeyCapture(creds, w); err != nil {
			return err
		}
		skipSlot := ""
		if displaceSlot != nil {
			skipSlot = displaceSlot.num
		}
		if err := rejectTokenHeldElsewhere(s, data, creds, email, orgUUID, skipSlot, w); err != nil {
			return err
		}
		configText, err := src.ConfigText()
		if err != nil {
			return err
		}
		accountUUID, cfgOrgUUID, cfgOrgName := parseOAuthConfig(configText)
		// The token the server says is someone else's is refused here, after
		// every read and before the first write: a displaced or migrated slot is
		// still intact when this returns.
		if err := ad.owner.reject(creds, email, configText, w); err != nil {
			return err
		}
		// A set-aside record — the slot itself, whether this identity's or a
		// record it displaces, or the slot it migrates from — is not lifted by
		// re-landing the credential its verdict was reached on (setaside.go).
		// A displaced record goes with its verdict, so its check also lets the
		// verdict's own owner take the slot with their token.
		verified := ad.owner.verifies(creds, email, configText)
		if rec, present := recordAt(data, accountNum); present {
			check := rejectSetAsideRelanding(rec, accountNum, creds, verified)
			if displaceSlot != nil {
				check = rejectSetAsideDisplacement(rec, accountNum, creds, email, orgUUID, verified)
			}
			if check != nil {
				return check
			}
		}
		if migrateFrom != "" {
			rec, _ := recordAt(data, migrateFrom)
			if err := rejectSetAsideRelanding(rec, migrateFrom, creds, verified); err != nil {
				return err
			}
		}

		// Destructive cleanup is now safe (new account data is in memory). Each
		// branch mutates and commits the locked roster: the occupancy it was
		// decided from is the occupancy it is written into.
		if displaceSlot != nil {
			if err := s.DeleteAccountFiles(displaceSlot.num, displaceSlot.email); err != nil {
				return err
			}
			if n, ok := parseSlot(displaceSlot.num); ok {
				data.Sequence = removeInt(data.Sequence, n)
			}
			delete(data.Accounts, displaceSlot.num)
			if err := s.WriteSequence(data); err != nil {
				return err
			}
			pruneMappings(s, displaceSlot.email, displaceSlot.org)
		}

		if migrateFrom != "" {
			rec, _ := recordAt(data, migrateFrom)
			oldEmail := ""
			if rec != nil {
				oldEmail = rec.str("email")
			}
			if err := s.DeleteAccountFiles(migrateFrom, oldEmail); err != nil {
				return err
			}
			if n, ok := parseSlot(migrateFrom); ok {
				data.Sequence = removeInt(data.Sequence, n)
			}
			delete(data.Accounts, migrateFrom)
			if err := s.WriteSequence(data); err != nil {
				return err
			}
		}

		// Store the backups; lift any dead-token quarantine on the slot.
		if err := s.WriteAccountCredentials(accountNum, email, creds); err != nil {
			return err
		}
		if err := s.WriteAccountConfig(accountNum, email, configText); err != nil {
			return err
		}
		clearDeadToken(s, accountNum, email, cfgOrgUUID)

		rec := newRecord()
		rec.set("email", email)
		rec.set("uuid", accountUUID)
		rec.set("organizationUuid", cfgOrgUUID)
		rec.set("organizationName", cfgOrgName)
		rec.set("added", timestamp(s))
		carriedAlias := existingAlias
		if alias != nil {
			carriedAlias = normAlias
		}
		if carriedAlias != "" {
			rec.set("alias", carriedAlias)
		}
		if err := putRecord(data, accountNum, rec); err != nil {
			return err
		}
		slotInt, _ := parseSlot(accountNum)
		if !containsInt(data.Sequence, slotInt) {
			data.Sequence = append(data.Sequence, slotInt)
			sort.Ints(data.Sequence)
		}
		ad.markActive(data, slotInt)
		data.LastUpdated = timestamp(s)
		if err := s.WriteSequence(data); err != nil {
			return err
		}

		tag := displayTag(cfgOrgName)
		if s.Log != nil {
			org := cfgOrgUUID
			if org == "" {
				org = "personal"
			}
			s.Log.Infof("Added account %s: %s (org: %s)", accountNum, email, org)
		}
		if migrateFrom != "" {
			emitLine(printer.Dimmed(fmt.Sprintf("Moved from slot %s → %s", migrateFrom, accountNum)))
		}
		emitLine(printer.Accent("Added") + " Account " + accountNum + ": " + email + " " + printer.Muted("["+tag+"]"))
		return nil
	})
}

// adder is the per-call state the locked add body and its refresh-in-place
// branch share: where the login comes from, how refusals name it, whether the
// recorded active slot may move, and the pre-lock owner verdict.
type adder struct {
	s          *store.Store
	src        Source
	w          addWording
	keepActive bool
	owner      liveOwner
}

// markActive records slot n as the active account unless the add was told to
// keep the recorded one (AddOptions.KeepRecordedActive, DESIGN A30).
func (ad adder) markActive(data *store.SequenceData, n int) {
	if ad.keepActive {
		return
	}
	setActive(data, n)
}

// reject refuses, before any network call or question, a source whose identity
// is not the expected account. A nil expectation accepts every identity.
func (e *ExpectedAccount) reject(email, orgUUID string, w addWording) error {
	if e == nil || (email == e.Email && orgUUID == e.OrgUUID) {
		return nil
	}
	return cerr.Validation("%s is %s, not %s. Nothing was saved.",
		capitalize(w.subject),
		describeIdentity(ownership.Identity{Email: email, Org: orgUUID}),
		describeIdentity(ownership.Identity{Email: e.Email, Org: e.OrgUUID}))
}

// recheck is the expectation applied under the roster lock, before the first
// write (DESIGN A30): the source's identity is read again (the live source
// re-reads ~/.claude.json, which may have changed while the profile call and
// the confirmation ran) and must still be the expected account, and when the
// expectation names a slot, that slot must still hold it in the locked roster.
func (e *ExpectedAccount) recheck(s *store.Store, data *store.SequenceData, src Source, w addWording) error {
	if e == nil {
		return nil
	}
	nowEmail, nowOrg, ok := src.Identity()
	if !ok {
		return cerr.Config("%s", w.noIdentity)
	}
	// The identity the add proceeds under already passed the pre-lock check, so
	// a re-read that still matches the expectation is that same identity.
	if err := e.reject(nowEmail, nowOrg, w); err != nil {
		return err
	}
	if e.Slot == "" {
		return nil
	}
	who := describeIdentity(ownership.Identity{Email: e.Email, Org: e.OrgUUID})
	switch held := s.FindAccountSlot(data, e.Email, e.OrgUUID); held {
	case e.Slot:
		return nil
	case "":
		return cerr.Config("Account %s no longer holds %s: it was removed while the login ran. Nothing was saved.",
			e.Slot, who)
	default:
		return cerr.Config("%s moved from Account %s to Account %s while the login ran. Nothing was saved; re-run to refresh Account %s.",
			who, e.Slot, held, held)
	}
}

// confirmDisplacement asks "Overwrite slot N?" when --slot names a slot a
// DIFFERENT identity holds, and returns the occupant the user was shown — the
// premise revalidateDisplacement re-checks under the lock that commits.
//
// It runs BEFORE that lock. A human pause is unbounded; the store lock is not
// (10s cross-process, and `cswap run`'s bootstrap queues on the same file), so a
// question asked with it held turns every concurrent cswap into a lock failure.
// The occupancy shown is still read under a lock of its own, so what the user is
// asked about is a classified, backfilled roster and never a file caught
// mid-commit.
//
// assumeYes short-circuits before the read: with no question to ask there is
// nothing to read, and the TUI (which always assumes yes) takes no lock here.
func confirmDisplacement(s *store.Store, slot *int, assumeYes bool, email, orgUUID string) (confirmed *displaceInfo, cancelled bool, err error) {
	if slot == nil || assumeYes {
		return nil, false, nil
	}
	accountNum := strconv.Itoa(*slot)
	var occupant *displaceInfo
	if err := s.WithRosterLocked(func(data *store.SequenceData) error {
		occupant = slotOccupant(data, accountNum, email, orgUUID)
		return nil
	}); err != nil {
		return nil, false, err
	}
	if occupant == nil {
		return nil, false, nil
	}

	emitSlotOccupied(occupant)
	answer, gotInput := ActivePrompter.Prompt(fmt.Sprintf("Overwrite slot %s? [y/N] ", accountNum))
	if !gotInput {
		emitLine("\n" + printer.Dimmed("Cancelled"))
		return nil, true, nil
	}
	if a := trimLower(answer); a != "y" && a != "yes" {
		emitLine(printer.Dimmed("Cancelled"))
		return nil, true, nil
	}
	return occupant, false, nil
}

// revalidateDisplacement re-decides the displacement under the lock that
// commits. confirmed is the occupant the user answered "y" about (nil when no
// question was asked). Each way the premise can have changed has exactly one
// safe answer:
//
//   - free, or already this identity — nothing to destroy, so the add proceeds
//     with NO displacement rather than deleting a record that is not there.
//   - the confirmed occupant is still in the slot — displace it, as answered.
//   - assumeYes — no confirmation was ever required (the TUI, scripts): displace
//     whoever is there, exactly as before.
//   - anyone else — the "y" was about a different account. Nothing is changed
//     and the user re-runs. Aborting after a confirmation is a worse moment;
//     destroying a record the user was never shown is a worse outcome, and it is
//     the one that cannot be undone.
func revalidateDisplacement(data *store.SequenceData, accountNum, email, orgUUID string, confirmed *displaceInfo, assumeYes bool) (*displaceInfo, error) {
	occupant := slotOccupant(data, accountNum, email, orgUUID)
	switch {
	case occupant == nil:
		return nil, nil
	case assumeYes:
		emitSlotOccupied(occupant)
		return occupant, nil
	case confirmed.sameIdentity(occupant):
		return occupant, nil
	case confirmed != nil:
		return nil, cerr.Config(
			"Slot %s changed while the confirmation was open: it now holds %s, not %s. Nothing was changed — re-run the command to decide against what is there now.",
			accountNum, occupant.email, confirmed.email)
	default:
		return nil, cerr.Config(
			"Slot %s was free when the command started and now holds %s. Nothing was changed — re-run the command to confirm overwriting it.",
			accountNum, occupant.email)
	}
}

// slotOccupant is the record standing in accountNum when it is NOT the identity
// being added — the record a displacement would destroy. A free slot, or one
// already holding this same (email, org), yields nil: nothing to confirm and
// nothing to delete.
func slotOccupant(data *store.SequenceData, accountNum, email, orgUUID string) *displaceInfo {
	rec, present := recordAt(data, accountNum)
	if !present {
		return nil
	}
	existingEmail := rec.str("email")
	existingOrg := rec.str("organizationUuid")
	if existingEmail == email && existingOrg == orgUUID {
		return nil
	}
	return &displaceInfo{
		num: accountNum, email: existingEmail,
		org: existingOrg, orgName: rec.str("organizationName"),
	}
}

// emitSlotOccupied is the two-line occupancy notice that precedes an overwrite:
// which slot, and who is in it.
func emitSlotOccupied(occ *displaceInfo) {
	emitWarning("Slot " + occ.num + " already occupied")
	emitLine(occ.email + " " + printer.Muted("["+displayTag(occ.orgName)+"]"))
}

// refreshInPlace is spec 01§5.1: the identity is already managed and no slot
// was given, so refresh its stored credential/config in place from the source.
// ad.owner is the pre-lock profile verdict, checked against the credential read
// here before anything is written.
func (ad adder) refreshInPlace(data *store.SequenceData, accountNum, email, orgUUID string, alias *string, normAlias string) error {
	s := ad.s
	rec, _ := recordAt(data, accountNum)
	// An OAuth login never refreshes an API-key account: its key would be
	// overwritten by an OAuth credential while the record kept kind api_key.
	// add-token's rejectCrossKindCollision is the counterpart for the reverse.
	// Deliberate deviation from the Python reference (spec 01§5.1), which has
	// no kind check on this path; checked under the roster lock, before any
	// read or write, so it covers `cswap add` and every `cswap login` route.
	if rec != nil && rec.str("kind") == "api_key" {
		return cerr.Validation("Account %s (%s) is an API-key account; an OAuth login cannot refresh it. Replace its key with 'cswap add-token', or remove the account first.",
			accountNum, email)
	}
	matchedOrgName := ""
	if rec != nil {
		matchedOrgName = rec.str("organizationName")
	}

	if alias != nil {
		if conflict := s.AliasInUse(data, normAlias, accountNum); conflict != "" {
			return cerr.Validation("Alias '%s' is already used by account %s", normAlias, conflict)
		}
	}

	creds, err := ad.src.Credential()
	if err != nil {
		return err
	}
	if err := rejectLiveAPIKeyCapture(creds, ad.w); err != nil {
		return err
	}
	if err := rejectTokenHeldElsewhere(s, data, creds, email, orgUUID, "", ad.w); err != nil {
		return err
	}
	configText, err := ad.src.ConfigText()
	if err != nil {
		return err
	}
	if err := ad.owner.reject(creds, email, configText, ad.w); err != nil {
		return err
	}
	if err := rejectSetAsideRelanding(rec, accountNum, creds, ad.owner.verifies(creds, email, configText)); err != nil {
		return err
	}

	if err := s.WriteAccountCredentials(accountNum, email, creds); err != nil {
		return err
	}
	if err := s.WriteAccountConfig(accountNum, email, configText); err != nil {
		return err
	}
	clearDeadToken(s, accountNum, email, orgUUID)

	if alias != nil {
		rec.set("alias", normAlias)
		if err := putRecord(data, accountNum, rec); err != nil {
			return err
		}
	}
	// A fresh credential landed in a record this path keeps — the verdict's
	// own was refused above unless verified — so it lifts any set-aside
	// verdict explicitly (DESIGN A29); the new-record path drops it by
	// construction.
	if clearSetAside(rec) {
		if err := putRecord(data, accountNum, rec); err != nil {
			return err
		}
	}
	slotInt, _ := parseSlot(accountNum)
	ad.markActive(data, slotInt)
	data.LastUpdated = timestamp(s)
	if err := s.WriteSequence(data); err != nil {
		return err
	}

	tag := displayTag(matchedOrgName)
	if s.Log != nil {
		s.Log.Infof("Updated credentials for account %s: %s", accountNum, email)
	}
	emitLine(printer.Accent("Updated credentials") + " for Account " + accountNum + " (" + email + " " + printer.Muted("["+tag+"]") + ").")
	return nil
}

// displaceInfo is the occupant of a slot an add would displace: the identity
// (num, email, org) the destructive branch keys on, plus the org name only the
// occupancy notice displays.
type displaceInfo struct{ num, email, org, orgName string }

// sameIdentity reports whether two occupancy observations describe the same
// record — the premise an overwrite confirmation was given against. The org
// NAME is display material and deliberately not compared: an org rename, or the
// lazy org backfill filling it in, must not read as the slot changing hands.
func (d *displaceInfo) sameIdentity(o *displaceInfo) bool {
	return d != nil && o != nil && d.num == o.num && d.email == o.email && d.org == o.org
}

// parseOAuthConfig extracts accountUuid / organizationUuid / organizationName
// from a live config's oauthAccount, coercing null/absent to "". A parse failure
// yields empties (Python would read them via _read_json; a healthy live config
// always parses).
func parseOAuthConfig(configText string) (uuid, org, orgName string) {
	var m map[string]any
	if json.Unmarshal([]byte(configText), &m) != nil {
		return "", "", ""
	}
	oauth, _ := m["oauthAccount"].(map[string]any)
	return strOr(oauth["accountUuid"]), strOr(oauth["organizationUuid"]), strOr(oauth["organizationName"])
}

func strOr(v any) string {
	s, _ := v.(string)
	return s
}
