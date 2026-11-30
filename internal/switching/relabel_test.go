// Tests for RelabelLive, doctor's repair R1 (DESIGN A29): the live login is
// relabelled as its token's owner — ~/.claude.json's oauthAccount from the
// owner slot's saved config, and activeAccountNumber — with every other config
// key kept and the live credential never written; every refusal (a changed
// live fingerprint, zero or several owner slots, a set-aside owner slot, a
// corrupt ~/.claude.json, a saved config naming someone else) changes nothing;
// and a running Claude Code does not stop it but is reported.
package switching

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/ownership"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
)

// activeWriteSpy counts every write of the live credential.
type activeWriteSpy struct {
	credstore.Store
	writes int
}

func (w *activeWriteSpy) WriteActive(creds string) error {
	w.writes++
	return w.Store.WriteActive(creds)
}

// relabelFixture is the 2026-11-29 shape: Claude Code holds ge's token under
// dpemmons's label (slot 1, recorded active); slot 1's backup holds the same
// bytes; slot 2 is ge's own slot with its saved config; slot 3 is unrelated.
// ~/.claude.json carries other settings that a relabel must keep.
type relabelFixture struct {
	s       *store.Store
	spy     *activeWriteSpy
	live    string
	liveFP  string
	cfgPath string
}

const relabelConfig = `{"numStartups": 7, "projects": {"/w": {"allowedTools": []}}, ` +
	`"oauthAccount": {"emailAddress": "dpemmons@x.com", "organizationUuid": "org-d", "accountUuid": "u-d"}}`

