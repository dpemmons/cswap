// Tests for the shared-token refresh guard in reporting (DESIGN A29): an
// INACTIVE slot whose credential the live login or a differently-labelled slot
// also holds is derived on every BuildAccountsInfo, carries the shared-token
// sentinel, and is therefore never fetched and never refreshed. The active row
// never carries it.
package reporting

import (
	"context"
	"strings"
	"sync"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/jsonout"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// expiredMS is an expiresAt long past, so an inactive slot's fetch would refresh
// it first (oauth.TryFetchUsageForAccount's proactive refresh).
const expiredMS = 1000

// tokenRecorder is an oauth.FakeClient that counts refreshes and usage fetches
// per access token. Fetches run in staggered goroutines, so it locks; read the
// counts only after the collector has joined.
type tokenRecorder struct {
	mu        sync.Mutex
	refreshed map[string]int
	fetched   map[string]int
}

func newTokenRecorder() *tokenRecorder {
	return &tokenRecorder{refreshed: map[string]int{}, fetched: map[string]int{}}
}

func (r *tokenRecorder) client() *oauth.FakeClient {
	return &oauth.FakeClient{
		RefreshFn: func(_ context.Context, creds string) oauth.RefreshOutcome {
			r.mu.Lock()
			r.refreshed[oauth.ExtractAccessToken(creds)]++
			r.mu.Unlock()
			return oauth.RefreshOutcome{Error: oauth.ErrTransient}
		},
		UsageFn: func(_ context.Context, accessToken string) (map[string]any, error) {
			r.mu.Lock()
			r.fetched[accessToken]++
			r.mu.Unlock()
			return map[string]any{"five_hour": map[string]any{"utilization": 20.0}}, nil
		},
	}
}

func (r *tokenRecorder) refreshes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.refreshed {
		n += c
	}
	return n
}

// sharedTokenStore seeds the roster 1 (alice), 2 (bob), 3 (carol), the live
// login as liveEmail holding the live lineage rt-live, and the given backups.
func sharedTokenStore(t *testing.T, rec *tokenRecorder, liveEmail string, backups map[string]string) *store.Store {
	t.Helper()
	s := newStore(t, testutil.FixedClock(t, fixedNow), rec.client())
	writeSequenceRaw(t, s, `{
  "activeAccountNumber": 1, "lastUpdated": "x", "sequence": [1, 2, 3],
  "accounts": {
    "1": {"email": "alice@example.com", "organizationUuid": "", "organizationName": ""},
    "2": {"email": "bob@example.com", "organizationUuid": "", "organizationName": ""},
    "3": {"email": "carol@example.com", "organizationUuid": "", "organizationName": ""}
  }
}`)
	writeLiveConfig(t, s, liveEmail, "")
	writeActiveCreds(t, s, oauthCreds("at-live", "rt-live", farFutureMS))
	emails := map[string]string{"1": "alice@example.com", "2": "bob@example.com", "3": "carol@example.com"}
	for num, creds := range backups {
		writeBackup(t, s, num, emails[num], creds, `{"oauthAccount":{"emailAddress":"`+emails[num]+`"}}`)
	}
	return s
}

