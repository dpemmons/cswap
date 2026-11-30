// Package doctor is `cswap doctor` (DESIGN A29): it finds the stored and live
// credentials whose label names the wrong account, and reports them.
//
// Two incidents shaped it. A login can be labelled as one account while
// holding another's token (Claude Code's identity in ~/.claude.json and the
// token beside it disagree), and every later switch then saves that token under
// the wrong slot's name, until several slots hold one account's token. Nothing
// offline can say which label is right: a slot's email is self-reported. What
// is provable offline is that two holders share a token (oauth's fingerprint),
// and what settles the owner is the profile endpoint asked with the token
// itself. Doctor combines the two:
//
//  1. Offline grouping. The live login and every slot backup are grouped by
//     credential fingerprint (ownership.Groups). A group whose holders carry
//     two or more labels is a shared-token finding on its own.
//  2. One profile call per group, made with an unexpired access token from the
//     group — the live login's first, so the live login is always checked
//     whenever its token is fresh, whether or not anything shares it. The
//     answer applies to every member: one fingerprint is one lineage, one
//     owner.
//  3. Only oauth.ProfileOK is evidence. A rate limit, a timeout, a 401, an
//     expired token: each leaves the group "unverified", and nothing
//     unverified is ever a live-mislabelled or foreign-token finding.
//  4. Each holder's label is judged against the owner with ownership.Match, so
//     a mismatch needs positive evidence; an unrecorded org or an add-token
//     placeholder email is inconclusive, never wrong.
//
// Doctor refreshes nothing by default (a refresh consumes the generation every
// other holder of the lineage relies on, and the live one is Claude Code's) and
// never writes the live credential. --refresh (refresh.go) opts into refreshing
// a token nothing else could verify — never the live one, only a fingerprint
// nobody else holds, persisted where it came from before it is used. Without
// --fix nothing else is changed and no lock is taken. With --fix (fix.go) it
// relabels a mislabelled live login, adopts a verified login into a slot
// holding the wrong or a dead token (adopt.go: macOS, --keychain), and sets
// aside every other slot verified to hold another account's token, each repair
// in its own lock scope and only on a ProfileOK verdict, then reports what
// remains. --keychain (keychain.go) scans the allowlisted per-directory Claude
// Code logins in the macOS Keychain; --prune-keychain deletes the ones adopted.
// The report carries fingerprints only, never a token.
package doctor

