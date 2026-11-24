# Ultra plan: the removed 5-hour window

Investigation of 2026-10-30, measured against HEAD `a875d47` plus the
uncommitted working tree of that date. No code has been changed.

## Update, 2026-10-31: the wire shape is observed, and it is shape A

Measured at about 16:45 PDT. The raw `GET /api/oauth/usage` response for
the active account, slot 13, now on the Ultra plan:

- `"five_hour": null`. The key is present and its value is null.
- `limits[]` contains only `weekly_all` (69%, `is_active: true`) and
  `weekly_scoped` (Fable 49%). The `session` entry is **gone**.
- `seven_day` is unchanged in form (`utilization` 69.0, `locked_reason`
  null). `pace` is still null. No new non-null top-level keys appeared.
- The profile is unchanged: `plan_display_name: "Ultra"`, with
  `rate_limit_tier` still `default_claude_max_20x`.

`cswap list --json` shows slots 13 and 14 both normalizing to 7d plus
Fable, with no `fiveHour` key. Slot 14's raw response was not fetched; its
normalized form is consistent with shape A.

Consequences for the rest of this document:

- **Shape A is the case the code already handles** (section 2). Decisions,
  ranking, polling and display are correct today with no change.
- **3.1 (shape C) and 3.2 (shape A′) are moot for this rollout.** 3.2 is
  still worth the renderer guard as cheap hardening. 3.5 (shape B) does not
  occur.
