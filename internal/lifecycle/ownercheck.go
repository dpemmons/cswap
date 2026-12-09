// ownercheck.go — add's passive ownership check (DESIGN A29): before the live
// login is saved into a slot, ask the profile endpoint whose token it is, and
// refuse when the server names an account other than the one ~/.claude.json
// says is logged in.
//
// Extends spec 01§5 (add_account). rejectTokenHeldElsewhere already refuses a
// token another slot stores, but that is an offline comparison: a foreign token
// no slot holds yet (the live login labelled carol while carrying ge's token)
// passes it and lands in carol's slot, and every later switch, usage reading and
// refresh then treats ge's login as carol's. Only the server can say whose token
// it is.
//
// The check is a flag, never a gate on the endpoint's health:
//
//   - The profile call is made BEFORE the roster lock (a network round trip
//     must never hold the lock, spec 04§1.12), against the credential read at
//     that moment.
//   - Only ProfileOK is evidence. Unauthorized, rate-limited and transient
//     answers, an expired access token, an API-key login and a store with no
//     OAuth client all fail OPEN: the add proceeds exactly as before. An
//     outage must never stop a user saving their own login.
//   - The verdict is ownership.Match, so a refusal needs positive evidence (a
//     different email or uuid, or two different orgs); an unrecorded org is
//     tolerated.
//   - Under the lock, where add re-reads the credential it will write, the
//     fingerprint is compared with the one profiled. A verdict binds only to the
//     credential it was made for: a mismatch whose credential has since changed
//     refuses with "re-run" rather than saving bytes nobody checked, because a
//     rotation mid-check is almost always the same foreign login's next
//     generation.
//
// The access token is never refreshed here: an expired one is simply not
// checked. The live credential is Claude Code's, and a refresh would consume the
// generation it holds (DESIGN A29).
//
// The credential checked is the add's Source's (source.go, DESIGN A30): the live
// login for `cswap add`, read at the same moment as before, or `cswap login`'s
// snapshot. The same single profile call also answers AddOptions.
// RefuseUnauthorized: a 401 for an unexpired access token is a login revoked
// before it could be saved, and that caller refuses it. Every refusal names the
// login through the source's wording, so a snapshot is never called "the
// current login".
package lifecycle

