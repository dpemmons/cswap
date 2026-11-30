// add's passive ownership check (DESIGN A29, ownercheck.go): a live login whose
// token the profile endpoint attributes to another account is refused with
// nothing written, and every answer short of ProfileOK lets the add proceed.

package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// Expiry stamps against newStore's fixed clock (2026-07-17T09:00:00Z).
const (
	farFutureMs = 4102444800000 // 2100-01-01
	longAgoMs   = 1752000000000 // 2025-07-08
)

// credsExpiring is an OAuth credential with an explicit access-token expiry,
// so a test can say whether the owner check may profile it.
func credsExpiring(access, refresh string, expiresAtMs int64) string {
	return `{"claudeAiOauth": {"accessToken": "` + access + `", "refreshToken": "` + refresh +
		`", "expiresAt": ` + strconv.FormatInt(expiresAtMs, 10) + `, "scopes": ["user:inference"]}}`
}

// geLive is ge's live token. No slot holds it, so the offline token-clash check
// (rejectTokenHeldElsewhere) has nothing to say about it: only the server can.
var geLive = credsExpiring("at-ge-live", "rt-ge-live", farFutureMs)

// geAnswer is the profile answer naming ge, the token's real owner.
func geAnswer() oauth.ProfileResult {
	return oauth.ProfileResult{Status: oauth.ProfileOK, AccountUUID: "uuid-ge", Email: "ge@x.com", OrgUUID: "org-g", OrgName: "G"}
}

// seedOwnerRoster is the E4 shape: two managed slots, neither of them ge's.
// Slot 1 is dpemmons, slot 2 is bob.
func seedOwnerRoster(t *testing.T, s *store.Store) {
	t.Helper()
	seed(t, s, ip(1),
		acct{num: "1", email: "dpemmons@x.com", uuid: "uuid-dp",
			creds:  credsExpiring("at-dp", "rt-dp", farFutureMs),
			config: `{"oauthAccount":{"emailAddress":"dpemmons@x.com","accountUuid":"uuid-dp"}}`},
		acct{num: "2", email: "bob@x.com", uuid: "uuid-bob",
			creds:  credsExpiring("at-bob", "rt-bob", farFutureMs),
			config: `{"oauthAccount":{"emailAddress":"bob@x.com","accountUuid":"uuid-bob"}}`})
}

// profileOracle installs a FakeClient whose ProfileDetailed answers res and
// counts calls per access token, and whose Refresh fails the test: the add
// check never refreshes.
func profileOracle(t *testing.T, s *store.Store, res func() oauth.ProfileResult) map[string]int {
	t.Helper()
	calls := map[string]int{}
	s.OAuth = &oauth.FakeClient{
		ProfileDetailedFn: func(_ context.Context, accessToken string) oauth.ProfileResult {
			calls[accessToken]++
			return res()
		},
		RefreshFn: func(context.Context, string) oauth.RefreshOutcome {
			t.Errorf("add refreshed a token; the owner check must never refresh")
			return oauth.RefreshOutcome{Error: oauth.ErrTransient}
		},
	}
	return calls
}

// An add whose live token the server attributes to ge, while ~/.claude.json
// says the login is someone else, is refused as a ValidationError naming both
// accounts, after exactly one profile call, with nothing written: not the new
// slot 3 (E4), not a refresh of the labelled slot, and not the displacement of
// the slot --slot names.
func TestAddRefusesLiveTokenOwnedByAnotherAccount(t *testing.T) {
	tests := []struct {
		name      string
		liveEmail string
		liveUUID  string
		slot      *int
		label     string // the identity the refusal must name besides ge
	}{
		{name: "new add would write slot 3", liveEmail: "carol@x.com", liveUUID: "uuid-carol", label: "carol@x.com"},
		{name: "refresh in place of slot 1", liveEmail: "dpemmons@x.com", liveUUID: "uuid-dp", label: "dpemmons@x.com"},
		{name: "--slot 2 would displace bob", liveEmail: "carol@x.com", liveUUID: "uuid-carol", slot: ip(2), label: "carol@x.com"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			seedOwnerRoster(t, s)
			seedLiveLogin(t, s, tc.liveEmail, "", "", tc.liveUUID, geLive)
			calls := profileOracle(t, s, geAnswer)
			before := snapshotStore(t, s)

			err := AddAccount(s, tc.slot, true, nil)
			if errKind(err) != "ValidationError" {
				t.Fatalf("AddAccount = %v (%q), want the ValidationError owner refusal", err, errKind(err))
			}
			for _, want := range []string{"ge@x.com", tc.label, "nothing was saved"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not mention %q", err.Error(), want)
				}
			}
			assertStoreUnchanged(t, s, before, "refused add")
			data := readSeq(t, s)
			if len(data.Accounts) != 2 {
				t.Errorf("roster has %d accounts after the refusal, want the 2 seeded", len(data.Accounts))
			}
			if c, _ := s.ReadAccountCredentials("1", "dpemmons@x.com"); c != credsExpiring("at-dp", "rt-dp", farFutureMs) {
				t.Errorf("slot 1's backup = %q, want it untouched", c)
			}
			if c, _ := s.ReadAccountCredentials("2", "bob@x.com"); c != credsExpiring("at-bob", "rt-bob", farFutureMs) {
				t.Errorf("slot 2's backup = %q, want it untouched", c)
			}
			if len(calls) != 1 || calls["at-ge-live"] != 1 {
				t.Errorf("profile calls = %v, want exactly one, for the live access token", calls)
			}
		})
	}
}

