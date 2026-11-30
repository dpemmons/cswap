// History samples, the burn log, and the learned-rate projection (DESIGN A28).

package usage

import (
	"math"
	"testing"
	"time"
)

const t0 = 1_000_000.0

var opts = BurnOpts{Percentile: 90, HistoryS: 4 * 3600}

func weekly(pct float64, resetsAt string) map[string]any {
	w := map[string]any{"pct": pct}
	if resetsAt != "" {
		w["resets_at"] = resetsAt
	}
	return map[string]any{"seven_day": w}
}

func approx(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.01 {
		t.Fatalf("%s = %.3f, want %.3f", what, got, want)
	}
}

// isoUTC formats an epoch the way the endpoint does, fractional seconds and all.
func isoUTC(ts float64) string {
	sec := int64(ts)
	return time.Unix(sec, int64((ts-float64(sec))*1e9)).UTC().Format("2006-01-02T15:04:05.000000+00:00")
}

// -- history ---------------------------------------------------------------

// Readings are kept at most every HistoryMinGapS, pruned past HistoryMaxAgeS,
// capped at HistoryMaxSamples, and marked when the account was active.
func TestAppendHistorySpacingPruneAndCap(t *testing.T) {
	row := map[string]any{}
	appendHistory(row, weekly(10, ""), t0, true)
	appendHistory(row, weekly(11, ""), t0+60, false) // too soon: not kept
	if got := len(parseHistory(row["history"])); got != 1 {
		t.Fatalf("after a reading 60s later, %d samples, want 1", got)
	}
	appendHistory(row, weekly(12, ""), t0+HistoryMinGapS, false)
	h := parseHistory(row["history"])
	if len(h) != 2 || !h[0].Active || h[1].Active {
		t.Fatalf("after a spaced reading: %+v, want 2 samples, the first active", h)
	}

	// t0 is now just past HistoryMaxAgeS old; t0+HistoryMinGapS is not.
	appendHistory(row, weekly(20, ""), t0+HistoryMaxAgeS+1, false)
	h = parseHistory(row["history"])
	if len(h) != 2 || h[0].At != t0+HistoryMinGapS {
		t.Fatalf("the sample older than HistoryMaxAgeS survived: %+v", h)
	}

	row = map[string]any{}
	for i := 0; i < HistoryMaxSamples+10; i++ {
		appendHistory(row, weekly(float64(i), ""), t0+float64(i)*HistoryMinGapS, false)
	}
	h = parseHistory(row["history"])
	if len(h) != HistoryMaxSamples || h[len(h)-1].Windows[0].Pct != float64(HistoryMaxSamples+9) {
		t.Fatalf("cap: %d samples ending at %v, want %d ending at the newest", len(h), h[len(h)-1], HistoryMaxSamples)
	}
}

// A reading with no windows leaves the history alone; malformed stored
// samples are skipped, not fatal.
func TestAppendHistoryIgnoresEmptyAndMalformed(t *testing.T) {
	row := map[string]any{"history": []any{"junk", map[string]any{"at": "x"}}}
	appendHistory(row, map[string]any{}, t0, false)
	if got := len(parseHistory(row["history"])); got != 0 {
		t.Fatalf("an empty reading added a sample: %d", got)
	}
	appendHistory(row, weekly(5, ""), t0, false)
	if got := len(parseHistory(row["history"])); got != 1 {
		t.Fatalf("%d samples, want 1 (malformed dropped, new kept)", got)
	}
}

// -- burn log --------------------------------------------------------------

func recordAt(t *testing.T, dir string, at float64, num string, pct float64, active bool, tier string) {
	t.Helper()
	ids := map[string]Identity{num: {Email: num + "@x.com"}}
	rec := FetchRecord{Usage: weekly(pct, ""), Active: active, Tier: tier}
	if err := NewStore(dir, fakeAt(at)).Record(map[string]FetchRecord{num: rec}, ids); err != nil {
		t.Fatal(err)
	}
}

func burnsIn(dir string, at float64) []BurnRecord {
	ids := map[string]Identity{"1": {Email: "1@x.com"}}
	return NewStore(dir, fakeAt(at)).Entries(ids)["1"].Burns
}

