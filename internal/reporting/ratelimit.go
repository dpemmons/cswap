// ratelimit.go — a usage read refused by the endpoint's per-token request
// budget, shown as rate-limited rather than failed (DESIGN A31).
//
// Go-side extension. The usage endpoint enforces a per-token request budget
// that every client of the token shares; on the measured machine almost every
// http-429 hit the active account, whose running Claude Code sessions spend
// that budget. Such a row is not a failure: its last reading is still the
// best measurement there is, and for the active account the auto-switch
// engine already projects it forward (ratelimit.Projection, A26/A28). This
// file owns the state the list, status and TUI surfaces derive from a 429 and
// the one wording all of them print.
package reporting

import (
	"fmt"
	"math"

	"git.dpemmons.com/dpemmons/cswap/internal/printer"
	"git.dpemmons.com/dpemmons/cswap/internal/ratelimit"
	"git.dpemmons.com/dpemmons/cswap/internal/settings"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// RateLimit is a usage read refused by the endpoint's per-token budget
// (DESIGN A31): the account's latest recorded fetch answered http-429. The
// server's Retry-After window is not copied here; read it through
// usage.UsageEntry.RetryWait (AccountSnapshot.RetryWait), the one rule.
type RateLimit struct {
	// BySessions: the account is the default login's, whose token budget the
	// running Claude Code sessions share. It is IsActive, a heuristic backed by
	// the measurement (almost every 429 hit the active account); no process
	// scan is made.
	BySessions bool
	// Estimate is ratelimit.Projection's pct for the ACTIVE account — the
	// figure the auto-switch engine decides on, unclamped and uncapped — or
	// nil for an inactive account or when the projection does not apply (a 5h
	// window, a reading already at its limit, no measured rate, no reading).
	Estimate *float64
}

// rateLimitOf is the row's rate-limit state, nil unless entry.RateLimited().
// Only the active account gets an estimate: the projection's machine-wide
// rates describe the default login's load, which an idle account is not
// carrying, and the engine only ever projects the current account.
func rateLimitOf(entry usage.UsageEntry, isActive bool, models []string, burn usage.BurnOpts) *RateLimit {
	if !entry.RateLimited() {
		return nil
	}
	rl := &RateLimit{BySessions: isActive}
	if isActive {
		if p, ok := ratelimit.Projection(entry, models, burn); ok {
			pct := p.Pct
			rl.Estimate = &pct
		}
	}
	return rl
}

// rateLimitInputs returns the models and burn options the estimate is
// projected with: the hosted engine's pinned models when one is running in
// this process (resolvePollInputs), else the settings file's, and the burn
// percentile/history from the settings file — the engine's own inputs, so the
// TUI auto screen shows the figure its engine decides on.
func rateLimitInputs(s *store.Store) ([]string, usage.BurnOpts) {
	_, models := resolvePollInputs(s)
	return models, ratelimit.BurnOpts(settings.Load(s.BackupDir()))
}

// Head is the note's first clause, naming the cause: "rate-limited by your
// running sessions" for the active account, "rate-limited by the usage
// endpoint" otherwise. short drops the cause ("rate-limited") for a TUI card
// too narrow for it.
func (r RateLimit) Head(short bool) string {
	switch {
	case short:
		return "rate-limited"
	case r.BySessions:
		return "rate-limited by your running sessions"
	default:
		return "rate-limited by the usage endpoint"
	}
}

// EstimateText is the estimate clause, "estimated ~62%". The pct is clamped
// to [0, 100] for printing only.
func EstimateText(pct float64) string {
	return fmt.Sprintf("estimated ~%.0f%%", math.Max(0, math.Min(100, pct)))
}

// RetryIn is the retry clause for the seconds left in the server's
// Retry-After window, "retry in 3m": whole minutes rounded up, at least 1m, so
// a refresh after that long is past the window.
func RetryIn(remainingS float64) string {
	m := int(math.Ceil(remainingS / 60))
	if m < 1 {
		m = 1
	}
	return fmt.Sprintf("retry in %dm", m)
}

// Note is the full rate-limit note: Head, then the estimate when there is
// one, then the retry clause while the server's window is ahead (waiting, with
// retryLeft seconds left). The clause counts the wait the usage endpoint asked
// for, which a refresh honours; cswap's own failure backoff, which can be
// longer, is never shown.
func (r RateLimit) Note(retryLeft float64, waiting, short bool) string {
	note := r.Head(short)
	if r.Estimate != nil {
		note += " · " + EstimateText(*r.Estimate)
	}
	if waiting {
		note += " · " + RetryIn(retryLeft)
	}
	return note
}

// accountUsageLines is usageEntryLines for a row that may be rate-limited
// (DESIGN A31): with rl nil it is usageEntryLines unchanged; otherwise the
// rate-limit note comes first, dimmed like a sentinel note, then the last
// reading's bars as the ├/└ tree with their usual age note. With no reading
// the note stands alone — never "usage unavailable (http-429)". now (epoch s)
// times the retry clause; slot is the row the lines are shown on (a sentinel
// note's renewal hint, DESIGN A32).
func accountUsageLines(entry usage.UsageEntry, rl *RateLimit, now float64, slot noteSlot) []string {
	if rl == nil {
		return usageEntryLines(entry, slot)
	}
	left, waiting := entry.RetryWait(now)
	return append([]string{printer.Dimmed(rl.Note(left, waiting, false))}, readingLines(entry)...)
}
