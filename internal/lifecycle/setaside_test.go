// Tests for the setAside writer and its clearing at every credential landing
// (DESIGN A29): MarkSetAside records the verdict and touches nothing else in the
// record; add, add --slot, add-token and add-token --slot each lift it, because
// the credential that lands is the one the user chose to put there; a refresh
// persisting a rotated credential is not a landing and keeps it; and an add of
// the verdict's own credential, unverified, is refused.
package lifecycle

import (
	"errors"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// testVerdict is a doctor-shaped set-aside verdict naming owner.
func testVerdict(owner string) store.SetAside {
	return store.SetAside{Reason: "foreign-token", OwnerEmail: owner, Fingerprint: "fp-1", Via: "profile"}
}

// TestMarkSetAsideWritesVerdictAndKeepsRecord: the verdict lands under the
// setAside key with At stamped from the store clock, appended after the
// record's existing keys, every one of which survives.
func TestMarkSetAsideWritesVerdictAndKeepsRecord(t *testing.T) {
	s := newStore(t)
	seed(t, s, ip(1), acct{num: "1", email: "alice@example.com", alias: "work", disabled: true, creds: "x", config: "y"})

	if err := MarkSetAside(s, "1", testVerdict("owner@example.com"), nil); err != nil {
		t.Fatalf("MarkSetAside: %v", err)
	}
	got, ok := s.AccountSetAside("1")
	if !ok {
		t.Fatal("slot 1 is not set aside after MarkSetAside")
	}
	want := store.SetAside{Reason: "foreign-token", OwnerEmail: "owner@example.com", Fingerprint: "fp-1", Via: "profile", At: "2026-07-17T09:00:00Z"}
	if got != want {
		t.Errorf("verdict = %+v, want %+v", got, want)
	}
	r := rec(t, readSeq(t, s), "1")
	if r.str("alias") != "work" || !r.boolVal("disabled") || r.str("email") != "alice@example.com" {
		t.Errorf("record lost a key: %+v", r.vals)
	}
	if keys := r.keys; keys[len(keys)-1] != store.SetAsideKey {
		t.Errorf("setAside not appended last: %v", keys)
	}
}

// TestMarkSetAsideConfirmAbortsWrite: doctor's in-lock re-check refusing (the
// slot's fingerprint changed since it was verified) leaves the roster untouched
// and returns the refusal; an unknown slot is AccountNotFound.
func TestMarkSetAsideConfirmAbortsWrite(t *testing.T) {
	s := newStore(t)
	seed(t, s, ip(1), acct{num: "1", email: "alice@example.com", creds: "x", config: "y"})

	changed := errors.New("state changed, re-run")
	calls := 0
	err := MarkSetAside(s, "1", testVerdict("owner@example.com"), func(data *store.SequenceData) error {
		calls++
		if data == nil {
			t.Error("confirm got no roster")
		}
		return changed
	})
	if !errors.Is(err, changed) || calls != 1 {
		t.Fatalf("err = %v (confirm calls %d), want the confirm error once", err, calls)
	}
	if _, ok := s.AccountSetAside("1"); ok {
		t.Error("slot set aside although confirm refused")
	}

	if err := MarkSetAside(s, "9", testVerdict("owner@example.com"), nil); errKind(err) != string(cerr.KindAccountNotFound) {
		t.Errorf("unknown slot err = %v, want AccountNotFoundError", err)
	}
}

// TestCredentialLandingClearsSetAside pins every landing site. Each subtest sets
// the slot aside with the real writer, lands a credential the way the user
// would, and asserts the key is gone. A refresh persisting a rotated credential
// is not a landing: it keeps the key.
func TestCredentialLandingClearsSetAside(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, s *store.Store) (num string)
		land      func(t *testing.T, s *store.Store) error
		wantClear bool
	}{
		{
			name: "add (refresh in place)",
			setup: func(t *testing.T, s *store.Store) string {
				seed(t, s, ip(1), acct{num: "1", email: "alice@example.com", creds: "old", config: `{"oauthAccount":{"emailAddress":"alice@example.com"}}`})
				seedLiveLogin(t, s, "alice@example.com", "", "", "uuid-a", oauthBlob)
				return "1"
			},
			land:      func(t *testing.T, s *store.Store) error { return AddAccount(s, nil, false, nil) },
			wantClear: true,
		},
		{
			name: "add --slot N",
			setup: func(t *testing.T, s *store.Store) string {
				seed(t, s, ip(1), acct{num: "1", email: "alice@example.com", creds: "old", config: `{"oauthAccount":{"emailAddress":"alice@example.com"}}`})
				seedLiveLogin(t, s, "alice@example.com", "", "", "uuid-a", oauthBlob)
				return "1"
			},
			land:      func(t *testing.T, s *store.Store) error { return AddAccount(s, ip(1), false, nil) },
			wantClear: true,
		},
		{
			name: "add-token (refresh in place)",
			setup: func(t *testing.T, s *store.Store) string {
				if err := AddAccountFromToken(s, "sk-ant-oat01-OLD", sp("me@example.com"), nil, false); err != nil {
					t.Fatal(err)
				}
				return "1"
			},
			land: func(t *testing.T, s *store.Store) error {
				return AddAccountFromToken(s, "sk-ant-oat01-NEW", sp("me@example.com"), nil, false)
			},
			wantClear: true,
		},
		{
			name: "add-token --slot N",
			setup: func(t *testing.T, s *store.Store) string {
				if err := AddAccountFromToken(s, "sk-ant-oat01-OLD", sp("me@example.com"), nil, false); err != nil {
					t.Fatal(err)
				}
				return "1"
			},
			land: func(t *testing.T, s *store.Store) error {
				return AddAccountFromToken(s, "sk-ant-oat01-NEW", sp("me@example.com"), sp("1"), false)
			},
			wantClear: true,
		},
		{
			name: "a refresh persisting a rotated credential is not a landing",
			setup: func(t *testing.T, s *store.Store) string {
				seed(t, s, ip(1), acct{num: "1", email: "alice@example.com", creds: "old", config: "y"})
				return "1"
			},
			land: func(t *testing.T, s *store.Store) error {
				return s.PersistBackupCredentials("1", "alice@example.com", oauthBlob)
			},
			wantClear: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			num := tc.setup(t, s)
			if err := MarkSetAside(s, num, testVerdict("owner@example.com"), nil); err != nil {
				t.Fatalf("MarkSetAside: %v", err)
			}
			if err := tc.land(t, s); err != nil {
				t.Fatalf("landing: %v", err)
			}
			_, still := s.AccountSetAside(num)
			if still == tc.wantClear {
				t.Errorf("after the landing set aside = %v, want %v", still, !tc.wantClear)
			}
		})
	}
}

