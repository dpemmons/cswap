// Tests for the pure ownership detectors (DESIGN A29): the fingerprint grouping
// that tells a same-label duplicate from a shared token, the three-valued
// identity predicate whose mismatch needs positive evidence, and the stricter
// adoption predicate.
package ownership

import (
	"reflect"
	"testing"
)

// oauthCreds builds a stored OAuth credential. Two calls with one refresh token
// and different access tokens are two generations of one lineage, which
// fingerprint equal (spec 04§1.5).
func oauthCreds(access, refresh string) string {
	return `{"claudeAiOauth":{"accessToken":"` + access + `","refreshToken":"` + refresh + `","expiresAt":1}}`
}

// keysOf returns each group's member keys, for compact comparison.
func keysOf(groups []Group) [][]string {
	var out [][]string
	for _, g := range groups {
		var ks []string
		for _, m := range g.Members {
			ks = append(ks, m.Key)
		}
		out = append(out, ks)
	}
	return out
}

func TestGroupsPartitionsByFingerprint(t *testing.T) {
	members := []Member{
		{Key: "live", Live: true, Email: "a@x.com", Creds: oauthCreds("at-live", "rt-a")},
		{Key: "1", Email: "a@x.com", Creds: oauthCreds("at-old", "rt-a")}, // same lineage as live
		{Key: "2", Email: "b@x.com", Creds: oauthCreds("at-b", "rt-b")},
		{Key: "3", Email: "c@x.com", Creds: ""}, // no credential: no fingerprint, no group
		{Key: "4", Email: "d@x.com", Creds: oauthCreds("at-d", "rt-a")},
	}
	groups := Groups(members)
	want := [][]string{{"live", "1", "4"}, {"2"}}
	if got := keysOf(groups); !reflect.DeepEqual(got, want) {
		t.Fatalf("groups = %v, want %v", got, want)
	}
	if got := groups[0].Indices; !reflect.DeepEqual(got, []int{0, 1, 4}) {
		t.Errorf("indices = %v, want [0 1 4]", got)
	}
	if groups[0].Fingerprint == groups[1].Fingerprint || groups[0].Fingerprint == "" {
		t.Errorf("fingerprints %q / %q, want distinct and non-empty", groups[0].Fingerprint, groups[1].Fingerprint)
	}
	if groups[1].Duplicate() || groups[1].Shared() {
		t.Errorf("singleton group reads as duplicate=%v shared=%v, want neither", groups[1].Duplicate(), groups[1].Shared())
	}
}

// TestGroupsSameLabelVersusShared pins the split the duplicate warning and
// doctor both rest on: a same-label duplicate is Duplicate but not Shared, and
// two distinct (email, org) labels on one fingerprint are Shared.
func TestGroupsSameLabelVersusShared(t *testing.T) {
	tok := oauthCreds("at", "rt")
	cases := []struct {
		name          string
		members       []Member
		dup, shared   bool
		wantLabelsLen int
	}{
		{
			name: "same label twice",
			members: []Member{
				{Key: "1", Email: "a@x.com", Org: "o", Creds: tok},
				{Key: "2", Email: "a@x.com", Org: "o", Creds: tok},
			},
			dup: true, shared: false, wantLabelsLen: 1,
		},
		{
			name: "same label, email case differs",
			members: []Member{
				{Key: "1", Email: "A@X.com", Org: "o", Creds: tok},
				{Key: "2", Email: "a@x.com ", Org: "o", Creds: tok},
			},
			dup: true, shared: false, wantLabelsLen: 1,
		},
		{
			name: "different emails",
			members: []Member{
				{Key: "live", Live: true, Email: "dp@x.com", Org: "o1", Creds: tok},
				{Key: "7", Email: "ge@x.com", Org: "o2", Creds: tok},
			},
			dup: true, shared: true, wantLabelsLen: 2,
		},
		{
			name: "same email, different orgs",
			members: []Member{
				{Key: "1", Email: "a@x.com", Org: "o1", Creds: tok},
				{Key: "2", Email: "a@x.com", Org: "o2", Creds: tok},
			},
			dup: true, shared: true, wantLabelsLen: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			groups := Groups(tc.members)
			if len(groups) != 1 {
				t.Fatalf("got %d groups, want 1", len(groups))
			}
			g := groups[0]
			if g.Duplicate() != tc.dup || g.Shared() != tc.shared {
				t.Errorf("duplicate=%v shared=%v, want %v/%v", g.Duplicate(), g.Shared(), tc.dup, tc.shared)
			}
			if n := len(g.Labels()); n != tc.wantLabelsLen {
				t.Errorf("labels = %v, want %d", g.Labels(), tc.wantLabelsLen)
			}
		})
	}
}

