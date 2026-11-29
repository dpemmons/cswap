// Burn-rate projection: how far an account's windows have probably moved since
// its last good reading, at rates cswap has measured itself (DESIGN A28).
//
// The usage endpoint can refuse an account's token for hours (a per-token
// request budget shared with every Claude Code session on it), and the last
// good reading then ages while the account keeps burning. On 2026-11-27 an
// account read 73% at 21:45 and reached its weekly limit at 23:45 with every
// fetch in between refused. Projecting the reading forward tells the engine
// when it has probably crossed the switch threshold, so it can switch before
// the limit instead of trusting a number two hours old.
//
// Nothing about the rate is assumed. Three measured rates feed it, and the
// projection uses the largest one available for each window:
//
//   - own: the account's own movement, from its history samples since it last
//     became the default login's (idle candidate samples are not its burn);
//   - recent: the newest rate this machine measured on any account of the
//     same tier within RecentLoadS before the reading. Right after a switch
//     this is the previous account's rate: the same sessions carry the same
//     load across;
//   - percentile: the configured percentile of the rates this machine measured
//     over the configured history before the reading, once it holds
//     MinBurnRecords of them.
//
// With none of the three, there is no projection and the engine fails over as
// Python did. Rates are measured only from readings taken while the account
// was the default login's (FetchRecord.Active); another machine using the same
// accounts would add error, which is accepted.
//
// Storage: each successful reading leaves a compact sample in the row's
// "history" ({"at", "a": active, "w": [[label, pct, resetEpoch|null], ...]}),
// spaced, pruned and capped by the History* constants. Each active reading at
// least MinRateSpanS after an active sample of the same window appends a
// record to the file's top-level "burnLog" ({"at", "acct", "label", "tier",
// "rate"}), at most one per account and window per MinRateSpanS, pruned and
// capped by the BurnLog* constants.

package usage

import (
	"math"
	"sort"
)

// History and burn-log constants (DESIGN A28). These bound storage and the
// resolution of a measurement; none of them is an assumed rate.
const (
	// HistoryMinGapS: a reading this soon after the last kept sample is not
	// kept; the next one that is spaced out enough will be.
	HistoryMinGapS = 300.0
	// HistoryMaxAgeS: samples older than this are pruned.
	HistoryMaxAgeS = 4 * 3600.0
	// HistoryMaxSamples: hard cap on samples kept per account.
	HistoryMaxSamples = 48
	// MinRateSpanS: a rate is measured over at least this long. Readings are
	// whole percents, so over a few minutes one percent of noise reads as a
	// large rate.
	MinRateSpanS = 20 * 60.0
	// ResetMatchS: two readings belong to the same window when their reset
	// times agree within this (the endpoint's reset carries jittering
	// fractional seconds).
	ResetMatchS = 300.0
	// RecentLoadS: how long before a reading the machine's newest measured
	// rate may have been taken to stand in for an account with none of its
	// own yet.
	RecentLoadS = 2 * 3600.0
	// MinBurnRecords: the fewest records a percentile is taken over, about
	// two hours of active measurement at one record per MinRateSpanS.
	MinBurnRecords = 6
	// BurnLogMaxAgeS and BurnLogMaxPerWindow bound the burn log's storage. The
	// cap applies per window label and tier and holds BurnLogMaxAgeS at the
	// densest recording rate (one per MinRateSpanS, 72 a day) with slack for
	// switches, so the age bound is the one that binds and
	// autoswitch.burnHistoryHours (at most 24) always gets the history it asks
	// for.
	BurnLogMaxAgeS      = 86400.0
	BurnLogMaxPerWindow = 100
)

// BurnOpts are the projection's configurable inputs (autoswitch.burnPercentile
// and autoswitch.burnHistoryHours).
type BurnOpts struct {
	Percentile float64
	HistoryS   float64
}

// SampleWindow is one window's state in a history sample: its label ("5h",
// "7d" or a scoped model name), its pct, and its reset epoch (nil = unknown).
type SampleWindow struct {
	Label   string
	Pct     float64
	ResetTS *float64
}

// Sample is one kept reading: when it was taken, whether the account was the
// default login's then, and every window it reported.
type Sample struct {
	At      float64
	Active  bool
	Windows []SampleWindow
}

