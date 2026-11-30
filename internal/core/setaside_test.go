// setaside_test.go — the auto engine's view of a set-aside slot (DESIGN A29),
// through the frozen autoswitch.Switcher facade *core.Switcher implements. The
// engine picks candidates only from SwitchableAccountNumbers (autoswitch/tick.go)
// and switches only through SwitchTo, so a set-aside slot must be absent from the
// one and refused by the other, with no change to the frozen interface.
package core

import (
	"os"
	"strings"
	"testing"
)

func TestEngineFacadeExcludesSetAside(t *testing.T) {
	sw := newTestSwitcher(t)
	for _, n := range []string{"1", "2", "3"} {
		seedManaged(t, sw, n, "acct"+n+"@x.com", oauthCreds("tok-"+n))
	}
	roster := `{
  "activeAccountNumber": 1,
  "lastUpdated": "2026-07-17T09:00:00Z",
  "sequence": [1, 2, 3],
  "accounts": {
    "1": {"email": "acct1@x.com", "uuid": "", "organizationUuid": "", "organizationName": "", "added": "t"},
    "2": {"email": "acct2@x.com", "uuid": "", "organizationUuid": "", "organizationName": "", "added": "t", "setAside": {"reason": "foreign-token", "ownerEmail": "owner@x.com", "ownerOrg": "", "fingerprint": "fp", "at": "t", "via": "profile"}},
    "3": {"email": "acct3@x.com", "uuid": "", "organizationUuid": "", "organizationName": "", "added": "t"}
  }
}`
	if err := os.WriteFile(sw.SequenceFile, []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	seedLive(t, sw, "acct1@x.com", oauthCreds("tok-1"))

	engine := autoswitchAdapter{sw}
	got := engine.SwitchableAccountNumbers()
	if strings.Join(got, ",") != "1,3" {
		t.Errorf("engine candidates = %v, want [1 3] (slot 2 is set aside)", got)
	}
	if _, err := engine.SwitchTo("2", true); err == nil || !strings.Contains(err.Error(), "is set aside") {
		t.Errorf("engine SwitchTo(2) err = %v, want the set-aside refusal", err)
	}
}
