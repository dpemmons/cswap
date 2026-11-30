// Tests for doctor's --keychain scan and repair R2, adoption (DESIGN A29): on
// the 2026-11-27 shape (nine slots holding one account's token, each account's
// own login orphaned in the Keychain under a forgotten CLAUDE_CONFIG_DIR) every
// slot adopts its own login and nothing else changes; a decoy login whose
// owner's slot is healthy is neither adopted nor deleted; an ambiguous match
// adopts nothing and the slot is set aside instead; a slot's distinct .prev is
// stashed before an adoption overwrites it, and a .prev that is the slot's own
// verified login is itself restored; a slot whose token the endpoint rejects is
// a target, one merely rate-limited is not; --prune-keychain deletes only the
// adopted logins, and keeps one that changed after it was adopted; and the
// report hints at --keychain when a slot holds another account's token. No
// rendering of a scan carries a token.
//
// The store's platform is forced to macOS so the scan runs on any host; its
// Keychain is the fake either way.
package doctor

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/sessprofile"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// macStore is newStoreKC with the platform forced to macOS.
func macStore(t *testing.T, oc oauth.Client) (*store.Store, *keychain.Fake) {
	t.Helper()
	s, kc := newStoreKC(t, oc)
	s.Platform = platform.MacOS
	return s, kc
}

// putLogin seeds the per-directory Claude Code login Claude Code would keep for
// CLAUDE_CONFIG_DIR=dir, and returns its service.
func putLogin(t *testing.T, kc *keychain.Fake, dir, creds string) string {
	t.Helper()
	svc := sessprofile.KeychainServiceName(dir)
	if err := kc.Set(svc, keychain.AccountName(), creds); err != nil {
		t.Fatal(err)
	}
	return svc
}

// loginOf reads a seeded login back from the fake ("" when absent).
func loginOf(kc *keychain.Fake, svc string) (string, bool) {
	v, found, _ := kc.Get(svc, keychain.AccountName())
	return v, found
}

// Tokens of the Nov-27 shape. Account k (2..10) is acctk@x.com.
const (
	atD    = "SECRET-AT-DPEMMONS"
	rtD    = "SECRET-RT-DPEMMONS"
	atDOld = "SECRET-AT-DPEMMONS-OLD-DIR"
	rtDOld = "SECRET-RT-DPEMMONS-OLD-DIR"
	atSess = "SECRET-AT-SESSION-2"
	atUp   = "SECRET-AT-UPPERCASE-HASH"
)

func acctEmail(k int) string { return fmt.Sprintf("acct%d@x.com", k) }
func acctOrg(k int) string   { return fmt.Sprintf("org-%d", k) }
func acctUID(k int) string   { return fmt.Sprintf("u-%d", k) }
func atOf(k int) string      { return fmt.Sprintf("SECRET-AT-ACCT%d", k) }
func rtOf(k int) string      { return fmt.Sprintf("SECRET-RT-ACCT%d", k) }
func okAcct(k int) oauth.ProfileResult {
	return ok(acctEmail(k), acctOrg(k), acctUID(k))
}

// nov27 is the seeded Nov-27 state.
type nov27 struct {
	s        *store.Store
	kc       *keychain.Fake
	p        *profiles
	services map[int]string // slot k's own orphaned login
	decoy    string         // dpemmons's login from an old dir; slot 1 is healthy
	// untouchable are login-shaped items the allowlist must hide: a cswap
	// session profile's (holding acct2's own login, so a leak would make slot 2
	// ambiguous) and an uppercase hash (holding acct3's).
	untouchable map[string]string
	dToken      string
}