// Every outcome short of ProfileOK fails open: the add proceeds and writes
// slot 3, even when the non-OK result carries ge's email and uuid (a 429 body
// shaped like a profile is still not an answer). An expired live access token
// is not profiled at all, and a store with no OAuth client skips the check.
func TestAddFailsOpenWithoutProfileOK(t *testing.T) {
	withGe := func(status oauth.ProfileStatus) oauth.ProfileResult {
		r := geAnswer()
		r.Status = status
		return r
	}
	retry := 30.0
	tests := []struct {
		name      string
		creds     string
		noClient  bool
		answer    oauth.ProfileResult
		wantCalls int
	}{
		{name: "rate limited", creds: geLive, wantCalls: 1,
			answer: func() oauth.ProfileResult {
				r := withGe(oauth.ProfileRateLimited)
				r.RetryAfterS, r.Detail = &retry, "http-429"
				return r
			}()},
		{name: "transient", creds: geLive, wantCalls: 1,
			answer: func() oauth.ProfileResult { r := withGe(oauth.ProfileTransient); r.Detail = oauth.ErrTimeout; return r }()},
		{name: "unauthorized", creds: geLive, wantCalls: 1,
			answer: func() oauth.ProfileResult { r := withGe(oauth.ProfileUnauthorized); r.Detail = "http-401"; return r }()},
		{name: "expired access token is never profiled", creds: credsExpiring("at-ge-old", "rt-ge-old", longAgoMs),
			answer: geAnswer(), wantCalls: 0},
		{name: "no OAuth client", creds: geLive, noClient: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			seedOwnerRoster(t, s)
			seedLiveLogin(t, s, "carol@x.com", "", "", "uuid-carol", tc.creds)
			calls := map[string]int{}
			if !tc.noClient {
				calls = profileOracle(t, s, func() oauth.ProfileResult { return tc.answer })
			}

			if err := AddAccount(s, nil, true, nil); err != nil {
				t.Fatalf("AddAccount = %v, want the add to fail open", err)
			}
			if r := rec(t, readSeq(t, s), "3"); r.str("email") != "carol@x.com" {
				t.Errorf("slot 3 = %q, want carol@x.com", r.str("email"))
			}
			if c, _ := s.ReadAccountCredentials("3", "carol@x.com"); c != tc.creds {
				t.Errorf("slot 3's credential = %q, want the live login", c)
			}
			total := 0
			for _, n := range calls {
				total += n
			}
			if total != tc.wantCalls {
				t.Errorf("profile calls = %v, want %d", calls, tc.wantCalls)
			}
		})
	}
}

// A verified owner that Match does not call a mismatch lets the add through.
// The live label records no org while the server names one (add-token and
// pre-org records look like this), and an account whose email changed keeps
// its uuid: neither is evidence against the label.
func TestAddProceedsWhenTheVerifiedOwnerIsTheLogin(t *testing.T) {
	tests := []struct {
		name   string
		answer oauth.ProfileResult
	}{
		{name: "org unrecorded on the live label",
			answer: oauth.ProfileResult{Status: oauth.ProfileOK, AccountUUID: "uuid-carol", Email: "Carol@X.com", OrgUUID: "org-c"}},
		{name: "email changed, same account uuid",
			answer: oauth.ProfileResult{Status: oauth.ProfileOK, AccountUUID: "uuid-carol", Email: "carol.new@x.com", OrgUUID: "org-c"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			seedOwnerRoster(t, s)
			seedLiveLogin(t, s, "carol@x.com", "", "", "uuid-carol", geLive)
			calls := profileOracle(t, s, func() oauth.ProfileResult { return tc.answer })

			if err := AddAccount(s, nil, true, nil); err != nil {
				t.Fatalf("AddAccount = %v, want the verified login saved", err)
			}
			if r := rec(t, readSeq(t, s), "3"); r.str("email") != "carol@x.com" {
				t.Errorf("slot 3 = %q, want carol@x.com", r.str("email"))
			}
			if calls["at-ge-live"] != 1 {
				t.Errorf("profile calls = %v, want one for the live token", calls)
			}
		})
	}
}

// The verdict binds to the credential it was made for. The server names ge,
// and before the lock is taken the live login rotates to a new generation (a
// different fingerprint). The add refuses with "re-run" rather than saving
// bytes nobody checked, and writes nothing.
func TestAddRefusesWhenTheCheckedLoginChanged(t *testing.T) {
	s := newStore(t)
	seedOwnerRoster(t, s)
	seedLiveLogin(t, s, "carol@x.com", "", "", "uuid-carol", geLive)
	rotated := credsExpiring("at-ge-2", "rt-ge-2", farFutureMs)
	credPath := filepath.Join(s.Home, ".claude", ".credentials.json")
	profileOracle(t, s, func() oauth.ProfileResult {
		if err := os.WriteFile(credPath, []byte(rotated), 0o600); err != nil {
			t.Errorf("rotate the live login: %v", err)
		}
		return geAnswer()
	})
	before := snapshotStore(t, s)

	err := AddAccount(s, nil, true, nil)
	if errKind(err) != "ValidationError" {
		t.Fatalf("AddAccount = %v (%q), want a ValidationError", err, errKind(err))
	}
	for _, want := range []string{"changed since", "Re-run", "ge@x.com", "carol@x.com"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not mention %q", err.Error(), want)
		}
	}
	assertStoreUnchanged(t, s, before, "refused add")
}
