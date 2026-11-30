// run.go — the doctor run (DESIGN A29, Detection): read every holder with no
// lock held, group by fingerprint, ask the profile endpoint once per group,
// judge each label, and turn the verdicts into findings; with --fix, hand the
// verdicts to the repairs (fix.go) and report what remains after them.
package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/ccfile"
	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// liveKey is the ownership.Member key of the live login; slots use their
// number.
const liveKey = "live"

// holderKind is what a holder is: the live login, a slot backup, or a
// per-directory Keychain login the --keychain scan found.
type holderKind int

const (
	kindLive holderKind = iota
	kindSlot
	kindOrphan
)

// holder is one credential holder as doctor reads it: the live login, a slot,
// or (with --keychain) an orphaned Keychain login. Orphans carry no label: they
// join the fingerprint grouping, so one profile call covers every holder of a
// token and "held nowhere else" is a group of one, but they take no part in the
// label findings.
type holder struct {
	member   ownership.Member
	kind     holderKind
	num      int // slot number; 0 for the live login and orphans
	setAside *store.SetAside
	// backupEmail is the email a slot's backup files are named by.
	backupEmail string
	login       store.KeychainLogin // orphans: the item's service and stamps
}

// groupVerdict is the profile answer for one fingerprint group, shared by every
// member: the outcome, and the owner when (and only when) the outcome is
// ProfileOK.
type groupVerdict struct {
	outcome     string // oauth.ProfileStatus.String(), or ReasonExpired / ReasonNoOAuthToken
	owner       *Owner
	retryAfterS *float64
}

// inputs are one read of every holder, taken with no lock held: the roster,
// the live credential's sources and label, and the holders built from them
// (the live login first, then every slot in ascending order).
type inputs struct {
	data      *store.SequenceData
	src       credstore.ActiveOAuthSources
	liveCreds string
	label     liveLabel
	holders   []holder
	// liveUnreadable is set on macOS when Claude Code's Keychain item could
	// not be read (credstore.ActiveOAuthSources.KeychainFailed). The live
	// login is then unknown: liveCreds is "" rather than the plaintext file,
	// which is not what Claude Code reads, and nothing that depends on the live
	// login is verified, refreshed or repaired.
	liveUnreadable bool
	// scanned is whether the Keychain logins were listed (--keychain on
	// macOS, and the listing succeeded); notices are the scan's own remarks.
	scanned bool
	notices []string
}

// assessment is the inputs grouped by fingerprint, with each group's verdict
// and each holder's group (-1 for a holder with no credential).
type assessment struct {
	in       *inputs
	groups   []ownership.Group
	groupOf  []int
	verdicts []groupVerdict
}

