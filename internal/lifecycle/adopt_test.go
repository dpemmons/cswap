// Tests for AdoptCredential, the landing doctor's adoption makes (DESIGN A29,
// repair R2): it lifts the setAside verdict like every landing; a .prev that the
// write would displace is stashed first, and when the stash cannot be made
// nothing is written; the confirm hook runs inside the lock and its refusal
// leaves the slot untouched.
package lifecycle

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

func adoptBlob(access, refresh string) string {
	b, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{"accessToken": access, "refreshToken": refresh}})
	return string(b)
}

// failingStash makes WriteUnclaimed fail.
type failingStash struct{ credstore.Store }

func (failingStash) WriteUnclaimed(string, map[string]any) (string, error) {
	return "", errors.New("disk full")
}

// TestAdoptCredentialLandsAndLiftsSetAside: the adopted credential lands, the
// slot's setAside verdict is lifted, what the slot held becomes its .prev, and
// a distinct older .prev is stashed (StashID set) with its fingerprint in the
// manifest row.
func TestAdoptCredentialLandsAndLiftsSetAside(t *testing.T) {
	s := newStore(t)
	older, wrong, own := adoptBlob("a0", "r0"), adoptBlob("a1", "r1"), adoptBlob("a2", "r2")
	seed(t, s, nil, acct{num: "2", email: "b@example.com", creds: older, config: "{}"})
	if err := s.Creds.WriteBackup("2", "b@example.com", wrong); err != nil {
		t.Fatal(err)
	}
	if err := MarkSetAside(s, "2", testVerdict("owner@example.com"), nil); err != nil {
		t.Fatal(err)
	}

	res, err := AdoptCredential(s, AdoptRequest{Num: "2", Creds: own, StashContext: map[string]any{"reason": "doctor-adopt"}})
	if err != nil {
		t.Fatalf("AdoptCredential: %v", err)
	}
	if got, _ := s.ReadAccountCredentials("2", "b@example.com"); got != own {
		t.Errorf("slot 2 = %q, want the adopted credential", got)
	}
	if prev, _ := s.Creds.ReadPrev("2", "b@example.com"); prev != wrong {
		t.Errorf(".prev = %q, want what the slot held before", prev)
	}
	if _, aside := s.AccountSetAside("2"); aside {
		t.Error("adoption did not lift the setAside verdict")
	}
	entries, _ := s.Creds.ListUnclaimed()
	row, ok := entries[res.StashID]
	fp, _ := row["fingerprint"].(string)
	if res.StashID == "" || !ok || row["reason"] != "doctor-adopt" || !strings.HasPrefix(fp, "sha256") {
		t.Errorf("stash = %q row %v, want the displaced older .prev stashed with its fingerprint", res.StashID, row)
	}
}

// TestAdoptCredentialWritesNothingWithoutTheStash: when the displaced .prev
// cannot be stashed, the adoption fails and the slot, its .prev and its
// setAside verdict are as they were. A confirm refusal likewise writes
// nothing.
func TestAdoptCredentialWritesNothingWithoutTheStash(t *testing.T) {
	s := newStore(t)
	older, wrong, own := adoptBlob("a0", "r0"), adoptBlob("a1", "r1"), adoptBlob("a2", "r2")
	seed(t, s, nil, acct{num: "2", email: "b@example.com", creds: older, config: "{}"})
	if err := s.Creds.WriteBackup("2", "b@example.com", wrong); err != nil {
		t.Fatal(err)
	}
	if err := MarkSetAside(s, "2", testVerdict("owner@example.com"), nil); err != nil {
		t.Fatal(err)
	}
	unchanged := func(what string) {
		t.Helper()
		if got, _ := s.ReadAccountCredentials("2", "b@example.com"); got != wrong {
			t.Errorf("%s: slot 2 changed", what)
		}
		if prev, _ := s.Creds.ReadPrev("2", "b@example.com"); prev != older {
			t.Errorf("%s: .prev changed (the older generation would be lost)", what)
		}
		if _, aside := s.AccountSetAside("2"); !aside {
			t.Errorf("%s: setAside lifted without a landing", what)
		}
	}

	refused := errors.New("state changed, re-run")
	if _, err := AdoptCredential(s, AdoptRequest{Num: "2", Creds: own, Confirm: func(*store.SequenceData) error { return refused }}); !errors.Is(err, refused) {
		t.Errorf("confirm refusal err = %v", err)
	}
	unchanged("confirm refused")

	real := s.Creds
	s.Creds = failingStash{real}
	if _, err := AdoptCredential(s, AdoptRequest{Num: "2", Creds: own}); err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Errorf("stash failure err = %v, want a refusal that wrote nothing", err)
	}
	s.Creds = real
	unchanged("stash failed")
}
