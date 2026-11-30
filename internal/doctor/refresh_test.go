// Tests for `cswap doctor --refresh` (DESIGN A29, LEAD DECISIONS item 1):
// nothing is refreshed without the flag, with or without --fix; with it only
// an expired token nothing else holds is refreshed — never the live login's or
// its account's, a shared one, a set-aside slot's, one a `cswap run` session
// is using, or one that changed since it was read — and the rotated
// credential is written back where it came from (the slot backup, the same
// Keychain item) before the profile call uses it; a write-back that cannot be
// made is reported loudly, the rotated credential is stashed, and it is not
// used; a refresh token the server rejects marks its holder dead, which
// is never retried and makes a slot an adoption target, but only while the
// holder still holds the token granted.
package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// rotator is a Refresh fake: it rotates a credential to "<rt>-ROT" tokens with
// a fresh expiry, and counts grants by refresh token. A refresh token in dead
// is rejected (invalid_grant) instead.
type rotator struct {
	t      *testing.T
	mu     sync.Mutex
	grants map[string]int
	before func(rt string) // runs inside the grant, before it answers
	dead   map[string]bool
}

func (r *rotator) refresh(_ context.Context, creds string) oauth.RefreshOutcome {
	rt, _ := oauth.ExtractOAuthData(creds)["refreshToken"].(string)
	r.mu.Lock()
	r.grants[rt]++
	r.mu.Unlock()
	if r.before != nil {
		r.before(rt)
	}
	if r.dead[rt] {
		return oauth.RefreshOutcome{Error: oauth.ErrInvalidGrant}
	}
	return oauth.RefreshOutcome{Credentials: rotated(r.t, rt)}
}

// granted returns a copy of the grant counts.
func (r *rotator) granted() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]int{}
	for k, v := range r.grants {
		out[k] = v
	}
	return out
}

// rotated is the credential the rotator answers for refresh token rt.
func rotated(t *testing.T, rt string) string {
	return oauthCreds(rt+"-AT-ROT", rt+"-ROT", fresh(t))
}