// Run inspects the live login and every slot — and with --keychain on macOS
// every orphaned per-directory Keychain login — and returns the report. It
// reads with no lock held and makes at most one profile call per fingerprint.
// It refreshes nothing unless opts.Refresh (refresh.go), and then only a token
// nothing else can verify, persisted before it is used; a token the refresh
// finds dead reads ReasonTokenDead for the rest of the run. With opts.Fix it then
// repairs what was verified (fix.go, adopt.go), each repair in its own lock
// scope, and re-reads every holder to report what remains; the verdicts are
// reused by fingerprint, so the re-read asks the endpoint again only for a
// fingerprint that appeared meanwhile. An error is a handled failure to read
// the inputs (exit 1).
func Run(ctx context.Context, s *store.Store, opts Options) (*Report, error) {
	scan := opts.Keychain && s.Platform == platform.MacOS
	in, err := collect(s, scan)
	if err != nil {
		return nil, err
	}
	rep := &Report{
		SchemaVersion: SchemaVersion,
		Platform:      s.Platform.String(),
		Fix:           opts.Fix,
		Slots:         []Slot{},
		Findings:      []Finding{},
		Orphans:       []Orphan{},
		Repairs:       []Repair{},
		Notices:       flagNotices(opts, s.Platform),
	}
	// collected marks where the read's own notices start, so a re-read for
	// --refresh can replace them with its own.
	collected := len(rep.Notices)
	rep.Notices = append(rep.Notices, in.notices...)

	cache := map[string]groupVerdict{}
	if opts.Refresh {
		// refreshExpired refreshes nothing while the live login is unread.
		if in.liveUnreadable {
			rep.Notices = append(rep.Notices, noticeRefreshLiveUnreadable)
		}
		refreshed, dead := refreshExpired(ctx, s, in)
		rep.Repairs = append(rep.Repairs, refreshed...)
		// A rejected refresh token is the run's verdict on its fingerprint:
		// the holder reads token dead, and nothing asks about it again.
		for fp := range dead {
			cache[fp] = groupVerdict{outcome: ReasonTokenDead}
		}
		if anyApplied(refreshed) {
			if in, err = collect(s, scan); err != nil {
				return nil, err
			}
			// The report is the re-read's from here on, so its notices
			// replace the first read's: a live login the re-read could not
			// read is explained, and a first-read remark the re-read did not
			// repeat (a scan that then succeeded) is not left standing, nor is
			// one both reads made said twice. Nothing else was added after
			// collected: a refresh is applied only when the first read was
			// not liveUnreadable, so noticeRefreshLiveUnreadable is not there.
			rep.Notices = append(rep.Notices[:collected], in.notices...)
		}
	}

	a := assess(ctx, s, in, cache)
	plan := planAdoptions(ctx, s, a, cache)
	fill(rep, s, a, plan)
	if rep.Live.ShadowFingerprint != "" {
		rep.Notices = append(rep.Notices, fmt.Sprintf(
			"Claude Code's .credentials.json holds a different credential (%s) from its Keychain item (%s); Claude Code reads the Keychain item.",
			Short(rep.Live.ShadowFingerprint), Short(deref(rep.Live.Fingerprint))))
	}
	if n := keychainHint(rep, opts, s.Platform); n != "" {
		rep.Notices = append(rep.Notices, n)
	}
	if !opts.Fix {
		return rep, nil
	}

	repairs, notices := repair(s, a, plan, opts)
	rep.Repairs = append(rep.Repairs, repairs...)
	rep.Notices = append(rep.Notices, notices...)
	if !anyApplied(repairs) {
		return rep, nil
	}
	after, err := collect(s, scan)
	if err != nil {
		rep.Notices = append(rep.Notices, fmt.Sprintf(
			"Could not re-read the logins after the repairs (%v); the findings are from before them.", err))
		return rep, nil
	}
	if after.liveUnreadable && !in.liveUnreadable {
		rep.Notices = append(rep.Notices, noticeLiveUnreadable)
	}
	a = assess(ctx, s, after, cache)
	fill(rep, s, a, planAdoptions(ctx, s, a, cache))
	return rep, nil
}

