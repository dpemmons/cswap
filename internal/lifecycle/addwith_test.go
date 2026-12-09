// AddAccountWith (DESIGN A30): an add whose login comes from a Source other
// than the live one — `cswap login`'s snapshot of a throwaway profile — plus
// the options only that caller sets: KeepRecordedActive, Expect and
// RefuseUnauthorized. The live source must keep `cswap add` byte-identical,
// refusal wording included; every existing add test is the broader pin of that.

package lifecycle

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// The snapshot login fixtures: a fresh generation for bob (slot 2 of
// seedOwnerRoster), and an unmanaged carol in an org. The configs carry a
// marker key so a test can tell the snapshot's config from the live one.
var (
	bobFresh       = credsExpiring("at-bob-fresh", "rt-bob-fresh", farFutureMs)
	bobFreshConfig = `{"oauthAccount":{"emailAddress":"bob@x.com","accountUuid":"uuid-bob","organizationUuid":null,"organizationName":null},"marker":"snapshot-bob"}`
	carolFresh     = credsExpiring("at-carol-fresh", "rt-carol-fresh", farFutureMs)
	carolConfig    = `{"oauthAccount":{"emailAddress":"carol@x.com","accountUuid":"uuid-carol","organizationUuid":"org-c","organizationName":"Carol Org"},"marker":"snapshot-carol"}`
	dpLive         = credsExpiring("at-dp", "rt-dp", farFutureMs)
)

func bobSnapshot() SnapshotSource {
	return NewSnapshotSource("bob@x.com", "", bobFresh, bobFreshConfig)
}

func carolSnapshot() SnapshotSource {
	return NewSnapshotSource("carol@x.com", "org-c", carolFresh, carolConfig)
}

// seedSnapshotWorld is the `cswap login` shape: seedOwnerRoster (slot 1
// dpemmons, recorded active; slot 2 bob) with dpemmons as the live login.
func seedSnapshotWorld(t *testing.T, s *store.Store) {
	t.Helper()
	seedOwnerRoster(t, s)
	seedLiveLogin(t, s, "dpemmons@x.com", "", "", "uuid-dp", dpLive)
}

// readActiveCounter counts reads of Claude Code's live credential: a snapshot
// add must never read it.
type readActiveCounter struct {
	credstore.Store
	reads int
}

func (c *readActiveCounter) ReadActive() (string, bool, error) {
	c.reads++
	return c.Store.ReadActive()
}

// liveFiles returns the live login's two files, which a snapshot add must
// leave byte-identical.
func liveFiles(t *testing.T, s *store.Store) [2][]byte {
	t.Helper()
	var out [2][]byte
	for i, p := range []string{
		filepath.Join(s.Home, ".claude.json"),
		filepath.Join(s.Home, ".claude", ".credentials.json"),
	} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = b
	}
	return out
}

// withBeforeAddLock installs the pre-lock seam for the test.
func withBeforeAddLock(t *testing.T, fn func()) {
	t.Helper()
	prev := beforeAddLock
	beforeAddLock = fn
	t.Cleanup(func() { beforeAddLock = prev })
}

func activeOf(t *testing.T, s *store.Store) int {
	t.Helper()
	data := readSeq(t, s)
	if data.ActiveAccountNumber == nil {
		t.Fatal("activeAccountNumber is null")
	}
	return *data.ActiveAccountNumber
}

