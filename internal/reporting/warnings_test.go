// Tests for lockstepUsageWarnings (spec 02§13, issue #117): two slots whose
// usage moves in perfect lockstep are flagged as possibly the same account,
// including slots on a plan with no 5h window (Go-side extension); and for
// duplicateAccountWarnings, whose fingerprint half runs on ownership.Groups
// (DESIGN A29) with its strings unchanged.
package reporting

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// lockstepRows runs lockstepUsageWarnings over slots 1..n holding the given
// lastGood maps, each fresh enough to be decision-grade.
func lockstepRows(lastGoods ...map[string]any) []string {
	age := 10.0
	var infos []AccountInfo
	entries := map[string]usage.UsageEntry{}
	for i, lg := range lastGoods {
		n := i + 1
		infos = append(infos, AccountInfo{Number: n})
		entries[strconv.Itoa(n)] = usage.UsageEntry{LastGood: lg, AgeS: &age}
	}
	return lockstepUsageWarnings(infos, entries)
}

func win(pct float64, resetsAt string) map[string]any {
	w := map[string]any{"pct": pct}
	if resetsAt != "" {
		w["resets_at"] = resetsAt
	}
	return w
}

const (
	reset5h = "2026-10-31T02:50:00.229823+00:00"
	reset7d = "2026-11-05T16:59:59.523980+00:00"
)

func TestLockstepFlagsIdenticalFiveHourAndSevenDay(t *testing.T) {
	lg := map[string]any{"five_hour": win(4, reset5h), "seven_day": win(59, reset7d)}
	got := lockstepRows(lg, lg)
	if len(got) != 1 || !strings.Contains(got[0], "Account-1 and Account-2") {
		t.Fatalf("warnings = %q, want one Account-1/Account-2 warning", got)
	}
}

func TestLockstepSkipsIdleFiveHourWindow(t *testing.T) {
	// A 5h window with nothing scheduled cannot tell two accounts apart, so a
	// row that has one is never compared, even though its 7d matches.
	lg := map[string]any{"five_hour": win(0, ""), "seven_day": win(59, reset7d)}
	if got := lockstepRows(lg, lg); len(got) != 0 {
		t.Fatalf("warnings = %q, want none for idle 5h rows", got)
	}
}

func TestLockstepComparesRowsWithoutFiveHourOnSevenDay(t *testing.T) {
	// A verified Ultra account reports no 5h window at all; two slots holding
	// it are still caught on their 7d window.
	lg := map[string]any{"seven_day": win(69, reset7d)}
	got := lockstepRows(lg, lg)
	if len(got) != 1 || !strings.Contains(got[0], "issue #117") {
		t.Fatalf("warnings = %q, want one lockstep warning", got)
	}
	other := map[string]any{"seven_day": win(70, reset7d)}
	if got := lockstepRows(lg, other); len(got) != 0 {
		t.Fatalf("warnings = %q, want none for differing 7d pct", got)
	}
}

func TestLockstepNeverMatchesFiveHourRowAgainstSevenDayOnlyRow(t *testing.T) {
	withFive := map[string]any{"five_hour": win(4, reset5h), "seven_day": win(69, reset7d)}
	sevenOnly := map[string]any{"seven_day": win(69, reset7d)}
	if got := lockstepRows(withFive, sevenOnly); len(got) != 0 {
		t.Fatalf("warnings = %q, want none across the two row kinds", got)
	}
}

// dupCreds is a stored OAuth credential whose fingerprint is its refresh token.
func dupCreds(access, refresh string) string {
	return `{"claudeAiOauth":{"accessToken":"` + access + `","refreshToken":"` + refresh + `","expiresAt":1}}`
}

const (
	sameCredWarning = " hold the same credential (%s) — one slot's backup was overwritten. " +
		"Log in with the missing account and re-add it: cswap add --slot N"
	bothAuthWarning = " both authenticate as %s — remove or re-login one of them."
)

