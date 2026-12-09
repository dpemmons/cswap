// Package jsonout builds the schema-v1 --json envelope shapes.
//
// Implements spec 08§9 (json_output.py) and 02§10. Field naming is camelCase;
// optional keys (alias, disabled, setAside, freshness fields, resetsAt,
// countdown/clock, loginExpiresAt, usageRateLimited) are omitted when unset. The CLI does the single
// json.MarshalIndent; helpers only build maps.
//
// The countdown/clock recomputation that Python does via oauth.fresh_reset_strings
// is inverted here as a package-level seam (ResetStrings) so jsonout stays a leaf
// with no oauth import; reporting installs the oauth-backed function.
package jsonout

import (
	"math"
	"strconv"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
)

// SchemaVersion is the payload schema version; scripts key off it.
const SchemaVersion = 1

// Usage sentinel strings produced by the collectors (spec 08§9.1).
const (
	UsageNoCredentials       = "no credentials"
	UsageTokenExpired        = "token expired"
	UsageAPIKey              = "api key"
	UsageKeychainUnavailable = "keychain unavailable"
	UsageReloginRequired     = "re-login needed"
	// UsageSetAside is the Go-side sentinel for an INACTIVE slot carrying the
	// roster's setAside key (DESIGN A29): its stored credential holds another
	// account's token, so it is never fetched. usageStatus "set_aside".
	UsageSetAside = "set aside"
	// UsageSharedToken is the Go-side sentinel for an INACTIVE slot whose
	// credential the live login or a differently-labelled slot also holds
	// (DESIGN A29): derived, never persisted, and never fetched or refreshed.
	// usageStatus "shared_token".
	UsageSharedToken = "shared token"
)

// FreshReset recomputes (countdown, clock) for a usage window map, or ok=false
// when unknown. Its shape matches oauth.fresh_reset_strings(window dict).
type FreshReset func(window map[string]any) (countdown, clock string, ok bool)

// ResetStrings, when non-nil, is used to (re)compute a window's countdown/clock
// at serialization time. reporting sets it to the oauth-backed implementation.
// When nil, windowCell falls back to the window's cached clock/countdown.
var ResetStrings FreshReset

// windowCell returns the (countdown, clock) for a window, preferring the
// installed ResetStrings seam and otherwise falling back to the cached strings
// (matching the "else clock in window" branch of fresh_reset_strings).
func windowCell(w map[string]any) (string, string, bool) {
	if ResetStrings != nil {
		return ResetStrings(w)
	}
	if clk, ok := w["clock"].(string); ok {
		cd, ok2 := w["countdown"].(string)
		if !ok2 || cd == "" {
			cd = "?"
		}
		return cd, clk, true
	}
	return "", "", false
}

// WindowToJSON projects a 5h/7d usage window, preserving raw resetsAt and
// recomputing countdown/clock.
func WindowToJSON(entry map[string]any) map[string]any {
	out := map[string]any{"pct": entry["pct"]}
	if ra, ok := entry["resets_at"]; ok {
		out["resetsAt"] = ra
	}
	if cd, clk, ok := windowCell(entry); ok {
		out["countdown"] = cd
		out["clock"] = clk
	}
	return out
}

// ScopedWindowToJSON projects a per-model scoped weekly window, carrying its name.
func ScopedWindowToJSON(entry map[string]any) map[string]any {
	out := WindowToJSON(entry)
	out["name"] = entry["name"]
	return out
}

// UsageToJSON converts the internal usage map to its camelCase JSON projection.
// Sub-keys are emitted only when present in the source.
func UsageToJSON(usage map[string]any) map[string]any {
	out := map[string]any{}
	if fh, ok := usage["five_hour"].(map[string]any); ok {
		out["fiveHour"] = WindowToJSON(fh)
	}
	if sd, ok := usage["seven_day"].(map[string]any); ok {
		out["sevenDay"] = WindowToJSON(sd)
	}
	if spend, ok := usage["spend"].(map[string]any); ok {
		spendOut := map[string]any{
			"used":     spend["used"],
			"limit":    spend["limit"],
			"pct":      spend["pct"],
			"currency": spend["currency"],
		}
		if ra, ok := spend["resets_at"]; ok {
			spendOut["resetsAt"] = ra
		}
		if cd, clk, ok := windowCell(spend); ok {
			spendOut["countdown"] = cd
			spendOut["clock"] = clk
		}
		out["spend"] = spendOut
	}
	if scoped, ok := usage["scoped"].([]any); ok {
		projected := make([]any, 0, len(scoped))
		for _, w := range scoped {
			if wm, ok := w.(map[string]any); ok {
				projected = append(projected, ScopedWindowToJSON(wm))
			}
		}
		out["scoped"] = projected
	}
	return out
}