// A snapshot of an already-managed account refreshes that account's slot in
// place with exactly the snapshot's bytes: the credential and the config come
// from the source (not Claude Code's active credential, which is never read,
// nor ~/.claude.json), the slot is the snapshot identity's (not the live
// login's), and the live login and every other slot are untouched.
func TestAddWithSnapshotRefreshesItsSlotInPlace(t *testing.T) {
	s := newStore(t)
	seedSnapshotWorld(t, s)
	counter := &readActiveCounter{Store: s.Creds}
	s.Creds = counter
	live := liveFiles(t, s)
	out := captureOut(t)

	if err := AddAccountWith(s, AddOptions{Source: bobSnapshot(), KeepRecordedActive: true}); err != nil {
		t.Fatalf("AddAccountWith(snapshot bob) = %v", err)
	}
	if c, _ := s.ReadAccountCredentials("2", "bob@x.com"); c != bobFresh {
		t.Errorf("slot 2 credential = %q, want the snapshot's", c)
	}
	if g, _ := s.ReadAccountConfig("2", "bob@x.com"); g != bobFreshConfig {
		t.Errorf("slot 2 config = %q, want the snapshot's", g)
	}
	if c, _ := s.ReadAccountCredentials("1", "dpemmons@x.com"); c != dpLive {
		t.Errorf("slot 1 credential = %q, want it untouched", c)
	}
	if n := len(readSeq(t, s).Accounts); n != 2 {
		t.Errorf("roster has %d accounts, want the 2 seeded (a refresh, not a new record)", n)
	}
	if counter.reads != 0 {
		t.Errorf("the live credential was read %d time(s); a snapshot add must not read it", counter.reads)
	}
	if got := liveFiles(t, s); !bytes.Equal(got[0], live[0]) || !bytes.Equal(got[1], live[1]) {
		t.Error("the live login's files changed")
	}
	if o := out.String(); !strings.Contains(o, "Updated credentials") || !strings.Contains(o, " for Account 2 (bob@x.com") {
		t.Errorf("output %q does not report the refresh of Account 2", o)
	}
}

// A snapshot of an unmanaged account is added as a new slot carrying the
// snapshot's credential, config, uuid and org — none of it from the live
// login, whose credential is never read.
func TestAddWithSnapshotAddsANewAccount(t *testing.T) {
	s := newStore(t)
	seedSnapshotWorld(t, s)
	counter := &readActiveCounter{Store: s.Creds}
	s.Creds = counter
	live := liveFiles(t, s)

	if err := AddAccountWith(s, AddOptions{Source: carolSnapshot(), KeepRecordedActive: true}); err != nil {
		t.Fatalf("AddAccountWith(snapshot carol) = %v", err)
	}
	r := rec(t, readSeq(t, s), "3")
	if r.str("email") != "carol@x.com" || r.str("uuid") != "uuid-carol" ||
		r.str("organizationUuid") != "org-c" || r.str("organizationName") != "Carol Org" {
		t.Errorf("slot 3 = %+v, want carol's record from the snapshot config", r.vals)
	}
	if c, _ := s.ReadAccountCredentials("3", "carol@x.com"); c != carolFresh {
		t.Errorf("slot 3 credential = %q, want the snapshot's", c)
	}
	if g, _ := s.ReadAccountConfig("3", "carol@x.com"); g != carolConfig {
		t.Errorf("slot 3 config = %q, want the snapshot's", g)
	}
	if counter.reads != 0 {
		t.Errorf("the live credential was read %d time(s); a snapshot add must not read it", counter.reads)
	}
	if got := liveFiles(t, s); !bytes.Equal(got[0], live[0]) || !bytes.Equal(got[1], live[1]) {
		t.Error("the live login's files changed")
	}
}

// KeepRecordedActive leaves activeAccountNumber where it was at BOTH places an
// add records it — the refresh-in-place path and the new-account path — and
// without it the snapshot add moves it as `cswap add` always has, so the
// option, not the source, is what holds it.
func TestAddWithKeepRecordedActive(t *testing.T) {
	tests := []struct {
		name       string
		src        SnapshotSource
		keep       bool
		wantActive int
	}{
		{name: "refresh in place keeps the recorded slot", src: bobSnapshot(), keep: true, wantActive: 1},
		{name: "new account keeps the recorded slot", src: carolSnapshot(), keep: true, wantActive: 1},
		{name: "refresh in place without the option moves it", src: bobSnapshot(), keep: false, wantActive: 2},
		{name: "new account without the option moves it", src: carolSnapshot(), keep: false, wantActive: 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			seedSnapshotWorld(t, s)
			if err := AddAccountWith(s, AddOptions{Source: tc.src, KeepRecordedActive: tc.keep}); err != nil {
				t.Fatalf("AddAccountWith = %v", err)
			}
			if got := activeOf(t, s); got != tc.wantActive {
				t.Errorf("activeAccountNumber = %d, want %d", got, tc.wantActive)
			}
		})
	}
}

