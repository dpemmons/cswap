// source.go — where an add's login comes from (DESIGN A30): the live login
// `cswap add` has always captured, or a snapshot of a login made elsewhere,
// which `cswap login` reads from its throwaway profile.
//
// The Source is consulted at exactly the points add always read the live login:
// Identity once, before anything else; Credential for the owner check before
// the lock and again under the lock where the bytes to be written are read;
// ConfigText under the lock beside it. The live source reads the files at each
// call, so `cswap add` behaves — and binds the A29 owner verdict to the
// credential re-read under the lock — exactly as before. A snapshot returns the
// same bytes every time, so what was confirmed is exactly what is stored.
package lifecycle

import (
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// Source supplies the login an add stores (DESIGN A30).
type Source interface {
	// Identity is the login's composite identity: the oauthAccount email and
	// organizationUuid ("" for a personal account). ok is false when the login
	// carries no identity, which add refuses as a ConfigError.
	Identity() (email, orgUUID string, ok bool)
	// Credential is the credential blob to store. An error is returned as-is,
	// so it must already be a cerr domain error.
	Credential() (string, error)
	// ConfigText is the Claude config text to store as the slot's config
	// backup; its oauthAccount supplies the record's uuid and org fields.
	ConfigText() (string, error)
}

// LiveSource is the live Claude login: ~/.claude.json (or the honoured
// CLAUDE_CONFIG_DIR's config) for identity and config, and Claude Code's active
// credential. Every call re-reads, exactly as `cswap add` always has.
func LiveSource(s *store.Store) Source { return liveSource{s: s} }

type liveSource struct{ s *store.Store }

func (l liveSource) Identity() (string, string, bool) { return l.s.GetCurrentAccount() }
func (l liveSource) Credential() (string, error)      { return readActiveCredential(l.s) }
func (l liveSource) ConfigText() (string, error)      { return readLiveConfigText() }

// SnapshotSource is a login read once, elsewhere — `cswap login`'s throwaway
// profile (DESIGN A30). It returns the same bytes on every call, so the owner
// check, the identity the user confirmed and the bytes written are one login.
// email and orgUUID must be the identity parsed from configText.
type SnapshotSource struct {
	email, orgUUID string
	creds          string
	configText     string
}

// NewSnapshotSource builds a SnapshotSource. The values are copied in and
// cannot change afterwards.
func NewSnapshotSource(email, orgUUID, creds, configText string) SnapshotSource {
	return SnapshotSource{email: email, orgUUID: orgUUID, creds: creds, configText: configText}
}

// Identity reports the snapshot's identity; ok is false when it has no email.
func (n SnapshotSource) Identity() (string, string, bool) {
	return n.email, n.orgUUID, n.email != ""
}

// Credential returns the snapshot's credential, refusing an empty one.
func (n SnapshotSource) Credential() (string, error) {
	if n.creds == "" {
		return "", cerr.CredentialRead("No credentials found for the new login")
	}
	return n.creds, nil
}

// ConfigText returns the snapshot's config text, refusing an empty one.
func (n SnapshotSource) ConfigText() (string, error) {
	if n.configText == "" {
		return "", cerr.Config("The new login has no Claude config")
	}
	return n.configText, nil
}

// addWording is how add's refusals name the login they refuse. The live
// wording is the text `cswap add` has always printed, byte for byte; a
// snapshot is not "the current login" — the live login is untouched and may be
// a different account entirely — so it gets its own nouns and remedies.
type addWording struct {
	// subject names the login: "the current login" / "the new login".
	subject string
	// pair names its two halves in the token-clash refusal.
	pair string
	// retryAs is the remedy for "sign in as this account instead", with one
	// %s for the email; lower-case, capitalized where it starts a sentence.
	retryAs string
	// readdAs is the remedy for "the other slot is the wrong one", with one %s
	// for that slot's email.
	readdAs string
	// noIdentity is the refusal when the login carries no identity.
	noIdentity string
	// apiKey is the refusal for an API-key login.
	apiKey string
}

var (
	liveWording = addWording{
		subject:    "the current login",
		pair:       "the current credential and account details",
		retryAs:    "log in again as %s and retry",
		readdAs:    "log in as %s and re-add it",
		noIdentity: "No active Claude account found. Please log in first.",
		apiKey:     "Active login is an API-key account. Add it with 'cswap --add-token sk-ant-api...' instead of --add-account.",
	}
	snapshotWording = addWording{
		subject:    "the new login",
		pair:       "the new login's credential and account details",
		retryAs:    "run 'cswap login' again and sign in as %s",
		readdAs:    "sign in as %s with 'cswap login'",
		noIdentity: "The new login carries no account identity (no oauthAccount email). Nothing was saved.",
		apiKey:     "The new login is an API-key account. Add it with 'cswap add-token' instead.",
	}
)

// wordingFor picks the refusal wording for a source: a snapshot is named "the
// new login"; the live source, and any other implementation, keeps `cswap
// add`'s wording.
func wordingFor(src Source) addWording {
	switch src.(type) {
	case SnapshotSource, *SnapshotSource:
		return snapshotWording
	default:
		return liveWording
	}
}

// capitalize upper-cases the first byte of an ASCII sentence fragment.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