import (
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// SchemaVersion is the doctor JSON document's schemaVersion (DESIGN A29,
// Output).
const SchemaVersion = 1

// ExitFindings is the process exit status when actionable findings remain
// (DESIGN A29: 0 none, 1 handled error, 2 usage, 4 findings).
const ExitFindings = 4

// Finding kinds (DESIGN A29, Output). The last two come from the --keychain
// scan's adoption plan (adopt.go).
const (
	KindLiveMislabelled   = "live-mislabelled"
	KindForeignToken      = "foreign-token"
	KindSharedToken       = "shared-token"
	KindOrphanLogin       = "orphan-login"
	KindAmbiguousAdoption = "ambiguous-adoption"
)

// Verdicts a holder can carry. Only match, mismatch and inconclusive come from a
// profile answer; unverified means no answer was had, and Reason says why.
const (
	VerdictMatch        = "match"
	VerdictMismatch     = "mismatch"
	VerdictInconclusive = "inconclusive"
	VerdictUnverified   = "unverified"
)

// Reasons an unverified holder carries besides the profile outcomes
// ("unauthorized", "rate_limited", "transient": oauth.ProfileStatus.String()).
const (
	// ReasonExpired: no holder of the token has an unexpired access token,
	// and doctor did not refresh it (it refreshes only under --refresh, and
	// then only an eligible holder: refresh.go).
	ReasonExpired = "expired"
	// ReasonTokenDead: under --refresh the server rejected the token's
	// refresh token (invalid_grant), or the usage store already held the slot
	// dead. The holder needs a fresh login; a slot so judged is an adoption
	// target (adopt.go).
	ReasonTokenDead = "token dead"
	// ReasonNoCredential: nothing is stored.
	ReasonNoCredential = "no credential"
	// ReasonNoOAuthToken: the credential carries no OAuth access token (an API
	// key, or an unparseable blob), so there is nothing to ask the profile
	// endpoint with.
	ReasonNoOAuthToken = "no OAuth token"
	// ReasonKeychainUnreadable: the live login only, on macOS: Claude Code's
	// Keychain item could not be read (a timeout, a locked or denied
	// Keychain), so the live login is unknown. The plaintext file is not used
	// in its place; it is not what Claude Code reads while the item exists.
	ReasonKeychainUnreadable = "keychain unreadable"
)

// Options are the command's flags. Fix runs the repairs (fix.go). Keychain
// scans the macOS Keychain for orphaned per-directory logins (keychain.go) and
// enables adoption (adopt.go); off macOS it adds a "not applicable" notice.
// Refresh opts into refreshing an otherwise unverifiable token (refresh.go).
// PruneKeychain, with Fix and Keychain, deletes the Keychain logins adopted
// this run.
type Options struct {
	Fix           bool
	Keychain      bool
	Refresh       bool
	PruneKeychain bool
}

// Report is the doctor JSON document (DESIGN A29, Output), one indent-2
// document on stdout. Every slice is non-nil so it serialises as [] — repairs
// in particular is present and empty in report mode unless --refresh
// refreshed something. Fix is whether --fix ran; KeychainScanned whether the
// --keychain scan ran.
// After a --fix run that applied a repair, Live, Slots, Findings and OK
// describe the state after the repairs: what remains.
type Report struct {
	SchemaVersion   int       `json:"schemaVersion"`
	Platform        string    `json:"platform"`
	Fix             bool      `json:"fix"`
	KeychainScanned bool      `json:"keychainScanned"`
	Live            Live      `json:"live"`
	Slots           []Slot    `json:"slots"`
	Findings        []Finding `json:"findings"`
	Orphans         []Orphan  `json:"orphans"`
	Repairs         []Repair  `json:"repairs"`
	// Notices are the run's own remarks (a flag that cannot act here, a
	// shadow credentials file that disagrees with the Keychain item or could
	// not be read, Claude Code's Keychain item that could not be read, the
	// hint to scan the Keychain, a Keychain login that could not be read). Not
	// findings: they never change the exit status.
	Notices []string `json:"notices"`
	OK      bool     `json:"ok"`
}

// Live is the live login: Claude Code's credential and the label its config
// gives it.
type Live struct {
	LabelEmail string `json:"labelEmail"`
	LabelOrg   string `json:"labelOrg"`
	// Slot is the managed slot carrying the live label (the first, when a bad
	// add left several), or null when the login is unmanaged.
	Slot *int `json:"slot"`
	// Fingerprint is the live credential's oauth.CredentialFingerprint, null
	// when there is no live credential.
	Fingerprint *string `json:"fingerprint"`
	Owner       *Owner  `json:"owner,omitempty"`
	Verdict     string  `json:"verdict"`
	Reason      string  `json:"reason,omitempty"`
	// ConfigDir is set when CLAUDE_CONFIG_DIR names a custom directory: the
	// live login inspected is that directory's, not the default one.
	ConfigDir string `json:"configDir,omitempty"`
	// ShadowFingerprint is set on macOS when the plaintext .credentials.json
	// holds a different credential from the Keychain item Claude Code reads.
	ShadowFingerprint string `json:"shadowFingerprint,omitempty"`
}

// Owner is the account a profile answer says a token belongs to.
type Owner struct {
	Email   string `json:"email"`
	Org     string `json:"org"`
	OrgName string `json:"orgName,omitempty"`
	UUID    string `json:"uuid"`
}

// Slot is one roster slot's stored credential and the verdict on it.
type Slot struct {
	Number      int     `json:"number"`
	Email       string  `json:"email"`
	Fingerprint *string `json:"fingerprint"`
	Verdict     string  `json:"verdict"`
	Reason      string  `json:"reason,omitempty"`
	Owner       *Owner  `json:"owner,omitempty"`
	// SharedWith names the other holders of this slot's fingerprint: slot
	// numbers, and "live" for the live login.
	SharedWith []string        `json:"sharedWith,omitempty"`
	SetAside   *store.SetAside `json:"setAside,omitempty"`
}

// Finding is one actionable problem. Slots lists the slots it concerns; Live
// marks the live login's part in it.
type Finding struct {
	Kind        string   `json:"kind"`
	Slots       []int    `json:"slots"`
	Live        bool     `json:"live,omitempty"`
	Fingerprint string   `json:"fingerprint"`
	Owner       *Owner   `json:"owner,omitempty"`
	Evidence    Evidence `json:"evidence"`
	Remedy      string   `json:"remedy"`
}

// Evidence is what a finding rests on: Via "profile" (the endpoint answered
// for the token) or "fingerprint" (an offline fact), and Outcome, the profile
// outcome for the token's group ("ok", "rate_limited", ..., or "expired" /
// "no OAuth token" when no call could be made).
type Evidence struct {
	Via         string   `json:"via"`
	Outcome     string   `json:"outcome"`
	RetryAfterS *float64 `json:"retryAfterS,omitempty"`
}

// Orphan is one per-directory Claude Code login the --keychain scan read: an
// item under "Claude Code-credentials-<8 hex>" that is neither a cswap session
// profile's nor the current CLAUDE_CONFIG_DIR's. Verdict is one of the Orphan*
// constants; Reason says why an unverified one is; CandidateSlots are the
// slots verified to hold the wrong (or a dead) token whose label the login's
// owner strictly matches (ownership.Adoptable). Created and Modified are the
// Keychain's stamps ("20261127185518Z"), omitted when unknown.
type Orphan struct {
	Service        string `json:"service"`
	Fingerprint    string `json:"fingerprint"`
	Owner          *Owner `json:"owner,omitempty"`
	Verdict        string `json:"verdict"`
	Reason         string `json:"reason,omitempty"`
	CandidateSlots []int  `json:"candidateSlots"`
	Created        string `json:"created,omitempty"`
	Modified       string `json:"modified,omitempty"`
}

// Orphan verdicts.
const (
	// OrphanAdoptable: the login is the one candidate of exactly one slot, and
	// that slot its one candidate; --fix --keychain adopts it.
	OrphanAdoptable = "adoptable"
	// OrphanAmbiguous: the login suits several slots, or a slot it suits has
	// another candidate too; nothing is adopted.
	OrphanAmbiguous = "ambiguous"
	// OrphanNoTarget: the login is verified, but no slot needing a login is
	// labelled as its owner (the owner's slot is healthy, or there is none).
	OrphanNoTarget = "no-target"
	// OrphanHeld: a slot, the live login or another Keychain login holds the
	// same token, so it is no adoption candidate (an adopted login reads so
	// afterwards).
	OrphanHeld = "held"
	// OrphanUnverified: no profile answer for its token (Reason says why).
	OrphanUnverified = VerdictUnverified
)

// Repair is one change doctor made, refused or failed to make: Kind is one of
// the Repair* kinds, Result RepairApplied, RepairRefused (nothing was changed,
// Detail says why) or RepairFailed. Slot is the slot acted on — the owner's
// slot for a relabel — or 0 when there is none; Service names the Keychain
// login an adopt, prune or refresh acted on.
type Repair struct {
	Kind    string `json:"kind"`
	Slot    int    `json:"slot"`
	Service string `json:"service,omitempty"`
	Result  string `json:"result"`
	Detail  string `json:"detail"`
}

// ExitCode is the report's process exit status: ExitFindings while any
// actionable finding remains, else 0. Unverified and already-set-aside slots
// are listed in the report but never become findings, so they never fail it.
func (r *Report) ExitCode() int {
	if r.OK {
		return 0
	}
	return ExitFindings
}