// A source that is not the expected account is refused before anything is
// spent on it — no profile call, no question — with a ValidationError naming
// both accounts, and nothing is written.
func TestAddWithExpectMismatchWritesNothing(t *testing.T) {
	s := newStore(t)
	seedSnapshotWorld(t, s)
	calls := profileOracle(t, s, geAnswer)
	p := &countingPrompter{}
	withPrompter(t, p)
	before := snapshotStore(t, s)

	err := AddAccountWith(s, AddOptions{
		Source: bobSnapshot(), KeepRecordedActive: true,
		Expect: &ExpectedAccount{Email: "carol@x.com", OrgUUID: "org-c", Slot: "3"},
	})
	if errKind(err) != "ValidationError" {
		t.Fatalf("AddAccountWith = %v (%q), want the ValidationError expectation refusal", err, errKind(err))
	}
	for _, want := range []string{"The new login is bob@x.com", "not carol@x.com (organization org-c)", "Nothing was saved"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not mention %q", err.Error(), want)
		}
	}
	assertStoreUnchanged(t, s, before, "refused add")
	if len(calls) != 0 {
		t.Errorf("profile calls = %v, want none: the mismatch is refused before the network", calls)
	}
	if p.calls != 0 {
		t.Errorf("prompted %d time(s) for a refused add", p.calls)
	}
}