// collect reads every holder: the live login, every slot, and with scan every
// allowlisted Keychain login (keychain.go).
func collect(s *store.Store, scan bool) (*inputs, error) {
	data, err := s.ReadSequence()
	if err != nil {
		return nil, cerr.Config("Failed to read the account roster: %v", err)
	}
	src, err := s.Creds.ReadActiveOAuthSources()
	if err != nil {
		return nil, cerr.CredentialRead("Failed to read credentials for current account")
	}
	label := readLiveLabel()
	in := &inputs{data: data, src: src, label: label, liveUnreadable: src.KeychainFailed}
	switch {
	case in.liveUnreadable:
		// The Keychain item Claude Code reads could not be read. The file
		// Winner falls back to is not the live login while that item exists,
		// and a managed key read now would be no better: the live login is
		// unknown, and is judged as such (fill).
		in.notices = append(in.notices, noticeLiveUnreadable)
	default:
		in.liveCreds = src.Winner()
		if in.liveCreds == "" {
			// No OAuth login: a managed API key may still be live. ReadActive's
			// last step reads it; an OAuth half it re-reads is already known
			// empty.
			in.liveCreds, _, _ = s.Creds.ReadActive()
		}
		if src.FileErr != nil {
			in.notices = append(in.notices, fmt.Sprintf(
				"Could not read Claude Code's .credentials.json (%v); the live login is its Keychain item, "+
					"and whether the file has drifted from it was not checked.", src.FileErr))
		}
	}
	in.holders = []holder{{kind: kindLive, member: ownership.Member{
		Key: liveKey, Live: true,
		Email: label.Email, Org: label.Org, UUID: label.UUID,
		Creds: in.liveCreds,
	}}}
	for _, num := range slotNumbers(data) {
		key := strconv.Itoa(num)
		rec := decodeRecord(data.Accounts[key])
		creds, _ := s.ReadAccountCredentials(key, backupEmail(rec))
		h := holder{
			member: ownership.Member{
				Key:   key,
				Email: str(rec["email"]),
				Org:   str(rec["organizationUuid"]),
				UUID:  strings.TrimSpace(str(rec["uuid"])),
				Creds: creds,
			},
			kind:        kindSlot,
			num:         num,
			backupEmail: backupEmail(rec),
		}
		if a, ok := store.SetAsideFromRecord(rec); ok {
			h.setAside = &a
		}
		in.holders = append(in.holders, h)
	}
	if scan {
		scanKeychain(s, in)
	}
	return in, nil
}

// backupEmail is the email a slot's backup files are named by: the record's
// email, or "unknown" when the record carries none.
func backupEmail(rec map[string]any) string {
	email := "unknown"
	if v, present := rec["email"]; present {
		email, _ = v.(string)
	}
	return email
}

// assess groups the holders by fingerprint and verifies each group: one
// profile call per group, the verdict shared by every member. cache carries
// verdicts by fingerprint across assessments of one run.
func assess(ctx context.Context, s *store.Store, in *inputs, cache map[string]groupVerdict) *assessment {
	members := make([]ownership.Member, len(in.holders))
	for i, h := range in.holders {
		members[i] = h.member
	}
	a := &assessment{in: in, groups: ownership.Groups(members)}
	a.verdicts = make([]groupVerdict, len(a.groups))
	a.groupOf = make([]int, len(in.holders))
	for i := range a.groupOf {
		a.groupOf[i] = -1
	}
	for gi, g := range a.groups {
		for _, idx := range g.Indices {
			a.groupOf[idx] = gi
		}
		v, seen := cache[g.Fingerprint]
		if !seen {
			v = verifyGroup(ctx, s, g)
			cache[g.Fingerprint] = v
		}
		a.verdicts[gi] = v
	}
	return a
}

// fill writes an assessment and its adoption plan into the report: the live
// row, the slot rows, the orphan rows, the findings and ok.
func fill(rep *Report, s *store.Store, a *assessment, plan *adoptionPlan) {
	in, holders := a.in, a.in.holders
	label := in.label
	rep.Live = Live{LabelEmail: label.Email, LabelOrg: label.Org}
	live := &rep.Live
	if slots := s.FindAccountSlots(in.data, label.Email, label.Org); label.Email != "" && len(slots) > 0 {
		if n, err := strconv.Atoi(slots[0]); err == nil {
			live.Slot = &n
		}
	}
	live.Fingerprint = fingerprintOf(in.liveCreds)
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		live.ConfigDir = dir
	}
	live.ShadowFingerprint = shadowFingerprint(in.src)
	live.Verdict, live.Reason, live.Owner = judge(holders[0], a.groupOf[0], a.verdicts)
	if in.liveUnreadable {
		live.Verdict, live.Reason, live.Owner = VerdictUnverified, ReasonKeychainUnreadable, nil
	}

	rep.KeychainScanned = in.scanned
	rep.Slots = []Slot{}
	for idx, h := range holders {
		if h.kind != kindSlot {
			continue
		}
		row := Slot{
			Number:      h.num,
			Email:       h.member.Email,
			Fingerprint: fingerprintOf(h.member.Creds),
			SetAside:    h.setAside,
		}
		row.Verdict, row.Reason, row.Owner = judge(h, a.groupOf[idx], a.verdicts)
		if gi := a.groupOf[idx]; gi >= 0 {
			for _, other := range a.groups[gi].Indices {
				if other != idx {
					row.SharedWith = append(row.SharedWith, holders[other].member.Key)
				}
			}
		}
		rep.Slots = append(rep.Slots, row)
	}

	rep.Orphans = plan.rows(a)
	rep.Findings = findings(holders, a.groups, a.groupOf, a.verdicts)
	rep.Findings = append(rep.Findings, plan.findings(a)...)
	rep.OK = len(rep.Findings) == 0
}

