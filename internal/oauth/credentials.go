// Credential-shape helpers: OAuth-payload extraction, access-token extraction,
// near-expiry test, the login hard-expiry accessor, and the debug token-status
// summary.
//
// Implements spec 04§1.3 (extract_access_token), 04§1.4 (extract_oauth_data),
// 04§1.6 (is_oauth_token_expired), 04§1.13 (build_token_status). Credentials
// are a JSON string whose top-level object may carry a claudeAiOauth object
// (04§1.2); expiresAt is epoch milliseconds (04§7.3). The login hard expiry
// (claudeAiOauth.refreshTokenExpiresAt, also epoch milliseconds; DESIGN A30) is
// a Go-side addition: a login dies at that instant whatever refreshing does.

package oauth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

// decodeCredsMap parses a credentials JSON string into a map using json.Number
// (preserving int-vs-float), returning nil,false when the payload is not a JSON
// object.
func decodeCredsMap(creds string) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader([]byte(creds)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

// ExtractOAuthData returns the claudeAiOauth object from a credentials JSON
// string, or nil. Returns nil on invalid JSON, a non-object payload, or a
// missing/non-object claudeAiOauth (04§1.4 — guarding data being a dict before
// the .get chain, as the spec instructs for the Go port).
func ExtractOAuthData(creds string) map[string]any {
	m, ok := decodeCredsMap(creds)
	if !ok {
		return nil
	}
	oauth, ok := m["claudeAiOauth"].(map[string]any)
	if !ok {
		return nil
	}
	return oauth
}

// ExtractAccessToken returns the OAuth access token from a credentials JSON
// string, or "" when absent/invalid (04§1.3). "" mirrors Python's None for the
// callers' `if not access_token` checks.
func ExtractAccessToken(creds string) string {
	oauth := ExtractOAuthData(creds)
	if oauth == nil {
		return ""
	}
	tok, _ := oauth["accessToken"].(string)
	return tok
}

// IsOAuthTokenExpired reports whether a token expires within the next 5 minutes.
// expiresAt is epoch milliseconds; a non-numeric value is treated as
// not-expired (unknown expiry), matching 04§1.6. now is injected for testing.
func IsOAuthTokenExpired(expiresAt any, now time.Time) bool {
	ms, ok := numFloat(expiresAt)
	if !ok {
		return false
	}
	nowMs := now.UnixMilli()
	return nowMs+OAuthExpiryBufferMS >= int64(ms)
}

// BuildTokenStatus returns a short debug summary of stored OAuth token state,
// or ok=false when the credential carries no OAuth data (04§1.13). now is
// injected for testing.
func BuildTokenStatus(creds string, now time.Time) (string, bool) {
	oauth := ExtractOAuthData(creds)
	if oauth == nil {
		return "", false
	}
	refreshStr := "no"
	if truthyStr(oauth["refreshToken"]) {
		refreshStr = "yes"
	}
	login := loginStatusSuffix(oauth, now)
	expiresAt := oauth["expiresAt"]
	ms, ok := numFloat(expiresAt)
	if !ok {
		return fmt.Sprintf("oauth: unknown expiry, refresh token %s%s", refreshStr, login), true
	}
	expiresUTC := time.UnixMilli(int64(ms)).UTC()
	state := "fresh"
	if IsOAuthTokenExpired(expiresAt, now) {
		state = "expired"
	}
	countdown, clock := formatResetAt(expiresUTC, now)
	return fmt.Sprintf(
		"oauth: %s, refresh token %s, expires %s in %s%s",
		state, refreshStr, clock, countdown, login,
	), true
}

// loginStatusSuffix is BuildTokenStatus's login hard-expiry clause (DESIGN
// A30): ", login expires <clock> in <countdown>" before the expiry, ", login
// expired <clock> (<age> ago)" once LoginExpiredAt holds, and "" when the
// expiry is unknown — so a credential without the field keeps its line exactly.
// The past tense has its own wording because formatResetAt clamps a negative
// countdown to 0m.
func loginStatusSuffix(oauth map[string]any, now time.Time) string {
	exp, ok := refreshTokenExpiry(oauth)
	if !ok {
		return ""
	}
	clock := resetClockString(exp, now)
	if LoginExpiredAt(exp, now) {
		return fmt.Sprintf(", login expired %s (%s ago)", clock, LoginCountdown(now.Sub(exp)))
	}
	countdown, _ := formatResetAt(exp, now)
	return fmt.Sprintf(", login expires %s in %s", clock, countdown)
}

// LoginExpirySlack is how long past refreshTokenExpiresAt a login is still
// given the benefit of the doubt before LoginExpired calls it dead (DESIGN
// A30): it absorbs modest clock skew between this host and the issuer, so a
// slow-to-die login is never sentinelled the instant its clock reads expiry.
const LoginExpirySlack = 2 * time.Minute

// minLoginExpiryMS and maxLoginExpiryMS bound a believable millisecond-epoch
// refreshTokenExpiresAt. Below 1e12 (2001-09-09 in milliseconds) the value is
// read as a seconds epoch, which Claude Code does not write, and so as garbage;
// above 1e14 (year 5138) it is garbage too, and would overflow the int64
// conversion besides. Either way the expiry is unknown, never "expired".
const (
	minLoginExpiryMS = 1e12
	maxLoginExpiryMS = 1e14
)

// RefreshTokenExpiresAt returns the login's hard expiry — the credential's
// claudeAiOauth.refreshTokenExpiresAt, epoch milliseconds — and ok=true only
// when it is known (DESIGN A30). Unknown is: no OAuth data, the key absent, a
// non-numeric (string, bool, null) value, zero or negative, a seconds-epoch
// value (below 1e12), or one past year 5138. Refreshing an access token does
// not move this instant; only a new login does.
func RefreshTokenExpiresAt(creds string) (time.Time, bool) {
	oauth := ExtractOAuthData(creds)
	if oauth == nil {
		return time.Time{}, false
	}
	return refreshTokenExpiry(oauth)
}

// refreshTokenExpiry is RefreshTokenExpiresAt over an already-extracted
// claudeAiOauth object.
func refreshTokenExpiry(oauth map[string]any) (time.Time, bool) {
	ms, ok := numFloat(oauth["refreshTokenExpiresAt"])
	if !ok || ms < minLoginExpiryMS || ms > maxLoginExpiryMS {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(ms)).UTC(), true
}

// LoginExpired reports whether the credential's login is past its hard expiry:
// now ≥ refreshTokenExpiresAt + LoginExpirySlack (DESIGN A30). An unknown
// expiry is never expired, so a credential without the field keeps today's
// behaviour exactly.
func LoginExpired(creds string, now time.Time) bool {
	exp, ok := RefreshTokenExpiresAt(creds)
	return ok && LoginExpiredAt(exp, now)
}

// LoginExpiredAt is LoginExpired's rule over an already-known expiry — the one
// place the slack is applied, so every surface (list marker, token status, the
// derived relogin sentinel) agrees on the instant a login turns expired.
func LoginExpiredAt(expiresAt, now time.Time) bool {
	return !now.Before(expiresAt.Add(LoginExpirySlack))
}

// LoginCountdown renders a login-expiry distance as one coarse unit, floored:
// "4d" from a day up, "5h" from an hour, "12m" from a minute, and "<1m" below
// that (negative durations included). Both tenses use it: "login expires in
// 4d", "login expired 2d ago" (DESIGN A30).
func LoginCountdown(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd", int64(d/(24*time.Hour)))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", int64(d/time.Hour))
	case d >= time.Minute:
		return fmt.Sprintf("%dm", int64(d/time.Minute))
	default:
		return "<1m"
	}
}
