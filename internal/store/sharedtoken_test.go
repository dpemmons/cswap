// Tests for the shared-token refresh guard's derivation (DESIGN A29): which
// INACTIVE slots hold a credential the live login or a differently-labelled
// slot also holds, and that the active row is never one of them.
package store

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

// tokenCreds builds a stored OAuth credential. One refresh token under two
// access tokens is two generations of one lineage, which fingerprint equal.
func tokenCreds(access, refresh string) string {
	return `{"claudeAiOauth":{"accessToken":"` + access + `","refreshToken":"` + refresh + `","expiresAt":4102444800000}}`
}

// TestSharedTokenSlots pins the pure derivation over already-read rows. An
// inactive slot sharing the live login (under any label) or a differently-
// labelled slot is reported; the active row never is, even when its group is
// shared; the live credential joins as its own holder only when no row is
// active.
func TestSharedTokenSlots(t *testing.T) {
	live := tokenCreds("at-live", "rt-live")
	older := tokenCreds("at-old", "rt-live")
	for _, tc := range []struct {
		name string
		rows []TokenHolder
		live string
		want map[string]bool
	}{
		{
			name: "inactive slot holding the live lineage under another label",
			rows: []TokenHolder{
				{Num: "1", Email: "a@x.com", Creds: live, Live: true},
				{Num: "2", Email: "b@x.com", Creds: older},
			},
			// The active row's group is shared too; it is never reported.
			want: map[string]bool{"2": true},
		},
		{
			name: "inactive same-label duplicate of the live login",
			rows: []TokenHolder{
				{Num: "1", Email: "a@x.com", Creds: live, Live: true},
				{Num: "3", Email: "a@x.com", Creds: older},
			},
			want: map[string]bool{"3": true},
		},
		{
			name: "no active row: the live credential still counts",
			rows: []TokenHolder{
				{Num: "1", Email: "a@x.com", Creds: tokenCreds("at-a", "rt-a")},
				{Num: "2", Email: "b@x.com", Creds: older},
			},
			live: live,
			want: map[string]bool{"2": true},
		},
		{
			name: "two inactive slots under two labels",
			rows: []TokenHolder{
				{Num: "1", Email: "a@x.com", Creds: live, Live: true},
				{Num: "2", Email: "b@x.com", Creds: tokenCreds("at-x", "rt-x")},
				{Num: "3", Email: "c@x.com", Org: "org-c", Creds: tokenCreds("at-y", "rt-x")},
			},
			want: map[string]bool{"2": true, "3": true},
		},
		{
			name: "nothing shared",
			rows: []TokenHolder{
				{Num: "1", Email: "a@x.com", Creds: live, Live: true},
				{Num: "2", Email: "b@x.com", Creds: tokenCreds("at-b", "rt-b")},
				{Num: "3", Email: "c@x.com", Creds: ""},
			},
			want: map[string]bool{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SharedTokenSlots(tc.rows, tc.live); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("SharedTokenSlots = %v, want %v", got, tc.want)
			}
		})
	}
}

// sharedTokenStore builds a store over a fresh $HOME with an in-memory Keychain
// (never the developer's login Keychain), seeds the live login as acct1 holding
// live, and the roster 1 (acct1), 2 (acct2), 3 (acct3) with the given backups.
func sharedTokenStore(t *testing.T, liveEmail, live string, backups map[string]string) *Store {
	t.Helper()
	home := t.TempDir()
	testutil.Setenv(t, "HOME", home)
	testutil.Unsetenv(t, "CLAUDE_CONFIG_DIR")
	testutil.Unsetenv(t, "XDG_DATA_HOME")
	s, err := New(Options{Clock: testutil.FixedClock(t, "2026-07-17T09:00:00Z"), Keychain: keychain.NewFake(), Stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := s.SetupDirectories(); err != nil {
		t.Fatalf("SetupDirectories: %v", err)
	}
	writeSequenceRaw(t, s, `{
  "activeAccountNumber": 1, "lastUpdated": "t", "sequence": [1, 2, 3],
  "accounts": {
    "1": {"email": "acct1@x.com", "uuid": "", "organizationUuid": "", "organizationName": "", "added": "t"},
    "2": {"email": "acct2@x.com", "uuid": "", "organizationUuid": "", "organizationName": "", "added": "t"},
    "3": {"email": "acct3@x.com", "uuid": "", "organizationUuid": "", "organizationName": "", "added": "t"}
  }
}`)
	for num, creds := range backups {
		if err := s.Creds.WriteBackup(num, "acct"+num+"@x.com", creds); err != nil {
			t.Fatal(err)
		}
	}
	writeGlobalConfig(t, s, `{"oauthAccount":{"emailAddress":"`+liveEmail+`","organizationUuid":""}}`)
	credPath := filepath.Join(home, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(credPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credPath, []byte(live), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestHoldsSharedToken pins the fresh-read form bootstrap asks: slot 2, an
// inactive slot holding an older generation of the live lineage under its own
// label, holds a shared token; the active slot 1, whose backup is the live
// lineage, does not; slot 3 with its own token does not. With the live login
// unmanaged there is no active row, and every slot holding the live lineage is
// reported.
func TestHoldsSharedToken(t *testing.T) {
	live := tokenCreds("at-live", "rt-live")
	backups := map[string]string{
		"1": live,
		"2": tokenCreds("at-old", "rt-live"),
		"3": tokenCreds("at-3", "rt-3"),
	}

	t.Run("live login managed in slot 1", func(t *testing.T) {
		s := sharedTokenStore(t, "acct1@x.com", live, backups)
		for num, want := range map[string]bool{"1": false, "2": true, "3": false, "9": false} {
			if got := s.HoldsSharedToken(num); got != want {
				t.Errorf("HoldsSharedToken(%s) = %v, want %v", num, got, want)
			}
		}
	})

	t.Run("live login unmanaged", func(t *testing.T) {
		s := sharedTokenStore(t, "stranger@x.com", live, backups)
		for num, want := range map[string]bool{"1": true, "2": true, "3": false} {
			if got := s.HoldsSharedToken(num); got != want {
				t.Errorf("HoldsSharedToken(%s) = %v, want %v", num, got, want)
			}
		}
	})
}