// Active readings 25 minutes apart record the measured rate, with the tier;
// records are spaced MinRateSpanS apart per account and window.
func TestRecordBurnsMeasuresActiveReadings(t *testing.T) {
	_, dir := storeAt(t, t0)
	recordAt(t, dir, t0, "1", 40, true, "max")
	recordAt(t, dir, t0+25*60, "1", 45, true, "max") // 5 points in 25m = 12%/h
	b := burnsIn(dir, t0+25*60)
	if len(b) != 1 {
		t.Fatalf("burn log = %+v, want one record", b)
	}
	approx(t, "rate", b[0].Rate, 12)
	if b[0].Acct != "1" || b[0].Label != "7d" || b[0].Tier != "max" {
		t.Fatalf("record = %+v, want account 1, 7d, tier max", b[0])
	}
	// 10 minutes later: too soon for another record.
	recordAt(t, dir, t0+35*60, "1", 47, true, "max")
	if got := len(burnsIn(dir, t0+35*60)); got != 1 {
		t.Fatalf("%d records, want still 1 (spacing)", got)
	}
	// 25 minutes after the first record: a second one.
	recordAt(t, dir, t0+50*60, "1", 50, true, "max")
	if got := len(burnsIn(dir, t0+50*60)); got != 2 {
		t.Fatalf("%d records, want 2", got)
	}
}

// A reading of an inactive account is not this machine's burn, and neither is
// one measured against an inactive sample. A falling reading measures nothing.
func TestRecordBurnsSkipsInactiveAndFalling(t *testing.T) {
	_, dir := storeAt(t, t0)
	recordAt(t, dir, t0, "1", 40, false, "max")
	recordAt(t, dir, t0+25*60, "1", 45, true, "max") // anchor sample was inactive
	recordAt(t, dir, t0+50*60, "1", 60, false, "max")
	if got := burnsIn(dir, t0+50*60); len(got) != 0 {
		t.Fatalf("burn log = %+v, want none", got)
	}
	_, dir = storeAt(t, t0)
	recordAt(t, dir, t0, "1", 40, true, "max")
	recordAt(t, dir, t0+25*60, "1", 30, true, "max")
	if got := burnsIn(dir, t0+25*60); len(got) != 0 {
		t.Fatalf("a falling reading recorded %+v", got)
	}
}

// Every other writer of usage.json keeps the burn log.
func TestBurnLogSurvivesOtherWriters(t *testing.T) {
	_, dir := storeAt(t, t0)
	recordAt(t, dir, t0, "1", 40, true, "max")
	recordAt(t, dir, t0+25*60, "1", 45, true, "max")
	recordAt(t, dir, t0+25*60, "2", 10, false, "max") // a row for DropReading to drop
	ids := map[string]Identity{"1": {Email: "1@x.com"}}
	s := NewStore(dir, fakeAt(t0+30*60))
	steps := map[string]func() error{
		"DropReading":    func() error { return s.DropReading([]string{"2"}) },
		"Reserve":        func() error { _, err := s.Reserve([]string{"1"}, ids, false); return err },
		"ReserveForced":  func() error { _, err := s.ReserveForced([]string{"1"}, ids); return err },
		"Claim":          func() error { return s.Claim([]string{"1"}, ids) },
		"SetPollPlan":    func() error { np := t0; return s.SetPollPlan(map[string]PollPlan{"1": {NextPollAt: &np}}, ids) },
		"ClearDeadToken": func() error { return s.ClearDeadToken([]string{"1"}, ids) },
		"Record failure": func() error {
			return s.Record(map[string]FetchRecord{"1": {Error: "http-429"}}, ids)
		},
	}
	for name, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := len(burnsIn(dir, t0+30*60)); got != 1 {
			t.Fatalf("after %s the burn log has %d records, want 1", name, got)
		}
	}
}