- **3.4 is now live.** Both reachable slots lack a 5-hour window, so the
  duplicate-account check (issue #117) no longer compares them at all.
- **3.6 is now user-visible.** The Next best header says
  `counting 5h, 7d` for a roster that has no 5h windows.
- The gate described in 4.2 is unnecessary. The API's own `"five_hour":
  null` already does the job. The absence of a `session` entry agrees with
  it and could back an explicit "no 5h limit" marker (4.3).

## 1. What changed upstream

On 2026-10-30 Anthropic renamed its subscription tiers. "Max 5x" is now
"Max" ($100/month) and "Max 20x" is now "Ultra" ($200/month). The rolling
5-hour usage window is removed for *verified* Ultra accounts, starting with
most existing subscribers. Newly subscribed Ultra accounts keep a temporary
5-hour window until they are verified. Weekly limits, including the
per-model weekly limits, are unchanged. Max and Pro keep the 5-hour window.

A cswap account list will therefore be mixed: some accounts with a 5-hour
window and some without. A single account can also move from one state to
the other.

Sources: press coverage of the announcement email, for example
<https://windowsreport.com/anthropic-renames-claude-max-5x-and-20x-plans-removes-ultras-5-hour-limit/>
and <https://aiweekly.co/alerts/anthropic-renames-max-20x-to-ultra-scraps-5-hour-cap-for-verified>.
Anthropic's own help pages were not checked.

### What was measured

The active account (slot 13) was measured at about 17:10 PDT:

- `GET /api/oauth/profile` returns `organization.plan_display_name: "Ultra"`
  and `plan_display_label: "Ultra plan"`. `rate_limit_tier` is still
  `default_claude_max_20x` and `organization_type` is still `claude_max`.
  `~/.claude.json` `oauthAccount` mirrors this: `planDisplayName: "Ultra"`,
  `organizationRateLimitTier: "default_claude_max_20x"`. The tier string
  therefore does not identify the plan, and the display name does not
  identify whether a 5-hour window exists.
- `GET /api/oauth/usage` still returns a live `five_hour` window
  (`utilization` 4.0, `resets_at` about 2 h 40 min ahead). This account
  apparently has not been verified yet.
- The usage response is much richer than what cswap reads. Besides
  `five_hour`, `seven_day` and `extra_usage`, it has a `limits[]` array whose
  entries carry `kind` (`session`, `weekly_all`, `weekly_scoped`), `group`,
  `percent`, `severity`, `resets_at`, `scope` and `is_active`. cswap reads
  only the `weekly_scoped` entries that name a model
  (`internal/oauth/normalize.go:110-142`).
- `is_active` is **not** an enforcement flag. On the measured account the
  live `session` entry has `is_active: false`, and only the binding
  `weekly_all` entry (59%) has `is_active: true`. `severity` was `normal` on
  every entry.

**What a verified, no-5h account receives on the wire has not been
observed.** The plausible shapes are:

- **A**: `"five_hour": null`, and no `limits[]` entry of kind `session`.
- **B**: a `five_hour` object with `utilization` 0 and `resets_at` null
  forever. This is byte-identical to today's idle 5-hour window: 12 of the
  17 cached `five_hour` entries in `~/.claude-swap-backup/cache/usage.json`
  look like this.
- **C**: `five_hour` keeps reporting live-looking utilization that is no
  longer enforced, possibly with the `session` entry removed from
  `limits[]`.
- **A′**: a `five_hour` object whose `utilization` is null. This is a
  variant of A.

## 2. Readiness

**Shape A already works.** Every decision reads usage through
`oauth.NewUsage`, `RelevantWindows` and `AccountHeadroom`
(`internal/oauth/windows.go:154-200`). A null `five_hour` fails `truthyMap`
(`internal/oauth/nums.go:51-54`), so no `five_hour` key is persisted.
`RelevantWindows` then omits `5h`, and headroom is `100 - max(7d, matched
scoped windows)`. Specifically:

- The autoswitch threshold, qualification and hysteresis, the all-exhausted
  wake, and soonest-reset renewal all work from the windows that are
  present. `RenewalTS` already skips `5h`. Wake scheduling never assumes a
  5-hour reset exists.
- In a mixed roster the engine prefers an Ultra account at 7d 40% over a
  Max account at 5h 10% / 7d 70%: headroom 60 against 30.
- The `best` and `next-available` strategies and the at-limit detection
  (`internal/reporting/atlimit.go:40-57`) are all correct.
- The poll policy (`internal/usage/pollpolicy.go:29-95`, a second copy of
  the window logic) skips the missing window. A 7d-only account at 100% is
  parked until the 7d reset, which is correct.
- The TUI omits the 5-hour row. The table keeps its columns aligned and
  shows a muted dash in the 5h cell. When no row has a 5h window, the 5h
  column disappears.
- `--json` omits `fiveHour`. `cswap list` omits the 5h line.
- When an account moves from having a 5h window to not having one, the old
  value does not linger. `usage.Store.Record` replaces `lastGood` wholesale
  on each successful fetch (`internal/usage/store.go:247`).

**Shape B is safe for decisions.** A 0% window can never raise
`max(pct)`, so it never changes headroom. The only effect is a permanent
"5h 0%" on every display, indistinguishable from an idle Max or Pro
account.

**Nothing depends on plan names.** No non-test code reads `20x`,
`claude_max`, `rate_limit_tier`, `subscriptionType` or `planDisplayName`,
so the rename cannot break a string match.

## 3. Problems, by severity

### Medium

**3.1 Shape C: an unenforced 5-hour window would still drive switching.**
`buildUsageResult` copies `five_hour` verbatim (`normalize.go:28-30`) and
discards every `limits[]` entry whose `scope` is null, including `session`
(`normalize.go:121-131`). If a verified Ultra account keeps reporting a
moving `five_hour` that is no longer enforced, every consumer trusts it:

- The account goes "at limit" at 5h 100%.
- `next-available` skips it.
- Autoswitch rotates away from an account that effectively has no 5-hour
  limit, then schedules recovery around a meaningless reset.
- The poll policy goes urgent (60 s) near the threshold, parks the account
  at the 5h reset, and caps every poll at that reset.

A sandbox probe confirmed the arithmetic: for 5h 100% and 7d 59%, headroom
is 0, against 41 under shapes A and B. This is a readiness gap, not a
current defect. The fix belongs in the normalizer, keyed to whatever signal
the real wire shape provides; see section 4.2. Do not key it on
`is_active`.

**3.2 Shape A′: a null `utilization` renders as "5h 0%".** `simpleWindow`
persists `{"pct": null}` uncoerced (spec 04§1.18, Amendment A1). The
decision projection drops this window (`pctFloat`, `windows.go:116-124`),
but three renderers that read the raw map coerce null to 0:

- `cswap list` prints `5h:   0%` (`internal/reporting/render.go:115`,
  `asFloat`).
- The TUI card draws a 5h bar at 0% (`internal/tui/widgets.go:133`,
  `asFloatOr(…, 0)`).
- `--json` emits `"fiveHour":{"pct":null}` (`internal/jsonout/jsonout.go:84`).

The displays then disagree with the decisions, which contradicts the
promise in the `pctFloat` comment (`windows.go:96-100`). Display only.

**3.3 Latent: a response that normalizes to nothing erases good data.** If
a response ever carried only `limits[]` with no `five_hour`, `seven_day` or
model-scoped entries (call it shape D), `buildUsageResult` returns nil. The
fetch records this as a *success* with `lastGood = nil`, wiping the
previous measurement without reporting an error. The active account then
counts as "usage unknown" in autoswitch. None of A, B or C triggers this,
but any schema drift would.

### Low

**3.4 Duplicate-account detection (issue #117) turns off for no-5h
accounts.** `lockstepUsageWarnings` requires both `five_hour` and
`seven_day`, each with a pct and a `resets_at`
(`internal/reporting/warnings.go:76-90`). Under shape A or B, two slots
holding the same verified Ultra account are never compared. This silently
loses a safety check.

**3.5 Shape B is indistinguishable from idle.** Under shape B, `cswap
list`, the TUI and `--json` all show a permanent `5h 0%`. Nothing
downstream of the normalizer can tell "window removed" from "window idle".

**3.6 Wording that assumes a 5h window:**

- The Next best header always says `counting 5h, 7d…`, because
  `countingNote` hardcodes the list (`internal/tui/autoview.go:572-583`).
- `switch` messages say `at 5h/7d limit` (`internal/switching/switch.go:201,
  225, 400`).
- `--help` (`internal/cli/help.go:89`) and the threshold setting's help
  (`internal/settings/settings.go:144`) say "5h/7d".
- The `RelevantWindows` doc comment says "always 5h and 7d"
  (`windows.go:149-150`), and its body contradicts it.
- `docs/reference.md:331, 1708, 2350` and `docs/DESIGN.md:1220` make the
  same claim.

**3.7 The raw-response DEBUG log is not ported.** Spec 04§1.18 says
`build_usage_result` logs the full raw response at DEBUG. The Go port does
not, which is exactly what would let cswap's own log capture the new wire
shape.

**3.8 No test covers an account without a 5h window.**

- The autoswitch fixtures (`internal/autoswitch/fakes_test.go:194-197`) and
  the switching fixtures (`internal/switching/helpers_test.go:172-186`)
  always emit `five_hour`.
- No oauth test feeds a raw `"five_hour": null`.
- `testdata/` has no raw usage responses at all.

Every "works" claim in section 2 is therefore true but unpinned.

**3.9 Housekeeping, unrelated to Ultra:** `tui.windowPct` (`data.go:61-71`)
has no non-test caller.

## 4. Change plan

### 4.1 Do now, whatever the wire shape turns out to be

1. **Port the DEBUG raw-response log (3.7).** This is the cheapest way to
   observe the real shape once an account flips.
2. **Guard the raw-map renderers (3.2).** In `render.go:110-121` and
   `widgets.go:130-135`, skip a window whose pct is not numeric, as
   `projectWindow` and the poll policy already do. This keeps A1 and the
   spec's "no coercion" rule intact.
3. **Lockstep fallback (3.4).** Build the key from the windows that are
   present: 7d always, plus 5h only when it is present and has a
   `resets_at`. Add a test for it; there is currently no test at all.
4. **Treat an empty normalization as a failure (3.3).** A 200 response
   that normalizes to nil should record an error (for example
   `empty-usage`) instead of overwriting `lastGood`.
5. **Fix the wording (3.6).** Build `countingNote` from the windows the
   roster actually reports. Have the `switch` labels name the window that
   actually binds, with or without `--model`. Correct the help text, the
   `RelevantWindows` comment, and the reference and DESIGN sentences.
6. **Add tests (3.8).**
   - In oauth, a raw response with `"five_hour": null`, and one with
     `"utilization": null`.
   - 7d-only fixtures in autoswitch, switching, reporting and tui,
     including a mixed roster and an all-Ultra roster.
   - A store test showing a 5h→no-5h transition replaces `lastGood`.
   - Keep the measured response as a golden fixture, with personal fields
     removed.

### 4.2 Do once the wire shape is observed

- **Shape A:** nothing more is required. Optionally add an explicit marker
  (see 4.3).
- **Shape B or C:** add exactly one gate in `oauth.buildUsageResult` that
  drops `five_hour`, keyed to the observed signal. The candidates are: no
  `limits[]` entry of kind `session` (apply this only when `limits[]` is
  present, so responses without it keep today's behaviour), a non-null
  `five_hour.locked_reason`, or a new field. Every consumer, including the
  duplicate window logic in `pollpolicy.go`, then sees shape A with no
  further change.
  - **Before relying on "no session entry", capture one raw response each
    from a Pro and a Max account** to confirm they always carry a
    `session` entry. Otherwise the gate could delete a real 5h window.
  - Record the deviation from 04§1.18 as a DESIGN amendment next to A1.
  - Ship it with a test that goes red without the gate: the shape-C
    fixture must change from headroom 0 to headroom 41.

### 4.3 Optional enhancements

- **Show the plan.** Read `oauthAccount.planDisplayName` from each slot's
  saved `.claude.json` at the point where `organizationName` is already
  read (`internal/reporting/info.go`), or take `plan_display_name` from the
  profile fetch. Show it as a tag on the account row and as a `plan` key
  in `--json`. Adding the key is additive to schema version 1. **Display
  only:** never gate any behaviour on the plan, because unverified Ultra
  accounts still have a 5h window and the tier string still says
  `max_20x`.
- **Explicit "no 5h limit".** Once a reliable signal exists, persist a
  marker so that `list`, the TUI and `--json` can say "no 5h limit"
  instead of silently omitting the row. A heuristic keyed on `pct == 0`
  would misclassify every idle Max or Pro account; do not use one.
- **Use `limits[]` as a fallback.** If `seven_day` ever disappears, fall
  back to the `weekly_all` entry; for 5h, fall back to `session`.

## 5. Decisions for the maintainer

1. **Gate on a heuristic now, or wait for an observed sample?** The
   recommendation is to wait. Shapes A and B are already safe for
   decisions, the rollout is happening now, and a wrong guess at the C
   gate could hide real 5h windows on Max and Pro.
2. **For 3.2, guard the renderers or drop null pct in the normalizer?**
   Guarding the renderers is recommended. It does not touch the persisted
   form, the spec, or the `--json` output. Dropping null pct in the
   normalizer changes `usage.json` and the JSON contract.
3. **Show the plan name?** Recommended as a display-only tag, if you want
   it at all.
4. **For a no-5h account, show "no 5h limit" or omit the row?** Recommend
   omitting it until a reliable signal exists, then an explicit marker.

## 6. Observing the real wire shape

Read-only. Check once an account's dashboard or claude.ai stops showing a
5-hour limit. The rollout began on 2026-10-30.

```sh
d=$(mktemp -d)
TOK=$(jq -r .claudeAiOauth.accessToken ~/.claude/.credentials.json)
curl -s -H "Authorization: Bearer $TOK" -H "anthropic-beta: oauth-2025-04-20" \
  https://api.anthropic.com/api/oauth/usage > "$d/usage.json"; unset TOK
jq '{five_hour, session: [.limits[]? | select(.kind=="session")]}' "$d/usage.json"
```

This reads the *active* account's token from the credentials file, so
switch to the account of interest first. Do not run `/usr/bin/security`
or the Go test suite from agents on this Mac: both open keychain dialogs.

Things to record:

- Whether `five_hour` is null, zeroed, or still live.
- Whether the `session` entry is present.
- `five_hour.locked_reason`.
- For comparison, the same query against one Pro or Max account.

Once item 1 of the plan in 4.1 lands, cswap's own DEBUG log will capture
this on every fetch.