func newRelabelFixture(t *testing.T, extra map[string]map[string]any) *relabelFixture {
	t.Helper()
	s := newTestStore(t, nil)
	live := oauthCreds("at-ge", "rt-ge")
	recs := map[string]json.RawMessage{}
	for num, f := range map[string]map[string]any{
		"1": {"email": "dpemmons@x.com", "organizationUuid": "org-d", "uuid": "u-d"},
		"2": {"email": "ge@x.com", "organizationUuid": "org-g", "uuid": "u-g"},
		"3": {"email": "third@x.com", "organizationUuid": "org-t", "uuid": "u-t"},
	} {
		for k, v := range extra[num] {
			f[k] = v
		}
		recs[num] = record(f)
	}
	seq := []int{1, 2, 3}
	for num, f := range extra {
		if _, seeded := recs[num]; !seeded {
			recs[num] = record(f)
			n, _ := strconv.Atoi(num)
			seq = append(seq, n)
		}
	}
	writeSeq(t, s, seqData(ptrInt(1), seq, recs))
	seedBackup(t, s, "1", "dpemmons@x.com", live, "org-d")
	seedBackup(t, s, "2", "ge@x.com", oauthCreds("at-ge-old", "rt-ge"), "org-g")
	seedBackup(t, s, "3", "third@x.com", oauthCreds("at-t", "rt-t"), "org-t")
	seedLive(t, s, "dpemmons@x.com", "org-d", live)
	cfgPath := filepath.Join(s.Home, ".claude.json")
	if err := os.WriteFile(cfgPath, []byte(relabelConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	spy := &activeWriteSpy{Store: s.Creds}
	s.Creds = spy
	return &relabelFixture{s: s, spy: spy, live: live, liveFP: *oauth.CredentialFingerprint(live), cfgPath: cfgPath}
}

func (f *relabelFixture) request() RelabelRequest {
	return RelabelRequest{
		Owner:           ownership.Identity{Email: "ge@x.com", Org: "org-g", UUID: "u-g"},
		LiveFingerprint: f.liveFP,
	}
}

func fileText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestRelabelLiveRewritesLabelNotToken pins the repair: the live config's
// oauthAccount becomes slot 2's saved one and every other key survives,
// activeAccountNumber becomes 2, the result names the owner slot and the slot
// the old label named, and the live credential is never written.
func TestRelabelLiveRewritesLabelNotToken(t *testing.T) {
	f := newRelabelFixture(t, nil)
	res, err := RelabelLive(f.s, f.request())
	if err != nil {
		t.Fatalf("RelabelLive: %v", err)
	}
	if res.Slot != "2" || res.PreviousSlot != "1" || res.ClaudeRunning {
		t.Errorf("result = %+v, want slot 2, previous 1, Claude Code not running", res)
	}
	if f.spy.writes != 0 {
		t.Errorf("WriteActive called %d times; a relabel must never write the live credential", f.spy.writes)
	}
	if got := readActiveCreds(t, f.s); got != f.live {
		t.Errorf("live credential changed")
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(fileText(t, f.cfgPath)), &cfg); err != nil {
		t.Fatalf("config does not parse after the relabel: %v", err)
	}
	acct, _ := cfg["oauthAccount"].(map[string]any)
	if acct["emailAddress"] != "ge@x.com" || acct["organizationUuid"] != "org-g" {
		t.Errorf("oauthAccount = %v, want slot 2's saved ge@x.com / org-g", acct)
	}
	if cfg["numStartups"] != float64(7) || cfg["projects"] == nil {
		t.Errorf("relabel lost the config's other keys: %v", cfg)
	}
	data, _ := f.s.ReadSequence()
	if data.ActiveAccountNumber == nil || *data.ActiveAccountNumber != 2 {
		t.Errorf("activeAccountNumber = %v, want 2", data.ActiveAccountNumber)
	}
}

// TestRelabelLiveRefuses pins every refusal: a *RelabelRefusal whose reason
// says why, and nothing changed — the config bytes, the roster bytes and the
// live credential are as they were, and the live credential was never written.
func TestRelabelLiveRefuses(t *testing.T) {
	setAside := map[string]any{"reason": "foreign-token", "ownerEmail": "x@x.com", "fingerprint": "fp", "via": "profile"}
	cases := []struct {
		name  string
		extra map[string]map[string]any
		setup func(t *testing.T, f *relabelFixture, req *RelabelRequest)
		want  string
	}{
		{
			name: "live fingerprint changed since verification",
			setup: func(_ *testing.T, _ *relabelFixture, req *RelabelRequest) {
				req.LiveFingerprint = *oauth.CredentialFingerprint(oauthCreds("at-x", "rt-other"))
			},
			want: StateChanged,
		},
		{
			name: "no owner slot",
			setup: func(_ *testing.T, _ *relabelFixture, req *RelabelRequest) {
				req.Owner.Email, req.Owner.UUID = "nobody@x.com", "u-n"
			},
			want: "no account is labelled nobody@x.com",
		},
		{
			name:  "several owner slots",
			extra: map[string]map[string]any{"4": {"email": "ge@x.com", "organizationUuid": "org-g", "uuid": "u-g"}},
			want:  "several accounts are labelled ge@x.com (Account-2, Account-4)",
		},
		{
			name:  "the only owner slot is set aside",
			extra: map[string]map[string]any{"2": {"setAside": setAside}},
			want:  "no account is labelled ge@x.com",
		},
		{
			name: "~/.claude.json does not parse",
			setup: func(t *testing.T, f *relabelFixture, _ *RelabelRequest) {
				if err := os.WriteFile(f.cfgPath, []byte(`{"numStartups": 7, "oauthAccount": `), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: "does not parse",
		},
		{
			name: "saved config names another email",
			setup: func(t *testing.T, f *relabelFixture, _ *RelabelRequest) {
				if err := f.s.WriteAccountConfig("2", "ge@x.com", backupConfig("someone@x.com", "org-g")); err != nil {
					t.Fatal(err)
				}
			},
			want: "saved config names someone@x.com",
		},
		{
			name: "no saved config",
			setup: func(t *testing.T, f *relabelFixture, _ *RelabelRequest) {
				if err := f.s.WriteAccountConfig("2", "ge@x.com", `{}`); err != nil {
					t.Fatal(err)
				}
			},
			want: "has no saved oauthAccount",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRelabelFixture(t, tc.extra)
			req := f.request()
			if tc.setup != nil {
				tc.setup(t, f, &req)
			}
			cfgBefore, seqBefore := fileText(t, f.cfgPath), fileText(t, f.s.SequenceFile)

			_, err := RelabelLive(f.s, req)
			var refusal *RelabelRefusal
			if !errors.As(err, &refusal) {
				t.Fatalf("err = %v, want a *RelabelRefusal", err)
			}
			if !strings.Contains(refusal.Reason, tc.want) {
				t.Errorf("reason = %q, want it to contain %q", refusal.Reason, tc.want)
			}
			if got := fileText(t, f.cfgPath); got != cfgBefore {
				t.Errorf("a refused relabel rewrote ~/.claude.json:\n%s", got)
			}
			if got := fileText(t, f.s.SequenceFile); got != seqBefore {
				t.Errorf("a refused relabel rewrote the roster:\n%s", got)
			}
			if f.spy.writes != 0 || readActiveCreds(t, f.s) != f.live {
				t.Errorf("a refused relabel touched the live credential (writes %d)", f.spy.writes)
			}
		})
	}
}

// TestRelabelLiveProceedsWithClaudeRunning pins that a running Claude Code
// (a live session file for this very process) does not stop the relabel, and
// is reported so doctor can say to re-run after a restart.
func TestRelabelLiveProceedsWithClaudeRunning(t *testing.T) {
	f := newRelabelFixture(t, nil)
	sessions := filepath.Join(f.s.Home, ".claude", "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	body, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": "s", "kind": "interactive"})
	if err := os.WriteFile(filepath.Join(sessions, strconv.Itoa(pid)+".json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := RelabelLive(f.s, f.request())
	if err != nil {
		t.Fatalf("RelabelLive: %v", err)
	}
	if !res.ClaudeRunning || res.Slot != "2" {
		t.Errorf("result = %+v, want applied to slot 2 with ClaudeRunning", res)
	}
}