// nov27Store seeds the 2026-11-27 incident: Claude Code is logged in as
// dpemmons, labelled so, and slot 1 holds the same login; slots 2..10 are
// labelled acct2..acct10 but each holds dpemmons's token (a
// `CLAUDE_CONFIG_DIR=<dir> cswap add` per account read the default login); each
// account's own login sits in the Keychain under its dir's hashed service. A
// tenth login is dpemmons's own from yet another dir: a decoy, since
// dpemmons's slot is healthy. Every slot has a usage reading.
func nov27Store(t *testing.T) *nov27 {
	t.Helper()
	answers := map[string]oauth.ProfileResult{
		atD:    ok("dpemmons@x.com", "org-d", "u-d"),
		atDOld: ok("dpemmons@x.com", "org-d", "u-d"),
		atSess: okAcct(2),
		atUp:   okAcct(3),
	}
	for k := 2; k <= 10; k++ {
		answers[atOf(k)] = okAcct(k)
	}
	n := &nov27{p: newProfiles(answers), services: map[int]string{}, untouchable: map[string]string{}}
	n.s, n.kc = macStore(t, n.p.client(t))
	recs := []rec{{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"}}
	for k := 2; k <= 10; k++ {
		recs = append(recs, rec{num: k, email: acctEmail(k), org: acctOrg(k), uid: acctUID(k)})
	}
	writeRoster(t, n.s, recs...)
	n.dToken = oauthCreds(atD, rtD, fresh(t))
	writeLive(t, "dpemmons@x.com", "org-d", n.dToken)
	writeSlot(t, n.s, 1, "dpemmons@x.com", n.dToken)
	usage := map[string][2]string{"1": {"dpemmons@x.com", "org-d"}}
	for k := 2; k <= 10; k++ {
		writeSlot(t, n.s, k, acctEmail(k), n.dToken)
		n.services[k] = putLogin(t, n.kc, fmt.Sprintf("/Users/u/.claude-acct%d", k), oauthCreds(atOf(k), rtOf(k), fresh(t)))
		usage[fmt.Sprint(k)] = [2]string{acctEmail(k), acctOrg(k)}
	}
	n.decoy = putLogin(t, n.kc, "/Users/u/.claude-old", oauthCreds(atDOld, rtDOld, fresh(t)))

	sess := sessprofile.KeychainServiceName(n.s.SessionDir("2", acctEmail(2)))
	n.untouchable[sess] = oauthCreds(atSess, "SECRET-RT-SESSION-2", fresh(t))
	n.untouchable["Claude Code-credentials-260ECED8"] = oauthCreds(atUp, "SECRET-RT-UPPERCASE-HASH", fresh(t))
	for svc, creds := range n.untouchable {
		if err := n.kc.Set(svc, keychain.AccountName(), creds); err != nil {
			t.Fatal(err)
		}
	}
	writeUsage(t, n.s, usage)
	return n
}

// orphanRow returns the report's row for service.
func orphanRow(t *testing.T, r *Report, svc string) Orphan {
	t.Helper()
	for _, o := range r.Orphans {
		if o.Service == svc {
			return o
		}
	}
	t.Fatalf("no orphan row for %s (rows %+v)", svc, r.Orphans)
	return Orphan{}
}

// TestDoctorAdoptsNov27 pins R2 on the incident. Report mode finds each of the
// nine logins adoptable into exactly its own slot, the decoy with no target,
// and one orphan-login finding per slot, asking the endpoint once per
// fingerprint and never with the allowlist-hidden items' tokens; it changes
// nothing. --fix --keychain adopts all nine: each slot holds its own login,
// keeps dpemmons's token as its .prev, is not set aside and loses its usage
// reading (dpemmons's quota); slot 1, the decoy and every Keychain item are
// untouched (the adopted logins are kept without --prune-keychain); and
// nothing is left to act on: exit 0.
func TestDoctorAdoptsNov27(t *testing.T) {
	wantCalls := map[string]int{atD: 1, atDOld: 1}
	for k := 2; k <= 10; k++ {
		wantCalls[atOf(k)] = 1
	}

	t.Run("report", func(t *testing.T) {
		n := nov27Store(t)
		before := slotBackups(t, n.s)
		rep := runOpts(t, n.s, Options{Keychain: true})

		if !rep.KeychainScanned || len(rep.Orphans) != 10 {
			t.Fatalf("keychainScanned=%v orphans=%d, want a scan finding 10 logins (%+v)", rep.KeychainScanned, len(rep.Orphans), rep.Orphans)
		}
		for k := 2; k <= 10; k++ {
			o := orphanRow(t, rep, n.services[k])
			if o.Verdict != OrphanAdoptable || !reflect.DeepEqual(o.CandidateSlots, []int{k}) || o.Owner == nil || o.Owner.Email != acctEmail(k) {
				t.Errorf("login of acct%d = %+v, want adoptable into exactly [%d]", k, o, k)
			}
		}
		if o := orphanRow(t, rep, n.decoy); o.Verdict != OrphanNoTarget || len(o.CandidateSlots) != 0 {
			t.Errorf("decoy = %+v, want no-target with no candidates", o)
		}
		var orphanSlots []int
		for _, f := range rep.Findings {
			if f.Kind == KindOrphanLogin {
				orphanSlots = append(orphanSlots, f.Slots...)
			}
		}
		if want := []int{2, 3, 4, 5, 6, 7, 8, 9, 10}; !reflect.DeepEqual(orphanSlots, want) {
			t.Errorf("orphan-login slots = %v, want %v", orphanSlots, want)
		}
		if !reflect.DeepEqual(n.p.calls, wantCalls) {
			t.Errorf("profile calls = %v, want one per fingerprint %v", n.p.calls, wantCalls)
		}
		if len(rep.Repairs) != 0 || !reflect.DeepEqual(slotBackups(t, n.s), before) {
			t.Errorf("report mode changed something: repairs %+v", rep.Repairs)
		}
		if rep.ExitCode() != ExitFindings {
			t.Errorf("exit = %d, want %d", rep.ExitCode(), ExitFindings)
		}
		js, _ := json.Marshal(rep)
		var text bytes.Buffer
		WriteText(&text, rep)
		for name, out := range map[string]string{"json": string(js), "text": text.String()} {
			if strings.Contains(out, "SECRET-") {
				t.Errorf("%s report carries a token:\n%s", name, out)
			}
		}
		if !strings.Contains(text.String(), "Keychain logins") || !strings.Contains(text.String(), n.services[2]) {
			t.Errorf("text report lists no Keychain logins:\n%s", text.String())
		}
	})

	t.Run("fix", func(t *testing.T) {
		n := nov27Store(t)
		rep := runOpts(t, n.s, Options{Fix: true, Keychain: true})

		var want []string
		for k := 2; k <= 10; k++ {
			want = append(want, fmt.Sprintf("adopt:%d:applied", k))
		}
		if got := repairResults(rep); !reflect.DeepEqual(got, want) {
			t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
		}
		for k := 2; k <= 10; k++ {
			num := fmt.Sprint(k)
			own, _ := loginOf(n.kc, n.services[k])
			if got, _ := n.s.ReadAccountCredentials(num, acctEmail(k)); got != own {
				t.Errorf("slot %d does not hold its own login after adoption", k)
			}
			if prev, _ := n.s.Creds.ReadPrev(num, acctEmail(k)); prev != n.dToken {
				t.Errorf("slot %d .prev is not the token it held before", k)
			}
			if _, aside := n.s.AccountSetAside(num); aside {
				t.Errorf("slot %d adopted its own login but was set aside", k)
			}
		}
		if got, _ := n.s.ReadAccountCredentials("1", "dpemmons@x.com"); got != n.dToken {
			t.Errorf("slot 1 (healthy) changed")
		}
		for svc := range map[string]bool{n.decoy: true, n.services[2]: true, n.services[10]: true} {
			if _, found := loginOf(n.kc, svc); !found {
				t.Errorf("Keychain login %s was deleted without --prune-keychain", svc)
			}
		}
		for svc, creds := range n.untouchable {
			if v, _ := loginOf(n.kc, svc); v != creds {
				t.Errorf("allowlist-hidden item %s changed", svc)
			}
		}
		if rows, burns := usageRows(t, n.s); !sameSet(rows, []string{"1"}) || burns != 1 {
			t.Errorf("usage rows = %v burn log = %d, want only slot 1's reading and the burn log kept", rows, burns)
		}
		if !reflect.DeepEqual(n.p.calls, wantCalls) {
			t.Errorf("profile calls = %v, want %v (the re-read reuses the verdicts)", n.p.calls, wantCalls)
		}
		if len(rep.Findings) != 0 || rep.ExitCode() != 0 {
			t.Errorf("findings = %v exit = %d, want none and 0", kinds(rep), rep.ExitCode())
		}
		if o := orphanRow(t, rep, n.services[5]); o.Verdict != OrphanHeld {
			t.Errorf("adopted login after the fix = %+v, want held", o)
		}
		if o := orphanRow(t, rep, n.decoy); o.Verdict != OrphanNoTarget {
			t.Errorf("decoy after the fix = %+v, want no-target", o)
		}
	})
}

// slotBackups reads every slot's backup in a Nov-27 store, keyed by slot.
func slotBackups(t *testing.T, s *store.Store) map[string]string {
	t.Helper()
	out := map[string]string{}
	data, err := s.ReadSequence()
	if err != nil {
		t.Fatal(err)
	}
	for num := range data.Accounts {
		email, _ := decodeRecord(data.Accounts[num])["email"].(string)
		out[num], _ = s.ReadAccountCredentials(num, email)
	}
	return out
}

// rotateAfterAdopt wraps a store's credential store so that, once slot num's
// backup is written with the login of service svc (the adoption), the
// Keychain item rotates: a Claude Code still running in that directory
// refreshed it between the adoption and the prune.
type rotateAfterAdopt struct {
	credstore.Store
	kc       *keychain.Fake
	num, svc string
	rotated  string
}

func (r *rotateAfterAdopt) WriteBackup(num, email, creds string) error {
	if err := r.Store.WriteBackup(num, email, creds); err != nil {
		return err
	}
	if own, _ := loginOf(r.kc, r.svc); num == r.num && creds == own {
		return r.kc.Set(r.svc, keychain.AccountName(), r.rotated)
	}
	return nil
}

// TestDoctorPruneDeletesOnlyAdoptedUnchangedLogins pins --prune-keychain on the
// Nov-27 shape: every login adopted this run and still holding the adopted
// bytes is deleted and reported; the one that rotated after its adoption is
// re-read, found changed and kept (refused); the decoy (adopted by nobody) and
// the allowlist-hidden items survive, and so does every slot backup.
func TestDoctorPruneDeletesOnlyAdoptedUnchangedLogins(t *testing.T) {
	n := nov27Store(t)
	rot := &rotateAfterAdopt{Store: n.s.Creds, kc: n.kc, num: "4", svc: n.services[4],
		rotated: oauthCreds(atOf(4)+"-ROTATED", rtOf(4)+"-ROTATED", fresh(t))}
	n.s.Creds = rot

	rep := runOpts(t, n.s, Options{Fix: true, Keychain: true, PruneKeychain: true})

	var prunes []string
	for _, r := range rep.Repairs {
		if r.Kind == RepairPruneKeychain {
			prunes = append(prunes, fmt.Sprintf("%d:%s", r.Slot, r.Result))
			if r.Service == "" {
				t.Errorf("prune repair %+v names no service", r)
			}
		}
	}
	var want []string
	for k := 2; k <= 10; k++ {
		result := RepairApplied
		if k == 4 {
			result = RepairRefused
		}
		want = append(want, fmt.Sprintf("%d:%s", k, result))
	}
	if !reflect.DeepEqual(prunes, want) {
		t.Fatalf("prunes = %v, want %v (%+v)", prunes, want, rep.Repairs)
	}
	for k := 2; k <= 10; k++ {
		v, found := loginOf(n.kc, n.services[k])
		switch {
		case k == 4 && (!found || v != rot.rotated):
			t.Errorf("the rotated login of acct4 = %q (found %v), want it kept as rotated", v, found)
		case k != 4 && found:
			t.Errorf("adopted login of acct%d survived the prune", k)
		}
	}
	if _, found := loginOf(n.kc, n.decoy); !found {
		t.Error("the decoy login was deleted")
	}
	for svc, creds := range n.untouchable {
		if v, _ := loginOf(n.kc, svc); v != creds {
			t.Errorf("allowlist-hidden item %s was touched", svc)
		}
	}
	if got, _ := n.s.ReadAccountCredentials("4", acctEmail(4)); got != oauthCreds(atOf(4), rtOf(4), fresh(t)) {
		t.Errorf("slot 4 lost the login it adopted")
	}
}

// TestDoctorAmbiguousAdoptionSetsAside pins the uniqueness rules: when two
// verified logins suit one slot, or one login suits two slots, nothing is
// adopted; report mode says ambiguous-adoption for each such slot and marks the
// logins ambiguous; --fix sets each slot aside instead (so no surface can
// switch to it) and leaves its credential as it was.
func TestDoctorAmbiguousAdoptionSetsAside(t *testing.T) {
	cases := []struct {
		name   string
		slots  []rec          // besides slot 1, each holding dpemmons's token
		logins map[string]int // dir -> account whose login it holds
		want   []int          // the ambiguous slots
	}{
		{
			name:   "two logins suit one slot",
			slots:  []rec{{num: 5, email: acctEmail(5), org: acctOrg(5), uid: acctUID(5)}},
			logins: map[string]int{"/Users/u/.claude-a": 5, "/Users/u/.claude-b": 5},
			want:   []int{5},
		},
		{
			name: "one login suits two slots",
			slots: []rec{
				{num: 5, email: acctEmail(5), org: acctOrg(5), uid: acctUID(5)},
				{num: 6, email: acctEmail(5), org: acctOrg(5), uid: acctUID(5)},
			},
			logins: map[string]int{"/Users/u/.claude-a": 5},
			want:   []int{5, 6},
		},
	}
	for _, tc := range cases {
		for _, fix := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s fix=%v", tc.name, fix), func(t *testing.T) {
				answers := map[string]oauth.ProfileResult{atD: ok("dpemmons@x.com", "org-d", "u-d")}
				p := newProfiles(answers)
				s, kc := macStore(t, p.client(t))
				dToken := oauthCreds(atD, rtD, fresh(t))
				writeRoster(t, s, append([]rec{{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"}}, tc.slots...)...)
				writeLive(t, "dpemmons@x.com", "org-d", dToken)
				writeSlot(t, s, 1, "dpemmons@x.com", dToken)
				for _, r := range tc.slots {
					writeSlot(t, s, r.num, r.email, dToken)
				}
				var services []string
				i := 0
				for dir, k := range tc.logins {
					i++
					at := fmt.Sprintf("SECRET-AT-AMBIG-%d", i)
					answers[at] = okAcct(k)
					services = append(services, putLogin(t, kc, dir, oauthCreds(at, fmt.Sprintf("SECRET-RT-AMBIG-%d", i), fresh(t))))
				}

				rep := runOpts(t, s, Options{Fix: fix, Keychain: true})

				for _, r := range rep.Repairs {
					if r.Kind == RepairAdopt {
						t.Errorf("adopted on an ambiguous match: %+v", r)
					}
				}
				for _, svc := range services {
					if o := orphanRow(t, rep, svc); o.Verdict != OrphanAmbiguous {
						t.Errorf("login %s = %+v, want ambiguous", svc, o)
					}
				}
				if !fix {
					var amb []int
					for _, f := range rep.Findings {
						if f.Kind == KindAmbiguousAdoption {
							amb = append(amb, f.Slots...)
						}
					}
					if !reflect.DeepEqual(amb, tc.want) {
						t.Errorf("ambiguous-adoption slots = %v, want %v", amb, tc.want)
					}
					return
				}
				switchable := s.SwitchableAccountNumbers()
				for _, num := range tc.want {
					key := fmt.Sprint(num)
					if _, aside := s.AccountSetAside(key); !aside {
						t.Errorf("ambiguous slot %d was not set aside", num)
					}
					for _, sw := range switchable {
						if sw == key {
							t.Errorf("ambiguous slot %d is still switchable", num)
						}
					}
					if got, _ := s.ReadAccountCredentials(key, acctEmail(5)); got != dToken {
						t.Errorf("ambiguous slot %d's credential changed", num)
					}
				}
			})
		}
	}
}

// TestDoctorAdoptStashesDistinctPrev pins the .prev rule: a slot's .prev that
// is neither its current credential nor the adopted one (here an older, expired
// login) is stashed as an unclaimed entry before the adoption's write displaces
// it, and the repair names the entry; the slot then holds the adopted login
// with what it held before as its .prev.
func TestDoctorAdoptStashesDistinctPrev(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{atD: ok("dpemmons@x.com", "org-d", "u-d"), atOf(2): okAcct(2)})
	s, kc := macStore(t, p.client(t))
	dToken := oauthCreds(atD, rtD, fresh(t))
	older := oauthCreds("SECRET-AT-ACCT2-ANCIENT", "SECRET-RT-ACCT2-ANCIENT", stale(t))
	writeRoster(t, s,
		rec{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"},
		rec{num: 2, email: acctEmail(2), org: acctOrg(2), uid: acctUID(2)},
	)
	writeLive(t, "dpemmons@x.com", "org-d", dToken)
	writeSlot(t, s, 1, "dpemmons@x.com", dToken)
	writeSlot(t, s, 2, acctEmail(2), older)
	writeSlot(t, s, 2, acctEmail(2), dToken) // .prev is now the older login
	own := oauthCreds(atOf(2), rtOf(2), fresh(t))
	putLogin(t, kc, "/Users/u/.claude-acct2", own)

	rep := runOpts(t, s, Options{Fix: true, Keychain: true})

	if got := repairResults(rep); !reflect.DeepEqual(got, []string{"adopt:2:applied"}) {
		t.Fatalf("repairs = %v (%+v)", got, rep.Repairs)
	}
	if got, _ := s.ReadAccountCredentials("2", acctEmail(2)); got != own {
		t.Errorf("slot 2 does not hold the adopted login")
	}
	if prev, _ := s.Creds.ReadPrev("2", acctEmail(2)); prev != dToken {
		t.Errorf("slot 2 .prev is not the credential it held before the adoption")
	}
	if !stashed(t, s, older) {
		t.Errorf("the displaced older .prev is in no unclaimed entry: it was lost")
	}
	if !strings.Contains(rep.Repairs[0].Detail, "stashed as unclaimed entry") {
		t.Errorf("adopt detail = %q, want it to name the stash", rep.Repairs[0].Detail)
	}
}

// stashed reports whether some unclaimed entry holds exactly creds.
func stashed(t *testing.T, s *store.Store, creds string) bool {
	t.Helper()
	entries, err := s.Creds.ListUnclaimed()
	if err != nil {
		t.Fatal(err)
	}
	for id := range entries {
		raw, err := os.ReadFile(filepath.Join(s.CredentialsDir, ".unclaimed-"+id+".enc"))
		if err != nil {
			continue
		}
		if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw))); err == nil && string(b) == creds {
			return true
		}
	}
	return false
}

