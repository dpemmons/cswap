// The collector tells the usage store which readings are this machine's burn:
// only the active account's, grouped by its credential's tier (DESIGN A28).
package reporting

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

func TestCollect_RecordsActiveBurnWithTier(t *testing.T) {
	clk := testutil.FixedClock(t, fixedNow)
	pct := 40.0
	s := newStore(t, clk, &oauth.FakeClient{
		UsageFn: func(context.Context, string) (map[string]any, error) {
			return map[string]any{"seven_day": map[string]any{"utilization": pct}}, nil
		},
	})
	creds := func(access string) string {
		b, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
			"accessToken": access, "refreshToken": "rt-" + access, "rateLimitTier": "max_20x"}})
		return string(b)
	}
	infos := []AccountInfo{
		{Number: 1, Email: "a@example.com", Creds: creds("at-a"), IsActive: true},
		{Number: 2, Email: "b@example.com", Creds: creds("at-b")},
	}
	CollectUsageEntries(s, infos, nil)
	pct = 45 // both accounts read 5 points higher 25 minutes later
	clk.Advance(25 * time.Minute)
	entries := CollectUsageEntries(s, infos, nil)

	burns := entries["1"].Burns
	if len(burns) != 1 {
		t.Fatalf("burn log = %+v, want exactly one record (the active account's)", burns)
	}
	if b := burns[0]; b.Acct != "1" || b.Tier != "max_20x" || b.Label != "7d" {
		t.Fatalf("record = %+v, want account 1, tier max_20x, 7d", b)
	}
}