// The expectation is re-checked under the lock, against the roster this call
// commits, before the first write. Each rival lands in a window a concurrent
// cswap really has (the profile call, or just before the lock), and the
// baseline is taken after it: "nothing was saved" is a claim about the state
// the refusal found.
func TestAddWithExpectRecheckedUnderTheLock(t *testing.T) {
	t.Run("live identity changed during the profile call", func(t *testing.T) {
		s := newStore(t)
		seedSnapshotWorld(t, s)
		var before map[string][]byte
		profileOracle(t, s, func() oauth.ProfileResult {
			// Another terminal logs in as bob while the check is in flight.
			seedLiveLogin(t, s, "bob@x.com", "", "", "uuid-bob", dpLive)
			before = snapshotStore(t, s)
			return oauth.ProfileResult{Status: oauth.ProfileTransient, Detail: oauth.ErrTimeout}
		})

		err := AddAccountWith(s, AddOptions{Expect: &ExpectedAccount{Email: "dpemmons@x.com"}})
		if errKind(err) != "ValidationError" {
			t.Fatalf("AddAccountWith = %v (%q), want the in-lock expectation refusal", err, errKind(err))
		}
		for _, want := range []string{"The current login is bob@x.com", "not dpemmons@x.com", "Nothing was saved"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q does not mention %q", err.Error(), want)
			}
		}
		assertStoreUnchanged(t, s, before, "refused add")
	})

	t.Run("expected slot's record was removed", func(t *testing.T) {
		s := newStore(t)
		seedSnapshotWorld(t, s)
		var before map[string][]byte
		withBeforeAddLock(t, func() {
			// A concurrent `cswap remove 2`.
			seed(t, s, ip(1), acct{num: "1", email: "dpemmons@x.com", uuid: "uuid-dp", creds: dpLive,
				config: `{"oauthAccount":{"emailAddress":"dpemmons@x.com","accountUuid":"uuid-dp"}}`})
			before = snapshotStore(t, s)
		})

		err := AddAccountWith(s, AddOptions{Source: bobSnapshot(), KeepRecordedActive: true,
			Expect: &ExpectedAccount{Email: "bob@x.com", Slot: "2"}})
		if errKind(err) != "ConfigError" {
			t.Fatalf("AddAccountWith = %v (%q), want the ConfigError refusal", err, errKind(err))
		}
		for _, want := range []string{"Account 2 no longer holds bob@x.com", "Nothing was saved"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q does not mention %q", err.Error(), want)
			}
		}
		assertStoreUnchanged(t, s, before, "refused add")
	})

	t.Run("expected account moved to another slot", func(t *testing.T) {
		s := newStore(t)
		seedSnapshotWorld(t, s)
		var before map[string][]byte
		withBeforeAddLock(t, func() {
			// A concurrent `cswap move 2 4`.
			seed(t, s, ip(1),
				acct{num: "1", email: "dpemmons@x.com", uuid: "uuid-dp", creds: dpLive,
					config: `{"oauthAccount":{"emailAddress":"dpemmons@x.com","accountUuid":"uuid-dp"}}`},
				acct{num: "4", email: "bob@x.com", uuid: "uuid-bob",
					creds:  credsExpiring("at-bob", "rt-bob", farFutureMs),
					config: `{"oauthAccount":{"emailAddress":"bob@x.com","accountUuid":"uuid-bob"}}`})
			before = snapshotStore(t, s)
		})

		err := AddAccountWith(s, AddOptions{Source: bobSnapshot(), KeepRecordedActive: true,
			Expect: &ExpectedAccount{Email: "bob@x.com", Slot: "2"}})
		if errKind(err) != "ConfigError" {
			t.Fatalf("AddAccountWith = %v (%q), want the ConfigError refusal", err, errKind(err))
		}
		for _, want := range []string{"moved from Account 2 to Account 4", "Nothing was saved"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q does not mention %q", err.Error(), want)
			}
		}
		assertStoreUnchanged(t, s, before, "refused add")
	})

	t.Run("expected slot still holds the account", func(t *testing.T) {
		s := newStore(t)
		seedSnapshotWorld(t, s)
		err := AddAccountWith(s, AddOptions{Source: bobSnapshot(), KeepRecordedActive: true,
			Expect: &ExpectedAccount{Email: "bob@x.com", Slot: "2"}})
		if err != nil {
			t.Fatalf("AddAccountWith = %v, want the expected refresh to proceed", err)
		}
		if c, _ := s.ReadAccountCredentials("2", "bob@x.com"); c != bobFresh {
			t.Errorf("slot 2 credential = %q, want the snapshot's", c)
		}
	})
}

// RefuseUnauthorized refuses a login whose unexpired access token the profile
// endpoint answers 401 for, with nothing written. It is best-effort: every
// other answer, an expired token (never profiled) and a store with no OAuth
// client proceed — and without the option a 401 proceeds as it always has.
func TestAddWithRefuseUnauthorized(t *testing.T) {
	unauthorized := oauth.ProfileResult{Status: oauth.ProfileUnauthorized, Detail: "http-401"}
	tests := []struct {
		name      string
		creds     string
		refuse    bool
		noClient  bool
		answer    oauth.ProfileResult
		wantErr   bool
		wantCalls int
	}{
		{name: "401 on a fresh token is refused", creds: carolFresh, refuse: true, answer: unauthorized, wantErr: true, wantCalls: 1},
		{name: "401 without the option proceeds", creds: carolFresh, answer: unauthorized, wantCalls: 1},
		{name: "transient proceeds", creds: carolFresh, refuse: true, wantCalls: 1,
			answer: oauth.ProfileResult{Status: oauth.ProfileTransient, Detail: oauth.ErrTimeout}},
		{name: "rate limited proceeds", creds: carolFresh, refuse: true, wantCalls: 1,
			answer: oauth.ProfileResult{Status: oauth.ProfileRateLimited, Detail: "http-429"}},
		{name: "expired access token is never profiled", creds: credsExpiring("at-carol-old", "rt-carol-old", longAgoMs),
			refuse: true, answer: unauthorized, wantCalls: 0},
		{name: "no OAuth client proceeds", creds: carolFresh, refuse: true, noClient: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			seedSnapshotWorld(t, s)
			calls := map[string]int{}
			if !tc.noClient {
				calls = profileOracle(t, s, func() oauth.ProfileResult { return tc.answer })
			}
			before := snapshotStore(t, s)

			err := AddAccountWith(s, AddOptions{
				Source:             NewSnapshotSource("carol@x.com", "org-c", tc.creds, carolConfig),
				KeepRecordedActive: true,
				RefuseUnauthorized: tc.refuse,
			})
			total := 0
			for _, n := range calls {
				total += n
			}
			if total != tc.wantCalls {
				t.Errorf("profile calls = %v, want %d", calls, tc.wantCalls)
			}
			if tc.wantErr {
				if errKind(err) != "ValidationError" {
					t.Fatalf("AddAccountWith = %v (%q), want the ValidationError refusal", err, errKind(err))
				}
				for _, want := range []string{"rejected the new login's access token", "carol@x.com", "Nothing was saved", "cswap login"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("refusal %q does not mention %q", err.Error(), want)
					}
				}
				assertStoreUnchanged(t, s, before, "refused add")
				return
			}
			if err != nil {
				t.Fatalf("AddAccountWith = %v, want the add to proceed", err)
			}
			if c, _ := s.ReadAccountCredentials("3", "carol@x.com"); c != tc.creds {
				t.Errorf("slot 3 credential = %q, want the snapshot's", c)
			}
		})
	}
}