// TestAddRefusesToRelandSetAsideCredential pins the lifting rule's one refusal
// (setaside.go): an add whose owner check failed open — the access token
// expired here, so nothing was asked — does not lift a set-aside verdict by
// landing the very credential it was reached on. Slot 1 (carol) was set aside
// holding ge's token, the live login still carries those bytes under carol's
// label, and add, add --slot 1 and add --slot 2 (which would migrate slot 1)
// are each refused as a ValidationError with nothing written: the key stays,
// slot 1 keeps its bytes, and no slot 2 appears. The positive arms: a
// different credential (a fresh login) lifts it with no evidence, and the same
// credential lifts it when the profile endpoint has just named carol its
// owner.
func TestAddRefusesToRelandSetAsideCredential(t *testing.T) {
	foreign := credsExpiring("at-ge", "rt-ge", longAgoMs)
	fp := *oauth.CredentialFingerprint(foreign)
	carolCfg := `{"oauthAccount":{"emailAddress":"carol@x.com","accountUuid":"uuid-carol"}}`
	for _, tc := range []struct {
		name      string
		slot      *int
		live      string
		verified  bool
		wantClear bool
	}{
		{"add (refresh in place)", nil, foreign, false, false},
		{"add --slot 1", ip(1), foreign, false, false},
		{"add --slot 2 migrating slot 1", ip(2), foreign, false, false},
		{"a fresh login lifts it", nil, credsExpiring("at-carol", "rt-carol", longAgoMs), false, true},
		{"the same bytes verified as carol's lift it", nil, credsExpiring("at-ge", "rt-ge", farFutureMs), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			seed(t, s, ip(1), acct{num: "1", email: "carol@x.com", uuid: "uuid-carol", creds: foreign, config: carolCfg})
			verdict := testVerdict("ge@x.com")
			verdict.Fingerprint = fp
			if err := MarkSetAside(s, "1", verdict, nil); err != nil {
				t.Fatalf("MarkSetAside: %v", err)
			}
			seedLiveLogin(t, s, "carol@x.com", "", "", "uuid-carol", tc.live)
			if tc.verified {
				profileOracle(t, s, func() oauth.ProfileResult {
					return oauth.ProfileResult{Status: oauth.ProfileOK, AccountUUID: "uuid-carol", Email: "carol@x.com"}
				})
			}

			err := AddAccount(s, tc.slot, true, nil)

			_, still := s.AccountSetAside("1")
			if tc.wantClear {
				if err != nil {
					t.Fatalf("AddAccount: %v", err)
				}
				if still {
					t.Errorf("slot 1 is still set aside after a landing that is evidence of carol's own login")
				}
				return
			}
			if errKind(err) != string(cerr.KindValidation) || !strings.Contains(err.Error(), "is set aside because this same login") {
				t.Fatalf("err = %v, want the set-aside re-landing refusal", err)
			}
			if !still {
				t.Errorf("the set-aside verdict was lifted by re-landing the credential it was reached on")
			}
			if got, _ := s.ReadAccountCredentials("1", "carol@x.com"); got != foreign {
				t.Errorf("slot 1's backup changed on a refused add")
			}
			if _, present := readSeq(t, s).Accounts["2"]; present {
				t.Errorf("a refused add --slot 2 created slot 2")
			}
		})
	}
}

