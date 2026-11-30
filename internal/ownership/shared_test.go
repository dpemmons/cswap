// Tests for SharesToken, the shared-token refresh guard's offline predicate
// (DESIGN A29): which holders keep a token that refreshing would rotate out from
// under the live login or a differently-labelled slot.
package ownership

import (
	"reflect"
	"testing"
)

// TestSharesToken pins the rule: a member is reported when another holder of
// its fingerprint is the live login (whatever its label) or carries a different
// label. Same-label slots with no live holder are the plain duplicate warning,
// not this guard; distinct fingerprints and empty credentials never are.
func TestSharesToken(t *testing.T) {
	tok := oauthCreds("at", "rt")
	older := oauthCreds("at-old", "rt") // an older generation of the same lineage
	other := oauthCreds("at-2", "rt-2")
	for _, tc := range []struct {
		name    string
		members []Member
		want    []bool
	}{
		{
			name: "slot sharing the live login under the live label",
			members: []Member{
				{Key: "live", Live: true, Email: "a@x.com", Creds: tok},
				{Key: "3", Email: "a@x.com", Creds: older},
			},
			want: []bool{false, true},
		},
		{
			name: "slot sharing the live login under another label",
			members: []Member{
				{Key: "1", Live: true, Email: "a@x.com", Creds: tok},
				{Key: "2", Email: "b@x.com", Creds: tok},
			},
			// The live holder is reported too: SharesToken is symmetric, and
			// excluding the active row is store.SharedTokenSlots' job.
			want: []bool{true, true},
		},
		{
			name: "two slots, two labels, no live holder",
			members: []Member{
				{Key: "2", Email: "b@x.com", Creds: tok},
				{Key: "3", Email: "c@x.com", Org: "org-c", Creds: older},
			},
			want: []bool{true, true},
		},
		{
			name: "same email, org recorded on one side only, is two labels",
			members: []Member{
				{Key: "2", Email: "b@x.com", Creds: tok},
				{Key: "3", Email: "b@x.com", Org: "org-b", Creds: tok},
			},
			want: []bool{true, true},
		},
		{
			name: "same-label duplicate with no live holder is not shared",
			members: []Member{
				{Key: "2", Email: "B@x.com", Creds: tok},
				{Key: "3", Email: "b@x.com", Creds: older},
			},
			want: []bool{false, false},
		},
		{
			name: "distinct fingerprints are not shared",
			members: []Member{
				{Key: "1", Live: true, Email: "a@x.com", Creds: tok},
				{Key: "2", Email: "b@x.com", Creds: other},
			},
			want: []bool{false, false},
		},
		{
			name: "an empty credential joins no group",
			members: []Member{
				{Key: "1", Live: true, Email: "a@x.com", Creds: ""},
				{Key: "2", Email: "b@x.com", Creds: ""},
			},
			want: []bool{false, false},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SharesToken(tc.members); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("SharesToken = %v, want %v", got, tc.want)
			}
		})
	}
}
