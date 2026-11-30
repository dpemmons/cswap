// Tests for cswap doctor's report mode (DESIGN A29): the 2026-11-29 incident
// shape (a live login labelled as one account holding another's token, with
// slots sharing it) found with one profile call per fingerprint group; no
// verdict without a ProfileOK; no refresh, ever; set-aside and unverified
// slots listed but not failing the run; the custom CLAUDE_CONFIG_DIR header;
// and no token in either rendering.
package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

// Distinctive token values, so a leak into any output is unmistakable.
const (
	atGeLive = "SECRET-AT-GE-LIVE"
	atGeOld  = "SECRET-AT-GE-OLD"
	atGe2    = "SECRET-AT-GE-2"
	rtGe     = "SECRET-RT-GE"
	atThird  = "SECRET-AT-THIRD"
	rtThird  = "SECRET-RT-THIRD"
)

var allSecrets = []string{atGeLive, atGeOld, atGe2, rtGe, atThird, rtThird}

// seedNov29 seeds the 2026-11-29 state (nov29Store) and runs the report.
func seedNov29(t *testing.T, p *profiles) *Report {
	t.Helper()
	rep, err := Run(context.Background(), nov29Store(t, p.client(t)), Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return rep
}

// nov29Store seeds the 2026-11-29 state: Claude Code is logged in with ge's
// token but labelled dpemmons (slot 1); slot 1 holds the same bytes (an earlier
// switch saved the live login there), so two holders of ge's lineage carry an
// unexpired access token; slot 2 is ge's own slot on the same lineage with an
// expired one; slot 3 is an unrelated account with its own fresh token.
func nov29Store(t *testing.T, oc oauth.Client) *store.Store {
	t.Helper()
	s := newStore(t, oc)
	writeRoster(t, s,
		rec{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"},
		rec{num: 2, email: "ge@x.com", org: "org-g", uid: "u-g"},
		rec{num: 3, email: "third@x.com", org: "org-t", uid: "u-t"},
	)
	writeLive(t, "dpemmons@x.com", "org-d", oauthCreds(atGeLive, rtGe, fresh(t)))
	writeSlot(t, s, 1, "dpemmons@x.com", oauthCreds(atGeLive, rtGe, fresh(t)))
	writeSlot(t, s, 2, "ge@x.com", oauthCreds(atGe2, rtGe, stale(t)))
	writeSlot(t, s, 3, "third@x.com", oauthCreds(atThird, rtThird, fresh(t)))
	return s
}

// TestDoctorFindsNov29WithOneProfileCallPerGroup pins the incident: the live
// mislabel, the foreign token in slot 1 and the shared token are all found, and
// the endpoint is asked exactly once per fingerprint group, though two holders
// of ge's lineage (the live login and slot 1) carry an unexpired token.
func TestDoctorFindsNov29WithOneProfileCallPerGroup(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{
		atGeLive: ok("ge@x.com", "org-g", "u-g"),
		atThird:  ok("third@x.com", "org-t", "u-t"),
	})
	rep := seedNov29(t, p)

	if want := map[string]int{atGeLive: 1, atThird: 1}; !reflect.DeepEqual(p.calls, want) {
		t.Errorf("profile calls = %v, want exactly one per group %v", p.calls, want)
	}
	if got, want := kinds(rep), []string{KindLiveMislabelled, KindSharedToken, KindForeignToken}; !reflect.DeepEqual(got, want) {
		t.Fatalf("finding kinds = %v, want %v", got, want)
	}
	if rep.Live.Verdict != VerdictMismatch || rep.Live.Owner == nil || rep.Live.Owner.Email != "ge@x.com" {
		t.Errorf("live = %+v, want a mismatch owned by ge@x.com", rep.Live)
	}
	if lm := finding(t, rep, KindLiveMislabelled); !lm.Live || !reflect.DeepEqual(lm.Slots, []int{2}) {
		t.Errorf("live-mislabelled = %+v, want live with ge's own slot [2]", lm)
	}
	if ft := finding(t, rep, KindForeignToken); !reflect.DeepEqual(ft.Slots, []int{1}) {
		t.Errorf("foreign-token slots = %v, want [1]", ft.Slots)
	}
	if st := finding(t, rep, KindSharedToken); !st.Live || !reflect.DeepEqual(st.Slots, []int{1, 2}) {
		t.Errorf("shared-token = %+v, want live and slots [1 2]", st)
	}
	for num, want := range map[int]string{1: VerdictMismatch, 2: VerdictMatch, 3: VerdictMatch} {
		if got := slotRow(t, rep, num).Verdict; got != want {
			t.Errorf("slot %d verdict = %q, want %q", num, got, want)
		}
	}
	if rep.OK || rep.ExitCode() != ExitFindings {
		t.Errorf("ok=%v exit=%d, want false/%d", rep.OK, rep.ExitCode(), ExitFindings)
	}
}

// TestDoctorNoVerdictWithoutProfileOK pins that only ProfileOK is evidence: a
// rate-limited, transient or unauthorized answer — even one whose result
// carries an email, as a 429 body shaped like a profile would — yields no
// live-mislabelled or foreign-token finding and no match/mismatch on any
// holder. The shared token is an offline fact and still fails the run (exit 4);
// with nothing shared, the same outage exits 0.
func TestDoctorNoVerdictWithoutProfileOK(t *testing.T) {
	retry := 30.0
	outages := []struct {
		name string
		res  oauth.ProfileResult
	}{
		{"rate limited", oauth.ProfileResult{Status: oauth.ProfileRateLimited, RetryAfterS: &retry, Email: "ge@x.com", AccountUUID: "u-g", Detail: "http-429"}},
		{"transient", oauth.ProfileResult{Status: oauth.ProfileTransient, Email: "ge@x.com", AccountUUID: "u-g", Detail: oauth.ErrTimeout}},
		{"unauthorized", oauth.ProfileResult{Status: oauth.ProfileUnauthorized, Email: "ge@x.com", AccountUUID: "u-g", Detail: "http-401"}},
	}
	for _, o := range outages {
		t.Run(o.name+"/shared token", func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{atGeLive: o.res, atThird: o.res})
			rep := seedNov29(t, p)
			if got, want := kinds(rep), []string{KindSharedToken}; !reflect.DeepEqual(got, want) {
				t.Fatalf("finding kinds = %v, want only the offline %v", got, want)
			}
			st := finding(t, rep, KindSharedToken)
			if st.Owner != nil || st.Evidence.Outcome != o.res.Status.String() {
				t.Errorf("shared-token evidence = %+v owner=%v, want outcome %q and no owner", st.Evidence, st.Owner, o.res.Status)
			}
			if o.res.RetryAfterS != nil && (st.Evidence.RetryAfterS == nil || *st.Evidence.RetryAfterS != retry) {
				t.Errorf("retryAfterS = %v, want %v", st.Evidence.RetryAfterS, retry)
			}
			assertAllUnverified(t, rep, o.res.Status.String())
			if rep.ExitCode() != ExitFindings {
				t.Errorf("exit = %d, want %d (the shared token remains)", rep.ExitCode(), ExitFindings)
			}
		})
		t.Run(o.name+"/nothing shared", func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{atThird: o.res})
			s := newStore(t, p.client(t))
			writeRoster(t, s, rec{num: 3, email: "third@x.com", org: "org-t", uid: "u-t"})
			writeLive(t, "third@x.com", "org-t", oauthCreds(atThird, rtThird, fresh(t)))
			writeSlot(t, s, 3, "third@x.com", oauthCreds(atThird, rtThird, fresh(t)))
			rep, err := Run(context.Background(), s, Options{})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if len(rep.Findings) != 0 || rep.ExitCode() != 0 {
				t.Errorf("findings = %v exit = %d, want none and 0 during an outage", kinds(rep), rep.ExitCode())
			}
			assertAllUnverified(t, rep, o.res.Status.String())
		})
	}
}