// BurnRecord is one rate this machine measured: account, window label, tier,
// percent per hour, and when.
type BurnRecord struct {
	At    float64
	Acct  string
	Label string
	Tier  string
	Rate  float64
}

// sampleOf compacts a usage map into a history sample. Every scoped window is
// kept (models=all); the model filter is applied when projecting.
func sampleOf(u map[string]any, at float64, active bool) map[string]any {
	var ws []any
	for _, w := range relevantWindows(u, []string{"all"}) {
		var reset any
		if ts := parseResetTS(w.resetsAt); ts != nil {
			reset = *ts
		}
		ws = append(ws, []any{w.label, w.pct, reset})
	}
	s := map[string]any{"at": at, "w": ws}
	if active {
		s["a"] = true
	}
	return s
}

// appendHistory records a successful reading taken at now in row["history"],
// spaced and pruned per the constants above. A reading with no windows (an
// empty usage map) leaves the history alone.
func appendHistory(row map[string]any, u map[string]any, now float64, active bool) {
	if len(relevantWindows(u, []string{"all"})) == 0 {
		return
	}
	var kept []any
	if old, ok := row["history"].([]any); ok {
		for _, raw := range old {
			s, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if at := numPtr(s["at"]); at != nil && now-*at <= HistoryMaxAgeS && *at <= now {
				kept = append(kept, s)
			}
		}
	}
	if n := len(kept); n > 0 {
		if last := numPtr(kept[n-1].(map[string]any)["at"]); last != nil && now-*last < HistoryMinGapS {
			row["history"] = kept
			return
		}
	}
	kept = append(kept, sampleOf(u, now, active))
	if len(kept) > HistoryMaxSamples {
		kept = kept[len(kept)-HistoryMaxSamples:]
	}
	row["history"] = kept
}

// parseHistory decodes a stored history list, oldest first, skipping anything
// malformed.
func parseHistory(v any) []Sample {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []Sample
	for _, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		at := numPtr(m["at"])
		ws, ok := m["w"].([]any)
		if at == nil || !ok {
			continue
		}
		active, _ := m["a"].(bool)
		s := Sample{At: *at, Active: active}
		for _, wv := range ws {
			t, ok := wv.([]any)
			if !ok || len(t) != 3 {
				continue
			}
			label, ok := t[0].(string)
			pct := numPtr(t[1])
			if !ok || pct == nil {
				continue
			}
			s.Windows = append(s.Windows, SampleWindow{Label: label, Pct: *pct, ResetTS: numPtr(t[2])})
		}
		out = append(out, s)
	}
	return out
}

// recordBurns appends to the burn log the rates an active reading u, taken at
// now, measures against the account's history (read before u joins it), then
// prunes the log. Per window, the anchor is the newest sample of the same
// window period at least MinRateSpanS old within the unbroken run of active
// samples ending at u: an inactive sample ends the search, so a rate never
// spans time the account sat idle as a candidate. Nothing is recorded while
// the account's last record for that window is younger than MinRateSpanS, so
// records do not overlap. A falling reading measures nothing.
func recordBurns(burn []any, row map[string]any, acct string, u map[string]any, now float64) []any {
	history := parseHistory(row["history"])
	tier := stringOf(row["tier"])
	last := map[string]float64{} // label -> newest record time for this account
	for _, b := range parseBurnLog(burn) {
		if b.Acct == acct && b.At > last[b.Label] {
			last[b.Label] = b.At
		}
	}
	for _, w := range relevantWindows(u, []string{"all"}) {
		if t, ok := last[w.label]; ok && now-t < MinRateSpanS {
			continue
		}
		reset := parseResetTS(w.resetsAt)
		for i := len(history) - 1; i >= 0; i-- {
			s := history[i]
			if !s.Active {
				break // idle before this: not this machine's burn
			}
			span := now - s.At
			if span < MinRateSpanS {
				continue
			}
			ws, ok := windowIn(s, w.label, reset)
			if !ok {
				continue
			}
			if rate := (w.pct - ws.Pct) / (span / 3600.0); rate >= 0 {
				burn = append(burn, map[string]any{"at": now, "acct": acct, "label": w.label, "tier": tier, "rate": rate})
			}
			break
		}
	}
	return pruneBurnLog(burn, now)
}

