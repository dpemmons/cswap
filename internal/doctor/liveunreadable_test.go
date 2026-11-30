// Tests for a run whose live login could not be read (DESIGN A29): on macOS a
// failed read of Claude Code's Keychain item is not "no Keychain item", so the
// plaintext file is never judged as the live login in its place, and nothing
// that rests on knowing the live login — the relabel, --refresh's uniqueness
// rule, an adoption's "held nowhere else" — acts. Also the ambiguous-adoption
// finding's evidence, which is about the target's own token.
package doctor

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/paths"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// keychainDown is a credential store whose active Keychain item cannot be
// read: ReadActiveOAuthSources reports it failed, as every bounded attempt
// raising does, and ReadActive (which RelabelLive's in-lock re-check uses)
// falls through to the plaintext file, as the real store does once the failed
// read has marked the Keychain unusable. It works on any platform: the file
// stands in for a shadow .credentials.json that is not the live login.
type keychainDown struct {
	credstore.Store
}

func (k keychainDown) ReadActiveOAuthSources() (credstore.ActiveOAuthSources, error) {
	src, err := k.Store.ReadActiveOAuthSources()
	src.Keychain, src.KeychainFailed = "", true
	return src, err
}

// downKeychain makes s's active Keychain item unreadable.
func downKeychain(s *store.Store) {
	s.Creds = keychainDown{Store: s.Creds}
}

// hasNotice reports whether any notice contains part.
func hasNotice(r *Report, part string) bool {
	for _, n := range r.Notices {
		if strings.Contains(n, part) {
			return true
		}
	}
	return false
}

// TestDoctorKeychainUnreadableNeverJudgesTheFile pins collect's rule on the
// Nov-29 shape with the Keychain item unreadable and a shadow file holding
// ge's token. The file is not the live login, so the live row is unverified
// (keychain unreadable) with no fingerprint, a notice says why, and --fix makes
// no relabel: the label, the active slot and the live credential are as they
// were. Slot 1's own verdict does not rest on the live login (its fresh token
// was profiled), so it is still set aside.
func TestDoctorKeychainUnreadableNeverJudgesTheFile(t *testing.T) {
	p := newProfiles(nov29Answers())
	s := nov29FixStore(t, p.client(t))
	downKeychain(s)
	spy := spyOn(s)

	rep := runFix(t, s)

	if got, want := repairResults(rep), []string{"set-aside:1:applied"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repairs = %v, want %v: the file is not the live login, so nothing relabels it (%+v)", got, want, rep.Repairs)
	}
	if got := liveLabelEmail(t); got != "dpemmons@x.com" {
		t.Errorf("live label = %q, want dpemmons@x.com unchanged", got)
	}
	if data, _ := s.ReadSequence(); data.ActiveAccountNumber != nil {
		t.Errorf("activeAccountNumber = %v, want unset", *data.ActiveAccountNumber)
	}
	if spy.count() != 0 {
		t.Errorf("WriteActive called %d times", spy.count())
	}
	if rep.Live.Verdict != VerdictUnverified || rep.Live.Reason != ReasonKeychainUnreadable ||
		rep.Live.Fingerprint != nil || rep.Live.Owner != nil {
		t.Errorf("live = %+v, want unverified (%s) with no fingerprint and no owner", rep.Live, ReasonKeychainUnreadable)
	}
	if !hasNotice(rep, "Could not read Claude Code's Keychain item") {
		t.Errorf("notices = %q, want the unreadable-Keychain notice", rep.Notices)
	}
	for _, f := range rep.Findings {
		if f.Kind == KindLiveMislabelled || f.Live {
			t.Errorf("finding %+v rests on the live login, which was not read", f)
		}
	}
}