// The log drops records past BurnLogMaxAgeS.
func TestBurnLogPrunesByAge(t *testing.T) {
	old := []any{map[string]any{"at": t0, "acct": "1", "label": "7d", "rate": 5.0}}
	if got := pruneBurnLog(old, t0+BurnLogMaxAgeS+1); len(got) != 0 {
		t.Fatalf("kept %v past BurnLogMaxAgeS", got)
	}
	if got := pruneBurnLog(old, t0+BurnLogMaxAgeS-1); len(got) != 1 {
		t.Fatalf("dropped a record inside BurnLogMaxAgeS")
	}
}

// -- projection ------------------------------------------------------------

func entryAt(u map[string]any, fetchedAt, ageS float64, hist []Sample, burns []BurnRecord) UsageEntry {
	return UsageEntry{LastGood: u, FetchedAt: &fetchedAt, AgeS: &ageS, History: hist, Burns: burns, Tier: "max"}
}

// sample is an active history sample (taken while the account was the
// default login's).
func sample(at float64, label string, pct float64, reset *float64) Sample {
	return Sample{At: at, Active: true, Windows: []SampleWindow{{Label: label, Pct: pct, ResetTS: reset}}}
}

func burnAt(at, rate float64) BurnRecord {
	return BurnRecord{At: at, Acct: "9", Label: "7d", Tier: "max", Rate: rate}
}

// With no measured rate at all (a cold start), there is no projection: the
// engine falls back to failing over.
func TestProjectNeedsAMeasuredRate(t *testing.T) {
	if _, ok := Project(entryAt(weekly(73, ""), t0, 3600, nil, nil), nil, opts); ok {
		t.Fatal("projected with no measured rate")
	}
	if _, ok := Project(UsageEntry{}, nil, opts); ok {
		t.Fatal("projected an entry with no reading")
	}
}

// The account's own rate, from its oldest same-window sample at least
// MinRateSpanS before the reading, is used as measured.
func TestProjectOwnRate(t *testing.T) {
	hist := []Sample{
		sample(t0-2*3600, "7d", 33, nil), // the anchor: 20%/h to 73
		sample(t0-30*60, "7d", 70, nil),  // closer: must not be the anchor
	}
	p, ok := Project(entryAt(weekly(73, ""), t0, 3600, hist, nil), nil, opts)
	if !ok || p.Source != SourceOwn {
		t.Fatalf("projection = %+v, %v; want the own rate", p, ok)
	}
	approx(t, "projection", p.Pct, 73+20)
}

// The machine's most recent rate stands in for an account with no history of
// its own — the previous account's rate right after a switch — when it was
// measured within RecentLoadS before the reading, and only for the same tier.
func TestProjectRecentRate(t *testing.T) {
	p, ok := Project(entryAt(weekly(73, ""), t0, 3600, nil, []BurnRecord{burnAt(t0-1800, 13.5)}), nil, opts)
	if !ok || p.Source != SourceRecent {
		t.Fatalf("projection = %+v, %v; want the recent rate", p, ok)
	}
	approx(t, "projection", p.Pct, 73+13.5)

	stale := []BurnRecord{burnAt(t0-RecentLoadS-1, 13.5)}
	if _, ok := Project(entryAt(weekly(73, ""), t0, 3600, nil, stale), nil, opts); ok {
		t.Fatal("a rate measured more than RecentLoadS before the reading stood in")
	}
	otherTier := burnAt(t0-1800, 13.5)
	otherTier.Tier = "pro"
	if _, ok := Project(entryAt(weekly(73, ""), t0, 3600, nil, []BurnRecord{otherTier}), nil, opts); ok {
		t.Fatal("another tier's rate stood in")
	}
}

// A recent rate that qualified for a reading keeps qualifying as the reading
// ages: nothing can replace it while the token is refused, so a long blind
// stretch must not see its projection drop at the two-hour mark.
func TestProjectRecentRateHoldsThroughALongBlindStretch(t *testing.T) {
	rec := []BurnRecord{burnAt(t0-420, 13.5)}
	for _, age := range []float64{RecentLoadS - 60, RecentLoadS + 60, 3 * 3600} {
		p, ok := Project(entryAt(weekly(40, ""), t0, age, nil, rec), nil, opts)
		if !ok || p.Source != SourceRecent {
			t.Fatalf("age %.0fs: projection = %+v, %v; want the recent rate", age, p, ok)
		}
		approx(t, "projection", p.Pct, 40+13.5*age/3600)
	}
}