// assertAllUnverified checks that the live login and every slot with a
// credential is unverified for reason, with no owner.
func assertAllUnverified(t *testing.T, rep *Report, reason string) {
	t.Helper()
	if rep.Live.Verdict != VerdictUnverified || rep.Live.Reason != reason || rep.Live.Owner != nil {
		t.Errorf("live = %s (%s) owner=%v, want unverified (%s)", rep.Live.Verdict, rep.Live.Reason, rep.Live.Owner, reason)
	}
	for _, s := range rep.Slots {
		if s.Verdict != VerdictUnverified || s.Reason != reason || s.Owner != nil {
			t.Errorf("slot %d = %s (%s) owner=%v, want unverified (%s)", s.Number, s.Verdict, s.Reason, s.Owner, reason)
		}
	}
}

// TestDoctorNeverRefreshesExpiredTokens pins never-refresh: when every access
// token is expired, doctor makes no profile call and no Refresh call (the
// FakeClient fails the test on either), reads every holder "unverified
// (expired)", and still reports the shared token from the fingerprint alone.
func TestDoctorNeverRefreshesExpiredTokens(t *testing.T) {
	p := newProfiles(nil)
	fc := p.client(t)
	fc.ProfileDetailedFn = func(_ context.Context, tok string) oauth.ProfileResult {
		t.Errorf("profile called with an expired access token")
		return oauth.ProfileResult{}
	}
	s := newStore(t, fc)
	writeRoster(t, s,
		rec{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"},
		rec{num: 2, email: "ge@x.com", org: "org-g", uid: "u-g"},
	)
	writeLive(t, "dpemmons@x.com", "org-d", oauthCreds(atGeLive, rtGe, stale(t)))
	writeSlot(t, s, 1, "dpemmons@x.com", oauthCreds(atGeOld, rtGe, stale(t)))
	writeSlot(t, s, 2, "ge@x.com", oauthCreds(atGe2, rtGe, stale(t)))

	rep, err := Run(context.Background(), s, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	assertAllUnverified(t, rep, ReasonExpired)
	if got, want := kinds(rep), []string{KindSharedToken}; !reflect.DeepEqual(got, want) {
		t.Errorf("finding kinds = %v, want %v", got, want)
	}
	if st := finding(t, rep, KindSharedToken); st.Evidence.Outcome != ReasonExpired {
		t.Errorf("shared-token outcome = %q, want %q", st.Evidence.Outcome, ReasonExpired)
	}
}

// TestDoctorSetAsideAndUnverifiedDoNotCount pins the exit rule: a slot already
// set aside (verified foreign, refused everywhere) and a slot whose token is
// expired are listed but are not findings, so the run exits 0.
func TestDoctorSetAsideAndUnverifiedDoNotCount(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{
		"at-a": ok("a@x.com", "org-a", "u-a"),
		"at-c": ok("c@x.com", "org-c", "u-c"),
	})
	s := newStore(t, p.client(t))
	setAside := map[string]any{"setAside": map[string]any{
		"reason": "foreign-token", "ownerEmail": "c@x.com", "ownerOrg": "org-c",
		"fingerprint": "", "at": fixedNow, "via": "profile",
	}}
	writeRoster(t, s,
		rec{num: 1, email: "a@x.com", org: "org-a", uid: "u-a"},
		rec{num: 2, email: "b@x.com", org: "org-b", uid: "u-b", extra: setAside},
		rec{num: 3, email: "d@x.com", org: "org-d", uid: "u-d"},
	)
	writeLive(t, "a@x.com", "org-a", oauthCreds("at-a", "rt-a", fresh(t)))
	writeSlot(t, s, 1, "a@x.com", oauthCreds("at-a", "rt-a", fresh(t)))
	writeSlot(t, s, 2, "b@x.com", oauthCreds("at-c", "rt-c", fresh(t)))
	writeSlot(t, s, 3, "d@x.com", oauthCreds("at-d", "rt-d", stale(t)))

	rep, err := Run(context.Background(), s, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.Findings) != 0 || !rep.OK || rep.ExitCode() != 0 {
		t.Fatalf("findings = %v ok=%v exit=%d, want none/true/0", kinds(rep), rep.OK, rep.ExitCode())
	}
	if row := slotRow(t, rep, 2); row.Verdict != VerdictMismatch || row.SetAside == nil {
		t.Errorf("slot 2 = %+v, want a listed mismatch carrying its setAside", row)
	}
	if row := slotRow(t, rep, 3); row.Verdict != VerdictUnverified || row.Reason != ReasonExpired {
		t.Errorf("slot 3 = %s (%s), want unverified (expired)", row.Verdict, row.Reason)
	}
}

// TestDoctorCustomConfigDirHeader pins that under a custom CLAUDE_CONFIG_DIR
// the report says the live login inspected is that directory's, in the text
// header and as live.configDir in JSON.
func TestDoctorCustomConfigDirHeader(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{"at-a": ok("a@x.com", "org-a", "u-a")})
	s := newStore(t, p.client(t))
	dir := t.TempDir()
	testutil.Setenv(t, "CLAUDE_CONFIG_DIR", dir)
	writeRoster(t, s, rec{num: 1, email: "a@x.com", org: "org-a", uid: "u-a"})
	writeLive(t, "a@x.com", "org-a", oauthCreds("at-a", "rt-a", fresh(t)))
	writeSlot(t, s, 1, "a@x.com", oauthCreds("at-a", "rt-a", fresh(t)))

	rep, err := Run(context.Background(), s, Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.Live.ConfigDir != dir {
		t.Errorf("live.configDir = %q, want %q", rep.Live.ConfigDir, dir)
	}
	var out bytes.Buffer
	WriteText(&out, rep)
	if want := "Inspecting the login in CLAUDE_CONFIG_DIR=" + dir; !strings.Contains(out.String(), want) {
		t.Errorf("text header missing %q:\n%s", want, out.String())
	}
}

// TestDoctorOutputCarriesNoToken pins that neither rendering of the report —
// the JSON document or the text — contains any access or refresh token, only
// fingerprints.
func TestDoctorOutputCarriesNoToken(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{
		atGeLive: ok("ge@x.com", "org-g", "u-g"),
		atThird:  ok("third@x.com", "org-t", "u-t"),
	})
	rep := seedNov29(t, p)
	js, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	WriteText(&text, rep)
	for name, out := range map[string]string{"json": string(js), "text": text.String()} {
		for _, secret := range allSecrets {
			if strings.Contains(out, secret) {
				t.Errorf("%s output contains token %q", name, secret)
			}
		}
	}
	if rep.Live.Fingerprint == nil || !strings.HasPrefix(*rep.Live.Fingerprint, "sha256:") {
		t.Errorf("live fingerprint = %v, want a sha256: fingerprint", rep.Live.Fingerprint)
	}
}