// TestMatch pins the three-valued identity predicate. The rows that guard the
// design's hazards: an add-token slot's org "" against a real org is a match
// noted "org unrecorded", never a mismatch; a placeholder email is no evidence;
// a uuid conflict is a mismatch even under an equal email; and a uuid match is
// no match under two real emails that disagree (a backfilled uuid can be a
// foreign token's).
func TestMatch(t *testing.T) {
	cases := []struct {
		name  string
		label Identity
		owner Identity
		want  Verdict
		notes []string
	}{
		{
			name:  "all equal",
			label: Identity{Email: "a@x.com", Org: "o", UUID: "u"},
			owner: Identity{Email: "a@x.com", Org: "o", UUID: "u"},
			want:  Matched,
		},
		{
			name:  "email case-folded equal",
			label: Identity{Email: "A@X.COM", Org: "o"},
			owner: Identity{Email: "a@x.com", Org: "o", UUID: "u"},
			want:  Matched,
		},
		{
			name:  "add-token org unrecorded is a match",
			label: Identity{Email: "a@x.com", Org: ""},
			owner: Identity{Email: "a@x.com", Org: "org-personal", UUID: "u"},
			want:  Matched,
			notes: []string{NoteOrgUnrecorded},
		},
		{
			name:  "owner org unrecorded is a match",
			label: Identity{Email: "a@x.com", Org: "o"},
			owner: Identity{Email: "a@x.com"},
			want:  Matched,
			notes: []string{NoteOrgUnrecorded},
		},
		{
			name:  "uuid conflict under an equal email",
			label: Identity{Email: "a@x.com", Org: "o", UUID: "u1"},
			owner: Identity{Email: "a@x.com", Org: "o", UUID: "u2"},
			want:  Mismatched,
			notes: []string{NoteUUIDDiffers},
		},
		{
			name:  "emails differ, no uuid to explain it",
			label: Identity{Email: "dp@x.com", Org: "o"},
			owner: Identity{Email: "ge@x.com", Org: "o", UUID: "u"},
			want:  Mismatched,
			notes: []string{NoteEmailDiffers},
		},
		{
			// A uuid match does not outvote two real emails that disagree:
			// a slot's blank uuid is backfilled from the token it holds, so
			// a foreign token can lend it its owner's uuid. No mismatch (a
			// renamed account keeps its uuid), and no match either.
			name:  "emails differ, uuid matches",
			label: Identity{Email: "old@x.com", Org: "o", UUID: "u"},
			owner: Identity{Email: "new@x.com", Org: "o", UUID: "u"},
			want:  Inconclusive,
			notes: []string{NoteEmailChangedSameUUID},
		},
		{
			name:  "orgs both present and different",
			label: Identity{Email: "a@x.com", Org: "o1"},
			owner: Identity{Email: "a@x.com", Org: "o2"},
			want:  Mismatched,
			notes: []string{NoteOrgDiffers},
		},
		{
			name:  "orgs differ even when uuid matches",
			label: Identity{Email: "a@x.com", Org: "o1", UUID: "u"},
			owner: Identity{Email: "a@x.com", Org: "o2", UUID: "u"},
			want:  Mismatched,
			notes: []string{NoteOrgDiffers},
		},
		{
			name:  "every disagreement is named",
			label: Identity{Email: "dp@x.com", Org: "o1", UUID: "u1"},
			owner: Identity{Email: "ge@x.com", Org: "o2", UUID: "u2"},
			want:  Mismatched,
			notes: []string{NoteUUIDDiffers, NoteEmailDiffers, NoteOrgDiffers},
		},
		{
			name:  "add-token placeholder is inconclusive",
			label: Identity{Email: "setup-token-3@token.local"},
			owner: Identity{Email: "ge@x.com", Org: "o", UUID: "u"},
			want:  Inconclusive,
			notes: []string{NotePlaceholderEmail, NoteOrgUnrecorded},
		},
		{
			name:  "placeholder with a matching uuid is a match",
			label: Identity{Email: "api-key-12@token.local", UUID: "u"},
			owner: Identity{Email: "ge@x.com", UUID: "u"},
			want:  Matched,
			notes: []string{NotePlaceholderEmail},
		},
		{
			name:  "owner email unknown is inconclusive",
			label: Identity{Email: "a@x.com", Org: "o"},
			owner: Identity{Org: "o"},
			want:  Inconclusive,
			notes: []string{NoteEmailUnrecorded},
		},
		{
			name:  "equal orgs alone prove nothing",
			label: Identity{Email: "", Org: "o"},
			owner: Identity{Email: "a@x.com", Org: "o"},
			want:  Inconclusive,
			notes: []string{NoteEmailUnrecorded},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Match(tc.label, tc.owner)
			if got.Verdict != tc.want {
				t.Errorf("verdict = %v (notes %q), want %v", got.Verdict, got.Notes, tc.want)
			}
			if !reflect.DeepEqual(got.Notes, tc.notes) {
				t.Errorf("notes = %q, want %q", got.Notes, tc.notes)
			}
		})
	}
}