// With MinBurnRecords or more within the history window before the reading,
// the configured percentile of them is a source; with fewer, it is not.
func TestProjectPercentile(t *testing.T) {
	var burns []BurnRecord
	for i := 1; i <= 10; i++ { // rates 1..10, older than RecentLoadS, inside 4h
		burns = append(burns, burnAt(t0-RecentLoadS-float64(i)*600, float64(i)))
	}
	p, ok := Project(entryAt(weekly(50, ""), t0, 3600, nil, burns), nil, opts)
	if !ok || p.Source != SourcePercentile {
		t.Fatalf("projection = %+v, %v; want the percentile", p, ok)
	}
	approx(t, "p90", p.Rate, 9)
	p, _ = Project(entryAt(weekly(50, ""), t0, 3600, nil, burns), nil, BurnOpts{Percentile: 50, HistoryS: opts.HistoryS})
	approx(t, "p50", p.Rate, 5)
	if _, ok := Project(entryAt(weekly(50, ""), t0, 3600, nil, burns[:MinBurnRecords-1]), nil, opts); ok {
		t.Fatal("a percentile over too few records was used")
	}
	// The history window excludes records older than HistoryS before the
	// reading.
	short := BurnOpts{Percentile: 90, HistoryS: RecentLoadS + 5*600 + 1} // rates 1..5 only
	if _, ok := Project(entryAt(weekly(50, ""), t0, 3600, nil, burns), nil, short); ok {
		t.Fatal("records outside the history window counted")
	}
}

// The largest available source wins.
func TestProjectTakesTheLargestSource(t *testing.T) {
	hist := []Sample{sample(t0-2*3600, "7d", 63, nil)} // own: 5%/h
	burns := []BurnRecord{burnAt(t0-1800, 12)}         // recent: 12%/h
	for i := 1; i <= 10; i++ {
		burns = append(burns, burnAt(t0-RecentLoadS-float64(i)*600, 9)) // p90: 9%/h
	}
	p, _ := Project(entryAt(weekly(73, ""), t0, 3600, hist, burns), nil, opts)
	if p.Source != SourceRecent {
		t.Fatalf("source = %q, want recent (the largest)", p.Source)
	}
	approx(t, "projection", p.Pct, 73+12)
}

// Samples from while the account sat idle as a candidate are not its burn: a
// just-switched-in account with only those has no own rate (and, with nothing
// else measured, no projection), and an idle stretch ends the run an own rate
// is measured over.
func TestProjectOwnRateIgnoresIdleSamples(t *testing.T) {
	idle := []Sample{
		{At: t0 - 3*3600, Windows: []SampleWindow{{Label: "7d", Pct: 44}}},
		{At: t0 - 3600, Windows: []SampleWindow{{Label: "7d", Pct: 44}}},
	}
	if p, ok := Project(entryAt(weekly(44, ""), t0, 3600, idle, nil), nil, opts); ok {
		t.Fatalf("projected %+v from idle samples alone", p)
	}

	// Active 3h before, idle 2h before, active 30m before: only the last
	// counts (6 points in 30 minutes = 12%/h), not the 3h span (2%/h).
	broken := []Sample{
		sample(t0-3*3600, "7d", 44, nil),
		{At: t0 - 2*3600, Windows: []SampleWindow{{Label: "7d", Pct: 44}}},
		sample(t0-30*60, "7d", 44, nil),
	}
	p, ok := Project(entryAt(weekly(50, ""), t0, 3600, broken, nil), nil, opts)
	if !ok || p.Source != SourceOwn {
		t.Fatalf("projection = %+v, %v; want the own rate", p, ok)
	}
	approx(t, "rate", p.Rate, 12)
}

