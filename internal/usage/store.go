// The cache/usage.json table: identity-guarded rows with the lock protocol
// (a) lock-read-reserve (b) fetch unlocked (c) lock-merge-write.
//
// Implements spec 04§2.1 (on-disk format + legacy handling), 04§2.5 (UsageStore
// methods: entries/claim/reserve/record/set_poll_plan/clear_dead_token), 04§2.6
// (_failure_backoff_s), plus the Go-side DropReading (DESIGN A29: doctor drops a
// reading taken with another account's token) and the Go-side retryAfterUntil
// row key (DESIGN A31: the server's Retry-After window of a 429, which a
// forced reserve honours). Writes go through atomicfile (04§7.2: mkstemp → replace
// → chmod 0600/0700 on non-Windows); reads are lock-free (atomic replaces).
// LastGood is persisted verbatim as a map (Amendment A1).
package usage

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"

	"git.dpemmons.com/dpemmons/cswap/internal/atomicfile"
	"git.dpemmons.com/dpemmons/cswap/internal/clock"
	"git.dpemmons.com/dpemmons/cswap/internal/filelock"
)

// Store is the per-account usage table backed by cache/usage.json under
// cache/.usage.lock. The clock supplies epoch-second wall time (Python's
// injectable clock() -> float seam).
type Store struct {
	path     string
	lockPath string
	clk      clock.Clock
}

// PollPlan is a scheduler's per-slot (nextPollAt, pollIntervalS). Nil pointers
// clear the respective field (04§2.5 set_poll_plan).
type PollPlan struct {
	NextPollAt *float64
	IntervalS  *float64
}

// NewStore returns a Store for cache/usage.json under cacheDir (04§2.5).
func NewStore(cacheDir string, clk clock.Clock) *Store {
	return &Store{
		path:     filepath.Join(cacheDir, "usage.json"),
		lockPath: filepath.Join(cacheDir, ".usage.lock"),
		clk:      clk,
	}
}

func (s *Store) now() float64 { return clock.Seconds(s.clk) }

// -- raw I/O ---------------------------------------------------------------

// fileState is usage.json's content: the per-account rows (values are the raw
// per-row objects, usually map[string]any) and the machine-wide burn log
// (DESIGN A28), carried through every writer so none drops it.
type fileState struct {
	rows map[string]any
	burn []any
}

// readFile reads usage.json. Missing, unreadable, corrupt, non-dict, or
// schemaVersion != 2 files read as empty (04§2.1 legacy handling).
func (s *Store) readFile() fileState {
	empty := fileState{rows: map[string]any{}}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return empty
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return empty
	}
	top, ok := raw.(map[string]any)
	if !ok || !numEqualsInt(top["schemaVersion"], SchemaVersion) {
		return empty
	}
	accounts, ok := top["accounts"].(map[string]any)
	if !ok {
		return empty
	}
	burn, _ := top["burnLog"].([]any)
	return fileState{rows: accounts, burn: burn}
}

func (s *Store) writeFile(f fileState) error {
	top := map[string]any{
		"schemaVersion": SchemaVersion,
		"accounts":      f.rows,
	}
	if len(f.burn) > 0 {
		top["burnLog"] = f.burn
	}
	return atomicfile.WriteJSON(s.path, top, atomicfile.Opts{})
}

// matches reports whether a stored row's identity equals id (04§2.5 _matches):
// row is a dict AND row["email"] == id.Email AND
// row.get("organizationUuid", "") == id.OrgUUID.
func matches(row any, id Identity) bool {
	m, ok := row.(map[string]any)
	if !ok {
		return false
	}
	if !valEqStr(m["email"], id.Email) {
		return false
	}
	org, present := m["organizationUuid"]
	if !present {
		// row.get("organizationUuid", "") default.
		org = ""
	}
	return valEqStr(org, id.OrgUUID)
}

func freshRow(id Identity) map[string]any {
	return map[string]any{"email": id.Email, "organizationUuid": id.OrgUUID}
}

