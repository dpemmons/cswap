// The rate-limit projection: while the usage endpoint answers 429 for the
// active account, its usage is projected forward from the last good reading
// at the rate the account has been burning, and the engine holds or switches
// on that projection.
//
// Go-side extension (DESIGN A26, reworked by A28). The usage endpoint enforces
// a per-token request budget that every client of the token shares, so an
// active account in heavy use can see hour-long runs of 429s. Python counted
// those ticks as unhealthy and failed over once the last good reading aged
// past TRUST_MAX_AGE_S, hopping between healthy accounts blind. A26 held
// instead, on a reading below threshold-15 for up to 3h; that held an account
// at a 73% reading while ten sessions burned it to its limit in two hours
// (2026-11-27). The projection keeps A26's hold for an account that is
// genuinely far from the threshold, and switches before the limit for one
// that is not.

package autoswitch

import (
	"fmt"

	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/settings"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// rateLimitedProjection projects entry's binding pct to now when its usage is
// stale only because the endpoint is rate-limiting the token: the most recent
// fetch failed with http-429, there is no sentinel state, and the last good
// reading has no 5h window (a 5h window can exhaust within the hour, so an
// account that reports one keeps Python's failover) and is not already at its
// limit (a measured 100% needs no estimate, and the 99.9 cap below would
// otherwise turn its at-limit switch into a gated proactive one). ok is false
// otherwise.
// The projection is usage.Project: per window, its pct plus its measured burn
// rate times the reading's age, the largest of those; no measured rate for a
// window means no projection.
func rateLimitedProjection(entry usage.UsageEntry, models []string, opts usage.BurnOpts) (usage.Projection, bool) {
	if entry.Sentinel != "" || entry.LastError != "http-429" || entry.LastGood == nil || entry.AgeS == nil {
		return usage.Projection{}, false
	}
	u := oauth.NewUsage(entry.LastGood)
	if u == nil || u.FiveHour != nil {
		return usage.Projection{}, false
	}
	if h := oauth.AccountHeadroom(u, models); h == nil || *h <= 0 {
		return usage.Projection{}, false
	}
	return usage.Project(entry, models, opts)
}

// burnOpts is the projection's configuration from the tick's settings.
func burnOpts(s settings.AutoSwitchSettings) usage.BurnOpts {
	return usage.BurnOpts{Percentile: s.BurnPercentile, HistoryS: s.BurnHistoryHours * 3600}
}

// rateNote describes a projection's rate for an event detail, e.g. "13.5%/h
// on 7d, this machine's most recent rate".
func rateNote(p usage.Projection) string {
	src := map[string]string{
		usage.SourceOwn:        "measured on this account",
		usage.SourceRecent:     "this machine's most recent rate",
		usage.SourcePercentile: "this machine's learned percentile",
	}[p.Source]
	return fmt.Sprintf("%.1f%%/h on %s, %s", p.Rate, p.Label, src)
}

// projectedHeadroom is the headroom the engine decides on for a projected pct.
// A projection is an estimate, so it never claims the account is at its
// limit: the trigger it produces is "proactive", which keeps the cooldown and
// the hysteresis margin, never "at-limit".
func projectedHeadroom(pct float64) *float64 {
	if pct > maxProjectedPct {
		pct = maxProjectedPct
	}
	h := 100.0 - pct
	return &h
}
