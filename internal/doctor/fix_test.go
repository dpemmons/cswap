// Tests for `cswap doctor --fix` (DESIGN A29, "Repairs"): on the 2026-11-29
// shape it relabels the live login as its token's owner and sets aside the
// slot holding another account's token, writes the live credential never,
// drops the readings that were the owner's quota, and reports nothing left; it
// takes each repair's lock on its own (a nested acquire would hang, so every
// run here has a deadline); a fingerprint that changed after verification
// stops that repair; a rate-limited, transient or unauthorized oracle changes
// nothing at all; and a refused relabel is reported as refused.
package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/lifecycle"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/paths"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// fixTimeout bounds every --fix run. A run takes milliseconds; a repair nested
// inside another's store lock blocks forever on the FileLock's in-process
// mutex, so the deadline is what turns that hang into a failure.
const fixTimeout = 5 * time.Second

// activeWriteSpy counts every write of the live credential.
type activeWriteSpy struct {
	credstore.Store
	mu     sync.Mutex
	writes int
}

func (w *activeWriteSpy) WriteActive(creds string) error {
	w.mu.Lock()
	w.writes++
	w.mu.Unlock()
	return w.Store.WriteActive(creds)
}

func (w *activeWriteSpy) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

// spyOn wraps s's credential store in an activeWriteSpy.
func spyOn(s *store.Store) *activeWriteSpy {
	spy := &activeWriteSpy{Store: s.Creds}
	s.Creds = spy
	return spy
}

// runFix runs doctor --fix on s and fails the test if it does not finish
// within fixTimeout.
func runFix(t *testing.T, s *store.Store) *Report {
	t.Helper()
	return runOpts(t, s, Options{Fix: true})
}

// runOpts runs doctor with opts on s under the same deadline as runFix.
func runOpts(t *testing.T, s *store.Store, opts Options) *Report {
	t.Helper()
	type result struct {
		rep *Report
		err error
	}
	done := make(chan result, 1)
	go func() {
		rep, err := Run(context.Background(), s, opts)
		done <- result{rep, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Run --fix: %v", r.err)
		}
		return r.rep
	case <-time.After(fixTimeout):
		t.Fatalf("doctor %+v did not finish within %v: a repair took a lock already held (the store FileLock is non-reentrant)", opts, fixTimeout)
		return nil
	}
}

// writeSlotConfig writes a slot's saved config: the oauthAccount a relabel
// splices into ~/.claude.json.
func writeSlotConfig(t *testing.T, s *store.Store, num, email, org, uid string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"oauthAccount": map[string]any{
		"emailAddress": email, "organizationUuid": org, "accountUuid": uid,
	}})
	if err := s.WriteAccountConfig(num, email, string(body)); err != nil {
		t.Fatal(err)
	}
}

// usagePath is the store's usage.json.
func usagePath(s *store.Store) string {
	return filepath.Join(s.BackupDir(), "cache", "usage.json")
}

