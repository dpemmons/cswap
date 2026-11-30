// The text report counts only attempted repairs under Repairs; one refused
// before anything changed is listed under Skipped with its reason.

package doctor

import (
	"bytes"
	"strings"
	"testing"
)

func TestWriteTextListsRefusedRepairsAsSkipped(t *testing.T) {
	rep := &Report{Repairs: []Repair{
		{Kind: RepairRefreshed, Slot: 14, Result: RepairApplied, Detail: "Refreshed Account-14."},
		{Kind: RepairRefreshed, Slot: 19, Result: RepairRefused, Detail: "Did not refresh Account-19: it is the active account."},
		{Kind: RepairRefreshed, Slot: 21, Result: RepairFailed, Detail: "Could not refresh Account-21."},
	}}
	var out bytes.Buffer
	WriteText(&out, rep)
	text := out.String()

	repairs, skipped, ok := strings.Cut(text, "Skipped (1)")
	if !ok {
		t.Fatalf("no Skipped (1) section:\n%s", text)
	}
	if !strings.Contains(repairs, "Repairs (2)") {
		t.Errorf("Repairs should count the applied and the failed repair only:\n%s", text)
	}
	if strings.Contains(repairs, "Account-19") {
		t.Errorf("the refused refresh is listed among the repairs:\n%s", text)
	}
	if !strings.Contains(skipped, "Did not refresh Account-19") {
		t.Errorf("the refused refresh is missing from Skipped:\n%s", text)
	}
	for _, d := range []string{"Refreshed Account-14.", "Could not refresh Account-21."} {
		if !strings.Contains(repairs, d) {
			t.Errorf("Repairs is missing %q:\n%s", d, text)
		}
	}
}

func TestWriteTextOmitsEmptyRepairSections(t *testing.T) {
	var out bytes.Buffer
	WriteText(&out, &Report{Repairs: []Repair{{Kind: RepairRefreshed, Result: RepairRefused, Detail: "x"}}})
	if strings.Contains(out.String(), "Repairs (") {
		t.Errorf("a report with only refused repairs prints a Repairs heading:\n%s", out.String())
	}
}