// verifyGroup asks the profile endpoint once for a fingerprint group, with the
// first unexpired access token among its members (the live login first:
// holders are ordered live-first). A group with no unexpired token is not
// asked — doctor never refreshes to get one — and reads ReasonExpired, or
// ReasonNoOAuthToken when no member carries an access token at all.
func verifyGroup(ctx context.Context, s *store.Store, g ownership.Group) groupVerdict {
	now := s.Clk.Now()
	sawToken := false
	token := ""
	for _, m := range g.Members {
		data := oauth.ExtractOAuthData(m.Creds)
		tok, _ := data["accessToken"].(string)
		if tok == "" {
			continue
		}
		sawToken = true
		if !oauth.IsOAuthTokenExpired(data["expiresAt"], now) {
			token = tok
			break
		}
	}
	switch {
	case token != "" && s.OAuth != nil:
		return fromProfile(s.OAuth.ProfileDetailed(ctx, token))
	case token != "":
		return groupVerdict{outcome: oauth.ProfileTransient.String()}
	case sawToken:
		return groupVerdict{outcome: ReasonExpired}
	default:
		return groupVerdict{outcome: ReasonNoOAuthToken}
	}
}

// fromProfile turns a profile result into a group verdict. Only ProfileOK
// carries an owner: the status decides, never the fields — a rate-limited or
// failed call whose result happens to carry an email is still no answer.
func fromProfile(res oauth.ProfileResult) groupVerdict {
	v := groupVerdict{outcome: res.Status.String(), retryAfterS: res.RetryAfterS}
	if res.Status != oauth.ProfileOK {
		return v
	}
	v.owner = &Owner{Email: res.Email, Org: res.OrgUUID, OrgName: res.OrgName, UUID: res.AccountUUID}
	return v
}

// judge is one holder's verdict, reason and owner. A holder with no credential
// is in no group. Without an owner the holder is unverified for the group's
// outcome; with one, ownership.Match decides, and its notes are the reason.
func judge(h holder, gi int, verdicts []groupVerdict) (verdict, reason string, owner *Owner) {
	if gi < 0 {
		return VerdictUnverified, ReasonNoCredential, nil
	}
	v := verdicts[gi]
	if v.owner == nil {
		return VerdictUnverified, v.outcome, nil
	}
	res := ownership.Match(
		ownership.Identity{Email: h.member.Email, Org: h.member.Org, UUID: h.member.UUID},
		ownership.Identity{Email: v.owner.Email, Org: v.owner.Org, UUID: v.owner.UUID},
	)
	switch res.Verdict {
	case ownership.Mismatched:
		verdict = VerdictMismatch
	case ownership.Matched:
		verdict = VerdictMatch
	default:
		verdict = VerdictInconclusive
	}
	return verdict, strings.Join(res.Notes, ", "), v.owner
}

// shadowFingerprint is the fingerprint of a shadow .credentials.json that
// disagrees with the Keychain item Claude Code reads, or "" when there is no
// Keychain item, no file, or they hold one lineage.
func shadowFingerprint(src credstore.ActiveOAuthSources) string {
	if src.Keychain == "" || strings.TrimSpace(src.File) == "" {
		return ""
	}
	kc, file := fingerprintOf(src.Keychain), fingerprintOf(src.File)
	if kc == nil || file == nil || *kc == *file {
		return ""
	}
	return *file
}

