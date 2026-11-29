// add refuses a live login whose token another managed account already holds:
// the credential and the identity came from different logins.

package lifecycle

import (
	"strings"
	"testing"
)

func credsWithRefresh(access, refresh string) string {
	return `{"claudeAiOauth": {"accessToken": "` + access + `", "refreshToken": "` + refresh + `", "scopes": ["user:inference"]}}`
}

const bobConfig = `{"oauthAccount":{"emailAddress":"bob@example.com"}}`

// A new add under bob's identity carrying alice's token is refused, and
// nothing is written.
func TestAddRefusesTokenHeldByAnotherAccount(t *testing.T) {
	s := newStore(t)
	alice := credsWithRefresh("at-alice", "rt-alice")
	seed(t, s, ip(1), acct{num: "1", email: "alice@example.com", creds: alice,
		config: `{"oauthAccount":{"emailAddress":"alice@example.com"}}`})
	seedLiveLogin(t, s, "bob@example.com", "", "", "uuid-b", credsWithRefresh("at-other", "rt-alice"))
	before := snapshotStore(t, s)

	err := AddAccount(s, nil, false, nil)
	if err == nil || !strings.Contains(err.Error(), "already stored for Account 1 (alice@example.com)") {
		t.Fatalf("AddAccount err = %v, want the token-clash refusal naming Account 1", err)
	}
	assertStoreUnchanged(t, s, before, "refused add")
	if len(readSeq(t, s).Accounts) != 1 {
		t.Errorf("refused add still recorded an account")
	}
}

// Refresh-in-place for an already-managed bob is refused the same way, and
// bob's existing backup survives.
func TestAddRefreshInPlaceRefusesTokenHeldByAnotherAccount(t *testing.T) {
	s := newStore(t)
	bobOld := credsWithRefresh("at-bob", "rt-bob")
	seed(t, s, ip(1),
		acct{num: "1", email: "alice@example.com", creds: credsWithRefresh("at-alice", "rt-alice"),
			config: `{"oauthAccount":{"emailAddress":"alice@example.com"}}`},
		acct{num: "2", email: "bob@example.com", creds: bobOld, config: bobConfig})
	seedLiveLogin(t, s, "bob@example.com", "", "", "uuid-b", credsWithRefresh("at-alice-2", "rt-alice"))

	err := AddAccount(s, nil, false, nil)
	if err == nil || !strings.Contains(err.Error(), "already stored for Account 1") {
		t.Fatalf("AddAccount err = %v, want the token-clash refusal", err)
	}
	if c, _ := s.ReadAccountCredentials("2", "bob@example.com"); c != bobOld {
		t.Errorf("bob's backup = %q, want it untouched", c)
	}
}

// Re-adding an account whose own slot already holds the same token is the
// ordinary refresh, not a clash.
func TestAddSameAccountSameTokenIsNotAClash(t *testing.T) {
	s := newStore(t)
	bob := credsWithRefresh("at-bob", "rt-bob")
	seed(t, s, ip(1), acct{num: "1", email: "bob@example.com", creds: bob, config: bobConfig})
	seedLiveLogin(t, s, "bob@example.com", "", "", "uuid-b", bob)
	if err := AddAccount(s, nil, false, nil); err != nil {
		t.Fatalf("AddAccount: %v", err)
	}
}

// Without a refresh token the access token is the key.
func TestAddRefusesAccessTokenHeldByAnotherAccount(t *testing.T) {
	s := newStore(t)
	seed(t, s, ip(1), acct{num: "1", email: "alice@example.com", creds: oauthBlob,
		config: `{"oauthAccount":{"emailAddress":"alice@example.com"}}`})
	seedLiveLogin(t, s, "bob@example.com", "", "", "uuid-b", oauthBlob)
	if err := AddAccount(s, nil, false, nil); err == nil {
		t.Fatalf("AddAccount succeeded with alice's access token under bob's identity")
	}
}

// Overwriting a mislabelled slot with --slot is the repair: the slot being
// displaced holds the live token under the wrong name, and that is no clash.
func TestAddSlotOverwritingTheClashingSlotIsAllowed(t *testing.T) {
	s := newStore(t)
	shared := credsWithRefresh("at-bob", "rt-bob")
	seed(t, s, ip(1), acct{num: "1", email: "alice@example.com", creds: shared,
		config: `{"oauthAccount":{"emailAddress":"alice@example.com"}}`})
	seedLiveLogin(t, s, "bob@example.com", "", "", "uuid-b", shared)
	if err := AddAccount(s, ip(1), true, nil); err != nil {
		t.Fatalf("AddAccount --slot 1: %v", err)
	}
	if r := rec(t, readSeq(t, s), "1"); r.str("email") != "bob@example.com" {
		t.Errorf("slot 1 = %q, want bob", r.str("email"))
	}
}

// Displacing one slot does not excuse another that also holds the token.
func TestAddSlotStillRefusesAnotherClashingSlot(t *testing.T) {
	s := newStore(t)
	shared := credsWithRefresh("at-bob", "rt-bob")
	seed(t, s, ip(1),
		acct{num: "1", email: "alice@example.com", creds: shared,
			config: `{"oauthAccount":{"emailAddress":"alice@example.com"}}`},
		acct{num: "2", email: "carol@example.com", creds: shared,
			config: `{"oauthAccount":{"emailAddress":"carol@example.com"}}`})
	seedLiveLogin(t, s, "bob@example.com", "", "", "uuid-b", shared)
	err := AddAccount(s, ip(1), true, nil)
	if err == nil || !strings.Contains(err.Error(), "already stored for Account 2 (carol@example.com)") {
		t.Fatalf("AddAccount err = %v, want the clash with Account 2", err)
	}
}