// TestDoctorRefreshOnlyUniqueAndPersistsFirst pins the eligibility rules and
// persist-first. Of the expired holders — the live login (unique), slot 2
// (unique), slots 3 and 4 (sharing one token), slot 5 (set aside) and an
// orphaned Keychain login (unique) — only slot 2 and the Keychain login are
// refreshed, once each. Each rotated credential is already saved where it
// came from when the profile endpoint is asked with its access token; both are
// then verified, and both refreshes are reported applied.
func TestDoctorRefreshOnlyUniqueAndPersistsFirst(t *testing.T) {
	answers := map[string]oauth.ProfileResult{
		"at-a": ok("a@x.com", "org-a", "u-a"),
	}
	p := newProfiles(answers)
	rot := &rotator{t: t, grants: map[string]int{}}
	p.refresh = rot.refresh
	s, kc := macStore(t, p.client(t))
	aside := map[string]any{"setAside": map[string]any{"reason": "foreign-token", "ownerEmail": "z@x.com"}}
	writeRoster(t, s,
		rec{num: 1, email: "a@x.com", org: "org-a", uid: "u-a"},
		rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"},
		rec{num: 3, email: "c@x.com", org: "org-c", uid: "u-c"},
		rec{num: 4, email: "c2@x.com", org: "org-c", uid: "u-c2"},
		rec{num: 5, email: "e@x.com", org: "org-e", uid: "u-e", extra: aside},
	)
	writeLive(t, "l@x.com", "org-l", oauthCreds("at-l", "rt-l", stale(t)))
	writeSlot(t, s, 1, "a@x.com", oauthCreds("at-a", "rt-a", fresh(t)))
	writeSlot(t, s, 2, "b@x.com", oauthCreds("at-b", "rt-b", stale(t)))
	writeSlot(t, s, 3, "c@x.com", oauthCreds("at-c", "rt-c", stale(t)))
	writeSlot(t, s, 4, "c2@x.com", oauthCreds("at-c", "rt-c", stale(t)))
	writeSlot(t, s, 5, "e@x.com", oauthCreds("at-e", "rt-e", stale(t)))
	svc := putLogin(t, kc, "/Users/u/.claude-o", oauthCreds("at-o", "rt-o", stale(t)))

	answers["rt-b-AT-ROT"] = ok("b@x.com", "org-b", "u-b")
	answers["rt-o-AT-ROT"] = ok("o@x.com", "org-o", "u-o")
	fc := p.client(t)
	answer := fc.ProfileDetailedFn
	fc.ProfileDetailedFn = func(ctx context.Context, tok string) oauth.ProfileResult {
		switch tok {
		case "rt-b-AT-ROT":
			if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != rotated(t, "rt-b") {
				t.Errorf("slot 2 was profiled with its rotated token before the rotation was saved")
			}
		case "rt-o-AT-ROT":
			if got, _ := loginOf(kc, svc); got != rotated(t, "rt-o") {
				t.Errorf("the Keychain login was profiled with its rotated token before the rotation was saved")
			}
		}
		return answer(ctx, tok)
	}
	s.OAuth = fc

	rep := runOpts(t, s, Options{Refresh: true, Keychain: true})

	if want := map[string]int{"rt-b": 1, "rt-o": 1}; !reflect.DeepEqual(rot.grants, want) {
		t.Errorf("refresh grants = %v, want only the unique, non-live, not-set-aside holders %v", rot.grants, want)
	}
	if got, want := repairResults(rep), []string{"refreshed:2:applied", "refreshed:0:applied"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	if rep.Repairs[1].Service != svc {
		t.Errorf("the Keychain refresh names service %q, want %q", rep.Repairs[1].Service, svc)
	}
	if row := slotRow(t, rep, 2); row.Verdict != VerdictMatch {
		t.Errorf("slot 2 after its refresh = %s (%s), want a match", row.Verdict, row.Reason)
	}
	if o := orphanRow(t, rep, svc); o.Owner == nil || o.Owner.Email != "o@x.com" {
		t.Errorf("refreshed login = %+v, want it verified as o@x.com", o)
	}
	for _, num := range []int{3, 4, 5} {
		if row := slotRow(t, rep, num); row.Verdict != VerdictUnverified || row.Reason != ReasonExpired {
			t.Errorf("slot %d = %s (%s), want unverified (expired): not refreshed", num, row.Verdict, row.Reason)
		}
	}
	if rep.Live.Verdict != VerdictUnverified || rep.Live.Reason != ReasonExpired {
		t.Errorf("live = %s (%s), want unverified (expired): the live login is never refreshed", rep.Live.Verdict, rep.Live.Reason)
	}
	if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != rotated(t, "rt-b") {
		t.Errorf("slot 2's backup does not hold its rotated credential")
	}
	if prev, _ := s.Creds.ReadPrev("2", "b@x.com"); prev != oauthCreds("at-b", "rt-b", stale(t)) {
		t.Errorf("slot 2's .prev is not the generation it refreshed: the write-back did not keep .prev")
	}
	if got, _ := loginOf(kc, svc); got != rotated(t, "rt-o") {
		t.Errorf("the Keychain login was refreshed but its item does not hold the rotated credential")
	}
	js, _ := json.Marshal(rep)
	for _, secret := range []string{"rt-b-ROT", "rt-o-ROT", "rt-b-AT-ROT"} {
		if strings.Contains(string(js), secret) {
			t.Errorf("the report carries token %q", secret)
		}
	}
}

// TestDoctorRefreshUnsavedIsLoud pins the failure path: when the slot's backup
// changes while the grant is in flight (another credential landed), the
// rotated credential is not written over it, the refresh is reported failed
// with "REFRESHED BUT NOT SAVED", the rotated credential is stashed as an
// unclaimed entry, and the endpoint is never asked with its access token. The
// detail says the slot holds another credential now, left untouched, and does
// not tell the user it needs a fresh login: the landing may be a good one.
func TestDoctorRefreshUnsavedIsLoud(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{"rt-b-AT-ROT": ok("b@x.com", "org-b", "u-b")})
	var s *store.Store
	landed := oauthCreds("at-b-new", "rt-b-new", fresh(t))
	rot := &rotator{t: t, grants: map[string]int{}, before: func(string) {
		writeSlot(t, s, 2, "b@x.com", landed)
	}}
	p.refresh = rot.refresh
	s, _ = macStore(t, p.client(t))
	writeRoster(t, s, rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"})
	writeSlot(t, s, 2, "b@x.com", oauthCreds("at-b", "rt-b", stale(t)))

	rep := runOpts(t, s, Options{Refresh: true})

	if got := repairResults(rep); !reflect.DeepEqual(got, []string{"refreshed:2:failed"}) {
		t.Fatalf("repairs = %v (%+v)", got, rep.Repairs)
	}
	if d := rep.Repairs[0].Detail; !strings.Contains(d, "REFRESHED BUT NOT SAVED") || !strings.Contains(d, "unclaimed entry") {
		t.Errorf("detail = %q, want the loud not-saved report naming the stash", d)
	}
	if d := rep.Repairs[0].Detail; strings.Contains(d, "will need a fresh login") || !strings.Contains(d, "left untouched") {
		t.Errorf("detail = %q, want it to say the credential that replaced the bytes was left untouched, not that the slot needs a fresh login", d)
	}
	if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != landed {
		t.Errorf("slot 2 = %q, want the credential that landed, not the rotation", got)
	}
	if !stashed(t, s, rotated(t, "rt-b")) {
		t.Errorf("the rotated credential is in no unclaimed entry")
	}
	if p.calls["rt-b-AT-ROT"] != 0 {
		t.Errorf("the endpoint was asked with the unsaved rotation's access token")
	}
}

// expiredUniqueStore is a Mac store whose slot 2 (b@x.com) and one orphaned
// Keychain login each hold an expired token nothing else holds — the two
// holders --refresh may refresh — beside a healthy live login and slot 1. It
// returns the store, its fake Keychain and the login's service.
func expiredUniqueStore(t *testing.T, p *profiles) (*store.Store, *keychain.Fake, string) {
	t.Helper()
	s, kc := macStore(t, p.client(t))
	writeRoster(t, s,
		rec{num: 1, email: "a@x.com", org: "org-a", uid: "u-a"},
		rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"},
	)
	writeLive(t, "a@x.com", "org-a", oauthCreds("at-a", "rt-a", fresh(t)))
	writeSlot(t, s, 1, "a@x.com", oauthCreds("at-a", "rt-a", fresh(t)))
	writeSlot(t, s, 2, "b@x.com", oauthCreds("at-b", "rt-b", stale(t)))
	svc := putLogin(t, kc, "/Users/u/.claude-o", oauthCreds("at-o", "rt-o", stale(t)))
	return s, kc, svc
}

// refreshRepairs returns the report's refreshed repairs as "slot:result".
func refreshRepairs(r *Report) []string {
	out := []string{}
	for _, rp := range r.Repairs {
		if rp.Kind == RepairRefreshed {
			out = append(out, fmt.Sprintf("%d:%s", rp.Slot, rp.Result))
		}
	}
	return out
}

// TestDoctorRefreshIsOptIn pins decision 1's default: without --refresh no
// token is refreshed — not in report mode, not under --fix, not with
// --keychain, not with both — though the only holders unverified are an
// expired slot and an expired Keychain login that --refresh would refresh. They
// read unverified (expired) and keep their bytes, and no refreshed repair is
// reported.
func TestDoctorRefreshIsOptIn(t *testing.T) {
	for _, opts := range []Options{{}, {Fix: true}, {Keychain: true}, {Fix: true, Keychain: true}} {
		t.Run(fmt.Sprintf("%+v", opts), func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{"at-a": ok("a@x.com", "org-a", "u-a")})
			rot := &rotator{t: t, grants: map[string]int{}}
			p.refresh = rot.refresh
			s, kc, svc := expiredUniqueStore(t, p)

			rep := runOpts(t, s, opts)

			if g := rot.granted(); len(g) != 0 {
				t.Errorf("refresh grants = %v without --refresh, want none", g)
			}
			if got := refreshRepairs(rep); len(got) != 0 {
				t.Errorf("refreshed repairs = %v without --refresh, want none", got)
			}
			if row := slotRow(t, rep, 2); row.Verdict != VerdictUnverified || row.Reason != ReasonExpired {
				t.Errorf("slot 2 = %s (%s), want unverified (expired)", row.Verdict, row.Reason)
			}
			if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != oauthCreds("at-b", "rt-b", stale(t)) {
				t.Errorf("slot 2's backup changed without --refresh")
			}
			if got, _ := loginOf(kc, svc); got != oauthCreds("at-o", "rt-o", stale(t)) {
				t.Errorf("the Keychain login changed without --refresh")
			}
		})
	}
}

