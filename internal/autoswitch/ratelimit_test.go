// The rate-limit projection (DESIGN A26, A28): while the usage endpoint answers
// 429 for the active account, the engine decides on its last good reading
// projected forward at a burn rate cswap measured — holding while that stays
// below the threshold, switching before the limit once it does not, and
// failing over as Python did when it has no measured rate at all.

package autoswitch

import (
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/settings"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// weeklyOnly is a usage dict with no 5h window, the shape an Ultra account
// reports.
func weeklyOnly(sevenD float64) map[string]any {
	return map[string]any{"seven_day": win(sevenD, "")}
}

// readAt is the epoch the stale readings below were taken at.
const readAt = 1_000_000.0

// staleEntry is a usage-unknown entry: a last good reading ageS old that is
// past decision trust, with lastError set by the failing fetches since. It
// carries no measured rate.
func staleEntry(u map[string]any, ageS float64, lastError string) usage.UsageEntry {
	fetched := readAt
	return usage.UsageEntry{LastGood: u, AgeS: &ageS, FetchedAt: &fetched,
		LastError: lastError, ConsecutiveFailures: 5}
}

// withRate gives e a measured rate: this machine's most recent burn record,
// a minute before the reading, as another account (the previous one) left it.
func withRate(e usage.UsageEntry, pctPerHour float64) usage.UsageEntry {
	e.Burns = []usage.BurnRecord{{At: readAt - 60, Acct: "9", Label: "7d", Rate: pctPerHour}}
	return e
}

// withFiveHourRate adds a measured 5h rate alongside withRate's 7d one.
func withFiveHourRate(e usage.UsageEntry, pctPerHour float64) usage.UsageEntry {
	e.Burns = append(e.Burns, usage.BurnRecord{At: readAt - 60, Acct: "9", Label: "5h", Rate: pctPerHour})
	return e
}

// trustedStaleEntry is staleEntry still inside decision trust: its decision
// value is the old reading, as Entries reports for a reading under
// TrustMaxAgeS with failures since.
func trustedStaleEntry(u map[string]any, ageS float64) usage.UsageEntry {
	e := staleEntry(u, ageS, "http-429")
	e.TrustExtended = true
	return e
}

// pastTrust is a last-good age just beyond usage.TrustMaxAgeS.
const pastTrust = usage.TrustMaxAgeS + 60

func heldEngine(t *testing.T, active usage.UsageEntry, unhealthy int) (*Engine, *recorder, *fakeSwitcher) {
	t.Helper()
	return heldEngineWith(t, active, dictEntry(weeklyOnly(10)), func(s *settings.AutoSwitchSettings) { s.UnhealthyTicks = unhealthy })
}

func heldEngineWith(t *testing.T, active, cand usage.UsageEntry, tweak func(*settings.AutoSwitchSettings)) (*Engine, *recorder, *fakeSwitcher) {
	t.Helper()
	clk := newClk()
	f := twoAccounts(clk, active, cand)
	s := settings.Default()
	if tweak != nil {
		tweak(&s)
	}
	rec := &recorder{}
	return build(t, f, s, rec, clk, false), rec, f
}

// Far from the threshold (24% read an hour ago at 10%/h projects to ~34%),
// the account is held, not failed over, and the hold names its rate.
func TestRateLimitHoldKeepsAccountFarFromThreshold(t *testing.T) {
	e, rec, _ := heldEngine(t, withRate(staleEntry(weeklyOnly(24), pastTrust, "http-429"), 10), 3)
	for i := 1; i <= 5; i++ {
		if got := e.Tick(); got != NoAction {
			t.Fatalf("tick %d outcome = %v, want NoAction (held)", i, got)
		}
		ns := rec.last("no-switch").(NoSwitchEvent)
		if ns.Reason != "active-rate-limited" || !strings.Contains(ns.Detail, "10.0%/h on 7d") {
			t.Fatalf("tick %d event = %+v, want active-rate-limited naming its rate", i, ns)
		}
		if e.unhealthyTicks != 0 {
			t.Fatalf("tick %d unhealthyTicks = %d, want 0 while held", i, e.unhealthyTicks)
		}
	}
	if rec.count("switch") != 0 {
		t.Errorf("switched during the hold; kinds=%v", rec.kinds())
	}
	if d := e.nextDelay(NoAction); d < NoResetFallbackS {
		t.Errorf("nextDelay = %v, want >= %v (crawl while held)", d, NoResetFallbackS)
	}
}

// There is no fixed age cap: 24% read four hours ago projects to ~64% and is
// still held.
func TestRateLimitHoldHasNoFixedAgeCap(t *testing.T) {
	e, rec, _ := heldEngine(t, withRate(staleEntry(weeklyOnly(24), 4*3600, "http-429"), 10), 1)
	if got := e.Tick(); got != NoAction {
		t.Fatalf("outcome = %v, want NoAction (held)", got)
	}
	if r := reasonOf(t, rec.last("no-switch")); r != "active-rate-limited" {
		t.Fatalf("reason = %q, want active-rate-limited", r)
	}
}

// With no measured rate — a cold start, no history of its own, nothing
// measured on this machine lately — there is nothing to hold on: unhealthy
// counting and failover, as Python did.
func TestRateLimitColdStartFailsOver(t *testing.T) {
	e, rec, _ := heldEngine(t, staleEntry(weeklyOnly(24), pastTrust, "http-429"), 1)
	if got := e.Tick(); got != Switched {
		t.Fatalf("outcome = %v, want Switched (failover); kinds=%v", got, rec.kinds())
	}
	if sw := rec.last("switch").(SwitchEvent); sw.Trigger != "failover" {
		t.Errorf("trigger = %q, want failover", sw.Trigger)
	}
}

// The 2026-11-27 shape: 73% read two hours ago at 10%/h projects past 90%, so
// the engine switches now, proactively, before the limit.
func TestRateLimitProjectionSwitchesBeforeTheLimit(t *testing.T) {
	e, rec, _ := heldEngine(t, withRate(staleEntry(weeklyOnly(73), 2*3600, "http-429"), 10), 3)
	if got := e.Tick(); got != Switched {
		t.Fatalf("outcome = %v, want Switched; kinds=%v", got, rec.kinds())
	}
	if sw := rec.last("switch").(SwitchEvent); sw.Trigger != "proactive" {
		t.Errorf("trigger = %q, want proactive", sw.Trigger)
	}
}

// The measured rate decides: the same 73% read 70 minutes ago is held at the
// previous account's 5%/h (~79%) and switched on at its 20%/h (~96%).
func TestRateLimitProjectionUsesTheMeasuredRate(t *testing.T) {
	reading := func(rate float64) usage.UsageEntry {
		return withRate(staleEntry(weeklyOnly(73), pastTrust+600, "http-429"), rate)
	}
	e, rec, _ := heldEngine(t, reading(5), 3)
	if got := e.Tick(); got != NoAction {
		t.Fatalf("5%%/h: outcome = %v, want NoAction (held)", got)
	}
	if r := reasonOf(t, rec.last("no-switch")); r != "active-rate-limited" {
		t.Fatalf("5%%/h: reason = %q, want active-rate-limited", r)
	}
	e, rec, _ = heldEngine(t, reading(20), 3)
	if got := e.Tick(); got != Switched {
		t.Fatalf("20%%/h: outcome = %v, want Switched; kinds=%v", got, rec.kinds())
	}
	// It projects past 100%, but a projection is an estimate: the switch is
	// proactive, never an at-limit one.
	if sw := rec.last("switch").(SwitchEvent); sw.Trigger != "proactive" {
		t.Errorf("trigger = %q, want proactive", sw.Trigger)
	}
}

// The configured percentile reaches the projection: ten learned rates of 1..10
// %/h give 9 at p90 (80% read 71 minutes ago projects to ~90.6%) and 5 at p50
// (~85.9%).
func TestRateLimitProjectionUsesConfiguredPercentile(t *testing.T) {
	entry := staleEntry(weeklyOnly(80), pastTrust+600, "http-429")
	for i := 1; i <= 10; i++ {
		entry.Burns = append(entry.Burns, usage.BurnRecord{
			At: readAt - usage.RecentLoadS - float64(i)*600, Acct: "9", Label: "7d", Rate: float64(i)})
	}
	e, rec, _ := heldEngineWith(t, entry, dictEntry(weeklyOnly(10)), nil) // default p90
	if got := e.Tick(); got != Switched {
		t.Fatalf("p90: outcome = %v, want Switched; kinds=%v", got, rec.kinds())
	}
	e, rec, _ = heldEngineWith(t, entry, dictEntry(weeklyOnly(10)), func(s *settings.AutoSwitchSettings) { s.BurnPercentile = 50 })
	if got := e.Tick(); got != NoAction {
		t.Fatalf("p50: outcome = %v, want NoAction (held); kinds=%v", got, rec.kinds())
	}
}

// A reading still inside decision trust is decided on its projection too:
// 85% read 40 minutes ago at 10%/h projects past 90%.
func TestRateLimitProjectionAppliesInsideTrust(t *testing.T) {
	e, rec, _ := heldEngine(t, withRate(trustedStaleEntry(weeklyOnly(85), 40*60), 10), 3)
	if got := e.Tick(); got != Switched {
		t.Fatalf("outcome = %v, want Switched; kinds=%v", got, rec.kinds())
	}
	// Control: the same reading fresh (no 429) is below the threshold.
	e, rec, _ = heldEngine(t, dictEntry(weeklyOnly(85)), 3)
	if got := e.Tick(); got != NoAction {
		t.Fatalf("control outcome = %v, want NoAction", got)
	}
	if r := reasonOf(t, rec.last("no-switch")); r != "below-threshold" {
		t.Fatalf("control reason = %q, want below-threshold", r)
	}
}

// A trusted reading projected past 100% still switches proactively: the
// projection is an estimate and never claims the account is at its limit.
func TestRateLimitProjectionNeverClaimsAtLimit(t *testing.T) {
	e, rec, _ := heldEngine(t, withRate(trustedStaleEntry(weeklyOnly(95), 50*60), 10), 3)
	if got := e.Tick(); got != Switched {
		t.Fatalf("outcome = %v, want Switched; kinds=%v", got, rec.kinds())
	}
	if sw := rec.last("switch").(SwitchEvent); sw.Trigger != "proactive" {
		t.Errorf("trigger = %q, want proactive", sw.Trigger)
	}
}

// A trusted reading whose projection is still below the threshold says so.
func TestRateLimitProjectionInsideTrustBelowThreshold(t *testing.T) {
	e, rec, _ := heldEngine(t, withRate(trustedStaleEntry(weeklyOnly(50), 40*60), 10), 3)
	if got := e.Tick(); got != NoAction {
		t.Fatalf("outcome = %v, want NoAction", got)
	}
	ns := rec.last("no-switch").(NoSwitchEvent)
	if ns.Reason != "below-threshold" || !strings.Contains(ns.Detail, "projected") {
		t.Fatalf("event = %+v, want below-threshold naming the projection", ns)
	}
}

// Each case falls outside the projection, even with a measured rate, and
// keeps the original unhealthy counting.
func TestRateLimitProjectionDoesNotApply(t *testing.T) {
	cases := []struct {
		name   string
		active usage.UsageEntry
	}{
		// A 5h window can exhaust within the hour, so 5h accounts never hold,
		// even with both windows' rates measured.
		{"has 5h window", withFiveHourRate(withRate(staleEntry(usageOf(10, 10), pastTrust, "http-429"), 10), 10)},
		// Only a 429 says the endpoint, not the account, is the problem.
		{"other error", withRate(staleEntry(weeklyOnly(24), pastTrust, "http-500"), 10)},
		{"no last good", errEntry("http-429")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, rec, _ := heldEngine(t, tc.active, 3)
			if got := e.Tick(); got != NoAction {
				t.Fatalf("outcome = %v, want NoAction", got)
			}
			if r := reasonOf(t, rec.last("no-switch")); r != "active-usage-unknown" {
				t.Fatalf("reason = %q, want active-usage-unknown", r)
			}
			if e.unhealthyTicks != 1 {
				t.Errorf("unhealthyTicks = %d, want 1", e.unhealthyTicks)
			}
		})
	}
}