import (
	"context"
	"fmt"
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// liveOwner is what the pre-lock profile call learned: the fingerprint of the
// credential it checked, and the owner the server named. The zero value — no
// owner — is "no evidence", and every check against it passes. unauthorized
// records that the server answered 401 for an unexpired access token, which
// only rejectUnauthorized consults (DESIGN A30).
type liveOwner struct {
	fingerprint  string
	owner        *ownership.Identity
	unauthorized bool
}

// profileSourceOwner reads the source's credential and asks the profile
// endpoint who owns its access token. Must not be called with any lock held.
// Every outcome other than ProfileOK returns no owner (fail open); a 401 is
// additionally recorded for rejectUnauthorized.
func profileSourceOwner(s *store.Store, src Source) liveOwner {
	if s.OAuth == nil {
		return liveOwner{}
	}
	live, err := src.Credential()
	if err != nil || live == "" {
		// The locked read reports the failure properly; there is nothing to
		// check here.
		return liveOwner{}
	}
	data := oauth.ExtractOAuthData(live)
	if data == nil {
		return liveOwner{} // an API key or unparseable bytes; rejected or saved as before
	}
	accessToken, _ := data["accessToken"].(string)
	if accessToken == "" {
		return liveOwner{}
	}
	if oauth.IsOAuthTokenExpired(data["expiresAt"], s.Clk.Now()) {
		// Never refreshed: the server would answer 401, and a refresh would
		// rotate Claude Code's own login.
		return liveOwner{}
	}
	fp := oauth.CredentialFingerprint(live)
	if fp == nil {
		return liveOwner{}
	}
	res := s.OAuth.ProfileDetailed(context.Background(), accessToken)
	if res.Status != oauth.ProfileOK {
		if s.Log != nil {
			s.Log.Debugf("Live login owner check skipped: profile %s %s", res.Status, res.Detail)
		}
		return liveOwner{fingerprint: *fp, unauthorized: res.Status == oauth.ProfileUnauthorized}
	}
	return liveOwner{
		fingerprint: *fp,
		owner:       &ownership.Identity{Email: res.Email, Org: res.OrgUUID, UUID: res.AccountUUID},
	}
}

// rejectUnauthorized refuses a login whose unexpired access token the profile
// endpoint answered 401 for: the server no longer accepts it, so it was
// revoked (signed out) before it could be saved, and storing it would file a
// dead login under email (AddOptions.RefuseUnauthorized, DESIGN A30). Only a
// 401 for a token that was actually profiled counts; an expired token, an
// outage, a rate limit and a store with no OAuth client all proceed.
func (lo liveOwner) rejectUnauthorized(email string, w addWording) error {
	if !lo.unauthorized {
		return nil
	}
	return cerr.Validation("The server rejected %s's access token as unauthorized: the login for %s "+
		"was revoked or signed out before it could be saved. Nothing was saved; %s.",
		w.subject, email, fmt.Sprintf(w.retryAs, email))
}

// reject refuses to save creds under email when the verified owner is a
// different account. configText is the source's config text read under the
// lock, whose oauthAccount supplies the label's org and account uuid. It
// returns nil when there is no verified owner, when the owner matches or the
// comparison is inconclusive, and when the credential changed since a matching
// verdict. w names the login in the refusal.
func (lo liveOwner) reject(creds, email, configText string, w addWording) error {
	if lo.owner == nil {
		return nil
	}
	accountUUID, orgUUID, _ := parseOAuthConfig(configText)
	label := ownership.Identity{Email: email, Org: orgUUID, UUID: accountUUID}
	res := ownership.Match(label, *lo.owner)
	if res.Verdict != ownership.Mismatched {
		return nil
	}
	if fp := oauth.CredentialFingerprint(creds); fp == nil || *fp != lo.fingerprint {
		return cerr.Validation("%s says it is %s, but its token belonged to %s when it "+
			"was checked a moment ago, and the login has changed since. Nothing was saved. Re-run the "+
			"command so the login that is there now is checked.",
			capitalize(w.subject), describeIdentity(label), describeIdentity(*lo.owner))
	}
	return cerr.Validation("%s's token belongs to %s, but %s says it is "+
		"%s (%s). Saving it would file that account's token under %s's name, so nothing was saved. "+
		"%s; 'cswap doctor' shows which account each slot's token belongs to.",
		capitalize(w.subject), describeIdentity(*lo.owner), w.subject, describeIdentity(label),
		strings.Join(res.Notes, ", "), email, capitalize(fmt.Sprintf(w.retryAs, email)))
}

// verifies reports whether the pre-lock profile call is positive evidence that
// creds is email's own login: an owner was verified, for exactly these bytes
// (the fingerprint profiled), and ownership.Match calls it Matched to the label
// (email, and configText's org and account uuid). It is the evidence that lets
// an add re-land a set-aside slot's own credential (rejectSetAsideRelanding).
func (lo liveOwner) verifies(creds, email, configText string) bool {
	if lo.owner == nil {
		return false
	}
	if fp := oauth.CredentialFingerprint(creds); fp == nil || *fp != lo.fingerprint {
		return false
	}
	accountUUID, orgUUID, _ := parseOAuthConfig(configText)
	label := ownership.Identity{Email: email, Org: orgUUID, UUID: accountUUID}
	return ownership.Match(label, *lo.owner).Verdict == ownership.Matched
}

// describeIdentity names an identity for a refusal: its email, plus the
// organization when one is recorded, so two logins that differ only by org are
// still told apart.
func describeIdentity(id ownership.Identity) string {
	name := id.Email
	if name == "" {
		name = "an unnamed account"
	}
	if id.Org != "" {
		name += " (organization " + id.Org + ")"
	}
	return name
}