// pruneBurnLog drops records past BurnLogMaxAgeS, malformed ones, and, per
// window label and tier, the oldest beyond BurnLogMaxPerWindow.
func pruneBurnLog(burn []any, now float64) []any {
	var fresh []map[string]any
	for _, raw := range burn {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if at := numPtr(m["at"]); at != nil && now-*at <= BurnLogMaxAgeS {
			fresh = append(fresh, m)
		}
	}
	// Walk newest first, keeping up to the cap per (label, tier).
	count := map[[2]string]int{}
	keep := make([]bool, len(fresh))
	for i := len(fresh) - 1; i >= 0; i-- {
		k := [2]string{stringOf(fresh[i]["label"]), stringOf(fresh[i]["tier"])}
		if count[k] < BurnLogMaxPerWindow {
			count[k]++
			keep[i] = true
		}
	}
	var kept []any
	for i, m := range fresh {
		if keep[i] {
			kept = append(kept, m)
		}
	}
	return kept
}

// parseBurnLog decodes the stored burn log, oldest first, skipping anything
// malformed.
func parseBurnLog(raw []any) []BurnRecord {
	var out []BurnRecord
	for _, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		at, rate := numPtr(m["at"]), numPtr(m["rate"])
		label := stringOf(m["label"])
		if at == nil || rate == nil || label == "" {
			continue
		}
		out = append(out, BurnRecord{At: *at, Acct: stringOf(m["acct"]), Label: label, Tier: stringOf(m["tier"]), Rate: *rate})
	}
	return out
}

// windowIn finds a sample's reading of the window with this label and reset.
func windowIn(s Sample, label string, reset *float64) (SampleWindow, bool) {
	for _, ws := range s.Windows {
		if ws.Label == label && sameWindow(ws.ResetTS, reset) {
			return ws, true
		}
	}
	return SampleWindow{}, false
}

// sameWindow reports whether two readings of a window belong to one window
// period: equal resets within ResetMatchS, or both without a reset time.
func sameWindow(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return math.Abs(*a-*b) <= ResetMatchS
}

// Rate sources, as Projection.Source names them.
const (
	SourceOwn        = "own"
	SourceRecent     = "recent"
	SourcePercentile = "percentile"
)

// windowRate is the projection rate for one window of entry's last good
// reading, in percent per hour, and the source it came from: the largest of
// the account's own rate, the machine's recent rate and the machine's
// percentile, of those available. ok is false when none is.
func windowRate(w winTuple, entry UsageEntry, opts BurnOpts) (rate float64, source string, ok bool) {
	if entry.FetchedAt == nil {
		return 0, "", false
	}
	fetchedAt := *entry.FetchedAt
	now := fetchedAt + math.Max(0, *entry.AgeS)
	reset := parseResetTS(w.resetsAt)
	consider := func(r float64, src string) {
		if !ok || r > rate {
			rate, source, ok = r, src, true
		}
	}

	// own: over the unbroken run of active samples ending at the reading, from
	// the oldest one of the same window period at least MinRateSpanS before
	// it. Samples from while the account sat idle as a candidate are not its
	// burn: counting them would read a just-switched-in account as 0%/h.
	var anchor *SampleWindow
	var anchorSpan float64
	for i := len(entry.History) - 1; i >= 0; i-- {
		s := entry.History[i]
		if s.At > fetchedAt {
			continue
		}
		if !s.Active {
			break
		}
		if span := fetchedAt - s.At; span >= MinRateSpanS {
			if ws, found := windowIn(s, w.label, reset); found {
				anchor, anchorSpan = &ws, span
			}
		}
	}
	if anchor != nil {
		consider(math.Max(0, (w.pct-anchor.Pct)/(anchorSpan/3600.0)), SourceOwn)
	}

	// recent and percentile: the machine's measured rates for this window
	// label and tier.
	var rates []float64
	var newest *BurnRecord
	for i := range entry.Burns {
		b := &entry.Burns[i]
		if b.Label != w.label || b.Tier != entry.Tier || b.At > now {
			continue
		}
		if fetchedAt-b.At <= opts.HistoryS {
			rates = append(rates, b.Rate)
		}
		// Recency is measured from the reading, not from now, so a reading's
		// rate does not drop partway through the blind stretch it projects
		// across (no record can arrive while the active token is refused).
		if fetchedAt-b.At <= RecentLoadS && (newest == nil || b.At > newest.At) {
			newest = b
		}
	}
	if newest != nil {
		consider(newest.Rate, SourceRecent)
	}
	if len(rates) >= MinBurnRecords {
		consider(percentile(rates, opts.Percentile), SourcePercentile)
	}
	return rate, source, ok
}