// The hold skips the all-candidate escalation fetch while the projection is
// far from the threshold, and makes it once the projection nears it (a switch
// is coming). The http-500 control proves the assertion can see the fetch.
func TestRateLimitProjectionGatesCandidateEscalation(t *testing.T) {
	polledCandidate := func(active usage.UsageEntry) bool {
		clk := newClk()
		// Not due for its scheduled poll, so only an escalation fetches it.
		cand := dictEntry(weeklyOnly(10))
		notDue := float64(clk.Now().Unix()) + 3600
		cand.NextPollAt = &notDue
		f := twoAccounts(clk, active, cand)
		e := build(t, f, settings.Default(), &recorder{}, clk, false)
		e.Tick()
		for _, call := range f.fetchCalls {
			for _, n := range call {
				if n == "2" {
					return true
				}
			}
		}
		return false
	}
	if polledCandidate(withRate(staleEntry(weeklyOnly(24), pastTrust, "http-429"), 10)) {
		t.Errorf("candidate fetched while the projection is far from the threshold")
	}
	// 70% an hour ago projects to ~80%: within the 15-point escalation margin.
	if !polledCandidate(withRate(staleEntry(weeklyOnly(70), pastTrust, "http-429"), 10)) {
		t.Errorf("candidate not fetched while the projection nears the threshold")
	}
	if !polledCandidate(withRate(staleEntry(weeklyOnly(24), pastTrust, "http-500"), 10)) {
		t.Fatalf("control: candidate not fetched for plain unknown usage; the checks above prove nothing")
	}
}

