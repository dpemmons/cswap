// sharedtoken_test.go — the shared-token refresh guard (DESIGN A29) end to end
// through *core.Switcher: the auto engine's tick over the frozen
// autoswitch.Switcher facade, and `cswap run`'s bootstrap refusal over
// session.Accounts.
// Slot 2 holds the live login's lineage under its own label, so it is the
// guarded slot; slot 1 is the active slot in that shared group, which must keep
// its headroom.
package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/autoswitch"
	"git.dpemmons.com/dpemmons/cswap/internal/cerr"
	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/lifecycle"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/session"
	"git.dpemmons.com/dpemmons/cswap/internal/settings"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

// sharedTokenClient counts refreshes and usage fetches per access token and
// reports tok-1 at 20% and every other token at 5% (5h window). Fetches run in
// goroutines, so it locks.
type sharedTokenClient struct {
	mu        sync.Mutex
	refreshes int
	fetched   map[string]int
}

func (c *sharedTokenClient) client() *oauth.FakeClient {
	return &oauth.FakeClient{
		RefreshFn: func(_ context.Context, _ string) oauth.RefreshOutcome {
			c.mu.Lock()
			c.refreshes++
			c.mu.Unlock()
			return oauth.RefreshOutcome{Error: oauth.ErrTransient}
		},
		UsageFn: func(_ context.Context, accessToken string) (map[string]any, error) {
			c.mu.Lock()
			c.fetched[accessToken]++
			c.mu.Unlock()
			pct := 5.0
			if accessToken == "tok-1" {
				pct = 20.0
			}
			return map[string]any{"five_hour": map[string]any{"utilization": pct}}, nil
		},
	}
}

