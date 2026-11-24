// The rate-limit hold: an active account whose usage is unknown only because
// the usage endpoint is answering 429 is held, not failed over.
//
// Go-side extension (DESIGN A26). The usage endpoint enforces a per-token
// request budget that every client of the token shares, so an active account
// in heavy use can see hour-long runs of 429s while its quota is nowhere near
// a limit. Python counted those ticks as unhealthy and failed over once the
// last good reading aged past TRUST_MAX_AGE_S, hopping between healthy
// accounts blind. A 429 says nothing about the account's quota, and a weekly
// window cannot move far in a few hours, so a reading that was comfortably
// below the threshold is still a safe basis to stay put on.

package autoswitch

import (
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// rateLimitHold reports whether entry qualifies for the rate-limit hold, and
// if so the binding pct of its last good reading. It qualifies when the most
// recent fetch failed with http-429, there is no sentinel state, and the last
// good reading
//   - has no 5h window (a 5h window can exhaust within an hour, so an account
//     that reports one keeps the original failover after TrustMaxAgeS),
//   - is no older than RateLimitHoldMaxS, and
//   - put the binding window below threshold - usage.EscalationMarginPct.
func rateLimitHold(entry usage.UsageEntry, threshold float64, models []string) (float64, bool) {
	if entry.Sentinel != "" || entry.LastError != "http-429" || entry.LastGood == nil || entry.AgeS == nil {
		return 0, false
	}
	if *entry.AgeS > RateLimitHoldMaxS {
		return 0, false
	}
	u := oauth.NewUsage(entry.LastGood)
	if u == nil || u.FiveHour != nil {
		return 0, false
	}
	h := oauth.AccountHeadroom(u, models)
	if h == nil {
		return 0, false
	}
	pct := 100.0 - *h
	if pct >= threshold-usage.EscalationMarginPct {
		return 0, false
	}
	return pct, true
}
