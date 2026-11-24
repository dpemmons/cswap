// The rate-limit hold (DESIGN A26): an active account whose usage is unknown
// only because the usage endpoint answers 429 is held on its last good reading
// instead of failed over.

package autoswitch

import (
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/settings"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// weeklyOnly is a usage dict with no 5h window, the shape an Ultra account
// reports.
func weeklyOnly(sevenD float64) map[string]any {
	return map[string]any{"seven_day": win(sevenD, "")}
}

// staleEntry is a usage-unknown entry: a last good reading ageS old that is
// past decision trust, with lastError set by the failing fetches since.
func staleEntry(u map[string]any, ageS float64, lastError string) usage.UsageEntry {
	fetched := 1.0
	return usage.UsageEntry{LastGood: u, AgeS: &ageS, FetchedAt: &fetched,
		LastError: lastError, ConsecutiveFailures: 5}
}

// pastTrust is a last-good age beyond usage.TrustMaxAgeS but inside the hold.
const pastTrust = usage.TrustMaxAgeS + 60

func TestRateLimitHoldKeepsWeeklyOnlyAccount(t *testing.T) {
	clk := newClk()
	f := twoAccounts(clk, staleEntry(weeklyOnly(24), pastTrust, "http-429"), dictEntry(weeklyOnly(10)))
	s := settings.Default()
	s.UnhealthyTicks = 3
	rec := &recorder{}
	e := build(t, f, s, rec, clk, false)

	for i := 1; i <= 5; i++ {
		if got := e.Tick(); got != NoAction {
			t.Fatalf("tick %d outcome = %v, want NoAction (held)", i, got)
		}
		if r := reasonOf(t, rec.last("no-switch")); r != "active-rate-limited" {
			t.Fatalf("tick %d reason = %q, want active-rate-limited", i, r)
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

func TestRateLimitHoldExpiresToFailover(t *testing.T) {
	clk := newClk()
	f := twoAccounts(clk, staleEntry(weeklyOnly(24), RateLimitHoldMaxS+1, "http-429"), dictEntry(weeklyOnly(10)))
	s := settings.Default()
	s.UnhealthyTicks = 1
	rec := &recorder{}
	e := build(t, f, s, rec, clk, false)

	if got := e.Tick(); got != Switched {
		t.Fatalf("outcome = %v, want Switched (failover past the hold cap)", got)
	}
	if sw := rec.last("switch").(SwitchEvent); sw.Trigger != "failover" {
		t.Errorf("trigger = %q, want failover", sw.Trigger)
	}
}

// Each case falls outside the hold and keeps the original unhealthy counting.
func TestRateLimitHoldDoesNotApply(t *testing.T) {
	cases := []struct {
		name   string
		active usage.UsageEntry
	}{
		// Binding window within EscalationMarginPct of the threshold (90-15).
		{"near threshold", staleEntry(weeklyOnly(75), pastTrust, "http-429")},
		// A 5h window can exhaust inside the hold, so 5h accounts never hold.
		{"has 5h window", staleEntry(usageOf(10, 10), pastTrust, "http-429")},
		// Only a 429 says the endpoint, not the account, is the problem.
		{"other error", staleEntry(weeklyOnly(24), pastTrust, "http-500")},
		{"no last good", errEntry("http-429")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := newClk()
			f := twoAccounts(clk, tc.active, dictEntry(weeklyOnly(10)))
			s := settings.Default()
			s.UnhealthyTicks = 3
			rec := &recorder{}
			e := build(t, f, s, rec, clk, false)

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

// The hold skips the all-candidate escalation fetch that unknown active usage
// otherwise triggers every tick. The http-500 control proves the assertion can
// see that fetch.
func TestRateLimitHoldSkipsCandidateEscalation(t *testing.T) {
	polledCandidate := func(lastError string) bool {
		clk := newClk()
		// Not due for its scheduled poll, so only an escalation fetches it.
		cand := dictEntry(weeklyOnly(10))
		notDue := float64(clk.Now().Unix()) + 3600
		cand.NextPollAt = &notDue
		f := twoAccounts(clk, staleEntry(weeklyOnly(24), pastTrust, lastError), cand)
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
	if polledCandidate("http-429") {
		t.Errorf("candidate fetched during the rate-limit hold")
	}
	if !polledCandidate("http-500") {
		t.Fatalf("control: candidate not fetched for plain unknown usage; the check above proves nothing")
	}
}
