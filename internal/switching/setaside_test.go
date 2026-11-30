// Tests for the set-aside refusal on every switch path (DESIGN A29): a slot
// whose stored credential holds another account's token is never a switch
// target — not by number, not with --force, not by rotation, not by the `best`
// strategy, not on the fresh-machine path. There is no override. Switching
// away from a set-aside slot lifts the verdict only when the login backed up
// into it is verified as its own.
package switching

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// setAsideVerdict is a roster setAside object naming owner as the token's
// verified holder.
func setAsideVerdict(owner string) map[string]any {
	return map[string]any{
		"reason": "foreign-token", "ownerEmail": owner, "ownerOrg": "",
		"fingerprint": "fp", "at": "2026-11-29T10:00:00Z", "via": "profile",
	}
}

// setAsideStore seeds slots 1..3, every one switchable, with the live login on
// slot 1 (own bytes, recorded active) and the slots in aside carrying a setAside
// verdict. It returns the store and each slot's backup credential.
func setAsideStore(t *testing.T, aside map[string]bool) (*store.Store, map[string]string) {
	t.Helper()
	s := newTestStore(t, nil)
	creds := map[string]string{}
	recs := map[string]json.RawMessage{}
	for _, num := range []string{"1", "2", "3"} {
		email := "acc" + num + "@x.com"
		fields := map[string]any{"email": email, "organizationUuid": ""}
		if aside[num] {
			fields["setAside"] = setAsideVerdict("owner@x.com")
		}
		recs[num] = record(fields)
		creds[num] = oauthCreds("acc-"+num, "ref-"+num)
		seedBackup(t, s, num, email, creds[num], "")
	}
	writeSeq(t, s, seqData(ptrInt(1), []int{1, 2, 3}, recs))
	seedLive(t, s, "acc1@x.com", "", creds["1"])
	return s, creds
}

// assertNothingSwitched checks that the live credential and the recorded active
// slot are exactly as setAsideStore left them.
func assertNothingSwitched(t *testing.T, s *store.Store, liveWant string) {
	t.Helper()
	if got := readActiveCreds(t, s); got != liveWant {
		t.Fatalf("live credential was rewritten by a refused switch")
	}
	data, _ := s.ReadSequence()
	if data == nil || data.ActiveAccountNumber == nil || *data.ActiveAccountNumber != 1 {
		t.Fatalf("activeAccountNumber moved off 1: %v", data)
	}
}

// TestSwitchToSetAsideIsRefused pins `cswap switch N` and `cswap switch N
// --force` onto a set-aside slot: a SwitchError naming the owner, and nothing
// mutated. --force is no override — it would also skip the outgoing stash. The
// guard is the one in performSwitch, under the switch lock.
func TestSwitchToSetAsideIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name    string
		force   bool
		jsonOut bool
	}{
		{name: "switch N", force: false, jsonOut: true},
		{name: "switch N --force", force: true, jsonOut: true},
		{name: "switch N, human output", force: false, jsonOut: false},
		{name: "switch N --force, human output", force: true, jsonOut: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, creds := setAsideStore(t, map[string]bool{"2": true})
			out, err := SwitchTo(s, "2", tc.jsonOut, tc.force)
			if err == nil {
				t.Fatalf("SwitchTo onto a set-aside slot succeeded: %v", out)
			}
			if cerr.TypeName(err) != string(cerr.KindSwitch) {
				t.Errorf("error type = %s, want %s", cerr.TypeName(err), cerr.KindSwitch)
			}
			for _, want := range []string{"Account-2 (acc2@x.com) is set aside", "owner@x.com's token"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err.Error(), want)
				}
			}
			assertNothingSwitched(t, s, creds["1"])
		})
	}
}

// TestSwitchToSetAsideActiveSlotForceIsRefused: --force onto the ACTIVE slot is
// a direct activation from the stored backup — the very credential the verdict
// is about — so it is refused too.
func TestSwitchToSetAsideActiveSlotForceIsRefused(t *testing.T) {
	s, creds := setAsideStore(t, map[string]bool{"1": true})
	if _, err := SwitchTo(s, "1", true, true); err == nil || !strings.Contains(err.Error(), "is set aside") {
		t.Fatalf("err = %v, want the set-aside refusal", err)
	}
	assertNothingSwitched(t, s, creds["1"])
}