// -- read model ------------------------------------------------------------

// Entries returns an identity-guarded snapshot for the given slots (04§2.5).
// A row that is missing or belongs to a different account yields an empty
// UsageEntry. Reads are lock-free.
func (s *Store) Entries(ids map[string]Identity) map[string]UsageEntry {
	now := s.now()
	file := s.readFile()
	rows := file.rows
	burns := parseBurnLog(file.burn)
	out := make(map[string]UsageEntry, len(ids))
	for num, id := range ids {
		row := rows[num]
		if !matches(row, id) {
			out[num] = UsageEntry{}
			continue
		}
		m := row.(map[string]any)
		fetchedAt := numPtr(m["fetchedAt"])
		var lastGood map[string]any
		if lg, ok := m["lastGood"].(map[string]any); ok {
			lastGood = lg
		}
		var ageS *float64
		if fetchedAt != nil {
			a := now - *fetchedAt
			ageS = &a
		}
		consecutiveFailures := intOf(m["consecutiveFailures"])
		nextPollAt := numPtr(m["nextPollAt"])
		lastAttemptAt := numPtr(m["lastAttemptAt"])
		trustExtended := ageS != nil && *ageS <= TrustMaxAgeS &&
			(consecutiveFailures > 0 ||
				(nextPollAt != nil && now < *nextPollAt) ||
				(lastAttemptAt != nil && (now-*lastAttemptAt) < ClaimTTLS))
		lastError, _ := m["lastError"].(string)
		out[num] = UsageEntry{
			LastGood:            lastGood,
			FetchedAt:           fetchedAt,
			AgeS:                ageS,
			LastAttemptAt:       lastAttemptAt,
			ConsecutiveFailures: consecutiveFailures,
			LastError:           lastError,
			BackoffUntil:        numPtr(m["backoffUntil"]),
			NextPollAt:          nextPollAt,
			PollIntervalS:       numPtr(m["pollIntervalS"]),
			Last429At:           numPtr(m["last429At"]),
			AuthDeadStrikes:     intOf(m["authDeadStrikes"]),
			TrustExtended:       trustExtended,
			History:             parseHistory(m["history"]),
			Tier:                stringOf(m["tier"]),
			Burns:               burns,
			RetryAfterUntil:     numPtr(m["retryAfterUntil"]),
		}
	}
	return out
}

// -- writes ----------------------------------------------------------------

// mutate read-modify-writes rows for nums under the lock. A row whose stored
// identity mismatches is replaced with a fresh one first (04§2.5 _mutate).
func (s *Store) mutate(ids map[string]Identity, nums []string, mutator func(num string, row map[string]any)) error {
	return s.mutateFile(ids, nums, func(num string, row map[string]any, _ *fileState) { mutator(num, row) })
}

// mutateFile is mutate with the whole file in hand, for a writer that also
// updates the burn log.
func (s *Store) mutateFile(ids map[string]Identity, nums []string, mutator func(num string, row map[string]any, f *fileState)) error {
	lock := filelock.New(s.lockPath, 0)
	return lock.With(func() error {
		f := s.readFile()
		for _, num := range nums {
			id := ids[num]
			row, _ := f.rows[num].(map[string]any)
			if !matches(f.rows[num], id) {
				row = freshRow(id)
				f.rows[num] = row
			}
			mutator(num, row, &f)
		}
		return s.writeFile(f)
	})
}

// Claim stamps lastAttemptAt on the given slots (04§2.5). No-op for empty nums.
func (s *Store) Claim(nums []string, ids map[string]Identity) error {
	if len(nums) == 0 {
		return nil
	}
	now := s.now()
	return s.mutate(ids, nums, func(_ string, row map[string]any) {
		row["lastAttemptAt"] = now
		row["claimedAt"] = now
	})
}