// Unusable own samples — too recent, from an earlier window period — give no
// own rate.
func TestProjectIgnoresUnusableOwnSamples(t *testing.T) {
	resetA, resetB := t0+86400, t0+86400+7*86400
	cases := []struct {
		name string
		hist []Sample
		read map[string]any
	}{
		{"too recent", []Sample{sample(t0-MinRateSpanS+1, "7d", 10, nil)}, weekly(73, "")},
		{"earlier window", []Sample{sample(t0-2*3600, "7d", 5, &resetA)}, weekly(73, isoUTC(resetB))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if p, ok := Project(entryAt(tc.read, t0, 3600, tc.hist, nil), nil, opts); ok {
				t.Fatalf("projected %+v from an unusable sample", p)
			}
		})
	}
}

// A sample of the same window period matches even though the endpoint's reset
// carries different fractional seconds on every fetch.
func TestProjectMatchesJitteredReset(t *testing.T) {
	reset := t0 + 86400
	hist := []Sample{sample(t0-2*3600, "7d", 33, &reset)}
	p, ok := Project(entryAt(weekly(73, isoUTC(reset+0.73)), t0, 3600, hist, nil), nil, opts)
	if !ok {
		t.Fatal("no projection")
	}
	approx(t, "projection", p.Pct, 73+20)
}

// A window with no measured rate leaves nothing to hold on, even when another
// window has one.
func TestProjectNeedsEveryWindowBounded(t *testing.T) {
	u := map[string]any{
		"seven_day": map[string]any{"pct": 50.0},
		"scoped":    []any{map[string]any{"name": "Fable", "pct": 60.0}},
	}
	hist := []Sample{sample(t0-2*3600, "7d", 30, nil)} // 7d only
	if _, ok := Project(entryAt(u, t0, 3600, hist, nil), []string{"fable"}, opts); ok {
		t.Fatal("projected with Fable unbounded")
	}
	if _, ok := Project(entryAt(u, t0, 3600, hist, nil), nil, opts); !ok {
		t.Fatal("7d alone is bounded and should project")
	}
}

// The projection is the largest across windows even when the window with the
// lower reading projects higher; HoursUntil takes the soonest crossing.
func TestProjectLowerWindowCanBind(t *testing.T) {
	u := map[string]any{
		"seven_day": map[string]any{"pct": 50.0},
		"scoped":    []any{map[string]any{"name": "Fable", "pct": 60.0}},
	}
	hist := []Sample{{At: t0 - 2*3600, Active: true, Windows: []SampleWindow{
		{Label: "7d", Pct: 10}, {Label: "Fable", Pct: 58},
	}}}
	e := entryAt(u, t0, 3600, hist, nil)
	p, _ := Project(e, []string{"fable"}, opts)
	approx(t, "7d projects past Fable", p.Pct, 50+20) // 70; Fable is 60+1
	if p.Label != "7d" {
		t.Fatalf("binding label = %q, want 7d", p.Label)
	}
	approx(t, "hours", HoursUntil(e, []string{"fable"}, 90, opts), (90-50)/20.0-1)
}

// A window that resets during the blind stretch restarted from zero.
func TestProjectRestartsAtReset(t *testing.T) {
	recent := []BurnRecord{burnAt(t0-60, 10)}
	reset := t0 + 3600
	e := entryAt(weekly(60, isoUTC(reset)), t0, 3*3600, nil, recent)
	got, _ := ProjectedPct(e, nil, opts)
	approx(t, "projection", got, 20) // two hours at 10%/h since the reset
	approx(t, "hours", HoursUntil(e, nil, 90, opts), 7)

	// Crossed before the reset, then reset: the clock restarts too.
	e = entryAt(weekly(85, isoUTC(t0+2*3600)), t0, 3*3600, nil, recent)
	approx(t, "hours after an early crossing", HoursUntil(e, nil, 90, opts), 8)

	// A reset still ahead that comes before the crossing.
	e = entryAt(weekly(73, isoUTC(t0+1.5*3600)), t0, 3600, nil, recent)
	approx(t, "hours with the reset first", HoursUntil(e, nil, 90, opts), 0.5+9)
}