// UsageFields maps a collected usage entry to (usageStatus, usage|nil). The entry
// is a usage map, one of the sentinel strings, another string, or nil.
func UsageFields(entry any) (string, map[string]any) {
	switch v := entry.(type) {
	case map[string]any:
		return "ok", UsageToJSON(v)
	case string:
		switch v {
		case UsageTokenExpired:
			return "token_expired", nil
		case UsageAPIKey:
			return "api_key", nil
		case UsageKeychainUnavailable:
			return "keychain_unavailable", nil
		case UsageReloginRequired:
			return "relogin_required", nil
		case UsageSetAside:
			return "set_aside", nil
		case UsageSharedToken:
			return "shared_token", nil
		default:
			return "no_credentials", nil
		}
	default:
		return "unavailable", nil
	}
}

// AtLimitFields returns the additive at-limit fields to merge into a list row or
// the status active-account object. Following the optional-key discipline
// (schemaVersion 1 is additive), both "atLimit" and "limitingWindows" are
// present only when atLimit is true and are OMITTED entirely otherwise —
// usageStatus and every existing field are untouched. limitingWindows carries
// each relevant window at/over its limit, in RelevantWindows order.
func AtLimitFields(atLimit bool, limitingWindows []string) map[string]any {
	if !atLimit {
		return map[string]any{}
	}
	windows := limitingWindows
	if windows == nil {
		windows = []string{}
	}
	return map[string]any{
		"atLimit":         true,
		"limitingWindows": windows,
	}
}

// RateLimitFields returns the additive usageRateLimited field to merge into a
// list row or the status active-account object (DESIGN A31): present, as true,
// only when the usage endpoint refused the account's most recent recorded fetch
// with http-429, and OMITTED otherwise (schemaVersion 1 is additive). It says
// why the reading is old, whatever usageStatus says; usageStatus and usage are
// untouched. No retry time and no estimate are emitted: the server's window is
// not when a later unattended read would fetch, and an estimate is not a
// measurement.
func RateLimitFields(rateLimited bool) map[string]any {
	if !rateLimited {
		return map[string]any{}
	}
	return map[string]any{"usageRateLimited": true}
}

// AccountRef is a minimal account reference used for switch from/to. number may
// be nil (unmanaged live account).
func AccountRef(number *int, email string) map[string]any {
	return map[string]any{"number": number, "email": email}
}

// UsageFreshnessFields returns the additive usageFetchedAt/usageAgeSeconds fields
// describing how old the served measurement is. Empty when fetchedAt is nil.
func UsageFreshnessFields(fetchedAt *float64, ageS *float64) map[string]any {
	if fetchedAt == nil {
		return map[string]any{}
	}
	fields := map[string]any{
		"usageFetchedAt": isoUTCSeconds(*fetchedAt),
	}
	if ageS != nil {
		fields["usageAgeSeconds"] = round1(*ageS)
	}
	return fields
}

// LoginExpiryFields returns the additive loginExpiresAt field — the login's hard
// expiry (claudeAiOauth.refreshTokenExpiresAt) as an ISO-8601 UTC string at
// seconds precision, the same shape as usageFetchedAt (DESIGN A30). Following
// the optional-key discipline (schemaVersion 1 is additive) the key is present
// only when the expiry is known, and OMITTED when expiresAt is nil; it is
// independent of usage, so a usageless or sentinelled row still carries it.
func LoginExpiryFields(expiresAt *time.Time) map[string]any {
	if expiresAt == nil {
		return map[string]any{}
	}
	return map[string]any{"loginExpiresAt": isoUTCTime(*expiresAt)}
}

// RenewalEstimateFields returns the additive estimatedRenewalAt field — the
// estimated next monthly subscription renewal (DESIGN A33) as an ISO-8601 UTC
// string at seconds precision, the same shape as loginExpiresAt. It is present
// only when an estimate exists and OMITTED when at is nil (schemaVersion 1 is
// additive). Only `cswap list --json` rows carry it.
func RenewalEstimateFields(at *time.Time) map[string]any {
	if at == nil {
		return map[string]any{}
	}
	return map[string]any{"estimatedRenewalAt": isoUTCTime(*at)}
}

// isoUTCTime formats a time as UTC ISO8601 at seconds precision with a Z suffix,
// truncating sub-second precision exactly as isoUTCSeconds floors.
func isoUTCTime(t time.Time) string {
	return isoUTCSeconds(float64(t.Unix()))
}

