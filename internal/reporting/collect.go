// collect.go — the shared usage-collection pipeline feeding both human and JSON
// reporting: static sentinels → dead-token quarantine → atomic reserve →
// staggered parallel fetch → record → replan → post-fetch quarantine (spec
// 02§13). Sentinels are re-derived every pass and never persisted.
//
// Implements spec 02§13 (_collect_usage_entries, _static_usage_sentinel,
// _run_usage_fetches, _persist_poll_plans, _usage_by_account) and 02§17 (the
// gating semantics: fresh entries served without a fetch, stale poll-due entries
// refetched, a stale entry with a future nextPollAt served not refetched, the
// owned-and-expired sentinel winning over a fresh stored entry). The 0.25s ·
// idx fetch stagger keeps N accounts from bursting the endpoint in one instant
// (spec 02§2 _FETCH_STAGGER_S). Go-side, an inactive slot whose login is past
// its hard expiry is sentinelled re-login-needed without a fetch (DESIGN A30).
package reporting

import (
	"context"
	"strconv"
	"sync"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/clock"
	"git.dpemmons.com/dpemmons/cswap/internal/credstore"
	"git.dpemmons.com/dpemmons/cswap/internal/jsonout"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/procdetect"
	"git.dpemmons.com/dpemmons/cswap/internal/sessprofile"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// FetchStaggerInterval is _FETCH_STAGGER_S: the delay applied before fetch idx
// (idx · this) so parallel usage fetches never hit the endpoint simultaneously
// (spec 02§2).
const FetchStaggerInterval = 250 * time.Millisecond

// staggerSleep delays a parallel fetch's start. It is a package seam so tests
// pace deterministically; production sleeps real wall time, matching Python's
// time.sleep in _run_usage_fetches (unrelated to the injected wall clock, which
// times persisted state only).
var staggerSleep = func(d time.Duration) { time.Sleep(d) }

// CollectUsageEntries runs the store-backed usage collection for the given
// accounts, returning one identity-guarded UsageEntry per slot with any derived
// sentinel overlaid (spec 02§13). fetch=nil (on-demand callers: --list/--status/
// snapshots) makes every account a candidate but respects persisted poll plans;
// a non-nil set restricts which accounts may be fetched this pass (the auto
// engine / TUI watch view). Final eligibility is decided atomically by
// store.Usage.Reserve. Sentinels are re-derived every pass and never persisted.
func CollectUsageEntries(s *store.Store, infos []AccountInfo, fetch map[string]bool) map[string]usage.UsageEntry {
	return collectUsageEntries(s, infos, fetch, nil)
}

// collectUsageEntries is CollectUsageEntries with a force set: the accounts the
// user asked to refresh by name. They are reserved with usage.ReserveForced, so
// a fresh reading, a parked poll plan or cswap's own failure backoff does not
// stop them — but the server's Retry-After window of a 429 does (DESIGN A31):
// the store refuses that reserve, and the slot keeps its last reading. Every
// other account follows fetch exactly as before. Sentinel slots (dead
// token, no credentials, an owned expired token, an API key, an inactive login
// past its hard expiry) are never fetched, forced or not: there is nothing a
// fetch could learn — and an inactive
// set-aside slot holds another account's token, and an inactive shared-token
// slot one another holder relies on, which no fetch may touch.
func collectUsageEntries(s *store.Store, infos []AccountInfo, fetch, force map[string]bool) map[string]usage.UsageEntry {
	st := s.Usage
	identities := make(map[string]usage.Identity, len(infos))
	infoByNum := make(map[string]AccountInfo, len(infos))
	for _, info := range infos {
		num := strconv.Itoa(info.Number)
		identities[num] = usage.Identity{Email: info.Email, OrgUUID: info.OrgUUID}
		infoByNum[num] = info
	}

	// Static sentinels: derivable without a network call.
	sentinels := make(map[string]string, len(infos))
	for _, info := range infos {
		if sent := staticUsageSentinel(s, info); sent != "" {
			sentinels[strconv.Itoa(info.Number)] = sent
		}
	}

	entries := st.Entries(identities)

	// Dead refresh-token lineage: quarantine (also stops the endless 401/429
	// fetch loop, since a quarantined slot leaves `requested`).
	for _, info := range infos {
		num := strconv.Itoa(info.Number)
		if _, has := sentinels[num]; !has && entries[num].TokenDead() {
			sentinels[num] = jsonout.UsageReloginRequired
		}
	}

	// requested keeps sequence order so the fetch stagger indexes deterministically.
	var requested, forced []string
	for _, info := range infos {
		num := strconv.Itoa(info.Number)
		if _, has := sentinels[num]; has {
			continue
		}
		switch {
		case force[num]:
			forced = append(forced, num)
		case fetch == nil || fetch[num]:
			requested = append(requested, num)
		}
	}

	// The network client is nil in store-only contexts (a bare store built with
	// no oauth.Client); skip the reserve/fetch pass entirely rather than claim
	// slots we cannot fetch. Python always has the oauth module available.
	if s.OAuth != nil && len(requested)+len(forced) > 0 {
		toFetch, _ := st.ReserveForced(forced, identities)
		won, _ := st.Reserve(requested, identities, fetch == nil)
		toFetch = append(toFetch, won...)
		if len(toFetch) > 0 {
			pre := entries
			fetchInfos := make([]AccountInfo, 0, len(toFetch))
			for _, num := range toFetch {
				fetchInfos = append(fetchInfos, infoByNum[num])
			}
			records := runUsageFetches(s, fetchInfos)
			for num, rec := range records {
				// The burn log learns only from the account the default login
				// is using, grouped by tier (DESIGN A28).
				rec.Active = infoByNum[num].IsActive
				rec.Tier = credentialTier(infoByNum[num].Creds)
				records[num] = rec
			}
			_ = st.Record(records, identities)
			for num, rec := range records {
				if rec.Sentinel != "" {
					sentinels[num] = rec.Sentinel
				}
			}
			entries = st.Entries(identities)
			persistPollPlans(s, records, pre, entries, infoByNum, identities)
			// A fresh invalid_grant advanced the strike to the dead threshold;
			// surface re-login-needed in this pass rather than next.
			for _, num := range toFetch {
				if entries[num].TokenDead() {
					sentinels[num] = jsonout.UsageReloginRequired
				}
			}
		}
	}

	out := make(map[string]usage.UsageEntry, len(infos))
	for _, info := range infos {
		num := strconv.Itoa(info.Number)
		out[num] = usage.WithSentinel(entries[num], sentinels[num])
	}
	return out
}

// credentialTier is a credential's rate-limit tier, else its subscription
// type, else "": what groups learned burn rates, since a percent per hour
// means a different load on a different plan.
func credentialTier(creds string) string {
	data := oauth.ExtractOAuthData(creds)
	if data == nil {
		return ""
	}
	if t, _ := data["rateLimitTier"].(string); t != "" {
		return t
	}
	t, _ := data["subscriptionType"].(string)
	return t
}

// UsageEntriesByAccount builds the info rows and collects usage in one pass,
// the convenience *core.Switcher's frozen UsageEntriesByAccount delegates to.
func UsageEntriesByAccount(s *store.Store, fetch map[string]bool) map[string]usage.UsageEntry {
	return CollectUsageEntries(s, BuildAccountsInfo(s), fetch)
}

// UsageByAccount maps each managed slot to its decision-grade usage value —
// a usage map (last-good while trusted), a sentinel string, or nil — used by the
// switch strategies (spec 02§13 _usage_by_account).
func UsageByAccount(s *store.Store) map[string]any {
	entries := CollectUsageEntries(s, BuildAccountsInfo(s), nil)
	out := make(map[string]any, len(entries))
	for num, e := range entries {
		out[num] = e.DecisionValue()
	}
	return out
}

// staticUsageSentinel returns the sentinel state derivable without a network
// call, or "" (spec 02§13 _static_usage_sentinel). Re-derived every pass so it
// never outlives the condition that produced it.
//
// A set-aside slot (DESIGN A29) holds another account's token: fetching it
// would record that account's quota under this label, and a refresh inside the
// fetch would rotate a lineage this slot does not own. It is sentinelled, and
// sentinel slots are never fetched. The sentinel is NEVER put on the ACTIVE
// row: the engine reads a sentinel on the current account as nil headroom and
// fails over ungated (autoswitch/tick.go), and the active row's usage comes
// from the live login, not from the stored backup the verdict is about.
//
// A shared-token slot (DESIGN A29) holds a credential the live login or a
// differently-labelled slot also holds: a refresh inside its fetch would rotate
// that lineage out from under the other holder. It is sentinelled the same way.
// The flag is derived inactive-only (store.SharedTokenSlots), which is where
// the never-the-active-row rule for it lives.
//
// An INACTIVE slot whose stored login is past its hard expiry (claudeAiOauth.
// refreshTokenExpiresAt plus oauth.LoginExpirySlack, DESIGN A30) is sentinelled
// re-login-needed: its refresh token can only answer invalid_grant, so a fetch
// would spend a doomed refresh, and the sentinel's nil headroom keeps the
// auto-switch engine off the slot. It is derived, never persisted, so it lifts
// the moment a fresh login lands in the backup. It is never put on the active
// row (whose credential is the live login, which Claude Code owns), and it
// yields to a same-identity session profile that still holds a live login the
// fetch would use in place of the backup (sessionProfileHoldsLiveLogin: a
// fresh access token, or a live session owning an expired one) — the fetch
// reads that profile first, so the slot's usage is still readable.
func staticUsageSentinel(s *store.Store, info AccountInfo) string {
	if info.SetAside != nil && !info.IsActive {
		return jsonout.UsageSetAside
	}
	if info.SharedToken {
		return jsonout.UsageSharedToken
	}
	if credstore.LooksLikeAPIKey(info.Creds) {
		return jsonout.UsageAPIKey
	}
	if info.Creds == "" || oauth.ExtractAccessToken(info.Creds) == "" {
		if info.IsActive && info.KeychainUnavailable {
			return jsonout.UsageKeychainUnavailable
		}
		return jsonout.UsageNoCredentials
	}
	if !info.IsActive && oauth.LoginExpired(info.Creds, s.Clk.Now()) && !sessionProfileHoldsLiveLogin(s, info) {
		return jsonout.UsageReloginRequired
	}
	if info.IsActive {
		// Owned + locally expired must stay visible even when the fetch is gated:
		// only an owner (Claude Code / live session) may refresh this credential,
		// and it hasn't. The expiry check gates the process scan so the common
		// non-expired path pays nothing.
		oauthData := oauth.ExtractOAuthData(info.Creds)
		if oauthData != nil && oauth.IsOAuthTokenExpired(oauthData["expiresAt"], s.Clk.Now()) &&
			(activeCCRunning(s) || len(s.LiveSessionPidsFor(strconv.Itoa(info.Number), info.Email)) > 0) {
			return jsonout.UsageTokenExpired
		}
	}
	return ""
}

// sessionProfileHoldsLiveLogin reports whether the slot's session profile holds
// a login of this slot's own identity that is not past its hard expiry (an
// OAuth credential with an access token whose refreshTokenExpiresAt is unknown
// or still ahead, DESIGN A30) AND that the inactive fetch path
// (fetchAccountUsage) would actually use instead of the backup: its access
// token is still fresh, or, once that has expired, a live session owns the
// profile (the fetch then answers token_expired without refreshing anything).
// An expired-access-token profile with no live session does not count, because
// the fetch falls through to the backup, whose login is dead, and would spend
// the doomed refresh the sentinel exists to prevent. The profile is read
// strictly read-only through the same reader the fetch uses, and a profile an
// in-session /login re-pointed at another account
// (sessprofile.SessionIdentityDrifted) does not count, because the fetch would
// not use it either. Called only once the backup's login has expired, so the
// common path pays no profile read.
func sessionProfileHoldsLiveLogin(s *store.Store, info AccountInfo) bool {
	dir := s.SessionDir(strconv.Itoa(info.Number), info.Email)
	creds, ok := sessprofile.ReadSessionCredentials(reportKC, dir)
	if !ok || sessprofile.SessionIdentityDrifted(dir, info.Email, info.OrgUUID) {
		return false
	}
	if oauth.ExtractAccessToken(creds) == "" {
		return false
	}
	now := s.Clk.Now()
	if oauth.LoginExpired(creds, now) {
		return false
	}
	// The fetch uses the profile only while its access token is fresh, or, once
	// expired, while a live session owns it (it then answers token_expired with
	// no refresh). Otherwise it falls through to the expired backup.
	return !oauth.IsOAuthTokenExpired(oauth.ExtractOAuthData(creds)["expiresAt"], now) ||
		len(s.LiveSessionPidsFor(strconv.Itoa(info.Number), info.Email)) > 0
}

// runUsageFetches fetches the given accounts in parallel, staggering each start
// by idx · FetchStaggerInterval (spec 02§13 _run_usage_fetches). Results are
// collected under a mutex and joined before the caller records them.
func runUsageFetches(s *store.Store, infos []AccountInfo) map[string]usage.FetchRecord {
	results := make(map[string]usage.FetchRecord, len(infos))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for idx, info := range infos {
		wg.Add(1)
		go func(idx int, info AccountInfo) {
			defer wg.Done()
			if idx > 0 {
				staggerSleep(time.Duration(idx) * FetchStaggerInterval)
			}
			rec := fetchAccountUsage(s, info)
			mu.Lock()
			results[strconv.Itoa(info.Number)] = rec
			mu.Unlock()
		}(idx, info)
	}
	wg.Wait()
	return results
}

// persistPollPlans adapts and persists the cadence of every slot just fetched
// successfully, so the next collector inherits the plan (spec 02§13
// _persist_poll_plans). Failures are paced by the store's backoff instead and
// keep their now-past-due plan for when the backoff lifts.
func persistPollPlans(
	s *store.Store,
	records map[string]usage.FetchRecord,
	pre, post map[string]usage.UsageEntry,
	infoByNum map[string]AccountInfo,
	identities map[string]usage.Identity,
) {
	now := clock.Seconds(s.Clk)
	threshold, models := resolvePollInputs(s)
	plans := make(map[string]usage.PollPlan, len(records))
	for num, rec := range records {
		if rec.Sentinel != "" || rec.Error != "" {
			continue
		}
		after, hasAfter := post[num]
		if !hasAfter || after.FetchedAt == nil {
			continue
		}
		before := pre[num]
		recent429 := before.Last429At != nil && (now-*before.Last429At) < usage.Recent429WindowS
		nextPoll, interval := usage.PlanAfterFetch(usage.PlanInput{
			PrevIntervalS: before.PollIntervalS,
			PrevUsage:     before.LastGood,
			NewUsage:      after.LastGood,
			IsActive:      infoByNum[num].IsActive,
			Threshold:     threshold,
			Models:        models,
			Recent429:     recent429,
			Now:           now,
		})
		np, iv := nextPoll, interval
		plans[num] = usage.PollPlan{NextPollAt: &np, IntervalS: &iv}
	}
	if len(plans) > 0 {
		_ = s.Usage.SetPollPlan(plans, identities)
	}
}

// activeCCRunning reports whether any default-profile Claude Code / live session
// instance is running (spec 02§13 _active_cc_running). It fails CLOSED, matching
// Python's `except Exception: return True`: if the instance probe cannot be
// completed — e.g. the sessions/ide directory is unreadable — assume an owner
// may exist so we never refresh the live credential out from under a running
// Claude Code. Only a probe that completes and finds nothing returns false.
func activeCCRunning(s *store.Store) bool {
	sessions, ides, err := procdetect.GetRunningInstancesErr(procdetect.GetClaudeDir())
	if err != nil {
		return true
	}
	return len(sessions) > 0 || len(ides) > 0
}

// backgroundCtx is the per-fetch context; oauth applies its own 5s per-request
// deadline internally (spec 02§2 usage API timeout).
func backgroundCtx() context.Context { return context.Background() }