// A numeric target that was free when the round started is passed as Slot
// with AssumeYes false, so a newcomer that takes the slot before the lock is
// not displaced: the add aborts with nothing changed, exactly as `cswap add
// --slot N` does.
func TestAddWithSnapshotEmptySlotNewcomerAborts(t *testing.T) {
	s := newStore(t)
	seedSnapshotWorld(t, s)
	var before map[string][]byte
	withBeforeAddLock(t, func() {
		// A concurrent `cswap add --slot 5` registers dave there.
		seed(t, s, ip(1),
			acct{num: "1", email: "dpemmons@x.com", uuid: "uuid-dp", creds: dpLive,
				config: `{"oauthAccount":{"emailAddress":"dpemmons@x.com","accountUuid":"uuid-dp"}}`},
			acct{num: "2", email: "bob@x.com", uuid: "uuid-bob",
				creds:  credsExpiring("at-bob", "rt-bob", farFutureMs),
				config: `{"oauthAccount":{"emailAddress":"bob@x.com","accountUuid":"uuid-bob"}}`},
			acct{num: "5", email: "dave@x.com", uuid: "uuid-dave", creds: "cd", config: "gd"})
		before = snapshotStore(t, s)
	})
	p := &countingPrompter{}
	withPrompter(t, p)

	err := AddAccountWith(s, AddOptions{Slot: ip(5), Source: carolSnapshot(), KeepRecordedActive: true})
	if errKind(err) != "ConfigError" {
		t.Fatalf("AddAccountWith = %v (%q), want the ConfigError abort", err, errKind(err))
	}
	for _, want := range []string{"Slot 5", "was free when the command started", "dave@x.com", "Nothing was changed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("abort %q does not mention %q", err.Error(), want)
		}
	}
	assertStoreUnchanged(t, s, before, "aborted add")
	if p.calls != 0 {
		t.Errorf("prompted %d time(s); a free slot asks nothing", p.calls)
	}
}