// TestSwitchRotationSkipsSetAside pins the rotation loop's own skip (it decides
// on inline tests, DESIGN A19): the set-aside slot is passed over with a
// warning naming the owner and the rotation lands on the next slot, rather than
// ending in performSwitch's refusal.
func TestSwitchRotationSkipsSetAside(t *testing.T) {
	s, creds := setAsideStore(t, map[string]bool{"2": true})
	out, err := Switch(s, nil, true, nil, nil)
	if err != nil {
		t.Fatalf("Switch: %v", err)
	}
	m := asMap(t, out)
	if m["switched"] != true || refField(t, m, "to") != 3 {
		t.Fatalf("switched=%v to=%d, want true/3", m["switched"], refField(t, m, "to"))
	}
	w, _ := m["warnings"].([]string)
	if len(w) != 1 || w[0] != "Skipped Account-2 (set aside: holds owner@x.com's token)" {
		t.Fatalf("warnings = %v, want exactly the set-aside skip", w)
	}
	if got := readActiveCreds(t, s); got != creds["3"] {
		t.Fatalf("live credential is not slot 3's backup")
	}
}

// TestSelectBestSkipsSetAside pins the `best` strategy: a set-aside slot is not
// a candidate however much headroom its (foreign) reading shows — the strategy
// asks store.RotationEligible, which carries the set-aside clause.
func TestSelectBestSkipsSetAside(t *testing.T) {
	s, _ := setAsideStore(t, map[string]bool{"2": true})
	usage := map[string]any{"1": usageDict(50, 0), "2": usageDict(0, 0), "3": usageDict(20, 0)}
	target, note := selectBestSwitchable(s, "1", nil, usage)
	if target != "3" || note != "" {
		t.Fatalf("best = (%q, %q), want (\"3\", \"\") — slot 2 is set aside", target, note)
	}
}

// TestSwitchFreshMachineSkipsSetAside: with no live login, a set-aside preferred
// slot is skipped with a notice naming the owner and the first eligible slot is
// activated instead.
func TestSwitchFreshMachineSkipsSetAside(t *testing.T) {
	s := newTestStore(t, nil)
	recs := map[string]json.RawMessage{}
	for _, num := range []string{"1", "2"} {
		email := "acc" + num + "@x.com"
		fields := map[string]any{"email": email, "organizationUuid": ""}
		if num == "1" {
			fields["setAside"] = setAsideVerdict("owner@x.com")
		}
		recs[num] = record(fields)
		seedBackup(t, s, num, email, oauthCreds("acc-"+num, "ref-"+num), "")
	}
	writeSeq(t, s, seqData(ptrInt(1), []int{1, 2}, recs)) // no ~/.claude.json ⇒ fresh machine

	out, err := Switch(s, nil, true, nil, nil)
	if err != nil {
		t.Fatalf("Switch: %v", err)
	}
	m := asMap(t, out)
	if refField(t, m, "to") != 2 {
		t.Fatalf("landed on %d, want 2 (1 is set aside)", refField(t, m, "to"))
	}
	w, _ := m["warnings"].([]string)
	if len(w) != 1 || w[0] != "Skipped Account-1 (set aside: holds owner@x.com's token)" {
		t.Fatalf("warnings = %v, want exactly the set-aside skip", w)
	}
}