// isoUTCSeconds formats a Unix-seconds float as UTC ISO8601 at seconds precision
// with a Z suffix (e.g. 2026-01-01T00:00:00Z).
func isoUTCSeconds(unix float64) string {
	sec := int64(math.Floor(unix))
	t := time.Unix(sec, 0).UTC()
	return t.Format("2006-01-02T15:04:05") + "Z"
}

// round1 rounds to one decimal place, matching Python round(x, 1) exactly.
//
// Python's round is banker's rounding (round-half-to-even) applied to the exact
// binary value of the float, not naive half-away-from-zero (math.Round). Because
// most one-decimal literals are not exactly representable, the tie cases usually
// resolve by which side of the midpoint the stored double actually lands on
// (e.g. 0.15 is stored just below 0.15, so it rounds down to 0.1). Go's
// strconv.FormatFloat with 'f' and precision 1 performs the identical
// correctly-rounded, round-half-to-even conversion on the exact value, so
// formatting to one digit and parsing back reproduces Python bit for bit.
func round1(x float64) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 1, 64), 64)
	return v
}

// AccountRow builds a full account row for --list.
type RowOpts struct {
	UsageFetchedAt  *float64
	UsageAgeS       *float64
	Alias           string
	Disabled        bool
	AtLimit         bool
	LimitingWindows []string
	// SetAside is the slot's setAside verdict object as the roster stores it
	// ({reason, ownerEmail, ownerOrg, fingerprint, at, via}; DESIGN A29), or nil.
	SetAside map[string]any
	// LoginExpiresAt is the login's hard expiry (DESIGN A30), nil when unknown;
	// it becomes the optional loginExpiresAt key (LoginExpiryFields).
	LoginExpiresAt *time.Time
	// UsageRateLimited marks a row whose latest recorded fetch the usage
	// endpoint refused with http-429 (DESIGN A31); it becomes the optional
	// usageRateLimited key (RateLimitFields).
	UsageRateLimited bool
	// EstimatedRenewalAt is the estimated next monthly subscription renewal
	// (DESIGN A33), nil when unknown; it becomes the optional
	// estimatedRenewalAt key (RenewalEstimateFields).
	EstimatedRenewalAt *time.Time
}

// AccountRow builds the account row map. alias is present only when non-empty;
// disabled only when true; setAside only when the slot is set aside; freshness
// fields only alongside a non-null usage; loginExpiresAt only when the login's
// hard expiry is known (DESIGN A30); usageRateLimited only when the latest
// recorded fetch was a 429 (DESIGN A31); estimatedRenewalAt only when a
// renewal could be estimated (DESIGN A33).
func AccountRow(number int, email, orgName, orgUUID string, active bool, usageEntry any, opts RowOpts) map[string]any {
	status, usage := UsageFields(usageEntry)
	row := map[string]any{
		"number":           number,
		"email":            email,
		"organizationName": orgName,
		"organizationUuid": orgUUID,
		"isOrganization":   orgUUID != "",
		"active":           active,
		"usageStatus":      status,
	}
	if usage == nil {
		row["usage"] = nil
	} else {
		row["usage"] = usage
	}
	if opts.Alias != "" {
		row["alias"] = opts.Alias
	}
	if opts.Disabled {
		row["disabled"] = true
	}
	if opts.SetAside != nil {
		row["setAside"] = opts.SetAside
	}
	for k, v := range AtLimitFields(opts.AtLimit, opts.LimitingWindows) {
		row[k] = v
	}
	if usage != nil {
		for k, v := range UsageFreshnessFields(opts.UsageFetchedAt, opts.UsageAgeS) {
			row[k] = v
		}
	}
	for k, v := range LoginExpiryFields(opts.LoginExpiresAt) {
		row[k] = v
	}
	for k, v := range RateLimitFields(opts.UsageRateLimited) {
		row[k] = v
	}
	for k, v := range RenewalEstimateFields(opts.EstimatedRenewalAt) {
		row[k] = v
	}
	return row
}

// ErrorEnvelope is the structured error payload emitted on a handled error. The
// type is the Python class name (cerr.Kind) for script compatibility.
func ErrorEnvelope(err error) map[string]any {
	typ := cerr.TypeName(err)
	if typ == "" {
		typ = "Error"
	}
	return map[string]any{
		"schemaVersion": SchemaVersion,
		"error": map[string]any{
			"type":    typ,
			"message": err.Error(),
		},
	}
}