// A snapshot's refusals name "the new login" and `cswap login`, never "the
// current login": the live login is untouched and may be a different account
// entirely, so blaming it would send the user to fix the wrong thing.
func TestAddWithSnapshotRefusalsNameTheNewLogin(t *testing.T) {
	tests := []struct {
		name     string
		src      SnapshotSource
		oracle   bool
		wantKind string
		want     []string
	}{
		{name: "token owned by another account", oracle: true, wantKind: "ValidationError",
			src: NewSnapshotSource("carol@x.com", "", geLive, `{"oauthAccount":{"emailAddress":"carol@x.com","accountUuid":"uuid-carol"}}`),
			want: []string{"The new login's token belongs to ge@x.com", "but the new login says it is carol@x.com",
				"Run 'cswap login' again and sign in as carol@x.com"}},
		{name: "token already stored for another slot", wantKind: "ValidationError",
			src: NewSnapshotSource("carol@x.com", "", credsExpiring("at-carol", "rt-bob", farFutureMs), `{"oauthAccount":{"emailAddress":"carol@x.com"}}`),
			want: []string{"The new login's token is already stored for Account 2 (bob@x.com)",
				"but the new login says it is carol@x.com", "the new login's credential and account details",
				"sign in as bob@x.com with 'cswap login'", "run 'cswap login' again and sign in as carol@x.com"}},
		{name: "API-key login", wantKind: "ValidationError",
			src:  NewSnapshotSource("carol@x.com", "", "sk-ant-api03-FAKE", `{"oauthAccount":{"emailAddress":"carol@x.com"}}`),
			want: []string{"The new login is an API-key account", "cswap add-token"}},
		{name: "no identity", wantKind: "ConfigError",
			src:  NewSnapshotSource("", "", carolFresh, carolConfig),
			want: []string{"The new login carries no account identity"}},
		{name: "no credential", wantKind: "CredentialReadError",
			src:  NewSnapshotSource("carol@x.com", "org-c", "", carolConfig),
			want: []string{"No credentials found for the new login"}},
		{name: "no config", wantKind: "ConfigError",
			src:  NewSnapshotSource("carol@x.com", "org-c", carolFresh, ""),
			want: []string{"The new login has no Claude config"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			seedSnapshotWorld(t, s)
			if tc.oracle {
				profileOracle(t, s, geAnswer)
			}
			before := snapshotStore(t, s)

			err := AddAccountWith(s, AddOptions{Source: tc.src, KeepRecordedActive: true})
			if errKind(err) != tc.wantKind {
				t.Fatalf("AddAccountWith = %v (%q), want a %s", err, errKind(err), tc.wantKind)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not mention %q", err.Error(), want)
				}
			}
			for _, banned := range []string{"current login", "current credential", "Active login", "current account"} {
				if strings.Contains(err.Error(), banned) {
					t.Errorf("refusal %q blames %q, but the snapshot is not the live login", err.Error(), banned)
				}
			}
			assertStoreUnchanged(t, s, before, "refused add")
		})
	}
}