// Reserve atomically wins the right to fetch: it re-checks eligibility and
// stamps lastAttemptAt in one locked pass, returning only the slots won
// (04§2.5). An identity-mismatch slot is replaced and won immediately.
// respectPlans=true is the on-demand rule (stale AND (poll-due OR no plan));
// respectPlans=false is the auto engine's (poll-due OR stale).
func (s *Store) Reserve(nums []string, ids map[string]Identity, respectPlans bool) ([]string, error) {
	return s.reserve(nums, ids, func(row map[string]any, now float64) bool {
		return rowEligible(row, now, respectPlans)
	})
}

// ReserveForced is Reserve for a fetch the user asked for by name: it ignores
// the poll plan, the serve TTL and cswap's own failure backoff, all of which
// exist to pace unattended polling, and keeps only the refusals that still
// hold — a dead refresh token, which cannot fetch at all; a live claim
// (claimedAt within ClaimTTLS), whose fetch is still in flight; and the
// server's Retry-After window of a 429 (DESIGN A31), which the usage endpoint
// set, not cswap, and which a request inside it would only extend. The part of
// backoffUntil beyond that window is cswap's pacing and is ignored. lastAttemptAt cannot serve
// here: Record stamps it when a fetch lands too, so it would refuse a refresh
// for ten seconds after every fetch, including one that just failed. A claim
// from a cswap that predates claimedAt is invisible to this check, so a forced
// fetch can duplicate one of its in-flight fetches; that costs one request.
func (s *Store) ReserveForced(nums []string, ids map[string]Identity) ([]string, error) {
	return s.reserve(nums, ids, rowEligibleForced)
}