// TestDoctorKeychainUnreadableRefreshesNothing pins --refresh's half. Slot 2
// (ge, never the live label nor active) holds the live login's generation
// with an expired access token, and there is no shadow file. With the live
// login unread, slot 2 is a fingerprint group of one; granting it would
// consume the refresh token Claude Code's Keychain item still holds. Nothing
// is granted, no repair is recorded, slot 2's backup is unchanged, and a
// notice says why.
func TestDoctorKeychainUnreadableRefreshesNothing(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{"at-d": ok("dpemmons@x.com", "org-d", "u-d")})
	rot := &rotator{t: t, grants: map[string]int{}}
	p.refresh = rot.refresh
	s := newStore(t, p.client(t))
	writeRoster(t, s,
		rec{num: 1, email: "dpemmons@x.com", org: "org-d", uid: "u-d"},
		rec{num: 2, email: "ge@x.com", org: "org-g", uid: "u-g"},
	)
	writeLive(t, "dpemmons@x.com", "org-d", "")
	if err := os.Remove(paths.GetCredentialsPath()); err != nil {
		t.Fatal(err)
	}
	writeSlot(t, s, 1, "dpemmons@x.com", oauthCreds("at-d", "rt-d", fresh(t)))
	shared := oauthCreds("at-ge-old", rtGe, stale(t))
	writeSlot(t, s, 2, "ge@x.com", shared)
	downKeychain(s)

	rep := runOpts(t, s, Options{Refresh: true})

	if g := rot.granted(); len(g) != 0 {
		t.Errorf("grants = %v, want none: no token can be shown not to be the live login's", g)
	}
	if len(rep.Repairs) != 0 {
		t.Errorf("repairs = %+v, want none", rep.Repairs)
	}
	if got, _ := s.ReadAccountCredentials("2", "ge@x.com"); got != shared {
		t.Errorf("slot 2's backup changed")
	}
	if !hasNotice(rep, "--refresh refreshed nothing") {
		t.Errorf("notices = %q, want the --refresh notice", rep.Notices)
	}
}

// TestDoctorKeychainUnreadableAdoptsNothing pins R2's half. Slot 2 holds
// acct3's token (a mismatch, so a target) and an orphaned Keychain login holds
// acct2's own login, which would be adopted. With the live login unread, "held
// nowhere else" was established without it, so the adoption is refused (the
// login could be the live one's) and slot 2 is set aside instead; its backup
// is unchanged. The orphan-login finding that remains says why --fix did not
// adopt, rather than promising that it would.
func TestDoctorKeychainUnreadableAdoptsNothing(t *testing.T) {
	p := newProfiles(map[string]oauth.ProfileResult{atOf(3): okAcct(3), atOf(2): okAcct(2)})
	s, kc := macStore(t, p.client(t))
	writeRoster(t, s, rec{num: 2, email: acctEmail(2), org: acctOrg(2), uid: acctUID(2)})
	foreign := oauthCreds(atOf(3), rtOf(3), fresh(t))
	writeSlot(t, s, 2, acctEmail(2), foreign)
	svc := putLogin(t, kc, "/Users/u/.claude-acct2", oauthCreds(atOf(2), rtOf(2), fresh(t)))
	downKeychain(s)

	rep := runOpts(t, s, Options{Fix: true, Keychain: true})

	if got, want := repairResults(rep), []string{"adopt:2:refused", "set-aside:2:applied"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repairs = %v, want %v (%+v)", got, want, rep.Repairs)
	}
	if d := rep.Repairs[0].Detail; rep.Repairs[0].Service != svc || !strings.Contains(d, "Keychain item could not be read") {
		t.Errorf("adopt repair = %+v, want the refusal naming %s and the unread Keychain item", rep.Repairs[0], svc)
	}
	if got, _ := s.ReadAccountCredentials("2", acctEmail(2)); got != foreign {
		t.Errorf("slot 2's backup changed: an adoption landed")
	}
	if f := finding(t, rep, KindOrphanLogin); !strings.Contains(f.Remedy, "Keychain item could not be read") {
		t.Errorf("orphan-login remedy = %q, want it to say the adoption waits on the Keychain", f.Remedy)
	}
}

