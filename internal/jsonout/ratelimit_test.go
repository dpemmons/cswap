package jsonout

import (
	"reflect"
	"testing"
)

// J1: usageRateLimited is an optional key (DESIGN A31): absent unless the
// latest recorded fetch was a 429, and then exactly {usageRateLimited: true} —
// no retry time, no estimate.
func TestRateLimitFields(t *testing.T) {
	if got := RateLimitFields(false); len(got) != 0 {
		t.Errorf("RateLimitFields(false) = %v, want empty", got)
	}
	want := map[string]any{"usageRateLimited": true}
	if got := RateLimitFields(true); !reflect.DeepEqual(got, want) {
		t.Errorf("RateLimitFields(true) = %v, want %v", got, want)
	}
}

// J2: AccountRow carries usageRateLimited only when RowOpts.UsageRateLimited
// is set, and leaves usageStatus / usage as UsageFields made them.
func TestAccountRowRateLimitedKeys(t *testing.T) {
	bare := AccountRow(1, "a@b.com", "", "", true, nil, RowOpts{})
	if _, ok := bare["usageRateLimited"]; ok {
		t.Error("a row that is not rate-limited has a usageRateLimited key")
	}
	reading := map[string]any{"seven_day": map[string]any{"pct": 41.0}}
	row := AccountRow(1, "a@b.com", "", "", true, reading, RowOpts{UsageRateLimited: true})
	if row["usageRateLimited"] != true {
		t.Errorf("usageRateLimited = %#v, want true", row["usageRateLimited"])
	}
	if row["usageStatus"] != "ok" {
		t.Errorf("usageStatus = %v, want ok (a rate-limited row keeps its usageStatus)", row["usageStatus"])
	}
	for _, k := range []string{"usageRetryAt", "rateLimited", "estimatedUsagePct"} {
		if _, ok := row[k]; ok {
			t.Errorf("rate-limited row has unexpected key %q", k)
		}
	}
	stale := AccountRow(1, "a@b.com", "", "", true, nil, RowOpts{UsageRateLimited: true})
	if stale["usageStatus"] != "unavailable" || stale["usageRateLimited"] != true {
		t.Errorf("past trust: usageStatus=%v usageRateLimited=%v, want unavailable/true",
			stale["usageStatus"], stale["usageRateLimited"])
	}
}