// TestDuplicateAccountWarnings pins duplicateAccountWarnings' output strings
// and order now that its fingerprint half runs on ownership.Groups (DESIGN
// A29). The first row guards the hazard of that move: a same-label duplicate —
// two slots carrying one label and one token — is not a shared token, but it
// is still a duplicate and must still be flagged.
func TestDuplicateAccountWarnings(t *testing.T) {
	sameCred := func(a, b int, email string) string {
		return "Account-" + strconv.Itoa(a) + " and Account-" + strconv.Itoa(b) + fmt.Sprintf(sameCredWarning, email)
	}
	bothAuth := func(a, b int, email string) string {
		return "Account-" + strconv.Itoa(a) + " and Account-" + strconv.Itoa(b) + fmt.Sprintf(bothAuthWarning, email)
	}
	cases := []struct {
		name  string
		uuids map[int]string // roster uuid per slot; absent = ""
		infos []AccountInfo
		want  []string
	}{
		{
			name: "same-label duplicate is flagged",
			infos: []AccountInfo{
				{Number: 1, Email: "a@x.com", OrgUUID: "o", Creds: dupCreds("at1", "rt")},
				{Number: 2, Email: "a@x.com", OrgUUID: "o", Creds: dupCreds("at2", "rt")},
			},
			want: []string{sameCred(1, 2, "a@x.com")},
		},
		{
			name: "shared token under two labels is flagged",
			infos: []AccountInfo{
				{Number: 3, Email: "dp@x.com", OrgUUID: "o1", Creds: dupCreds("at", "rt")},
				{Number: 7, Email: "ge@x.com", OrgUUID: "o2", Creds: dupCreds("at", "rt")},
			},
			want: []string{sameCred(3, 7, "ge@x.com")},
		},
		{
			name: "every later holder pairs with the first",
			infos: []AccountInfo{
				{Number: 1, Email: "a@x.com", Creds: dupCreds("at", "rt")},
				{Number: 2, Email: "b@x.com", Creds: dupCreds("at", "rt-b")},
				{Number: 3, Email: "c@x.com", Creds: dupCreds("at", "rt")},
				{Number: 4, Email: "d@x.com", Creds: dupCreds("at", "rt")},
			},
			want: []string{sameCred(1, 3, "c@x.com"), sameCred(1, 4, "d@x.com")},
		},
		{
			name:  "fingerprint and identity warnings interleave in row order",
			uuids: map[int]string{1: "u", 2: "u"},
			infos: []AccountInfo{
				{Number: 1, Email: "a@x.com", OrgUUID: "o", Creds: dupCreds("at", "rt")},
				{Number: 2, Email: "a@x.com", OrgUUID: "o", Creds: dupCreds("at", "rt-2")},
				{Number: 3, Email: "c@x.com", Creds: dupCreds("at", "rt")},
			},
			want: []string{bothAuth(1, 2, "a@x.com"), sameCred(1, 3, "c@x.com")},
		},
		{
			name: "no credential never pairs",
			infos: []AccountInfo{
				{Number: 1, Email: "a@x.com"},
				{Number: 2, Email: "a@x.com"},
			},
		},
		{
			name: "distinct tokens are not duplicates",
			infos: []AccountInfo{
				{Number: 1, Email: "a@x.com", Creds: dupCreds("at", "rt-1")},
				{Number: 2, Email: "a@x.com", Creds: dupCreds("at", "rt-2")},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t, nil, nil)
			accounts := map[string]any{}
			var seq []int
			for _, info := range tc.infos {
				seq = append(seq, info.Number)
				accounts[strconv.Itoa(info.Number)] = map[string]any{
					"email": info.Email, "uuid": tc.uuids[info.Number],
					"organizationUuid": info.OrgUUID, "organizationName": "", "added": "t",
				}
			}
			body, err := json.Marshal(map[string]any{
				"activeAccountNumber": nil, "lastUpdated": fixedNow, "sequence": seq, "accounts": accounts,
			})
			if err != nil {
				t.Fatal(err)
			}
			writeSequenceRaw(t, s, string(body))

			got := duplicateAccountWarnings(s, tc.infos)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("warnings =\n  %q\nwant\n  %q", got, tc.want)
			}
		})
	}
}