func (s *Store) reserve(nums []string, ids map[string]Identity, eligible func(row map[string]any, now float64) bool) ([]string, error) {
	if len(nums) == 0 {
		return nil, nil
	}
	now := s.now()
	var won []string
	lock := filelock.New(s.lockPath, 0)
	err := lock.With(func() error {
		f := s.readFile()
		rows := f.rows
		for _, num := range nums {
			id := ids[num]
			row, _ := rows[num].(map[string]any)
			if !matches(rows[num], id) {
				row = freshRow(id)
				rows[num] = row
			} else if !eligible(row, now) {
				continue
			}
			row["lastAttemptAt"] = now
			row["claimedAt"] = now
			won = append(won, num)
		}
		if len(won) > 0 {
			return s.writeFile(f)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return won, nil
}

// Record merges fetch outcomes (04§2.5). Success and failure are mutually
// exclusive writers: success resets the failure fields, failure never touches
// lastGood/fetchedAt (stale-on-error). Sentinel records are no-ops.
func (s *Store) Record(outcomes map[string]FetchRecord, ids map[string]Identity) error {
	effective := make(map[string]FetchRecord, len(outcomes))
	for n, r := range outcomes {
		if r.Sentinel == "" {
			effective[n] = r
		}
	}
	if len(effective) == 0 {
		return nil
	}
	now := s.now()
	nums := make([]string, 0, len(effective))
	for n := range effective {
		nums = append(nums, n)
	}
	return s.mutateFile(ids, nums, func(num string, row map[string]any, f *fileState) {
		rec := effective[num]
		row["lastAttemptAt"] = now
		delete(row, "claimedAt") // the fetch landed: release the claim
		if rec.Error == "" {
			row["lastGood"] = rec.Usage
			row["fetchedAt"] = now
			if rec.Tier != "" {
				row["tier"] = rec.Tier
			}
			if rec.Active {
				f.burn = recordBurns(f.burn, row, num, rec.Usage, now)
			}
			appendHistory(row, rec.Usage, now, rec.Active)
			row["consecutiveFailures"] = 0
			row["lastError"] = nil
			row["backoffUntil"] = nil
			row["authDeadStrikes"] = 0 // a success proves the token is alive
			delete(row, "retryAfterUntil")
		} else {
			failures := intOf(row["consecutiveFailures"]) + 1
			row["consecutiveFailures"] = failures
			row["lastError"] = rec.Error
			if rec.Error == RateLimitError {
				// Kept across later successes: the planner floors the cadence
				// while a 429 is recent.
				row["last429At"] = now
			}
			// The server's own window, which a forced refresh honours (DESIGN
			// A31). backoffUntil below is at least this long and often longer;
			// it cannot stand in, because the forced path ignores cswap's pacing.
			// A 429 without a Retry-After, Retry-After 0 and every other error
			// name no window. NaN fails > 0; +Inf caps at RetryAfterFloorCapS.
			if rec.Error == RateLimitError && rec.RetryAfterS != nil && *rec.RetryAfterS > 0 {
				row["retryAfterUntil"] = now + math.Min(*rec.RetryAfterS, RetryAfterFloorCapS)
			} else {
				delete(row, "retryAfterUntil")
			}
			row["backoffUntil"] = now + failureBackoffS(failures, rec.RetryAfterS)
			if permanentAuthErrors[rec.Error] {
				row["authDeadStrikes"] = intOf(row["authDeadStrikes"]) + 1
			}
		}
	})
}

// SetPollPlan persists the scheduler's per-slot (nextPollAt, pollIntervalS)
// (04§2.5). A nil pointer clears the field. No-op for empty plans.
func (s *Store) SetPollPlan(plans map[string]PollPlan, ids map[string]Identity) error {
	if len(plans) == 0 {
		return nil
	}
	nums := make([]string, 0, len(plans))
	for n := range plans {
		nums = append(nums, n)
	}
	return s.mutate(ids, nums, func(num string, row map[string]any) {
		p := plans[num]
		row["nextPollAt"] = ptrVal(p.NextPollAt)
		row["pollIntervalS"] = ptrVal(p.IntervalS)
	})
}

// ClearDeadToken resets slots whose credential was just replaced (an add, an
// add-token, an import): it lifts the dead-token quarantine and the failure
// state (04§2.5), and it also drops the poll plan, the backoff, any claim and
// the server's Retry-After window (a new token has its own request budget,
// DESIGN A31), so the slot is due at once. Without that, a reading parked at 100% until a
// reset days away keeps the slot from being polled with its new credential.
//
// The last good reading, its fetchedAt and the 429 history stay. Refresh-in-
// place re-adds the live account, and the A26 rate-limit hold needs that
// reading to keep a 429-starved account instead of failing over blind. The
// next pass replaces it anyway: with no plan, a stale reading is eligible on
// demand and nominated by the engine.
// No-op for empty nums.
func (s *Store) ClearDeadToken(nums []string, ids map[string]Identity) error {
	if len(nums) == 0 {
		return nil
	}
	return s.mutate(ids, nums, func(_ string, row map[string]any) {
		row["authDeadStrikes"] = 0
		row["consecutiveFailures"] = 0
		row["lastError"] = nil
		for _, key := range []string{"backoffUntil", "nextPollAt", "pollIntervalS", "lastAttemptAt", "claimedAt", "retryAfterUntil"} {
			delete(row, key)
		}
	})
}

// DropReading removes the given slots' rows outright — the last good reading,
// its history, the fetch and backoff state — whatever identity they carry
// (DESIGN A29). It is for a reading that was never the slot's own: one taken
// with another account's token, which doctor found the slot holding (set
// aside) or the live login holding under the slot's label (relabelled). Keeping
// such a row would show, and let the engine and the A26 hold act on, the other
// account's quota under this slot's name; ClearDeadToken keeps the reading on
// purpose, so it cannot serve here. The next pass starts the slot from an
// empty row.
//
// The machine-wide burn log is carried through untouched, as every usage.json
// writer does (DESIGN A28): its rates were measured on the sessions that ran,
// whichever label they ran under. No-op for empty nums or slots with no row.
func (s *Store) DropReading(nums []string) error {
	if len(nums) == 0 {
		return nil
	}
	lock := filelock.New(s.lockPath, 0)
	return lock.With(func() error {
		f := s.readFile()
		dropped := false
		for _, num := range nums {
			if _, ok := f.rows[num]; ok {
				delete(f.rows, num)
				dropped = true
			}
		}
		if !dropped {
			return nil
		}
		return s.writeFile(f)
	})
}

// rowEligible evaluates a stored row's fetch eligibility under the write lock
// (04§2.5 _row_eligible).
func rowEligible(row map[string]any, now float64, respectPlans bool) bool {
	if intOf(row["authDeadStrikes"]) >= AuthDeadStrikes {
		return false
	}
	if bu := numPtr(row["backoffUntil"]); bu != nil && now < *bu {
		return false
	}
	if la := numPtr(row["lastAttemptAt"]); la != nil && (now-*la) < ClaimTTLS {
		return false
	}
	fetchedAt := numPtr(row["fetchedAt"])
	stale := fetchedAt == nil || (now-*fetchedAt) > ServeTTLS
	nextPollAt := numPtr(row["nextPollAt"])
	pollDue := nextPollAt != nil && now >= *nextPollAt
	if respectPlans {
		return stale && (pollDue || nextPollAt == nil)
	}
	return pollDue || stale
}

// rowEligibleForced is ReserveForced's rule: not token-dead, no live claim, and
// not inside the server's Retry-After window of a 429 (DESIGN A31).
func rowEligibleForced(row map[string]any, now float64) bool {
	if intOf(row["authDeadStrikes"]) >= AuthDeadStrikes {
		return false
	}
	if ca := numPtr(row["claimedAt"]); ca != nil && (now-*ca) < ClaimTTLS {
		return false
	}
	lastError, _ := row["lastError"].(string)
	if _, waiting := retryAfterRemaining(lastError, numPtr(row["retryAfterUntil"]), now); waiting {
		return false
	}
	return true
}

// failureBackoffS computes the failure backoff seconds (04§2.6). With no
// Retry-After it is 30·2^(n-1) capped at 600; Retry-After:0 floors at
// EDGE_BACKOFF_S (capped at 600); Retry-After:N>0 honors N (capped at 900) as a
// floor under the exponential curve.
func failureBackoffS(consecutiveFailures int, retryAfterS *float64) float64 {
	exp := consecutiveFailures - 1
	if exp < 0 {
		exp = 0
	}
	computed := math.Min(BackoffBaseS*math.Pow(2, float64(exp)), BackoffCapS)
	if retryAfterS == nil {
		return computed
	}
	if *retryAfterS == 0 {
		return math.Min(math.Max(computed, EdgeBackoffS), BackoffCapS)
	}
	return math.Max(math.Min(*retryAfterS, RetryAfterFloorCapS), computed)
}

// -- value helpers ---------------------------------------------------------

// valEqStr reports whether v is a string equal to s (mirrors Python's == which
// is False for a non-string, e.g. a JSON null).
func valEqStr(v any, s string) bool {
	str, ok := v.(string)
	return ok && str == s
}

// numPtr coerces an int/float JSON value to *float64, else nil (04§2 _num_or_none).
func numPtr(v any) *float64 {
	switch x := v.(type) {
	case float64:
		return &x
	case float32:
		f := float64(x)
		return &f
	case int:
		f := float64(x)
		return &f
	case int64:
		f := float64(x)
		return &f
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return &f
		}
	}
	return nil
}

// intOf coerces a numeric JSON value to int (truncating), else 0 (Python
// int(x or 0)).
func intOf(v any) int {
	if p := numPtr(v); p != nil {
		return int(*p)
	}
	return 0
}

// numEqualsInt reports whether a JSON number value equals n.
func numEqualsInt(v any, n int) bool {
	p := numPtr(v)
	return p != nil && *p == float64(n)
}

// ptrVal dereferences a *float64 to an any (nil pointer -> nil, so JSON emits
// null).
func ptrVal(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}