// TestDoctorRestoresVerifiedPrev pins the .prev as a source: with no Keychain
// login for it, a slot holding another account's token whose .prev profiles ok
// as the slot's own account (and nothing else holds) is reported as an
// orphan-login and, under --fix --keychain, restored from it; the token it held
// becomes its .prev and nothing is stashed (nothing distinct was displaced).
func TestDoctorRestoresVerifiedPrev(t *testing.T) {
	for _, fix := range []bool{false, true} {
		t.Run(fmt.Sprintf("fix=%v", fix), func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{atD: ok("dpemmons@x.com", "org-d", "u-d"), atOf(2): okAcct(2)})
			s, _ := macStore(t, p.client(t))
			dToken := oauthCreds(atD, rtD, fresh(t))
			own := oauthCreds(atOf(2), rtOf(2), fresh(t))
			writeRoster(t, s,
				rec{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"},
				rec{num: 2, email: acctEmail(2), org: acctOrg(2), uid: acctUID(2)},
			)
			writeLive(t, "dpemmons@x.com", "org-d", dToken)
			writeSlot(t, s, 1, "dpemmons@x.com", dToken)
			writeSlot(t, s, 2, acctEmail(2), own)
			writeSlot(t, s, 2, acctEmail(2), dToken) // a bad switch saved dpemmons's token over it

			rep := runOpts(t, s, Options{Fix: fix, Keychain: true})

			if !fix {
				if f := finding(t, rep, KindOrphanLogin); !reflect.DeepEqual(f.Slots, []int{2}) {
					t.Errorf("orphan-login = %+v, want slot 2", f)
				}
				return
			}
			if got := repairResults(rep); !reflect.DeepEqual(got, []string{"adopt:2:applied"}) {
				t.Fatalf("repairs = %v (%+v)", got, rep.Repairs)
			}
			if got, _ := s.ReadAccountCredentials("2", acctEmail(2)); got != own {
				t.Errorf("slot 2 was not restored from its verified .prev")
			}
			if prev, _ := s.Creds.ReadPrev("2", acctEmail(2)); prev != dToken {
				t.Errorf("slot 2 .prev is not the token it held before the restore")
			}
			if entries, _ := s.Creds.ListUnclaimed(); len(entries) != 0 {
				t.Errorf("unclaimed entries = %v, want none", entries)
			}
			if len(rep.Findings) != 0 || rep.ExitCode() != 0 {
				t.Errorf("findings = %v exit = %d, want none and 0", kinds(rep), rep.ExitCode())
			}
		})
	}
}