// TestAddDisplacingSetAsideSlotRefusesItsCredential pins the displacement half
// of the re-landing refusal (rejectSetAsideDisplacement). Slot 1 (carol, no
// org) is set aside holding ge's token, and the live login carries those same
// bytes, unverified (its access token expired), under another label. `add
// --slot 1 -y` would displace carol's record — and its verdict — and land ge's
// token under the new label, so it is refused with nothing written: for a
// third identity, and for carol under an organization, which is another
// identity to the exact (email, org) comparison. The live login labelled ge
// himself, the verdict's own owner, takes the slot: that is the repair.
func TestAddDisplacingSetAsideSlotRefusesItsCredential(t *testing.T) {
	foreign := credsExpiring("at-ge", "rt-ge", longAgoMs)
	fp := *oauth.CredentialFingerprint(foreign)
	for _, tc := range []struct {
		name, email, org string
		wantLand         bool
	}{
		{"a third identity", "dave@x.com", "", false},
		{"the same email under an organization", "carol@x.com", "org-a", false},
		{"the verdict's owner", "ge@x.com", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			seed(t, s, ip(1), acct{num: "1", email: "carol@x.com", uuid: "uuid-carol", creds: foreign,
				config: `{"oauthAccount":{"emailAddress":"carol@x.com","accountUuid":"uuid-carol"}}`})
			verdict := testVerdict("ge@x.com")
			verdict.Fingerprint = fp
			if err := MarkSetAside(s, "1", verdict, nil); err != nil {
				t.Fatalf("MarkSetAside: %v", err)
			}
			seedLiveLogin(t, s, tc.email, tc.org, "", "", foreign)

			err := AddAccount(s, ip(1), true, nil)

			_, still := s.AccountSetAside("1")
			if tc.wantLand {
				if err != nil {
					t.Fatalf("AddAccount: %v", err)
				}
				if still {
					t.Errorf("slot 1 is still set aside after its verdict's owner took it")
				}
				if got := rec(t, readSeq(t, s), "1").str("email"); got != tc.email {
					t.Errorf("slot 1 is labelled %q, want %q", got, tc.email)
				}
				return
			}
			if errKind(err) != string(cerr.KindValidation) || !strings.Contains(err.Error(), "carries that same credential") {
				t.Fatalf("err = %v, want the set-aside displacement refusal", err)
			}
			if !still {
				t.Errorf("the set-aside verdict was dropped by displacing its record with the same foreign bytes")
			}
			if got := rec(t, readSeq(t, s), "1").str("email"); got != "carol@x.com" {
				t.Errorf("slot 1 is labelled %q after a refused add, want carol@x.com", got)
			}
			if got, _ := s.ReadAccountCredentials("1", "carol@x.com"); got != foreign {
				t.Errorf("slot 1's backup changed on a refused add")
			}
		})
	}
}

