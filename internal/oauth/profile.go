// Typed profile resolution: ProfileDetailed, the ownership oracle behind
// `cswap doctor` (DESIGN A29).
//
// Extends spec 04§1.12 (fetch_oauth_profile). Profile collapses every failure
// into nil, so a caller cannot tell a dead token from a rate limit from a
// network blip; doctor must, because only a real answer from the server may
// ever move a slot. ProfileDetailed therefore classifies the round trip into
// four outcomes, and only ProfileOK carries an identity:
//
//   - ProfileOK: HTTP 2xx with a decodable body carrying a non-blank
//     account.uuid. The only outcome that is evidence about the token's owner.
//   - ProfileUnauthorized: HTTP 401. The access token was rejected (expired or
//     revoked); it says nothing about whose token it is.
//   - ProfileRateLimited: HTTP 429, with the server Retry-After when present.
//   - ProfileTransient: everything else (timeout, network error, any other
//     HTTP status including 403, an undecodable body, a body without
//     account.uuid). Detail names which.
//
// The status code decides, never the body: a 401 or 429 whose body happens to
// look like a profile is still not an answer.
//
// The request carries the same headers as Profile and no anthropic-beta header.
// Measured 2026-11-29: /api/oauth/profile returns 200 with and without
// oauth-2025-04-20, so none is sent (DESIGN A29 lead decision 6). Response
// shape at that measurement: account.{uuid, email, ...},
// organization.{uuid, name, ...}; organization.uuid is present for a personal
// account too.
//
// ProfileDetailed logs failures at DEBUG only. In particular a 401 does not
// emit Profile's "proceeding without identity" WARNING: doctor reports the
// outcome itself, and that warning describes the switch path's fail-open
// behaviour, which doctor does not have.

package oauth

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ProfileStatus classifies a ProfileDetailed round trip. The zero value is
// ProfileTransient, so an unset result is never mistaken for an answer.
type ProfileStatus int

const (
	// ProfileTransient: no answer (timeout, network, other HTTP status, bad
	// body). Retry later; never evidence.
	ProfileTransient ProfileStatus = iota
	// ProfileOK: the server identified the token's owner.
	ProfileOK
	// ProfileUnauthorized: HTTP 401, the access token was rejected.
	ProfileUnauthorized
	// ProfileRateLimited: HTTP 429; ProfileResult.RetryAfterS may be set.
	ProfileRateLimited
)

// String returns the stable token for a status ("ok", "unauthorized",
// "rate_limited", "transient"), suitable for reports and JSON.
func (s ProfileStatus) String() string {
	switch s {
	case ProfileOK:
		return "ok"
	case ProfileUnauthorized:
		return "unauthorized"
	case ProfileRateLimited:
		return "rate_limited"
	default:
		return "transient"
	}
}

// ProfileResult is the outcome of ProfileDetailed. The identity fields are set
// only when Status is ProfileOK; empty means absent in the response.
type ProfileResult struct {
	Status ProfileStatus

	// AccountUUID is account.uuid, whitespace-trimmed; never blank on
	// ProfileOK.
	AccountUUID string
	// Email is account.email as sent.
	Email string
	// OrgUUID and OrgName are organization.uuid and organization.name as sent.
	OrgUUID string
	OrgName string

	// RetryAfterS is the server Retry-After (seconds form only; see
	// parseRetryAfter) on an HTTP error response, nil when absent.
	RetryAfterS *float64
	// Detail names the failure for non-OK results, using the usage
	// classification tokens: "http-NNN", ErrTimeout, ErrNetwork or
	// ErrBadResponse. "" on ProfileOK, and on a FakeClient result derived
	// from a nil ProfileFn.
	Detail string
}

// Identity returns the result as an *Identity (the shape Profile returns), or
// nil unless Status is ProfileOK.
func (r ProfileResult) Identity() *Identity {
	if r.Status != ProfileOK {
		return nil
	}
	return &Identity{UUID: r.AccountUUID, Email: r.Email, OrgUUID: r.OrgUUID}
}

// ProfileDetailed resolves an access token to its owner and classifies every
// failure (see the file comment). Must not be called while any
// credential/config lock is held.
func (c *HTTPClient) ProfileDetailed(ctx context.Context, accessToken string) ProfileResult {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.ProfileURL, nil)
	if err != nil {
		debugf("OAuth profile fetch failed: %v", err)
		return ProfileResult{Status: ProfileTransient, Detail: ErrNetwork}
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		debugf("OAuth profile fetch failed: %v", err)
		return ProfileResult{Status: ProfileTransient, Detail: transportKind(err)}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		debugf("OAuth profile fetch failed: HTTP %d", resp.StatusCode)
		res := ProfileResult{
			Detail:      fmt.Sprintf("http-%d", resp.StatusCode),
			RetryAfterS: parseRetryAfter(resp.Header.Get("Retry-After")),
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			res.Status = ProfileUnauthorized
		case http.StatusTooManyRequests:
			res.Status = ProfileRateLimited
		default:
			res.Status = ProfileTransient
		}
		return res
	}

	data, err := decodeResponseMapErr(resp.Body)
	if err != nil {
		debugf("OAuth profile fetch failed: undecodable response: %v", err)
		kind := ErrBadResponse
		if isTimeout(err) {
			kind = ErrTimeout
		}
		return ProfileResult{Status: ProfileTransient, Detail: kind}
	}
	account, ok := data["account"].(map[string]any)
	if !ok {
		debugf("OAuth profile response missing account object")
		return ProfileResult{Status: ProfileTransient, Detail: ErrBadResponse}
	}
	uuid, ok := account["uuid"].(string)
	if !ok || strings.TrimSpace(uuid) == "" {
		debugf("OAuth profile response missing account.uuid")
		return ProfileResult{Status: ProfileTransient, Detail: ErrBadResponse}
	}
	res := ProfileResult{Status: ProfileOK, AccountUUID: strings.TrimSpace(uuid)}
	if email, ok := account["email"].(string); ok {
		res.Email = email
	}
	if org, ok := data["organization"].(map[string]any); ok {
		if ou, ok := org["uuid"].(string); ok {
			res.OrgUUID = ou
		}
		if on, ok := org["name"].(string); ok {
			res.OrgName = on
		}
	}
	return res
}

// transportKind classifies a failed http.Client.Do: ErrTimeout for a deadline
// (the 5s budget or the caller's), else ErrNetwork.
func transportKind(err error) string {
	if isTimeout(err) {
		return ErrTimeout
	}
	return ErrNetwork
}