// TestDoctorAdoptionTargetNeedsAnAnswer pins what makes a slot a target: one
// whose token the endpoint rejects (401) adopts its own verified login; the
// same slot with the endpoint merely rate-limited is no target, so nothing is
// adopted and the login reads no-target.
func TestDoctorAdoptionTargetNeedsAnAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		res   oauth.ProfileResult
		adopt bool
	}{
		{"token rejected", oauth.ProfileResult{Status: oauth.ProfileUnauthorized, Detail: "http-401"}, true},
		{"rate limited", oauth.ProfileResult{Status: oauth.ProfileRateLimited, Detail: "http-429"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{"at-2-dead": tc.res, atOf(2): okAcct(2)})
			s, kc := macStore(t, p.client(t))
			writeRoster(t, s, rec{num: 2, email: acctEmail(2), org: acctOrg(2), uid: acctUID(2)})
			writeSlot(t, s, 2, acctEmail(2), oauthCreds("at-2-dead", "rt-2-dead", fresh(t)))
			own := oauthCreds(atOf(2), rtOf(2), fresh(t))
			svc := putLogin(t, kc, "/Users/u/.claude-acct2", own)

			rep := runOpts(t, s, Options{Fix: true, Keychain: true})

			got, _ := s.ReadAccountCredentials("2", acctEmail(2))
			if adopted := got == own; adopted != tc.adopt {
				t.Errorf("adopted = %v, want %v (repairs %+v)", adopted, tc.adopt, rep.Repairs)
			}
			if !tc.adopt {
				if o := orphanRow(t, rep, svc); o.Verdict != OrphanNoTarget {
					t.Errorf("login = %+v, want no-target", o)
				}
			}
		})
	}
}