// percentile is the nearest-rank p-th percentile of rates (p in [0,100]).
func percentile(rates []float64, p float64) float64 {
	sorted := append([]float64(nil), rates...)
	sort.Float64s(sorted)
	idx := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// Projection is a projected binding pct and how it was reached: the binding
// window's label, its rate, and that rate's source.
type Projection struct {
	Pct    float64
	Label  string
	Rate   float64
	Source string
}

// Project projects entry's last good reading to the moment the entry was read:
// for each relevant window, its pct plus its rate (windowRate) times the
// reading's age, the largest of those. A window whose reset falls inside that
// age restarted from zero at the reset and is projected from there. ok is
// false when there is no reading, no age, no relevant window, or a window
// with no measured rate: a window that cannot be bounded leaves nothing to
// hold on.
func Project(entry UsageEntry, models []string, opts BurnOpts) (Projection, bool) {
	if entry.LastGood == nil || entry.AgeS == nil {
		return Projection{}, false
	}
	wins := relevantWindows(entry.LastGood, models)
	if len(wins) == 0 {
		return Projection{}, false
	}
	best := Projection{Pct: math.Inf(-1)}
	for _, w := range wins {
		rate, src, ok := windowRate(w, entry, opts)
		if !ok {
			return Projection{}, false
		}
		if p := projectWindow(w, rate, entry); p > best.Pct {
			best = Projection{Pct: p, Label: w.label, Rate: rate, Source: src}
		}
	}
	return best, true
}

// ProjectedPct is Project's pct.
func ProjectedPct(entry UsageEntry, models []string, opts BurnOpts) (float64, bool) {
	p, ok := Project(entry, models, opts)
	return p.Pct, ok
}

// resetInside returns the window's reset epoch and the moment the entry was
// read when that reset falls after the reading — inside the blind stretch or
// still ahead — or nil when there is no reset, no fetchedAt, or the reset
// predates the reading.
func resetInside(w winTuple, entry UsageEntry) (reset, now *float64) {
	r := parseResetTS(w.resetsAt)
	if r == nil || entry.FetchedAt == nil || *r <= *entry.FetchedAt {
		return nil, nil
	}
	n := *entry.FetchedAt + math.Max(0, *entry.AgeS)
	return r, &n
}

// projectWindow is one window's projected pct at the moment the entry was read.
func projectWindow(w winTuple, rate float64, entry UsageEntry) float64 {
	ageS := math.Max(0, *entry.AgeS)
	if reset, now := resetInside(w, entry); reset != nil && *now >= *reset {
		return rate * (*now - *reset) / 3600.0
	}
	return w.pct + rate*ageS/3600.0
}

// HoursUntil is how long after the entry was read its projection takes to
// reach target pct: 0 when it is already there, +Inf when it has no
// projection or a zero rate. A window whose reset comes before its crossing
// restarts from zero there, as in Project.
func HoursUntil(entry UsageEntry, models []string, target float64, opts BurnOpts) float64 {
	if entry.LastGood == nil || entry.AgeS == nil {
		return math.Inf(1)
	}
	soonest := math.Inf(1)
	ageH := math.Max(0, *entry.AgeS) / 3600.0
	for _, w := range relevantWindows(entry.LastGood, models) {
		rate, _, ok := windowRate(w, entry, opts)
		if !ok {
			return math.Inf(1)
		}
		if rate <= 0 {
			continue // never crosses
		}
		h := (target-w.pct)/rate - ageH
		if reset, now := resetInside(w, entry); reset != nil {
			// The window restarts from zero at its reset: when that is already
			// behind the entry (untilReset <= 0), or comes before the crossing,
			// the crossing is target/rate hours after the reset.
			untilReset := (*reset - *now) / 3600.0
			if untilReset <= 0 || h >= untilReset {
				h = untilReset + target/rate
			}
		}
		if h < soonest {
			soonest = h
		}
	}
	return math.Max(0, soonest)
}

// stringOf is v as a string, "" for anything else.
func stringOf(v any) string {
	s, _ := v.(string)
	return s
}
