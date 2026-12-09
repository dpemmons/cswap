package ratelimit

import (
	"math"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/settings"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// readAt is the epoch the readings below were taken at.
const readAt = 1_000_000.0

// rateLimited is a 429 entry over a weekly-only reading of sevenD%, ageS old,
// with this machine's most recent 7d burn record (rate %/h) a minute before
// the reading — the same shape as autoswitch's withRate fixture.
func rateLimited(sevenD, ageS, rate float64) usage.UsageEntry {
	fetched := readAt
	return usage.UsageEntry{
		LastGood:            map[string]any{"seven_day": map[string]any{"pct": sevenD}},
		AgeS:                &ageS,
		FetchedAt:           &fetched,
		LastError:           "http-429",
		ConsecutiveFailures: 5,
		Burns:               []usage.BurnRecord{{At: readAt - 60, Acct: "9", Label: "7d", Rate: rate}},
	}
}

func opts() usage.BurnOpts { return BurnOpts(settings.Default()) }

// R1: Projection applies only to a sentinel-free 429 entry whose reading has
// no 5h window and is below its limit, and is usage.Project's figure then
// (DESIGN A26, A28, A31). The "no measured rate" row characterises
// usage.Project, not this package's guard.
func TestProjectionExclusions(t *testing.T) {
	control := rateLimited(40, 2*3600, 10)
	sentinel := control
	sentinel.Sentinel = "token expired"
	other := control
	other.LastError = "http-500"
	noReading := control
	noReading.LastGood = nil
	fiveHour := control
	fiveHour.LastGood = map[string]any{
		"seven_day": map[string]any{"pct": 40.0},
		"five_hour": map[string]any{"pct": 20.0},
	}
	fiveHour.Burns = append(fiveHour.Burns, usage.BurnRecord{At: readAt - 60, Acct: "9", Label: "5h", Rate: 10})
	atLimit := rateLimited(100, 2*3600, 10)
	noRate := control
	noRate.Burns = nil

	for name, e := range map[string]usage.UsageEntry{
		"sentinel":         sentinel,
		"http-500":         other,
		"no reading":       noReading,
		"5h window":        fiveHour,
		"at limit":         atLimit,
		"no measured rate": noRate,
	} {
		t.Run(name, func(t *testing.T) {
			if p, ok := Projection(e, nil, opts()); ok {
				t.Errorf("Projection applied (pct %v), want ok=false", p.Pct)
			}
		})
	}
	t.Run("control", func(t *testing.T) {
		p, ok := Projection(control, nil, opts())
		if !ok {
			t.Fatal("control: Projection did not apply")
		}
		if math.Abs(p.Pct-60) > 1e-9 {
			t.Errorf("control pct = %v, want 60 (40%% + 10%%/h × 2h)", p.Pct)
		}
	})
}

// R2: BurnOpts copies the percentile and converts the history from hours to
// seconds.
func TestBurnOptsFromSettings(t *testing.T) {
	s := settings.Default()
	s.BurnPercentile = 75
	s.BurnHistoryHours = 6
	got := BurnOpts(s)
	if got.Percentile != 75 || got.HistoryS != 6*3600 {
		t.Errorf("BurnOpts = %+v, want {Percentile:75 HistoryS:21600}", got)
	}
}