// TestDoctorHintsAtKeychain pins the hint: on macOS without --keychain, a slot
// verified to hold another account's token adds a notice pointing at
// `cswap doctor --keychain`; with --keychain, or off macOS, it does not.
func TestDoctorHintsAtKeychain(t *testing.T) {
	for _, tc := range []struct {
		name string
		plat platform.Platform
		opts Options
		hint bool
	}{
		{"macOS without --keychain", platform.MacOS, Options{}, true},
		{"macOS with --keychain", platform.MacOS, Options{Keychain: true}, false},
		{"linux", platform.Linux, Options{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProfiles(nov29Answers())
			s := nov29Store(t, p.client(t))
			s.Platform = tc.plat
			rep := runOpts(t, s, tc.opts)
			hinted := false
			for _, n := range rep.Notices {
				if strings.Contains(n, "`cswap doctor --keychain`") {
					hinted = true
				}
			}
			if hinted != tc.hint {
				t.Errorf("hinted = %v, want %v (notices %q)", hinted, tc.hint, rep.Notices)
			}
		})
	}
}

// TestDoctorAdoptsOnlyATokenHeldNowhereElse pins the source rule: a verified
// login whose token another slot also holds (slot 7 carries acct2's login
// under acct7's name) is "held", not a source, so slot 2 — holding dpemmons's
// token, labelled acct2 — adopts nothing from it and is set aside instead.
func TestDoctorAdoptsOnlyATokenHeldNowhereElse(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{atD: ok("dpemmons@x.com", "org-d", "u-d"), atOf(2): okAcct(2)})
	s, kc := macStore(t, p.client(t))
	dToken := oauthCreds(atD, rtD, fresh(t))
	own2 := oauthCreds(atOf(2), rtOf(2), fresh(t))
	writeRoster(t, s,
		rec{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"},
		rec{num: 2, email: acctEmail(2), org: acctOrg(2), uid: acctUID(2)},
		rec{num: 7, email: acctEmail(7), org: acctOrg(7), uid: acctUID(7)},
	)
	writeLive(t, "dpemmons@x.com", "org-d", dToken)
	writeSlot(t, s, 1, "dpemmons@x.com", dToken)
	writeSlot(t, s, 2, acctEmail(2), dToken)
	writeSlot(t, s, 7, acctEmail(7), own2)
	svc := putLogin(t, kc, "/Users/u/.claude-acct2", own2)

	rep := runOpts(t, s, Options{Fix: true, Keychain: true})

	if got, want := repairResults(rep), []string{"set-aside:2:applied", "set-aside:7:applied"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	if o := orphanRow(t, rep, svc); o.Verdict != OrphanHeld {
		t.Errorf("login = %+v, want held (slot 7 holds the same token)", o)
	}
	if got, _ := s.ReadAccountCredentials("2", acctEmail(2)); got != dToken {
		t.Errorf("slot 2 adopted a login another slot holds")
	}
}

// TestDoctorOrphanHeldByAnotherKeychainLogin pins the third way a login reads
// "held": two per-directory logins carry one token that no slot and not the
// live login holds. Both rows read held, the text names the other Keychain
// login as a possible holder (not only "an account or the live login"),
// neither is adopted, and slot 3, which needs that very login, is set aside.
func TestDoctorOrphanHeldByAnotherKeychainLogin(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{atD: ok("dpemmons@x.com", "org-d", "u-d"), atOf(3): okAcct(3)})
	s, kc := macStore(t, p.client(t))
	dToken := oauthCreds(atD, rtD, fresh(t))
	own3 := oauthCreds(atOf(3), rtOf(3), fresh(t))
	writeRoster(t, s,
		rec{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"},
		rec{num: 3, email: acctEmail(3), org: acctOrg(3), uid: acctUID(3)},
	)
	writeLive(t, "dpemmons@x.com", "org-d", dToken)
	writeSlot(t, s, 1, "dpemmons@x.com", dToken)
	writeSlot(t, s, 3, acctEmail(3), dToken)
	svcA := putLogin(t, kc, "/Users/u/.claude-acct3", own3)
	svcB := putLogin(t, kc, "/Users/u/.claude-acct3-copy", own3)

	rep := runOpts(t, s, Options{Fix: true, Keychain: true})

	if got, want := repairResults(rep), []string{"set-aside:3:applied"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	for _, svc := range []string{svcA, svcB} {
		if o := orphanRow(t, rep, svc); o.Verdict != OrphanHeld {
			t.Errorf("login %s = %+v, want held (the other Keychain login holds the same token)", svc, o)
		}
	}
	if got, _ := s.ReadAccountCredentials("3", acctEmail(3)); got != dToken {
		t.Errorf("slot 3 adopted a login another Keychain login holds")
	}
	var text bytes.Buffer
	WriteText(&text, rep)
	if !strings.Contains(text.String(), "held by an account, the live login or another Keychain login") {
		t.Errorf("held logins' text does not name another Keychain login as a possible holder:\n%s", text.String())
	}
}

// TestDoctorAdoptionLiftsSetAside pins that adoption is a credential landing: a
// slot set aside by an earlier run (it still holds dpemmons's token) adopts its
// own login and its setAside verdict is lifted, so it is switchable again.
func TestDoctorAdoptionLiftsSetAside(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{atD: ok("dpemmons@x.com", "org-d", "u-d"), atOf(2): okAcct(2)})
	s, kc := macStore(t, p.client(t))
	dToken := oauthCreds(atD, rtD, fresh(t))
	aside := map[string]any{"setAside": map[string]any{
		"reason": KindForeignToken, "ownerEmail": "dpemmons@x.com", "ownerOrg": "org-d",
		"fingerprint": deref(fingerprintOf(dToken)), "at": fixedNow, "via": SetAsideVia,
	}}
	writeRoster(t, s,
		rec{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"},
		rec{num: 2, email: acctEmail(2), org: acctOrg(2), uid: acctUID(2), extra: aside},
	)
	writeLive(t, "dpemmons@x.com", "org-d", dToken)
	writeSlot(t, s, 1, "dpemmons@x.com", dToken)
	writeSlot(t, s, 2, acctEmail(2), dToken)
	own := oauthCreds(atOf(2), rtOf(2), fresh(t))
	putLogin(t, kc, "/Users/u/.claude-acct2", own)

	rep := runOpts(t, s, Options{Fix: true, Keychain: true})

	if got := repairResults(rep); !reflect.DeepEqual(got, []string{"adopt:2:applied"}) {
		t.Fatalf("repairs = %v (%+v)", got, rep.Repairs)
	}
	if _, still := s.AccountSetAside("2"); still {
		t.Error("slot 2 adopted its own login but is still set aside")
	}
	if got, _ := s.ReadAccountCredentials("2", acctEmail(2)); got != own {
		t.Error("slot 2 does not hold its own login")
	}
}