// flagNotices answers the flags that cannot act on this platform or without
// their companion: --keychain off macOS, and --prune-keychain without --fix and
// --keychain (the CLI refuses that as a usage error; Run says so too, for any
// other caller).
func flagNotices(opts Options, plat platform.Platform) []string {
	out := []string{}
	if opts.Keychain && plat != platform.MacOS {
		out = append(out, "--keychain is not applicable on "+plat.String()+
			": Claude Code keeps no per-directory Keychain logins here, so no login was adopted.")
	}
	if opts.PruneKeychain && (!opts.Fix || !opts.Keychain) {
		out = append(out, "--prune-keychain acts only with --fix and --keychain; no Keychain item was deleted.")
	}
	return out
}

// The notices for a run whose live login could not be read (inputs.liveUnreadable).
const (
	noticeLiveUnreadable = "Could not read Claude Code's Keychain item, so the live login could not be determined: " +
		"it was not verified, and no repair that depends on it was made (no relabel, no adoption). " +
		"Re-run when the Keychain is available."
	noticeRefreshLiveUnreadable = "--refresh refreshed nothing: with Claude Code's Keychain item unreadable, " +
		"no token can be shown not to be the live login's."
)

// keychainHint is the notice pointing at --keychain when a slot was verified
// to hold another account's token and no scan ran on a Mac: the slot's own
// login may be sitting in the Keychain under a forgotten CLAUDE_CONFIG_DIR.
func keychainHint(rep *Report, opts Options, plat platform.Platform) string {
	if opts.Keychain || plat != platform.MacOS {
		return ""
	}
	for _, row := range rep.Slots {
		if row.Verdict == VerdictMismatch {
			return "Some accounts hold another account's token. Their own logins may still be in the Keychain under a " +
				"CLAUDE_CONFIG_DIR used once: `cswap doctor --keychain` looks for them, and `cswap doctor --fix --keychain` adopts an unambiguous one."
		}
	}
	return ""
}

// liveLabel is the live login's recorded identity: ~/.claude.json's
// oauthAccount (the CLAUDE_CONFIG_DIR's, when one is set).
type liveLabel struct {
	Email, Org, UUID string
}

// readLiveLabel reads the live label leniently: an absent or unreadable config
// is an unlabelled login, not an error.
func readLiveLabel() liveLabel {
	cfg, err := ccfile.ReadGlobalConfig()
	if err != nil || cfg == nil {
		return liveLabel{}
	}
	acct, _ := cfg["oauthAccount"].(map[string]any)
	return liveLabel{
		Email: str(acct["emailAddress"]),
		Org:   str(acct["organizationUuid"]),
		UUID:  strings.TrimSpace(str(acct["accountUuid"])),
	}
}

// slotNumbers returns the roster's slot numbers in ascending order, skipping
// any non-numeric key.
func slotNumbers(data *store.SequenceData) []int {
	if data == nil {
		return nil
	}
	var out []int
	for k := range data.Accounts {
		if n, err := strconv.Atoi(k); err == nil {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

// decodeRecord decodes one roster record, nil on a malformed one.
func decodeRecord(raw json.RawMessage) map[string]any {
	var rec map[string]any
	if json.Unmarshal(raw, &rec) != nil {
		return nil
	}
	return rec
}

// str coerces a JSON value to a string, "" for null or a non-string.
func str(v any) string {
	s, _ := v.(string)
	return s
}

// fingerprintOf is the one place a credential becomes report material: its
// oauth.CredentialFingerprint (a hash of the refresh token, or of the whole
// blob), nil when there is none. The report never carries the credential.
func fingerprintOf(creds string) *string {
	return oauth.CredentialFingerprint(creds)
}

// deref returns *p, or "" for nil.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