// The slow cadence never sleeps past the projected crossing: 79.5% read an
// hour ago at 10%/h crosses 90% about two minutes later.
func TestRateLimitHoldWakesForTheCrossing(t *testing.T) {
	e, rec, _ := heldEngine(t, withRate(staleEntry(weeklyOnly(79.5), pastTrust, "http-429"), 10), 3)
	if got := e.Tick(); got != NoAction {
		t.Fatalf("outcome = %v, want NoAction (held); kinds=%v", got, rec.kinds())
	}
	d := e.nextDelay(NoAction)
	if d >= NoResetFallbackS {
		t.Fatalf("nextDelay = %v, want under %v so the crossing is not slept through", d, NoResetFallbackS)
	}
	if interval := settings.Default().IntervalSeconds; d < interval {
		t.Fatalf("nextDelay = %v, want at least the interval %v", d, interval)
	}
}

// A measured 100% reading needs no projection: with the endpoint now 429ing,
// it still switches as at-limit, which takes a candidate the proactive gates
// would refuse (93%, above the threshold) and ignores the cooldown.
func TestRateLimitMeasuredAtLimitStaysAtLimit(t *testing.T) {
	e, rec, _ := heldEngineWith(t, withRate(trustedStaleEntry(weeklyOnly(100), 10*60), 10), dictEntry(weeklyOnly(93)), nil)
	if got := e.Tick(); got != Switched {
		t.Fatalf("outcome = %v, want Switched; kinds=%v", got, rec.kinds())
	}
	if sw := rec.last("switch").(SwitchEvent); sw.Trigger != "at-limit" {
		t.Errorf("trigger = %q, want at-limit", sw.Trigger)
	}
}