func TestHoursUntil(t *testing.T) {
	recent := []BurnRecord{burnAt(t0-60, 10)}
	approx(t, "hours", HoursUntil(entryAt(weekly(73, ""), t0, 3600, nil, recent), nil, 90, opts), 0.7)
	if h := HoursUntil(entryAt(weekly(85, ""), t0, 3600, nil, recent), nil, 90, opts); h != 0 {
		t.Fatalf("already past: %v, want 0", h)
	}
	zero := []BurnRecord{burnAt(t0-60, 0)}
	if h := HoursUntil(entryAt(weekly(50, ""), t0, 3600, nil, zero), nil, 90, opts); !math.IsInf(h, 1) {
		t.Fatalf("zero rate: %v, want +Inf", h)
	}
	if h := HoursUntil(UsageEntry{}, nil, 90, opts); !math.IsInf(h, 1) {
		t.Fatalf("no reading: %v, want +Inf", h)
	}
}

// The store keeps a sample per spaced successful Record and hands it back on
// Entries, with the tier.
func TestRecordKeepsHistory(t *testing.T) {
	_, dir := storeAt(t, t0)
	for i, at := range []float64{t0, t0 + 600, t0 + 660} {
		recordAt(t, dir, at, "1", float64(10+i), false, "max")
	}
	recordFail := NewStore(dir, fakeAt(t0+1200)).Record(map[string]FetchRecord{"1": {Error: "http-429"}},
		map[string]Identity{"1": {Email: "1@x.com"}})
	if recordFail != nil {
		t.Fatal(recordFail)
	}
	e := NewStore(dir, fakeAt(t0+1200)).Entries(map[string]Identity{"1": {Email: "1@x.com"}})["1"]
	h := e.History
	if len(h) != 2 || h[0].At != t0 || h[1].At != t0+600 || h[1].Windows[0].Pct != 11 {
		t.Fatalf("history = %+v, want samples at t0 (10%%) and t0+600 (11%%)", h)
	}
	if e.Tier != "max" {
		t.Fatalf("tier = %q, want max", e.Tier)
	}
}

// A rate never spans time the account sat idle: active at t0, idle at +30m,
// active again at +95m records nothing; the next active reading at +120m is
// measured from +95m (3 points in 25 minutes = 7.2%/h).
func TestRecordBurnsStopsAtIdleStretch(t *testing.T) {
	_, dir := storeAt(t, t0)
	recordAt(t, dir, t0, "1", 40, true, "max")
	recordAt(t, dir, t0+30*60, "1", 44, false, "max")
	recordAt(t, dir, t0+95*60, "1", 44, true, "max")
	if got := burnsIn(dir, t0+95*60); len(got) != 0 {
		t.Fatalf("recorded %+v across an idle stretch", got)
	}
	recordAt(t, dir, t0+120*60, "1", 47, true, "max")
	b := burnsIn(dir, t0+120*60)
	if len(b) != 1 {
		t.Fatalf("burn log = %+v, want one record", b)
	}
	approx(t, "rate", b[0].Rate, 7.2)
}

// The cap applies per window label and tier, newest kept.
func TestBurnLogCapIsPerWindow(t *testing.T) {
	var burn []any
	for i := 0; i < BurnLogMaxPerWindow+5; i++ {
		burn = append(burn, map[string]any{"at": t0 + float64(i), "acct": "1", "label": "7d", "tier": "max", "rate": float64(i)})
	}
	burn = append(burn, map[string]any{"at": t0, "acct": "1", "label": "Fable", "tier": "max", "rate": 1.0})
	kept := parseBurnLog(pruneBurnLog(burn, t0+BurnLogMaxPerWindow+10))
	n7d, nFable := 0, 0
	for _, b := range kept {
		switch b.Label {
		case "7d":
			n7d++
		case "Fable":
			nFable++
		}
	}
	if n7d != BurnLogMaxPerWindow || nFable != 1 {
		t.Fatalf("kept %d 7d and %d Fable records, want %d and 1", n7d, nFable, BurnLogMaxPerWindow)
	}
	for _, b := range kept {
		if b.Label == "7d" {
			if b.Rate != 5 { // records 0..4 are the oldest five, dropped
				t.Fatalf("oldest kept 7d record has rate %v, want 5 (the newest %d kept)", b.Rate, BurnLogMaxPerWindow)
			}
			break
		}
	}
}
