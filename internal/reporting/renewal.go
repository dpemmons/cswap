// renewal.go — the estimated monthly subscription renewal `cswap list` shows
// (DESIGN A33).
//
// No endpoint reports the next billing date. Claude Code's oauthAccount block
// carries subscriptionCreatedAt, the instant the subscription began, and a
// monthly subscription renews on that day of the month at that UTC time of day,
// the day clamped to the month's last day (Stripe's billing-cycle-anchor rule).
// The estimate is the next such instant after now. It is an estimate only: a
// plan change can move the anchor, annual billing cannot be told apart,
// cancellations and failed payments are invisible, and a stored config copy is
// as old as the last time cswap saved it.
//
// Only the account list shows it: `cswap list` (human and --json), and the
// list a human `cswap switch` prints after it switches (the same renderer,
// via PostSwitchList); status and the TUI do not. A
// missing estimate is silent: every failure to find or trust the date yields
// no estimate, never an error.
package reporting

import (
	"encoding/json"
	"os"
	"strconv"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/paths"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// renewalNote is the human list's qualifier, kept beside the "~" so the date is
// never read as a billing fact.
const renewalNote = "(estimated from subscription date)"

// nextRenewal returns the first monthly renewal of a subscription created at
// anchor that falls strictly after now. Each month's renewal is the anchor's
// day of month, clamped to that month's last day, at the anchor's UTC time of
// day: a subscription begun on the 31st renews Feb 28 (29 in a leap year) and
// Apr 30, then the 31st again where the month has one. The clamp is taken from
// the anchor every month, never carried forward. A now before the anchor
// (clock skew) counts from the anchor, whose own instant is the purchase, not a
// renewal.
func nextRenewal(anchor, now time.Time) time.Time {
	a := anchor.UTC()
	from := now.UTC()
	if from.Before(a) {
		from = a
	}
	y, m := from.Year(), from.Month()
	c := renewalIn(a, y, m)
	if !c.After(from) {
		c = renewalIn(a, y, m+1)
	}
	return c
}

// renewalIn is the anchor's renewal instant in month m of year y (m may be 13,
// which time.Date normalizes to January of y+1).
func renewalIn(a time.Time, y int, m time.Month) time.Time {
	first := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
	day := a.Day()
	if last := daysIn(first.Year(), first.Month()); day > last {
		day = last
	}
	return time.Date(first.Year(), first.Month(), day, a.Hour(), a.Minute(), a.Second(), a.Nanosecond(), time.UTC)
}

// daysIn is the number of days in month m of year y.
func daysIn(y int, m time.Month) int {
	return time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// subscriptionAnchor reads oauthAccount.subscriptionCreatedAt out of a Claude
// Code config text, but only when that oauthAccount is the identity (email,
// orgUUID) the row is listed under, compared as ccfile.ParseOAuthIdentity reads
// it (a null or missing organizationUuid is ""). ok is false for text that is
// not a JSON object, a missing or non-object oauthAccount, an identity
// mismatch, and a subscriptionCreatedAt that is absent, not a string, or not an
// RFC 3339 timestamp.
func subscriptionAnchor(configText, email, orgUUID string) (time.Time, bool) {
	var top struct {
		OAuthAccount json.RawMessage `json:"oauthAccount"`
	}
	if json.Unmarshal([]byte(configText), &top) != nil {
		return time.Time{}, false
	}
	var acct map[string]any
	if json.Unmarshal(top.OAuthAccount, &acct) != nil || acct == nil {
		return time.Time{}, false
	}
	gotEmail, _ := acct["emailAddress"].(string)
	gotOrg, _ := acct["organizationUuid"].(string)
	if gotEmail == "" || gotEmail != email || gotOrg != orgUUID {
		return time.Time{}, false
	}
	raw, _ := acct["subscriptionCreatedAt"].(string)
	created, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}
	return created, true
}

// renewalEstimate is the row's estimated next renewal, or nil when there is
// none to show. The active row reads the live config Claude Code keeps current
// (paths.GetGlobalConfigPath, the file the active row was identified from,
// honouring CLAUDE_CONFIG_DIR); every other row reads its stored config copy.
// An API-key record has no subscription. An inactive set-aside row gets none,
// the same guard AccountInfo.LoginExpiresAt applies: its slot was verified to
// hold another account's token (DESIGN A29), and a config copy saved alongside
// that token cannot be trusted to describe this account's billing. kind is the
// record's kind.
func renewalEstimate(s *store.Store, info AccountInfo, kind string, now time.Time) *time.Time {
	if kind == "api_key" || (info.SetAside != nil && !info.IsActive) {
		return nil
	}
	var text string
	if info.IsActive {
		b, _ := os.ReadFile(paths.GetGlobalConfigPath())
		text = string(b)
	} else {
		text, _ = s.ReadAccountConfig(strconv.Itoa(info.Number), info.Email)
	}
	anchor, ok := subscriptionAnchor(text, info.Email, info.OrgUUID)
	if !ok {
		return nil
	}
	next := nextRenewal(anchor, now)
	return &next
}

// renewalClause is the human list's line for an estimated renewal at: the
// month and day in local time, "renews ~Aug 14 (estimated from subscription
// date)". The estimate is always under a month away, so no year is shown.
func renewalClause(at time.Time) string {
	return "renews ~" + at.In(time.Local).Format("Jan 2") + " " + renewalNote
}