// Projected past the threshold with no candidate the proactive gates accept
// (every other account above the threshold), the unhealthy count still runs
// and the ungated failover takes the best account left after UnhealthyTicks.
func TestRateLimitProjectionFallsBackToFailover(t *testing.T) {
	// 80% an hour ago at 10%/h projects to ~90%: at the threshold.
	e, rec, _ := heldEngineWith(t, withRate(staleEntry(weeklyOnly(80), pastTrust, "http-429"), 10), dictEntry(weeklyOnly(93)),
		func(s *settings.AutoSwitchSettings) { s.UnhealthyTicks = 3 })
	for i := 1; i < 3; i++ {
		if got := e.Tick(); got == Switched {
			t.Fatalf("tick %d switched; the proactive gates should refuse a 93%% candidate", i)
		}
	}
	if got := e.Tick(); got != Switched {
		t.Fatalf("tick 3 outcome = %v, want Switched (failover); kinds=%v", got, rec.kinds())
	}
	if sw := rec.last("switch").(SwitchEvent); sw.Trigger != "failover" {
		t.Errorf("trigger = %q, want failover", sw.Trigger)
	}
}

// Past trust, a last reading already at 100% is not projected (nothing to
// estimate): it keeps the unhealthy counting and failover it had before A28,
// rather than a capped proactive switch.
func TestRateLimitAtLimitReadingPastTrustCountsUnhealthy(t *testing.T) {
	e, rec, _ := heldEngine(t, withRate(staleEntry(weeklyOnly(100), pastTrust, "http-429"), 10), 3)
	if got := e.Tick(); got != NoAction {
		t.Fatalf("outcome = %v, want NoAction; kinds=%v", got, rec.kinds())
	}
	if r := reasonOf(t, rec.last("no-switch")); r != "active-usage-unknown" {
		t.Fatalf("reason = %q, want active-usage-unknown", r)
	}
}

// A just-switched-in account whose only history is from while it sat idle,
// with nothing else measured, has no rate: it fails over as a cold start
// rather than holding on a 0%/h "measurement" with no end.
func TestRateLimitIdleHistoryIsNotARate(t *testing.T) {
	e := staleEntry(weeklyOnly(44), pastTrust, "http-429")
	e.History = []usage.Sample{
		{At: readAt - 3*3600, Windows: []usage.SampleWindow{{Label: "7d", Pct: 44}}},
		{At: readAt - 3600, Windows: []usage.SampleWindow{{Label: "7d", Pct: 44}}},
	}
	eng, rec, _ := heldEngine(t, e, 1)
	if got := eng.Tick(); got != Switched {
		t.Fatalf("outcome = %v, want Switched (failover); kinds=%v", got, rec.kinds())
	}
	if sw := rec.last("switch").(SwitchEvent); sw.Trigger != "failover" {
		t.Errorf("trigger = %q, want failover", sw.Trigger)
	}
}