// TestSwitchFreshMachineNamesTheRemedyThatWorks: with no live login and no
// slot in rotation, the error names what would put one back. When every
// switchable slot is set aside that is the right login, not `cswap enable`
// (which only clears disabled, and would print "already enabled"); with a
// merely-disabled slot left, it is still `cswap enable`.
func TestSwitchFreshMachineNamesTheRemedyThatWorks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		aside    map[string]bool
		disabled map[string]bool
		want     string
		notWant  string
	}{
		{
			name:    "every slot set aside",
			aside:   map[string]bool{"1": true, "2": true},
			want:    "No accounts remain in rotation: Account-1 (acc1@x.com) is set aside",
			notWant: "cswap enable",
		},
		{
			name:     "set aside and disabled on one slot, set aside on the other",
			aside:    map[string]bool{"1": true, "2": true},
			disabled: map[string]bool{"2": true},
			want:     "log in to Claude Code as acc1@x.com, then run: cswap add --slot 1",
			notWant:  "cswap enable",
		},
		{
			name:     "one set aside, one merely disabled",
			aside:    map[string]bool{"1": true},
			disabled: map[string]bool{"2": true},
			want:     "No accounts remain in rotation. Re-enable one with: cswap enable <num|email>",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t, nil)
			recs := map[string]json.RawMessage{}
			for _, num := range []string{"1", "2"} {
				email := "acc" + num + "@x.com"
				fields := map[string]any{"email": email, "organizationUuid": ""}
				if tc.aside[num] {
					fields["setAside"] = setAsideVerdict("owner@x.com")
				}
				if tc.disabled[num] {
					fields["disabled"] = true
				}
				recs[num] = record(fields)
				seedBackup(t, s, num, email, oauthCreds("acc-"+num, "ref-"+num), "")
			}
			writeSeq(t, s, seqData(ptrInt(1), []int{1, 2}, recs)) // no ~/.claude.json ⇒ fresh machine

			_, err := Switch(s, nil, true, nil, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
			if tc.notWant != "" && strings.Contains(err.Error(), tc.notWant) {
				t.Errorf("err = %v, must not suggest %q: it cannot put a set-aside slot back", err, tc.notWant)
			}
			if cerr.TypeName(err) != string(cerr.KindConfig) {
				t.Errorf("error type = %q, want ConfigError", cerr.TypeName(err))
			}
		})
	}
}

// TestSwitchAwayLiftsSetAsideOnlyWhenVerifiedOwn pins the switch's arm of the
// set-aside lifting rule (liftSetAsideIfOwn). The shape is doctor's own: R1
// relabelled the live login (b's token) onto Account-2, and R3 set Account-2
// aside for the foreign token (c's) its backup still held. Switching away
// backs the live login up into Account-2 in every case; the verdict is lifted
// only when the profile endpoint resolves that login to Account-2's own
// identity. It stays when the owner cannot be resolved (unresolved), and when
// only the uuid agrees while the emails disagree (a uuid the slot could have
// been lent by a foreign token, ownership.Match).
func TestSwitchAwayLiftsSetAsideOnlyWhenVerifiedOwn(t *testing.T) {
	for _, tc := range []struct {
		name      string
		resolved  *oauth.Identity
		wantClear bool
	}{
		{"verified own login lifts it", &oauth.Identity{UUID: "uuid-2", Email: "b@x.com"}, true},
		{"unresolved keeps it", nil, false},
		{"uuid alone, emails disagree, keeps it", &oauth.Identity{UUID: "uuid-2", Email: "c@x.com"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &oauth.FakeClient{
				ProfileFn: func(_ context.Context, accessToken string) *oauth.Identity {
					if accessToken == "live-b" {
						return tc.resolved
					}
					return nil
				},
			}
			s := newTestStore(t, fake)
			backup1 := oauthCreds("a1", "ref-a")
			foreign := oauthCreds("c-tok", "ref-c")
			live := oauthCreds("live-b", "ref-live-b")
			recs := map[string]json.RawMessage{
				"1": record(map[string]any{"email": "a@x.com", "organizationUuid": "", "uuid": "uuid-1"}),
				"2": record(map[string]any{"email": "b@x.com", "organizationUuid": "", "uuid": "uuid-2",
					"setAside": setAsideVerdict("c@x.com")}),
			}
			writeSeq(t, s, seqData(ptrInt(2), []int{1, 2}, recs))
			seedBackup(t, s, "1", "a@x.com", backup1, "")
			seedBackup(t, s, "2", "b@x.com", foreign, "")
			seedLive(t, s, "b@x.com", "", live)

			if _, err := SwitchTo(s, "1", true, false); err != nil {
				t.Fatalf("SwitchTo: %v", err)
			}

			if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != live {
				t.Errorf("Account-2's backup is not the live login it switched away from")
			}
			_, still := s.AccountSetAside("2")
			if still == tc.wantClear {
				t.Errorf("Account-2 set aside after the switch = %v, want %v", still, !tc.wantClear)
			}
			if got := readActiveCreds(t, s); got != backup1 {
				t.Errorf("switch did not activate Account-1")
			}
		})
	}
}