// startLiveSession seeds a live `cswap run` session on slot (num, email): a
// session record in its profile directory carrying this process's PID, which
// LiveSessionPidsFor reports as live.
func startLiveSession(t *testing.T, s *store.Store, num, email string) {
	t.Helper()
	dir := filepath.Join(s.SessionDir(num, email), "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"pid": ` + strconv.Itoa(os.Getpid()) + `}`)
	if err := os.WriteFile(filepath.Join(dir, "self.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestDoctorRefreshSkipsALiveSession pins the session rule: a slot whose
// expired token is unique but which a live `cswap run` session is using is
// not refreshed (the session holds the same generation, and the grant would
// spend it under it). The skip is a refused refreshed repair naming the
// session, and the slot keeps its bytes. Slot 3, eligible and with no
// session, is refreshed, so the rule is the session and not the fixture.
func TestDoctorRefreshSkipsALiveSession(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{"rt-c-AT-ROT": ok("c@x.com", "org-c", "u-c")})
	rot := &rotator{t: t, grants: map[string]int{}}
	p.refresh = rot.refresh
	s := newStore(t, p.client(t))
	writeRoster(t, s,
		rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"},
		rec{num: 3, email: "c@x.com", org: "org-c", uid: "u-c"},
	)
	writeSlot(t, s, 2, "b@x.com", oauthCreds("at-b", "rt-b", stale(t)))
	writeSlot(t, s, 3, "c@x.com", oauthCreds("at-c", "rt-c", stale(t)))
	startLiveSession(t, s, "2", "b@x.com")

	rep := runOpts(t, s, Options{Refresh: true})

	if got, want := rot.granted(), map[string]int{"rt-c": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("refresh grants = %v, want %v: slot 2 has a live session", got, want)
	}
	if got, want := refreshRepairs(rep), []string{"2:refused", "3:applied"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("refreshed repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	if d := rep.Repairs[0].Detail; !strings.Contains(d, "`cswap run` session") {
		t.Errorf("refused detail = %q, want it to name the live session", d)
	}
	if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != oauthCreds("at-b", "rt-b", stale(t)) {
		t.Errorf("slot 2's backup changed under its live session")
	}
}

// failingBackup is a credential store whose WriteBackup of fail errors: the
// write-back of a rotation that cannot be saved.
type failingBackup struct {
	credstore.Store
	fail string
}

func (f *failingBackup) WriteBackup(num, email, creds string) error {
	if creds == f.fail {
		return errors.New("disk full")
	}
	return f.Store.WriteBackup(num, email, creds)
}

// failingSet is a fake Keychain whose Set on service errors once armed.
type failingSet struct {
	*keychain.Fake
	service string
	armed   bool
}

func (f *failingSet) Set(service, account, password string) error {
	if f.armed && service == f.service {
		return errors.New("the Keychain is locked")
	}
	return f.Fake.Set(service, account, password)
}

// TestDoctorRefreshWriteBackFailureIsLoud pins persist-first's failure arm for
// a write that errors, both ways a rotation is saved: the slot backup, and the
// orphaned Keychain item itself. The grant has spent the stored generation,
// so the refresh is a failed repair saying "REFRESHED BUT NOT SAVED" and
// naming the unclaimed entry the rotation is stashed in, and saying the holder
// now holds a used generation that needs a fresh login; the rotated access
// token is never profiled, and the holder keeps the bytes it had and reads
// unverified (expired).
func TestDoctorRefreshWriteBackFailureIsLoud(t *testing.T) {
	for _, tc := range []struct {
		name string
		slot int
		rt   string
	}{
		{"slot backup", 2, "rt-b"},
		{"Keychain login", 0, "rt-o"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{
				"rt-b-AT-ROT": ok("b@x.com", "org-b", "u-b"),
				"rt-o-AT-ROT": ok("o@x.com", "org-o", "u-o"),
			})
			rot := &rotator{t: t, grants: map[string]int{}}
			p.refresh = rot.refresh
			kc := &failingSet{Fake: keychain.NewFake()}
			s := newStoreOn(t, p.client(t), kc)
			s.Platform = platform.MacOS
			writeRoster(t, s, rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"})
			old := map[string]string{
				"rt-b": oauthCreds("at-b", "rt-b", stale(t)),
				"rt-o": oauthCreds("at-o", "rt-o", stale(t)),
			}
			if tc.slot == 2 {
				// Only slot 2 is expired: the login is fresh and verified.
				old["rt-o"] = oauthCreds("at-o-fresh", "rt-o", fresh(t))
				p.answers["at-o-fresh"] = ok("o@x.com", "org-o", "u-o")
			} else {
				old["rt-b"] = oauthCreds("at-b-fresh", "rt-b", fresh(t))
				p.answers["at-b-fresh"] = ok("b@x.com", "org-b", "u-b")
			}
			writeSlot(t, s, 2, "b@x.com", old["rt-b"])
			svc := putLogin(t, kc.Fake, "/Users/u/.claude-o", old["rt-o"])
			kc.service, kc.armed = svc, true
			s.Creds = &failingBackup{Store: s.Creds, fail: rotated(t, "rt-b")}

			rep := runOpts(t, s, Options{Refresh: true, Keychain: true})

			if got, want := rot.granted(), map[string]int{tc.rt: 1}; !reflect.DeepEqual(got, want) {
				t.Fatalf("refresh grants = %v, want %v", got, want)
			}
			if got, want := refreshRepairs(rep), []string{fmt.Sprintf("%d:%s", tc.slot, RepairFailed)}; !reflect.DeepEqual(got, want) {
				t.Fatalf("refreshed repairs = %v, want %v (%+v)", got, want, rep.Repairs)
			}
			if d := rep.Repairs[0].Detail; !strings.Contains(d, "REFRESHED BUT NOT SAVED") || !strings.Contains(d, "unclaimed entry") ||
				!strings.Contains(d, "will need a fresh login") {
				t.Errorf("detail = %q, want the loud not-saved report naming the stash and the fresh login it needs", d)
			}
			if !stashed(t, s, rotated(t, tc.rt)) {
				t.Errorf("the unsaved rotation is in no unclaimed entry")
			}
			if n := p.calls[tc.rt+"-AT-ROT"]; n != 0 {
				t.Errorf("the endpoint was asked %d times with the unsaved rotation's access token", n)
			}
			got := map[string]string{}
			got["rt-b"], _ = s.ReadAccountCredentials("2", "b@x.com")
			got["rt-o"], _ = loginOf(kc.Fake, svc)
			if got[tc.rt] != old[tc.rt] {
				t.Errorf("the holder whose write-back failed changed")
			}
			if tc.slot == 2 {
				if row := slotRow(t, rep, 2); row.Verdict != VerdictUnverified || row.Reason != ReasonExpired {
					t.Errorf("slot 2 = %s (%s), want unverified (expired)", row.Verdict, row.Reason)
				}
			} else if o := orphanRow(t, rep, svc); o.Verdict != OrphanUnverified || o.Reason != ReasonExpired {
				t.Errorf("login = %s (%s), want unverified (expired)", o.Verdict, o.Reason)
			}
		})
	}
}

// TestDoctorRefreshInvalidGrantMarksDead pins a rejected refresh token. Slot 2
// and an orphaned Keychain login are each refreshed once, the server answers
// invalid_grant, and each is a failed refreshed repair calling the login dead.
// Both read unverified (token dead), not expired; nothing is written to either;
// and slot 2's usage row carries the dead-token quarantine the poller would
// have written. A second --refresh run does not ask again: slot 2 is a refused
// repair, its refresh token is granted no second time, and it still reads
// token dead.
func TestDoctorRefreshInvalidGrantMarksDead(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{"at-a": ok("a@x.com", "org-a", "u-a")})
	rot := &rotator{t: t, grants: map[string]int{}, dead: map[string]bool{"rt-b": true, "rt-o": true}}
	p.refresh = rot.refresh
	s, kc, svc := expiredUniqueStore(t, p)

	rep := runOpts(t, s, Options{Refresh: true, Keychain: true})

	if got, want := rot.granted(), map[string]int{"rt-b": 1, "rt-o": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("refresh grants = %v, want one each %v", got, want)
	}
	if got, want := refreshRepairs(rep), []string{"2:failed", "0:failed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("refreshed repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	for _, r := range rep.Repairs {
		if !strings.Contains(r.Detail, "dead") {
			t.Errorf("detail = %q, want it to call the login dead", r.Detail)
		}
	}
	if row := slotRow(t, rep, 2); row.Verdict != VerdictUnverified || row.Reason != ReasonTokenDead {
		t.Errorf("slot 2 = %s (%s), want unverified (%s)", row.Verdict, row.Reason, ReasonTokenDead)
	}
	if o := orphanRow(t, rep, svc); o.Verdict != OrphanUnverified || o.Reason != ReasonTokenDead {
		t.Errorf("login = %s (%s), want unverified (%s)", o.Verdict, o.Reason, ReasonTokenDead)
	}
	if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != oauthCreds("at-b", "rt-b", stale(t)) {
		t.Errorf("slot 2's backup changed on a rejected refresh")
	}
	if got, _ := loginOf(kc, svc); got != oauthCreds("at-o", "rt-o", stale(t)) {
		t.Errorf("the Keychain login changed on a rejected refresh")
	}
	ids := map[string]usage.Identity{"2": {Email: "b@x.com", OrgUUID: "org-b"}}
	if !s.Usage.Entries(ids)["2"].TokenDead() {
		t.Errorf("slot 2's usage row is not quarantined dead")
	}

	again := runOpts(t, s, Options{Refresh: true})

	if n := rot.granted()["rt-b"]; n != 1 {
		t.Errorf("slot 2's dead refresh token was granted %d times over two runs, want 1: a dead token is never retried", n)
	}
	if got, want := refreshRepairs(again), []string{"2:refused"}; !reflect.DeepEqual(got, want) {
		t.Errorf("second run's refreshed repairs = %v, want %v (%+v)", got, want, again.Repairs)
	}
	if row := slotRow(t, again, 2); row.Verdict != VerdictUnverified || row.Reason != ReasonTokenDead {
		t.Errorf("slot 2 on the second run = %s (%s), want unverified (%s)", row.Verdict, row.Reason, ReasonTokenDead)
	}
}

// TestDoctorRefreshDeadKeychainLoginIsTriedAgain pins what a rejected refresh
// says about the next run. Only a slot's death is recorded (the usage store's
// quarantine), so only a slot's detail may promise it will not be retried; a
// Keychain login has no record, its detail says a later --refresh run will try
// it again, and a second --refresh --keychain run does grant it again while
// slot 2 is refused.
func TestDoctorRefreshDeadKeychainLoginIsTriedAgain(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{"at-a": ok("a@x.com", "org-a", "u-a")})
	rot := &rotator{t: t, grants: map[string]int{}, dead: map[string]bool{"rt-b": true, "rt-o": true}}
	p.refresh = rot.refresh
	s, _, svc := expiredUniqueStore(t, p)

	rep := runOpts(t, s, Options{Refresh: true, Keychain: true})

	if got, want := refreshRepairs(rep), []string{"2:failed", "0:failed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("refreshed repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	if d := rep.Repairs[0].Detail; !strings.Contains(d, "It will not be retried") {
		t.Errorf("slot 2's detail = %q, want it to say the dead token will not be retried", d)
	}
	login := rep.Repairs[1]
	if login.Service != svc {
		t.Fatalf("the second refresh names service %q, want %q", login.Service, svc)
	}
	if d := login.Detail; strings.Contains(d, "not be retried") || !strings.Contains(d, "a later --refresh run will try it again") {
		t.Errorf("the Keychain login's detail = %q, want it to say a later --refresh run tries it again, not that it will not be retried", d)
	}

	again := runOpts(t, s, Options{Refresh: true, Keychain: true})

	if got, want := rot.granted(), map[string]int{"rt-b": 1, "rt-o": 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("refresh grants over two runs = %v, want %v (slot 2 quarantined, the Keychain login asked again)", got, want)
	}
	if got, want := refreshRepairs(again), []string{"2:refused", "0:failed"}; !reflect.DeepEqual(got, want) {
		t.Errorf("second run's refreshed repairs = %v, want %v (%+v)", got, want, again.Repairs)
	}
}

// TestDoctorRefreshDeadSlotAdoptsItsLogin pins a dead slot as an adoption
// target (DESIGN A29 R2: wrong-holder or token-dead). Slot 2's refresh token is
// rejected under --refresh, and a Keychain login verified as b@x.com and held
// nowhere else exists. Report mode finds the login adoptable into slot 2 (an
// orphan-login finding); --fix --keychain adopts it, keeping the dead token as
// slot 2's .prev.
func TestDoctorRefreshDeadSlotAdoptsItsLogin(t *testing.T) {
	for _, fix := range []bool{false, true} {
		t.Run(fmt.Sprintf("fix=%v", fix), func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{"at-b2": ok("b@x.com", "org-b", "u-b")})
			rot := &rotator{t: t, grants: map[string]int{}, dead: map[string]bool{"rt-b": true}}
			p.refresh = rot.refresh
			s, kc := macStore(t, p.client(t))
			writeRoster(t, s, rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"})
			deadCreds := oauthCreds("at-b", "rt-b", stale(t))
			own := oauthCreds("at-b2", "rt-b2", fresh(t))
			writeSlot(t, s, 2, "b@x.com", deadCreds)
			svc := putLogin(t, kc, "/Users/u/.claude-b", own)

			rep := runOpts(t, s, Options{Refresh: true, Keychain: true, Fix: fix})

			if !fix {
				if o := orphanRow(t, rep, svc); o.Verdict != OrphanAdoptable || !reflect.DeepEqual(o.CandidateSlots, []int{2}) {
					t.Errorf("login = %s %v, want adoptable into slot 2", o.Verdict, o.CandidateSlots)
				}
				if got, want := kinds(rep), []string{KindOrphanLogin}; !reflect.DeepEqual(got, want) {
					t.Errorf("finding kinds = %v, want %v", got, want)
				}
				return
			}
			if got, want := repairResults(rep), []string{"refreshed:2:failed", "adopt:2:applied"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
			}
			if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != own {
				t.Errorf("slot 2 does not hold its adopted login")
			}
			if prev, _ := s.Creds.ReadPrev("2", "b@x.com"); prev != deadCreds {
				t.Errorf("slot 2's .prev is not the dead token it held")
			}
			if row := slotRow(t, rep, 2); row.Verdict != VerdictMatch {
				t.Errorf("slot 2 after adoption = %s (%s), want a match", row.Verdict, row.Reason)
			}
		})
	}
}

// setActive records slot num as the roster's active account.
func setActive(t *testing.T, s *store.Store, num int) {
	t.Helper()
	data, err := s.ReadSequence()
	if err != nil {
		t.Fatal(err)
	}
	data.ActiveAccountNumber = &num
	if err := s.WriteSequence(data); err != nil {
		t.Fatal(err)
	}
}

// startDefaultClaude seeds a running Claude Code on the live login's config
// directory: a session record carrying this process's PID under ~/.claude.
func startDefaultClaude(t *testing.T, s *store.Store) {
	t.Helper()
	dir := filepath.Join(s.Home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"pid": ` + strconv.Itoa(os.Getpid()) + `, "sessionId": "s", "kind": "interactive"}`)
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getpid())+".json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestDoctorRefreshNeverTheLiveLoginsAccount pins the live-lineage rule. After
// a switch to b@x.com and an in-place refresh by Claude Code, the live login
// holds rt-b2 and slot 2's backup the used generation rt-b: expired, and a
// fingerprint group of one. It is not refreshed — not when the roster names
// it active, not when only the live label names it, and not with Claude Code
// closed — and no dead mark is written on the account in use. The refusal says
// why, and names a running Claude Code when one is (the procdetect half of
// decision 1). Slot 3, expired and unique too, is refreshed, so the rule is the
// live account and not the fixture.
func TestDoctorRefreshNeverTheLiveLoginsAccount(t *testing.T) {
	for _, tc := range []struct {
		name          string
		active        bool   // the roster records slot 2 as active
		label         string // the live label's email
		running       bool   // a Claude Code session is live
		wantInDetail  string
		wantNotDetail string
	}{
		{"active and labelled", true, "b@x.com", false, "it is the active account", "Claude Code is running"},
		{"labelled only", false, "b@x.com", false, "the live login is labelled as", "Claude Code is running"},
		{"active only", true, "", false, "it is the active account", "Claude Code is running"},
		{"Claude Code running", true, "b@x.com", true, "Claude Code is running on that login", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{
				"at-b2":       ok("b@x.com", "org-b", "u-b"),
				"rt-c-AT-ROT": ok("c@x.com", "org-c", "u-c"),
			})
			rot := &rotator{t: t, grants: map[string]int{}}
			p.refresh = rot.refresh
			s := newStore(t, p.client(t))
			writeRoster(t, s,
				rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"},
				rec{num: 3, email: "c@x.com", org: "org-c", uid: "u-c"},
			)
			if tc.active {
				setActive(t, s, 2)
			}
			writeLive(t, tc.label, "org-b", oauthCreds("at-b2", "rt-b2", fresh(t)))
			used := oauthCreds("at-b", "rt-b", stale(t))
			writeSlot(t, s, 2, "b@x.com", used)
			writeSlot(t, s, 3, "c@x.com", oauthCreds("at-c", "rt-c", stale(t)))
			if tc.running {
				startDefaultClaude(t, s)
			}

			rep := runOpts(t, s, Options{Refresh: true})

			if got, want := rot.granted(), map[string]int{"rt-c": 1}; !reflect.DeepEqual(got, want) {
				t.Errorf("refresh grants = %v, want %v: slot 2 is the live login's account", got, want)
			}
			if got, want := refreshRepairs(rep), []string{"2:refused", "3:applied"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("refreshed repairs = %v, want %v (%+v)", got, want, rep.Repairs)
			}
			d := rep.Repairs[0].Detail
			if !strings.Contains(d, tc.wantInDetail) {
				t.Errorf("refused detail = %q, want it to contain %q", d, tc.wantInDetail)
			}
			if tc.wantNotDetail != "" && strings.Contains(d, tc.wantNotDetail) {
				t.Errorf("refused detail = %q, must not contain %q", d, tc.wantNotDetail)
			}
			if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != used {
				t.Errorf("slot 2's backup changed")
			}
			ids := map[string]usage.Identity{"2": {Email: "b@x.com", OrgUUID: "org-b"}}
			if s.Usage.Entries(ids)["2"].TokenDead() {
				t.Errorf("the account in use was quarantined dead")
			}
			if row := slotRow(t, rep, 2); row.Verdict != VerdictUnverified || row.Reason != ReasonExpired {
				t.Errorf("slot 2 = %s (%s), want unverified (expired)", row.Verdict, row.Reason)
			}
		})
	}
}

// TestDoctorRefreshRaceWithThePoller pins compare-and-act around the grant,
// both ways the slot can move under it.
//
//   - Before the grant: the poller has already refreshed slot 2 (rt-b to
//     rt-b2) after collect read it. Doctor re-reads, sees the change and makes
//     no grant: a refused repair saying "state changed, re-run".
//   - During the grant: the poller saves rt-b2 while doctor's grant of the
//     same used rt-b is in flight, and the server answers doctor
//     invalid_grant. The rejection was of bytes slot 2 no longer holds, so the
//     slot is not quarantined and does not read token dead; the repair is
//     failed with "state changed, re-run".
//
// In both, slot 2 keeps the poller's generation.
func TestDoctorRefreshRaceWithThePoller(t *testing.T) {
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("during=%v", during), func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{})
			var s *store.Store
			polled := oauthCreds("at-b2", "rt-b2", fresh(t))
			rot := &rotator{t: t, grants: map[string]int{}, dead: map[string]bool{"rt-b": true}}
			if during {
				rot.before = func(string) { writeSlot(t, s, 2, "b@x.com", polled) }
			}
			p.refresh = rot.refresh
			s = newStore(t, p.client(t))
			writeRoster(t, s, rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"})
			writeSlot(t, s, 2, "b@x.com", oauthCreds("at-b", "rt-b", stale(t)))
			fc := p.client(t)
			if !during {
				// The poller lands between collect's read and the grant, so
				// the run is driven step by step: collect, the poller's
				// write-back, then refreshExpired over the stale read.
				in, err := collect(s, false)
				if err != nil {
					t.Fatal(err)
				}
				writeSlot(t, s, 2, "b@x.com", polled)
				s.OAuth = fc
				out, dead := refreshExpired(context.Background(), s, in)
				if g := rot.granted(); len(g) != 0 {
					t.Errorf("refresh grants = %v, want none: the slot changed before the grant", g)
				}
				if len(dead) != 0 {
					t.Errorf("dead = %v, want none", dead)
				}
				if len(out) != 1 || out[0].Result != RepairRefused || !strings.Contains(out[0].Detail, "state changed, re-run") {
					t.Fatalf("repairs = %+v, want one refused \"state changed, re-run\"", out)
				}
			} else {
				s.OAuth = fc
				rep := runOpts(t, s, Options{Refresh: true})
				if got, want := rot.granted(), map[string]int{"rt-b": 1}; !reflect.DeepEqual(got, want) {
					t.Errorf("refresh grants = %v, want %v", got, want)
				}
				if got, want := refreshRepairs(rep), []string{"2:failed"}; !reflect.DeepEqual(got, want) {
					t.Fatalf("refreshed repairs = %v, want %v (%+v)", got, want, rep.Repairs)
				}
				if d := rep.Repairs[0].Detail; !strings.Contains(d, "state changed, re-run") || strings.Contains(d, "will not be retried") {
					t.Errorf("detail = %q, want the state-changed report, not a dead verdict", d)
				}
				if row := slotRow(t, rep, 2); row.Reason == ReasonTokenDead {
					t.Errorf("slot 2 reads %s though it holds the poller's live generation", ReasonTokenDead)
				}
			}
			ids := map[string]usage.Identity{"2": {Email: "b@x.com", OrgUUID: "org-b"}}
			if s.Usage.Entries(ids)["2"].TokenDead() {
				t.Errorf("slot 2 was quarantined dead while it holds the poller's live generation")
			}
			if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != polled {
				t.Errorf("slot 2 does not hold the poller's generation")
			}
		})
	}
}

// TestDoctorRefreshRefusesASlotSwitchedToBeforeItsGrant pins the grant-time
// half of the live-account rule. Collect reads slot 2 (b@x.com) expired, unique
// and neither active nor the live label's, so it is eligible; then a switch
// onto slot 2 lands before its grant, copying its backup into the live login.
// The pre-grant re-read sees slot 2 is now the live login's account — the
// roster's active slot in one case, the live label's in the other, so each half
// of the check is pinned alone — and makes no grant: a refused repair saying
// "state changed, re-run", slot 2's backup unchanged and not marked dead. Slot
// 3, eligible and untouched, is refreshed, so the rule is the switch and not
// the fixture.
func TestDoctorRefreshRefusesASlotSwitchedToBeforeItsGrant(t *testing.T) {
	for _, tc := range []struct {
		name     string
		active   bool // the switch records slot 2 as active
		relabels bool // the switch relabels the live login as b@x.com
	}{
		{"active", true, false},
		{"labelled", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{})
			rot := &rotator{t: t, grants: map[string]int{}}
			p.refresh = rot.refresh
			s := newStore(t, p.client(t))
			writeRoster(t, s,
				rec{num: 1, email: "a@x.com", org: "org-a", uid: "u-a"},
				rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"},
				rec{num: 3, email: "c@x.com", org: "org-c", uid: "u-c"},
			)
			setActive(t, s, 1)
			writeLive(t, "a@x.com", "org-a", oauthCreds("at-a", "rt-a", fresh(t)))
			writeSlot(t, s, 1, "a@x.com", oauthCreds("at-a", "rt-a", fresh(t)))
			stored := oauthCreds("at-b", "rt-b", stale(t))
			writeSlot(t, s, 2, "b@x.com", stored)
			writeSlot(t, s, 3, "c@x.com", oauthCreds("at-c", "rt-c", stale(t)))

			// The switch lands between collect's read and the grant, so the
			// run is driven step by step: collect, the switch, then
			// refreshExpired over the read from before it.
			in, err := collect(s, false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.active {
				setActive(t, s, 2)
			}
			email, org := "a@x.com", "org-a"
			if tc.relabels {
				email, org = "b@x.com", "org-b"
			}
			writeLive(t, email, org, stored)
			out, dead := refreshExpired(context.Background(), s, in)

			if got, want := rot.granted(), map[string]int{"rt-c": 1}; !reflect.DeepEqual(got, want) {
				t.Errorf("refresh grants = %v, want %v: slot 2 became the live login's account before its grant", got, want)
			}
			if got, want := refreshRepairs(&Report{Repairs: out}), []string{"2:refused", "3:applied"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("refreshed repairs = %v, want %v (%+v)", got, want, out)
			}
			if d := out[0].Detail; !strings.Contains(d, "state changed, re-run") || !strings.Contains(d, "live login's account") {
				t.Errorf("refused detail = %q, want \"state changed, re-run\" naming the live login's account", d)
			}
			if len(dead) != 0 {
				t.Errorf("dead = %v, want none", dead)
			}
			if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != stored {
				t.Errorf("slot 2's backup changed: the live login's generation was spent")
			}
			ids := map[string]usage.Identity{"2": {Email: "b@x.com", OrgUUID: "org-b"}}
			if s.Usage.Entries(ids)["2"].TokenDead() {
				t.Errorf("the account switched to was quarantined dead")
			}
		})
	}
}
