// Tests for the roster's setAside key (DESIGN A29): how a record's value reads
// as a verdict, the marker and refusal wording every surface shares, and that
// the key survives a store read/rewrite like every other optional record key.
package store

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestSetAsideFromRecord pins the read rule. An object is a verdict with its
// fields; absent, null and false are not; any other value fails CLOSED to a
// verdict with no detail, because the key exists only to refuse.
func TestSetAsideFromRecord(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rec     string
		want    bool
		wantOwn string
	}{
		{name: "absent", rec: `{"email":"a@x.com"}`},
		{name: "null", rec: `{"setAside":null}`},
		{name: "false", rec: `{"setAside":false}`},
		{name: "object", rec: `{"setAside":{"reason":"foreign-token","ownerEmail":"o@x.com","ownerOrg":"org","fingerprint":"fp","at":"t","via":"profile"}}`, want: true, wantOwn: "o@x.com"},
		{name: "empty object", rec: `{"setAside":{}}`, want: true},
		{name: "true fails closed", rec: `{"setAside":true}`, want: true},
		{name: "string fails closed", rec: `{"setAside":"yes"}`, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rec map[string]any
			if err := json.Unmarshal([]byte(tc.rec), &rec); err != nil {
				t.Fatal(err)
			}
			got, ok := SetAsideFromRecord(rec)
			if ok != tc.want {
				t.Fatalf("set aside = %v, want %v", ok, tc.want)
			}
			if got.OwnerEmail != tc.wantOwn {
				t.Errorf("ownerEmail = %q, want %q", got.OwnerEmail, tc.wantOwn)
			}
		})
	}
}

// TestSetAsideMarkerAndRefusal pins the shared wording: the list/TUI marker
// names the owner (or "another account" when unrecorded), and the refusal names
// the slot, its label, the owner and the landing that clears it.
func TestSetAsideMarkerAndRefusal(t *testing.T) {
	if got := (SetAside{OwnerEmail: "o@x.com"}).Marker(); got != "(set aside: holds o@x.com's token)" {
		t.Errorf("Marker = %q", got)
	}
	if got := (SetAside{}).Marker(); got != "(set aside: holds another account's token)" {
		t.Errorf("Marker without owner = %q", got)
	}

	data := &SequenceData{Accounts: map[string]json.RawMessage{
		"5": json.RawMessage(`{"email":"label@x.com","setAside":{"ownerEmail":"o@x.com"}}`),
		"6": json.RawMessage(`{"email":"fine@x.com"}`),
	}}
	msg := SetAsideRefusalFrom(data, "5")
	for _, want := range []string{"Account-5 (label@x.com) is set aside", "holds o@x.com's token", "cswap add --slot 5"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q does not contain %q", msg, want)
		}
	}
	if got := SetAsideRefusalFrom(data, "6"); got != "" {
		t.Errorf("refusal for a slot that is not set aside = %q, want \"\"", got)
	}
	if got := SetAsideRefusalFrom(nil, "5"); got != "" {
		t.Errorf("refusal with no roster = %q, want \"\"", got)
	}
}

// TestSetAsideSurvivesRosterRewrite: the key is one more optional record key,
// so a read/mutate/rewrite of an unrelated field keeps it byte-for-byte (the
// store/sequence.go contract the design relies on for "no new file").
func TestSetAsideSurvivesRosterRewrite(t *testing.T) {
	s := freshStore(t)
	writeSequenceRaw(t, s, `{
  "activeAccountNumber": null,
  "lastUpdated": "t",
  "sequence": [1],
  "accounts": {
    "1": {"email": "a@x.com", "uuid": "", "organizationUuid": "", "organizationName": "", "added": "t", "setAside": {"reason": "foreign-token", "ownerEmail": "o@x.com", "ownerOrg": "", "fingerprint": "fp", "at": "t", "via": "profile"}}
  }
}`)
	data, err := s.ReadSequence()
	if err != nil || data == nil {
		t.Fatalf("ReadSequence: %v", err)
	}
	data.LastUpdated = "t2"
	if err := s.WriteSequence(data); err != nil {
		t.Fatal(err)
	}
	got, ok := s.AccountSetAside("1")
	if !ok || got.OwnerEmail != "o@x.com" || got.Fingerprint != "fp" || got.Via != "profile" {
		t.Errorf("after rewrite AccountSetAside = %+v, %v", got, ok)
	}
}