// newSharedTokenSwitcher builds newTestSwitcher's store with the recording
// oauth client wired in, and seeds slots 1-3 with slot 2 holding slot 1's (the
// live login's) lineage under its own label. Live is acct1.
func newSharedTokenSwitcher(t *testing.T, rec *sharedTokenClient) *Switcher {
	t.Helper()
	home := t.TempDir()
	testutil.Setenv(t, "HOME", home)
	testutil.Unsetenv(t, "CLAUDE_CONFIG_DIR")
	testutil.Unsetenv(t, "XDG_DATA_HOME")
	testutil.Setenv(t, "NO_COLOR", "1")
	clk := testutil.FixedClock(t, "2026-07-17T09:00:00Z")
	sw, err := New(store.Options{Clock: clk, OAuth: rec.client(), Keychain: keychain.NewFake(), Stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	if err := sw.SetupDirectories(); err != nil {
		t.Fatalf("SetupDirectories: %v", err)
	}
	prevOut := lifecycle.Output
	lifecycle.Output = &bytes.Buffer{}
	t.Cleanup(func() { lifecycle.Output = prevOut })

	seedManaged(t, sw, "1", "acct1@x.com", oauthCreds("tok-1"))
	seedManaged(t, sw, "2", "acct2@x.com", oauthCreds("tok-1")) // the live lineage, mislabelled
	seedManaged(t, sw, "3", "acct3@x.com", oauthCreds("tok-3"))
	writeSeqDirect(t, sw, ptrInt(1), []int{1, 2, 3}, map[string]json.RawMessage{
		"1": rawRecord(map[string]any{"email": "acct1@x.com", "uuid": "", "organizationUuid": "", "organizationName": ""}),
		"2": rawRecord(map[string]any{"email": "acct2@x.com", "uuid": "", "organizationUuid": "", "organizationName": ""}),
		"3": rawRecord(map[string]any{"email": "acct3@x.com", "uuid": "", "organizationUuid": "", "organizationName": ""}),
	})
	seedLive(t, sw, "acct1@x.com", oauthCreds("tok-1"))
	return sw
}

// TestEngineTickKeepsActiveHeadroomInSharedGroup pins the never-the-active-row
// rule on the engine. The active slot 1 is in a shared group (slot 2 holds its
// lineage under another label), yet it keeps its headroom: 20% used is below
// the 90% threshold, so the tick holds. Were the sentinel put on the active row,
// its headroom would read nil and, with UnhealthyTicks 1, the engine would fail
// over ungated onto slot 3. The shared slot 2 itself has nil headroom and is
// never fetched.
func TestEngineTickKeepsActiveHeadroomInSharedGroup(t *testing.T) {
	rec := &sharedTokenClient{fetched: map[string]int{}}
	sw := newSharedTokenSwitcher(t, rec)

	cfg := settings.Default()
	cfg.UnhealthyTicks = 1
	var polls []autoswitch.PollEvent
	var switches []autoswitch.SwitchEvent
	onEvent := func(ev autoswitch.Event) {
		switch e := ev.(type) {
		case autoswitch.PollEvent:
			polls = append(polls, e)
		case autoswitch.SwitchEvent:
			switches = append(switches, e)
		}
	}
	engine := autoswitch.NewEngine(autoswitchAdapter{sw}, cfg, onEvent, true,
		autoswitch.WithClock(sw.Clk),
		autoswitch.WithOAuthClient(rec.client()),
		autoswitch.WithStatePath(t.TempDir()+"/autoswitch_state.json"))

	outcome := engine.Tick()
	if len(polls) != 1 {
		t.Fatalf("poll events = %d, want 1", len(polls))
	}
	if h := polls[0].Headroom["1"]; h == nil || *h != 80 {
		t.Errorf("active slot 1 headroom = %v, want 80 (it is never sentinelled)", h)
	}
	if h, ok := polls[0].Headroom["2"]; ok && h != nil {
		t.Errorf("shared slot 2 headroom = %v, want nil", *h)
	}
	if outcome != autoswitch.NoAction || len(switches) != 0 {
		t.Errorf("tick = outcome %v, switches %+v; want NoAction and no switch (below threshold)", outcome, switches)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.refreshes != 0 {
		t.Errorf("RefreshFn called %d times, want 0", rec.refreshes)
	}
}

// probeFailRunner is a session.Runner whose `claude auth status` probe always
// reports logged out and which never execs: bootstrap runs, then validation
// fails and the profile is cleaned up. Nothing real is spawned.
type probeFailRunner struct{}

func (probeFailRunner) LookPath(string) (string, error) { return "claude", nil }
func (probeFailRunner) Probe([]string, []string, time.Duration) (string, int, error) {
	return "", 1, nil
}
func (probeFailRunner) Exec(string, []string, []string) error { return errors.New("no exec in tests") }

// TestRunBootstrapRefusesSharedToken pins the refusal on `cswap run`'s
// bootstrap through the real derivation: slot 2 holds the live login's
// lineage, so bootstrapping its session profile is refused with a SessionError
// pointing at `cswap doctor`, and RefreshFn is never called. Slot 3, which
// shares nothing, is bootstrapped and refreshed as before (validation then
// fails on the fake probe; the refresh came before it).
func TestRunBootstrapRefusesSharedToken(t *testing.T) {
	rec := &sharedTokenClient{fetched: map[string]int{}}
	sw := newSharedTokenSwitcher(t, rec)
	m := session.NewManager(sw, session.Options{
		OAuth:    rec.client(),
		Keychain: keychain.NewFake(),
		Stdout:   &bytes.Buffer{},
		Runner:   probeFailRunner{},
		Getenv:   func(string) string { return "" },
		Environ:  func() []string { return nil },
	})

	_, _, _, err := m.SetupSession("2", false, false)
	if err == nil || cerr.TypeName(err) != string(cerr.KindSession) ||
		!strings.Contains(err.Error(), "holds a token another login also holds") || !strings.Contains(err.Error(), "cswap doctor") {
		t.Errorf("SetupSession(2) err = %v, want the shared-token SessionError pointing at cswap doctor", err)
	}
	rec.mu.Lock()
	got := rec.refreshes
	rec.mu.Unlock()
	if got != 0 {
		t.Errorf("bootstrap of shared slot 2 called RefreshFn %d times, want 0", got)
	}

	if _, _, _, err := m.SetupSession("3", false, false); err != nil && strings.Contains(err.Error(), "holds a token another login also holds") {
		t.Errorf("control: unshared slot 3 refused as shared: %v", err)
	}
	rec.mu.Lock()
	got = rec.refreshes
	rec.mu.Unlock()
	if got != 1 {
		t.Errorf("control: bootstrap of unshared slot 3 called RefreshFn %d times, want 1", got)
	}
}