// TestDoctorReportModeShape pins the JSON contract: schemaVersion 1, and
// repairs, orphans and findings present as arrays (never null). In report mode
// fix is false and repairs empty — --refresh with nothing expired refreshes
// nothing — and --prune-keychain without --fix is answered with a notice;
// --keychain off macOS is answered "not applicable" and scans nothing, while on
// macOS it scans (keychainScanned true) and, with nothing found, adds no
// notice; with --fix and nothing to repair, fix is true, repairs is still an
// empty array and no notice is added. None of them changes the exit status.
func TestDoctorReportModeShape(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    Options
		plat    *platform.Platform // forced onto the store; nil keeps the detected one
		fix     bool
		scanned bool
		notices int
	}{
		{"report mode", Options{Refresh: true, PruneKeychain: true}, nil, false, false, 1},
		{"--keychain off macOS", Options{Keychain: true}, platformPtr(platform.Linux), false, false, 1},
		{"--keychain on macOS", Options{Keychain: true}, platformPtr(platform.MacOS), false, true, 0},
		{"--fix with nothing to repair", Options{Fix: true}, nil, true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{"at-a": ok("a@x.com", "org-a", "u-a")})
			s := newStore(t, p.client(t))
			if tc.plat != nil {
				s.Platform = *tc.plat
			}
			writeRoster(t, s, rec{num: 1, email: "a@x.com", org: "org-a", uid: "u-a"})
			writeLive(t, "a@x.com", "org-a", oauthCreds("at-a", "rt-a", fresh(t)))
			writeSlot(t, s, 1, "a@x.com", oauthCreds("at-a", "rt-a", fresh(t)))
			rep, err := Run(context.Background(), s, tc.opts)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			js, _ := json.Marshal(rep)
			var doc map[string]any
			if err := json.Unmarshal(js, &doc); err != nil {
				t.Fatal(err)
			}
			if doc["schemaVersion"] != float64(1) || doc["fix"] != tc.fix || doc["keychainScanned"] != tc.scanned || doc["ok"] != true {
				t.Errorf("header fields = %v", doc)
			}
			for _, k := range []string{"repairs", "orphans", "findings", "slots"} {
				if _, isArr := doc[k].([]any); !isArr {
					t.Errorf("%s = %#v, want a JSON array", k, doc[k])
				}
			}
			if n := len(doc["repairs"].([]any)); n != 0 {
				t.Errorf("repairs has %d entries, want 0", n)
			}
			if len(rep.Notices) != tc.notices || rep.ExitCode() != 0 {
				t.Errorf("notices = %q exit = %d, want %d notices and 0", rep.Notices, rep.ExitCode(), tc.notices)
			}
		})
	}
}

// platformPtr returns &p, for a table's optional platform.
func platformPtr(p platform.Platform) *platform.Platform { return &p }

// TestShadowFingerprint pins the shadow-file drift report: a .credentials.json
// on a different lineage from the Keychain item is reported; one on the same
// lineage (a newer access token, same refresh token) is not.
func TestShadowFingerprint(t *testing.T) {
	kc := oauthCreds("at-1", "rt-1", 0)
	cases := []struct {
		name string
		src  credstore.ActiveOAuthSources
		want string
	}{
		{"no keychain item", credstore.ActiveOAuthSources{File: kc}, ""},
		{"no file", credstore.ActiveOAuthSources{Keychain: kc}, ""},
		{"same lineage", credstore.ActiveOAuthSources{Keychain: kc, File: oauthCreds("at-2", "rt-1", 0)}, ""},
		{"different lineage", credstore.ActiveOAuthSources{Keychain: kc, File: oauthCreds("at-9", "rt-9", 0)},
			*oauth.CredentialFingerprint(oauthCreds("at-9", "rt-9", 0))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shadowFingerprint(tc.src); got != tc.want {
				t.Errorf("shadowFingerprint = %q, want %q", got, tc.want)
			}
		})
	}
}