// The live source's refusals are the text `cswap add` printed before
// AddAccountWith existed, byte for byte: the format strings below are the
// originals, so a wording change made for the snapshot cannot leak into add.
func TestAddLiveRefusalWordingUnchanged(t *testing.T) {
	t.Run("token owned by another account", func(t *testing.T) {
		s := newStore(t)
		seedOwnerRoster(t, s)
		seedLiveLogin(t, s, "carol@x.com", "", "", "uuid-carol", geLive)
		profileOracle(t, s, geAnswer)
		label := ownership.Identity{Email: "carol@x.com", UUID: "uuid-carol"}
		owner := ownership.Identity{Email: "ge@x.com", Org: "org-g", UUID: "uuid-ge"}
		want := fmt.Sprintf("The current login's token belongs to %s, but the current login says it is "+
			"%s (%s). Saving it would file that account's token under %s's name, so nothing was saved. "+
			"Log in again as %s and retry; 'cswap doctor' shows which account each slot's token belongs to.",
			describeIdentity(owner), describeIdentity(label),
			strings.Join(ownership.Match(label, owner).Notes, ", "), "carol@x.com", "carol@x.com")

		if err := AddAccount(s, nil, true, nil); err == nil || err.Error() != want {
			t.Errorf("refusal =\n%v\nwant\n%s", err, want)
		}
	})

	t.Run("login changed since it was checked", func(t *testing.T) {
		s := newStore(t)
		seedOwnerRoster(t, s)
		seedLiveLogin(t, s, "carol@x.com", "", "", "uuid-carol", geLive)
		credPath := filepath.Join(s.Home, ".claude", ".credentials.json")
		profileOracle(t, s, func() oauth.ProfileResult {
			if err := os.WriteFile(credPath, []byte(credsExpiring("at-ge-2", "rt-ge-2", farFutureMs)), 0o600); err != nil {
				t.Errorf("rotate the live login: %v", err)
			}
			return geAnswer()
		})
		want := "The current login says it is carol@x.com, but its token belonged to ge@x.com (organization org-g) when it " +
			"was checked a moment ago, and the login has changed since. Nothing was saved. Re-run the " +
			"command so the login that is there now is checked."

		if err := AddAccount(s, nil, true, nil); err == nil || err.Error() != want {
			t.Errorf("refusal =\n%v\nwant\n%s", err, want)
		}
	})

	t.Run("token already stored for another slot", func(t *testing.T) {
		s := newStore(t)
		seed(t, s, ip(1), acct{num: "1", email: "alice@example.com", creds: credsWithRefresh("at-alice", "rt-alice"),
			config: `{"oauthAccount":{"emailAddress":"alice@example.com"}}`})
		seedLiveLogin(t, s, "bob@example.com", "", "", "uuid-b", credsWithRefresh("at-other", "rt-alice"))
		want := "The current login's token is already stored for Account 1 (alice@example.com), " +
			"but the current login says it is bob@example.com. One login belongs to one account, so either the " +
			"current credential and account details come from different logins, or Account 1 was " +
			"saved under the wrong account. Nothing was saved. If Account 1 is wrong, log in as alice@example.com " +
			"and re-add it, or remove it with 'cswap remove 1'; otherwise log in again as bob@example.com and retry."

		if err := AddAccount(s, nil, false, nil); err == nil || err.Error() != want {
			t.Errorf("refusal =\n%v\nwant\n%s", err, want)
		}
	})

	t.Run("API-key login", func(t *testing.T) {
		s := newStore(t)
		cfg := `{"oauthAccount":{"emailAddress":"alice@example.com","organizationUuid":null},"primaryApiKey":"sk-ant-api03-LIVEKEY"}`
		if err := os.WriteFile(filepath.Join(s.Home, ".claude.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		want := "Active login is an API-key account. Add it with 'cswap --add-token sk-ant-api...' instead of --add-account."

		if err := AddAccount(s, nil, false, nil); err == nil || err.Error() != want {
			t.Errorf("refusal =\n%v\nwant\n%s", err, want)
		}
	})

	t.Run("no live login", func(t *testing.T) {
		s := newStore(t)
		want := "No active Claude account found. Please log in first."
		if err := AddAccount(s, nil, false, nil); err == nil || err.Error() != want {
			t.Errorf("refusal =\n%v\nwant\n%s", err, want)
		}
	})
}

// A nil Source is the live login: AddAccountWith with zero options is
// `cswap add`, capturing Claude Code's active credential and ~/.claude.json and
// recording the slot active.
func TestAddWithNilSourceIsTheLiveLogin(t *testing.T) {
	s := newStore(t)
	seedLiveLogin(t, s, "alice@example.com", "", "", "uuid-a", oauthBlob)
	counter := &readActiveCounter{Store: s.Creds}
	s.Creds = counter

	if err := AddAccountWith(s, AddOptions{}); err != nil {
		t.Fatalf("AddAccountWith(zero options) = %v", err)
	}
	if c, _ := s.ReadAccountCredentials("1", "alice@example.com"); c != oauthBlob {
		t.Errorf("slot 1 credential = %q, want the live login", c)
	}
	if r := rec(t, readSeq(t, s), "1"); r.str("uuid") != "uuid-a" {
		t.Errorf("slot 1 = %+v, want the live identity", r.vals)
	}
	if got := activeOf(t, s); got != 1 {
		t.Errorf("activeAccountNumber = %d, want 1", got)
	}
	if counter.reads == 0 {
		t.Error("the live credential was never read; a nil Source must be the live login")
	}
}

// SnapshotSource returns exactly what it was built from, every call, and maps
// absent material to the domain errors add reports.
func TestSnapshotSourceReturnsItsBytes(t *testing.T) {
	src := NewSnapshotSource("carol@x.com", "org-c", carolFresh, carolConfig)
	for i := 0; i < 2; i++ {
		if e, o, ok := src.Identity(); e != "carol@x.com" || o != "org-c" || !ok {
			t.Errorf("Identity() = (%q, %q, %v)", e, o, ok)
		}
		if c, err := src.Credential(); c != carolFresh || err != nil {
			t.Errorf("Credential() = (%q, %v)", c, err)
		}
		if g, err := src.ConfigText(); g != carolConfig || err != nil {
			t.Errorf("ConfigText() = (%q, %v)", g, err)
		}
	}
	empty := NewSnapshotSource("", "", "", "")
	if _, _, ok := empty.Identity(); ok {
		t.Error("an empty snapshot reports an identity")
	}
	if _, err := empty.Credential(); errKind(err) != "CredentialReadError" {
		t.Errorf("empty Credential() error = %v (%q)", err, errKind(err))
	}
	if _, err := empty.ConfigText(); errKind(err) != "ConfigError" {
		t.Errorf("empty ConfigText() error = %v (%q)", err, errKind(err))
	}
	var _ Source = src
	var _ Source = &src
	var _ Source = LiveSource(nil)
}

// An OAuth login never refreshes an API-key account in place: the key would be
// overwritten by an OAuth credential while the record kept kind api_key. Both
// routes into refreshInPlace — plain `cswap add` of a live login and a
// `cswap login` snapshot — are refused with a ValidationError, and the key and
// the record's kind survive. Deliberate deviation from the Python reference
// (spec 01§5.1), which has no kind check here; add-token's
// rejectCrossKindCollision is the counterpart.
func TestAddRefusesToRefreshAnAPIKeyAccount(t *testing.T) {
	const apiKey = "sk-ant-api03-MANAGED-KEY"
	seedKeyWorld := func(t *testing.T) *store.Store {
		s := newStore(t)
		seed(t, s, ip(1),
			acct{num: "1", email: "dpemmons@x.com", uuid: "uuid-dp", creds: dpLive,
				config: `{"oauthAccount":{"emailAddress":"dpemmons@x.com","accountUuid":"uuid-dp"}}`},
			acct{num: "2", email: "key@x.com", kind: "api_key", creds: apiKey, config: "g2"},
		)
		return s
	}
	keyKept := func(t *testing.T, s *store.Store, err error) {
		t.Helper()
		if errKind(err) != "ValidationError" || !strings.Contains(err.Error(), "is an API-key account; an OAuth login cannot refresh it") {
			t.Fatalf("add = %v (%q), want the API-key refresh refusal", err, errKind(err))
		}
		if c, _ := s.ReadAccountCredentials("2", "key@x.com"); c != apiKey {
			t.Errorf("slot 2 credential = %q, want the API key kept", c)
		}
		if k := rec(t, readSeq(t, s), "2").str("kind"); k != "api_key" {
			t.Errorf("slot 2 kind = %q, want api_key", k)
		}
	}
	t.Run("cswap add of the live login", func(t *testing.T) {
		s := seedKeyWorld(t)
		seedLiveLogin(t, s, "key@x.com", "", "", "uuid-key", oauthBlob)
		keyKept(t, s, AddAccount(s, nil, false, nil))
	})
	t.Run("cswap login snapshot", func(t *testing.T) {
		s := seedKeyWorld(t)
		seedLiveLogin(t, s, "dpemmons@x.com", "", "", "uuid-dp", dpLive)
		cfg := `{"oauthAccount":{"emailAddress":"key@x.com","accountUuid":"uuid-key","organizationUuid":null,"organizationName":null}}`
		err := AddAccountWith(s, AddOptions{
			Source:             NewSnapshotSource("key@x.com", "", oauthBlob, cfg),
			KeepRecordedActive: true,
		})
		keyKept(t, s, err)
	})
}