// TestCollect_SharedTokenNeverRefreshed pins the guard on the usage path. Slot 2
// holds an EXPIRED older generation of the live lineage under its own label;
// fetching it would refresh it first and rotate the live login's token. It must
// be sentinelled with RefreshFn never called, forced by name or not, while the
// active row is fetched normally. With the live login unmanaged (no active row)
// the live credential is still a holder, so slot 2 is still guarded.
func TestCollect_SharedTokenNeverRefreshed(t *testing.T) {
	t.Run("live login managed in slot 1", func(t *testing.T) {
		rec := newTokenRecorder()
		s := sharedTokenStore(t, rec, "alice@example.com", map[string]string{
			"1": oauthCreds("at-live", "rt-live", farFutureMS),
			"2": oauthCreds("at-old", "rt-live", expiredMS),
			"3": oauthCreds("at-3", "rt-3", farFutureMS),
		})
		infos := BuildAccountsInfo(s)
		if !infos[0].IsActive || infos[0].SharedToken {
			t.Fatalf("slot 1 = active %v shared %v, want the active row and never shared", infos[0].IsActive, infos[0].SharedToken)
		}
		if !infos[1].SharedToken || infos[2].SharedToken {
			t.Fatalf("shared = [2:%v 3:%v], want slot 2 only", infos[1].SharedToken, infos[2].SharedToken)
		}

		entries := CollectUsageEntries(s, infos, nil)
		if got := entries["2"].Sentinel; got != jsonout.UsageSharedToken {
			t.Errorf("slot 2 sentinel = %q, want %q", got, jsonout.UsageSharedToken)
		}
		if got := entries["1"].Sentinel; got != "" {
			t.Errorf("active slot 1 sentinel = %q, want none (it keeps its headroom)", got)
		}
		_ = collectUsageEntries(s, infos, nil, map[string]bool{"2": true})
		if n := rec.refreshes(); n != 0 {
			t.Errorf("RefreshFn called %d times (%v), want 0: slot 2 shares the live lineage", n, rec.refreshed)
		}
		if n := rec.fetched["at-old"]; n != 0 {
			t.Errorf("slot 2 fetched %d times, want 0", n)
		}
		if n := rec.fetched["at-live"]; n == 0 {
			t.Errorf("active slot 1 never fetched, want it fetched normally")
		}
	})

	t.Run("live login unmanaged", func(t *testing.T) {
		rec := newTokenRecorder()
		s := sharedTokenStore(t, rec, "stranger@example.com", map[string]string{
			"1": oauthCreds("at-1", "rt-1", farFutureMS),
			"2": oauthCreds("at-old", "rt-live", expiredMS),
			"3": oauthCreds("at-3", "rt-3", farFutureMS),
		})
		infos := BuildAccountsInfo(s)
		entries := CollectUsageEntries(s, infos, nil)
		if got := entries["2"].Sentinel; got != jsonout.UsageSharedToken {
			t.Errorf("slot 2 sentinel = %q, want %q (the unmanaged live login holds its lineage)", got, jsonout.UsageSharedToken)
		}
		if n := rec.refreshes(); n != 0 {
			t.Errorf("RefreshFn called %d times (%v), want 0", n, rec.refreshed)
		}
		for _, num := range []string{"1", "3"} {
			if got := entries[num].Sentinel; got != "" {
				t.Errorf("slot %s sentinel = %q, want none", num, got)
			}
		}
	})
}

// TestListAccounts_SharedTokenRow pins the surfaces: usageStatus shared_token in
// the list JSON and the sentinel note in the list text, on the shared slot only.
func TestListAccounts_SharedTokenRow(t *testing.T) {
	rec := newTokenRecorder()
	s := sharedTokenStore(t, rec, "alice@example.com", map[string]string{
		"1": oauthCreds("at-live", "rt-live", farFutureMS),
		"2": oauthCreds("at-old", "rt-live", farFutureMS),
		"3": oauthCreds("at-3", "rt-3", farFutureMS),
	})
	got, err := ListAccounts(s, false, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	status := map[int]any{}
	for _, r := range got.(map[string]any)["accounts"].([]any) {
		row := r.(map[string]any)
		status[row["number"].(int)] = row["usageStatus"]
	}
	if status[2] != "shared_token" {
		t.Errorf("slot 2 usageStatus = %v, want shared_token", status[2])
	}
	for _, n := range []int{1, 3} {
		if status[n] == "shared_token" {
			t.Errorf("slot %d usageStatus = shared_token, want only slot 2", n)
		}
	}

	var buf strings.Builder
	infos := BuildAccountsInfo(s)
	renderAccounts(&buf, s, infos, CollectUsageEntries(s, infos, nil), false)
	if note := sentinelNotes[jsonout.UsageSharedToken]; note == "" || !strings.Contains(buf.String(), note) {
		t.Errorf("shared-token note %q missing:\n%s", note, buf.String())
	}
}

// TestUsageEntryLines_SharedTokenHasNoLastSeen: the shared-token note is not
// followed by the stored reading as "last seen" — whose quota it is was never
// proven. The same entry under token_expired does show it, so the reading is
// one lastSeenNote would print.
func TestUsageEntryLines_SharedTokenHasNoLastSeen(t *testing.T) {
	fetched, age := 1000.0, 3600.0
	entry := usage.UsageEntry{
		Sentinel:  jsonout.UsageSharedToken,
		LastGood:  map[string]any{"five_hour": map[string]any{"pct": 53.0}},
		FetchedAt: &fetched, AgeS: &age,
	}
	if lines := usageEntryLines(entry, noteSlot{}); len(lines) != 1 {
		t.Errorf("shared-token lines = %q, want the note alone", lines)
	}
	entry.Sentinel = jsonout.UsageTokenExpired
	if lines := usageEntryLines(entry, noteSlot{}); len(lines) != 2 {
		t.Errorf("control: token_expired lines = %q, want note + last seen", lines)
	}
}
