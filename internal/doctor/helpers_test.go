// Shared scaffolding for the doctor tests: a store rooted at a fresh $HOME with
// the fake Keychain, a fixed clock and an injected oauth.FakeClient, plus
// writers for the roster, the live login (its .claude.json label and its
// credential) and slot backups, and a profile fake that answers by access token
// and counts every call (and fails the test on a Refresh unless the test
// supplies one).
package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/paths"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

const fixedNow = "2026-11-29T12:00:00Z"

// newStore builds a Store at a brand-new $HOME with the fixed clock and oc.
// keychain.NewFake() keeps the test binary off the developer's login Keychain
// (the Keychain is per-user, not per-$HOME).
func newStore(t *testing.T, oc oauth.Client) *store.Store {
	t.Helper()
	s, _ := newStoreKC(t, oc)
	return s
}

// newStoreKC is newStore returning its fake Keychain too, for the tests that
// seed per-directory Claude Code logins in it.
func newStoreKC(t *testing.T, oc oauth.Client) (*store.Store, *keychain.Fake) {
	t.Helper()
	kc := keychain.NewFake()
	return newStoreOn(t, oc, kc), kc
}

// newStoreOn is newStore over the Keychain client kc, for the tests that wrap
// the fake (a write that fails).
func newStoreOn(t *testing.T, oc oauth.Client, kc keychain.KeychainClient) *store.Store {
	t.Helper()
	testutil.Setenv(t, "HOME", t.TempDir())
	testutil.Unsetenv(t, "CLAUDE_CONFIG_DIR")
	testutil.Unsetenv(t, "XDG_DATA_HOME")
	testutil.Setenv(t, "NO_COLOR", "1")
	s, err := store.New(store.Options{
		Clock:    testutil.FixedClock(t, fixedNow),
		OAuth:    oc,
		Keychain: kc,
		Stderr:   &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	if err := s.SetupDirectories(); err != nil {
		t.Fatalf("SetupDirectories: %v", err)
	}
	return s
}

// rec is one roster record.
type rec struct {
	num             int
	email, org, uid string
	extra           map[string]any // more record keys (setAside)
}

// writeRoster writes sequence.json holding recs in order.
func writeRoster(t *testing.T, s *store.Store, recs ...rec) {
	t.Helper()
	seq := []int{}
	accounts := map[string]any{}
	for _, r := range recs {
		seq = append(seq, r.num)
		m := map[string]any{"email": r.email, "organizationUuid": r.org, "uuid": r.uid}
		for k, v := range r.extra {
			m[k] = v
		}
		accounts[strconv.Itoa(r.num)] = m
	}
	body, err := json.Marshal(map[string]any{
		"activeAccountNumber": nil, "lastUpdated": fixedNow, "sequence": seq, "accounts": accounts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.SequenceFile, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeLive writes the live login: the .claude.json oauthAccount label and the
// plaintext credential (the file Claude Code falls back to; the fake Keychain
// holds nothing, so it is the live credential on every platform). Both land
// under CLAUDE_CONFIG_DIR when it is set.
func writeLive(t *testing.T, email, org, creds string) {
	t.Helper()
	cfg, err := json.Marshal(map[string]any{"oauthAccount": map[string]any{
		"emailAddress": email, "organizationUuid": org,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.GetGlobalConfigPath(), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.GetCredentialsPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.GetCredentialsPath(), []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeSlot writes a slot's backup credential.
func writeSlot(t *testing.T, s *store.Store, num int, email, creds string) {
	t.Helper()
	if err := s.Creds.WriteBackup(strconv.Itoa(num), email, creds); err != nil {
		t.Fatalf("WriteBackup: %v", err)
	}
}

// Expiry stamps relative to fixedNow, in epoch milliseconds.
func fresh(t *testing.T) int64 { return at(t, time.Hour) }
func stale(t *testing.T) int64 { return at(t, -time.Hour) }

func at(t *testing.T, d time.Duration) int64 {
	t.Helper()
	now, err := time.Parse(time.RFC3339, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	return now.Add(d).UnixMilli()
}

// oauthCreds builds an OAuth credential blob.
func oauthCreds(access, refresh string, expiresAtMS int64) string {
	b, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken": access, "refreshToken": refresh, "expiresAt": expiresAtMS,
	}})
	return string(b)
}

// profiles is a ProfileDetailed fake answering by access token. Unknown
// tokens answer transient. calls counts every call per token; the FakeClient
// it builds fails the test on any Refresh.
type profiles struct {
	mu      sync.Mutex
	answers map[string]oauth.ProfileResult
	calls   map[string]int
	// refresh, when set, answers Refresh (the --refresh tests); unset, any
	// Refresh fails the test.
	refresh func(ctx context.Context, creds string) oauth.RefreshOutcome
}

func newProfiles(answers map[string]oauth.ProfileResult) *profiles {
	return &profiles{answers: answers, calls: map[string]int{}}
}

func (p *profiles) client(t *testing.T) *oauth.FakeClient {
	return &oauth.FakeClient{
		ProfileDetailedFn: func(_ context.Context, tok string) oauth.ProfileResult {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.calls[tok]++
			if r, ok := p.answers[tok]; ok {
				return r
			}
			return oauth.ProfileResult{Status: oauth.ProfileTransient, Detail: oauth.ErrNetwork}
		},
		RefreshFn: func(ctx context.Context, creds string) oauth.RefreshOutcome {
			if p.refresh != nil {
				return p.refresh(ctx, creds)
			}
			t.Errorf("doctor called Refresh; without --refresh it must never refresh a token")
			return oauth.RefreshOutcome{Error: oauth.ErrTransient}
		},
	}
}

func (p *profiles) total() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.calls {
		n += c
	}
	return n
}

// ok is a ProfileOK answer for an owner.
func ok(email, org, uid string) oauth.ProfileResult {
	return oauth.ProfileResult{Status: oauth.ProfileOK, Email: email, OrgUUID: org, AccountUUID: uid}
}

// kinds returns the report's finding kinds in order.
func kinds(r *Report) []string {
	out := []string{}
	for _, f := range r.Findings {
		out = append(out, f.Kind)
	}
	return out
}

// finding returns the first finding of kind, failing the test when absent.
func finding(t *testing.T, r *Report, kind string) Finding {
	t.Helper()
	for _, f := range r.Findings {
		if f.Kind == kind {
			return f
		}
	}
	t.Fatalf("no %s finding; findings = %v", kind, kinds(r))
	return Finding{}
}

// slotRow returns slot num's row.
func slotRow(t *testing.T, r *Report, num int) Slot {
	t.Helper()
	for _, s := range r.Slots {
		if s.Number == num {
			return s
		}
	}
	t.Fatalf("no row for slot %d", num)
	return Slot{}
}