// TestAddSavesTheLoginASetAsideSlotWasVerifiedToHold pins the token-clash
// exemption (rejectTokenHeldElsewhere, setAsideNamesLabel): the shape doctor
// leaves after relabelling the live login (b's token, once labelled a) onto
// b's slot 2 and setting aside both slot 2 (holding c's token) and slot 1
// (labelled a, holding the live login's own bytes, verified as b's). `cswap add
// --slot 2` and plain `cswap add` save the live login into slot 2 and lift its
// verdict; slot 1 keeps its verdict and its bytes. Without slot 1's verdict, or
// with a verdict naming another owner, the clash is refused as before.
func TestAddSavesTheLoginASetAsideSlotWasVerifiedToHold(t *testing.T) {
	live := credsExpiring("at-b-live", "rt-b-live", longAgoMs)
	slot2 := credsExpiring("at-c", "rt-c", longAgoMs)
	for _, tc := range []struct {
		name       string
		slot       *int
		slot1Aside bool
		owner      string
		wantSaved  bool
	}{
		{"add --slot 2", ip(2), true, "b@x.com", true},
		{"add (refresh in place)", nil, true, "b@x.com", true},
		{"slot 1 not set aside", ip(2), false, "", false},
		{"slot 1's verdict names another owner", ip(2), true, "z@x.com", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			seed(t, s, ip(2),
				acct{num: "1", email: "a@x.com", creds: live, config: `{"oauthAccount":{"emailAddress":"a@x.com"}}`},
				acct{num: "2", email: "b@x.com", creds: slot2, config: `{"oauthAccount":{"emailAddress":"b@x.com"}}`})
			if tc.slot1Aside {
				v := testVerdict(tc.owner)
				v.Fingerprint = *oauth.CredentialFingerprint(live)
				if err := MarkSetAside(s, "1", v, nil); err != nil {
					t.Fatalf("MarkSetAside 1: %v", err)
				}
			}
			v2 := testVerdict("c@x.com")
			v2.Fingerprint = *oauth.CredentialFingerprint(slot2)
			if err := MarkSetAside(s, "2", v2, nil); err != nil {
				t.Fatalf("MarkSetAside 2: %v", err)
			}
			seedLiveLogin(t, s, "b@x.com", "", "", "", live)

			err := AddAccount(s, tc.slot, true, nil)

			if !tc.wantSaved {
				if errKind(err) != string(cerr.KindValidation) || !strings.Contains(err.Error(), "already stored for Account 1") {
					t.Fatalf("err = %v, want the token-held-elsewhere refusal", err)
				}
				if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != slot2 {
					t.Errorf("slot 2's backup changed on a refused add")
				}
				return
			}
			if err != nil {
				t.Fatalf("AddAccount: %v", err)
			}
			if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != live {
				t.Errorf("slot 2 does not hold the live login after the add")
			}
			if _, aside := s.AccountSetAside("2"); aside {
				t.Errorf("slot 2 is still set aside after its own login landed")
			}
			if _, aside := s.AccountSetAside("1"); !aside {
				t.Errorf("slot 1 lost its verdict: the exemption must only stop it blocking the add")
			}
			if got, _ := s.ReadAccountCredentials("1", "a@x.com"); got != live {
				t.Errorf("slot 1's backup changed")
			}
		})
	}
}

// setAsideNamesLabel is positive evidence only for the very bytes the verdict
// was reached on: the same owner carrying any other credential is not named by
// it. Both callers happen to compare fingerprints too today, so this pins the
// function's own contract rather than relying on them.
func TestSetAsideNamesLabelOnlyForTheVerdictsBytes(t *testing.T) {
	verdictCreds := credsWithRefresh("at-1", "rt-verdict")
	fp := oauth.CredentialFingerprint(verdictCreds)
	if fp == nil {
		t.Fatal("fixture: no fingerprint")
	}
	a := store.SetAside{Reason: "foreign-token", OwnerEmail: "bob@example.com", Fingerprint: *fp, Via: "profile"}

	if !setAsideNamesLabel(a, verdictCreds, "bob@example.com", "") {
		t.Fatal("the verdict's own bytes under the owner's label must be named")
	}
	if setAsideNamesLabel(a, credsWithRefresh("at-2", "rt-other"), "bob@example.com", "") {
		t.Fatal("another credential under the owner's label was treated as the verdict's")
	}
	if setAsideNamesLabel(a, verdictCreds, "carol@example.com", "") {
		t.Fatal("the verdict's bytes under another label were treated as the owner's")
	}
}