// TestDoctorAmbiguousAdoptionEvidenceIsTheTargets pins the ambiguous-adoption
// finding's evidence: like its fingerprint, it is about the target's own
// token. Two orphaned logins each verify as acct2's, so slot 2 is ambiguous;
// its evidence outcome is "ok" when its token was verified as another
// account's, and "unauthorized" when the endpoint rejected it — what the remedy
// beside it says.
func TestDoctorAmbiguousAdoptionEvidenceIsTheTargets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer oauth.ProfileResult
		want   string
	}{
		{"verified as another account's", okAcct(3), oauth.ProfileOK.String()},
		{"rejected by the endpoint", oauth.ProfileResult{Status: oauth.ProfileUnauthorized, Detail: "http-401"}, oauth.ProfileUnauthorized.String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{
				"at-slot-2": tc.answer, atOf(2): okAcct(2), "at-2-other": okAcct(2),
			})
			s, kc := macStore(t, p.client(t))
			writeRoster(t, s, rec{num: 2, email: acctEmail(2), org: acctOrg(2), uid: acctUID(2)})
			writeSlot(t, s, 2, acctEmail(2), oauthCreds("at-slot-2", "rt-slot-2", fresh(t)))
			putLogin(t, kc, "/Users/u/.claude-acct2", oauthCreds(atOf(2), rtOf(2), fresh(t)))
			putLogin(t, kc, "/Users/u/.claude-acct2-again", oauthCreds("at-2-other", "rt-2-other", fresh(t)))

			rep := runOpts(t, s, Options{Keychain: true})

			f := finding(t, rep, KindAmbiguousAdoption)
			if f.Evidence.Outcome != tc.want {
				t.Errorf("evidence = %+v, want outcome %q (remedy %q)", f.Evidence, tc.want, f.Remedy)
			}
		})
	}
}

// flakyLive is a credential store whose live-login reads after the first go
// wrong as configured: downAfter makes the Keychain item unreadable
// (KeychainFailed), as keychainDown does; fileErr reports an unreadable
// .credentials.json beside a read item on every read.
type flakyLive struct {
	credstore.Store
	reads     int
	downAfter bool
	fileErr   error
}

func (f *flakyLive) ReadActiveOAuthSources() (credstore.ActiveOAuthSources, error) {
	src, err := f.Store.ReadActiveOAuthSources()
	f.reads++
	if f.downAfter && f.reads > 1 {
		src.Keychain, src.KeychainFailed = "", true
	}
	if f.fileErr != nil && !src.KeychainFailed {
		src.FileErr = f.fileErr
	}
	return src, err
}

// countNotices counts the report's notices containing part.
func countNotices(r *Report, part string) int {
	n := 0
	for _, x := range r.Notices {
		if strings.Contains(x, part) {
			n++
		}
	}
	return n
}

// TestDoctorRefreshRereadCarriesItsNotices pins the notices of the --refresh
// re-read. Slot 2's expired token is refreshed (an applied refresh), so every
// holder is read again and the report is that read's. When the Keychain item
// could not be read the second time, the live row is unverified (keychain
// unreadable) and the notice explaining it is there, once. When both reads
// remark on an unreadable .credentials.json, the remark is said once, not once
// per read.
func TestDoctorRefreshRereadCarriesItsNotices(t *testing.T) {
	for _, tc := range []struct {
		name      string
		downAfter bool
		fileErr   error
		notice    string
	}{
		{"keychain unreadable on the re-read", true, nil, noticeLiveUnreadable},
		{"file unreadable on both reads", false, errors.New("permission denied"), "Could not read Claude Code's .credentials.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProfiles(map[string]oauth.ProfileResult{
				"at-a":        ok("a@x.com", "org-a", "u-a"),
				"rt-b-AT-ROT": ok("b@x.com", "org-b", "u-b"),
			})
			rot := &rotator{t: t, grants: map[string]int{}}
			p.refresh = rot.refresh
			s, _, _ := expiredUniqueStore(t, p)
			s.Creds = &flakyLive{Store: s.Creds, downAfter: tc.downAfter, fileErr: tc.fileErr}

			rep := runOpts(t, s, Options{Refresh: true})

			if got, want := refreshRepairs(rep), []string{"2:applied"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("refreshed repairs = %v, want %v (%+v)", got, want, rep.Repairs)
			}
			if n := countNotices(rep, tc.notice); n != 1 {
				t.Errorf("notices = %q, want %q exactly once (found %d)", rep.Notices, tc.notice, n)
			}
			if tc.downAfter && (rep.Live.Verdict != VerdictUnverified || rep.Live.Reason != ReasonKeychainUnreadable) {
				t.Errorf("live = %s (%s), want unverified (%s) from the re-read", rep.Live.Verdict, rep.Live.Reason, ReasonKeychainUnreadable)
			}
		})
	}
}
