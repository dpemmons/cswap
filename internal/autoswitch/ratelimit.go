// The rate-limit projection: while the usage endpoint answers 429 for the
// active account, its usage is projected forward from the last good reading
// at the rate the account has been burning, and the engine holds or switches
// on that projection. The projection itself is ratelimit.Projection (moved
// there by DESIGN A31 so reporting can show the same figure); the engine-only
// helpers stay here.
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

	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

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