func TestVerdictZeroValueIsInconclusive(t *testing.T) {
	var v Verdict
	if v != Inconclusive || v.String() != "inconclusive" {
		t.Fatalf("zero Verdict = %v, want inconclusive", v)
	}
}

// TestAdoptable pins the stricter adoption predicate: unlike Match, an
// unrecorded org is not tolerated, and a uuid conflict refuses.
func TestAdoptable(t *testing.T) {
	cases := []struct {
		name        string
		slot, owner Identity
		want        bool
	}{
		{"exact", Identity{"a@x.com", "o", "u"}, Identity{"a@x.com", "o", "u"}, true},
		{"email case-folded", Identity{"A@x.com", "o", ""}, Identity{"a@x.com", "o", "u"}, true},
		{"personal, both orgs empty", Identity{"a@x.com", "", ""}, Identity{"a@x.com", "", "u"}, true},
		{"slot org unrecorded", Identity{"a@x.com", "", ""}, Identity{"a@x.com", "o", "u"}, false},
		{"owner org unrecorded", Identity{"a@x.com", "o", ""}, Identity{"a@x.com", "", "u"}, false},
		{"orgs differ", Identity{"a@x.com", "o1", ""}, Identity{"a@x.com", "o2", ""}, false},
		{"uuid conflict", Identity{"a@x.com", "o", "u1"}, Identity{"a@x.com", "o", "u2"}, false},
		{"emails differ", Identity{"a@x.com", "o", "u"}, Identity{"b@x.com", "o", "u"}, false},
		{"both emails empty", Identity{"", "o", ""}, Identity{"", "o", ""}, false},
		{"placeholder slot", Identity{"setup-token-2@token.local", "", ""}, Identity{"setup-token-2@token.local", "", ""}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Adoptable(tc.slot, tc.owner); got != tc.want {
				t.Errorf("Adoptable(%+v, %+v) = %v, want %v", tc.slot, tc.owner, got, tc.want)
			}
		})
	}
}

func TestIsPlaceholderEmail(t *testing.T) {
	for email, want := range map[string]bool{
		"setup-token-1@token.local":   true,
		"api-key-23@token.local":      true,
		"Setup-Token-4@Token.Local":   true,
		"setup-token-@token.local":    false,
		"someone@token.local":         false,
		"setup-token-1@token.local.x": false,
		"a@x.com":                     false,
		"":                            false,
	} {
		if got := IsPlaceholderEmail(email); got != want {
			t.Errorf("IsPlaceholderEmail(%q) = %v, want %v", email, got, want)
		}
	}
}