// writeUsage seeds usage.json with a reading for each slot in rows (num ->
// email, org) and one burn-log record.
func writeUsage(t *testing.T, s *store.Store, rows map[string][2]string) {
	t.Helper()
	accounts := map[string]any{}
	for num, id := range rows {
		accounts[num] = map[string]any{
			"email": id[0], "organizationUuid": id[1],
			"lastGood": map[string]any{"seven_day": map[string]any{"pct": 40.0}}, "fetchedAt": 1.0,
		}
	}
	body, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "accounts": accounts,
		"burnLog": []any{map[string]any{"at": 1.0, "acct": "1", "label": "7d", "tier": "max", "rate": 5.0}},
	})
	if err := os.MkdirAll(filepath.Dir(usagePath(s)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(usagePath(s), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// usageRows returns usage.json's slot keys and burn-log length.
func usageRows(t *testing.T, s *store.Store) (rows []string, burns int) {
	t.Helper()
	body, err := os.ReadFile(usagePath(s))
	if err != nil {
		t.Fatal(err)
	}
	var top struct {
		Accounts map[string]any `json:"accounts"`
		BurnLog  []any          `json:"burnLog"`
	}
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatal(err)
	}
	for k := range top.Accounts {
		rows = append(rows, k)
	}
	return rows, len(top.BurnLog)
}

// nov29FixStore is nov29Store plus what --fix reads: each slot's saved config
// and a usage reading for every slot.
func nov29FixStore(t *testing.T, oc oauth.Client) *store.Store {
	t.Helper()
	s := nov29Store(t, oc)
	writeSlotConfig(t, s, "1", "dpemmons@x.com", "org-d", "u-d")
	writeSlotConfig(t, s, "2", "ge@x.com", "org-g", "u-g")
	writeSlotConfig(t, s, "3", "third@x.com", "org-t", "u-t")
	writeUsage(t, s, map[string][2]string{
		"1": {"dpemmons@x.com", "org-d"}, "2": {"ge@x.com", "org-g"}, "3": {"third@x.com", "org-t"},
	})
	return s
}

// nov29Answers are the ProfileOK answers for the Nov-29 shape.
func nov29Answers() map[string]oauth.ProfileResult {
	return map[string]oauth.ProfileResult{
		atGeLive: ok("ge@x.com", "org-g", "u-g"),
		atThird:  ok("third@x.com", "org-t", "u-t"),
	}
}

// repairResults returns "kind:slot:result" for each repair, in order.
func repairResults(r *Report) []string {
	out := []string{}
	for _, rp := range r.Repairs {
		out = append(out, rp.Kind+":"+strconv.Itoa(rp.Slot)+":"+rp.Result)
	}
	return out
}

// liveLabelEmail reads ~/.claude.json's oauthAccount email.
func liveLabelEmail(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(paths.GetGlobalConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		OAuthAccount struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"oauthAccount"`
	}
	if err := json.Unmarshal(body, &cfg); err != nil {
		t.Fatalf("~/.claude.json does not parse: %v", err)
	}
	return cfg.OAuthAccount.EmailAddress
}

// TestDoctorFixRepairsNov29 pins --fix on the incident: the live login is
// relabelled as ge (slot 2) and recorded active, slot 1 is set aside with ge
// as the verified owner and its own fingerprint, the matching slots 2 and 3
// are not, the live credential is never written, the readings recorded under
// slot 1 (ge's quota) are dropped while slot 3's and the burn log stay, the
// endpoint is still asked once per fingerprint group, and nothing is left to
// act on: exit 0.
func TestDoctorFixRepairsNov29(t *testing.T) {
	p := newProfiles(nov29Answers())
	s := nov29FixStore(t, p.client(t))
	spy := spyOn(s)
	liveBefore, err := os.ReadFile(paths.GetCredentialsPath())
	if err != nil {
		t.Fatal(err)
	}
	slot1FP := *fingerprintOf(oauthCreds(atGeLive, rtGe, fresh(t)))

	rep := runFix(t, s)

	if got, want := repairResults(rep), []string{"relabel-live:2:applied", "set-aside:1:applied"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	if spy.count() != 0 {
		t.Errorf("WriteActive called %d times; --fix must never write the live credential", spy.count())
	}
	if after, _ := os.ReadFile(paths.GetCredentialsPath()); string(after) != string(liveBefore) {
		t.Errorf("the live credential changed")
	}
	if got := liveLabelEmail(t); got != "ge@x.com" {
		t.Errorf("live label = %q, want ge@x.com", got)
	}
	data, _ := s.ReadSequence()
	if data.ActiveAccountNumber == nil || *data.ActiveAccountNumber != 2 {
		t.Errorf("activeAccountNumber = %v, want 2", data.ActiveAccountNumber)
	}
	want := store.SetAside{Reason: KindForeignToken, OwnerEmail: "ge@x.com", OwnerOrg: "org-g", Fingerprint: slot1FP, At: fixedNow, Via: SetAsideVia}
	if got, aside := s.AccountSetAside("1"); !aside || got != want {
		t.Errorf("slot 1 setAside = %+v (%v), want %+v", got, aside, want)
	}
	for _, num := range []string{"2", "3"} {
		if _, aside := s.AccountSetAside(num); aside {
			t.Errorf("slot %s matches its token's owner but was set aside", num)
		}
	}
	rows, burns := usageRows(t, s)
	if !sameSet(rows, []string{"2", "3"}) || burns != 1 {
		t.Errorf("usage rows = %v burn log = %d, want slot 1's reading dropped, 2 and 3 kept, the burn log kept", rows, burns)
	}
	if want := map[string]int{atGeLive: 1, atThird: 1}; !reflect.DeepEqual(p.calls, want) {
		t.Errorf("profile calls = %v, want one per group %v (the re-read reuses the verdicts)", p.calls, want)
	}
	if !rep.Fix || len(rep.Findings) != 0 || rep.ExitCode() != 0 {
		t.Errorf("fix=%v findings=%v exit=%d, want fix, none left and exit 0", rep.Fix, kinds(rep), rep.ExitCode())
	}
	if rep.Live.Verdict != VerdictMatch || rep.Live.Slot == nil || *rep.Live.Slot != 2 {
		t.Errorf("live after the repairs = %+v, want a match on slot 2", rep.Live)
	}
}

// TestDoctorFixDropsTheOldLabelsReading pins the relabel's housekeeping when the
// old label's slot is not itself set aside: slot 1 holds dpemmons's own token,
// but every reading recorded under it while the live login carried its label
// was ge's quota, so the relabel drops it; slot 1 is not set aside.
func TestDoctorFixDropsTheOldLabelsReading(t *testing.T) {
	answers := nov29Answers()
	answers["at-d"] = ok("dpemmons@x.com", "org-d", "u-d")
	p := newProfiles(answers)
	s := nov29FixStore(t, p.client(t))
	writeSlot(t, s, 1, "dpemmons@x.com", oauthCreds("at-d", "rt-d", fresh(t)))

	rep := runFix(t, s)

	if got, want := repairResults(rep), []string{"relabel-live:2:applied"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	if _, aside := s.AccountSetAside("1"); aside {
		t.Errorf("slot 1 holds its own token but was set aside")
	}
	if rows, _ := usageRows(t, s); !sameSet(rows, []string{"2", "3"}) {
		t.Errorf("usage rows = %v, want slot 1's reading (ge's quota) dropped", rows)
	}
}

// TestDoctorFixAbortsOnChangedFingerprint pins the in-lock re-check: a
// credential that changes after doctor verified it (here, while the profile
// call is in flight) stops the repair that would act on it with "state
// changed, re-run", and that repair changes nothing.
func TestDoctorFixAbortsOnChangedFingerprint(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, s *store.Store)
		want   []string
		check  func(t *testing.T, s *store.Store)
	}{
		{
			name: "the live login rotated",
			change: func(t *testing.T, _ *store.Store) {
				if err := os.WriteFile(paths.GetCredentialsPath(), []byte(oauthCreds("at-new", "rt-new", fresh(t))), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{"relabel-live:0:refused", "set-aside:1:applied"},
			check: func(t *testing.T, s *store.Store) {
				if got := liveLabelEmail(t); got != "dpemmons@x.com" {
					t.Errorf("live label = %q, want it left as dpemmons@x.com", got)
				}
				if data, _ := s.ReadSequence(); data.ActiveAccountNumber != nil {
					t.Errorf("activeAccountNumber = %v, want it left null", *data.ActiveAccountNumber)
				}
			},
		},
		{
			name: "a new credential landed in slot 1",
			change: func(t *testing.T, s *store.Store) {
				writeSlot(t, s, 1, "dpemmons@x.com", oauthCreds("at-d", "rt-d", fresh(t)))
			},
			want: []string{"relabel-live:2:applied", "set-aside:1:refused"},
			check: func(t *testing.T, s *store.Store) {
				if _, aside := s.AccountSetAside("1"); aside {
					t.Errorf("slot 1 was set aside on a verdict about the credential it no longer holds")
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newProfiles(nov29Answers())
			fc := p.client(t)
			var s *store.Store
			answer, changed := fc.ProfileDetailedFn, false
			fc.ProfileDetailedFn = func(ctx context.Context, tok string) oauth.ProfileResult {
				if tok == atGeLive && !changed {
					changed = true
					tc.change(t, s)
				}
				return answer(ctx, tok)
			}
			s = nov29FixStore(t, fc)

			rep := runFix(t, s)

			if got := repairResults(rep); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("repairs = %v, want %v (%+v)", got, tc.want, rep.Repairs)
			}
			for _, rp := range rep.Repairs {
				if rp.Result == RepairRefused && !strings.Contains(rp.Detail, "state changed, re-run") {
					t.Errorf("refusal detail = %q, want it to say state changed, re-run", rp.Detail)
				}
			}
			tc.check(t, s)
		})
	}
}

// TestDoctorFixNoMutationWithoutProfileOK pins that an oracle outage is never
// evidence for a repair: with the profile endpoint rate-limited, transient or
// unauthorized — even with a result carrying the owner's email — --fix on the
// Nov-29 shape attempts no repair and leaves the roster, ~/.claude.json, the
// live credential, every slot backup and usage.json byte-for-byte as they were.
func TestDoctorFixNoMutationWithoutProfileOK(t *testing.T) {
	retry := 30.0
	for _, res := range []oauth.ProfileResult{
		{Status: oauth.ProfileRateLimited, RetryAfterS: &retry, Email: "ge@x.com", OrgUUID: "org-g", AccountUUID: "u-g", Detail: "http-429"},
		{Status: oauth.ProfileTransient, Email: "ge@x.com", OrgUUID: "org-g", AccountUUID: "u-g", Detail: oauth.ErrTimeout},
		{Status: oauth.ProfileUnauthorized, Email: "ge@x.com", OrgUUID: "org-g", AccountUUID: "u-g", Detail: "http-401"},
	} {
		t.Run(res.Status.String(), func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{atGeLive: res, atThird: res})
			s := nov29FixStore(t, p.client(t))
			spy := spyOn(s)
			before := snapshot(t, s)

			rep := runFix(t, s)

			if len(rep.Repairs) != 0 {
				t.Errorf("repairs = %+v, want none during an outage", rep.Repairs)
			}
			if spy.count() != 0 {
				t.Errorf("WriteActive called %d times during an outage", spy.count())
			}
			after := snapshot(t, s)
			for path, body := range before {
				if after[path] != body {
					t.Errorf("%s changed during an outage", path)
				}
			}
			if rep.ExitCode() != ExitFindings {
				t.Errorf("exit = %d, want %d (the shared token remains)", rep.ExitCode(), ExitFindings)
			}
		})
	}
}

// snapshot reads every file --fix could write: the roster, ~/.claude.json, the
// live credential, each slot's backup and saved config, and usage.json.
func snapshot(t *testing.T, s *store.Store) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, path := range []string{s.SequenceFile, paths.GetGlobalConfigPath(), paths.GetCredentialsPath(), usagePath(s)} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		out[path] = string(body)
	}
	for _, slot := range [][2]string{{"1", "dpemmons@x.com"}, {"2", "ge@x.com"}, {"3", "third@x.com"}} {
		creds, _ := s.ReadAccountCredentials(slot[0], slot[1])
		cfg, _ := s.ReadAccountConfig(slot[0], slot[1])
		out["slot "+slot[0]+" backup"] = creds
		out["slot "+slot[0]+" config"] = cfg
	}
	return out
}

// TestDoctorFixReportsARefusedRelabel pins a refusal's report: with no slot
// labelled as the live token's owner the relabel is refused (nothing to label
// the login as) and says so, slot 1 is still set aside, and the live mislabel
// remains a finding: exit 4.
func TestDoctorFixReportsARefusedRelabel(t *testing.T) {
	p := newProfiles(nov29Answers())
	s := nov29FixStore(t, p.client(t))
	writeRoster(t, s,
		rec{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"},
		rec{num: 3, email: "third@x.com", org: "org-t", uid: "u-t"},
	)

	rep := runFix(t, s)

	if got, want := repairResults(rep), []string{"relabel-live:0:refused", "set-aside:1:applied"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	if d := rep.Repairs[0].Detail; !strings.Contains(d, "no account is labelled ge@x.com") {
		t.Errorf("refusal detail = %q, want it to name the missing owner slot", d)
	}
	if got := liveLabelEmail(t); got != "dpemmons@x.com" {
		t.Errorf("live label = %q, want it left as dpemmons@x.com", got)
	}
	if got, want := kinds(rep), []string{KindLiveMislabelled}; !reflect.DeepEqual(got, want) || rep.ExitCode() != ExitFindings {
		t.Errorf("findings = %v exit = %d, want %v and %d", got, rep.ExitCode(), want, ExitFindings)
	}
}

// sameSet reports whether a and b hold the same strings, in any order.
func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
		if seen[s] < 0 {
			return false
		}
	}
	return true
}

// TestDoctorFixSetsAsideTheSlotItRelabelledOnto pins R1 and R3 meeting on one
// slot. The live login is labelled a@x.com but holds b's token; Account-2 is
// labelled b@x.com, but its backup holds c's token. Both are verified. R1 still
// relabels the live login onto Account-2 (left mislabelled, the next switch
// away would file b's token under a), and R3 still sets Account-2 aside (its
// stored copy would start c's login under `cswap run 2`). The set-aside detail
// says the user is already logged in as b and to save it with `cswap add --slot
// 2`, not to log in again.
func TestDoctorFixSetsAsideTheSlotItRelabelledOnto(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{
		"at-b-live": ok("b@x.com", "org-b", "u-b"),
		"at-c":      ok("c@x.com", "org-c", "u-c"),
	})
	s := newStore(t, p.client(t))
	writeRoster(t, s,
		rec{num: 1, email: "a@x.com", org: "org-a", uid: "u-a"},
		rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"},
	)
	writeLive(t, "a@x.com", "org-a", oauthCreds("at-b-live", "rt-b-live", fresh(t)))
	writeSlot(t, s, 1, "a@x.com", oauthCreds("at-a", "rt-a", stale(t)))
	writeSlot(t, s, 2, "b@x.com", oauthCreds("at-c", "rt-c", fresh(t)))
	writeSlotConfig(t, s, "1", "a@x.com", "org-a", "u-a")
	writeSlotConfig(t, s, "2", "b@x.com", "org-b", "u-b")
	spy := spyOn(s)

	rep := runFix(t, s)

	if got, want := repairResults(rep), []string{"relabel-live:2:applied", "set-aside:2:applied"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	if got := liveLabelEmail(t); got != "b@x.com" {
		t.Errorf("live label = %q, want b@x.com", got)
	}
	if _, aside := s.AccountSetAside("2"); !aside {
		t.Errorf("Account-2 is not set aside, though its backup holds c's token")
	}
	d := rep.Repairs[1].Detail
	for _, want := range []string{"just relabelled", "cswap add --slot 2"} {
		if !strings.Contains(d, want) {
			t.Errorf("set-aside detail = %q, want it to contain %q", d, want)
		}
	}
	if strings.Contains(d, "until you log in to Claude Code as") {
		t.Errorf("set-aside detail = %q tells the user to log in as the account they are already logged in as", d)
	}
	if spy.count() != 0 {
		t.Errorf("the live credential was written %d times", spy.count())
	}
}

// TestDoctorFixRelabelledRemedyWorksWhenTheLoginSpread pins the remedy the
// relabelled set-aside detail prints, in the shape R1 exists for: the
// mislabelled login had already spread into the old label's slot, so Account-1
// (a@x.com) holds the live login's own bytes — b's token — and Account-2
// (b@x.com) holds c's. Doctor relabels the live login onto Account-2 and sets
// both slots aside. The printed `cswap add --slot 2` then saves the live login
// into Account-2 and lifts its verdict: Account-1 holding the same bytes does
// not block it, because its own verdict names this login as b's
// (lifecycle.rejectTokenHeldElsewhere). Account-1 stays set aside.
func TestDoctorFixRelabelledRemedyWorksWhenTheLoginSpread(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{
		"at-b-live": ok("b@x.com", "org-b", "u-b"),
		"at-c":      ok("c@x.com", "org-c", "u-c"),
	})
	s := newStore(t, p.client(t))
	writeRoster(t, s,
		rec{num: 1, email: "a@x.com", org: "org-a", uid: "u-a"},
		rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b"},
	)
	live := oauthCreds("at-b-live", "rt-b-live", fresh(t))
	writeLive(t, "a@x.com", "org-a", live)
	writeSlot(t, s, 1, "a@x.com", live)
	writeSlot(t, s, 2, "b@x.com", oauthCreds("at-c", "rt-c", fresh(t)))
	writeSlotConfig(t, s, "1", "a@x.com", "org-a", "u-a")
	writeSlotConfig(t, s, "2", "b@x.com", "org-b", "u-b")

	rep := runFix(t, s)

	want := []string{"relabel-live:2:applied", "set-aside:1:applied", "set-aside:2:applied"}
	if got := repairResults(rep); !reflect.DeepEqual(got, want) {
		t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	if d := rep.Repairs[2].Detail; !strings.Contains(d, "cswap add --slot 2") {
		t.Fatalf("set-aside detail = %q, want the `cswap add --slot 2` remedy", d)
	}

	prev := lifecycle.Output
	lifecycle.Output = &bytes.Buffer{}
	t.Cleanup(func() { lifecycle.Output = prev })
	two := 2
	if err := lifecycle.AddAccount(s, &two, true, nil); err != nil {
		t.Fatalf("the remedy doctor printed, `cswap add --slot 2`, was refused: %v", err)
	}
	if got, _ := s.ReadAccountCredentials("2", "b@x.com"); got != live {
		t.Errorf("Account-2 does not hold the live login after the remedy")
	}
	if _, aside := s.AccountSetAside("2"); aside {
		t.Errorf("Account-2 is still set aside after its own login landed")
	}
	if _, aside := s.AccountSetAside("1"); !aside {
		t.Errorf("Account-1 lost its verdict; it still holds b's token under a's label")
	}
}
