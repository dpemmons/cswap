# cswap — Idiomatic Go Architecture

A full-fidelity Go port of `claude-swap`, grounded in the behavioral specs in
`docs/port-spec/01–10` (10-audit.md corrections override the rest).

- Module: `git.dpemmons.com/dpemmons/cswap` · Go 1.25 · single binary `cswap`
  (also installed as `claude-swap`).
- No cgo. macOS Keychain via the `security` subprocess exactly as Python.
- TUI: bubbletea v1.3 + lipgloss v1.1 + bubbles v1.0. HTTP: stdlib `net/http`.
  Extra deps limited to `golang.org/x/sys` (flock/`LockFileEx`, Windows PID
  probe, console VT) and `golang.org/x/text/unicode/norm` (NFC for
  `slugify_email` / keychain service hashing). No other third-party deps.
- Out of scope: the rumps macOS menu bar (`menubar.py`, spec 09 §10). The
  update-check/upgrade subsystem is redesigned for Go (§6, §7 below).

The 4,840-line `switcher.py` is **decomposed**, not transliterated. The
"switcher" becomes a thin façade (`core.Switcher`) over a shared substrate
(`store`) and three behavior packages (`lifecycle`, `switching`, `reporting`)
that operate on it as free functions. Seams are interfaces: credential store,
keychain client, OAuth/usage client, clock/sleeper, and consumer-defined
façade interfaces for the auto engine and TUI.

---

## 1. Package dependency graph (`internal/...`)

No import cycles. Arrows point "depends on". Layers are strictly downward.

```
cmd/cswap ─────────────────────────────────────────────► internal/cli

                                       ┌──────────────► internal/tui
internal/cli ──────────────────────────┼──────────────► internal/autoswitch
   │  (front controller, dispatch,     ├──────────────► internal/transfer
   │   config cmd, exit codes)         ├──────────────► internal/session
   │                                   ├──────────────► internal/update
   │                                   └──────────────► internal/core
   │                                                        │
   ▼                                                        ▼
internal/core  (Switcher façade) ──► lifecycle ─┐   switching ─┐   reporting ─┐
   │                                             │              │              │
   └───────────────► internal/migrations         └──────┬───────┴──────┬───────┘
                                                         ▼              ▼
                                                   internal/store  (substrate)
   ┌───────────────────────────────────────────────────┼───────────────────────┐
   ▼                 ▼            ▼            ▼          ▼           ▼           ▼
credstore        usage        oauth      sessprofile  procdetect  mappings   filelock
   │  ┌──────────────┘            │          │            │          │           │
   ▼  ▼                          ┌┘          │            │          │           │
 ccfile   cclock                 │           │            │          │           │
   │        │                    │           │            │          │           │
   ▼        ▼                    ▼           ▼            ▼          ▼           ▼
 keychain  ── paths ── atomicfile ── platform ── clock ── cerr ── logging ── printer ── jsonout
                                  (leaves — no internal deps beyond each other)
```

Settings sits beside `usage` (depends `paths`, `atomicfile`, `cerr`,
`logging`); `cache` (TTL JSON) is a small file inside `usage`. `ratelimit`
(A31) sits beside them too: it depends on `oauth`, `usage` and `settings`, and
`reporting` and `autoswitch` import it.

### What each package owns

| Package | Owns (spec §) |
|---|---|
| `platform` | `Platform` enum + `Detect()` via `runtime.GOOS`+`WSL_DISTRO_NAME`; `IsWindows()` chmod gate; container detection (env `CONTAINER`/`container`, `/.dockerenv`, cgroup `docker\|lxc\|containerd\|kubepods`, mountinfo `docker\|overlay`). (03§1, 08§15, 10 Gap3) |
| `clock` | `Clock` (wall `Now`), `Sleeper`, `Timer`; `System` + `Fake` impls. Two clocks: wall for persisted state/staleness, monotonic (via `time.Since`) for acquire timeouts/cooldown. (03§9.2, 05§22.5) |
| `cerr` | Typed error set mirroring the Python hierarchy; `Kind` string == Python class name for the JSON `error.type`; `TypeName`, `IsClaudeSwitchError`, constructors. (08§11) |
| `atomicfile` | The single unified atomic-write helper (temp-in-dir → chmod → rename), `WriteJSON`/`WriteJSONValidated` (round-trip re-parse for `sequence.json`), `Write`; parent mkdir + 0700/0600 gated on non-Windows. (01§2.3, 07§9) |
| `logging` | Named `"claude-swap"` logger; **lazy** dir creation on first write; rotating 1 MB × 3. (08§12) |
| `printer` | ANSI styles, color detection precedence (`NO_COLOR`/`FORCE_COLOR`/TTY/Windows-VT/`TERM=dumb`) with first-call caching; `force_color` ctx; Windows console UTF-8 + VT; entrypoint/IDE labels, `abbreviate_path`, `format_age`. (02§11, 08§10) |
| `jsonout` | schema-v1 envelope builders: `account_row`, `usage_to_json`, `error_envelope`, freshness fields, `usageStatus` mapping. camelCase, optional-key omission. (02§10, 08§9) |
| `paths` | All path resolution: backup root (XDG/legacy), Claude config home/global/default-global/credentials, legacy backup dir + `MigrateLegacyBackupDir` protocol. (03§2) |
| `keychain` | `/usr/bin/security` wrapper (get/set/delete/item_exists), exact argv, hex `-X`, single-`\n` strip, rc 44, 5s timeout; `KeychainClient` interface + real + in-memory fake; `IsUnusable(err)` = `KEYCHAIN_ERRORS`. (03§4) |
| `ccfile` | Claude Code file I/O: read `~/.claude.json` as `map[string]any`, key-scoped atomic RMW preserving unknown keys, `oauthAccount` splice, raw `.credentials.json` read/write. (03§3, 03§5.5) |
| `cclock` | proper-lockfile interop: directory `mkdir` mutex, 10s staleness (wall mtime), 3s touch goroutine, 9s acquire (monotonic), `[0.25,0.50)` jitter; `ClaudeCodeLockTimeout`. (03§6) |
| `filelock` | cswap's own advisory lock (`flock`/`LockFileEx`, 0.1s poll, 10s default), non-reentrant. `LockError`. (03§7) |
| `credstore` | `Store` interface + `FileKeychainStore`: active OAuth/managed-key read/write, backup `.enc`/Keychain routing, usability cache (None/T/F + 60s monotonic cooldown + sticky pin), `.prev`, unclaimed stash, `looks_like_api_key`, `approved_form`. (03§5, 01§3) |
| `oauth` | Network client (`Client` interface + HTTP impl + fake): refresh/profile/usage, normalization (`build_usage_result`), classification tokens, `relevant_windows`, `account_headroom`, fingerprint, reset formatting. Owns the normalized `Usage` type. (04§1) |
| `usage` | `UsageStore` (schema v2, identity-guarded, lock protocol), `UsageEntry`/`FetchRecord`, poll policy (`plan_after_fetch`, backoff, due-candidate), TTL `cache`. (04§2–4) |
| `ratelimit` | The rate-limit projection the auto-switch engine decides on and `list`/`status`/the TUI show on the active account's rate-limited row (`Projection`, `BurnOpts`). (A26, A28, A31) |
| `settings` | `settings.json` store, `SETTING_SPECS`, `AutoSwitchSettings` (frozen value), clamp, `config set/get/unset`, `merged_with_cli`, `parse_model_names`. (08§8, 05§2) |
| `sessprofile` | Session-profile leaf: dir naming (`slugify_email`, `session_dir_for`), NFC keychain service hashing, invalidation/stale-marker/delete. (06§1.5, breaks store↔session cycle) |
| `procdetect` | Read Claude Code `sessions/*.json` + `ide/*.lock`, `is_pid_alive` (POSIX `kill 0`, Windows `OpenProcess`). (06§4) |
| `mappings` | `MappingStore`: `mappings.json`, `normalize_path`, nearest-ancestor `resolve`, prune. (06§5) |
| `store` | The substrate: `sequence.json` model + read/write, path wiring, credential proxies (+`_post_backup_write`), identity resolution, org-field backfill, live-session guards, `FileLock` handle, `UsageStore` handle, migrations-at-construct. (01, 03 wiring) |
| `lifecycle` | Free funcs over `*store.Store`: add/add-token/remove/move/swap/alias/disable/enable/purge. (01§5–11) |
| `switching` | switch/switch-to/best/next-available, `performSwitch`, `classifyOutgoing`, replan, self-switch provenance. (02§4–9) |
| `reporting` | list/status renderers + JSON payloads, `collectUsageEntries` (paced, identity-guarded), snapshots, duplicate/lockstep warnings. (02§10–13) |
| `core` | `Switcher` façade: composes `store` + `lifecycle`/`switching`/`reporting`; satisfies the façade interfaces `autoswitch`/`tui`/`session`/`transfer` consume. |
| `session` | `SessionManager`: run/exec-default, bootstrap/reuse, `_sync_sharing`, MCP mirror, share-history. (06§1–3) |
| `transfer` | `.cswap` export/import (reads Python files). (07§1–4) |
| `migrations` | Registry migrations (windows keyring, macos keyring) + `.migrations.json` state; org backfill is in `store`. (07§5–6) |
| `autoswitch` | `AutoSwitchEngine`, events, tick, `run_loop`, quarantine, cooldown, freshen. (05) |
| `update` | Go-redesigned update check + upgrade guidance (§6). |
| `cli` | Two-layer front controller, verb→flag translation, dispatch, cross-flag validation, exit codes, config command. (08§1–7) |
| `tui` | bubbletea app/screens/widgets/modals/theme + `SnapshotSource`. (09§1–9) |

---

## 2. Per-package plan (files, responsibilities, key signatures)

Signatures are sketch-level. All fallible ops return `error` (a `cerr` value at
the domain boundary). "spec" tags the governing section(s).

### 2.1 `platform` — 03§1, 08§15, 10 Gap 3
`platform.go`
```go
type Platform int
const ( MacOS Platform = iota; Linux; WSL; Windows; Unknown )
func Detect() Platform                 // runtime.GOOS + WSL_DISTRO_NAME (non-empty ⇒ WSL)
func (p Platform) String() string      // "macos"/"linux"/"wsl"/"windows"/"unknown" (export tag)
func IsWindows() bool                   // chmod-gate helper
func RunningInContainer() bool          // env + /.dockerenv + cgroup + mountinfo (distinct substr sets)
```
Never calls `platform.system()`-equivalent (no WMI risk in Go; noted for parity).

### 2.2 `clock` — 03§9.2, 04§7.3, 05§22.5
```go
type Clock interface { Now() time.Time }                 // wall clock
type Sleeper interface { Sleep(time.Duration); After(time.Duration) <-chan time.Time }
func Seconds(c Clock) float64                             // Now().UnixNano()/1e9 (usage store / autoswitch clock() seam)
type System struct{}                                     // real
type Fake struct{ t time.Time }                          // tests; advanceable
```
Monotonic elapsed uses `time.Since(start)` (Go embeds the monotonic reading).

### 2.3 `cerr` — 08§11, 02§18
```go
type Error struct { Kind Kind; Msg string; wrapped error }
type Kind string   // "ConfigError","SwitchError","CredentialReadError",... == Python class names
func (e *Error) Error() string; func (e *Error) Unwrap() error
func Config(format string, a ...any) *Error            // + Switch, Session, Validation, AccountNotFound,
                                                       //   CredentialRead, CredentialWrite, Credential, Lock,
                                                       //   ClaudeCodeLockTimeout, Transfer, Migration, MigrationIncomplete
func IsClaudeSwitchError(err error) bool               // any *Error
func TypeName(err error) string                        // Kind string for JSON error.type; "" if not a *Error
```
`ClaudeCodeLockTimeout` and `LockError` are distinct Kinds; `TypeName` round-trips
the external script contract.

### 2.4 `atomicfile` — 01§2.3, 03§9.3, 07§9
```go
type Opts struct { FileMode, DirMode os.FileMode }      // default 0600/0700; skipped on Windows
func Write(path string, data []byte, o Opts) error      // CreateTemp(dir) → chmod → Rename; unlink temp on err
func WriteJSON(path string, v any, o Opts) error        // MarshalIndent(v,"","  ")
func WriteJSONValidated(path string, v any, o Opts) error // re-parse temp before Rename → cerr.Config("Generated invalid JSON")
```
Unifies `_write_json`, `atomic_write_json`, `_atomic_b64_write`, `_atomic_write_file`,
`_mark_applied` (07§9). `WriteJSONValidated` used for `sequence.json`.

### 2.5 `keychain` — 03§4, 03§9
```go
type KeychainClient interface {
    Get(service, account string) (string, bool, error)  // value, found(rc0), err; rc44 ⇒ (_,false,nil)
    Set(service, account, password string) error
    Delete(service, account string) error               // rc0|44 ⇒ nil
    Exists(service, account string) bool                // never errors; rc0 ⇒ true
}
func AccountName() string                               // $USER → os/user → "claude-code-user"
func IsUnusable(err error) bool                         // KeychainError | ctx-deadline | missing-binary (KEYCHAIN_ERRORS)
type Security struct{ Path string; Timeout time.Duration } // real: exec /usr/bin/security
type Fake struct{ m map[[2]string]string }              // conftest block_real_keychain parity
```
`Set` hex-encodes via `-X`, stdin `-i` under 4032-byte limit else argv fallback;
`Get` uses `find-generic-password -a … -w -s …`, `strings.TrimSuffix(out,"\n")`
(not TrimSpace). 5s `exec.CommandContext` timeout → `IsUnusable`-classified.

### 2.6 `ccfile` — 03§3, 03§5.5
```go
func ReadGlobalConfig() (map[string]any, error)         // nil if absent; json→map preserving unknown keys
func UpdateGlobalConfig(mutate func(map[string]any)) error // key-scoped atomic RMW, preserves unknown keys
func ReadCredentialsFile() (string, bool, error)        // raw text, exists
func WriteCredentialsFile(raw string) error             // raw verbatim, atomic, 0600
func SpliceOAuthAccount(configText string, oauth map[string]any) (string, error) // preserve local keys
func ReadOAuthIdentity() (email, orgUUID string, ok bool) // ~/.claude.json oauthAccount
```

### 2.7 `cclock` — 03§6
```go
const ( StalenessS = 10*time.Second; TouchIntervalS = 3*time.Second; DefaultTimeoutS = 9*time.Second )
type Handle struct{ /* dir, stop chan, done chan */ }
func Acquire(lockDir string, timeout time.Duration, clk clock.Clock) (*Handle, error) // ClaudeCodeLockTimeout
func (h *Handle) Release()                               // stop toucher (join ≤1s) then rmdir; tolerate stolen
func CredentialsLockDir() string; func ConfigLockDir() string
```
`Acquire` spawns the touch goroutine (`time.Ticker(3s)`, `stop chan`, stops on first
`Chtimes` error). Staleness = `time.Now().Sub(fi.ModTime()) > 10s`; acquire timeout
monotonic. Jitter `0.25 + rand*0.25`.

### 2.8 `filelock` — 03§7
```go
type FileLock struct{ path string; timeout time.Duration; clk clock.Clock }
func New(path string, timeout time.Duration) *FileLock   // default 10s
func (l *FileLock) Acquire(timeout time.Duration) (bool, error) // false on timeout (no raise)
func (l *FileLock) Release() error                       // safe twice
func (l *FileLock) With(fn func() error) error           // ctx-manager form → cerr.Lock on false
```
POSIX `unix.Flock(fd, LOCK_EX|LOCK_NB)` 0.1s poll; Windows `LockFileEx` 1 byte.
**Non-reentrant** — documented; callers never nest.

Three measured facts (Linux; Windows status is A20 Known limitation (vii))
govern every caller built on `FileLock`, and are load-bearing for A20's RULE 4:

- **F1 — two handles, one process, same file, serialize like two processes.**
  Two independent `*FileLock` objects opened on the same path from within a
  single process contend at the OS `flock` level exactly as two separate
  processes would; there is no in-process fast path between them.
- **F2 — release on handle close or process death.** The OS-level lock
  (`flock` / `LockFileEx`) releases automatically when the holding file
  descriptor closes or its process exits; no explicit `Release` call is
  required, and a crashed cswap leaves no stuck lock.
- **F3 — an in-process waiter on the SAME `*FileLock` object ignores its own
  timeout.** `Acquire` takes the `hold` mutex unconditionally before it enters
  its timeout loop, so a goroutine sharing one `*FileLock` with the current
  holder blocks on `hold` until that holder releases, regardless of the
  timeout the waiter asked for — measured: a waiter requesting a 500ms
  timeout blocked 3.001s, bounded only by the holder's own hold time. See A20
  Known limitation (ii).

### 2.9 `credstore` — 03§5, 01§3
`store.go` (interface), `filekeychain.go`, `active.go`, `backup.go`, `unclaimed.go`, `classify.go`
```go
type Store interface {
    ReadActive() (value string, keychainUnavailable bool, err error) // "" none, nil-string-as-"" per contract
    WriteActive(creds string) error                       // single-axis; OAuth clears managed & vice-versa
    ReadBackup(num, email string) (string, error)         // .enc-wins; "" missing
    WriteBackup(num, email, creds string) error           // retain .prev; routing; reconcile .enc
    DeleteBackup(num, email string) error                 // best-effort sweep incl account-None
    DeleteBackupStrict(num, email string) error           // fail-closed; cerr.Credential "aborting before commit"
    ReadPrev(num, email string) (string, error); DeletePrev(num, email string) error
    KCReadBackup(num, email string) (string, error)       // security-service-only (migrations)
    KCWriteBackup(num, email, creds string) error
    WriteUnclaimed(creds string, ctx map[string]any) (id string, err error)
    ListUnclaimed() (map[string]map[string]any, error)
    LastActiveBackend() string                            // "keychain"|"file"|"" (switch follow-up)
}
func LooksLikeAPIKey(s string) bool; func ApprovedForm(k string) string
func New(cfg Config, kc keychain.KeychainClient, clk clock.Clock, log *logging.Logger) *FileKeychainStore
```
`Config{ Platform, CredentialsDir }`. Usability cache (`*bool`/nil, monotonic
`disabledUntil`, `pinFileMode`) guarded by a mutex if shared. macOS-only Keychain
branch gated on `cfg.Platform==MacOS`.

### 2.10 `oauth` — 04§1
`client.go` (interface+HTTP+fake), `normalize.go`, `windows.go`, `classify.go`, `format.go`, `fingerprint.go`
```go
type Client interface {
    Refresh(ctx context.Context, creds string) RefreshOutcome            // 10s
    Profile(ctx context.Context, accessToken string) *Identity           // 5s; 401 fail-open
    Usage(ctx context.Context, accessToken string) (raw map[string]any, err error) // 5s
}
type RefreshOutcome struct { Credentials string; Error string; TokenAccount *Identity } // "invalid_grant"/"no_refresh_token"/"transient"
type Usage struct { FiveHour, SevenDay *Window; Spend *Spend; Scoped []ScopedWindow }    // normalized; float64 pcts
func BuildUsageResult(raw map[string]any) *Usage
func RelevantWindows(u *Usage, models []string) []Window                 // (label,pct,resetsAt); spend excluded
func AccountHeadroom(u *Usage, models []string) *float64                 // nil = unknown
func CredentialFingerprint(creds string) *string                        // sha256: / sha256-full:
func FormatReset(resetsAt string, now time.Time) (countdown, clock string, ok bool)
func FreshResetStrings(w *Window, now time.Time) (countdown, clock string, ok bool)
func TryFetchUsageForAccount(ctx, c Client, num, email, creds string, isActive bool, persist PersistFn) UsageOutcome
```
Error tokens (`"http-429"`, `"timeout"`, `"network"`, `"bad-response"`,
`"invalid_grant"`, …) are exact literals (04§7.5). `Retry-After` parse: seconds
only, negatives→0, HTTP-date→nil. HTTPError-before-URLError-before-Timeout ordering
via `errors.As` + status inspection. Refresh permanent iff status∈{400,401,403} AND
body contains `invalid_grant`/`invalid_client` (case-sensitive substring).

### 2.11 `usage` — 04§2–4
`store.go`, `entry.go`, `pollpolicy.go`, `cache.go`, `consts.go`
```go
const SchemaVersion = 2
type Identity struct{ Email, OrgUUID string }
type FetchRecord struct { Usage *oauth.Usage; Error, Sentinel string; RetryAfterS *float64 }
type UsageEntry struct { /* Sentinel, LastGood, FetchedAt, AgeS, ... TrustExtended */ }
func (e UsageEntry) DecisionValue() any                  // *oauth.Usage | string sentinel | nil
type Store struct{ path, lockPath string; clk clock.Clock }
func NewStore(cacheDir string, clk clock.Clock) *Store
func (s *Store) Entries(ids map[string]Identity) map[string]UsageEntry     // lock-free read
func (s *Store) Reserve(nums []string, ids map[string]Identity, respectPlans bool) []string
func (s *Store) Record(outcomes map[string]FetchRecord, ids map[string]Identity)
func (s *Store) Claim(...); func (s *Store) SetPollPlan(...); func (s *Store) ClearDeadToken(...)
func DueCandidate(cands []string, entries map[string]UsageEntry, now float64) string
func PlanAfterFetch(in PlanInput) (nextPollAt, intervalS float64)          // rng injectable
```
Legacy/foreign file (missing/corrupt/`schemaVersion!=2`) → empty (reads Python
version-less cache as empty; **reading a v2 Python cache works**). Identity guard
`_matches`. Lock protocol (a) lock-read-reserve (b) fetch unlocked (c) lock-merge-write.

### 2.12 `settings` — 08§8, 05§2
```go
type AutoSwitchSettings struct { /* Threshold, IntervalSeconds, CooldownSeconds, HysteresisPct, Strategy, IncludeAPIKeyAccounts, UnhealthyTicks, Model *string */ }
var SettingSpecs []Spec                                  // single source of truth; dotted key ↔ field
func Load(root string) AutoSwitchSettings                // forgiving clamp
func SetSetting(root, dotted, raw string) (any, error)   // strict; cerr.Config
func UnsetSetting(root, dotted string) (bool, error); func EffectiveSettings(root string) []Effective
func MergedWithCLI(s AutoSwitchSettings, o CLIOverrides) AutoSwitchSettings   // identity when no override
func ParseModelNames(v *string) []string                 // case-insensitive dedupe, first-spelling-wins
```

### 2.13 `store` — 01, 03 wiring
`store.go` (construct + fields), `sequence.go` (read/write/model), `identity.go`
(resolve, org backfill), `credproxy.go` (`_post_backup_write`), `guards.go`
(live-session), `dirs.go`.
```go
type Store struct {
    Home, BackupDir, SequenceFile, ConfigsDir, CredentialsDir, LockFile string
    Platform platform.Platform
    Creds credstore.Store; Usage *usage.Store; Lock *filelock.FileLock
    OAuth oauth.Client; Log *logging.Logger; Clk clock.Clock
}
func New(opts Options) (*Store, error)                   // reproduces __init__ order: home/platform → backup root
                                                         // → MigrateLegacyBackupDir (fallible) → derive paths →
                                                         // logging (lazy) → UsageStore → credstore → migrations.Run
type SequenceData struct { ActiveAccountNumber *int; LastUpdated string; Sequence []int; Accounts map[string]json.RawMessage }
func (s *Store) ReadSequence() (*SequenceData, error); func (s *Store) WriteSequence(*SequenceData) error
func (s *Store) SequenceMigrated() (*SequenceData, error)          // org backfill on read
func (s *Store) ResolveAccount(id string) (num, email, org string, err error)
func (s *Store) FindAccountSlot(d *SequenceData, email, org string) string
func (s *Store) WriteAccountCredentials(num, email, creds string) error   // credstore + _post_backup_write once
func (s *Store) EnsureNoLiveSession(num, email, action string) error      // procdetect via sessprofile
```
Account records kept as `map[string]any`/`json.RawMessage` so `alias`/`kind`/
`disabled` **absence** survives (never zero-filled). `sequence` ints, `accounts`
keys strings, `activeAccountNumber` int|null. Timestamp `2006-01-02T15:04:05Z` UTC.

### 2.14 `lifecycle` — 01§5–11
`add.go`, `addtoken.go`, `remove.go`, `moveswap.go`, `alias.go`, `disable.go`, `purge.go`
```go
func AddAccount(s *store.Store, slot *int, assumeYes bool, alias *string) error
func AddAccountFromToken(s *store.Store, token string, email, slotArg *string, assumeYes bool) error
func RemoveAccount(s *store.Store, id string, assumeYes bool) error
func MoveAccount(s *store.Store, account, target string) (srcNum, tgtNum string, swapped bool, err error)
func SwapAccounts(s *store.Store, a, b string) (numA, numB string, err error)
func SetAlias(s *store.Store, id, alias string) (num, normalized string, err error)
func UnsetAlias(s *store.Store, id string) (num string, err error); func ListAliases(...) 
func SetAccountDisabled(s *store.Store, id string, disabled bool) error
func Purge(s *store.Store) error
```
Interactive prompts (`Prompter` seam injected via `store.Options`) so TUI/tests
supply `assume_yes`/EOF behavior. Move/swap run the whole resolve-validate-mutate
span under one `FileLock` acquisition; best-effort vs fail-closed preserved per call
site (01§14, 02§18) — strict clears return errors that abort the commit; post-commit
cleanup logs and continues.

### 2.15 `switching` — 02§4–9
`switch.go`, `switchto.go`, `strategies.go`, `perform.go`, `classify.go`, `provenance.go`, `replan.go`
```go
func Switch(s *store.Store, strategy *string, jsonOut bool, models []string, modelSrc *string) (any, error)
func SwitchTo(s *store.Store, id string, jsonOut, force bool) (any, error)
func performSwitch(s *store.Store, target string, emit, forceActivate bool, prov *Provenance) (SwitchOp, error)
func classifyOutgoing(...) (kind string, foreignSlot string)     // 02§9 identity oracle
```
Triple lock `FileLock → cclock.Credentials → cclock.Config` in that order (03§7.4);
network refresh runs **outside** the FileLock (non-reentrant), persist callback
re-locks. `SwitchTransaction` rollback (reverse-order restore).

### 2.16 `reporting` — 02§10–13
`list.go`, `status.go`, `collect.go`, `snapshot.go`, `warnings.go`, `render.go`
```go
func ListAccounts(s *store.Store, showTokenStatus, jsonOut bool, fetch map[string]bool) (any, error)
func Status(s *store.Store, jsonOut bool) (any, error)
func CollectUsageEntries(s *store.Store, infos []AccountInfo, fetch map[string]bool) map[string]usage.UsageEntry
func AccountsSnapshot(s *store.Store, fetch map[string]bool) *AccountsSnapshot   // TUI/menubar consumer
func UsageByAccount(s *store.Store) map[string]any                                // strategies (DecisionValue)
```
`CollectUsageEntries` implements the static-sentinel → quarantine → reserve →
staggered fetch → record → replan pipeline (02§13), sentinels never persisted.
Fetch stagger `idx*250ms` via bounded goroutines (§4).

### 2.17 `core` — façade
```go
type Switcher struct{ *store.Store }
func New(opts store.Options) (*Switcher, error)
// thin delegations, e.g.:
func (sw *Switcher) AddAccount(slot *int, yes bool, alias *string) error { return lifecycle.AddAccount(sw.Store, slot, yes, alias) }
func (sw *Switcher) SwitchTo(id string, j, f bool) (any, error)          { return switching.SwitchTo(sw.Store, id, j, f) }
func (sw *Switcher) AccountsSnapshot(fetch map[string]bool) *reporting.AccountsSnapshot { ... }
// ...plus the methods the façade interfaces (§2.18/§2.20) require.
```

### 2.18 `autoswitch` — 05
`engine.go`, `tick.go`, `events.go`, `state.go`, `collect.go`, `select.go`, `freshen.go`, `loop.go`
```go
// Consumer-defined façade interface (idiomatic Go — defined HERE, implemented by *core.Switcher):
type Switcher interface {
    CurrentAccountNumber() *string; HasLiveLogin() bool; AccountEmail(num string) string
    SwitchableAccountNumbers() []string; AccountKindFor(num string) string
    AccountIdentity(num string) map[string]string; ReadAccountCredentials(num, email string) string
    PersistBackupCredentials(num, email, creds string) error; BackfillAccountUUID(num, uuid string)
    UsageEntriesByAccount(fetch map[string]bool) map[string]usage.UsageEntry
    SwitchTo(num string, jsonOut bool) (map[string]any, error)
    LiveSessionPidsFor(num, email string) []int
    SetPollPolicyInputs(threshold float64, models []string); ClearPollPolicyInputs()
    BackupDir() string
}
type Engine struct{ /* sw, settings atomic.Pointer, clk, onEvent, dryRun, stopCh, wakeCh, state file */ }
func NewEngine(sw Switcher, s settings.AutoSwitchSettings, onEvent func(Event), dryRun bool) *Engine
func (e *Engine) Tick() TickOutcome; func (e *Engine) RunLoop() int
func (e *Engine) Stop(); func (e *Engine) Wake(); func (e *Engine) ApplyThreshold(v float64)
type TickOutcome int   // SWITCHED=0 ERROR=1 NO_ACTION=2 BLOCKED=3 (value == --once exit code)
```
State file `autoswitch_state.json` under its own `.autoswitch_state.lock`
(`filelock`), `_mutate_state` never nested under another lock. `Tick()` never panics
out (recover→ErrorEvent, transient).

### 2.19 `session` — 06§1–3
`manager.go`, `bootstrap.go`, `sharing.go`, `mcp.go`, `history.go`, `exec_posix.go`, `exec_windows.go`
```go
type Manager struct{ sw *core.Switcher }
func (m *Manager) Run(id string, tail []string, share, shareHistory bool) error   // execs; never returns (POSIX)
func (m *Manager) ExecDefault(tail []string) error
func (m *Manager) SetupSession(id string, share, shareHistory bool) (dir, num, email string, err error)
```
`sessprofile` leaf holds dir naming/invalidation (used by both `store` and here,
breaking the cycle). MCP mirror + share manifest + history merge as spec §2–3. `_exec`
POSIX = `syscall.Exec` (replaces image; `FileLock` already released); Windows =
spawn+wait, Ctrl+C→130.

### 2.20 `tui` — 09
`app.go`, `dashboard.go`, `switchscreen.go`, `watchscreen.go`, `autoview.go`,
`widgets.go`, `snapshot.go`, `modals.go`, `theme.go`
```go
type Facade interface {   // consumer-defined; *core.Switcher satisfies it
    AccountsSnapshot(fetch map[string]bool) *reporting.AccountsSnapshot
    SwitchTo(id string, jsonOut bool) (map[string]any, error); Switch(...) (map[string]any, error)
    SetAccountDisabled(id string, disabled bool) error; RemoveAccount(id string, yes bool) error
    AddAccount(...) error; AddAccountFromToken(...) error; BackupDir() string
    SetPollPolicyInputs(float64, []string); ClearPollPolicyInputs()
}
func Run(f Facade, start string) int
```
bubbletea model holds single-flight bools; workers are `tea.Cmd`s returning typed
msgs; 3s poll via `tea.Tick`; engine hosted as a long-lived goroutine draining onto
a channel re-armed by a `tea.Cmd`. **Deliberate departure**: mutating ops return
structured results (no stdout capture) — see §6.

### 2.21 `cli` — 08§1–7
`main.go` (front controller), `translate.go`, `parse.go`, `dispatch.go`,
`config.go`, `run.go`, `map.go`, `alias.go`, `swapmove.go`, `auto.go`, `exit.go`
```go
func Main() int
```
Hand-rolled front controller mirroring Python `main()`: pre-dispatch first token
(`run/auto/config/map/unmap/alias/swap/move`) → bare-TTU gate → verb→flag translate
→ main flag parser → cross-flag validation (exit 2) → dispatch → single
`json.MarshalIndent` of the one payload → passive update notice. `--upgrade` runs
before constructing the switcher. Root guard (POSIX geteuid==0 & not container).

---

## 3. Cross-cutting conventions

### 3.1 Error taxonomy → exit-code mapping (mirrors the Python table, 08§11)

`cerr.Kind` strings are the external contract (JSON `error.type`):

| Go `cerr` Kind | Python class | Typical exit |
|---|---|---|
| `ConfigError`, `SwitchError`, `SessionError`, `ValidationError`, `AccountNotFoundError`, `CredentialError`, `CredentialReadError`, `CredentialWriteError`, `LockError`, `ClaudeCodeLockTimeout`, `TransferError`, `MigrationError`, `MigrationIncomplete` | same names | **1** (handled `ClaudeSwitchError`) |

Exit codes (single source in `cli/exit.go`):

| exit | when |
|---|---|
| 0 | success; `--version`/`--help`; TUI/config/run normal return; `auto --once` SWITCHED; upgrade success |
| 1 | any `cerr.IsClaudeSwitchError` (init or dispatch); root guard; `--menubar`; upgrade failure; `auto --once` ERROR |
| 2 | flag parse / cross-flag validation / "no command given" / unknown subcommand-action / mutually-exclusive |
| 3 | `auto --once` BLOCKED |
| 130 | SIGINT (Ctrl-C) — cancelled note, then exit |

`cli` maps: `cerr.IsClaudeSwitchError(err)` → JSON envelope on **stdout** (json mode)
or `printer.Error("Error: "+msg)` on **stderr** → exit 1. `auto --once` uses
`os.Exit(int(engine.Tick()))`.

### 3.2 JSON output envelope discipline (stdout/stderr split, 08§9, 02§17)

- Commands **return** `(payload any, err error)`; they never print JSON. `cli`
  performs exactly one `json.MarshalIndent(payload,"","  ")` to **stdout** after a
  clean dispatch — so stdout carries exactly one JSON document in `--json` mode.
- Handled errors in JSON mode → `jsonout.ErrorEnvelope` on **stdout**, exit 1,
  nothing on stderr.
- `auto` emits **compact** JSONL (`json.Marshal` + `\n`, flushed) per event; its
  error envelope is also compact.
- Human errors → stderr (red). Warnings → stdout (yellow). Passive update notice →
  stderr (muted). Skip-slot export warnings → stderr. Ctrl-C note → stderr if json
  else stdout.
- Optional keys (`alias`, `disabled`, `kind`, freshness fields, `resetsAt`,
  `countdown`/`clock`) are **omitted when unset** (pointers / `omitempty` /
  build-the-map), never zero-valued (load-bearing, 02§18, 08§15).

### 3.3 Atomic-write helper — see `atomicfile` (§2.4)
One helper, temp-in-same-dir → chmod (skip Windows) → rename. `WriteJSONValidated`
adds the re-parse guard for `sequence.json`. Cleanup temp on any error.

### 3.4 Platform detection incl. WSL — see `platform` (§2.1)
`runtime.GOOS` + `WSL_DISTRO_NAME` (non-empty ⇒ WSL). No `/proc/version` sniff.
Container detection uses the two **distinct** substring sets for cgroup vs mountinfo
(10 Gap 3). `platform.IsWindows()` gates every chmod.

### 3.5 Path resolution — see `paths` (§2.7)
One `GetBackupRoot()` used everywhere (XDG on Linux/WSL with absolute-and-`~`-expanded
guard; legacy `~/.claude-swap-backup` on macOS/Windows/unknown). The `.claude.json`
home-root asymmetry and legacy `.config.json` precedence are external Claude Code
contracts (03§2.3).

### 3.6 Logging — see `logging` (§2.6)
Named `"claude-swap"`; **lazy** dir creation on first write (a no-op run must not
materialize `cache/` or the log under the XDG path — would trip the migration
collision check). Rotating 1 MB × 3. Console handler (stderr) only with `--debug`.
Paste-safe invariant preserved (never log email in usage-failure WARNING; 04§1.17).

---

## 4. Concurrency mapping

Every Python thread/loop → Go construct, with lifecycle/shutdown:

| Python | Go | Lifecycle / shutdown |
|---|---|---|
| `claude_locks` daemon toucher thread (`os.utime` every 3s, `threading.Event` stop, join ≤1s) | `cclock.Handle` per-lock goroutine: `time.Ticker(3s)` + `stop chan`; stops on first `os.Chtimes` error (lock stolen) | `Release()` closes `stop`, waits ≤1s, then `os.Remove(dir)`; tolerates stolen/vanished lock (log only). |
| autoswitch `run_loop` (`_stop`/`_wake` `threading.Event`s, `_wake.wait(delay)`, clear-at-top) | goroutine; `stopCh chan struct{}` (closed once, latching), `wakeCh chan struct{}` (buffered-1); inter-tick `select { <-time.After(delay); <-wakeCh; <-stopCh }`. Drain/clear wake at top of loop before checking stop (so a wake racing a timeout is never lost) | `Stop()` closes `stopCh` + non-blocking send on `wakeCh` (idempotent, safe before start); **CLI installs `signal.Notify(SIGTERM)` → `engine.Stop()`** for the loop. `Wake()` after `Stop()` is a harmless no-op. |
| autoswitch `--once` | synchronous `engine.Tick()`; `os.Exit(int(outcome))` | no goroutine. |
| usage fetch `ThreadPoolExecutor().map` with `idx*0.25s` stagger | bounded goroutines (an errgroup or a `sync.WaitGroup` + worker cap); each goroutine `clk.Sleeper.Sleep(idx*250ms)` before its `oauth.Usage` call; results collected into `map[string]FetchRecord` under a `sync.Mutex` (or via a results channel). Context carries per-request 5s deadline | joined before `store.Record`; never holds the usage-store lock across the network calls (lock protocol a/b/c). |
| active-refresh persist callback re-acquiring locks from inside a fetch | network refresh runs with **no** `FileLock` held; the persist callback re-acquires `FileLock → cclock.Credentials → cclock.Config` and re-checks owner/lineage before writing (non-reentrant lock preserved) | callback returns `USAGE_TOKEN_EXPIRED` on mid-refresh owner-appears/lineage change. |
| TUI Textual workers (`run_worker(thread=True, group=…)`) + 3s poll timer | bubbletea: `tea.Tick(3s)` poll; workers are `tea.Cmd`s returning typed msgs (`refreshDoneMsg`/`refreshErrMsg`/`actionDoneMsg`/`engineEventMsg`/`engineStoppedMsg`) handled in `Update`; single-flight = plain `bool` model fields (Update is single-goroutine) | goroutines never touch model state directly — only send messages. Engine hosted as long-lived goroutine draining onto a channel, re-armed by a `tea.Cmd` blocking-receive. |
| `FileLock` (flock/msvcrt, 0.1s poll, 10s) | `filelock.FileLock` `unix.Flock`/`LockFileEx`, monotonic timeout | released on `Release()`/fd-close/process death; non-reentrant. |
| SIGINT / Ctrl-C (Python: no handler, `KeyboardInterrupt` → 130) | `cli` installs `signal.Notify(sigint)`; on receipt prints the cancelled note and `os.Exit(130)`. For `cswap run` POSIX the process is already replaced by `syscall.Exec` (no cswap signal handler after exec); Windows run wrapper mirrors child exit / Ctrl-C→130. The auto loop installs **only** SIGTERM→Stop (matching the single Python signal handler); its Ctrl-C path prints "Auto-switch stopped" → 130. |

Data-race discipline: usability cache (`credstore`) guarded by a mutex if a store
is shared across goroutines (TUI). Store CRUD is single-threaded under `FileLock`.
Two clocks kept distinct: wall (persisted state, lock staleness vs mtime) vs
monotonic (acquire timeouts, keychain cooldown).

---

## 5. Implementation plan for parallel agents

Work packages with explicit files, dependency order, and per-package test strategy.
"Blocking" WPs gate downstream work; same-tier WPs run concurrently.

### Tier 0 — Foundation (1 agent, blocking; ~6 leaf packages)
**WP0** `platform`, `clock`, `cerr`, `atomicfile`, `logging`, `keychain`,
`printer`, `jsonout`, `paths`, `filelock`.
- Files per §2.1–2.8, 2.4, 2.6, 2.5.
- Tests: table tests for platform/container detection (env-var matrices),
  color-detection precedence + caching, atomic-write success/failure/cleanup,
  `keychain.Fake` round-trip incl. `"quotes"`/`\`/`é` and the 4032 argv/stdin split
  (mock `exec`), path resolution (XDG absolute/relative/empty/`~`, `.config.json`
  precedence, migration state machine from 03§2.8 table), `cerr.TypeName`
  round-trip, filelock acquire/contention/reacquire (subprocess holds lock).

### Tier 1 — Core leaves (parallel; 3–4 agents)
- **WP1** `oauth` — depends WP0. Files §2.10. Tests: **httptest** for refresh/profile/
  usage; the full refresh classification matrix (04§1.9), `build_usage_result`
  transformation rules (cents/spend gating/scoped surfacing/null resets_at),
  `relevant_windows`/`account_headroom` unknown-vs-at-limit, fingerprint edge cases,
  `format_reset` local-time/day-no-pad, Retry-After parsing.
- **WP2** `usage` (+ `cache`) — depends WP0, oauth types, filelock. Files §2.11.
  Tests: reserve race semantics, backoff sequences (04§2.6 worked values),
  `plan_after_fetch` worked test values (04§3.4, rng=0.5), trust/age computation,
  legacy/foreign file → empty, **read a Python-produced v2 `usage.json` fixture**.
- **WP3** `ccfile`, `cclock` — depends WP0. Tests: RMW preserves unknown keys;
  oauthAccount splice; cclock acquire/stale-takeover/toucher-keeps-fresh/release-
  tolerates-stolen (03§8 test list); honors `CLAUDE_CONFIG_DIR`.
- **WP4** `procdetect`, `sessprofile`, `mappings`, `settings` — depends WP0. Tests:
  `is_pid_alive` (EPERM-is-alive), session PID/IDE parsing skip-on-malformed,
  `slugify_email` rune-by-rune NFC (the `bø@x.com`→`b__x.com` case), keychain
  service NFC-order-insensitivity, `normalize_path`+nearest-ancestor resolve
  (component-aware, longest-key), settings clamp table (08§8.3).

### Tier 2 — Credential store + substrate
- **WP5** `credstore` — depends WP0, ccfile. Files §2.9. Tests: `.enc`-wins reads
  (corrupt/empty/whitespace fall-through), usability cache flips + 60s cooldown +
  sticky pin, `.prev` one-generation retention (+ Keychain-not-a-file on Mac),
  strict-clear fail-closed, unclaimed stash entry-before-manifest,
  `looks_like_api_key`/`approved_form`. macOS contract tests behind a build tag,
  run on macOS CI against real `security` (03§4.8).
- **WP6** `store` — depends credstore, usage, sessprofile, procdetect, oauth,
  paths, atomicfile, filelock, mappings. **Blocking** for Tier 3. Files §2.13.
  Tests: sequence.json round-trip **byte-golden against a Python-produced file**,
  optional-key omission, identity resolution precedence (number→alias→email,
  ambiguity), org backfill, live-session guard, construction order (migration
  before dir setup). Integration: fixture fake `~/.claude`.

### Tier 3 — Behaviors (parallel; 3 agents) — all depend WP6
- **WP7** `lifecycle` — Files §2.14. Tests: the entire 01§13 edge-case list as
  table tests (sparse slots, move cap, same-email swap staging/rollback, alias
  travel, cross-kind collision, dead-token clear, `.prev` lifecycle, prune-mappings
  on remove/overwrite not migrate/swap).
- **WP8** `switching` + `reporting` (may split into two agents) — Files §2.15/§2.16.
  Tests: strategy scoring (`best` never moves onto worse; ties→earliest;
  next-available anchor drift), `_perform_switch` rollback, classify-outgoing oracle
  (02§9), JSON payloads golden, list/status rendering column alignment, usage-collect
  gating (02§17), snapshot coherence.
- **WP9** `session` — depends WP6 + sessprofile. Files §2.19. Tests: bootstrap/reuse,
  stale-marker deferral while live, sharing symlink/copy + repoint + never-touch-user-
  data, MCP mirror fail-open matrix + adopted-in-sync-takes-no-lock, history merge
  dedupe/collision, `_exec` split (mock exec).

### Tier 4 — Composition & consumers (parallel; 3–4 agents)
- **WP10** `core` façade — depends WP7/8. Thin; implements `autoswitch.Switcher` and
  `tui.Facade`. Tests: interface-satisfaction compile checks + delegation smoke.
- **WP11** `transfer` — depends core/store, credstore, oauth. Files. Tests: **import a
  Python-produced `.cswap` file**, path-traversal defense, `--full` privacy boundary,
  bool-not-int number check, alias self-collision, active-account slim/full, broken-
  slot tolerance, dead-token clear on import.
- **WP12** `migrations` — depends store, credstore, keychain. Tests: windows/macos
  keyring relocation write-verify-delete, `account-None` disambiguation, idempotent
  runner short-circuit, **honor an existing Python `.migrations.json`** (§7 keep list).
- **WP13** `autoswitch` — depends `autoswitch.Switcher` interface (fakeable) → can
  start against a fake before WP10. Files §2.18. Tests: the entire 05§20 edge list
  (hysteresis, at-limit/failover escapes, idle-hold, all-exhausted reset math,
  quarantine lifecycle, run-loop timing/jitter, `pct_label`), FakeClock, fake engine
  Switcher.
- **WP14** `update` — depends paths, cache, printer, platform. Small (§6). Tests:
  semver compare (incl. pre-release notifies), cache TTL/failure-caching, install-
  method detection, Windows print-only.

### Tier 5 — Top level (2 agents)
- **WP15** `cli` — depends everything. Files §2.21. Tests: `_translate_subcommand`
  unit table (08§14), cross-flag validation (each exit-2 message), dispatch routing,
  no-command non-TTY exit 2, `--upgrade` doesn't construct switcher, `run`/`map`/
  `alias`/`swap`/`move`/`auto`/`config` sub-parsers, end-to-end golden CLI output via
  fixture home.
- **WP16** `tui` — depends core façade, autoswitch, settings, oauth, usage, printer.
  Files §2.20. Tests: bubbletea `Update` message handling, single-flight guards,
  cursor-preservation-on-same-set, flash-on-advance, menu structure, threshold
  session-override never persisted, dry↔live carry-forward. `teatest` harness.

**Dependency order summary:** WP0 → {WP1,WP2,WP3,WP4} → WP5 → WP6 → {WP7,WP8,WP9} →
{WP10,WP11,WP12,WP13,WP14} → {WP15,WP16}. WP13 can begin against the fake
`autoswitch.Switcher` before WP10 lands. 6–10 agents fit: one on WP0 then fanning to
the tiers.

**Shared test scaffolding (built in WP0, used everywhere):** `keychain.Fake`,
`clock.Fake`, an `oauth.Client` fake, a fixture-`$HOME` builder (fake `~/.claude`,
`~/.claude.json`, `.credentials.json`), and a set of **Python-produced golden
files** (`sequence.json`, `usage.json` v2, a `.cswap` export, `.migrations.json`)
committed under `testdata/` to enforce data compatibility.

---

## 6. Deliberate deviations from Python behavior

1. **Version comparator uses real semver** — Python's `_parse_version =
   tuple(int(x) for x in v.split("."))` throws on `0.22.0b1` (`int("0b1")`), and
   `check_for_update`'s blanket `except→None` swallows it, so **pre-release builds
   never show an update notice** (spec 10 §Corrections.2). The Go `update` package
   uses a real semver comparator, so a pre-release build **does** get notified. This
   is an intentional bug-fix, not a behavior to replicate.
2. **Update/upgrade subsystem redesigned for Go** (task-mandated). No PyPI/uv/pipx.
   `update.CheckForUpdate` queries a GitHub Releases (or configured version) endpoint
   for the latest tag, compares to the embedded build version, caches with the **same
   `{"timestamp","data"}` 24h-TTL cache format** at `<backup_root>/cache/
   update_check.json` (interop preserved). `update.SelfUpgrade` detects install shape
   (Homebrew / `go install` GOBIN / downloaded release / package manager) and prints
   guidance; on Windows it prints the command instead of self-replacing a locked
   `.exe`. "Any error → no notification" and "cache failures too" behaviors kept.
3. **Version embedded at build time** (`-ldflags "-X …=<version>"` / generated
   `version.go`) — there is no `importlib.metadata` (10 Gap 1). Surfaced at
   `--version`, export `swapVersion`, and the update check.
4. **`truststore`/`_use_native_tls` dropped** — Go `crypto/tls` uses the platform
   verifier (SChannel on Windows) natively, so the Windows OpenSSL stale-intermediate
   workaround is unnecessary (08§15). Action item: verify inactive-account refresh
   against `platform.claude.com` on Windows before finalizing.
5. **macOS menu bar excluded** (task-mandated; spec 09 §10). `cswap --menubar` on any
   platform prints a "not available in this build" message and exits 1 (macOS text
   preserved for parity where reasonable).
6. **Four atomic-write helpers unified into one** `atomicfile` (07§9), keeping the
   JSON round-trip validation only where Python had it (`sequence.json`, via
   `WriteJSONValidated`). Same observable outcome; less code.
7. **TUI mutating ops return structured results instead of capturing ANSI stdout**
   (spec 09 §11.4). Python's `run_action` does a process-global
   `redirect_stdout`+`Text.from_ansi`; the Go lifecycle/switching functions return
   `(payload, []LogLine)` and the bubbletea layer formats its own modal/toast. The
   rendered modal text is therefore **not byte-identical** to Python's captured
   output — a deliberate, documented change (avoids fd-level redirect + its
   single-writer caveat).
8. **`build_usage_result` pct stored as `float64` consistently** — Python leaves
   `five_hour`/`seven_day` `pct` as the raw (possibly int) `utilization` while
   coercing `spend`/`scoped` (04§6). Not observable in tests; Go normalizes to
   `float64` throughout.
9. **Import takes the `FileLock` around its write pass** — Python's `import_accounts`
   does an unlocked per-account RMW (07§9), unsafe against a concurrent `switch`. The
   Go port acquires `FileLock` around the write pass. Single-process observable
   behavior is unchanged; concurrent safety improves. Flagged as an intentional,
   low-risk hardening rather than a silent fix.
10. **CLI front controller preserved as-is (no cobra)** — `run`/`map`/etc. must be the
    first argv token (`cswap --debug run 2` unsupported). A cobra port would silently
    change this (spec 06 §7.3). We keep the exact Python two-layer dispatch for
    fidelity — an explicit decision *not* to "improve" it.
11. **TUI "Next best" candidates panel excludes disabled accounts** — Python's
    `_candidates_text` filter admits any `switchable` account regardless of its
    `disabled` flag, so a disabled account can top the displayed ranking even
    though the auto engine's own candidate set, `SwitchableAccountNumbers`,
    excludes disabled slots and could never pick it — breaking the panel's
    documented contract that the display can never disagree with the pick
    (spec 09 §4.7). The Go filter (`internal/tui/autoview.go`
    `candidatesText`) also excludes `acc.Disabled`; the account card and
    mini-line `(disabled)` marker renders in the warning color rather than
    muted. See A18.
12. **Dashboard account submenus are rebuilt from every snapshot, and a
    per-account action re-validates its target** — Python builds the remove and
    disable submenu rows once, at push time, and stores them in the menu stack
    frame (spec 09§3.2); nothing on the dashboard watches the snapshot, so the
    rows go stale against the accounts monitor rendered directly above them and
    a stale row's action fires against a slot that may no longer hold the
    account named on it. The Go port makes the dashboard a `snapshotObserver`
    and re-derives those rows, re-validates every per-account action against the
    live roster before acting, and reports actions that previously succeeded in
    silence. See A21.
13. **A personal account's login is "alien" to the outgoing slot when the label
    names someone else** — Python's `_classify_outgoing_credential` (spec 02§9)
    calls a resolved login that matches no slot "alien" only when it carries an
    organization, so a personal (org-less) login falls through to "unresolved",
    and the pre-fix backup writes that account's token into the outgoing slot
    under the outgoing label. The Go `classifyOutgoing` also returns "alien"
    when the resolved email differs from the outgoing label's (case-folded; an
    add-token placeholder label is no evidence), so the login is stashed
    instead. See A29.
14. **An inactive account whose login is past its hard expiry is not fetched**
    — the port spec has Python never read `claudeAiOauth.refreshTokenExpiresAt`,
    so it fetches such an account, spends a refresh the server can only refuse,
    and learns the login is dead from the `invalid_grant`. The Go `staticUsageSentinel` reads
    the expiry and gives the slot the `relogin_required` sentinel without a
    fetch, unless the slot's session profile still holds a live login of the
    same identity whose access token the fetch would use (fresh, or owned by a
    live session). The state is derived, never persisted, and never put on the
    active row. See A30.
15. **An OAuth login never refreshes an API-key account in place** — in
    refresh-in-place (spec 01§5.1) Python has no kind check, so adding an OAuth
    login whose identity an API-key account (`kind: api_key`) holds silently
    overwrites the key with the OAuth credential and leaves the record marked
    `api_key`. The Go `refreshInPlace` (`lifecycle/add.go`) refuses it, under
    the roster lock and before any read or write, with a `ValidationError`:
    `Account N (email) is an API-key account; an OAuth login cannot refresh
    it. Replace its key with 'cswap add-token', or remove the account first.`
    This is `add-token`'s `rejectCrossKindCollision` (spec 01§6.3) in the other
    direction. It covers plain `cswap add` and every `cswap login` route. See
    A30.

---

## 7. Top 5 data-compatibility / lock-interop risks & defenses

A user points the Go binary at an existing Python `claude-swap` backup directory
and everything must work. The five things most likely to break:

1. **macOS Keychain byte-compatibility with Claude-Code-seeded items.** A divergent
   account name (`$USER` → OS user → literal `"claude-code-user"`), service string
   (`Claude Code-credentials` / `Claude Code` / `claude-swap`), hex `-X` encoding, or
   the single-trailing-`\n` strip keys a *different* item or misreads a value —
   breaking interop on headless hosts and corrupting the active login.
   *Defense:* `keychain` package pins exact argv + `/usr/bin/security` absolute path;
   `AccountName()` replicates `getUsername()`; `Get` uses `TrimSuffix(out,"\n")` (not
   `TrimSpace`); rc 44 handled everywhere; macOS **contract tests run against the real
   `security` binary on CI** (03§4.8), plus an in-memory `Fake` mirroring rc-44/rc-51
   semantics for other platforms.
2. **proper-lockfile interop with a live Claude Code.** If the directory-`mkdir`
   mutex, 10s staleness (wall-clock vs filesystem mtime), 3s touch, 9s acquire, or
   `[0.25,0.50)` jitter diverge, cswap and a refreshing `claude` can stomp each
   other's `~/.claude.json` / credentials during the token-refresh window.
   *Defense:* `cclock` mirrors the protocol exactly — staleness from
   `fi.ModTime()` (wall), acquire timeout monotonic, a touch goroutine on a 3s ticker
   stopped on first `Chtimes` error, `rmdir`+retry stale takeover; integration test
   simulating a held-fresh lock (times out) and a back-dated lock (taken over,
   new mtime fresh), plus a stolen-lock-on-release tolerance test.
3. **`sequence.json` shape fidelity / optional-key omission.** `sequence` as ints,
   `accounts` keys as strings, `activeAccountNumber` int|null, and — critically —
   `alias`/`kind`/`disabled` **absent** (not `""`/`false`/`"oauth"`) drive duplicate
   detection, back-compat identity matching, and rotation. Zero-filling any of them,
   or writing the add-token config's `null` org fields as `""` (or vice-versa),
   silently corrupts behavior.
   *Defense:* records modeled as `map[string]any`/`json.RawMessage`, never a fixed
   struct with `omitempty` guesses; a **byte-golden round-trip test against a
   Python-produced `sequence.json`** (modulo 2-space indent); explicit tests that
   omitted keys stay omitted after a mutate-rewrite; the add-token config-`null` vs
   record-`""` asymmetry pinned by a test.
4. **Usage cache (schema v2) migrate-in-place.** The Python tool's existing
   `cache/usage.json` should keep working. A wrong `schemaVersion` gate, a broken
   identity guard (`email`,`organizationUuid`), or persisting the never-persisted
   `sentinel`/computing `age_s`/`trust_extended` at write time would either discard a
   valid cache or serve another account's usage after slot reuse.
   *Defense:* `usage.Store` treats missing/corrupt/`!=2` as empty (never crashes),
   keeps `_matches` identity-guard on every read/write, computes trust/age at read
   time only; a test **reads a Python-produced v2 `usage.json` fixture** and asserts
   identity-mismatch rows are invisible and replaced on write.
5. **`.enc` backups + fail-closed/best-effort semantics.** base64 with strict
   `validate=True` decode + the non-empty guard, `.enc`-wins reads, and — most
   dangerous — the per-call-site split between **fail-closed** transactional clears
   (`DeleteBackupStrict`, move/swap required-clears that *abort the commit*) and
   **best-effort** post-commit cleanup/`.prev`/session-profile/Keychain deletes.
   Getting this backwards either bricks switching on a flaky Keychain or leaks a
   stale credential onto a reused slot (01§14, 03§9.4).
   *Defense:* Go threads explicit `error` returns through every helper (no blanket
   swallow); strict clears return errors that propagate to abort; best-effort sites
   log-and-continue by explicit choice; base64 via `base64.StdEncoding.DecodeString`
   (errors on junk) + non-empty guard; the 01§13 / 02§17 edge-case lists become table
   tests (unbacked-relocation clears stale target key, metadata-write-is-commit-point,
   same-email swap staging durability, `.enc`-wins fall-through). Legacy migrations
   (windows/macos keyring, legacy→XDG dir) are **kept** and honor an existing Python
   `.migrations.json` (07§9) so a long-gap upgrader's data is rescued exactly once.

---

## Appendix — assembly & construction order (parity-critical)

`core.New` / `store.New` reproduces `ClaudeAccountSwitcher.__init__` order exactly
(07§5.6): (1) resolve `home`/`platform`; (2) `GetBackupRoot()`; (3)
`MigrateLegacyBackupDir` — the one construction step that may return a hard
`MigrationError` aborting startup; (4) derive `sequenceFile`/`configsDir`/
`credentialsDir`/`lockFile`; (5) lazy logging + `usage.NewStore`; (6) `credstore.New`;
(7) `migrations.Run` — must **never** abort construction (every error caught, logged,
left for retry). Swapping (3) and (7), or making (7) fallible, is an observable
regression.


---

# Amendments (final design decisions — these OVERRIDE anything above)

These amendments state final design decisions. Where an amendment contradicts
the body above, the amendment wins.

## A1. Usage round-trip fidelity (REJECTS Deviation #8)

`usage.UsageEntry.LastGood` is persisted as `map[string]any` (or
`json.RawMessage`), NOT as a typed struct. `oauth.BuildUsageResult` returns the
normalized dict as `map[string]any` with **no numeric coercion** of
`five_hour`/`seven_day` `pct` (04§1.18: the raw `utilization` value passes
through as-is — int stays int in JSON round-trip). Any typed `oauth.Usage`
struct is a **read-only projection** for decision logic (strategies,
autoswitch, TUI) and is never the persisted form. What Python writes into
`usage.json`, Go must re-write byte-compatibly (modulo key order/indent).

## A2. Consumer-defined interfaces for session and transfer

`internal/session` does NOT hold `*core.Switcher`. It declares:

```go
// session package
type Accounts interface {
    ResolveAccount(id string) (num, email, org string, err error)
    ReadAccountCredentials(num, email string) (string, error)
    WriteAccountCredentials(num, email, creds string) error
    ReadAccountConfig(num, email string) (map[string]any, error)
    AccountKindFor(num string) string
    CurrentAccountNumber() *string
    BackupDir() string
    Platform() platform.Platform
    SlotForDirectory(dir string) (slot *string, email *string, err error)
}
```

satisfied structurally by `*core.Switcher` (compile-asserted in `cli`).
`internal/transfer` gets the same treatment with its own narrow interface
(resolve/read/write accounts + sequence access + backup dir). Neither package
imports `core` or `store`. This lets WP9/WP11 build and test against fakes
before the substrate is final.

## A3. migrations.Host consumer interface (breaks store→migrations→store cycle)

`internal/migrations` declares a `Host` interface exposing exactly what the
registry migrations need (backup dir, credentials dir, sequence read,
`credstore` handles, keychain client, platform, logger, migration-state file
path). `store.New` constructs an adapter and calls `migrations.Run(host)` as
construction step 7. `migrations` never imports `store`.

## A4. Log-format contract is a hard interop requirement (custom handler)

Spec 09§12: the TUI switch-history reader parses the log file produced by the
logging package, format `YYYY-MM-DD HH:MM:SS,mmm - LEVEL - message` (Python
`%(asctime)s`, **comma** milliseconds) and the switch INFO line is exactly
`Switched from account X to Y`. Neither `slog.TextHandler` nor any stock Go
logger emits this. `internal/logging` therefore implements a small custom
formatter (hand-rolled; slog optional underneath but the on-disk bytes are the
contract). The `Switched from account X to Y` line is emitted by the
`switching` package. Golden test: write lines, re-parse with the TUI history
reader, and cross-check against a Python-produced log-line fixture.

## A5. Version scheme + comparator (resolves the 0.22.0b1 confusion)

The Go port's own versions are **semver with a leading `v`** (`v0.1.0`,
`v0.2.0-beta.1`), embedded at build time via
`-ldflags "-X git.dpemmons.com/dpemmons/cswap/internal/version.Version=v0.1.0"`
(package `internal/version`, default value `v0.0.0-dev`). `--version` prints
`<prog> <version>` with the `v` stripped for display parity. The update
comparator is `golang.org/x/mod/semver` (approved dep) on the `v`-prefixed
strings; pre-releases DO get update notices (intentional fix of the Python
quirk, Deviation #1). The export envelope `swapVersion` carries the display
form (no `v`). Never feed a PEP-440 string to the comparator; the Python
tool's versions are irrelevant to the Go update check.

## A6. Update endpoint

`update.CheckForUpdate` queries the Forgejo releases API of the canonical
repo: `https://git.dpemmons.com/api/v1/repos/dpemmons/cswap/releases/latest`
(response field `tag_name`, same as GitHub's schema), 3s timeout, any error →
no notice, negative results cached too. Endpoint string is an `internal/update`
variable overridable via ldflags. Cache file keeps the Python
`{"timestamp": <unix>, "data": ...}` 24h-TTL format at
`<backup_root>/cache/update_check.json`. `SelfUpgrade`: if the running binary
resolves inside `$GOBIN`/`$GOPATH/bin`/`$HOME/go/bin`, run
`go install git.dpemmons.com/dpemmons/cswap/cmd/cswap@latest`; otherwise print
download/upgrade guidance (Windows always print-only).

## A7. SIGINT handling rationale (audit 10 §Signal handling)

The audit warns "do not invent a SIGINT trap" — in Python, no handler exists
and `KeyboardInterrupt` unwinds to the exit-130 paths. In Go, default SIGINT
delivery kills the process before the cancel note / JSON-vs-plain routing can
run, so `cli` MUST install a SIGINT notifier to **reproduce** (never extend)
Python's semantics: print the exact cancelled note, route stderr-vs-stdout by
JSON mode, exit 130. Interactive prompts convert cancellation into the
prompt-local "Cancelled" behavior. On the POSIX `cswap run` path the handler
is irrelevant after `syscall.Exec` (process image replaced). The auto loop
additionally installs SIGTERM→`engine.Stop()` — the only signal handler the
Python code has.

## A8. Explicitly non-atomic cache writer

`usage`'s TTL `cache` file writer (04§4) is the ONE deliberately non-atomic,
non-chmod'd writer in the codebase (plain create/truncate write). Do not route
it through `atomicfile`; a comment in the code marks it deliberate.

## A9. `internal/wincred` build-tagged leaf

The Windows legacy-keyring migration (`migrateWindowsKeyringToFiles`) uses a
tiny `internal/wincred` package (build tag `windows`) wrapping
`golang.org/x/sys/windows` CredRead/CredDelete for generic credentials. On
macOS the legacy read stays `keychain.Get("claude-code", ...)`. Non-Windows
builds compile a stub returning not-found.

## A10. File-level spec tagging

Every file in `store`, `lifecycle`, `switching`, `reporting` carries a header
comment naming the spec sections it implements (e.g. `// Implements spec
01§5.2–5.4 (add --slot displacement).`) so fidelity review stays mechanical
after the decomposition.

## A11. snapshotsrc seam

`reporting.AccountsSnapshot` + a small `RunAction` structured-result seam live
in their own file group inside `reporting` (not a separate package), but the
TUI consumes them ONLY through `tui.Facade` — keeping Deviation #7 isolated
behind one seam.

## A12. Dependency freeze (go.mod is frozen)

Allowed third-party deps, already in `go.mod`:
`github.com/charmbracelet/bubbletea` v1.3.x, `charmbracelet/lipgloss` v1.1.x,
`charmbracelet/bubbles` v1.0.x, `golang.org/x/sys`, `golang.org/x/text`,
`golang.org/x/mod` (+ transitive). Implementation agents MUST NOT add
dependencies or edit `go.mod`/`go.sum`. `internal/deps/deps.go` blank-imports
the charm stack until the TUI lands (keeps `go mod tidy` from pruning); it is
deleted in the final integration pass.

## A13. Pinned cross-package interfaces

The `autoswitch.Switcher` (§2.18) and `tui.Facade` (§2.20) interface method
sets as written in this document are FROZEN. `core.Switcher` implements them;
`cli` carries the compile assertions
(`var _ autoswitch.Switcher = (*core.Switcher)(nil)`, etc.). An agent needing
a signature change must change it in BOTH the consumer interface and core in
the same work package, and note it in the commit/summary.

## A14. Genuine Python-produced fixtures

`testdata/python-fixtures/` contains files generated by actually running the
Python claude-swap (add-token accounts — no network needed —, aliases,
disable, mappings, settings, an export file, `.migrations.json`, and a
hand-written spec-conformant `usage.json` v2 where network would be required).
Golden tests read these to enforce data compatibility. Do not regenerate or
hand-edit them casually; a README in that directory records how they were made.

## A15. At-limit surfacing (Go-side additive extension)

`cswap list` / `cswap status` (human and `--json`) and the TUI dashboard/watch
views surface when an account sits at a rate limit, folding in the per-model
weekly windows configured via the existing `autoswitch.model` setting. An
account whose named "Fable 5" weekly window is exhausted reads as at-limit even
when the account-wide 7d window has room ("expired when EITHER is expired").

**Source & semantics.** Models come from `settings.Load(backupDir).Model`
through `settings.ParseModelNames` (comma lists and the `all` sentinel) — no new
CLI flag and no new settings key; `list`/`status` stay flag-free (CLI-surface
parity). The decision reuses the same projection the switch strategies and auto
engine decide with: `oauth.RelevantWindows(usage, models)` /
`oauth.AccountHeadroom(usage, models)`, computed only for accounts whose
decision-grade usage is a usage map (`usageStatus` "ok"). `atLimit` ⇔
`AccountHeadroom != nil && <= 0`; `limitingWindows` is every relevant window
with `pct >= 100`, in `RelevantWindows` order (e.g. `["7d","Fable 5"]`). A nil
headroom (no window data) is *unknown*, never at-limit. With the setting unset
the decision runs on 5h/7d alone — uniform semantics, no special case.

**Fields.** `reporting.AccountSnapshot` carries `AtLimit bool` /
`LimitingWindows []string`. The `--json` list rows and the status active-account
object gain `"atLimit": true` and `"limitingWindows": [...]` — but only when
at-limit; both keys are OMITTED when false. Human surfaces append an
`at limit: <labels>` marker beside the existing row markers; the TUI shows the
same compact marker on the account card.

**Additive-contract argument.** This is additive under schemaVersion 1: no
existing field changes and `usageStatus` values are untouched (an at-limit "ok"
account is still `usageStatus: "ok"` plus the new optional keys), following the
same optional-key omission discipline as `alias`/`disabled`/the freshness
fields. It is a deliberate Go-side extension with no Python counterpart: the
Python original shows per-model pct rows but its `usageStatus` and list markers
ignore them, so this adds signal without breaking any documented shape. The
Python-fidelity contract in `docs/port-spec/` is unchanged.

## A16. `cswap env` — pin a shell to an account (Go-side additive extension)

`cswap env [NUM|EMAIL|ALIAS] [--no-share] [--share-history] [--shell sh|fish|pwsh]
[--unset] [--debug]` gives the CURRENT shell a per-account Claude Code identity —
`eval "$(cswap env 2)"` — by preparing the same persistent session profile
`cswap run` uses and then PRINTING shell-evalable env lines instead of exec'ing
claude. It is a deliberate Go-side extension with no Python counterpart, added to
the `--help` command list (one line) and epilog as a documented deviation from
the verbatim Python help text; `docs/port-spec/` is untouched.

**Surface & dispatch.** Pre-dispatched on the first argv token exactly like
`run`/`map`/`alias` (front-controller pre-dispatch list + its own flag parser +
`_guard_root` + the `ClaudeSwitchError`→exit 1 / Ctrl-C→130 wrapping). `--shell`
defaults to `sh`; an invalid value is a usage error (exit 2) listing the choices.
`--unset` skips account resolution and bootstrap entirely and prints only the
`CLAUDE_CONFIG_DIR` unset line for the chosen shell; `--unset` with an account
argument is a usage error (exit 2).

**Account resolution** is identical to `run`: explicit `NUM|EMAIL|ALIAS`, else the
cwd's directory mapping, else error (exit 1). Unlike `run` there is NO
default-login fallback — an unset `CLAUDE_CONFIG_DIR` IS the default, so the
error points the user at passing an account, mapping the directory, or
`cswap env --unset`.

**Profile preparation** reuses the existing session machinery verbatim:
`session.Manager.SetupEnv` calls the SAME exported `SetupSession`
(bootstrap/validate/mirror/share, honoring `--no-share`/`--share-history`) that
`Run` calls — no duplicated bootstrap logic. The one intentional divergence from
`Run` is the same-account case: `Run` has an exec fast path when the requested
account is already the active default login, but a shell pinned to a profile is
still pinned even when the default currently matches, so `env` does NOT
short-circuit — it prints an informational stderr note and still emits the
export of the session profile.

**Output discipline (critical).** stdout carries ONLY the eval-able lines; every
notice/warning goes to stderr. The `SessionManager`'s message sink is wired to
stderr, so its bootstrap/scrub/"Prepared" notices never pollute the eval stream.
Emitted lines: for each `AUTH_OVERRIDE_ENV_VARS` currently set, a shell-specific
unset line (`unset VAR` / `set -e VAR` / `Remove-Item Env:VAR …`) plus ONE
stderr warning naming them (the `run` scrub wording adapted for env); then the
export line (`export CLAUDE_CONFIG_DIR='<dir>'` with POSIX single-quote escaping
/ `set -gx CLAUDE_CONFIG_DIR '<dir>'` / `$env:CLAUDE_CONFIG_DIR = '<dir>'`), each
quoted for its shell so a profile path containing a single quote survives.

**Staleness.** The shell keeps the pinned profile until the user re-evals; after
switching accounts or a credential change they re-run the `eval` or use
`cswap run` (which re-prepares on every launch). Claude Code's live-session
guards keep working because it writes its session files inside the profile
directory the export points at.

## A17. `autoswitch.strategy: soonest-reset` — renewal-ordered candidates (Go-side additive extension)

`autoswitch.strategy` (`internal/settings/settings.go` `SettingSpecs`, kind
`KindChoice`) gains a second choice, `soonest-reset`, alongside the existing
`best`. Default stays `best`; an invalid persisted value still falls back to
the default via the existing `KindChoice` clamp — no new fallback path. It is
a deliberate Go-side extension with no Python counterpart: Python's auto-switch
has no ranking axis beyond most-headroom, so this adds a second one without
touching the Python-fidelity contract in `docs/port-spec/`.

**Ordering only.** `internal/autoswitch/tick.go` `selectCandidates` changes
exactly the sort of the already-built `qualifying` slice; it changes no gate.
Known and positive headroom (`headroom != nil && > 0`), the cooldown,
quarantine, and the API-key last resort are IDENTICAL for both strategies and
every trigger (`proactive`, `at-limit`, `failover`). The threshold-landing
and hysteresis checks apply only when `trigger == "proactive"`: an `at-limit`
or `failover` tick has no in-force active account to land under the
threshold against or beat by the hysteresis margin, so any candidate with
positive headroom qualifies under those two triggers regardless of where it
sits relative to the threshold.

`sortQualifying` gains the threshold as a parameter —
`sortQualifying(qualifying []qual, strategy string, threshold float64)`,
called with `s.Threshold` — because the two-tier `soonest-reset` order below
needs it even though it changes no qualification gate. `best` stays
byte-identical to today: headroom descending, `sort.SliceStable` so ties keep
sequence order; the threshold parameter is unused on this branch.

`soonest-reset` becomes a two-tier comparator. Tier A holds every qualifying
candidate whose utilization sits below the threshold — `(100 - h) <
threshold` — and orders exactly as before: known renewal before unknown,
known renewal ascending, then headroom descending, then sequence order (via
`sort.SliceStable` over the sequence-ordered list) for remaining ties. Tier B
holds every remaining qualifying candidate — utilization at or above the
threshold, headroom still positive since an at-limit account never qualifies
at all — and orders by headroom descending alone, as a last resort. Every
tier-A candidate sorts before every tier-B candidate: an account at or above
the threshold is never preferred over one below it for an earlier renewal.
Under the `proactive` trigger tier B is always empty, since the
threshold-landing gate above already excludes any candidate at or above the
threshold from qualifying — proactive ordering is therefore unchanged from
tier A alone. The tiering is observable only under the `at-limit` and
`failover` triggers, where the threshold-landing gate does not apply and an
at/above-threshold candidate can reach `qualifying`. Engine events are
UNCHANGED — no new fields, `Poll`/`Switch`/`NoSwitch` stay byte-stable; the
strategy is observable only through which account gets picked.

**`oauth.RenewalTS` projection.** `internal/oauth/windows.go` gets one new
exported function, `RenewalTS(u *Usage, models []string) *float64`, returning
an account's renewal as epoch seconds: the LATEST parseable `resets_at` among
`RelevantWindows(u, models)` restricted to weekly-scope windows — the `7d`
window plus every scoped per-model window `autoswitch.model` matches — with
the `5h` window excluded (it is not weekly). An entry with an absent or
unparseable `resets_at` is skipped; if no weekly window has a parseable
`resets_at`, the result is `nil` (unknown). Parsing reuses the accepted
layouts from `autoswitch/reset.go`'s private `parseResetTS`
(`time.RFC3339Nano` then `time.RFC3339`, empty → `nil`) via a small unexported
helper local to `oauth` — `autoswitch`'s `parseResetTS` stays unexported;
`oauth.RenewalTS` is the one shared, exported entry point and both
`autoswitch` and `tui` call it. `selectCandidates` threads the engine's
per-account usage (the `usageMap` built in `tickInner`) alongside the existing
headroom map so it can compute renewal per candidate.

**TUI visibility (`internal/tui/autoview.go`).** `summaryText` appends
` · soonest-reset` (plain segment, after the `poll every Ns` segment) only
when `a.settings.Strategy != "best"`. `candidatesText` computes
`oauth.RenewalTS` from `acc.Usage.LastGood` via `oauth.NewUsage` (mirroring how
it already derives `bindingPct`) and, only under `soonest-reset`, ranks by a
six-tier ladder (`candidateRank.tier`, ordered by `candidateLessSoonest`)
that mirrors the engine's tier-A/tier-B split by the same threshold —
`a.settings.Threshold`, the session-adjusted value the engine itself receives
via `ApplyThreshold`. The method is on `autoScreen`, which already holds
`a.settings`, so the threshold reaches both the tier assignment in
`candidatesText` and `candidateLessSoonest` without a new parameter on either.
The ladder: tier 0 (binding pct below the threshold, known renewal) by
renewal ascending; tier 1 (pct below the threshold, unknown renewal) by pct
ascending; tier 2 (pct at or above the threshold and below 100 — headroom
remains, but the candidate is a last resort, mirroring the engine's tier B)
by pct ascending, i.e. headroom descending; tier 3 (pct at or over 100,
at/over limit) by renewal ascending with unknown renewal last in the tier,
then pct ascending; tier 4 the quarantined case (`bestKey` `997`, A18); tier 5
the existing sentinel (`bestKey` `998`); tier 6 the existing usage-unknown
case (`999`). Ties at every tier resolve by
account number ascending, same as today. Under `best` the panel's ranking is
untouched.

## A18. TUI "Next best" panel excludes disabled accounts (Go-side deviation)

`internal/tui/autoview.go`'s `candidatesText` filter (spec 09§4.7) skips a
row when `acc.Number == snap.ActiveNumber || !acc.RotationEligible` —
the active account, and every account the auto engine's own candidate set
excludes, in one predicate. This is a deliberate Go-side deviation from
the Python original, recorded as an amendment rather than folded silently
into the port, because the Python filter reads identically on paper while
`Switchable` alone does not carry the meaning the auto engine assigns to
its own candidate set. `RotationEligible` is `store.RotationEligible`'s
rule, carried on the snapshot rather than re-ANDed here; ownership of the
predicate, and of its call sites, belongs to A19, not this
amendment — A18 documents the panel's filter contract, A19 the shared
predicate the filter is stated in terms of.

**The defect.** `reporting.AccountSnapshot.Switchable` reports only whether
a slot has stored credentials and config (`store.AccountIsSwitchable`);
`Disabled` is a separate, independent field. The auto engine's candidate
set, `store.SwitchableAccountNumbers` (`internal/store/identity.go`),
requires both: `AccountIsSwitchable && !disabled`. Python's
`_candidates_text` carries the identical `switchable`-only filter
(`switchable and account.number != active_number`; spec 09§4.7), so a
disabled account with stored credentials can top the Python panel's ranking
as well, though the engine can never select it. The defect is inherited
from the Python original, not introduced by the port.

**The correction.** The panel's documented contract, stated in Python's own
source comment and carried into spec 09§4.7, is that it "uses the exact
same model axis... so the displayed ranking can never disagree with the
account it picks." A disabled account ranked at the top of a display the
engine will never act on breaks that contract on its face. The Go filter
closes over both conditions the engine requires (A19's `RotationEligible`);
the panel never shows a disabled account.

**Quarantine labeling.** The panel also reads the engine's quarantine
state. `autoswitch.ReadQuarantine(statePath)` (`internal/autoswitch/state.go`)
is a read-only, unlocked reader over `autoswitch_state.json`'s `quarantine`
map, returning slot number to reason with the empty string standing for an
entry that carries no readable reason. Its read is tolerant and lock-free,
matching the engine's own `readState` at tick start exactly — missing
file, parse error, or a non-object top level all yield an empty map — and
`readState` and `ReadQuarantine` share one tolerant-read helper, so the two
stay byte-identical by construction. `autoScreen` holds
the result in a `quarantined map[string]string`, refreshed in both
`onMount` and `onSnapshot` from `m.facade.BackupDir()` (mirroring how
`loadThreshold` locates the settings file).

A quarantined slot is not dropped the way a disabled slot is: disabling is
a durable, user-chosen exclusion from the auto surface, so hiding the row
costs the user nothing, while quarantine is transient and self-healing — it
clears itself, with no action on the auto surface, the moment the slot's
stored credential is replaced (`account-replaced` / `credentials-replaced`,
spec 05§14). Dropping a quarantined row would tell the user only that a
healthy-looking candidate is gone, not why or what to do about it.
`candidatesText` labels the row instead: number and email render as
usual, and the usage/sentinel cell is replaced by `"quarantined (<reason>)"`,
or plain `"quarantined"` when the reason is empty, in the warning color
(`colSevWarn`). Quarantine takes precedence over sentinel and usage
rendering for that row — a quarantined slot's cached usage or sentinel
value never reaches the panel once quarantined.

Quarantined rows rank into the non-viable tail, above the sentinel and
usage-unknown rows. Under `best`, `bestKey` `997` sorts after every pct row
(pct is `<=100`) and before the `998` sentinel and `999` usage-unknown
keys. Under `soonest-reset`, the tier ladder gains a non-viable tier and
runs tier 0/1/2/3 (viable, as above; 3 = at/over limit) < tier 4
(quarantined) < tier 5 (sentinel) < tier 6 (usage-unknown). Ties resolve by
account number ascending, as at every other tier. This is the panel's
contract restated in its strict form: a row ranked as a viable target
(tier 0-3, pct `<=100`) is always one the engine could pick this tick,
modulo cache freshness; every row the engine cannot pick — disabled
excepted, which is dropped rather than shown — is labeled with the reason
it cannot be picked. The existing "no other switchable accounts"
empty-state line is unchanged and covers the all-remaining-disabled case;
it does not cover an all-remaining-quarantined case, since a quarantined
slot still contributes a labeled row rather than being excluded from the
ranked set.

**Marker color.** The account card (`accountCardText`) and the mini list
line (`miniAccountText`), both in `internal/tui/widgets.go`, render their
`(disabled)` marker in the warning color (`colSevWarn`) in place of the muted color
(`colMuted`); text, spacing, and position are unchanged. This tracks the
marker's meaning under this amendment: a disabled slot is a valid explicit
switch/watch target but is never an automatic one. CLI (non-TUI) output is
untouched — `cswap list`'s `(disabled)` marker
(`internal/reporting/list.go`, via `printer.Muted`) stays exactly as it is,
preserving byte-fidelity with the Python original for CLI surfaces.

**Per-window display and emphasis (Go-side additive extension).**
Python's `_candidates_text` (spec 09§4.7) renders a row's usage cell as the
single blended figure `f"  {pct:3.0f}% used"`. `candidatesText`'s usage cell
for a row with readable usage instead lists every window `oauth.NewUsage`
projects for the account — `Usage.FiveHour`, `Usage.SevenDay`, then each
`Usage.Scoped` entry in the account's own order — as `{label} {pct:.0f}%`
segments joined by ` · `, with no filtering by `autoswitch.model`: an
unmatched scoped window still renders, because a user configuring
`autoswitch.model` needs to see a window filling up before naming it. This
is a deliberate Go-side extension with no Python counterpart, exactly as
A17's `soonest-reset`; Python's `_candidates_text` has no per-window
breakdown to port.

Which windows *count* is unchanged from what `bindingPct` and
`oauth.AccountHeadroom` already compute: a window counts iff it is a member
of `oauth.RelevantWindows(u, models)` — `5h` and `7d` always, plus a scoped
window `autoswitch.model` names. The counted window with the highest `Pct`
is the row's binding window: the same figure `bindingPct` returns, and the
only one `candidateLessBest`/`candidateLessSoonest` compare against — this
amendment touches display, not ranking, so both comparators and the tier
assignment they read (A17) are untouched. Ties on the maximum resolve to
the first window in `RelevantWindows` order (`5h` before `7d` before a
scoped window), matching `oauth.AccountHeadroom`'s own `max` scan, which
only replaces `max` on a strict `>` and so keeps the first window on a tie.

Emphasis has three levels, applied per window segment (`addCandidateCell`):

- The binding window renders its whole head — label AND `Pct` together — in
  `severityColorF` of its own `Pct`, bold.
- A counted, non-binding window keeps its label in `colMuted` but renders
  `Pct` in the identical `severityColorF` color the binding window's `Pct`
  uses, not bold. Severity states what the figure MEANS, and every other
  surface already colors a counted `Pct` that way — `miniAccountText`'s
  window cells, the account card's bars (`barCells`/`usageBar`), and
  `cswap list`'s figures — so a candidate row states it no differently.
  Bold is the separate fact of which figure the row is ranked by and the
  engine acts on; only the binding cell carries it. The two facts are not
  interchangeable, so withholding color from a non-binding `Pct` to make the
  binding one stand out would conflate them; bold alone already does that
  job.
- An uncounted (unmatched scoped) window renders muted (`colMuted`)
  throughout, label and percentage alike, so it reads as informational
  rather than as a figure that could be mistaken for a ranked one.

**Reset countdowns.** A window cell carries the time until that window
resets — `7d 88% (resets 2d 4h)` — so a row answers both how used an
account is and when it frees up. `candidateWindow` carries the raw
`ResetsAt` projected by `oauth.RelevantWindows`; `candidateCountdown`
derives the displayed text through `resetText`, so the panel shares one
duration grammar and one elapsed wording (`resets now`) with the account
card and the mini rows rather than growing a second vocabulary. The
derivation is live, against the `now` `view` passes: a window's stored
countdown string is correct only at fetch time and drifts as the
measurement ages (09§12), so it is never displayed. A window whose
`ResetsAt` is absent or unparseable renders no parenthetical, leaving the
cell exactly as it would be without this projection.

A countdown takes its cell's emphasis level but is never bold, the binding
cell included: the percentage is the ranking figure and holds the emphasis
alone. `candidatesText` is called per render rather than cached, so a
displayed countdown is at most one repaint old — the TUI's own poll timer
re-arms every `pollIntervalS`, bounding that regardless of the engine's
poll interval or user activity.

The panel header states the counted axis once so the muting is explained
rather than mysterious: `candidatesText` appends a muted suffix to `"Next
best"` naming the counted labels in `RelevantWindows` order — `5h, 7d` with
`autoswitch.model` unset; `5h, 7d, Fable` with it set to `Fable`
(`settings.ParseModelNames`'s output, not the raw stored string); `5h, 7d,
all models` for the `all` sentinel, since naming every matched scoped
window individually would defeat the point of the sentinel.

**The shared window table (`internal/tui/table.go`).**
The auto-switch panel and the dashboard's accounts monitor both lay a
non-active account's usage windows into one shared column layout, so a
window reads the same way wherever it appears — when that layout is the
one drawn; which surfaces draw it and when is a PRICED CHOICE, not an
assumption, and is its own subject below. A `tableRow` carries an
explicit `kind` (`windowRowKind` / `spanRowKind`) rather than deriving its
shape from its fields, because the two shapes are MUTUALLY EXCLUSIVE and
nothing upstream enforced that on its own: `newWindowRow` builds a WINDOW
row — `Slot`, a `Label` `richText`, and `Windows []candidateWindow`, the
same slice `candidateWindows` already builds — and `newSpanRow` builds a
SPAN row carrying one `Span` message in `SpanFg` instead of window cells:
the quarantined/sentinel/usage-unknown shape on the panel, the
sentinel/usage-unknown shape on the monitor. `tableRow.span()` reads the
`kind` field the constructor set. A SPAN row's own width contract — how
`tableLine` fits `Span` against the label cell the width ladder has
already sized — is below, alongside that ladder. `tableOpts` is the two
surfaces' only remaining difference — the slot cell's indent and color
(`candidateTableOpts`: 2-column indent, plain foreground, matching
`candidateNumber`'s margin; `monitorTableOpts`: no indent, bold muted,
matching `miniAccountText`'s prefix) — plus `headerFloor` and `policy`
(below).

Every surface also keeps its own PER-ROW fallback: the panel's
`candidateRow`/`candidateLabelRow`, the monitor's `miniAccountText`. The
two fallbacks state a window differently — the panel repeats a window's
label on every row and states every window at every percentage; the
monitor states only `5h`/`7d` by default and names a reset, or a
per-model window at all, only once it has run out — and each fallback's
own contract, described further below, is the RELEASE BAR the table is
priced against on that surface (`tablePolicy`, `layoutScore`).

`tableColumns` builds the column set in two passes. The first is the union of
every WINDOW row's window labels, keyed by `(label, occurrence-within-the-row)`
rather than the label alone, in the order the rows are handed to it — so a
row's Nth window under a given label lands in the table's own Nth column
carrying that label, never merged into an earlier one. An account CAN report
two windows under one display name — two scoped per-model weekly windows
sharing a name is the practical case — and keying on the label alone would
collide those two cells into a single column, the later-reported window
silently overwriting the earlier one there. That earlier window can be the
row's BINDING one — binding is a property of the WINDOW, not of its label —
so the collision would leave the row ranked by a figure the table does not
show at all. One column per reported window is the only assignment that
cannot lose one; its price is a label repeated in the header exactly when,
and only when, an account repeats it, which is what the account itself
reports.

The second pass, `canonicalTableColumns`, reorders that union CANONICALLY and
rewrites the per-row assignment (`at`) to match, so nothing downstream ever
sees the raw scan order. The order is TOTAL — `tableColumnRank` (0 for
`windowLabel5h`, 1 for `windowLabel7d`, 2 for everything else), then the
label itself, then the occurrence within the row — which makes the header a
function of the label MULTISET and of nothing else. Ordering by first
appearance across the rows instead makes it a function of ROW order: a
7d-only account listed above a 5h+7d one prints `7d 5h`, and two accounts
reporting different models swap their scoped columns as they re-rank. On the
panel row order IS the live ranking, so such a header re-reads itself from
one poll to the next with no resize and no change in what any account
reports, disagreeing with the account card, the mini account line and `cswap
list`, all of which read `5h` before `7d` always. Whichever way a row's
labels land, one guarantee holds regardless of either pass: the cell carrying
a row's ranking figure is always present on the table, and it is always that
row's one bold cell — the width ladder below drops only columns nothing has
PINNED (`pinTableColumns`, below).
`tableGrid` resolves every row's cells against the per-row column assignment
`tableColumns` returns (`at [][]int`, one column index per entry of
`Windows`, in the same order) and derives each cell's countdown once, through
`tableCountdown` — `candidateCountdown` with the leading `"resets "` word
trimmed off, so the table reuses `resetText`'s duration grammar rather than
introducing a second one. `measureColumns` sizes each column's percentage
sub-width to its widest CELL — never to its header, so a column costs what its
figures cost and not what its window is called — and its countdown sub-width
to its widest non-empty countdown (0, and hidden, when no cell in the
column has one). It also reads off the column what the width ladder judges it
by: how many ROWS report a figure in it, whether some row BINDS on it, and
whether some row has RUN OUT in it. `tableLine` writes a cell as the percentage right-aligned
into the percentage sub-width, then, when the column shows one, the
countdown left-aligned into the countdown sub-width; a row with no cell for
a column writes `tableMissing` (`"—"`) in plain `colMuted` there —
unconditionally, whether or not the column counts and whether or not some
other row has exhausted it, so a missing figure never borrows either the
dimming an uncounted, unexhausted figure of its own carries or the color an
exhausted one would.

Emphasis applies per `tableCell` rather than per row-segment (`cellPctStyle`,
`cellCountdownStyle`), and it reads three ways too — the same COUNT as the
panel fallback's contract above, but not the same AXIS. `addCandidateCell`'s
third branch turns on BINDING: a counted-but-not-binding cell and a binding
one differ only by bold. `cellPctStyle`'s third branch turns on EXHAUSTION
instead (below): a counted cell and an exhausted-but-uncounted one differ by
whether `cell.counted` is read at all. `cellPctStyle` tests `cell.counted`
first: a
COUNTED cell is severity-colored, additionally bold when it binds. Failing
that it tests `cell.exhausted`, the flag `candidateWindows` sets once
(`Pct >= exhaustedPct`, below) rather than a second `>= 100` comparison of
its own: an EXHAUSTED cell carries the identical severity color whether or
not it counts, never bold — bold marks the ranking figure, and an uncounted
window is never that. Only a cell that is neither counted nor exhausted — an
uncounted window still short of its limit — stays muted and dim. The third branch exists because of who the accounts monitor's
columns are: `monitorRow` enumerates every account's windows on the empty
model axis (`candidateWindows(..., nil)`), so on that surface every
per-model column is UNCOUNTED BY CONSTRUCTION, and a scoped window at or
over its limit — the one figure on that row a reader most needs to see —
would otherwise render no differently from one at 40%. The per-row fallback
the table replaced never had that gap: `miniAccountText` has always flagged
an exhausted scoped window outright, as `"Fable (!)"` in the critical color,
regardless of whether anything counts it; the third branch is what lets the
table say the same thing a different way rather than saying less. A
countdown still takes its own cell's level but is never bold, whichever of
the three percentage branches applies — the countdown is supporting detail
on every cell, binding included, so it never competes with the percentage
for the eye (`cellCountdownStyle` reads only `cell.counted`, two levels,
since a countdown carries no severity of its own to promote out of the muted
band). `tableLayout.header` renders each surviving column's label muted, and
additionally `Dim` when `!counted` — the same predicate `cellPctStyle`'s
first branch reads — so the header and a row's own muting can never
disagree about which columns count; the header itself carries no third
branch, since exhaustion is a fact about one row's CELL, not about the
column as a whole.

**A figure too wide to spell — `displayPctCap`, `pctText`.** A window's
`Pct` is carried at the value the store reported, never clamped: the
ranking (`bindingPct`, `oauth.AccountHeadroom`), the severity ramp
(`severityColorF`), and the exhaustion test (`Exhausted: w.Pct >=
exhaustedPct` in `candidateWindows`) all read the real number, so nothing
the table decides from a window's percentage can disagree with a decision
`bindingPct` already made from the same figure. Only the SPELLING is
bounded. `pctText` is the ONE function every surface renders a percentage
through — `table.go`'s `tableGrid`, the panel's `candidateCell.head` /
`addCandidateCell`, and the monitor's `miniAccountText` — so no two surfaces
can round or bound one differently: it prints the rounded figure up to
`displayPctCap` (999) in EITHER direction and, past that, the elision
marker — `">999%"` above it, `"<-999%"` below — rather than a rewritten
`"999%"`/`"-999%"`, honest about what the store did not report, in place
of a figure that would be true of exactly one value and false of every
other past the cap. Both tails are bounded because both are reachable:
`oauth`'s projection drops NaN and ±Inf but deliberately keeps a NEGATIVE
utilization, a measurement worth showing and one a store can report as
easily as an oversized positive one. Bounding the VALUE instead would have
sized every column a store-supplied number touches off a single absurd
measurement, since `minTableWidth` charges a pinned column its widest
figure; bounding only the rendered text keeps that cost fixed — six
columns, the width of `"<-999%"`, whatever the number — without touching
what the account card and `cswap list` — which read the same entry and
share no column with any other account — still print in full.

**How a header abbreviates — `headerLadders`, injectivity.** A column's
name is fitted to the sub-cell `measureColumns` already sized from its
figures (`bodyW`), never the reverse: a name too wide for that sub-cell
abbreviates, and the sub-cell never widens to make room for a name.
`headerLadders(cols, floor)` builds the abbreviation ladder once per render,
from the table's DISTINCT label set alone (`distinctColumnLabels`) — never
from width — so which spellings exist to choose among is a fact about the
roster, and only which one is IN FORCE is a width question. `headerLevels`
returns a sequence of LEVELS, level 0 the identity mapping, each later level
a map from every distinct label to a shorter spelling, admitted only when it
is `injectiveLevel` — one-to-one from distinct label to spelling, so no two
different models are ever spelled alike; an ambiguous heading is terse, a
colliding one is FALSE, and a table that lies is worse than one that does
not fit. `windowLabel5h`/`windowLabel7d` sit outside `scoped`
(`distinctColumnLabels`) and so pass through every level unabbreviated —
they are two columns already, and the two windows every other surface
names the same way.

The levels are tried in order, each built from the last one accepted.
`dropSharedPrefix` strips the longest token prefix (cut at the last `-`/`_`)
every SCOPED label shares — a no-op with fewer than two distinct scoped
labels — and `dropDateToken` strips a trailing eight-digit release-date
token (`-20251101`) from any scoped label that carries one; both also have
to `clearsFloor` (no label's spelling falls under `floor` columns, unless
the label's own full width already sits under it, in which case that label
is spelled whole) or the step is skipped, base unchanged, and the next step
tried in its place. Both steps are STABLE: each depends on the label set
only through a prefix or a token shape it shares, so admitting an account
never reflows a spelling the ladder already settled on for another label.
Once both are tried, `elideLevel`/`middleElide` takes over: it cuts a
scoped label's MIDDLE out at `k` columns and keeps both ends — a model
distinguishes itself by family at the head and by version at the tail,
where a plain prefix clip keeps only the half every sibling shares. `k`
descends one column at a time from the current widest label's width down to
`floor` — the loop's own bound rather than a `clearsFloor` call, since every
`k` tried is already at least `floor` and `middleElide` only ever cuts a
label down TO `k`, never past it. The first `k` whose
elision collides ends the ladder outright (`injectiveLevel` fails → the
loop breaks rather than skips this step), since an elision that collides at
`k` collides at every narrower `k` too — the head and tail it keeps are
only ever cut further, never rearranged. `windowColumn.hdrMin()` is the
width of the ladder's last, coarsest accepted level, and `floorW()` — the
term `minTableWidth` charges the column — is `max(pctW, hdrMin)`.

`floor` is `opts.headerFloor`, raised to `headerHardFloor` (2 — the width
of `"5h"`/`"7d"` and of a percentage, the narrowest anything on the table
may ever be spelled) when a surface asks for less. The two surfaces ask for
different floors because their release bars name a window differently: the
MONITOR (`monitorTableOpts`) takes the ladder's own floor, `headerHardFloor`
— its own fallback, `miniAccountText`, never names a scoped window at all
until it has run out, so the ladder is free to spend width on figures
rather than syllables. The PANEL (`candidateTableOpts`) sets `headerFloor:
4` — never below a whole syllable — because its own fallback, `candidateRow`,
always prints a model's name in full, and a header trimmed to two columns
would name a window worse than the layout it replaces.

Once the ladder is built, which LEVEL is in force is one number shared by
every column (`setHeaderLevel`), never a per-column choice — the header
reads at one level of detail, not a mixture. `shrinkTableHeaders` — the
width ladder's rung (a), and the FIRST rung walked — coarsens that shared
level by exactly one step per call, while a column is still wider than its
own figures need, and never past the ladder's last level. It is walked to
exhaustion before any countdown is shed, so every countdown rung below it
always measures against one fixed, already-coarsest header level, never one
still in motion.

**Hard minimums — `pinTableColumns`, `protectedColumn`.** What the table may
never give up is DECLARED before the ladder walks, not guarded after it.
`pinTableColumns` marks three kinds of column as PINNED. Every COUNTED one:
it is the binding column for some row, and the panel's `"counting …"` note
names it, so dropping it would both hide the figure that row is ranked and
decided by and make the header disagree with the note above it. Every column
holding some row's PROTECTED cell — `protectedColumn(cells)` is that row's
BINDING window, or, for a row with no counted cell at all, its HIGHEST
figure. That second case is not a corner: the monitor enumerates on the empty
model axis, so an account whose only windows are per-model ones has nothing
counted anywhere, and the figure that says whether it can serve anything is
the largest of them. And every column some row has RUN OUT in, on the surface
whose own per-row layout states an exhausted window
(`opts.policy.PinExhausted`). Pinning is then closed over LABEL GROUPS: all
the columns of one label, or none. Dropping one occurrence of a repeated
label leaves a row that really does report that model rendering an em dash
under it — a false statement, and the only one the `(label, occurrence)`
column key makes structurally possible.

**A table's EXISTENCE is one comparison — `minTableWidth`.** Whether a
table can be laid out AT ALL, at a given width, is decided before any
layout, by a closed-form floor:

	slot cell + label floor
	  + for each PINNED column: the gutter + max(its figures, its coarsest name)
	  ... or, when a SPAN row asks for more,
	slot cell + label floor + the gutter + the widest span floor

`slotW` is `opts.indent` + the widest slot number (at least 2) +
`tableSlotGap`; the label floor is one column for the bare ellipsis, or none
at all when no row carries a label. `windowColumn.floorW()` is
`max(pctW, hdrMin)` — the column's own figures, or the width of the LAST rung
of its abbreviation ladder, whichever needs more. `minTableWidth(rows, opts)`
is the larger of the two, and `layoutWindowTable` returns `(tableLayout{},
false)` for any width below it — the same `false` `renderWindowTable` and
`pickWindowTable` give whenever no table can be built.

Two properties follow, and both are load-bearing. It READS NO CLOCK: every
countdown is already shed at the floor, so no term of it can move as a reset
comes due, and a table's EXISTENCE cannot change between two frames at one
terminal width. And it is MONOTONE in width, so a terminal that grew never
loses the POSSIBILITY of a table — there is exactly one false→true
transition over any width range. Below `minTableWidth` this is the whole
answer: a surface never attempts to build a table, and its per-row layout
is the render. AT OR ABOVE `minTableWidth`, existence is NECESSARY but no
longer SUFFICIENT — which layout a surface actually draws is a further,
PRICED question, below.

**The priced choice — `pickWindowTable`, `layoutScore`, `releaseBar`,
`fullWidth`.** A union-column table existing is not the same as it being
the better read, and the reason is structural, not a defect in how far it
narrows: its columns are the union ACROSS rows, so every row pays the
gutter and the sub-cell of every OTHER row's windows too — including an em
dash where it reports no such window — while a per-row layout pays only
for what its own row has. On a roster whose accounts report different
scoped models the table can therefore end up stating the same figures
spread over more columns, and buys the room by shedding countdowns a
per-row layout still affords. No reordering of the width ladder's rungs
fixes that; it is the PRICE of column alignment, and it is why the
existence floor above can only ever be a cheap PRE-CHECK — there is no
sense pricing a layout whose own floor already rules it out — never the
whole decision.

`pickWindowTable(rows, width, now, opts, perRow) (windowTable, bool)` is
the single entry point both `candidatesText` (autoview.go) and
`monitorLayout` (widgets.go) call on every render. `now` reaches only the
layout actually DRAWN once the choice is made; the choice itself is priced
without it (`renderClock`, below). `perRow` is a `perRowPricer` —
`func(width int) layoutScore` — the caller's OWN closure over its per-row
layout, able to price it at ANY width, not only the one being rendered:
both callers build their per-row LINES for the current width
unconditionally first, spelled live against `now` (those are exactly the
lines drawn if the table loses), and `perRow` itself prices the identical
rows at `widestClock()` regardless of which width it is asked about
(`candidateRowPriced`/`candidateLabelRowPriced` on the panel,
`miniAccountPriced` on the monitor). `layoutScore{figures, countdowns,
spanChars, identChars}` is what a render actually DISPLAYS on each axis —
the reader's three questions: how used is each window (figures), when does
each free up (countdowns), why can the engine not use this account
(spanChars) — and `identChars`, deliberately excluded from every
comparison below (IDENTITY IS NOT AN AXIS, further down). `pricedText` is
the line builder both the table's `tableLine` and the per-row renderers
share to produce one: every appended run is either CHROME (`.chrome`) — a
gutter, a window's label, a separator, priced on no axis — or a DATUM on
one of the three compared axes (`.figure`, `.countdown`, `.span`/
`.spanWhole`, plus `.identity`/`.identityWhole`/`.identityRun` for the
measured-but-unused fourth). `pricedText.fit` clips the line exactly as
`truncRich` always has and reports only what SURVIVED: a figure or a
countdown counts only when the WHOLE of it is on the line — half a
percentage states nothing — while a span message or an identity cell
counts by the columns of it that made it (`shownContent`), one marker's
width forfeited to the cut mark where it did not fit whole. `layoutScore.
plus` sums two rows' scores, so a whole per-row layout is priced the
identical way one `tableLayout.render` prices a whole table.

SCORING AND DRAWING READ TWO DIFFERENT CLOCKS, and that is what keeps the
CHOICE itself off the clock (`renderClock`, `data.go`). A countdown's
spelling narrows as it ticks — "2h 13m" is four columns wider than "9m" —
so a layout measured against the live clock is a different width on every
frame; harmless while it only decides how much a layout SHOWS, not
harmless when it decides WHICH layout a surface draws, since the panel
would then flip between the table and the per-row layout between frames at
one unchanged terminal width. A PRICED layout (`widestClock`) spells every
countdown at `countdownWidest`, the widest `countdownSpelling` can ever
produce over its whole `float64` domain ("23h 59m") — `countdownSpelling`
bounds `formatDuration`'s otherwise-unbounded day form at `displayResetCap`
(ten days), eliding a farther-out reset as `displayResetOver` (`">9d"`)
rather than spelling it out, so `countdownWidest` is a BOUND rather than an
assumption about which resets this codebase happens to report — whatever the
hour — a `layoutScore`, `fullWidth`, and
therefore the choice between two layouts, are pure functions of the rows,
the width and the surface. A DRAWN layout (`liveClock`) spells every
countdown from the render's actual `now`, so the terminal shows the real
figure and the columns a short countdown frees are spent on real detail.
The drawn layout is never narrower per countdown than the priced one, so
it states at least what it was priced at and usually more — the bar it
cleared is a lower bound, never a promise of exactly that much.

NAIVE SAME-WIDTH DOMINANCE IS NOT MONOTONE, and that is a MEASUREMENT, not
a hypothesis. `layoutScore.atLeast(other)` — `figures >= `, `countdowns >=
`, `spanChars >= `, ALL THREE, nothing summed or exchanged, since the axes
do not convert into one another and no exchange rate between a countdown
and a column of a reason is defensible — compared at the RENDER width
alone lets the two layouts go INCOMPARABLE over a band of widths: the
table ahead on figures, the per-row layout ahead on countdowns, and a
choice that flips inside such a band takes back on one axis what it gives
on another as the terminal WIDENS. On the property corpus the naive
same-width comparison costs three of six figures on a panel exactly ONE
COLUMN WIDER (29 → 30) — precisely the defect "widening a terminal only
ever gives detail back" (I8) exists to forbid.

`pickWindowTable` closes that with a CONSTANT reference rather than a
sharper comparison:

	priced := layoutWindowTable(rows, width, widestClock(), opts)
	here   := perRow(width)
	ref    := here
	if priced.full > width { ref = perRow(priced.full) }
	draw the table iff priced.score.atLeast(releaseBar(here, ref))
	(then re-lay the table out at liveClock(now) for what is actually drawn)

`tableLayout.fullWidth()` (`priced.full`) is the width at which the WINDOW
rows shed no COUNTED data at all — every column present, every countdown
shown, the identity cell at its full desire; only naming is already at its
coarsest there, since a header is priced on no axis and rung (a) is spent
before any of the three that are.

NO SPAN ROW'S MESSAGE LENGTH APPEARS IN `fullWidth`, and that is the
point: it is the reference the release bar is taken at, so anything
charged to it is charged to EVERY account on the surface — sizing it by
the widest whole message would let the LENGTH of one account's reason
text, not even rendered at the widths in question, decide whether every
OTHER account gets the table. The message axis is priced at the render
width instead (below), where both layouts are equally bound by the
terminal, so a message costs nothing but its own row.

`fullWidth` is measured on the PRICED layout, so it inherits the same
guarantee: every countdown it sums is `countdownWidest` wherever a column
shows one at all, never a live remaining time, so a countdown ticking down
cannot move it. `releaseBar(here, ref)` builds the bar the table's own
score must clear:
`ref`'s figures and countdowns — the per-row layout priced at `fullWidth`,
which by the per-row layout's own width-monotonicity can never be less
than what it displays at the actual, narrower render width — combined with
`here`'s span characters, priced at the ACTUAL width, because a span
message is bound by the terminal in BOTH layouts alike and a wider
reference would demand of the table what no layout can show in hand
(`spanIdentW` already guarantees the table's message is never the shorter
of the two at one width, so this clause is a standing check that it never
starts to be, not an active one).

A CONSTANT bar is what restores monotonicity. Both layouts are
individually monotone in the width on their own compared axes (I8), so a
bar that does not move with the render width makes the set of widths at
which the table wins UPWARD CLOSED, and an upward-closed choice between
two monotone layouts is itself monotone on every axis: two widths that
draw the same layout are trivially monotone with each other; at the single
boundary where the choice flips from per-row to table, the table displays
at least the bar, and the bar is the per-row layout's score at `fullWidth
≥` that boundary, which per-row monotonicity makes at least what the
per-row layout displayed one column narrower; and "table below, per-row
above" cannot happen at all — that is what upward closure means.

THE SAME CONSTRUCTION PROVES I13 (below) rather than arguing for it
separately: at or below `fullWidth` the bar already dominates the per-row
layout's actual score at that width — `ref = perRow(fullWidth) ≥
perRow(width)` by the identical per-row monotonicity — so a table that
clears the bar clears the per-row layout too; at or above `fullWidth`,
`ref = here` and the table is stating EVERYTHING the rows contain, which
nothing built from the same rows can ever exceed.

IDENTITY IS NOT AN AXIS. `identChars` — the columns of an account's own
alias or email a layout renders — is measured by the identical machinery
and carried on every `layoutScore`, but neither `atLeast` nor `releaseBar`
reads it (`releaseBar`'s own return value does not even forward it). A
shared table buys its column alignment out of that very cell (rung (e),
below), so weighing identity in the same comparison would refuse the table
at exactly the widths where lining every row's figures up under one
heading is what it is FOR — and the slot number still names the account
for `cswap switch`/`cswap use` either way. This is the one respect in
which the choice does not stay monotone: a surface can show a SHORTER
email at the width where it just switched into table mode than it showed
one column narrower, in the per-row layout it left behind. It is measured
and reported precisely so this can be stated as a documented
NON-GUARANTEE rather than discovered as a surprise — see I8, below.

**The width ladder — NAMING is the cheapest thing on the row, DATA outranks
IDENTITY.** `renderWindowTable`'s own comment states the rungs, re-measured
after every single step so the table gives up only as much as the width
demands:

	(a) the HEADER TEXT, one abbreviation level at a time, all columns together
	(b) countdowns of UNCOUNTED columns, rightmost first
	(c) countdowns of COUNTED non-binding columns, rightmost first
	(d) the BINDING cell's countdown (opts.policy.KeepBindingCountdown)
	(e) the label cell, narrowing toward the bare ellipsis
	(f) the countdown of an EXHAUSTED column (opts.policy.PinExhausted)
	(g) whole LABEL GROUPS, the group the FEWEST rows report going first
	(h) a SPAN row's message, cut with the ellipsis marker, never past its floor

(a) is `shrinkTableHeaders`; (b)–(d) and (f) are one function,
`shedCountdown`, walking the rungs `countdownRung` assigns each column; (g)
is `dropTableGroup`; (h) is `tableLine`'s span branch cutting against
`spanBudget`. Below (g) the width is under `minTableWidth` by construction
and the ladder never arrives there.

NO RUNG'S PLACE IS A MATTER OF TASTE, but (a)'s two neighbors are NOT
placed for the same kind of reason, and only one of the two reasons is a
hard requirement. Both orderings of (a) and (e) were measured against the
monotonicity sweep — header-before-label as built, and label-before-header
as a deliberate trial — and BOTH came back monotone: nothing about
monotonicity alone picks between them, so (a) sitting above (e) is a VALUE
choice, not a forced one. It is the identical INFORMATION-VALUE argument
that places (a) above the countdowns (b)–(d): a NAME is not a MEASUREMENT,
and it is not an IDENTITY either. The header names a column whose figures
are on the screen regardless of how the column is spelled — a reader who
has lost the spelling can usually still tell one of two or three columns
from the figures and their fixed canonical order (`5h`, then `7d`, then
scoped by name) — while the shared label states each row's own identity,
which nothing else on the row restates once it is gone; a countdown is
likewise the only cell that says when a window frees up. With a real model
name ("claude-opus-4-5-20251101") the header term is what makes a column
dear at every ordinary width, so it is spent first: not because narrowing
it costs nothing, but because, cell for cell, it buys the least of
anything else on the row — countdown, label, or column. (e) sits above (g)
because a WINDOW row's cells are the DATA the row exists to show while the
label is only its IDENTITY, and the slot number still identifies the row
once the label is a bare ellipsis. (e) is a single clamp rather than a
re-measuring loop, so a table with far too little room falls through with
the label already pinned at its floor. (f) sits BELOW (e) because an
exhausted window's reset is the one countdown the per-row layout states
unconditionally — worth more than every account's email, and nothing else
buys it. Rungs (a)–(d), (f) and (g) read `cols` alone, so they answer a
WINDOW row's overflow and only a WINDOW row's: no countdown a SPAN row does
not carry can buy that row's message a column.

Each rung is walked to EXHAUSTION before the next begins, which is what
keeps this order monotone as well as forced. (a) stops early only by
FITTING, so a countdown is shed only at a width where the headers are
already spelled at their coarsest — the surviving countdown set at any width
is then a function of that width and one fixed level, never of a level still
in motion. Likewise the label narrows only once (a)–(d) are spent, so
`labelW = clamp(width − K, floor, labelWant)` against a CONSTANT K, and a
column drops only once the label is at its floor. Each quantity the reader
sees is therefore monotone in the width on its own (I8).

**Per-surface policy — `tablePolicy`.** Two of those rungs cannot read the
same way on both surfaces, because the table's release bar is each surface's
OWN per-row fallback and the two fallbacks say different things.
`PinExhausted` is true on the MONITOR, where `miniAccountText` states every
exhausted window unconditionally (`"Fable (!)"`, `"5h 100% (resets 12m)"`),
and false on the PANEL, where `candidateRow` DISCARDS an exhausted uncounted
figure at every width — pinning one there would trade the panel's whole table
away to protect a figure the layout it replaces then throws away.
`KeepBindingCountdown` is true on the PANEL, mirroring `candidateShedSteps`'
final rung, and false on the MONITOR, whose fallback has no such rung.

A SPAN row answers to (e) too, but the reason is a different one — not DATA
outranking IDENTITY within the row, but one row's DATA never outranking
every OTHER row's IDENTITY. The label column is SHARED: every row renders
into the same `labelW`, so a message measured at its own full width would
buy itself columns out of every other account's email — the 71-column
re-login sentinel note, sized that way, would narrow every healthy row's
identity to make room for one unhealthy row's reason. So `tableWidth` weighs
a SPAN row's demand on (e) at `spanFloorWidth` — the stub its message is
GUARANTEED — never at the message's own width, and (e)'s clamp fires on a
span row's behalf only once the terminal cannot hold even that stub.
Above that point the message alone narrows, for free, as `spanBudget`
shrinks with the terminal while `labelW` sits untouched; only once the
message is already pinned at `spanFloor` and the terminal is still too
narrow does (e) begin narrowing the shared label — toward ITS OWN floor, the
bare ellipsis — on the message's behalf. The visible order on a SPAN row is
therefore the message first, down to its own floor, and the shared label
second, down to its own — the reverse of a WINDOW row's label-before-columns
order, because what rung (e) protects there is not this row's own data but
every OTHER row's identity.

**Which column goes — `dropTableGroup`.** A pinned column is on no rung at
all, and pinning is closed over label groups, so every group rung (g) can
reach is droppable whole. Among those, the victim is the group the FEWEST
ROWS report a figure in, ties going to the rightmost in canonical order.
Rightmost-first alone made the table rob the many to spare the one: a model
three accounts reported went before a model one stranger reported, purely
because the stranger's column sorted later. ISOLATION IS UNATTAINABLE for a
shared column — it is bought for everyone or for no one — so which column
goes is the only fairness question a table can actually answer, and the
count is of ACCOUNTS, not of cells: a row reporting two windows of one model
is one account either way.

**The header says when a column went — `tableElision`.** A row's em dash
means "this account reports no such window"; without a marker there would be
nothing anywhere to say that a window it DOES report is not on the grid at
all. So a table that dropped columns ends its header with a muted, dim
`"+N"` — at most two columns, charged to the header line only and printed
only where it fits. Past what two columns can spell it reads `"+9"`, which is
all a marker this size can honestly say.

**The post-conditions — `sound`.** `windowRowsWidth() <= width`, `spansFit()`
and `rowsKeepAFigure()` are checked after the ladder settles, as
POST-CONDITIONS rather than gates: at or above `minTableWidth` the
fully-shed table fits, every span row clears its floor, and every window
row keeps its protected cell, so none of the three is ever false. `sound`
states them as a hard assertion — a `false` return, the same total flip —
so that a change to the pinned sets that makes one of them reachable shows
up as a surface that flips rather than as a table that lies. The property
suite asserts
`ok == (width >= minTableWidth(rows, opts))` over the whole corpus, which is
the proof they never fire; a mutation removing the per-row protected column
makes `rowsKeepAFigure` fire and that assertion catch it.

Label narrowing (e) sits entirely inside the table's own layout machinery
(`layoutWindowTable`, shared by `renderWindowTable`, `priceWindowTable` and
`pickWindowTable`) — neither `candidatesText` nor `monitorLayout` ever sees
a label width or takes any part in narrowing it; each receives only the
finished `windowTable` and the `bool` outcome `pickWindowTable` gives them.

**A SPAN row's floor — `spanFloor`, `spanTokenFloor`, `spanMin`,
`measureSpans`, `spanFloorWidth`, `spansFit`.** A SPAN row (`tableRow.span()`)
has one cell of content, its whole `Span` message, and the table's layout
machinery protects a minimum of it the way `PinExhausted` protects an
exhausted WINDOW column. `spanFloor` treats two kinds of message
differently. A SENTENCE — a classification word and then the detail —
keeps its whole first word plus `footerEllipse`'s width, or the whole
message when that is shorter: the message's classifying first word —
"quarantined", "re-login", "usage" — is the reason the row is on the table
at all, and a cut landing inside it ("quarantin…") would state nothing a
reader could act on, so the floor never falls inside that word. A single
TOKEN — a message with no space at all, which is what `sentinelLabel`
prints for a sentinel state absent from `sentinelNotes`, the usage store's
own diagnostic identifier verbatim — has no classification word to keep, so
`spanFloor` may cut it down to `spanTokenFloor` (12 columns, the width the
widest PHRASED first word in this codebase already demands, "quarantined
…"): a prefix of a diagnostic identifier identifies it as well as anything
short of the whole does, and bounding it here keeps the width this
package's own choice rather than one a store-supplied string makes on its
behalf — the alternative, rewording the raw state behind a word of this
package's own, was rejected because it would change what `cswap list`, the
account card and the watch and switch screens print to answer a question
only the narrow table asks.

`measureSpans` walks every SPAN row once and returns `tableSpans{any,
floor}`: whether the table carries any SPAN row, and the widest FLOOR among
them — the ladder reasons about a table's SPAN rows as one combined demand,
not per row. The LADDER asks only for the floor: a span message is fitted
to whatever the row has left (rung (e)), and the only width it may ever
demand OF THE SHARED LABEL CELL there is its floor; the full message plays
no part in sizing any cell, and no part in the PRICING either (`fullWidth`,
below) — a span row's length is answered where it is rendered, never where
the reference width is located. `measureSpans` takes each floor through
`spanMin`, which bounds it by `spanHardCap` (24). That cap is a documented
backstop and nothing else: every message this codebase can produce, a
sentence or a token, has a floor at or under `spanTokenFloor`, well inside
the cap, and a standing test proves so. A floor that reached the cap would
be a DATA bug — a store-supplied string setting every account's identity
width — and `spanTokenFloor` is what rules it out without rewording what
the store wrote.

`tableWidth` reads BOTH row shapes and returns the wider:
`windowRowsWidth()`, and `spanFloorWidth()` — the slot and label cells, then,
behind one `tableGutter`, `sp.floor`, never a SPAN row's message at full
width. Rung (e)'s single clamp reads this combined width, so it narrows
`labelW` on a SPAN row's behalf only down to the point that guarantees the
floor, never further — past that point the row's own message absorbs the
narrowing instead (above). `spansFit(width)` is vacuously true when the table
carries no SPAN row (`!sp.any`), else whether `spanBudget(width, slotW,
labelW)` (`width` less `slotW`, `labelW` and one `tableGutter`) reaches at
least `sp.floor`; `spanBudget` already falls below any non-negative floor once
the identity cells alone overflow `width`, so one comparison covers both a
too-narrow label and a message too long for what is left of it. It is a
POST-CONDITION, not a gate: `minTableWidth` already charges the widest span
floor, so wherever the table renders it is satisfied by construction. This is
the LADDER's use of `spanBudget` — deciding how far the SHARED `labelW` may
narrow — and it is the only place `spanBudget` is ever called against that
shared width.

`tableLine`'s span branch calls `spanBudget` a second way, and this is where
the DRAWN message states more than the ladder's guarantee requires. The
message is drawn starting right after THIS row's OWN label — `clipText(r.Span,
spanBudget(width, slotW, rtWidth(label)))` in `r.SpanFg`, where `label` is
the row's own (already-clipped) label, not the padded-out shared column — so
it has nothing to align with and pays nothing for a wider label two rows
down. A row lays no figure into any column, so charging it for the table's
widest label would make it state LESS than the per-row layout it replaces
(`candidateLabelRow` / `miniAccountText` each give the message the whole
rest of their own line); never-less-than-the-fallback outranks column
alignment, so two SPAN rows may begin their messages at different columns
from one another when their own labels differ in width. `spansFit`'s
guarantee is what makes this safe without `tableLine` re-checking the floor
itself: a row's own label is never wider than the shared `labelW` the ladder
measured, so the shared floor is a LOWER bound on every row's real budget,
and a row whose own label is narrower than the widest simply gets more room
than the ladder promised, never less. `spanBudget`'s baseline here is NOT the
shared `slotW+labelW+tableGutter` offset `windowRowsWidth` measures its first
column from — it is `slotW` plus THIS row's own label — so a SPAN row's
message begins at the same column a WINDOW row's first cell would only on a
roster where the row's own label happens to be the table's widest
(`TestWindowTableSpanStartsAfterItsOwnLabel`); on any other roster a
shorter-labelled SPAN row's message begins earlier and states more of its
reason than the shared floor alone guarantees, a direct consequence of the
lower-bound relationship above, never a violation of it. The message shrinks
well before `labelW` does: since rung (e) leaves the SHARED `labelW`
untouched across the whole band of widths wide enough for the floor alone, a
SPAN row's message clips steadily as the terminal narrows while every OTHER
row's email stays full, and only once the message is pinned at its own
`spanFloor` does the shared label begin to give ground, toward its own
floor in turn (`TestWindowTableSpanPrecedence`). A message that already
fits its budget renders whole, with no ellipsis at all; a message the row
must cut carries `r.SpanFg` — its own color — on the trailing ellipsis,
never `truncRich`'s `colMuted` marker (`TestWindowTableSpanRowFitsWidth`).

**Total-flip fallback.** The choice is still not a per-row signal —
`pickWindowTable` is called once per surface, over every row that surface
would show, and its one `bool` verdict (existence AND `score.atLeast
(releaseBar(here, ref))`, above) covers the whole set. Both call sites
treat it as total: `candidatesText` builds every `ordered
[]candidateEntry` through `candidateEntry.rowPriced` FIRST,
unconditionally — summing the results into `here`, the score of the lines
it draws if the table loses — then wraps `here` (and a re-render at any
other width `pickWindowTable` asks for) in a `perRowPricer` closure and
hands the whole row set to `pickWindowTable`, drawing the table's `Header`
(when it has any segments — `len(table.Header.segs) > 0`; a table of
nothing but SPAN rows has no columns and so no header, per
`tableColumns`) and every `table.Lines` entry when it wins, or walking the
already-built per-row lines — `candidateLabelRowPriced`/
`candidateRowPriced` under their unpriced aliases `candidateLabelRow`/
`candidateRow` — when it does not; `monitorLayout` (below) does the
analogous thing over `miniAccountPriced`. There is no width at which one
row renders through the table while its neighbor renders through the
per-row shape: the same verdict decides every row's layout for that
render. The point below which no table is even attempted is
`minTableWidth(rows, opts)` (above), so IT moves with the row set — more
PINNED columns, longer labels, a longer reason, or a wider slot number all
push it out — but it is a FLOOR on where the table can start winning, not
the width at which it does: at or above it, the actual point where the
table first clears `releaseBar` depends on how the per-row layout's own
score grows with width too, and can sit anywhere from `minTableWidth`
upward, though never later than `fullWidth` (above `fullWidth` the table
states everything the rows contain and nothing beats that). It can differ
between the panel and the monitor for the identical snapshot for the same
reason it always could — the two surfaces' own row sets, PINNED columns
and labels differ even when the underlying accounts are the same — and
additionally because their two release-bar layouts (`candidateRow` vs
`miniAccountText`) price differently against the identical table. Both
surfaces measure against their content budget IN FULL: `monitorLayout`
treats its `width` parameter as the monitor's whole content budget — the same
terminal width `dashboard.go` hands every other block, with no internal
margin subtracted — exactly as the panel measures against its own full inner
width. Neither surface reserves a margin for a frame that does not exist:
nothing draws a border or margin around either block's lines, and the render
path (`clipRichLines`) already holds every block to the width it is given,
so a reserved margin buys nothing but costs real columns per line and,
through the flip, whole columns of the table.

**The per-row fallback layout.** This is what a surface renders whenever
the priced choice (above) does not draw the table — whether because no
table exists at this width at all (`pickWindowTable`'s `bool` is `false`
before it ever reaches the pricing) or because one exists but does not
clear `releaseBar` — and it is ALSO what the panel builds unconditionally,
on every render, to have a `perRowPricer` to hand `pickWindowTable` in the
first place: the layout itself, and its own width discipline, are
independent of the table, and every row reports what it displays as it
builds (`candidateRowPriced`/`candidateLabelRowPriced`; `candidateRow`/
`candidateLabelRow` are thin wrappers that discard the score for a caller
that only wants the line). Every line the panel emits in this mode — the
`"Next best · counting ..."` header (rendered whether or not a table was
even priced; it carries no window cells to shed either way and no axis to
price), a readable usage row (`candidateRow`/`candidateRowPriced`), a
quarantined/sentinel/usage-unknown row (`candidateLabelRow`/
`candidateLabelRowPriced`, one function for all three), and the
`"no other switchable accounts"` empty-state line — must never wrap
regardless of terminal width. `candidatesText` takes the same inner width
`accountsPanelText` already receives from `view` (`m.width`, defaulted the
same way, `width <= 0` falling back to 80), and each row shape fits its own
body to that width before render. The header runs straight through
`truncRich`; every row below it — a readable usage row, a label row, and
the empty-state line — runs its fitted body through `truncRich` via the
shared `candidateRowText` (or its priced sibling `pricedRowText`, below).
The table's own `Header` and `Lines` route through the identical
`candidateRowText` when the table WINS the price comparison, so both
layouts share the one row-break mechanism regardless of which one a given
render uses.

The ellipsis falls in a different place for each row shape:

- A readable usage row sheds one reduction per re-measure, down the rungs
  of `candidateShedSteps`: the countdowns of its uncounted windows, those
  windows, the countdowns of its counted non-binding windows, those
  windows, and the binding window's own countdown — rightmost first within
  each rung — after which the email clips down to a bare ellipsis. A
  countdown is supporting detail, so it always precedes the cell carrying
  it, and a whole class precedes the next more informative one. The binding
  window's label and percentage are on no rung at all: they are the row's
  ranking key and the figure the engine's own pick agrees with, and they
  survive every reduction.
- A quarantined, sentinel, or usage-unknown row carries no window cells to
  shed, so `candidateLabelRow` narrows it in a different order: the slot
  number always survives; the email clips first, down to a bare ellipsis;
  only once the email is fully clipped and the row still does not fit does
  the label itself lose its tail to an ellipsis. The label's own wording is
  truncated, never reworded — the reason a row sits on the panel at all is
  the last thing given up.
- The header and the empty-state line carry no cells or label to shed —
  each is one run of muted text — and clip as a whole line with a trailing
  ellipsis when the terminal is narrower than the text itself.

A row that still overflows after its own shape-specific narrowing truncates
as a whole line via the shared `truncRich` guard rather than wrap,
consistent with `view`'s pinned-chrome layout, where no panel line is
allowed to push the scrollable event log around.

**Why every row below the header routes through `candidateRowText`.**
`pricedRowText` gives a `pricedText` body the identical row break and fit
and additionally reports the `layoutScore` that fit left standing —
`candidateLabelRowPriced` builds on it directly; `candidateRowPriced` fits
its own body through `pricedText.fit` first (so the row's OWN shed ladder
runs before the row break is prepended) and then wraps the result the same
way. Each of those rows' fitted body picks up its leading row break there, and the
break is appended as its OWN unstyled segment ahead of the styled body
rather than folded into the body's first colored segment (the header needs
no such break — it opens the panel). `richText.render` styles each segment
independently, and lipgloss's left-align padding stretches every rendered
line out to the widest line in the block; a styled segment whose text
starts with a newline would have that blank leading line padded out to the
panel's full width, and the padding lands at the END of the PRECEDING row,
not the row the segment belongs to — so a row that individually fits its
own width could still push the row ABOVE it past the terminal width and
wrap. Routing every such row through one function that keeps the break
unstyled is what makes the never-wrap contract hold across the whole
rendered panel at once, not merely line-by-line in isolation.

**The dashboard accounts monitor (`internal/tui/widgets.go`).**
`accountsPanelText` and `accountsMonitorCapped` both draw their content from
`monitorLayout(snap, width, showMinis, threshold, now, allowTable)`, the one
place every caller builds a monitor's blocks. `accountsPanelText` is
`monitorPanelText(..., allowTable: true)`, the unbudgeted caller that
always wants the table when it fits. `accountsMonitorCapped`, the budgeted
caller, reaches `monitorLayout` through `fitMonitor` and `cappedMonitor`
(below) with `allowTable` either way, so it alone can ask for the table's
column layout to be skipped even where it would otherwise fit.
`monitorRow(acc reporting.AccountSnapshot) tableRow` projects one non-active
account: `Slot` and `Label` (`miniLabelCell` — the alias form, `[tag]`, and
the `(disabled)` marker in the warning color — shared with `miniAccountText`
byte-for-byte, not just in effect), `Windows` from
`candidateWindows(acc.Usage.LastGood, nil)` — the `nil` model list is
deliberate: the monitor's counted axis is always the bare `5h`/`7d` pair,
never `autoswitch.model`, and passing `nil` reproduces that axis through the
same projection the panel uses for its own configured one, rather than a
second axis implementation — or, for a sentinel or a slot with no windows at
all, a SPAN row carrying `sentinelLabel` / `"usage unknown"`. It takes no
clock, and neither does the panel's projection: a row carries the raw
`ResetsAt`, and the hour enters only where a layout SPELLS a countdown
(`renderClock`) — which is what lets the same rows be priced off the clock
and drawn against it. Whenever `showMinis`, `monitorLayout`
builds `miniAccountPriced` for every non-active account first, summing the
result into `here`: this is both what the monitor draws when the table
loses (or is disallowed) and the score its `perRowPricer` closure returns
when asked to price the render width, so it is built whether or not a
table is even attempted, eagerly rather than lazily, since it is itself
half of the bar the table is priced against.
Only when `allowTable` too does `monitorLayout` additionally collect this
row set into `monitorRow`s and hand both it and the `perRowPricer` closure
to `pickWindowTable` ONCE per render; `tabled` is set — and the table
drawn — only when that call reports `true` (a table exists AND its score
clears `releaseBar(here, ref)`, `ref` being the SAME closure re-run at the
table's own `fullWidth` when that is wider than the render — above;
`monitorTableOpts`'s `PinExhausted: true` policy is most of why this
comparison is close to a formality on this surface: see I13, below). So
the column layout, when it is used at all, is one priced decision for the
whole monitor, not one per visible fragment of it; only the TABLE's own
build is skipped when `allowTable` is false, which is the height cap's own
saving (below) — the per-row layout is needed there regardless, since it
is what the height cap's own `allowTable=false` pass renders.

`monitorLayout` returns `[][]richText`, one GROUP per account, so its
caller can admit or drop a whole account atomically: the active account is
a group of one (`accountCardText`, its own full card); a non-active account
is a group of one `miniAccountText` line when the table does not fit or is
disallowed (`!tabled`), or, when it fits and is allowed, a group of one
table line — except the first such group in snapshot order, which is two:
the table's `Header` prepended ahead of that account's own line.
`monitorPanelText` flattens `monitorLayout`'s groups back into the flat
sequence `joinBlocks` already knows how to breathe (a blank line around a
multi-line block, a single line between two one-liners); `cappedMonitor`
instead walks `monitorLayout`'s groups directly so its height cap admits or
rejects a header together with the row under it, never one without the
other — which is what makes both halves of that contract true at once: the
monitor never shows a header row with nothing under it, and never drops the
header while rows below it remain. A pathological one-line budget can
still trim that first group's own two lines down to just the header once
it has been flattened and re-split; `cappedMonitor` special-cases exactly
that (`len(lines) == 1 && lines[0] == header`) and substitutes the row the
header was standing in front of, so even a one-line monitor shows an
account, never a bare column heading.

**The height cap is a SECOND, independent price, layered on top of the
first.** `layoutScore.atLeast` (above) has already decided, inside
`monitorLayout` itself, whether a render wants the table at its full
content width; `accountsMonitorCapped` prices the outcome of THAT decision
again, under a fixed LINE budget, and can still veto it. The axis differs
too: `layoutScore` counts figures/countdowns/span characters at unlimited
height, `monitorFit` counts ACCOUNTS at a limited one. The table's column
header spends a line the monitor's per-row shape does not, and at a tight
budget a line is an account, so `accountsMonitorCapped` does not treat the
header as a fixed cost to route around — it prices the SAME budget in both
layouts and keeps whichever shows more. `monitorFit{lines []string, shown int, indicated bool}` is what
one budget buys in one layout: the lines to print, how many accounts are on
them, and whether the muted "· N more accounts" note survives (`indicated`,
vacuously `true` when nothing is elided). `monitorFit.beats(other)` is
`f.shown > other.shown` when the counts differ, else `f.indicated &&
!other.indicated` — a tie on both shown AND indicated favors `other`, so a
genuine tie keeps whichever layout the caller priced first rather than
switching for no gain.

`fitMonitor(snap, width, threshold, now, budget, allowTable)` renders
`monitorPanelText(snap, width, true, threshold, now, allowTable)` whole
first: a monitor that already fits within `budget` is never capped at all
(`shown == monitorAccounts(snap)`, `indicated` trivially `true`), which is
where the header's line can cost an account, since the per-row layout of
the identical monitor is one line shorter. Only when it does not fit does
`fitMonitor` call `cappedMonitor(snap, width, threshold, now, budget,
allowTable) monitorFit`: it walks `monitorLayout`'s groups, admitting whole
accounts (the header riding with the first TABLE row's group, above) until
the next one would push the joined block past `budget-1`, reserving that
line for the note, and rescues a budget that clips the always-shown first
account down to a bare header (`len(lines) == 1 && lines[0] == header`) by
substituting that account's own row. Its `monitorFit{lines, shown,
indicated}` return lets a caller comparing two attempts read off accounts
shown, not just whether the note survived.

`accountsMonitorCapped` runs `fitMonitor` in BOTH layouts at the same
budget, unconditionally — the table layout (`allowTable=true`) as `tabled`,
the per-row layout (`allowTable=false`) as `perRow` — and returns
`perRow.lines` exactly when `perRow.beats(tabled)`: strictly more accounts
fit without the header's line, or the same count of accounts with the note
surviving where the table's own attempt lost it to the header's cost.
There is no shortcut for a monitor that already fits whole: `fitMonitor`'s
own early return already gives `tabled` and `perRow` the same maximal
`shown` and `indicated: true` in that case, so `beats` naturally prefers
`tabled` (a tie keeps the first-priced layout) without a caller needing to
special-case it. Every other outcome keeps `tabled`, header and all —
including a budget too tight for either layout to keep the note where both
also show the same number of accounts, which is where the table's own
lone-header rescue (above) is what a one-line monitor ends up showing.

Because `monitorLayout` walks `snap.Accounts` in its existing (roster)
order and only ever substitutes CONTENT, never POSITION, the active
account's card renders wherever the active account sits in that order — the
table can end up visually split across the card when the active account is
not first, its two halves sharing column widths from the one
`pickWindowTable` call that built them together. The split is a property
of `monitorLayout`'s ordering; the table only makes the shared column
alignment across the split visible.

The monitor's own fallback, reached whenever `pickWindowTable` reports
`false` for the whole non-active set — no table exists, or one exists but
does not clear `releaseBar` against the minis — is `miniAccountText` — the
`5h`/`7d`-only, reset-shown-only-at-100%, scoped-window-shown-only-at-100%
shape spec 09§5.5 describes, narrower than the panel's own fallback
(`candidateRow`, which states every window and its live countdown at any
percentage). A terminal too narrow for the shared table loses the wide
view on this surface; it does not gain one it never had.

`miniAccountPriced(acc, width, clk renderClock)` (and its unpriced wrapper
`miniAccountText`, which fixes `clk` to `liveClock(now)`) takes a WIDTH and
fits its finished line through `pricedText.fit`/`truncRich`, so the per-row
layout `pickWindowTable` prices — at the render width, and again at
`fullWidth` through the same `perRowPricer` closure — holds itself to the
terminal at every width either comparison is made. `clk` is the same
DRAWING/PRICING split every layout on this surface makes (`renderClock`,
above): the line `monitorLayout` draws spells its countdowns live
(`liveClock(now)`), while the score it hands `pickWindowTable` as the
release bar spells them at `widestClock()`, so the bar this surface holds
the table to reads no clock.
Its windows come from `candidateWindows(acc.Usage.LastGood, nil)` —
the one projection every surface reads — rather than the stored map
directly, so a window `oauth`'s numeric guard drops (`pctFloat` rejects only
NaN and ±Inf, a window with neither compares against nothing and gates
nothing; a NEGATIVE measurement is not dropped — it compares fine, is not a
width hazard, and is a figure `cswap list --json` has always reported, so
the projection passes it through unchanged) never renders on the fallback as
a figure the table correctly omits: the two surfaces agree about which
windows an account has.

`monitorLayout` fits every block it returns through `clipRichLines(t, width)`
— `truncRich` applied per LINE, since the account card and the joined monitor
build their own row breaks and a single-line truncation would cut everything
after the first one away. That is the same last-resort guard
`candidateRowText` gives the panel's rows, and it is what holds
`accountCardText`, whose bar rows are laid out from their content rather than
bounded by the width they are handed, to the terminal. `monitorLayout` does
not build a table when the caller disallows one (`allowTable=false`, which
the height cap asks for on every frame) — a saving, since the height cap
prices the same monitor in both layouts on every render.

### What the shared table guarantees, and what it cannot

The layout is held to seventeen properties, each stated as a predicate over
(roster, surface, width, `now`) and swept deterministically over a corpus of
78 rosters × both surfaces × widths 1..160, plus four large rosters at a
reduced width set (`internal/tui/table_props_test.go`, generator in
`internal/tui/rosterspec_test.go`). Measurement is on the RENDERED lines with
ANSI stripped, never on `plain()`: `richText.render` styles each segment on
its own and lipgloss pads the empty first line of a styled segment carrying a
newline, so `plain()` cannot see the columns the terminal receives. Emphasis
is the one exception and is compared by struct equality on `seg.Style`.

- **I1 never-wrap.** No rendered line of the table exceeds its width or
  carries a `"\n"`, at any width ≥ 1 — asserted on the renderer's own output,
  never through `candidatesText`, whose `truncRich` backstop would mask an
  overflow the monitor emits raw. Separately end-to-end, including BELOW the
  flip and including the active account card.
- **I2 EXISTENCE AND THE CHOICE ARE BOTH PURE, TIME-INDEPENDENT FUNCTIONS OF
  (ROWS, WIDTH, OPTS); ONLY THE DRAWN TEXT READS `now`.** `renderWindowTable`'s
  `ok` (`priceWindowTable`'s degenerate case) is exactly `width >=
  minTableWidth(rows, opts)`: the floor does not read `now`; `ok` is
  unchanged as `now` sweeps 14 days at fixed width; exactly one false→true
  transition over widths 1..300; `renderWindowTable(nil, …)` is
  `(windowTable{}, true)`. WHICH layout a surface actually draws is
  `pickWindowTable`'s separate verdict — existence AND
  `score.atLeast(releaseBar(here, ref))` — and comparing the two layouts at
  the render width alone is measurably NOT monotone in WIDTH either
  (`releaseBar`'s own doc comment: three of six figures lost on a panel one
  column WIDER, 29 → 30, under that comparison); `releaseBar`'s constant
  reference — the per-row layout's score at `fullWidth` rather than at the
  render width — is what restores single-transition, the set of widths at
  which the table wins being proven UPWARD CLOSED (`releaseBar`'s
  three-case argument, above). The SAME verdict is ALSO single-transition
  in `now` at fixed width, and this is a separate, explicit result rather
  than a corollary: `score`, `here` and `ref` are every one of them priced
  at `widestClock()`, which spells a countdown at `countdownWidest`
  wherever a column shows one at all rather than at its live remaining
  time, so the boundary width itself is a pure function of the rows, the
  width ladder and the surface (`renderClock`, `data.go`). Swept a
  fortnight at six-hour steps, every roster's boundary is the identical
  width at every clock reading — drift zero, not merely drift bounded
  (`TestChoiceIsClockFree`); scoring the two layouts on the text they would
  actually DRAW instead of at `widestClock` makes a boundary travel up to
  19 columns over the same fortnight, parking a terminal inside the
  travelled band in a layout that flips, and loses figures, with no
  resize. The layout actually DRAWN once the choice is made still reads
  `now` live, as it must to show the real countdown, but this cannot move
  the choice: a live spelling is never wider than the `countdownWidest` it
  was priced at (`TestCountdownsAreNeverWiderThanTheyArePriced`), so the
  drawn table states at least what cleared the bar and often more
  (`TestTheDrawnTableStatesAtLeastWhatItWasPricedAt`) — the bar is a lower
  bound on the terminal, never a promise of exactly that much.
- **I3 binding survival.** Every WINDOW row renders its BINDING cell's exact
  percentage, in exactly one bold segment, at every width. A row with no
  counted cell renders its highest-valued cell instead.
- **I4 no row renders as only em dashes.**
- **I5 a counted column is never dropped**, so the header and the panel's
  `"counting …"` note always agree.
- **I6 exhausted visibility, PER SURFACE** — see below.
- **I7 every span row states its reason**, its first word whole; and every
  message the codebase can produce has `spanFloor ≤ spanHardCap`, so the cap
  is provably a no-op.
- **I8 monotonicity**, four flavours over adjacent widths. Three are DATA
  axes and hold UNCONDITIONALLY, across any width including one at which the
  priced choice flips between layouts: FIGURES (the (row, column identity,
  percentage) set at W is a subset of that at W+1), NAMING (no column's
  header gets finer as the terminal narrows), SPAN (no message grows as the
  terminal narrows) — these are exactly `layoutScore`'s three compared axes,
  and `atLeast` never draws a table that regresses on one of them relative to
  the layout it replaces. IDENTITY (each row's label at W is a prefix of its
  label at W+1) holds WITHIN one continuously-drawn layout exactly as before,
  but is a DOCUMENTED NON-GUARANTEE at a width where the choice ITSELF flips
  between the table and a per-row layout: `identChars` is measured on every
  `layoutScore` but `atLeast` never reads it (above), precisely so the table
  is never refused at the width it earns its columns — a surface may
  therefore show a SHORTER label at the width where it switches into table
  mode than it showed one column narrower.
- **I9 scoped isolation, in the only form achievable.** With the column set,
  every column width, the abbreviation level and `labelW` held fixed, each
  rendered row is a function of that row's own data alone: move one
  percentage by one point and every other row and the header are
  BYTE-IDENTICAL at every width.
- **I10 drop fairness.** A column is dropped only when no row's protected set
  holds it, and among droppable LABEL GROUPS the victim is one the fewest
  rows report.
- **I11 column identity and order.** Permuting the rows leaves the header
  byte-identical; two same-labelled windows on one row occupy two columns and
  both figures render.
- **I12 attribution.** A percentage under a column is exactly that row's
  window at (label, occurrence); an em dash means the row reports no such
  window; a label group is present in full or absent in full; abbreviated
  headers are injective over the table's distinct labels.
- **I13 never less than the per-row layout — unconditional, no surface
  exception.** `pickWindowTable`'s `score.atLeast(releaseBar(here, ref))`
  is the drawing condition, not a post-hoc measurement of one: on BOTH
  surfaces the table renders only where its `figures` and `countdowns` are
  each no fewer than the per-row layout's at `fullWidth` (which per-row
  monotonicity makes no fewer than at the render width itself) and its
  `spanChars` no fewer than the per-row layout's AT THE RENDER WIDTH — see
  below for what this replaced, and for what identity, the one axis
  excluded from the comparison, does not inherit from it.
- **I14 the newline boundary.** `table.go` emits no `"\n"`; `Span` and every
  `Label` segment are normalised newline-free at row construction.
- **I15 no over-reserve.** `minTableWidth` for each corpus roster matches a
  recorded baseline exactly (`tableFirstFitBaseline`, `table_props_test.go`)
  and never exceeds the width recorded there.
- **I16 emphasis is width-independent.** The six style rules hold at every
  width; clipping never changes a surviving segment's style.
- **I17 height-cap baseline.** Over widths {24, 40, 60, 80, 120} × budgets
  1..14, the accounts shown and whether the "· N more accounts" indicator
  survives match a recorded baseline (`monitorCapBaseline`,
  `table_props_test.go`) exactly.

**I6 remains PER SURFACE — a statement about what one CHOSEN table's own
ladder pins, orthogonal to I13's fix below.** On the MONITOR it holds
unconditionally, and structurally: `miniAccountText` names `5h`, `7d` and a
scoped window only once it has run out, and every one of those columns is
PINNED there (`monitorTableOpts.policy.PinExhausted`), so a table drawn on
this surface always states them. On the PANEL the guarantee is explicitly
NOT made: `candidateTableOpts.policy.PinExhausted` is `false`, because the panel's own
release bar (`candidateRow`/`candidateRowPriced`) DISCARDS an exhausted
uncounted figure at every width too — pinning one in the table would spend
the whole comparison protecting a figure the release bar itself does not
guarantee. This is unaffected by the priced choice: it is a fact about what
ONE layout's own ladder keeps, not about which of two layouts a render
draws.

**I13 holds with no per-surface exception — the priced choice is what
closes it, not a sharper shed order.** A bare existence threshold — "the
table exists" and "the table is drawn" as the same test — cannot make I13
hold unconditionally, and the reason is structural: the table's width is
the UNION over rows; `candidateRow`'s is one row's own cells. Six accounts
each reporting `5h`, `7d` and ONE distinct model make eight columns
costing 53 columns of terminal, while `candidateRow` states any one of
those accounts' three figures in 37 — so across [37, 52] a table that
merely EXISTS states strictly less than its own release bar, whatever the
shed order sheds first. No reordering of the width ladder closes that band
while existence and drawing are the same test: closing it at runtime would
require the surface to be a table at 20, a per-row layout at 40 and a
table again at 53 — two transitions, which I2's single false→true
transition forbids outright — and the per-row layout's own figure set at a
fixed width MOVES as a countdown shortens, so an extra transition would
read the clock.

A COMPARISON PRICED AT THE RENDER WIDTH ALONE IS NOT THE FIX EITHER, and
that is a MEASUREMENT, not an assumption. `layoutScore`s compared at the
render width alone correctly report the table `false` over [37, 52], but
the SAME comparison, swept across every width, is not itself monotone —
the property corpus catches it costing three of six figures on a panel
exactly ONE COLUMN WIDER (29 → 30), because the table and the per-row
layout are each individually monotone but at DIFFERENT rates, and a
same-width comparison between two such curves can flip against a widening
terminal. `releaseBar` is what the comparison must be priced against
instead: it turns "does the table state at least as much" from an
argument about the render into a condition priced against a CONSTANT —
the per-row layout's score at `fullWidth` — so the set of widths at which
the table wins is PROVEN upward closed rather than merely observed to look
that way on one corpus. Over [37, 52] the table still loses exactly as a
render-width comparison has it lose — `releaseBar` does not change WHETHER
the table loses there, only guarantees the loss is confined to one
contiguous band rather than scattered — so that band is where the surface
renders per-row, on both surfaces, unconditionally (I13, above). WHY a
table can lose there at all is untouched by the pricing: its columns are
the union across rows, so every row still pays for every other row's
windows (`layoutScore`'s own doc comment, above); the pricing does not
eliminate that structural cost, it guarantees only that the cost is never
passed to the reader as a shortfall, or as a flicker as the terminal is
resized.

**General isolation is unattainable, stated plainly — and the priced choice
makes the DEPENDENCE it names strictly larger, never smaller.** A
shared-column table buys a column for every row or for none, so one
account's window can still cost another account a figure; the per-row
victim rule (`dropTableGroup`) only reduces the magnitude, never eliminates
it — I9 and I10 remain the honest, testable replacements for isolation
within a chosen table. But the choice ITSELF is also a function of the
whole roster, and in TWO ways at once: `candidatesText` and `monitorLayout`
sum every row's per-row score into one `here` total before pricing it
against the table's, so a mutation to one account that changes what its
OWN row displays (adding a figure, losing a countdown) can move that sum
past or below the `releaseBar` line and flip which LAYOUT every OTHER row
on the surface is drawn through — a table row into a per-row line or back,
for accounts the mutation never touched; and the table's own `fullWidth`,
the reference the bar is priced at, is itself a function of every row's
columns and countdowns, so the same mutation can also move WHERE (`ref`)
the per-row layout is re-priced. I13's unconditional guarantee (above) is
what bounds the consequence regardless: whichever layout a mutation
elsewhere tips the surface into, every row still states no fewer figures,
countdowns or span characters than its own release bar would at that
width.

**The corpus's EXISTENCE-first-fit widths (`tableFirstFitBaseline`).** This
baseline is `minTableWidth`'s own value — the pre-check's floor (above),
UNCHANGED by the priced choice — not the width at which a table is
necessarily DRAWN. The narrowest terminal at which a table can EXIST for
each corpus roster, panel then monitor: `real/scoped` with a configured
axis 29 / 15; `real/dup` 41; `real/six` 72; `real/exhausted` 17 and 27;
`real/scopedonly` monitor 25; a twelve-account real-model monitor 34; a
thirty-account `all`-axis panel 81. Two properties account for most of the
headroom a wide roster gets: a column costs what its figures cost rather
than what its header spells (`measureColumns`, `headerLadders`), and
existence is the single closed-form comparison `minTableWidth` computes
before any layout runs. Where the panel's own release bar still states
more than a just-barely-existing table at one of these widths, the priced
choice draws the per-row layout instead, so the width at which the panel
actually STARTS SHOWING a table can sit above this baseline; I13 is the
guarantee that when it does, the reader has lost nothing by the wait.

## A19. `store.RotationEligible` — one owner for rotation eligibility; two audited limitations

**One predicate, four call sites across three files, one inlined
derivation.** `store.RotationEligible(data, num)` — `AccountIsSwitchable(num)
&& !disabledFromData(data, num)` — is the single expression of "eligible to
rotate onto by number alone." A nil `data` (roster absent or unreadable)
makes it return false for every slot rather than falling through to
`AccountIsSwitchable` alone; the predicate fails closed, never reporting a
disabled slot eligible because its disabled flag could not be read. Four
`s.RotationEligible(` call sites, across three files, call it directly, so
none can compile an inline AND that has drifted from the predicate's own
body: `store.SwitchableAccountNumbers` (`internal/store/identity.go`),
`switching.selectBestSwitchable` (`internal/switching/strategies.go`), and
`switching.switchFreshMachine`'s two decisions
(`internal/switching/switch.go`) — detailed below.
`reporting.Snapshot` (`internal/reporting/snapshot.go`)
is a further, deliberate surface that does NOT call `store.RotationEligible`:
the `RotationEligible` field of the `AccountSnapshot` it builds comes from a
package-level helper local to `reporting`, `rotationEligible(data,
switchable, disabled)` — `data != nil && switchable && !disabled`, the same
fail-closed shape as the owner's, over the `Switchable` and `Disabled` values
`Snapshot` already has in hand, to avoid a second per-account credential and
config read inside the deliberately one-pass snapshot. The rationale is
stated in the doc comment on `rotationEligible` itself, immediately below
`Snapshot` in the same file, not inside `Snapshot`'s own body. That surface
is guarded by a runtime parity test instead —
`TestSnapshot_RotationEligible`
(`internal/reporting/snapshot_test.go`), which compares the snapshot's
eligible set against `store.SwitchableAccountNumbers` — not by the compiler.
Naming and defining the rule once is not style: a divergence between an
inline AND and the engine's own rule is exactly what A18 records — the TUI
candidates panel filtered on `Switchable` alone, so a disabled account with
stored credentials could rank at the top of a display the engine could never
act on. The shared definition removes that class of divergence at compile
time for its four call sites; the snapshot's inline copy remains a named,
test-guarded duplication by design, not an oversight.

**The boundary.** `RotationEligible` is necessary but NOT sufficient for the
auto engine to select a slot. The engine additionally excludes the current
account (it cannot switch onto itself), quarantined slots
(`autoswitch_state.json`, A18), and API-key slots unless
`autoswitch.includeApiKeyAccounts` is set. A `RotationEligible` account can
therefore still be off the engine's candidate list for any of those three
further reasons; the field tells a display "this slot is a legitimate
rotation target in principle," not "the engine will pick it this tick."

**`switch.go`'s rotation loop is the deliberate exception.** The bare
`switch` no-target rotation loop, inside `Switch`
(`internal/switching/switch.go`), keeps its own separate `disabledFromData`
/ `!AccountIsSwitchable` tests rather than calling `RotationEligible`,
because it emits a distinct skip warning worded per reason —
`(disabled)` versus `(no stored credentials/config)` — across a whole loop
of candidates, and `RotationEligible` collapses that distinction by design.
`switchFreshMachine` is not a second exception: both of its decisions —
whether to skip its preferred target, and which fallback to select once
skipped — call `s.RotationEligible` directly. Its own `disabledFromData`
call on the preferred target survives only to WORD the one notice that
target can produce (`(disabled)` versus the re-add hint); it plays no part
in deciding whether to skip it, which is `RotationEligible`'s decision
alone.

### Known limitations (audited, accepted)

Two narrow windows are inherited from the Python original and are
deliberately NOT closed: each is self-healing, each has a low-probability
trigger, and closing either costs more machinery than the residual risk
justifies.

**(i) A rotated OAuth token can be lost on a lock-timeout race during a
background usage-fetch refresh.** `internal/oauth/fetch.go` performs the
network refresh before acquiring the store lock (the lock is non-reentrant,
so it cannot be held across a network call); the persist that follows
(`persistCredentials`) can then fail to acquire it. Its failure path
(`internal/oauth/fetch.go`) logs a warning and prints a notice — there is no
rollback and no retry. The store lock timeout is 10s
(`filelock.DefaultTimeout`); the realistic trigger is a long-held lock, such
as a macOS Keychain prompt blocking a concurrent switch. Consequence: that
slot's stored refresh token is stale, and its next refresh fails
`invalid_grant`. Recovery: log in with the account and run `cswap add`.

**(ii) A CLI switch strategy can install a credential the engine has just
quarantined.** `internal/switching/strategies.go` filters candidates on
rotation eligibility only; it does not consult `autoswitch_state.json`'s
quarantine map. Within the usage cache's serve window, a manual
`cswap switch --strategy best` can therefore select a slot the auto engine
quarantined moments earlier, installing a credential whose refresh token is
already dead. Consequence: the installed access token works until it
expires, then the account fails; auto-switch fails over, and the usage
store's dead-token strikes surface as "re-login needed." Recovery: log in
with the account and run `cswap add`. A naive fix — have the CLI strategy
skip quarantined slots — is unsafe on its own: quarantine entries are
released only by a real engine tick
(`releaseRecoveredQuarantines`), so a CLI-side check keyed on slot number
alone would wrongly exclude a slot whose credential was already replaced
and recovered. Closing this gap correctly requires comparing the slot's
current credential fingerprint against the quarantine entry's
`refreshTokenFingerprint`, not merely checking slot membership in the
quarantine map.

## A20. Roster read failure: absence heals, corruption refuses (Go-side deviation from Python)

`store.ReadSequence` (`internal/store/sequence.go`) collapses two distinct
causes of a nil result into one `(nil, nil)`, matching Python's `None` (spec
01§2.3): the roster file is absent, or the file is present but does not
parse (0-byte, truncated, malformed JSON, or a top-level JSON `null`). Many
callers, and Python parity, depend on that collapse for the paths that only
display or inspect the roster; it stays exactly as it is. A write-capable
path cannot use it, because the two causes demand opposite answers: an
absent file is a fresh install (an empty roster is the truth, and proceeding
is healing), while a present-but-unparseable file is corruption (the account
records it held — emails, aliases, uuids, orgs, slot mapping — are
frequently hand-repairable ASCII, and the credential and config backups
those records point at are still intact on disk, referenced by nothing
else). The Python original does not distinguish them: it substitutes an
empty roster for both alike and, on a write path, proceeds to write it,
silently replacing a corrupt roster with an emptied one (plus whatever the
run adds) while every account's credential and config backups stay on disk,
orphaned. This is a deliberate Go-side deviation from that behavior.

**RULE 1 — an entry read that can write classifies absence from
corruption, and refuses on corruption.** Every write-capable operation,
repo-wide, begins with exactly one classified entry read — `store.SequenceForUpdate`,
or `store.MigratedSequenceForUpdate` wherever the org-field backfill must run
first (`internal/store/sequence.go`, `internal/store/identity.go`) — with the
same two outcomes:

- absent — an empty roster; the operation proceeds, a fresh install with no
  accounts yet being the truth, not an error.
- present and unparseable — the operation refuses instead of writing over
  it, with a `cerr.Config` error naming the `sequence.json` path. Its text
  states what the user needs in order to act: the account backups
  (credentials and config) the roster indexes are intact on disk; the file
  is JSON and may be hand-repairable (emails, aliases, uuids, orgs, and slot
  numbers are ordinary ASCII fields); and removing the file outright is
  also an option, but one that re-registers every account from scratch —
  the next `add` / `add-token` starts an empty roster rather than
  recovering the existing slot numbers, aliases, or org fields the removed
  file held. Nothing is written; the bytes on disk survive for repair.

Scope is every write-capable path repo-wide, not only `internal/lifecycle`:
`AddAccount` (add.go), `AddAccountFromToken` (addtoken.go), `RemoveAccount`
(remove.go), `SetAlias` and `UnsetAlias` (alias.go), `SetAccountDisabled`
(disable.go), and `MoveAccount` and `SwapAccounts` (moveswap.go) each reach
RULE 1's classification through `store.WithRosterLocked` (RULE 4) rather
than a direct `SequenceForUpdate` call; `RemoveAccount` alone additionally
takes an advisory copy of the same classified, backfilled read on its own,
unlocked, through `MigratedSequenceForUpdate`, ahead of its confirmation
prompt (RULE 4). `transfer.Import` (`internal/transfer/import.go`) is in
scope on the same footing: it is a write-capable path that can persist a
roster, through its own consumer-defined store interface (`transfer.Accounts`,
DESIGN A2) rather than `store.Store` directly. RULE 1's classification
governs a write to `sequence.json` on the strength of what that write does,
not which package issues it — the mechanism a caller reaches
`store.WriteSequence` through does not change the guarantee.

The invariant this enforces is narrower than "every write begins with a
classified read": no write-capable path destroys a roster it never
classified as parsed. Three further `WriteSequence` call sites exist outside
the operations named above and do not begin with a classified read; none is
a counterexample, because each is structurally unable to reach its write
with a roster that did not already parse:

- `internal/switching/perform.go` commits `activeAccountNumber` twice — once
  in `directActivate`'s commit closure, once in `normalSwitchBody` — onto
  the `*SequenceData` `performSwitch` obtains from its own single,
  unclassified `ReadSequence`, taken under `withTripleLock`. That pointer is
  dereferenced for the current active slot immediately after the read, with
  no nil guard: an absent or unparseable roster is nil there, and the
  dereference panics before either commit site is reached. A crash is not a
  write, so the operation still cannot commit over an unclassified roster —
  the failure mode is a goroutine panic, not a graceful refusal.
- `internal/switching/transaction.go`'s `rollbackStep`, case
  `"sequence_updated"`, reads through an unclassified `ReadSequence` and
  nil-guards explicitly (a nil result returns without writing). It commits
  only `activeAccountNumber`, never an account record.
- `internal/store/credproxy.go`'s `BackfillAccountUUID` reads through an
  unclassified `ReadSequence`, nil-guards identically, and commits only one
  record's `uuid` field, and only when that field was previously empty.

Each of the three is nil-guarded against, or otherwise unreachable over, an
unparseable roster; each commits only a field already inside a record that
parsed, never a new record or a replaced `Accounts` map. RULE 1's refusal
exists to stop a corrupt file from being silently renamed away with its
records lost; none of these three sites can do that.

`internal/store/identity.go`'s `migrateOrgFields`, reached through
`SequenceMigrated`, is not a further exception: it classifies its own entry
read too, through the same `classifiedRoster` call `SequenceForUpdate` is
built on, and refuses with the same `cerr.Config` a corrupt file produces
anywhere else, before its `WriteSequence` call ever runs.

**The classifier.** `SequenceForUpdate` and `ReadSequence` are two views of
one read: a single `os.ReadFile` followed by one `json.Unmarshal` into
`SequenceData`, never a follow-up `os.Stat` — a file created or removed
between two syscalls would be classified as the opposite case, and this
classification decides whether user data is destroyed. Five refinements
keep that single read from misclassifying bytes that only look like a
roster, and from handing back a result a later step can crash on:

- a top-level JSON `null` is not a roster. Unmarshaling `null` into a
  struct target is a silent no-op that would otherwise leave `Accounts` and
  `Sequence` nil and classify the document as a healthy empty roster rather
  than as unreadable; the classifier treats it as unreadable, and it is
  refused like any other unparseable file.
- a parsed JSON object is accepted, but normalized: `Accounts` and
  `Sequence` are never nil on a successful classification, whether or not
  the source carried those keys. An object with no `accounts` key holds no
  records, so nothing is lost by proceeding with it; what may never happen
  is a later assignment into a nil map (`lifecycle.putRecord` assigning
  into `data.Accounts` is exactly the call this closes against panicking
  after credential and config backups have already been written).
- an individual account record is normalized the same way: `decodeRecord`
  (`internal/store/sequence.go`) yields an empty `map[string]any` rather
  than nil when a record's own bytes fail to parse, so a field accessor
  (`strField`, `recordFor`) never indexes a nil map. Neither the roster's
  `Accounts` map nor any record inside it is ever nil after classification
  succeeds.
- an existing file that cannot be read at all — a directory sits where the
  file should, or its mode denies read access — is unreadable in exactly
  the sense malformed JSON is, and yields the same actionable `cerr.Config`
  refusal rather than the raw OS error.
- the org-field backfill cannot act on a roster it cannot parse.
  `SequenceMigrated`, which `MigratedSequenceForUpdate` runs ahead of its
  own classified read, calls `classifiedRoster` directly — the same
  classification `SequenceForUpdate` is built on — before deciding whether a
  backfill is needed; `migrateOrgFields` calls it again before its own
  write, since a roster can go unreadable between the two calls. Either call
  refuses with the same `cerr.Config` a corrupt file produces anywhere else,
  before the backfill's `WriteSequence` runs — so a corrupt file is refused,
  not silently written over, regardless of which of the two classified reads
  reaches it first.

`ReadSequence`'s own `(nil, nil)` contract for absent-or-unparseable carries
these refinements too, but reports them identically as before: the
classification lives beside that read, computed from the same single
`os.ReadFile`, and only `SequenceForUpdate` acts on which of the two
outcomes occurred.

**A command that writes nothing itself can still surface RULE 1's refusal,
by way of the org backfill.** `SequenceMigrated` (`internal/store/identity.go`)
looks read-only from every caller's side — it returns a roster, never a
commit signal — but its own body can end in a `WriteSequence` (the backfill),
so RULE 1 requires it to classify before running, exactly as any other
write-capable entry read does. `ResolveAccount` (same file) calls
`SequenceMigrated` first for the same reason. A caller that propagates either
function's error inherits RULE 1's refusal even though the caller's own
command never touches `sequence.json`. Five do: `lifecycle.ListAliases`
propagates it for `cswap alias` with no arguments; `store.ResolveAccount`
propagates it for `cswap env <id>`, `cswap map <id>`, and `cswap run <id>`
(each resolves through it — `session.Manager.setupPreamble`/`SetupSession`
for the first and third, `cli.mapCommand` for the second);
`core.Switcher.SlotForDirectory` propagates it for a bare `cswap env` or
`cswap run` resolving the current directory's mapping; and `transfer.Export`,
through its `MigratedSequence` adapter method, propagates it for
`cswap export`. Each reports `corruptSequenceError`'s `cerr.Config` text and
exits 1 in place of what it gives an absent (not corrupt) roster:
`cswap alias` prints "No aliases set" for absent, refuses for corrupt;
`cswap env`/`cswap map <id>`/`cswap run <id>` report `AccountNotFoundError`
for absent (the identifier resolves against zero accounts), refuse for
corrupt; `cswap export` already errors on absent (`cerr.Transfer("no
accounts to export...")`), so corrupt trades one error message for a more
specific one — the misleading "no accounts to export" for the diagnostic
refusal naming the file and the intact backups.

Not every read-only surface propagates it. `reporting.BuildAccountsInfo`
(`cswap list`), `reporting.buildStatusPayload` / `renderStatus`
(`cswap status`), `reporting.Snapshot` (`cswap tui` / `cswap watch`), and the
bare, no-argument `cswap map` listing (`cli.listMappings`) all discard
`SequenceMigrated`'s or `ReadSequence`'s error and keep the collapse: a
corrupt roster displays as an empty one there, silently. This is not a gap
to close — RULE 1 governs writes, and none of these four ever writes
`sequence.json` — it is the boundary between the commands the refusal
reaches and those it does
not, and it means the two behaviors coexist by design on the same corrupt
file depending on which command is run against it.

Truthful refusal is preferred to the fabricated empty result the discarding
surfaces still give, for the same reason RULE 1 refuses on a write:
"No aliases set" against a roster that cannot be read is not the true
answer "there are no aliases" — it is the unreadable-roster case, reported
as if it were the empty-roster case. A user who set three aliases and then
hit a truncated `sequence.json` is told none were ever set; nothing steers
them toward the file that still holds the answer. Refusing costs one failed
command, the same price RULE 1's own rationale already accepts for a write;
fabricating an empty result costs the user the fact that anything is wrong
at all.

**RULE 3 — a read-only resolution site refuses too, so a miss is never
confused with corruption.** `SetAlias` and `UnsetAlias` (alias.go),
`SetAccountDisabled` (disable.go), and `MoveAccount` (moveswap.go) each
resolve their identifier only after `store.WithRosterLocked`'s classified
entry read has already succeeded; a corrupt roster is refused there, before
resolution runs, so resolution is never asked to answer against a roster it
cannot trust. `SwapAccounts` (moveswap.go) reaches that same entry read the
same way, through its own `WithRosterLocked` call. `relocateLocked` — the locked body
`MoveAccount` hands the read roster to on its non-swap branch — takes that
roster as a parameter and reads the file no further. `swapAccountsLocked`
takes the same kind of parameter but resolves each of its two identifiers
itself, through its own `ResolveAccount` call, and `ResolveAccount` runs
`SequenceMigrated` (a further `ReadSequence`, gated on a backfill this
span's entry read has already satisfied) plus its own `ReadSequence`. Both
extra reads are harmless here: the `FileLock` `MoveAccount` / `SwapAccounts`
already hold excludes every other writer for its duration, so neither read
can observe a write from any other process, and each slot number
`ResolveAccount` returns is re-checked against the roster passed in
(`data.Accounts[numA]`, `okA`, and the `numB` equivalent) before it is
trusted — a resolution and the roster the operation commits can never
disagree. Left unguarded, a resolution step given no roster, or a nil
roster silently treated as empty, would land on the same
`cerr.AccountNotFound("No account found with identifier: %s", ...)` a
genuine typo produces; corruption and "no such account" would be
indistinguishable to the user and to a test. RULE 1's refusal upstream of
every resolution call is what keeps the two apart.

**RULE 4 — the read-decide-write span of a roster-mutating operation runs
under the store lock, with exactly one classified read taken inside it.**
`store.WithRosterLocked` (`internal/store/rosterlock.go`) is the shape:
it acquires the store `FileLock`, runs the org-field backfill, takes the
roster read the operation's decisions are made from
(`MigratedSequenceForUpdate`, RULE 1's classifier), and hands that roster
to the caller's function — every `WriteSequence` call the operation makes
runs inside that function, so the acquisition spans the whole
decide-and-commit sequence, not merely the read. `AddAccount` (add.go),
`AddAccountFromToken` (addtoken.go), `RemoveAccount` (remove.go), `SetAlias`
and `UnsetAlias` (alias.go), `SetAccountDisabled` (disable.go), and
`MoveAccount` and `SwapAccounts` (moveswap.go) — RULE 1's full scope, less
`transfer.Import` — call it; the eight operations converge onto the same
shape rather than each inventing its own. `transfer.Import` does not call
it: RULE 1 places it in scope on a different footing, reaching its
classified read through its own `*filelock.FileLock` and its own
consumer-defined `transfer.Accounts` interface rather than through
`store.Store`, so it has no `store.WithRosterLocked` call to make. This
list is the one an entry point consults before taking the store `FileLock`
of its own accord: `FileLock` is non-reentrant, and its `Acquire` takes the
in-process `hold` mutex before it ever consults a timeout (F3, §2.8), so
calling `store.WithRosterLocked` — or acquiring the same `*store.FileLock`
any other way — from inside one of these eight operations' own locked span
is a permanent, timeout-free goroutine hang, not a slow acquisition.

*What is atomic, and against what.* The span from the locked classified
read to the operation's last `WriteSequence` call is atomic against every
other write-capable path that reaches `sequence.json` through the same
`FileLock` — by RULE 1's scope, every write-capable path in the repository.
Two overlapping runs of any two of these operations do not lose a record:
the second run's classified read cannot start until the first run's writes
and lock release have completed, so it always decides from a roster that
already carries the first run's commit. Measured without the lock, two
concurrent `AddAccountFromToken` calls against one store lose a record and
both report success, in every run; under the lock, both records and both
accounts' backups survive, in every run.

*What a caller may assume about the roster it holds.* A roster obtained
inside the lock is current for the whole acquisition: no other writer can
act on `sequence.json` between the classified read and any of the
operation's own commits, so the roster a slot-occupancy, identity-collision,
or confirmation decision is made from and the roster the operation
eventually writes are the same roster — not merely the same in-memory
object by construction, but the same bytes on disk, because nothing else
could have changed them in between.

*Where the lock is NOT held: never across a human prompt.* Reading a
confirmation from the terminal blocks for as long as the user takes; the
store lock's cross-process acquire budget is bounded (`filelock.DefaultTimeout`,
10s) precisely so that nothing holding it can block indefinitely.
`AddAccount`'s slot-displacement confirmation, `AddAccountFromToken`'s
slot-overwrite confirmation, and `RemoveAccount`'s removal confirmation
therefore all run BEFORE the lock is acquired, decided from an advisory read
taken only to decide whether a prompt is needed at all and what identity to
show in it. That advisory read governs nothing the write depends on: it is
superseded by the locked read, never merged with it.

`RemoveAccount`'s advisory read is a direct, unlocked
`MigratedSequenceForUpdate` call: classified, so an unparseable file refuses
before the prompt is ever shown, and backfilled, because the multi-match
disambiguation list renders each candidate's org tag from the record the
backfill fills in — an un-backfilled pre-v0.6.0 record would print every
same-email candidate as `[personal]` on the one screen whose purpose is
telling them apart. Its confirmation premise is the email alone, which the
backfill does not touch, so nothing here can misread a backfill as the slot
changing hands, and the read needs no locked acquisition to protect that
premise. `AddAccount` and `AddAccountFromToken` take theirs through a
SEPARATE, short `WithRosterLocked` acquisition that is released before the
prompt is printed — one acquisition to look, none while the human thinks,
one to commit. The reason is the org-field backfill: their premise is the
composite `(email, organizationUuid)` identity, and on a pre-v0.6.0 roster
an unlocked read taken before the backfill reports `organizationUuid` as
absent where the locked read (which runs the backfill first) reports the
recovered value — the re-validation below would then read a backfill as
the slot changing hands and refuse a confirmation the user correctly gave.
Reading both premises through the same classified, backfilled path removes
that false abort, and it keeps the backfill's own write under the lock
rather than adding an unlocked one.

*Prompts are re-validated, not trusted.* The read that governs the write
is the locked, classified read described above, taken after the prompt (if
any) has returned. When a prompt preceded it, the operation re-validates
the premise the prompt showed against this read before taking any
destructive step:

- the slot's occupant matches what the prompt showed → proceed as
  confirmed;
- the slot is now free → proceed with no destructive step, since there is
  nothing left to displace;
- the slot holds a different identity than the prompt showed, or the
  operation needed a confirmation it never obtained → refuse with
  `cerr.Config`, naming the slot and what it now holds, and write nothing.

`AddAccount`'s displacement decision and `AddAccountFromToken`'s overwrite
decision both take this form. `RemoveAccount` re-resolves its identifier
under the lock rather than trusting its pre-prompt resolution: a slot key
absent from the locked roster is checked against the confirmed identity's
composite (email, organizationUuid) across the whole roster — found under a
different slot, a concurrent move or swap has renumbered it, and the
operation refuses, naming the new slot; found nowhere, another cswap has
already removed it, and there is nothing to do (no error) — and a slot key
present but holding a different email than the one confirmed refuses. Both
replace what would otherwise be a second, unlocked classified read taken
after the prompt with the SAME locked read the operation's write is already
made from — safe because the store `FileLock` this acquisition already
holds excludes every other writer for the rest of it: once the locked
classified read has been taken, no write from any other process can land
between it and this re-validation, so a second look at the same in-memory
roster could only ever agree with the first. A changed premise always
aborts or de-escalates; it never destroys — the failure mode RULE 1 already
refuses to walk into, extended from "the file was corrupt" to "the file
changed while a human was answering a question about it."

*Scope boundary.* `Purge` (`internal/lifecycle/purge.go`) is out of scope:
it deletes the directory the lock file lives in, so there is no lock left
to hold across it. `internal/switching` is out of scope on different
grounds — its roster-mutating span already runs under `withTripleLock`
(`internal/switching/switching.go`), which acquires the same store
`FileLock` first in a three-lock stack, and has since the port.
`internal/reporting` never writes `sequence.json`. No re-entrancy mechanism
exists or is needed: the store `FileLock` remains non-reentrant, and each
of these operations acquires it exactly once, itself, never calling into
another lock-taking operation from inside its own acquisition.

**Rationale.** Overwriting a corrupt roster is silent and irreversible: the
account records it held are frequently hand-repairable ASCII, and the
credential and config backups those records point at are still intact on
disk, referenced by nothing else. A write that replaces the roster with an
emptied one destroys the repairable records and orphans the backups in the
same stroke, with no warning and no way back. Refusing costs the user one
failed command; it is fully recoverable by repairing the file, by removing
it and re-registering, or simply by retrying once whatever produced the
truncation (a crash mid-write, a hand edit) has been addressed. Between a
mistake that costs one command and one that destroys data, this design
always takes the former.

### Known limitations (accepted)

RULE 4 governs the roster-level lost update: without its locked span, two
concurrent `AddAccountFromToken` runs against one store lose a record and
both report success, in every run. Nine residuals remain. None is
roster-level data loss; none is claimed fixed by
this design that is not.

**(i) The locked span is not transactional across files.** RULE 4 makes the
roster read-decide-write atomic; it does not extend that atomicity to the
credential and config backups an operation also writes. A failure inside
the lock after `WriteAccountCredentials` / `WriteAccountConfig` but before
the operation's final `WriteSequence` call — disk-full, a permission error,
a process kill — leaves a credential and config pair on disk with no
roster record naming it: the same orphaning this amendment's own rationale
treats as irreversible for a corrupt file, arising here from a mid-operation
failure instead of a hand-edited one. Trigger: a write failure between a
backup write and the commit, in any of the eight operations RULE 4 names.
Consequence: an orphaned credential/config pair, recoverable only by hand
(the bytes are intact; nothing indexes them). It is the one orphaning path
that survives locking the roster read-modify-write itself.

**(ii) In-process contention on the same `*store.FileLock` object ignores
the caller's requested timeout (F3, §2.8).** `FileLock.Acquire` takes its
`hold` mutex unconditionally before it ever consults a timeout, so a
goroutine sharing one `*store.Store` with a current holder waits for that
holder to release, not for its own requested timeout, however long that
takes. A process that hosts more than one lock-taking actor over one
`*store.Store` — the TUI, which runs lifecycle actions and the autoswitch
engine's ticks in one process — can have an action queue behind a tick, or a
tick behind an action, with no bound and no wait indicator: a tick stalled
on a slow network refresh, or an action stalled on a macOS Keychain prompt,
silently stalls the other. This risk does not appear in a suite that never
exercises two lock-taking actors sharing one process, which is every
current automated test.

**(iii) A contended lifecycle operation now fails outright instead of
racing to a silent loss.** Cross-process, a locked acquisition that cannot
obtain the `FileLock` within `filelock.DefaultTimeout` (10s) returns
`cerr.Lock("Failed to acquire lock - another instance may be running")`
rather than proceeding unlocked. Session bootstrap's own acquire attempt on
the same lock uses a larger figure, `bootstrapLockTimeout`
(`internal/session/manager.go`, 30s) — an ACQUIRE budget, how long bootstrap
itself waits to obtain the lock, not a bound on how long bootstrap then
HOLDS it once acquired. The 30s is sized against that hold, not against a
contending caller's wait: `bootstrapLockTimeout`'s own comment states
bootstrap may hold the lock across one token refresh plus `claude auth
status` probes. Concretely, the hold can span up to two probes
(`authStatusTimeout`, 10s each, plus a 2s `WaitDelay` grace) and one refresh
(the OAuth client's own 10s HTTP timeout) — each individually capped, but
nothing bounds their sum, so the hold itself carries no fixed ceiling, 30s
or otherwise. A lifecycle command queued behind a live bootstrap waits on
its OWN acquire budget (`filelock.DefaultTimeout`, 10s), not on bootstrap's
30s: its `cerr.Lock` failure arrives, and ordinarily does, before bootstrap
releases. A reader who budgets retries against 30s — expecting a queued
lifecycle command to clear on its own within that window — is wrong twice:
the command does not wait 30s, it fails at 10s, and bootstrap's hold is not
bounded by 30s to begin with. A script that runs two of these operations
concurrently receives one success and one `cerr.Lock` failure rather than
two successes — the correct outcome, but one a caller polling for two
successes must account for.

**(iv) Re-validation can abort an operation the user already confirmed.**
When the slot a displacement or overwrite prompt described has changed by
the time the locked read re-checks it, `AddAccount` / `AddAccountFromToken`
report a `cerr.Config` refusal naming what changed rather than completing
the confirmed action — a user who answered the prompt is told nothing
happened and to re-run the command. This is a worse moment than the silent,
wrong success it replaces, though never a worse outcome: nothing is
destroyed either way, and the refusal names the slot and what now occupies
it.

**(v) The guarantee is advisory and cswap-only.** A hand edit of
`sequence.json`, or a future tool that writes it without taking the store
`FileLock`, is invisible to every rule in this amendment and still
last-writer-wins against a cswap process mid-operation. RULE 1's corruption
refusal catches an unparseable result of such an edit; it cannot catch a
well-formed one that simply disagrees with what a concurrent cswap decided
from.

**(vi) RULE 4's locked span makes a lock order load-bearing.** `clearDeadToken` (`internal/lifecycle/lifecycle.go`),
called from inside `AddAccount`'s and `AddAccountFromToken`'s locked
bodies, mutates the usage store and so acquires `.usage.lock` while the
store `FileLock` (`.lock`) is already held: every such call site now takes
`.lock` before `.usage.lock`. Nothing in the repository takes them in the
reverse order today — `usage.Store`'s own mutators (`internal/usage/store.go`)
never call back into a `store.Store` method, and the usage-fetch protocol
reads the roster, fetches over the network unlocked, then writes the
roster, never the reverse nesting. The invariant holds by the shape of the
code, not by enforcement; a future call from inside a usage mutator back
into a locked store method deadlocks permanently, since neither `FileLock`
has a nested-acquire timeout (F3, §2.8).

**(vii) The three filelock facts recorded at §2.8 are measured on Linux
only.** F2 (release on handle-close / process-death) and F3 (an in-process
waiter on the same object ignores its own timeout) follow from `FileLock`'s
Go-level `hold` mutex and are platform-independent by construction, so they
carry over to the Windows `LockFileEx` path unmeasured but not unreasoned.
F1 (two independent handles on the same file, one process, serializing
exactly as two processes would) is asserted from `LockFileEx`'s documented
contract, not measured — no run of this design's regression suite has
executed on Windows.

**(viii) `transfer.Import` opens its own `*filelock.FileLock` on the store's
lock path rather than sharing `store.Store.Lock`.** Cross-process this is
correct: two independent handles on the same file serialize at the OS
`flock` level regardless of which process or object opened them (F1).
In-process, it means an `Import` call and a lifecycle operation sharing one
`*store.Store` do not queue on the fast, in-memory `hold` mutex (F3); they
contend at the `flock` level instead, and each burns its own acquire
budget rather than one waiting on the other's release. Nothing in the
repository runs both in one process today, so this is a latent difference
between two code paths that look identical, not an observed defect.

**(ix) A corrupt roster's refusal now runs while the store lock is held.**
`WithRosterLocked` classifies after acquiring the lock, so a corrupt
`sequence.json` makes every one of these operations hold the lock for the
few microseconds the refusal takes before releasing it. A read-only command
that does not take the lock is unaffected; a second write-capable command
queued behind the refusal waits only that long — no different in kind from
waiting behind any other short-lived acquisition.

---

## A21. Dashboard account submenus: live rows, re-validated targets (Go-side deviation from Python)

The dashboard is a monitor above a menu. The monitor
(`internal/tui/widgets.go` `accountsPanelText`) is rebuilt from `Model.snapshot`
on every frame. The menu is a stack of `(title, entries)` frames, and two of
those frames — "remove account" and "disable / enable" — carry one row per
account, each row's number, email, alias, org tag and disabled state baked into
a pre-formatted label.

Those rows were computed once, when the frame was pushed. Python does the same
(spec 09§3.2 defines no snapshot watcher on the dashboard; the `_dirty` rebuild
tick at 09§10 belongs to the macOS menu-bar surface, a different program), and
the Go port reproduced it faithfully. `Model.applySnapshot` fans each completed
pass out to `snapshotObserver` implementations only — `switchScreen`,
`watchScreen`, `autoScreen` — and `dashboardScreen` was the one screen on the
stack that was not one. Nothing ever told it the roster had changed.

The result is visible on one screen at one time: remove an account and the
monitor loses it immediately while the menu below keeps offering it. Both halves
are rendered from the same `Model`, in the same frame, and they disagree. Selecting
the stale row resolved its email through the `"?"` fallback, produced the
confirmation `Remove account 3 (?)?`, and failed in `store.ResolveAccount`.

### RULE 1 — a frame whose rows are one per account is rebuilt from every snapshot

`menuFrame` carries an optional `build func(*Model) []menuEntry`
(`internal/tui/dashboard.go`). `pushLiveMenu` sets it; `pushMenu` — for the root
and add frames, whose rows are fixed text — leaves it nil.
`dashboardScreen.onSnapshot` rebuilds every frame that has one, not only the
visible one: the stack is two deep today, and a stale frame under the top one is
the same defect deferred.

This subsumes a second defect. `disableEntries` froze the toggle direction
(`→ disable` / `→ enable`) into the label, while `Model.toggleDisabled` read
`acc.Disabled` from the live snapshot and inverted it — so a row could state the
opposite of the mutation it fired. The two halves now read one snapshot.

### RULE 2 — the cursor follows its action, and parks on the back row when that action is gone

`remapMenuIndex` looks the selected row's `actionID` up in the rebuilt rows. When
it is absent — the account was removed — the cursor goes to the back row, never to
whichever account slid into the vacated position: these rows are the dashboard's
destructive action surface, and a cursor sitting where a removed account used to
be invites the next Enter to act on its neighbour.

There is no "nothing changed, skip the remap" guard. A lookup that finds the
action finds it where it already was, so the common case — a routine usage
refresh, or the relabelling a disable toggle causes — is invariant by
construction. `accountListScreen.onSnapshotBase` needs such a guard because it
rebuilds a whole widget list; this rebuilds a slice and re-derives one integer.

The identity followed is the **slot**, not the account: `actionID` is
`remove:<number>`, and a slot emptied and refilled carries the cursor to its new
occupant. RULE 3 is what makes that safe rather than merely likely-safe.

### RULE 3 — a per-account action re-validates its target against the live roster

Making the rows live, on its own, makes the surface **less** safe. The frozen
frame failed closed: a vanished number produced `(?)` and `store.ResolveAccount`
refused, so nothing was deleted. Live rows make every confirmation name a real,
existing account, so a snapshot landing between the keypress and the dispatch
silently retargets the action — and `Model.applySnapshot` fans out to every
screen in the stack, so the cursor also moves while the frame is behind a modal
or under a pushed screen, with no rendered transition to notice.

Two checks, at the two points where the roster can have moved:

- `dashboardScreen.dispatch` refuses a `remove:` or `disable:` whose number is no
  longer in the snapshot. The `disable:` path has no confirmation modal by design
  (09§3.3) and pops its frame either way, which made it the one that most needed
  this: `Model.toggleDisabled`'s nil return for an unknown number was silent, so
  the user was returned to the root menu having been told nothing at all.
- `Model.confirmRemove` captures `(email, organizationUuid)` at push time and
  re-checks it in `onDone`. The poll runs while the modal is up — `Update` handles
  `pollTickMsg` whatever screen is top — so the sentence on screen can go stale
  before it is answered. The test is the composite, not the email alone, because
  an email alone cannot tell two same-email accounts apart: the same test
  `lifecycle.RemoveAccount` applies under its own lock, for the same reason.

### RULE 4 — an action that changed something says so

`runAction` returns an empty `Message` on success, and `Model.actionDone` raised a
toast only for a switch payload, a `showOutput` action, or a non-empty first line.
Remove and disable satisfy none of the three and so succeeded in total silence;
the monitor losing a row one poll later is not an acknowledgement, it is a second
thing to interpret. Both now raise the completion toast the `showOutput` branch
already used (Deviation #7). Failures are unaffected — they still open the output
modal.

This also has to land with RULE 1 rather than after it. The disable frame pops to
the root menu after acting, which is where the amber `(disabled)` markers become
visible; that pop was the disable path's only user-visible acknowledgement, and
anything that removes it — including making the frame worth staying in — must
replace it first.

### RULE 5 — a frame that lists the roster is the only thing on screen that lists the roster

While an account-listing frame is on top, the monitor renders with `showMinis`
false: the active account's card, and nothing else. The screen states where you
are once and what you can pick once, instead of the same roster twice in two
different vocabularies. The active card stays because removing the account you
are signed in to is a different act from removing any other, and the frame's
rows carry the markers that were missing from them entirely — `● active` and
`(disabled)`, in the card's order and colours (`stateNotes`).

The collapse has to reach both branches of `dashboardScreen.view`. The fitting
branch renders the panel it measured. The overflow branch re-renders under a
height budget through `cappedPanel`, which routes to `accountsMonitorCapped` only
when the minis are on: that function hardcodes them, so routing the collapsed
panel through it would put the roster back on screen under the very menu that
lists it, and at a one-line budget it spends the line on its "N more accounts"
indicator, which names nothing. With the per-account rows collapsed there is
nothing elided to count, so the budget simply takes the card's leading lines,
identity first.

`menuRow` now also holds its row to the terminal width. The account rows are built
from an email, an alias and an org name, so their length is roster data rather than
layout — a realistic disable row measures 51 columns — and the never-wrap property
sweep (I1) does not reach this surface. Two further gaps in that sweep are recorded
but not closed here: `accountListScreen.renderList` hands its cards to
`accountCardText`, whose header never consults `width` at all, so the Switch and
Watch screens wrap unconditionally for a long alias + email + org.

### Audited limitations

**(i) The cursor tracks a slot, not an account identity.** A slot emptied and
refilled between two polls carries the cursor to its new occupant. The row's label
is rebuilt from the same snapshot, so that occupant is named where the cursor sits,
and RULE 3 re-validates before anything is deleted — so the residual is a cursor
on an unexpected row, not an unintended mutation.

**(ii) RULE 3's second check compares the snapshot to the snapshot, not to the
pixels.** It catches a roster that moved between push and confirm. It cannot catch
a roster that moves between the confirm and the lock `lifecycle.RemoveAccount`
takes; that window is closed inside the lifecycle layer by its own under-lock
composite re-check, against the roster the action started with.

**(iii) `menuRow` flattens the row label to one colour.** Only the trailing notes
carry their own. The spec's `MenuItem` is single-coloured by construction (09§3.2),
so a marker embedded mid-label — the disable frame's `(disabled)`, which sits before
its action arrow in the spec's order — renders in the row's foreground rather than
amber. The remove frame's markers are trailing and keep their colours.

**(iv) Only the top frame's cursor is remapped.** A frame below the top keeps
whatever index it had when it was covered; `popMenu` resets the index to 0 anyway,
so this is unobservable today and would matter only if `popMenu` were changed to
restore a per-frame cursor.

**(v) Frozen-derived-state siblings not addressed here.** `autoScreen.settings` is
loaded once at mount and its `.Model`, `.Strategy` and `.IntervalSeconds` are read
on every render, so the candidates panel ranks on a mount-time axis
(`.Threshold`'s freeze is deliberate — 09§4.5). `Model.thresholdPct` is read once at
construction and thereafter only rewritten by an Auto-screen visit. Both are
tracked separately from this amendment.

## A25. Accounts without a 5-hour window (Go-side deviation from Python)

On 2026-10-30 Anthropic renamed Max 20x to Ultra and removed the rolling
5-hour window for verified Ultra accounts. Max and Pro keep it, as does an
Ultra account until it is verified, so a roster can mix accounts that have a
5h window with accounts that do not. The wire shape was measured on
2026-10-31: `/api/oauth/usage` returns `"five_hour": null`, and `limits[]`
loses its `kind: "session"` entry. `internal/oauth/testdata/usage_ultra_no_five_hour.json`
is that response verbatim.

**Decisions needed no change.** 04§1.18's `truthyMap` gate already drops a
null `five_hour`, so the persisted usage map has no `five_hour` key, and
`RelevantWindows`, `AccountHeadroom`, the strategies, the autoswitch engine and
the poll policy all work from the windows the account reports.
`TestBuildUsageResultUltraNoFiveHour` pins the fixture to 7d plus Fable with
headroom 31.

**Three surfaces assumed a 5h window and now do not:**

- `lockstepUsageWarnings` (02§13, issue #117) compared only rows carrying both
  windows, so two slots of the same Ultra account were never flagged. A row
  with no `five_hour` key is now compared on its 7d pct and `resets_at` alone.
  Its key has two fields against a 5h row's four, so the two kinds never match
  each other. A row that has a 5h window keeps the original rule, including
  the idle-window skip.
- The Next best header's counting note (A18) named `5h` unconditionally.
  `countingNote` now names it only when some candidate reports a 5h window,
  or when no candidate reports any window at all. An all-Ultra roster reads
  `counting 7d`.
- `formatUsageLines` and the TUI's `usageRows` read the raw usage map and
  coerced a non-numeric pct to 0, while `projectWindow` drops such a window.
  A `five_hour` object whose `utilization` is null (A1 keeps it as
  `{"pct": null}`) therefore printed a fabricated `5h 0%`. Both renderers now
  skip a 5h/7d window whose pct is not numeric, so they agree with the
  decision projection. The persisted form and `--json`, which emits
  `"fiveHour":{"pct":null}` as a faithful rendering of the wire, are
  unchanged.

Reverting each change reddens its test:

- the lockstep row requirement reddens
  `TestLockstepComparesRowsWithoutFiveHourOnSevenDay`;
- the unconditional `5h` reddens `TestCandidatesHeaderDropsFiveHourWithoutOne`;
- the two renderer guards redden
  `TestFormatUsageLines_NullPctWindowHasNoRow` and
  `TestUsageRowsNullPctWindowProducesNoRow`.

`docs/ultra-plan-investigation.md` records the investigation and the
remaining options, such as a plan badge read from `planDisplayName`.

## A26. The rate-limit hold (Go-side deviation from Python)

*A28 replaces this hold's 3h age cap and its threshold-minus-15 condition
with a burn-rate projection. The 429-only and no-5h-window conditions, the
slow cadence and the escalation skip stand. A31 moves the projection to
`internal/ratelimit` and shows a 429-starved account as rate-limited.*

Measured on asus-01 on 2026-11-23 (cswap 0.1.10): Account-24's usage fetches
answered `http-429` ("per-token usage budget reached") for an hour while
about ten Claude Code sessions ran on its token. Python's rule (05§7) trusts
a last good reading for `TRUST_MAX_AGE_S` (1h) while fetches fail, then
counts `unhealthy_ticks` and fails over. So at the hour mark cswap failed
over to Account-14. Account-24 was at 24% of a weekly window and 14 was at
13%. The log shows 1,276 such 429s and the same blind hop repeated on
Nov 21–22 (17→18, 18→20, 20→23). A 429 from the usage endpoint says nothing
about the account's quota, and a failover lands on a token that may soon be
refused too.

The Go engine adds a hold (`internal/autoswitch/ratelimit.go`). The tick does
not count an unknown active account as unhealthy when all of these hold:

- the last fetch failed with `http-429` and there is no sentinel state;
- the last good reading has no 5h window. A 5h window can exhaust within the
  hold, so an account that reports one keeps the original 1h failover;
- the reading is at most `RateLimitHoldMaxS` (3h) old;
- its binding pct is below `threshold - usage.EscalationMarginPct` (15).

While held, the tick emits `no-switch` with reason `active-rate-limited`,
resets the unhealthy counter, and crawls at `max(interval,
NoResetFallbackS)` like idle-hold. The collector also skips its
all-candidate escalation fetch, which unknown active usage otherwise
triggers every tick: the hold will not fail over, so it needs no fresh
candidate readings. The store's own failure backoff (Retry-After honored,
exponential to 10 min) is unchanged. Past the cap, or when any condition
fails, the original counting and failover apply.

The tests that pinned this section were rewritten with the code under A28,
whose list names them. The age-cap test and the `near threshold` case went
with the cap and the margin.

## A27. Forced refresh, config-dir logins, and stale readings after an add (Go-side deviation from Python)

*A31 narrows the forced bypass by one refusal: the server's Retry-After
window of a 429.*

Measured on dpemmons-m1studio on 2026-11-27 (cswap 0.1.10). Nine accounts were
re-added with `CLAUDE_CONFIG_DIR=<tmp> claude` → `/login` →
`CLAUDE_CONFIG_DIR=<tmp> cswap add`. Every one of them then showed the same
usage figures (7d 100%, Fable 76%), and nothing in the TUI would fetch them
again. Three defects combined.

1. **`add` mixed two logins on macOS.** Claude Code 2.1.332 names its Keychain
   services with one template, `` `Claude Code${OAUTH_FILE_SUFFIX}${suffix}${hash}` ``.
   `suffix` is `-credentials` for OAuth and empty for a managed API key.
   `hash` is `-<sha256(value)[:8]>` whenever `CLAUDE_CONFIG_DIR` is set.
   cswap read the identity from `<dir>/.claude.json` but the token from the
   default `Claude Code-credentials` item, so all nine slots got the default
   login's token under nine different names. The ten hashed items in the login
   Keychain, each created seconds before its `add`, confirmed it, and each
   item's token resolved to the expected account through `/api/oauth/profile`.

   `credstore.activeOAuthService` and `activeManagedService` now pick the hashed
   services whenever `CLAUDE_CONFIG_DIR` is set, for reading, writing and
   deleting both halves of the live credential. A cswap session pin never
   reaches them, because the CLI unsets a session-profile value first.

   `add` also refuses a credential whose refresh token (or, failing that,
   access token) another slot of a different identity already holds
   (`lifecycle.rejectTokenHeldElsewhere`). Either fix alone would have stopped
   this at the second add. The check cannot tell which side is wrong, so its
   message names both remedies. The slot an `add --slot` overwrites is exempt,
   since overwriting a mislabelled slot with its rightful login is the repair.
   Slots this bug already mislabelled surface through the same refusal.

2. **A parked plan outlived the credential that produced it.** A 100% reading
   parks the slot's poll plan until the window resets, five days away here, so
   the new credential was never polled. `usage.Store.ClearDeadToken`, which
   every credential-landing site (add, add-token, import) already calls, now
   also drops the poll plan, the backoff and any claim, so the slot is due at
   once.

   It keeps `lastGood`, `fetchedAt` and `last429At`. Refresh-in-place re-adds
   the live account, and A26's rate-limit hold needs that reading to keep a
   429-starved account instead of failing over blind. The next pass replaces
   the reading anyway.

3. **The TUI had no way to fetch on demand.** 09§2.8's `action_refresh_full` (a
   hidden `f`) deliberately ran a store-paced pass, so it could not fetch a
   parked, fresh or backed-off slot. The `tui.Facade` (frozen by A13) gains
   `AccountsSnapshotForced(fetch, force)`, which calls
   `reporting.SnapshotForced`. That reserves the `force` slots with
   `usage.Store.ReserveForced` and collects every other slot under `fetch`
   exactly as a plain snapshot would, so a store-only caller still fetches
   nothing else.

   A forced reserve ignores the poll plan, the serve TTL and the failure
   backoff. It still refuses a dead token and a live claim. Claims are now
   tracked by `claimedAt`: `reserve` and `Claim` stamp it and `Record` clears
   it. `lastAttemptAt` cannot serve, because `Record` stamps it when a fetch
   lands, which would refuse a refresh for 10 seconds after every fetch,
   including the failed one the user wants to redo. Sentinel slots (dead token,
   no credentials, API key, an owned expired active token) are never requested.

   Visible keys:
   - `r` refreshes all accounts on the dashboard and the watch page;
   - `r` refreshes the highlighted account on the switch screen and on the
     watch page while selecting;
   - a "Refresh usage…" submenu offers both, and it keeps the monitor's
     per-account rows on screen, since those are the rows a refresh changes;
   - `f` remains as a hidden alias.

   A refresh pressed during a pass is queued and starts when that pass lands.

Landed just before this change: `keychain.realExec` refuses to run from a test binary
(`testing.Testing()`) and reports an unusable Keychain. A test that forgets
to inject a Fake used to raise a Keychain ACL dialog on the developer's Mac for
every access. The reporting, switching, lifecycle and core test helpers now
inject Fakes.

Reverting each piece reddens a named test:

- the hashed OAuth service, on read and write:
  `TestActiveCredential_CustomConfigDirUsesHashedService_macOS`. On delete, and
  the hashed managed-key service:
  `TestActiveCredential_CustomConfigDirAPIKeyWrite_macOS` and
  `TestActiveCredential_CustomConfigDirIgnoresDefaultKey_macOS`;
- the clash check, on the new-add and refresh-in-place paths:
  `TestAddRefusesTokenHeldByAnotherAccount` and
  `TestAddRefreshInPlaceRefusesTokenHeldByAnotherAccount`. Its same-identity
  skip: `TestAddSameAccountSameTokenIsNotAClash`. Its access-token fallback:
  `TestAddRefusesAccessTokenHeldByAnotherAccount`. Its displaced-slot
  exemption: `TestAddSlotOverwritingTheClashingSlotIsAllowed`;
- the reset dropping the plan, and its keeping the reading:
  `TestClearDeadTokenMakesSlotDueAndKeepsReading`;
- the forced reserve's bypass, its claim refusal, its dead-token refusal and
  its keying on `claimedAt`: the cases of `TestReserveForced`. The claim that
  `reserve` stamps and `Record` releases: `TestRecordReleasesClaim`;
- the collector's use of the forced reserve:
  `TestCollect_ForcedFetchesParkedAccountsOnly`. Its keeping `fetch` for the
  other slots: `TestCollect_ForcedRespectsStoreOnlyForTheRest`;
- the snapshot source's forced branch, including passing store-only through:
  `TestSnapshotSourceForcedPass` and `TestTickRefreshCarriesForceSet`. The
  re-tick for a refresh queued mid-pass:
  `TestForcedRefreshQueuedDuringPassRunsAfterIt`;
- each key: `TestRefreshKeyDashboardRefreshesAll`,
  `TestRefreshKeyWatchMonitorRefreshesAll`,
  `TestRefreshKeyWatchSelectingRefreshesHighlighted` and
  `TestRefreshKeySwitchScreenRefreshesHighlighted`. The submenu staying open
  after a per-account refresh: `TestRefreshMenuRows`. Its kept usage rows:
  `TestRefreshFrameKeepsUsageRows`;
- the test-binary guard: `TestRealExecRefusesFromTestBinary`. That test proves
  a stand-in binary at an injected path never runs, so the check never forks
  the real `security`.

One check is redundant by design: a dead-token slot is skipped twice under
force, once as a sentinel and once by `ReserveForced`. Removing either one
alone leaves `TestCollect_ForcedSkipsDeadToken` green.

## A28. The rate-limit hold projects a measured burn rate (Go-side deviation from Python)

*A31 moves `rateLimitedProjection` to `internal/ratelimit` (as `Projection`)
and shows its figure on the active account's rate-limited row.*

Measured on asus-01 on 2026-11-27 (cswap 0.1.11). Slot 11 read 73% weekly at
21:45. Every later usage fetch answered `http-429` until 01:54. Claude Code
sessions logged "You've hit your weekly limit" from 23:45:39, and the reset
they named matched slot 11's window. A26 held the account the whole time:
73% was under the 75% bar, and the reading was under three hours old. Ten
sessions burned the 27 remaining points in two hours, about 13.5% an hour. A
weekly window can move far in a few hours after all.

The hold now decides on a projection (`usage.Project`), wired in by
`autoswitch.rateLimitedProjection` (since A31 `ratelimit.Projection`). No rate is assumed: every rate it uses is
one cswap measured.

- **History.** Each successful `Record` keeps a compact sample in the row's
  `history`: the time, whether the account was the default login's
  (`FetchRecord.Active`, set by the reporting collector from `IsActive`), and
  each window's label, pct and reset epoch. Samples are spaced at least
  `HistoryMinGapS` (5m) apart, pruned after `HistoryMaxAgeS` (4h), and capped
  at `HistoryMaxSamples` (48). `ClearDeadToken` keeps the history, as it
  keeps the reading.
- **Burn log.** An active reading at least `MinRateSpanS` (20m) after an
  active sample of the same window period appends the measured rate to the
  file's top-level `burnLog`: account, label, tier and rate. The anchor must
  lie in the unbroken run of active samples ending at the reading: an
  inactive sample ends the search, so a rate never spans time the account sat
  idle as a candidate. The tier is the
  credential's `rateLimitTier`, else its `subscriptionType`. "The same window
  period" means the same label, with resets within `ResetMatchS`, because the
  endpoint jitters fractional seconds. Records are kept at most one per
  account and window per `MinRateSpanS`, so they do not overlap; a falling
  reading records nothing. The log is pruned after a day and capped at
  `BurnLogMaxPerWindow` (100) records per window label and tier, which holds
  a day at the densest recording rate, so the age bound is the one that
  binds (`autoswitch.burnHistoryHours` is at most 24). Every writer of
  `usage.json` carries it through (the `fileState` read/write pair).
- **Rate.** For each relevant window, the largest of the sources available:
  - the account's own rate, from its oldest same-period sample at least
    `MinRateSpanS` before the reading within the unbroken run of active
    samples ending there. Idle candidate samples are not its burn; counting
    them would read a just-switched-in account as 0%/h and hold it with no
    end;
  - the machine's most recent burn record for that label and tier taken
    within `RecentLoadS` (2h) before the reading. Right after a switch this is
    the previous account's rate: the same sessions carry their load across.
    Recency is measured from the reading, not from now, because nothing can
    record a new rate while the active token is refused, and a rate that
    expired partway through a long blind stretch would drop the projection;
  - the `autoswitch.burnPercentile` (default 90) percentile of the machine's
    records for that label and tier within `autoswitch.burnHistoryHours`
    (default 4) before the reading, once there are `MinBurnRecords` (6, about
    two hours of active measurement). Burn rate is about the current load,
    the sessions running now; a longer history mostly averages in load that
    no longer applies.
- **Cold start.** With no source for some relevant window, there is no
  projection (a window that cannot be bounded leaves nothing to hold on), and
  the engine counts unhealthy ticks and fails over as Python did.
- **Projection.** For each relevant window, its pct plus its rate times the
  reading's age; the projection is the largest of those. A window whose reset
  falls inside the reading's age restarted from zero there, and is projected
  from the reset instead. `HoursUntil` follows the same rule.
- **Decisions.** These apply while the most recent fetch failed with
  `http-429`, the reading has no 5h window, and the reading is not already at
  its limit. A measured 100% needs no estimate, and it keeps its at-limit
  switch (inside trust) or its unhealthy counting and failover (past trust).
  - After trust lapses: below the threshold, hold (`active-rate-limited`),
    with no fixed age cap; the event names the rate and its source. At or
    above it, switch now as a `proactive` trigger. The unhealthy count keeps
    running underneath, so if the proactive gates refuse every candidate
    (late in the week, when every other account is above the threshold too),
    the ungated failover still comes after `UnhealthyTicks`, as it did before.
  - Inside the trust hour: the projection replaces the trusted reading only
    when it raises the utilization.
  - A projection never claims the account is at its limit: it is capped at
    `maxProjectedPct` (99.9), so the trigger is always `proactive`, which
    keeps the cooldown and the hysteresis margin.
  - The collector escalates to a full candidate refresh once the projection
    is within `EscalationMarginPct` of the threshold, and skips it while
    farther away.
  - The hold's slow cadence never sleeps past the projected crossing
    (`rateLimitCrossS`, from `usage.HoursUntil`).

The constants that remain bound storage and the resolution of a measurement,
not a rate: the history and burn-log limits, the 20-minute minimum span
(readings are whole percents), the 2-hour recency of the machine's last
rate, and the 6-record minimum for a percentile. The percentile and its
history window are settings.

Accepted error: rates measure the load on this machine. Another machine
using the same accounts would add movement the history attributes to this
one. In practice the accounts are not shared, so that error is accepted.

Projecting from Claude Code's own "hit your limit" transcript messages was
considered and rejected: that text and its transcript format are
undocumented, and attributing a message to an account is guesswork.

Reverting each piece reddens a named test:

- the hold below the threshold, its slow cadence and its rate note:
  `TestRateLimitHoldKeepsAccountFarFromThreshold`. No fixed age cap:
  `TestRateLimitHoldHasNoFixedAgeCap`;
- no projection without a measured rate: `TestRateLimitColdStartFailsOver`
  and `TestProjectNeedsAMeasuredRate`. Every window bounded:
  `TestProjectNeedsEveryWindowBounded`;
- the switch on a projection past the threshold:
  `TestRateLimitProjectionSwitchesBeforeTheLimit`. The measured rate deciding
  it: `TestRateLimitProjectionUsesTheMeasuredRate`. The failover underneath
  it: `TestRateLimitProjectionFallsBackToFailover`;
- the sources: own, `TestProjectOwnRate`, and its active run,
  `TestProjectOwnRateIgnoresIdleSamples` and `TestRateLimitIdleHistoryIsNotARate`;
  recent, its tier and its 2-hour limit, `TestProjectRecentRate`, and its
  anchoring to the reading, `TestProjectRecentRateHoldsThroughALongBlindStretch`; the percentile, its minimum count, its
  history window and its nearest rank, `TestProjectPercentile`. The largest
  winning: `TestProjectTakesTheLargestSource`. The setting reaching the
  engine: `TestRateLimitProjectionUsesConfiguredPercentile`;
- the burn log: active-only, its anchor and falling readings,
  `TestRecordBurnsSkipsInactiveAndFalling`; never across an idle stretch,
  `TestRecordBurnsStopsAtIdleStretch`; the per-window cap,
  `TestBurnLogCapIsPerWindow`; the measured rate and spacing,
  `TestRecordBurnsMeasuresActiveReadings`; surviving every other writer,
  `TestBurnLogSurvivesOtherWriters`; the collector marking active readings
  and tiers, `TestCollect_RecordsActiveBurnWithTier`;
- leaving a measured at-limit reading alone, past trust:
  `TestRateLimitAtLimitReadingPastTrustCountsUnhealthy`. Inside trust,
  `TestRateLimitMeasuredAtLimitStaysAtLimit` reddens only when both the guard
  and the raise-only comparison are reverted, because either one alone keeps
  the at-limit trigger;
- the projection inside trust: `TestRateLimitProjectionAppliesInsideTrust`;
- the 99.9 cap: `TestRateLimitProjectionNeverClaimsAtLimit`;
- the restart at a window reset, in `Project` and `HoursUntil`:
  `TestProjectRestartsAtReset`. The largest across windows, when the lower
  reading projects higher: `TestProjectLowerWindowCanBind`;
- the minimum span and the window-period match for the account's own rate:
  the `too recent` and `earlier window` cases of
  `TestProjectIgnoresUnusableOwnSamples`. The reset tolerance:
  `TestProjectMatchesJitteredReset`;
- spacing, pruning and the cap on history: `TestAppendHistorySpacingPruneAndCap`.
  `Record` keeping samples and the tier: `TestRecordKeepsHistory`;
- the collector's escalation gate:
  `TestRateLimitProjectionGatesCandidateEscalation`. The wake for the
  crossing: `TestRateLimitHoldWakesForTheCrossing`;
- the 5h and 429-only conditions: the `has 5h window` and `other error` cases
  of `TestRateLimitProjectionDoesNotApply`.

## A29. cswap doctor: verified ownership, set-aside slots, and Keychain adoption (Go-side extension)

Two incidents left slots labelled as one account while holding another
account's token.

- **2026-11-27** (A27). Nine accounts were re-added through a throwaway
  `CLAUDE_CONFIG_DIR`, and `add` paired each dir's identity with the default
  login's token. A27 fixed the cause, and `add` now refuses a token another slot
  of a different identity holds. The nine slots already written stayed wrong,
  and the refusal cannot say which side is wrong. Each account's own login was
  still in the login Keychain, under the hashed service of the dir it was made
  in (`Claude Code-credentials-<8 hex>`).
- **2026-11-29.** Claude Code's live login was labelled in `~/.claude.json` as
  one account while it held another account's token. A switch away saves the
  live token into the outgoing slot under the label, and that is how it spread:
  the labelled account's slot held the same bytes, and the owner's own slot
  held an older generation of the same lineage. Every usage reading of the
  active row was the owner's quota, shown under the label. The state was found
  and repaired by hand, with `/api/oauth/profile` as the oracle.

A slot's label is self-reported. Offline, cswap can prove only that two holders
share a token (`oauth.CredentialFingerprint`), not which label is right. The
profile endpoint, asked with the token itself, names the owner. `cswap doctor`
combines the two (`internal/doctor`, `cli/doctorcmd.go`), and a roster key and
two derived states keep every other surface off the wrong tokens until the
right login lands.

Two facts were measured on 2026-11-29. First,
`GET /api/oauth/profile` returns 200 with and without
`anthropic-beta: oauth-2025-04-20`, so none is sent, and `organization.uuid` is
present for a personal account. Second, an attribute-only
`security dump-keychain <login.keychain-db>` and a `find-generic-password -w`
read of a hashed item both ran without a Keychain prompt.

**Detection** (`doctor/run.go`, `findings.go`). Doctor reads every holder with
no lock held: the live credential, with its Keychain item and `.credentials.json`
read separately (`credstore.ReadActiveOAuthSources`); the live label from
`~/.claude.json`; and every slot's backup. Under `--keychain` on macOS it also
reads the allowlisted per-directory logins.

- Holders are grouped by fingerprint (`ownership.Groups`). A group whose
  holders carry two or more (email, org) labels is a `shared-token` finding with
  no network call. Labels compare case-folded on the email and exactly on the
  org. Set-aside slots, Keychain logins and holders with no email add no label.
- Each group gets one `oauth.ProfileDetailed` call, made with the first
  unexpired access token in it. Holders are ordered live first, so the live
  login is always checked when its token is fresh, whether or not anything
  shares it. The answer applies to every member, since every holder of one
  refresh token holds one login. Verdicts are cached by fingerprint for the
  run, so a re-read after the repairs asks only about a fingerprint that
  appeared meanwhile.
- A group with no unexpired access token is not asked. It reads
  `unverified (expired)`, or `no OAuth token` when it holds no access token.
- On macOS a Keychain item that could not be read is not an absent one
  (`ActiveOAuthSources.KeychainFailed`: every bounded attempt raised, or the
  Keychain is already known unusable this process). The plaintext file is
  then not the login Claude Code reads, so doctor does not use it as the live
  credential. The live login joins no group and reads
  `unverified (keychain unreadable)`, a notice says so, and nothing that rests
  on knowing the live login acts: there is no relabel (no live verdict),
  `--refresh` refreshes nothing (a group of one no longer shows a token is not
  the live one; a second notice says so), and each planned adoption is a
  refused repair. Slot verdicts stand on their own tokens, so R3 still sets
  aside a slot verified to hold another account's token.
- A present but unreadable `.credentials.json` beside a readable Keychain item
  is `ActiveOAuthSources.FileErr`, not a failed read: the item is the live
  credential, as `ReadActive` returns it without opening the file. Doctor runs
  and adds a notice that the shadow file's drift was not checked. With no
  Keychain item the file is the login, and its read error stays exit 1.

**The oracle** (`oauth/profile.go`). `ProfileDetailed` returns `ok`,
`unauthorized` (401), `rate_limited` (429, with Retry-After) or `transient`
(any other status, a timeout, a network error, or a 200 without an
`account.uuid`). The status decides, never the body: a 429 whose body parses as
a profile carries no owner. Only `ok` yields a verdict and an owner. No other
outcome is evidence of ownership or triggers a relabel or a set-aside; the
holder reads `unverified`. `unauthorized`, like `--refresh`'s `token dead`,
only marks a slot as needing a login for R2, where the incoming login must
itself have profiled `ok`. `Profile`, which other
callers use, is now a wrapper over it with its old contract, including its 401
warning, which `ProfileDetailed` does not emit.

**Identity predicates** (`internal/ownership`).

- `Match` is three-valued, and a mismatch needs positive evidence: both uuids
  present and different; the emails different case-folded, the label's not an
  add-token placeholder, with no uuid match; or both orgs present and
  different. An org recorded on one side only is tolerated and noted
  `org unrecorded`, because add-token slots record org `""`. It is `match`
  when the emails agree, or when the uuids agree and the emails do not
  disagree. Two real emails that differ under one uuid are `inconclusive`,
  noted `email differs but account uuid matches`: a renamed account keeps its
  uuid, so it is no mismatch, but a slot's blank uuid is backfilled from the
  token it holds (`freshenTarget`), so a foreign token can lend the slot its
  owner's uuid, and the uuid must not outvote the email. A placeholder or
  missing email with nothing else to compare is `inconclusive`.
- `Adoptable` is stricter, because it writes a credential. The emails must be
  present, not placeholders and equal case-folded. The orgs must be equal
  exactly, `""` only to `""`. The uuids must be equal when both are present.

**Findings.**

- `live-mislabelled`: the live verdict is a mismatch. Its slots are the owner's
  own slots that are not set aside.
- `foreign-token`: one per verified group, listing its mismatched slots that
  are not set aside.
- `shared-token`: as above.
- `orphan-login` and `ambiguous-adoption`: from the adoption plan (below).

Set-aside, unverified and inconclusive holders are listed and are not findings
in themselves. A slot whose token got a 401 or was found dead is an R2 target,
though, so under `--keychain` it can be the subject of an `orphan-login` or
`ambiguous-adoption` finding, which counts. The exit status is 0 with no findings, 4 with any, 1 on a handled error and 2 on
a usage error. Counting set-aside or unverified slots would fail every run on a
roster with expired backups.

**Repairs** (`--fix`, `doctor/fix.go`) run in this order, after every profile
call has been made. R1, each R2 adoption and each R3 set-aside takes its own
lock scope, and none is nested in another: the FileLock is non-reentrant, and
re-entering it blocks forever on its in-process mutex. None makes a network
call inside its lock. Each re-reads what it acts on inside the lock and refuses
with `state changed, re-run` when the fingerprint, or the slot's email, is not
the one verified. The prune takes no lock: `DeleteKeychainLogin` is an unlocked
compare-and-act, because the party it races, a Claude Code using that
directory, takes no cswap lock.

- **R1, relabel live** (`switching.RelabelLive`). Runs when the live verdict is
  a mismatch.
  - Under `withTripleLock` it re-reads the live credential and confirms the
    fingerprint.
  - It works out the owner's slots itself from the roster: records `Match`
    calls Matched to the owner, set-aside slots excluded.
  - It snapshots the `~/.claude.json` text, splices `oauthAccount` from that
    slot's saved config (keeping every other key), re-reads to verify, sets
    `activeAccountNumber`, and restores the snapshot on any failure.
  - It never calls `WriteActive`. A switch cannot do this repair, because a
    switch first saves the live token into the outgoing slot, which is how the
    Nov 29 state spread.
  - Refusals (`*RelabelRefusal`):
    - zero or several owner slots;
    - a missing or unparseable `~/.claude.json`;
    - a saved config with no `oauthAccount`, or one naming another email;
    - a changed fingerprint.
  - A running Claude Code is probed before the lock and does not stop the
    relabel. The detail says to re-run doctor after a restart, because Claude
    Code may write its in-memory label back.
- **R2, adopt** (macOS, `--keychain`; `doctor/adopt.go`,
  `lifecycle.AdoptCredential`). Described below.
- **R3, set aside** (`lifecycle.MarkSetAside`). Every slot verified to hold
  another account's token that is not already set aside and was not adopted
  this run, including a slot whose adoption was ambiguous, gets
  `setAside: {reason: "foreign-token", ownerEmail, ownerOrg, fingerprint, at,
  via: "profile"}`. An in-lock confirm hook re-reads the slot's email and
  fingerprint. A slot removed meanwhile is a refusal, not a failure.
  - R3 also sets aside the slot R1 relabelled the live login onto in the same
    run, when that slot's backup holds a foreign token: R1 still runs, because
    a live login left mislabelled spreads on the next switch away, and the
    backup would still start the foreign login under `run N`. The detail then
    says the user is logged in as the slot's account already and to save it
    with `cswap add --slot N`; the first switch away that verifies the live
    login lifts the verdict too (below).
  - That remedy holds in the spread shape of 2026-11-29, where the old
    label's slot holds the live login's bytes: R3 sets that slot aside in the
    same run with a verdict naming the live login's owner, and `add`'s
    token-clash check (`lifecycle.rejectTokenHeldElsewhere`) skips a set-aside
    record whose verdict was reached on exactly the bytes being saved and
    names the label being saved as their owner (`setAsideNamesLabel`). That
    record keeps its verdict and its bytes; only the refusal is lifted.
- **Prune** (`--prune-keychain`). Described below.
- **Housekeeping.** `usage.Store.DropReading` removes the rows of the slots set
  aside this run, and after an applied relabel the row of the slot the old label
  named. Both were the owner's quota. The burn log (A28) is carried through and
  its records kept, because they measure sessions that really ran.

After any applied repair, doctor re-reads every holder and re-assesses, so the
report and the exit status describe what remains.

**Never done:**

- delete a slot;
- write the live credential, the default login's `Claude Code-credentials`
  item included;
- reach a Keychain item outside the allowlist below through the `--keychain`
  accessors;
- relabel, set aside, or write a credential whose owner did not profile `ok`
  this run (a 401 or dead-token slot may be an R2 target, but what is written
  into it must have profiled `ok`);
- refresh, except under `--refresh`.

**`--keychain`** (macOS; `keychain/list.go`, `store/keychainlogins.go`,
`doctor/keychain.go`).

- `Security.List` runs `security dump-keychain <login.keychain-db>` without
  `-d`, through `callWithin`, so the test-binary guard applies. Its budget is
  30s. The parser keeps `genp` blocks and reads `svce`, `acct`, `cdat` and
  `mdat` from quoted, octal-escaped or `0x`-hex values.
- The store's Keychain client is unexported, so every read, write and delete
  goes through four accessors that apply one allowlist:
  - the service matches `^Claude Code-credentials-[0-9a-f]{8}$`;
  - the account is `keychain.AccountName()`;
  - the service is not the hash of any directory under `sessions/`, of any
    roster slot's session dir, or of the current `CLAUDE_CONFIG_DIR`.
  Write and delete re-read the item and require the caller's exact bytes,
  otherwise `ErrKeychainLoginChanged`.
- Each login joins the fingerprint grouping as an unlabelled holder, so there
  is one profile call per distinct token, and "held nowhere else" means a group
  of one. A failed listing or an unreadable item is a notice; the rest of the
  report stands.
- Without `--keychain` on macOS, a notice points at it whenever a slot is a
  verified mismatch. Each Keychain read could raise a prompt, so the scan stays
  opt-in.

**R2, adoption.**

- A target is a slot judged this run to hold another account's token (a
  mismatch), one whose token got a 401, or one whose refresh token `--refresh`
  found dead.
- A source is a scanned login whose group is itself alone and whose owner
  profiled `ok`. A target's own `.prev` is also a source for that target, when
  no holder and no other target's `.prev` carries it and it profiles `ok`. The
  `.prev` is read only under `--keychain` on macOS.
- A source suits a target only on `Adoptable`. A target adopts only when it has
  exactly one suitable source and that source suits no other target. Otherwise
  it is an `ambiguous-adoption` finding, not raised for a slot already set
  aside, and a mismatched target is set aside by R3 instead. An ambiguous
  target that holds a dead or rejected token is not set aside, because R3 never
  acts on an unverified outcome.
- Report mode computes the same plan, so an adoptable pair is an
  `orphan-login` finding whose remedy is `cswap doctor --fix --keychain`.
- `AdoptCredential` runs under `WithRosterLocked`:
  1. the confirm hook re-reads the slot and the source;
  2. a `.prev` that is neither the slot's current credential nor the incoming
     one goes to `WriteUnclaimed`, with its fingerprint in the manifest row, and
     nothing is written if that fails, because a backup write keeps exactly one
     `.prev` and overwrites it (`credstore/backup.go`);
  3. `WriteAccountCredentials`;
  4. a fingerprint read-back;
  5. `ClearDeadToken` and the `setAside` clear, then the roster commit;
  6. `DropReading`.
  A post-write `ReadPrev` mismatch is only a warning: the write has committed,
  and a `.enc.prev` shadowing the Keychain copy wins the read.
- The adopted item stays in the Keychain. Under `--prune-keychain`, which the
  CLI accepts only with `--fix` and `--keychain` (exit 2 otherwise), each login
  adopted this run is deleted through `DeleteKeychainLogin`, which re-reads and
  byte-compares immediately before the delete. A Claude Code still running in
  that directory can rotate the item at any moment, and cswap cannot see that
  process. A login adopted in an earlier run is not pruned later.

**`--refresh`** (`doctor/refresh.go`). Off by default: report mode and
`--fix` alone make no `Refresh` call. A grant consumes the stored generation.
A fingerprint identifies one refresh-token generation, not the whole lineage:
a holder of an older or newer generation of the same login has a different
fingerprint, so offline nothing can prove that no other holder relies on it.
Whether the server revokes the whole family on reuse is unmeasured. With the
flag, in report mode or with `--fix`, before any repair, doctor refreshes a
holder only when all of these hold:

- it is not the live login, and the live login was read (not
  `keychain unreadable`);
- its fingerprint group is itself alone among the holders read this run.
  Keychain logins join only when scanned (`--keychain` on macOS, and only the
  items the scan could read), so without the scan a per-directory login
  holding the same token is not seen and is left holding a used generation;
- its access token is expired and it has a refresh token;
- for a slot: it is not set aside; it is not the live login's own account,
  that is the roster's active slot or a slot labelled exactly as the live
  label (a refused repair); it has no live `cswap run` session (a refused
  repair); and it is not already dead in the usage store (a refused repair);
- it still holds the bytes read: each holder is re-read just before its grant,
  and a changed one is a refused repair saying `state changed, re-run`. A slot
  is re-read inside one `WithRosterLocked` scope, the scope a switch holds
  while it moves the live login onto a slot, and there the live-account rule
  is checked again against the roster and `~/.claude.json` as they are then: a
  slot that has become the active one or the live label's since it was read
  (a switch onto it landed meanwhile) is refused the same way. No lock is held
  across the grant itself, so a switch that lands while the grant is in flight
  is not seen; the residue is that window.

The live login's own account is refused whether or not Claude Code is
running. Its backup is the generation the live login had when it was saved.
Once Claude Code refreshes in place that generation is used, and the backup is
a fingerprint group of one that no offline rule can tell from a login nobody
holds; granting it either fails, and the dead mark would quarantine the
account in use, or forks the lineage Claude Code is on. A running Claude Code
on the live login, or a `procdetect` probe that cannot rule one out, is named
in the refusal (decision 1's procdetect half).

The write-back comes first. The rotated credential is written back where it
came from, compare-and-act: a slot under `WithRosterLocked` via
`WriteAccountCredentials` (which keeps `.prev`), or the same Keychain item via
`WriteKeychainLogin`, as Claude Code writes it on refresh. If the write fails,
or the holder changed while the grant was in flight, the repair is `failed`
with `REFRESHED BUT NOT SAVED`, the rotation goes to the unclaimed stash, and
it is never used.

An `invalid_grant` makes the holder read `token dead` for the rest of the run,
and a slot's death is recorded as the usage store's dead-token quarantine
through `usage.Store.Record`, the record the poller writes. The verdict is
compare-and-act too: a rejection is about the bytes granted, so a slot is
re-read and marked inside one `WithRosterLocked` scope, and only while it
still holds them. A slot whose poller write-back (it takes the same lock)
landed before that scope is a `failed` repair saying `state changed, re-run`,
and is neither quarantined nor read `token dead`. A poller write-back that
takes the lock after the mark is not undone by it: `PersistBackupCredentials`
does not touch the usage store, so the slot stays quarantined unless the
poller's follow-up usage fetch succeeds (`Record` zeroes the strike) or a
credential lands (`ClearDeadToken`); this residual window is accepted, and the
remedy is `cswap add --slot N`. A
Keychain login has nowhere to persist its death, so a later `--refresh` run
tries it again, and its repair detail says so where a slot's says the dead
token will not be retried.
After an applied refresh, the holders are re-read and verified like any
unexpired token, and the re-read's notices replace the first read's, so a live
login the re-read could not read gets its notice.
The grant's own `account` block is not used as evidence. Every refresh is a
`refreshed` repair. The text header says `nothing was changed but the refreshes
below` when one was attempted without `--fix`.

**Passive checks** flag and never fix.

- **`add`** (`lifecycle/ownercheck.go`). `add` profiles the live token once,
  after the slot check and before the overwrite prompt and the roster lock.
  Under the lock it judges the label built from the add's email and the
  uuid and org in the `~/.claude.json` text it read there. An `ok` mismatch
  refuses with `cerr.Validation` and writes nothing. If the fingerprint changed
  since the check, a mismatch refuses with "re-run", while a match or no
  verdict proceeds. Every other outcome, an expired token, an API key and a nil
  client fail open. This covers the auto-add on the switch path too.
- **Outgoing classification** (`switching/classify.go`). A resolved login
  matching no slot whose email differs from the outgoing label is `alien`
  whatever its org (§6 item 13).
- **Choosing a switch target, the engine, `run` and `env`** consult only the
  `setAside` key and the derived shared-token state, so the checks cost them no
  profile call.

**State and surfaces.** The only persisted state is the optional roster key
`setAside`. Unknown record keys survive every rewrite (`store/sequence.go`), so
there is no schema change and no new file.

- `store.SetAsideFromRecord` reads an object as a verdict, and absent, `null`
  or `false` as none. Any other value (a hand-written `true`, a string) fails
  closed to set aside.
- The key is lifted only by a credential landing that is evidence of the
  slot's own login. Either the credential is not the one the verdict was
  reached on, landed explicitly: add or add-token in place (an explicit
  clear), `add --slot`, `add-token --slot` and import (a fresh record), and an
  adoption. Or the profile endpoint has just verified it as the slot label's
  own (`Match` says `match`): `add` with an `ok` owner check for exactly the
  bytes landing, an adoption, and a switch's `own-rotated` outgoing backup
  (`switching.liftSetAsideIfOwn`, judged before the uuid backfill).
- So `add`, `add --slot N` and an `add --slot M` that migrates the slot
  refuse with `cerr.Validation`, writing nothing, to land the verdict's own
  credential (its fingerprint) without that verification
  (`rejectSetAsideRelanding`). An expired access token or a profile outage
  fails the owner check open, and the offline fingerprint then says the bytes
  are still the foreign ones.
- An `add --slot N` that displaces the set-aside record in N (the live label is
  another identity, or the same email under another org, since displacement
  compares exactly) would delete the verdict with the record and land the same
  foreign bytes under the new label. It is refused the same way
  (`rejectSetAsideDisplacement`), unless the owner check verified the bytes or
  the live label is the verdict's own owner (`Match` says `match`): the verdict
  is itself an `ok` answer that these bytes are that owner's, so that owner
  taking the slot with them is the repair.
- Nothing else lifts it. A refresh rotation does not (`PersistBackupCredentials`
  keeps it), nor a switch's `unresolved`, `own-family` or `own-bytes` backup,
  nor a relabel, which lands no credential and never targets a set-aside
  slot. add-token and import land a credential the user supplied by hand, not
  the live login, and keep the plain rule.
- `store.RotationEligible` and its inlined copy in `reporting/snapshot.go`
  carry the clause, so the engine, `best` and the Auto panel never rank the
  slot. The rotation loop has its own skip (A19's exception). The
  fresh-machine path skips through `RotationEligible` and words its notice from
  the key. When nothing is left in rotation, its error names `cswap enable` only
  if a merely-disabled slot remains, and otherwise the set-aside refusal
  (`store.SetAsideRefusalFrom`), since `enable` cannot lift the key.
- `performSwitch` refuses under its lock (`store.SetAsideRefusalFrom`). That
  covers `switch N`, `switch N --force`, the strategies and the engine. There
  is no override flag, because `--force` also skips the outgoing stash.
- `setupPreamble` refuses `run N` and `env N` before the same-active fast path,
  because bootstrap refreshes unconditionally.
- The list text marker is `(set aside: holds <owner>'s token)`. The list JSON
  row gets a `setAside` object and, inactive only, `usageStatus: set_aside`.
  The TUI card and remove-menu notes carry the marker through `AccountSnapshot`,
  with no Facade change.

The **shared-token guard** is derived on every read and never persisted
(`store.SharedTokenSlots`, `ownership.SharesToken`). An inactive slot is flagged
when the live login holds its fingerprint, under any label, or a slot with a
different label does. A flagged slot gets the `shared token` sentinel
(`usageStatus: shared_token`), so it is never fetched or refreshed. Its nil
headroom keeps it out of the engine's candidates, so `freshenTarget` never
reaches it. `run` and `env` refuse it in bootstrap, before anything is written
(`store.HoldsSharedToken`), with a `SessionError` pointing at `cswap doctor`:
skipping only cswap's own refresh would not protect the other holder, because
the session's Claude Code would be a second holder of the refresh token and
would refresh it itself. A shared setup token has no refresh token to rotate
and is still seeded. A session profile already valid from an earlier bootstrap
is reused without the check.

Neither sentinel is ever put on the active row. The engine reads a sentinel on
the current account as nil headroom and fails over ungated
(`autoswitch/tick.go`), and the active row's usage comes from the live login.
Neither sentinel prints a "last seen" line.

**Linux, WSL and Windows** get detection, R1, R3, `--refresh` and every passive
check. There is no Keychain scan and no adoption: per-directory
`.credentials.json` logins cannot be enumerated. `--keychain` is accepted and
answered with a "not applicable" notice.

**JSON.** `cswap doctor --json` writes one indent-2 document on stdout and
nothing on stderr, apart from the notes any command can print before dispatch
(a shell pinned by `cswap env`, a migration notice), `--debug`'s console, and,
as for every command, a usage error (`subError`, exit 2) and the root refusal
(`guardRoot`, exit 1), which are plain text on stderr with nothing on stdout.
A handled domain error is the JSON error envelope on stdout.
Its top-level keys are `schemaVersion`, `platform`, `fix`, `keychainScanned`,
`live`, `slots`, `findings`, `orphans`, `repairs`, `notices` and `ok`; every
array is always present. `docs/reference.md` gives every field. It carries
fingerprints only; `fingerprintOf` is the one place a credential becomes report
material. Beside the verdicts and findings it carries the run's `notices`,
`live.configDir` under a custom `CLAUDE_CONFIG_DIR`, `live.shadowFingerprint`
for a `.credentials.json` that disagrees with the Keychain item, and the
Keychain stamps of each scanned login.

**Deliberately not done.**

- **No persisted ledger.** Verdicts are cached by fingerprint for one run only.
  The durable outcome is `setAside`. The passive checks need no cache: `add`
  makes one call, and the switch-target and engine checks make none.
- **No refresh by default.** The catch is that an expired backup or orphan
  stays `unverified`, and its remedy is a fresh login and `cswap add --slot N`,
  or `--refresh` under its rules.
- **No auto-fix from a passive check.** `add` refuses; nothing sets a slot
  aside unattended. Using the refresh grant's identity as a passive oracle is
  deferred.
- **No prune by default.** A leftover Keychain login is kept unless
  `--prune-keychain`.

Known limitations, accepted:

- `export` does not carry `setAside`. An exported set-aside slot ships the
  foreign token under its label, and import drops the flag.
- The rightful inactive holder of a shared token gets no usage reading and no
  engine candidacy until the other holder's credential is replaced. Setting the
  other holder aside does not end the sharing.
- A slot holding a stale generation of the live lineage has a unique
  fingerprint, so no offline guard sees it. `--refresh` refuses the one such
  slot it can name offline, the live login's own account; a slot that held the
  live lineage under another label is still unseen.
- A set-aside slot's foreign login that has rotated since the verdict has a
  new fingerprint, so an `add` whose owner check fails open (a 429 or a
  timeout; a fresh rotation's access token is unexpired) lifts the verdict.
- A Claude Code still running in an orphan's directory can rotate the item
  after an adoption, leaving the slot a used generation. `--refresh` of an
  orphan writes into an item that such a process may also use. The
  compare-and-set narrows this but cannot close it.
- The dump parser is pinned against the measured shape only. The listing's
  size and time against its 30s budget are unmeasured.

Reverting each piece reddens a named test:

- grouping and the predicates: same-label duplicates still flagged,
  `TestDuplicateAccountWarnings`; the partition,
  `TestGroupsPartitionsByFingerprint`; same label versus shared,
  `TestGroupsSameLabelVersusShared`; `Match`'s tolerated org, placeholder and
  uuid conflict, the cases of `TestMatch`; the strict adoption predicate,
  `TestAdoptable`; the placeholder shape and the inconclusive zero value,
  `TestIsPlaceholderEmail` and `TestVerdictZeroValueIsInconclusive`, and its
  coupling to add-token, `TestTokenPlaceholderEmailIsRecognisedByOwnership`;
  every matching slot, `TestFindAccountSlotsReturnsEveryMatch`;
- the oracle: the status deciding over the body,
  `TestProfileDetailedStatusDecidesNotBody`; timeouts and network errors as
  transient, `TestProfileDetailedTimeoutIsTransient` and
  `TestProfileDetailedNetworkErrorIsTransient`; no fail-open warning from
  `ProfileDetailed` and `Profile` keeping its own,
  `TestProfileDetailed401DoesNotEmitFailOpenWarning` and
  `TestProfile401StillEmitsFailOpenWarning`; the measured body with no beta
  header, `TestProfileDetailedOKParsesMeasuredShapeWithoutBetaHeader` and
  `TestProfileDetailedOKWithoutOrganization`; `Profile`'s unchanged identity,
  `TestProfileMatchesProfileDetailedIdentity`; the fake's derivation,
  `TestFakeClientProfileDetailedDerivesFromProfileFn`; the transient zero
  value, `TestProfileStatusZeroValueIsTransient`;
- the set-aside clause in eligibility: `TestRotationEligible`,
  `TestEngineFacadeExcludesSetAside`, `TestSnapshot_RotationEligible`,
  `TestSnapshot_RotationEligibleFailsClosedWithoutARoster` and
  `TestSelectBestSkipsSetAside`; the rotation loop's skip,
  `TestSwitchRotationSkipsSetAside`; the fresh-machine skip,
  `TestSwitchFreshMachineSkipsSetAside`, and its no-rotation error naming the
  remedy that works, `TestSwitchFreshMachineNamesTheRemedyThatWorks`; the
  `performSwitch` refusal,
  `TestSwitchToSetAsideIsRefused` and
  `TestSwitchToSetAsideActiveSlotForceIsRefused`; the session refusal,
  `TestRunAndEnvRefuseSetAside`;
- the set-aside surfaces: the inactive-only sentinel,
  `TestCollect_SetAsideSentinelInactiveOnly`; the list JSON and marker,
  `TestBuildListPayload_SetAsideRow` and `TestRenderAccounts_SetAsideMarker`;
  the `set_aside` and `shared_token` tokens and the optional key,
  `TestUsageFieldsMapping` and `TestAccountRowOptionalKeyOmission`; the TUI,
  `TestSetAsideCardMarker`, `TestSetAsideSentinelHasNoLastSeen` and
  `TestStateNotesSetAside`;
- the key itself: its read rule, `TestSetAsideFromRecord`; its wording,
  `TestSetAsideMarkerAndRefusal`; surviving rewrites,
  `TestSetAsideSurvivesRosterRewrite`; the writer and its confirm hook,
  `TestMarkSetAsideWritesVerdictAndKeepsRecord` and
  `TestMarkSetAsideConfirmAbortsWrite`; cleared at every landing and kept by a
  refresh, `TestCredentialLandingClearsSetAside`;
- the shared-token guard: never refreshed through the collector,
  `TestCollect_SharedTokenNeverRefreshed`; never on the active row,
  `TestEngineTickKeepsActiveHeadroomInSharedGroup`, `TestSharedTokenSlots` and
  `TestHoldsSharedToken`; the predicate, `TestSharesToken`; bootstrap's
  refusal, `TestRunAndEnvRefuseSharedToken` and
  `TestRunBootstrapRefusesSharedToken`, and a shared setup token still
  seeded, `TestBootstrapSeedsSharedSetupToken`; the surfaces,
  `TestListAccounts_SharedTokenRow`,
  `TestUsageEntryLines_SharedTokenHasNoLastSeen` and
  `TestSharedTokenSentinelHasNoLastSeen`;
- report mode: one call per group on the Nov 29 shape,
  `TestDoctorFindsNov29WithOneProfileCallPerGroup`; no verdict without `ok`,
  `TestDoctorNoVerdictWithoutProfileOK`; no expired token profiled,
  `TestDoctorNeverRefreshesExpiredTokens`; set-aside and unverified not
  counted, `TestDoctorSetAsideAndUnverifiedDoNotCount`; the custom config dir,
  `TestDoctorCustomConfigDirHeader`; no token in either rendering,
  `TestDoctorOutputCarriesNoToken`; the document's shape and notices,
  `TestDoctorReportModeShape`; the shadow file and the split-source read,
  `TestShadowFingerprint` and `TestReadActiveOAuthSources_FileOnlyOffMacOS`;
  an unreadable shadow file beside a readable item not failing the read,
  `TestReadActiveOAuthSources_UnreadableShadowFile_macOS`; a Keychain item
  that could not be read reported as such, both ways,
  `TestReadActiveOAuthSources_KeychainFailedIsReported_macOS`; the file never
  judged as the live login then, `TestDoctorKeychainUnreadableNeverJudgesTheFile`;
  the dispatch and the `--prune-keychain` usage error,
  `TestDoctorPreDispatchRegistered`; the `--help` text scoping `--refresh`'s
  "nothing else holds" to the holders read and its no-retry promise to an
  account, `TestDoctorHelpScopesTheRefreshClaims`; the error envelope and exit status under
  `--json`, `TestDoctorJSONModeKeepsStderrEmpty`;
- R1: the label written and other keys kept,
  `TestRelabelLiveRewritesLabelNotToken`; each refusal, the rows of
  `TestRelabelLiveRefuses`; proceeding with Claude Code running,
  `TestRelabelLiveProceedsWithClaudeRunning`;
- `--fix`: the Nov 29 repairs and the post-repair re-read,
  `TestDoctorFixRepairsNov29`; the old label's reading,
  `TestDoctorFixDropsTheOldLabelsReading` (and `DropReading` itself,
  `TestDropReadingRemovesRowsAndKeepsBurnLog` and
  `TestBurnLogSurvivesOtherWriters`); the in-lock fingerprint checks,
  `TestDoctorFixAbortsOnChangedFingerprint`; nothing touched during an outage,
  `TestDoctorFixNoMutationWithoutProfileOK`; a refused relabel reported,
  `TestDoctorFixReportsARefusedRelabel`;
- the passive checks: the add refusal on each path,
  `TestAddRefusesLiveTokenOwnedByAnotherAccount`; failing open,
  `TestAddFailsOpenWithoutProfileOK`; the re-run refusal,
  `TestAddRefusesWhenTheCheckedLoginChanged`; the personal-account alien and
  its placeholder and case exceptions, the rows of `TestClassifyOutgoing`, and
  end to end, `TestSwitchPersonalAlienLoginPreserved`;
- the listing: the parser, `TestParseDumpReadsGenericPasswordAttributes`, and
  a quoted value read to its last quote, with `"` raw and only `\ooo`
  escapes, `TestParseDumpQuotedValuesRunToTheLastQuote`; no
  `-d` and the rc check, `TestListDumpsAttributesOnly`; the fake,
  `TestFakeListReportsEveryItemSorted` (its swapped-field revert is
  deterministic; removing the sort reddens it only on some runs, as map order
  varies);
- the allowlist and compare-and-act: `TestKeychainLoginAllowlist` and
  `TestKeychainLoginCompareAndAct`;
- the landing: the setAside clear and the `.prev` stash,
  `TestAdoptCredentialLandsAndLiftsSetAside`; nothing written without the
  stash, `TestAdoptCredentialWritesNothingWithoutTheStash`;
- R2: the Nov 27 shape, its decoy and its allowlist end to end,
  `TestDoctorAdoptsNov27`; ambiguity setting aside,
  `TestDoctorAmbiguousAdoptionSetsAside`; the stash through doctor,
  `TestDoctorAdoptStashesDistinctPrev`; the `.prev` source,
  `TestDoctorRestoresVerifiedPrev`; a 401 as a target and a 429 not,
  `TestDoctorAdoptionTargetNeedsAnAnswer`; only a token held nowhere else,
  `TestDoctorAdoptsOnlyATokenHeldNowhereElse`, and a login held only by
  another Keychain login reading `held` and named so,
  `TestDoctorOrphanHeldByAnotherKeychainLogin`; nothing adopted with the live
  login unread, `TestDoctorKeychainUnreadableAdoptsNothing`; the
  ambiguous-adoption evidence about the target's own token,
  `TestDoctorAmbiguousAdoptionEvidenceIsTheTargets`; the lifted verdict,
  `TestDoctorAdoptionLiftsSetAside`; the hint, `TestDoctorHintsAtKeychain`;
- the prune: only adopted and unchanged logins,
  `TestDoctorPruneDeletesOnlyAdoptedUnchangedLogins`;
- `--refresh`: opt-in, `TestDoctorRefreshIsOptIn`; only a unique, non-live,
  not-set-aside holder, persisted first,
  `TestDoctorRefreshOnlyUniqueAndPersistsFirst`; the live-session skip,
  `TestDoctorRefreshSkipsALiveSession`; the in-flight landing not overwritten,
  `TestDoctorRefreshUnsavedIsLoud`; a failed write-back reported,
  `TestDoctorRefreshWriteBackFailureIsLoud`; a dead token marked and not
  retried, `TestDoctorRefreshInvalidGrantMarksDead`; a dead Keychain login
  said to be tried again, and tried again, while a dead slot is not,
  `TestDoctorRefreshDeadKeychainLoginIsTriedAgain`; a dead slot adopting,
  `TestDoctorRefreshDeadSlotAdoptsItsLogin`; never the live login's own
  account, and a running Claude Code named,
  `TestDoctorRefreshNeverTheLiveLoginsAccount`; a switch onto the slot before
  its grant refused, by the active slot and by the live label each,
  `TestDoctorRefreshRefusesASlotSwitchedToBeforeItsGrant`; compare-and-act
  before the grant and before the dead mark,
  `TestDoctorRefreshRaceWithThePoller`; a write-back refused because the holder
  changed not calling for a fresh login, `TestDoctorRefreshUnsavedIsLoud`; the
  re-read's notices carried, once, `TestDoctorRefreshRereadCarriesItsNotices`;
  nothing refreshed with the live login unread,
  `TestDoctorKeychainUnreadableRefreshesNothing`;
- the lifting rule: the verdict's own credential re-landed by `add` unverified
  and refused, `TestAddRefusesToRelandSetAsideCredential`; an `add --slot N`
  displacing the set-aside record with those bytes refused, and the verdict's
  owner let through, `TestAddDisplacingSetAsideSlotRefusesItsCredential`; the
  switch's verified outgoing backup lifting it, and only that,
  `TestSwitchAwayLiftsSetAsideOnlyWhenVerifiedOwn`; R1 and R3 on one slot,
  `TestDoctorFixSetsAsideTheSlotItRelabelledOnto`; a set-aside slot whose
  verdict names the label not blocking that label's add, and keeping its
  verdict, `TestAddSavesTheLoginASetAsideSlotWasVerifiedToHold`, and the
  printed remedy working end to end when the login had spread,
  `TestDoctorFixRelabelledRemedyWorksWhenTheLoginSpread`; that exemption
  naming only the verdict's own bytes, never another credential of the same
  owner, `TestSetAsideNamesLabelOnlyForTheVerdictsBytes`;
- `Match`: a uuid match under two disagreeing emails is no match, the
  `emails differ, uuid matches` row of `TestMatch`.

These pins have no guarded line to revert: most pin the absence of a call.
Each reddens on a planted change instead:

- a live-credential write in `RelabelLive` or the `--fix` path:
  `TestRelabelLiveRewritesLabelNotToken`, `TestDoctorFixRepairsNov29`;
- a repair wrapped in `s.Lock.With` hangs, and `TestDoctorFixRepairsNov29`
  fails at its 5s timeout;
- a `Refresh` call in report mode: `TestDoctorNeverRefreshesExpiredTokens`;
- a write to the command's stderr stream in `runDoctor` or in the JSON branch
  of `renderDomainError`, under `--json`, on the report or the handled-error
  path: `TestDoctorJSONModeKeepsStderrEmpty`. The test runs no repair and
  captures only the stream handed to `run()`, so a stderr write that fires
  only after a repair, a direct write to `os.Stderr`, and the construction
  notices (its switcher is built by `doctorSwitcher`) are not pinned;
- a strict label comparison in place of `Match` in add's check:
  `TestAddProceedsWhenTheVerifiedOwnerIsTheLogin`;
- `ReadActiveOAuthSources` short-circuiting on the Keychain item:
  `TestReadActiveOAuthSources_SeesShadowFile_macOS`.

One row is redundant by design. The email-less `unresolved` row of
`TestClassifyOutgoing` goes red only when the `rEmail != ""` guard is dropped
and `labelNamesSomeoneElse` is also replaced by a raw email comparison.

## A30. cswap login and the login hard expiry (Go-side extension)

A Claude Code login has a hard expiry. The credential records it as
`claudeAiOauth.refreshTokenExpiresAt`, in epoch milliseconds, about 30 days
after the sign-in. Refreshing the access token does not move it. After it the
refresh token is refused (`invalid_grant`), and the account needs a new
sign-in. cswap ignored the field. An inactive slot showed nothing until its
first refresh after the expiry failed, and then read `relogin_required`.

There were two repairs, and both were poor. `/login` in Claude Code followed by
`cswap add` replaces the live login under every running session. The
throwaway-`CLAUDE_CONFIG_DIR` recipe (A27) leaves a directory and, on macOS, a
hashed Keychain item behind, and a later `claude` in that directory refreshes
the token and invalidates cswap's copy. This section adds both halves: the
expiry is shown and acted on, and `cswap login` signs an inactive account in
again without touching the live login.

The launch form was checked by hand on Claude Code 2.1.333:
`claude auth login [--claudeai] [--console] [--email <email>] [--sso]` exists
and exits when the sign-in is done. The rest of Claude Code's behaviour in a
fresh config dir has not been measured (see Open risks).

### The hard expiry

**The accessor** (`oauth/credentials.go`). `RefreshTokenExpiresAt(creds)`
returns the expiry in UTC, with `ok=false` when it is unknown. Unknown means:
no OAuth data, the key absent, a string, bool or null, a value ≤ 0, below
`1e12` (a seconds epoch, which Claude Code does not write), or above `1e14`
(garbage, and the int64 conversion would overflow). An unknown expiry is never
expired, so a credential without the field behaves exactly as before.
`LoginExpired(creds, now)` and `LoginExpiredAt(exp, now)` hold when
`now ≥ expiry + LoginExpirySlack` (2 minutes, for clock skew).
`LoginExpiredAt` is the only place the slack is applied.
`LoginCountdown` renders one floored unit: `4d`, `5h`, `12m`, `<1m`.

The bytes read are the ones `BuildAccountsInfo` already holds: the live login
for the active row and the slot's backup otherwise. No read is added.
`AccountInfo.LoginExpiresAt()` derives the expiry from `Creds` when called,
rather than storing it, so rows that tests and `status.go` build by hand carry
it too. It is nil on an inactive set-aside row (`SetAside != nil &&
!IsActive`): that backup holds another account's token (A29), so its expiry
says nothing about this account. That one guard covers the `list` marker,
`list --json`'s `loginExpiresAt` and `snapshotOf`, and through the snapshot the
TUI card and dashboard notes, so every surface agrees with `NeedsLogin` and
`login --check`. An active set-aside row's credential is the live login, so it
keeps its expiry. `AccountSnapshot.LoginExpiresAt` is filled by `snapshotOf`.
`list --token-status` still prints the stored credential's own login clause on
an inactive set-aside row: it is a dump of the stored token, not a statement
about the account.

**Display.** One unexported function, `reporting.loginExpiryMarker`, holds the
wording and the threshold for every surface. It returns `login expired <age>
ago` once expired, in any window, and `login expires in <countdown>` while the
expiry is at most `warnDays` days away and `warnDays > 0`.
`AccountSnapshot.LoginExpiryMarker` delegates to it, the same way
`SetAsideMarker` delegates to `store.SetAside.Marker`.

| Surface | Change |
|---|---|
| `list` | The yellow marker, after the set-aside marker. |
| `list --token-status` | `BuildTokenStatus` appends `, login expires <clock> in <countdown>` or `, login expired <clock> (<age> ago)`. The past tense has its own wording, because `formatResetAt` clamps a negative countdown to `0m`. |
| `list --json`, `status --json` | The optional `loginExpiresAt` key, an ISO-8601 UTC string at second precision (`jsonout.LoginExpiryFields`), the same shape as `usageFetchedAt`. It is present whether or not `usage` is, and absent on an inactive set-aside row. For `status` it comes from the live login. |
| `status` | A dim line, `Login expires in 4d — renew with /login in Claude Code, then cswap add`, because `cswap login` refuses the active account. |
| TUI | The account card and the dashboard's remove and refresh rows (`stateNotes`). No Facade method is added. |
| Doctor | Nothing. A `Finding` would force exit 4. |

The warn window is resolved once, by `reporting.LoginWarnDays()`, from
`CSWAP_LOGIN_WARN_DAYS`. An unset, empty, non-integer or out-of-range value
gives 7, without clamping. `cswap login --warn-days` overrides it, validated by
the same `ParseLoginWarnDays` (0–90). There is no settings key: one would need
`SettingSpecs` decoupled from `AutoSwitchSettings`, because Save writes every
key under `autoswitch`. The window affects display only.

The monitor's mini rows and table rows carry no marker. `monitorRow` and
`miniLabelCell` deliberately take no clock, and the table's pricing
(`widestClock`) depends on that. An expired inactive slot still shows there,
through the sentinel below.

**The derived sentinel** (`reporting/collect.go` `staticUsageSentinel`). An
inactive row whose login has expired reads `jsonout.UsageReloginRequired`. The
check sits after the no-credentials check and before the `IsActive` block.

- Its refresh token can only be refused, so a fetch would spend a refresh that
  cannot succeed. The sentinel takes the slot out of the fetch set, forced or
  not. Its nil headroom keeps auto-switch and the usage-aware strategies off it.
- It is derived on every read and never persisted, so it clears as soon as a
  new login lands in the backup.
- The active row never gets it: its credential is the live login, which
  Claude Code owns.
- It yields to the slot's session profile (`sessionProfileHoldsLiveLogin`).
  The profile must have the same identity (`sessprofile.SessionIdentityDrifted`
  is false), an access token, and a login whose own hard expiry has not passed
  or is unknown. Its access token must also be one `fetchAccountUsage` would
  use: fresh, in which case the fetch reads usage through the profile, or
  expired but owned by a live session of the slot, in which case the fetch
  answers `token_expired` and refreshes nothing. A profile whose access token
  has expired with no live session does not count: the fetch would fall
  through to the dead backup, so the slot keeps the sentinel. The profile is
  read only for rows whose backup has expired.
- `fetchAccountUsage` re-checks the backup's hard expiry just before it falls
  back to the backup (`TryFetchUsageForAccount`). An expired login returns the
  `relogin_required` sentinel with no refresh and no fetch, so a profile that
  aged out, or whose session exited, between the sentinel's read and the
  fetch's read cannot spend a doomed refresh or record an auth-dead strike.
  Sentinel records are not persisted (`usage.Store.Record` ignores them).
- It adds no `usageStatus` value (decision 5).

The `relogin_required` note now reads `re-login needed — login expired or
refresh token dead; run: cswap login`, in both copies (`reporting/render.go`,
`tui/data.go`), which must stay identical. It is 71 columns; it was 82. It names
the bare command, because the note does not know the slot and the row may be
the active account. (Superseded on every surface that knows the row by A32:
the rendered notes name the slot, or Claude Code's /login on the active
account; this map is now only the account-agnostic base.) The first word, `re-login`, is kept, so the TUI's reason
floor is unchanged. The auto-switch quarantine event's recovery hint now reads
`Run 'cswap login <n>' to recover.` A quarantined slot is a switch candidate,
so it is never the active account.

### The needs-login list

`reporting.NeedsLogin(snap, now, warnDays)` (`reporting/needslogin.go`) runs
over `Snapshot(s, map[string]bool{})`. The empty non-nil fetch set means no
fetch and no refresh. Reasons, in the order a row lists them:
`relogin_required`, `login_expired`, `no_credentials`, `set_aside`,
`shared_token`, `login_expiring`. The last two expiry codes belong to login,
not to `usageStatus`.

- `login_expired` replaces `relogin_required` on the same row. The expiry is
  why the token is dead, so the cause is not reported twice.
- `login_expired` is read from the expiry, not from the sentinel. A slot whose
  sentinel a fresh session profile suppressed is still listed: its backup is
  expired, and a switch would install it.
- A set-aside row has no expiry reason and a nil `LoginExpiresAt`. Its stored
  credential is another account's, so the expiry says nothing about this
  account.
- `login_expiring` uses the marker's own rule, so a row is listed as expiring
  exactly when `list` would say `login expires in …`.
- API-key slots are excluded. Rows with any other reason come first, in
  numeric slot order. Then come the `login_expiring`-only rows, soonest first,
  ties by slot. The active row is listed, and `Loginable()` is false for it.

`NeedsLoginPayload` is the `--check --json` document: `{schemaVersion: 1,
warnDays, needsLogin: [{number, email, organizationName, organizationUuid,
alias?, active, reasons, loginExpiresAt?}]}`. `needsLogin` is `[]` when nothing
needs a login.

### cswap login

`cswap login [SLOT|EMAIL|ALIAS] [--check [--json]] [--warn-days N] [--sso]`
is pre-dispatched (`cli/login.go`, from `cli.go`'s switch, with `run()`'s
`stdinTTY` and `stdoutTTY`). The orchestrator is the new `internal/login`
package. It depends on `cerr`, `lifecycle`, `oauth`, `platform`, `printer`,
`reporting`, `session` and `store`, and only `cli` imports it.

**One process, the environment untouched.** cswap never sets
`CLAUDE_CONFIG_DIR` in its own environment. That rules out the
signal-goroutine environment race, and the allowlist trap in
`store/keychainlogins.go`. Each attempt runs these steps:

1. `store.NewLoginDir()` creates `<backupRoot>/login-tmp/r-<digits>/{cfg,work}`,
   all 0700, under the creation lock `<login-tmp>/.lock`. `cfg` is built once
   with `filepath.Join` and is never `EvalSymlinks`'d. The same string is
   `CLAUDE_CONFIG_DIR` for the child and the input to
   `sessprofile.KeychainServiceName`. The backup root has no
   `/var`→`/private/var` symlink and is not a shared `/tmp`.
2. `login.Runner.Interactive` runs `claude auth login`, with `--email <target>`
   for a named or chosen account and `--sso` when given. It never passes
   `--console`. The environment is `session.ChildEnv(environ, cfg)`: the five
   authentication-override variables are removed and `CLAUDE_CONFIG_DIR` is set
   verbatim. The cwd is `<root>/work`, so a project `.claude/` cannot run hooks
   or MCP servers under the new login. `session.Runner.Exec` cannot be reused,
   because it replaces the process image on POSIX. `OSRunner` uses `exec.Command`
   with inherited stdio, Start and Wait.
3. `LoginDir.Read()` reads the directory whatever claude's exit status.
   Identity and config text come from `cfg/.config.json` if present, else
   `cfg/.claude.json` (the `paths.GetGlobalConfigPath` precedence), parsed by
   the new pure `ccfile.ParseOAuthIdentity`. On macOS the credential comes from
   the hashed Keychain item first. An absent or blank item, or an unusable
   Keychain, falls back to `cfg/.credentials.json`; any other Keychain error is
   a `CredentialRead` error. Nothing depends on a shadow file existing on macOS.
   An API-key login is refused (`ErrLoginIsAPIKey`, a `Validation` error,
   pointing at `cswap add-token`): a managed twin `Claude Code-<hash>` (checked
   with `Exists`, which decrypts nothing), a `primaryApiKey` in the config, or a
   credential that looks like an API key. No credential or no identity is
   `ErrNoLogin`, with one exception: when the Keychain was unusable (a
   timeout, a locked Keychain, an ACL dialog, a `security` exit status other
   than 0 or 44), no `.credentials.json` exists, and the config does carry an
   `oauthAccount` identity, the sign-in completed and its login is most likely
   in the item cswap could not read. `Read` then returns a `CredentialRead`
   error that names the Keychain cause and says nothing was saved. It does
   not wrap `ErrNoLogin`, so login reports the real cause and offers no retry.
   With no identity, the unusable Keychain still gives `ErrNoLogin`.
   `Discard` is unchanged: the item is still deleted at teardown.
4. The identity rules below are applied. Then
   `lifecycle.AddAccountWith(s, AddOptions{…})` runs with a `SnapshotSource`
   of exactly the bytes read.
5. `LoginDir.Discard()` runs.

**`AddAccountWith`** (`lifecycle/add.go`, `source.go`). `AddAccount` keeps its
signature and delegates with the live source, so `core.Switcher.AddAccount`,
`tui.Facade.AddAccount` and A13 are untouched. A `Source` (`Identity`,
`Credential`, `ConfigText`) replaces the six places that read the live login.
`LiveSource` re-reads at each call, at the same points as before, so the A29
fingerprint binding is unchanged. `SnapshotSource` returns the same bytes
every time, so what the user confirmed is exactly what is stored. Login passes
these options:

- `KeepRecordedActive` skips both `setActive` sites (refresh-in-place and new
  account). The roster's active account does not move, and the live login is
  not the login being saved.
- `Expect{Email, OrgUUID, Slot}` is checked against the source identity before
  the network call. Under the lock, before any write, it is checked again:
  the identity is re-read, and with `Slot` set, `FindAccountSlot` must still
  return that slot. A removed or moved account is refused; it does not become
  a new account.
- `RefuseUnauthorized` reuses the status of the one `ProfileDetailed` call the
  owner check already makes. A 401 on an unexpired access token means the login
  was revoked before it could be saved, so the add is refused before the lock.
  Every other outcome fails open. There is no refresh probe (decision 7).

`migrateOrgFields` still reads the real live login, so nothing is backfilled
from the throwaway login. Refresh-in-place, `rejectTokenHeldElsewhere`,
set-aside lifting and `clearDeadToken` are inherited unchanged, except that
refresh-in-place now refuses an API-key record (`kind: api_key`) for every
source, live or snapshot (§6 deviation 15). Refusals for a
snapshot source say "the new login" and point at `cswap login`; the live
source's text is byte-identical to before. `AddAccountWith` returns only an
error, so it cannot tell a cancelled overwrite question from success. Login
therefore re-reads the roster afterwards and checks that the identity is in the
intended slot.

**Identity rules** (`login.decide`). They are checked after the sign-in is read
and before any write:

- **The live account** (`store.GetCurrentAccount`, re-read at each check) is
  refused on every path, including the menu's `n` and the mismatch's `a`. A
  named live target is refused before claude starts. If a second lineage were
  saved into the live account's slot, the next switch away would classify the
  live login as `own-rotated` (`switching/classify.go`) and write it over the
  fresh backup (decision 4).
- **An identity held by more than one slot** is refused.
- **A different account than the target.** The user picks r (retry in a fresh
  profile), a (save the login under its own account, or as a new one), or q.
  Nothing is written before the answer. The q line reads `q) discard this
  login`, not "and quit": from the menu, q ends only that round. The r hint
  depends on the mismatch. A different email gets `r) retry as <email> (sign
  out of <other> in the browser first)`. The same email in another
  organization gets `r) retry as <email [Org]> (choose that organization when
  signing in)`, because signing out would sign the same user back in.
- **A numeric empty slot whose sign-in is managed in slot M.** The user picks
  between refreshing M in place and quitting (`q) discard this login and
  quit`, which is right there because only a named run reaches this prompt);
  the message points at `cswap move`. The silent migration in `add.go` is
  never triggered.
- **The same email in a different organization** is a different account from
  the target, and the prompt never words it as a refresh of the target. It is
  offered as a new account, or as a refresh of its own slot when that identity
  is already managed.
- **An identity held by an API-key account** is never offered as a refresh:
  `refreshInPlace` would refuse it (§6 deviation 15). On the menu's `n` and on
  a numeric empty slot the sign-in is refused (`apiKeyHeldRefusal`) before
  any refresh question. On a named-account mismatch the a option is withheld,
  a dim note says why, and the prompt is `Choose r or q: `.
- **A numeric empty slot target** is added with `Slot=&N` and
  `AssumeYes=false`, so add's "was free, now holds X" abort still protects it.
  The menu's `n` passes `Slot=nil`, even though it showed the next number.
  Passing `&K` would reopen the silent same-identity migration if the identity
  were registered meanwhile.

**Locks.** No lock is held while claude runs. `AddAccountWith` takes the roster
lock itself and is never called inside `WithRosterLocked`. `NewLoginDir` and
`SweepLoginDirs` take only `<login-tmp>/.lock` and non-blocking owner
try-locks, and are called outside the roster lock. All Keychain calls are made
outside it. Locks are never nested.

**Liveness and the sweep** (`store/logindir.go`, `logindir_unix.go`). Each
round holds an flock on `<root>/owner.lock` for its lifetime. The descriptor is
close-on-exec, so claude cannot keep a dead round alive. The lock file is
created and locked under a temporary name and then renamed into place, so a
probe never takes a lock before its owner does. Probes are real try-locks that
open the existing file read-only, never follow a symlink, and never create,
truncate or `MkdirAll`. `filelock.Acquire` does all three, so it cannot be the
probe. Windows gets stubs on which every probe reads "unknown", which counts as
live.

`SweepLoginDirs` runs at the start of every interactive `cswap login`. It
considers only real, non-symlink directories directly under `login-tmp` whose
names match `^r-[0-9]+$`. Under the creation lock it claims each one whose
`owner.lock` it can try-lock, or that has none: such a directory crashed before
its lock existed. Outside the lock it deletes the hashed item and the twin if
present, with the service recomputed from the path and never from the
directory's contents, and then the directory. Leftovers are discarded and never
offered for adding (decision 9). `excludedLoginServices` gains the service of
every login directory not provably dead. A concurrent `doctor --keychain
--prune-keychain` therefore cannot remove an in-flight login, and a dead
leftover stays visible as an orphan.

**Cleanup on every exit path.** `LoginDir.Discard` runs once (`sync.Once`). It
touches no environment and does no logging, so the signal goroutine may call
it. It is deferred, registered with `lifecycle.RegisterCleanup`, and handed to
the SIGHUP/SIGTERM handler. Its Keychain steps run on macOS only:

- After `MarkAdded(snap)`, the hashed OAuth item is deleted only if it still
  holds the exact bytes `Read` saw. Otherwise it is left, with a warning, for
  `doctor --keychain` to show (`ErrKeychainLoginChanged`).
- Without `MarkAdded` (retry, quit, refusal, signal, sweep), the item is
  deleted if present. This is safe because the service derives only from a
  directory this code created.
- The managed twin is deleted only if present. The allowlist regex in
  `store/keychainlogins.go` refuses it, so `logindir.go` uses its own
  accessors.
- Then `cfg`, `work` and the root are removed, even if a Keychain step failed,
  and the owner lock is released last. Claude Code's `<cfg>.lock` lands inside
  the root, so one `RemoveAll` covers it.

| Path | Handling |
|---|---|
| Normal return, error or panic | The deferred `Discard`. |
| Ctrl-C while claude runs | Swallowed (below). |
| Ctrl-C at a cswap prompt | The existing path: `RunCleanups` (which includes `Discard`), the note, exit 130. |
| SIGHUP / SIGTERM | The login-scoped plan (below). |
| SIGKILL or crash | The next interactive `cswap login` sweeps. |

**Signals** (`cli/sigint.go`, `login/runner.go`). `installSigint` used a
one-shot `<-ch` followed by `os.Exit(130)`. It is now `sigintLoop`, which
handles every SIGINT in turn. One that arrives while `sigintSuspended` is set
is swallowed. The first one that arrives otherwise cancels and exits 130.
`suspendSigint()` sets the flag and returns a `resume` that restores the prior
state (LIFO, idempotent). Login brackets each `Interactive` call with it, passed
in as `Options.SuspendSigint`, because `login` cannot import `cli`. claude is
in cswap's foreground process group, so it receives the same Ctrl-C and decides
what it means. `signal.Ignore` is never used: SIG_IGN survives exec, and the
child would inherit a SIGINT it could never receive, while a caught signal is
reset to the default in the child.

SIGHUP and SIGTERM are caught by `login.WatchTermination` for the lifetime of
each attempt; `stop` unregisters the handler. `PlanTermination(sig,
childRunning)` is pure. With a child the plan is silence, forward SIGTERM, wait
up to `TermGrace` (3s), kill, discard, exit 128+signal. Without one it is
silence, discard, exit. After a kill, `Execute` waits up to `KillGrace` (1s)
for the child to be reaped before it discards, so a dying child does not write
into a directory being removed. `Runner` gained `Child()`, which the design's
two-method seam lacked, and `Terminate()`, which the handler calls instead: it
latches the runner shut and reads the child in one step, under the runner's
mutex. Once latched, `Interactive` returns `ErrRunnerTerminated` before
`cmd.Start` (`FakeRunner` has the same latch and records no call), so a
signal that arrives before claude starts means claude is never started and
no child is orphaned outside the plan.
The Discard hook also runs `lifecycle.RunCleanups` to restore terminal echo.
Because silence is the plan's first step and precedes the forwarded SIGTERM,
the orchestrator checks for it when claude returns and ends the attempt there:
a login completed just before the signal is neither read nor saved. A
claude that is killed may leave the terminal in raw mode, and cswap does not
restore it.

**CLI surface.** The interactive form needs a TTY on both stdin and stdout. It
is refused with exit 2 before the switcher is built and before anything reads
stdin, so the shared prompt reader never swallows piped bytes. The TTY check
comes before the Windows check. Windows is refused with `cerr.Session`, and WSL
counts as Linux (decision 6). `--check` is read-only and works everywhere. It
rejects an account argument and `--sso`, and `--json` requires it.
`login.Check` returns `([]NeedsLoginRow, error)` and calls `SequenceMigrated`
first: the snapshot reads a corrupt or unreadable `sequence.json` as no
accounts, which would print `No account needs a login.` and exit 0. The
error is rendered through `renderDomainError` (exit 1, the JSON error
envelope under `--json`); an absent file is still `(nil, nil)`. The menu
calls `SequenceMigrated` before every listing and refuses the same state.
Exit codes:
0 ok; 1 a domain error (for `--check`, including an unreadable roster), a
named target not added, or a menu with a failed round;
2 usage or no TTY; 4 when `--check` lists anything (decision 2, shared with
doctor's "findings remain"); 129 or 143 on SIGHUP or SIGTERM; 130 on SIGINT at
a prompt.

### Decisions

1. Launch `claude auth login`, not the REPL, with no REPL fallback. The user
   never sees a REPL, so the `/exit` and `/logout` hazards of A27's recipe do
   not arise. The "No login found" message says the sign-in did not complete,
   and adds `(claude exited N)` when that is non-zero.
2. `--check` exits 4 when any account needs a login.
3. Warn window: `--warn-days` > `CSWAP_LOGIN_WARN_DAYS` > 7, range 0–90. No
   settings key.
4. The active account is refused, with guidance: `/login` in Claude Code, then
   `cswap add`, or switch away first.
5. No new `usageStatus` value: `relogin_required` plus the optional
   `loginExpiresAt` key.
6. Windows is refused.
7. No refresh probe for revocation. It would spend a generation, and a lost
   response could leave a spent token. The profile 401 and the missing-login
   check stand in for it, and `invalid_grant` → `TokenDead` remains the
   backstop.
8. A manual `switch` onto an expired-login slot is unchanged, as it is for a
   `TokenDead` slot.
9. The sweep discards leftovers.
10. Defence in depth in `autoswitch` (a `login-expired` freshen status that
    quarantines an expired target) is deferred and not built. The sentinel
    already keeps expired slots out of the candidate list. If it is built, the
    new status needs an explicit case in `autoswitch/tick.go`'s status switch,
    because the default branch performs the switch.

### Open risks

- **Claude Code's behaviour in a fresh config dir is unmeasured.** Unknown:
  whether a config-dir login on macOS also writes `.credentials.json`; the
  Keychain account name it uses compared with `keychain.AccountName()`; whether
  a helper process outlives `auth login` and rewrites the item; and whether
  `/usr/bin/security` prompts when reading an item claude just created. The
  code reads the Keychain item first and the file second, and depends on
  neither existing.
- **Clock skew.** A fast clock sentinels a live slot early. That is
  recoverable, but auto-switch skips the slot meanwhile. The 2-minute slack is
  a guess.
- **Legacy records** whose org was backfilled as `""` from a backup config hit
  the "same email, different organization" prompt, and "add as new" then
  creates a duplicate the user must remove.
- **Linux leak window.** After SIGKILL the plaintext refresh token stays in a
  0700 directory under the backup root until the next interactive
  `cswap login`.
- **A sweep racing a mismatched after-add Discard.** If the after-add
  compare-and-act leaves the item on purpose, a sweep running in the
  microseconds before `rmdir(root)` sees no `owner.lock` and deletes the item.
  The only loss is an orphan that `doctor` would have shown.
- **Expiry and refresh.** `status` reads the live credential before
  `CollectUsageEntries`, so a refresh during that pass does not change the
  displayed expiry. That is right only while refreshing never moves
  `refreshTokenExpiresAt`. That is assumed, not measured.
- **Background refresh write-backs are not compare-and-set** (follow-up). The
  reporting fetch (`reporting/fetch.go`'s persist callback) and auto-switch's
  freshen (`autoswitch/freshen.go`) write a refreshed credential back with
  `PersistBackupCredentials`, which does not check that the slot still holds
  the lineage the refresh started from. A refresh of a slot's old lineage in
  flight while `cswap login` saves a new login into that slot can therefore
  overwrite the new login. The window is one refresh round trip, so it is
  rare, but the loss is silent: the slot is back on the old login and its old
  hard expiry, and the new login's item is already discarded. Not fixed here.

Reverting each piece reddens a named test:

- the accessor's known/unknown rule: `TestRefreshTokenExpiresAt`. Its bound
  rows pin both ends as inclusive: exactly `1e12` and exactly `1e14` are known
  (each with its expected time), `999999999999` and `100000000000001` are
  unknown. Raising or lowering either bound, or making either comparison
  strict, should redden one of those four rows. The slack: `TestLoginExpired`, and the
  boundary rows of `TestStaticSentinel_ExpiredLoginRule`. The countdown:
  `TestLoginCountdown`;
- the token-status clause in both tenses: `TestBuildTokenStatusLoginSuffix`
  and `TestRenderAccounts_TokenStatusLoginClause`;
- the `loginExpiresAt` key, present only when known: `TestAccountRowLoginExpiresAt`;
  in `list --json`, from the live login on the active row:
  `TestBuildListPayload_LoginExpiresAt`; in `status --json`:
  `TestStatusPayload_LoginExpiresAt`; in the snapshot: `TestSnapshot_LoginExpiresAt`;
- the warn window: `TestLoginWarnDays` and `TestParseLoginWarnDays`; the
  marker's wording and edges: `TestLoginExpiryMarker`; on the human list:
  `TestRenderAccounts_LoginExpiryMarker`; on `status`:
  `TestRenderStatus_LoginExpiryLine`; on the TUI card:
  `TestAccountCardLoginExpiryMarker`; in the dashboard rows:
  `TestStateNotesLoginExpiry`;
- the derived sentinel's `!info.IsActive` guard:
  `TestStaticSentinel_ExpiredLoginRule` and `TestCollect_ExpiredLoginSentinel`,
  which also pins that the slot is never fetched, even by name;
- the session-profile exception: the fresh, unknown-expiry and no-identity
  cases of `TestCollect_ExpiredLoginSessionProfileException`; its drift check:
  that test's drifted case. Every case there also asserts zero refreshes,
  against a backup whose access token has expired. The live-session half
  (`|| len(s.LiveSessionPidsFor(…)) > 0`): that test's "expired access
  token, live session" case, which expects `token_expired`; the expired
  access token with no session counting as no exception:
  `TestStaticSentinel_ExpiredAccessProfileNoSession`. That test's "expired
  access token, no live session" case does not isolate the collect.go guard,
  because the fetch re-check below also catches it;
- the fetch's re-check of the backup's expiry before it falls back to the
  backup: `TestFetchAccountUsage_ExpiredBackupLoginNeverRefreshes` (zero
  refreshes, zero fetches, the `relogin_required` sentinel);
- no expiry on an inactive set-aside row (`LoginExpiresAt`'s set-aside guard),
  on the accessor, the human list, `list --json` and the snapshot:
  `TestSetAside_NoLoginExpiry`, whose active-row assertion also pins
  `&& !i.IsActive`;
- the relogin note, in either copy: `TestUsageEntryLines_SentinelNote` and
  `TestSentinelLabel`; the quarantine hint:
  `TestQuarantineEventHumanNamesCswapLogin`;
- the needs-login order by numeric slot, and `login_expired` replacing
  `relogin_required`: `TestNeedsLogin_ReasonsAndOrder` and
  `TestNeedsLogin_FromStoreSnapshot`; `warnDays` 0:
  `TestNeedsLogin_WarnDaysZero`; the document: `TestNeedsLoginPayload` and
  `TestNeedsLogin_Empty`;
- `KeepRecordedActive` at each `setActive` site: one row each of
  `TestAddWithKeepRecordedActive`; the source at the refresh-in-place sites:
  `TestAddWithSnapshotRefreshesItsSlotInPlace`, and at the new-account sites:
  `TestAddWithSnapshotAddsANewAccount`; the nil source as the live login:
  `TestAddWithNilSourceIsTheLiveLogin`;
- the pre-lock `Expect` check: the zero-profile-call assertion of
  `TestAddWithExpectMismatchWritesNothing`; the in-lock identity re-read and the
  slot check: the matching subtests of `TestAddWithExpectRecheckedUnderTheLock`;
  `RefuseUnauthorized`: the first row of `TestAddWithRefuseUnauthorized`; the
  empty-slot newcomer abort: `TestAddWithSnapshotEmptySlotNewcomerAborts`;
- the refusal wording: `TestAddLiveRefusalWordingUnchanged` for `cswap add`,
  `TestAddWithSnapshotRefusalsNameTheNewLogin` for the new login;
- the login dir: its layout and modes, `TestNewLoginDirLayout`; the probe that
  never creates a lock, the no-lock case of `TestLoginDirOwnerLockLiveness`;
  `.config.json` precedence, `TestLoginDirReadConfigPrecedence`; the Keychain
  first, `TestLoginDirReadKeychainFirst`; no Keychain call off macOS,
  `TestLoginDirReadOffMacOSNoKeychain` and `TestLoginDirDiscardOffMacOSNoKeychain`;
  the API-key refusal, `TestLoginDirReadRefusesAPIKey`; no login,
  `TestLoginDirReadNoLogin`; an unusable Keychain with no file and an
  identity present reported as a `CredentialRead` error, not `ErrNoLogin`,
  the "identity present" subtest of `TestLoginDirReadUnusableKeychainNoFile`,
  and its `ok &&` condition, that test's "no identity" subtest; the parser,
  `TestParseOAuthIdentity`;
- refresh-in-place refusing an API-key record (§6 deviation 15), for
  `cswap add` and the login snapshot: the subtests of
  `TestAddRefusesToRefreshAnAPIKeyAccount`;
- `Discard`: the after-add compare, the rotated case of
  `TestLoginDirDiscardAfterAddCompareAndDelete`; delete-if-present,
  `TestLoginDirDiscardDeletesIfPresent`; the twin's `Exists` guard,
  `TestLoginDirDiscardManagedTwinOnlyIfPresent`; `sync.Once`,
  `TestLoginDirDiscardOnceConcurrent`;
- the sweep's symlink and name filters: `TestSweepLoginDirs`; not creating
  `login-tmp`: `TestSweepLoginDirsNoParent`; the live-dir exclusion:
  `TestKeychainLoginsExcludeLiveLoginDir`;
- the SIGINT loop's suspension check: `TestSigintLoopSwallowsWhileSuspended`;
  resume: `TestSigintLoopCancelsAfterResume` and
  `TestSuspendSigintSetsAndRestores`;
- `ChildEnv`: `TestChildEnvScrubsAllFiveOverrides`,
  `TestChildEnvSetsConfigDirOnceVerbatim` and `TestChildEnvLeavesInputUntouched`;
- the termination plan: `TestPlanTerminationWithChild` and
  `TestPlanTerminationWithoutChild`; its execution: `TestExecuteChildExitsWithinGrace`
  and `TestExecuteKillsAfterGrace`; forwarding to the running child:
  `TestHandleTerminationForwardsToRunningChild`; the handler latching the
  runner through `Terminate` rather than `Child`:
  `TestHandleTerminationLatchesTheRunner`; `OSRunner.Interactive` refusing to
  start after the latch: `TestOSRunnerRefusesToStartAfterTerminate`;
- in the orchestrator, `KeepRecordedActive`, `--email`, `ChildEnv` and the
  `work` cwd: `TestRunNamedAccountRefreshesInPlace`; `--sso`:
  `TestRunPassesSSOThrough`; `Expect.Slot`: `TestRunTargetRemovedWhileSigningIn`;
  `RefuseUnauthorized`: `TestRunRefusesARevokedLogin`; the live-account check
  in preflight and after capture: the subtests of `TestRunRefusesTheLiveAccount`;
  the duplicate checks: `TestRunRefusesADuplicatedIdentity`; the deferred
  `Discard`: `TestRunCleansUpOnEveryPath`; `MarkAdded`:
  `TestRunAfterAddDeletesOnlyTheItemItRead`; the SIGINT bracket:
  `TestRunSuspendsSigintOnlyWhileClaudeRuns` and
  `TestLoginRunsClaudeWithSigintSuspended`; the stop after a SIGHUP/SIGTERM
  (nothing read, asked or written once the handler has silenced the run):
  `TestRunStopsAfterATerminationSignal`; the sweep:
  `TestRunSweepsLeftoversAtStart`; the TTY gate:
  `TestLoginRefusesWithoutTerminal`; `CheckExitCode`:
  `TestWriteCheckAndExitCode` and `TestLoginCheckExitStatusAndJSON`;
  the `--warn-days` precedence: `TestLoginCheckWarnDaysPrecedence`;
- the corrupt-roster refusal: in `login.Check`, `TestCheckRefusesACorruptRoster`;
  in `runLoginCheck`, human and `--json`, `TestLoginCheckRefusesACorruptRoster`;
  in the menu, `TestRunMenuRefusesACorruptRoster`;
- the mismatch prompt: the same-email retry hint,
  `TestRunSameEmailOtherOrgRetryHintNamesTheOrganization`; the q label without
  "and quit", `TestRunMenuMismatchQuitLabelDoesNotPromiseQuit` and
  `TestRunMismatchRetryUsesAFreshProfile`; an API-key-held identity never
  offered as a refresh, the "menu n", "numeric empty slot" and "mismatch"
  subtests of `TestRunNeverOffersARefreshOfAnAPIKeyAccount`.

These pins have no guarded line to revert. Each reddens on a planted change
instead:

- a `signal.Ignore` call anywhere in `cli` or `login`: `TestSigintNeverIgnored`
  and `TestLoginNeverIgnoresSignals`, which scan the packages' ASTs;
- a non-zero claude exit treated as a failure:
  `TestRunNonZeroClaudeExitStillAdds`;
- one `LoginDir` reused across a retry: `TestRunMismatchRetryUsesAFreshProfile`;
- the test harness's "nothing was written" check missing Keychain writes:
  `TestStoreBytesSeesKeychainWrites`, which reddens if `storeBytes` stops
  folding in `keychain.Fake.Snapshot()`.

Three checks are redundant by design. Removing one alone leaves its test
green; each reddens only together with the backstop named:

- the sweep's explicit `fs.ModeSymlink` arm in `loginDirRoots`: `DirEntry.IsDir`
  reports a symlink's own type, so `!e.IsDir()` already skips it. What
  `TestSweepLoginDirs` pins is that no symlink is followed: replacing the
  check with a symlink-following `os.Stat` reddens it;
- the derived sentinel's skip in the collector, and the session-profile
  exception's drift check: `fetchAccountUsage` re-checks the backup's hard
  expiry before falling back to it, so either guard removed alone still reads
  `relogin_required` with no fetch. With that re-check also removed,
  `TestCollect_ExpiredLoginSentinel` and the drifted case of
  `TestCollect_ExpiredLoginSessionProfileException` redden.

Measured on 2026-12-07, at the tree committed with this section: 175
mutation probes, one edit each (two for the backstop pairs) applied in
isolated copies, every test named in this section reddened by at least one,
and none of the probes not listed above as redundant stayed green. A plant
writing a slot backup before a refused round's return stayed green on macOS
before `storeBytes` folded in the fake Keychain and reddens after.

---

## A31. Rate-limited usage reads: shown as such, and a refresh that waits for the server (Go-side deviation from Python)

The lead's reading of the asus-01 log on 2026-12-08 (not re-measured here):
since November, 2,417 of the log's 2,419 `http-429`s hit the active account,
or the one just switched away from. Each 429 carried a Retry-After of 3 to
300 seconds. Idle accounts almost never got one, and there was no per-machine
burst. The usage endpoint enforces a per-token request budget, and every
client of the token shares it (A26). On the active account the running Claude
Code sessions spend that budget, and cswap's polls of that account then fail
for hours.

Two things were wrong with how cswap handled this.

- **The row looked like a failure.** The TUI card showed dimmed bars and an
  age, or `usage unavailable · http-429` when there was no reading. `cswap
  list` showed `usage unavailable (http-429)` or the bars with no hint of the
  429. The reading was not broken. It was the best measurement available, and
  for the active account the engine was already projecting it forward (A28).
- **`r` spent a request the server had refused.** A27's forced refresh ignored
  the failure backoff. Pressing `r` sent one more request on the active token
  inside the window the server had named, and that request was almost certain
  to be refused.

### The shared projection

`autoswitch.rateLimitedProjection` and `burnOpts` move, unchanged, to the new
substrate package `internal/ratelimit` as `Projection` and `BurnOpts`. That
lets `reporting` show the engine's own estimate. The first clause is now
written `!entry.RateLimited()`, which is the same test as `Sentinel != "" ||
LastError != "http-429"` by De Morgan's law. The engine keeps `rateNote`,
`projectedHeadroom` and `maxProjectedPct`. The move does not go into `usage`,
because `usage` cannot import `oauth` and its map-based mirrors of
`relevantWindows`/`accountHeadroom` differ from `oauth`'s on NaN/Inf pct and
on empty scoped names. It does not go into `reporting` either, because
`autoswitch` must not import `reporting`. The autoswitch rate-limit tests are
unmodified and serve as the identity pin.

### Display

`usage.UsageEntry.RateLimited()` is true when the latest **recorded** fetch
was a 429 and no sentinel overrides it. Sentinel records are never recorded,
and every success and `ClearDeadToken` clear `lastError`.
`reporting.AccountSnapshot.RateLimit` (`*reporting.RateLimit{BySessions,
Estimate}`) is derived once per snapshot, following the A18 pattern:

- `BySessions` is `IsActive`. No process is scanned.
- `Estimate` is `ratelimit.Projection(...).Pct` for the active account only.
  Projection's inputs are the engine's: the hosted engine's pinned models
  (`resolvePollInputs`) and the burn options from the settings file. The
  figure is the raw projection. It is clamped to [0, 100] for printing, and
  it is neither `projectedHeadroom`'s 99.9 cap nor the engine's inside-trust
  "only ever raise" rule. It can sit below the last reading when a window
  reset fell inside the blind stretch. An inactive account gets no estimate,
  because the projection's machine-wide rates describe the default login's
  load, which an idle account is not carrying.

The wording comes from one owner (`RateLimit.Note`, `Head`, `EstimateText`,
`RetryIn`):

| Case | Note |
|---|---|
| Active, projection, window ahead | `rate-limited by your running sessions · estimated ~62% · retry in 3m` |
| Active, no projection, window ahead | `rate-limited by your running sessions · retry in 3m` |
| Active, window elapsed or none | `rate-limited by your running sessions · estimated ~62%` / `rate-limited by your running sessions` |
| Inactive, window ahead | `rate-limited by the usage endpoint · retry in 3m` |
| Inactive, window elapsed or none | `rate-limited by the usage endpoint` |
| Short form (TUI card too narrow) | the head becomes `rate-limited`; the other clauses stay |

`retry in Xm` is the wait the usage endpoint asked for, rounded up to whole
minutes with a minimum of `1m`, and it is dropped once the wait has passed.
In the TUI, `r` fetches once that wait is over. cswap's own next unattended
attempt follows its failure backoff, which can be longer, so re-running
`cswap list` after X minutes may still show the row rate-limited, without the
clause. No surface shows a countdown for cswap's backoff.

The surfaces that changed:

- **TUI account card** (`accountCardText`): this is the active card on the
  dashboard and auto screens, and every card on the switch screen and the
  watch page. The note goes on the line after the header, and the bars follow
  as before. With no reading, the note stands alone. The width ladder measures
  display width with `lipgloss.Width`, not bytes, because `·` is two bytes.
- **`cswap list` and `cswap status` (human)**: `accountUsageLines` prints the
  note first, dimmed like a sentinel note, and then the last reading's tree
  with its usual `· 2h ago`. A non-429 failure still reads `usage unavailable
  (<err>)`. `usageEntryLines` is unchanged.
- **Refresh submenu**: a row inside the server's window gets `(rate-limited ·
  retry in 3m)`. Only `refreshEntries` adds this; the `stateNotes` shared with
  the remove and disable lists do not.

The surfaces that did not change: the monitor's mini rows and window table
for inactive accounts, and the Next best candidates panel. Idle accounts
almost never get a 429, and the switch and watch cards already show the note.
The note also shows inside the trust hour. The state is the same there, and
only trust differs.

### JSON

`list --json` rows and the `status --json` `active` object gain one optional
key, `usageRateLimited: true`, present exactly when `entry.RateLimited()`,
whatever `usageStatus` says. `usageStatus` and `usage` are unchanged. There is
no retry-time key: the server's window is not when a later `cswap list --json`
would fetch, a script cannot force a fetch, and schemaVersion 1 keys are
permanent. There is no estimate key, because an estimate is not a measurement.
The name follows the `usageStatus`/`usageFetchedAt` family. A bare
`rateLimited` would read as "this account hit its quota", next to `atLimit`
and the credential's `rateLimitTier`.

### Forced refresh

A forced reserve (`rowEligibleForced`) now refuses a slot inside the server's
Retry-After window of a 429, on top of the dead token and the live claim. It
still ignores the poll plan, the serve TTL and cswap's own failure backoff,
including any part of `backoffUntil` beyond the server's window. A27 exists to
override cswap's pacing, not the server's. The unforced `rowEligible` is
unchanged, because its `backoffUntil` already lasts at least the server's
window.

The window is persisted as a new optional row key, `retryAfterUntil` (epoch
seconds), owned by `Record`. A failure with `Error == "http-429"`,
`RetryAfterS != nil` and `*RetryAfterS > 0` writes `now + min(RetryAfterS,
RetryAfterFloorCapS)`, with the cap at 900s. Every other outcome deletes the
key. NaN fails the `> 0` test, and +Inf is capped. `ClearDeadToken` deletes the
key too, because a new credential is a new token with its own budget.
`failureBackoffS` and `backoffUntil` are untouched.

One rule reads the window, `usage.retryAfterRemaining`: it is active iff
`lastError == "http-429"` and `0 < until − now ≤ RetryAfterFloorCapS`. The
store's row check, `UsageEntry.RetryWait`, `AccountSnapshot.RetryWait`, the
note's retry clause, the toasts and the submenu note all go through it. The
`lastError` guard makes a window left behind by a writer that does not know
the key inert. The upper bound makes inert a window `Record` cannot have
written at this clock: a clock stepped back, or a hand-edited or corrupt file.
Both fail open, toward a forcible slot.

A 429 with no Retry-After, or with an HTTP-date one (`parseRetryAfter` returns
nil for those), names no window and stays forcible. So does `Retry-After: 0`,
and so does any non-429 failure, even one with a Retry-After.

### Compatibility

`usage.SchemaVersion` stays 2, because a bump would make Python read the whole
file as empty. Adding a row key is safe by the reasoning in spec 04§2.5:
Python builds `UsageEntry` field by field, so unknown keys are ignored, and
mutates rows in place under `_mutate`, so unknown keys survive. This was not
measured against a live claude-swap. Go already relies on the same behaviour
for `claimedAt` (A27) and for `history`, `tier` and `burnLog` (A28).
`lastGood` is untouched, so A1's round-trip is unaffected.

### TUI keys

The TUI words the window, and the store decides. `refreshAccount` and
`refreshAll` queue every account they did before, windowed or not. The
snapshot can be seconds old, a window lifted since it was taken must not cost
the user a refresh, and a refused forced reserve costs nothing. The snapshot's
`RetryWait` chooses the toast only:

- one account: `<name> is rate-limited · retry in 3m`;
- all accounts, none windowed: `Refreshing usage for all accounts…`
  (unchanged);
- one windowed: `Refreshing usage for all accounts… (skipping <name>: retry
  in 3m)`;
- k > 1 windowed: `Refreshing usage for all accounts… (skipping k
  rate-limited accounts)`;
- every account windowed: `<name> is rate-limited · retry in 3m` when there is
  one account, else `Every account is rate-limited · retry in Xm`, with X the
  soonest window.

### Limitations (recorded, not fixed)

- A token rotated outside cswap keeps the old window for at most 900s. That
  covers Claude Code refreshing the active login and an in-session `/login` to
  the same account. Only `ClearDeadToken` (add, add-token, import, adopt,
  login) lifts it early.
- Python writers and pre-A31 Go writers neither clear nor renew the key. The
  `lastError` guard makes a stale window inert after their success, other
  failure or `clear_dead_token`. Their 429 writes no window of its own, but it
  does not clear one a Go writer left: an older Go-written window with time
  remaining is honoured again, for at most 900s from the Go 429 that set it.
  Otherwise the slot is forcible after their 429, as it was before A31.
- `BySessions` is `IsActive`. An active account with no session running still
  reads "by your running sessions". The account just switched away from, and
  an inactive account pinned by `cswap run`, read "by the usage endpoint". Both
  heads are true of the endpoint's behaviour. Only the attribution is a
  heuristic, and the 2,417-of-2,419 measurement backs it.
- The engine projects on its own tick's entry and models, and the TUI on the
  snapshot's, so the figures can differ by a few tenths. A `cswap auto --model
  X` in another process is not visible to `list`, which reads settings.

Out of scope and unchanged: `cswap auto`'s log line and JSONL (`usage unknown
(http-429)`, `fetchErrors`), the engine's `active-rate-limited` event text,
the monitor's mini rows, and the existing NaN path in `failureBackoffS`.

### Pins

No agent ran the suites for this section. Each line below states the intended
mutation and the test that must redden. The redden itself is the lead's to
record.

- the window write, or its 900s cap, dropped from `Record`:
  `TestRecordKeepsServerRetryWindow`;
- the delete on success, the write widened to any error with a Retry-After,
  or `> 0` relaxed to `>= 0`: the subtests of
  `TestRecordDropsServerRetryWindow`;
- the forced row check removed, replaced by a `backoffUntil` test, or made
  non-strict at the window's end: `TestReserveForcedHonorsServerRetryWindow`
  and `TestCollect_ForcedSkipsServerRetryWindow`;
- the `lastError` guard dropped: `TestReserveForcedIgnoresAWindowWithoutA429`;
- the plausibility bound dropped: `TestReserveForcedIgnoresAnImplausibleWindow`;
- `retryAfterUntil` dropped from `ClearDeadToken`'s delete list:
  `TestClearDeadTokenDropsServerRetryWindow`;
- `Entries` not reading the key, or `RateLimited` or `RetryWait` ignoring the
  sentinel: `TestEntryRateLimitState`;
- `Projection`'s first clause narrowed to the `lastError` test:
  `TestProjectionExclusions`; its 5h exclusion or its at-limit guard dropped:
  `TestProjectionExclusions` and the unmodified autoswitch rate-limit tests;
  `* 3600` dropped from `BurnOpts`:
  `TestBurnOptsFromSettings`;
- the estimate given to an inactive account, or `BySessions` set
  unconditionally: `TestRateLimitOf`;
- `RetryIn` flooring, or the retry clause printed outside the window:
  `TestRateLimitNoteWording`;
- `accountUsageLines` falling back to `usageEntryLines`:
  `TestAccountUsageLines_RateLimitedNoteThenBars`; `renderAccounts` passing
  `false` for the active row: `TestRenderAccounts_RateLimitedRows`;
  `renderStatus` keeping `usageEntryLines`: `TestRenderStatus_RateLimited`;
- `usageRateLimited` emitted unconditionally, omitted, or `usageStatus`
  changed: `TestRateLimitFields`, `TestAccountRowRateLimitedKeys`,
  `TestBuildListPayload_RateLimitedKeys`,
  `TestBuildStatusPayload_RateLimitedKeys`;
- the snapshot field left unset: `TestSnapshotCarriesRateLimit`;
- the card's note skipped, its bars dropped, the old `usage unavailable` branch
  kept first, the full head forced at any width, or `BySessions` ignored:
  `TestAccountCardRateLimitedActive`, `TestAccountCardRateLimitedNoReading`,
  `TestAccountCardRateLimitedShortForm`, `TestAccountCardRateLimitedInactive`;
- the toast branch dropped, the queue gated in the TUI, a refresh-all variant
  reworded, or the toast chosen on `RateLimit != nil` instead of the window:
  `TestRefreshKeySwitchScreenNotesServerRetryWindow`,
  `TestRefreshAllNotesServerRetryWindow`,
  `TestRefreshKeyForcesOnceTheServerWindowEnds`;
- the submenu note dropped: `TestRefreshMenuNotesServerRetryWindow`.

One pair is redundant by design. `ClearDeadToken`'s deletion of
`retryAfterUntil` and the `lastError` guard each make a re-added slot's old
window inert, so removing one alone leaves a forced reserve after a re-add
winning. `TestClearDeadTokenDropsServerRetryWindow` therefore pins the deletion
on the raw row, and `TestReserveForcedIgnoresAWindowWithoutA429` pins the
guard.

Measured on 2026-12-08, at the tree committed with this section: 45
mutation probes, one edit each applied in isolated copies, all red. Every test
named in this section reddened by at least one, and the 5h and at-limit plants
in `internal/ratelimit` also reddened the unmodified autoswitch package. The
full suite passed on Linux; on macOS the only failures were the
environment-dependent ones `main` already has (paths, sessprofile, store,
testutil).

---

## A32. Renewal hints on the needs-login notes (Go-side extension)

**What it is.** The usage note of every state `cswap login` fixes now names
the command that fixes it, for the row it is drawn on. The states are
`cswap login`'s own needs-login sentinels: `relogin_required`,
`no_credentials`, `set_aside` and `shared_token`. Verified against the
command, not assumed: `reporting.NeedsLogin` lists all four, and
`NeedsLoginRow.Loginable` (`!IsActive`) is the only gate the menu applies;
`login.preflight` refuses only an API-key record, the live account and a
duplicated identity; and a refresh in place lifts a set-aside verdict and
replaces a shared token with the new login's own.

**The rule** (`reporting/loginhint.go`, one table and one function both
surfaces call). `SentinelParts` splits each hinted note into its state and its
cause. `SentinelRenewal(sentinel, active, kind)` is:

- `RenewalCswapLogin` on an inactive slot. The command takes the slot number,
  the `SLOT` form of `cswap login [SLOT|EMAIL|ALIAS]` (`resolveTarget`).
- `RenewalClaudeCode` on the active account, for `relogin_required` and
  `no_credentials` only: cswap login refuses it, so the route is Claude Code's
  `/login`, then `cswap add`, in the status view's words
  (`ClaudeCodeRenewal`, now shared with `statusLoginLine`). Set-aside and
  shared-token are inactive-only sentinels; if one ever sat on the active row
  it would get no hint, never a command cswap login refuses.
- `RenewalNone` for an API-key record (cswap login signs in OAuth accounts
  only), and for every other sentinel.
- On Windows `login.Run` refuses every `cswap login`, so an inactive slot
  falls through to the active rule: `RenewalClaudeCode` for re-login-needed
  and no-credentials, `RenewalNone` for set-aside and shared-token
  (`renewalPlatform`, a test seam).

Known gap, shared with the needs-login menu: `login.preflight` also refuses an
inactive slot whose identity another slot duplicates, and the hint does not
know about duplicates, so such a slot is told to run a command that refuses
it. Duplicated identities are themselves a fault `cswap doctor` reports; the
refusal names the fix.

**`cswap list` and `cswap status`** (`sentinelNoteFor`, via `noteSlot`
threaded through `accountUsageLines` and `usageEntryLines`) keep the old order,
cause then hint: `re-login needed — login expired or refresh token dead; run:
cswap login 18`; on the active account `…; renew with /login in Claude Code,
then cswap add`. No "in another terminal": these commands return their
terminal. A caller with no row (`noteSlot{}`) gets the unchanged base note.
JSON output is unchanged.

**The TUI** (`tui/data.go` `sentinelLadder`) puts the hint FIRST and the cause
in parentheses, and renders a ladder, widest first:

    re-login needed — run cswap login 18 in another terminal (login expired or refresh token dead)
    re-login needed — run cswap login 18 in another terminal
    re-login needed — run cswap login 18

The active account gets `re-login needed — /login in Claude Code, then cswap
add (…)` and the same without the cause. Hint-first is forced, not chosen: the
lead's decision was to keep the set-aside and shared-token explanations and
append the clause, but a narrow row must shed the cause before the command,
and `TestSpanMonotonicity` requires a wider terminal only ever to extend a span
message. Both hold only if every rung is a prefix of the one above it.

Every layout picks the widest rung that fits beside the row's WHOLE identity
(`fitLadder`), and only the narrowest rung is ever cut or narrows the identity:
the card (`accountCardText`), the monitor's mini line (`miniAccountPriced`),
the panel's label row (`candidateLadderRowPriced`), and the shared table's
span row (`tableRow.spanAlts`, chosen in `tableLine` against
`min(own label, shared label)`). The span floor is unchanged, because every
rung starts with the state word. The table's choice is never narrower than
the per-row layout's at the same width (its budget is at least theirs), so
`TestTableStatesNoLessOfAMessageThanThePerRowLayout` and the release bar are
unaffected. The base map `sentinelNotes` in each package is unchanged and
still identical; the comment claiming the rendered notes are identical was
corrected. Event log text, toasts and the needs-login menu are unchanged.

**Pins.** Each edit below reddens the test after it:

- `reporting/loginhint.go`: the slot number dropped from `run: cswap login`:
  `TestSentinelNoteFor_NamesTheRenewal`; the set-aside cause shortened:
  `TestHintedSentinelParts_MatchTheBaseNotes`; the `!active` rule ignoring
  Windows: `TestWindowsSlotGetsClaudeCodeRenewal`; the no-credentials key
  swapped for another sentinel: `TestNoCredentialsHintNamesSlot`; the
  set-aside key swapped: `TestSetAsideAndSharedTokenHintNamesSlot`; the
  `api_key` exclusion dropped: `TestAPIKeySlotGetsNoLoginHint`;
- `reporting/list.go`, the row's `noteSlot` built without `num`:
  `TestRenderAccounts_ReloginHintNamesSlot`; without `active`:
  `TestRenderAccounts_ActiveRowGetsClaudeCodeRenewal`;
  `reporting/status.go` without `active: true`:
  `TestRenderStatus_ActiveSentinelGetsClaudeCodeRenewal`;
- `tui/data.go`: the slot number dropped from the command, or the "in another
  terminal" rung dropped: `TestReloginHintNamesSlotInAnotherTerminal`; the rule
  called with `active` false: `TestActiveAccountNeverSuggestsCswapLogin`;
- `fitLadder` bypassed (the widest rung always drawn) in the card, the table
  span, the per-row panel and the mini line:
  `TestReloginHintNarrowCardShedsCauseFirst`,
  `TestReloginHintNarrowSpanKeepsIdentityAndCommand`,
  `TestReloginHintNarrowPanelRowKeepsEmailAndCommand`,
  `TestReloginHintNarrowMiniLineKeepsCommand`.

`TestSetAsideSentinelHasNoLastSeen` and `TestSharedTokenSentinelHasNoLastSeen`
were re-baselined to the hinted note (`sentinelLadder(acc)[0]`).

Measured on 2026-12-09, at the tree committed with this section: 16 mutation
probes, one edit each applied in isolated copies, all red; every test named
above reddened by at least one.

## A33. Estimated subscription renewal in `cswap list` (Go-side extension)

**What it is.** `cswap list` shows, per account, when its monthly subscription
is next expected to renew: a dim line under the usage lines, `renews ~Dec 14
(estimated from subscription date)`, and on `list --json` rows the optional
key `estimatedRenewalAt` (ISO-8601 UTC, second precision, absent when
unknown; schemaVersion 1 stays additive). The account list a human `cswap
switch` prints after it switches is the same renderer (`PostSwitchList`), so
it shows the line too; that was kept, as it is the list. `cswap status` (human
and JSON) and the TUI are unchanged.

**Why it is an estimate.** No API reports the next billing date. Claude
Code's `oauthAccount` block records `subscriptionCreatedAt` (ISO-8601 UTC with
fractional seconds, e.g. `2026-07-14T03:16:17.755145Z`) beside `billingType`
(`stripe_subscription`) and `organizationType`. A Stripe monthly subscription
bills on its billing-cycle anchor, which is the creation instant unless
something moved it, so the estimate is that anchor projected forward.

**The rule** (`reporting/renewal.go`, `nextRenewal`, a pure function). The
estimate is the first instant strictly after now that has the anchor's day of
month and the anchor's UTC time of day, the day clamped to the month's last
day. The clamp is taken from the anchor every month, never carried forward: a
31st renews Feb 28 (29 in a leap year), Mar 31, Apr 30. A now exactly at a
renewal instant yields the next month's. A now before the anchor (clock skew)
counts from the anchor, whose own instant is the purchase. The human line
shows month and day in local time; the estimate is always less than a month
out, so no year is shown. The `~` and the word "estimated" are part of the
wording on purpose.

**Source** (`renewalEstimate`, called only from `list.go`).

- The active row reads the live config, `paths.GetGlobalConfigPath()`: the
  same file active detection reads (`ccfile.ReadOAuthIdentity`), so
  `CLAUDE_CONFIG_DIR` and the legacy `.config.json` are honoured identically.
  Claude Code keeps it current.
- Every other row reads its stored config copy
  (`configs/.claude-config-N-<email>.json`, `Store.ReadAccountConfig`).
- The date is used only if the config's `oauthAccount` names the row's own
  identity: `emailAddress` equal to the record's email and
  `organizationUuid` (null or missing read as `""`, as
  `ccfile.ParseOAuthIdentity` reads it) equal to the record's.
- No estimate for an API-key record, for an inactive set-aside row, or when
  the field is missing, not a string, or not RFC 3339. A missing estimate is
  silent; nothing here returns an error.

Set-aside decision: a set-aside slot's config copy is labelled with the slot's
own identity, so the identity check alone would pass. But the slot was
verified to hold another account's token (A29), and its stored files were
saved alongside that token, possibly by a Claude Code running on it; the copy
cannot be trusted to describe this account's billing. The guard is
`AccountInfo.LoginExpiresAt`'s (A30): an inactive set-aside row shows nothing,
an active one keeps the live config's date. Shared-token rows are not
suppressed: their config copy is their own, and the identity check covers a
copy that names someone else.

**Caveats** (stated in the reference, not detected):

- A plan change (for example a Max tier change) or a billing-anchor reset can
  move the real billing date; `subscriptionCreatedAt` may not follow it.
- Annual billing is indistinguishable from monthly in the recorded fields;
  an annual subscriber sees a monthly date.
- A cancellation, a pending cancellation or a failed payment is invisible; the
  line keeps showing a date.
- A stored copy is only as fresh as the last time cswap saved the account
  (for example an add, or a switch away from it); the active row's live
  config is the only one Claude
  Code updates.

**Pins.** Each edit below reddens the test after it:

- `reporting/renewal.go`: this month's candidate computed for next month:
  `TestNextRenewal_LaterThisMonth`; the roll to next month disabled:
  `TestNextRenewal_PassedThisMonthRollsToNext`; `!c.After` weakened to
  `c.Before`: `TestNextRenewal_ExactNowIsNotNext`; the clamp disabled:
  `TestNextRenewal_MonthEndClamp`; `daysIn` fixed to a non-leap year:
  `TestNextRenewal_LeapYear`; the next month as `m%12+1` without the year:
  `TestNextRenewal_YearRollover`; the before-anchor guard dropped:
  `TestNextRenewal_NowBeforeAnchor`; the anchor not converted to UTC:
  `TestNextRenewal_UsesUTCTimeOfDay`; the parse layout changed:
  `TestSubscriptionAnchor_ParsesFractionalUTC`; a parse failure on an empty
  value ignored: `TestSubscriptionAnchor_RejectsMissingOrBad`; the email
  check dropped: `TestSubscriptionAnchor_EmailMismatch`; the organization
  check dropped: `TestSubscriptionAnchor_OrgMismatch`; the active row reading
  its stored copy: `TestRenewalEstimate_ActiveReadsLiveConfig`; the wrong slot
  copy read: `TestRenewalEstimate_InactiveReadsSlotConfig`; the default
  profile's config read instead of `CLAUDE_CONFIG_DIR`'s:
  `TestRenewalEstimate_HonorsClaudeConfigDir`; the API-key guard dropped:
  `TestRenewalEstimate_APIKeyRecordHasNone`; the set-aside guard dropped:
  `TestRenewalEstimate_InactiveSetAsideHasNone`; the date formatted in UTC:
  `TestRenewalClause_LocalMonthDay`;
- `jsonout/jsonout.go`, `RenewalEstimateFields` returning no key:
  `TestBuildListPayload_EstimatedRenewalAt`;
- `reporting/list.go`, the line never printed, or the wording changed:
  `TestRenderAccounts_RenewalLine` (which also pins the line's place, after
  the usage lines and directly above the `--token-status` line); the record's
  kind not passed to the estimate, on the JSON or the human path:
  `TestList_APIKeyRowHasNoRenewal`;
- `reporting/status.go`, the status active object given the key:
  `TestStatusPayload_HasNoEstimatedRenewal`.

No existing test was re-baselined: no existing fixture carries
`subscriptionCreatedAt`.

Measured on 2026-12-09, at the tree committed with this section: 25 mutation
probes, one edit each applied in isolated copies, all red; every test named
above reddened by at least one.

## A34. Per-model limit toggle in the auto screen (Go-side extension)

**What it is.** The TUI auto-switch screen binds `m` ("Model limits" in the
footer) to a single on/off toggle over `autoswitch.model`: ON writes `all`
(every scoped per-model weekly window counts toward the switch decision), OFF
removes the key (nil, the default: account-wide 5h/7d only). The state is
shown on the summary line, between the threshold and the poll cadence: ` · model limits off`, or ` · model limits on (Fable)` naming the
scoped windows the counted axis matches across the current snapshot (the
engine's own matcher, `oauth.RelevantWindows`), falling back to an explicitly
configured name list, then to a bare ` · model limits on`. A successful toggle
logs `— per-model limits on (saved): switching also when a model's weekly
limit (Fable) reaches the threshold —` (generic: `… when any model's weekly
limit reaches the threshold —`) or `— per-model limits off (saved): switching
on account-wide 5h/7d only —`. Implementation: `toggleModelLimits`,
`modelLimitsLadder`, `countedScopedNames`, and `summaryText(snap, width)` in
`internal/tui/autoview.go`.

**Why it is persisted, unlike the threshold adjust.** The `t` threshold
adjust is session-only and never written (09§4.5). The model toggle is
deliberately the opposite: it writes `settings.json` through the existing
`settings.SetSetting` / `settings.UnsetSetting` path (user decision
2026-12-17), so `cswap auto`, the dashboard's at-limit markers, and later TUI
sessions all decide on the same axis. The two differ in kind: the threshold is
tuned while watching and reverts on exit; which limits count is a policy
choice the user expects to stick. The write happens first; if it fails (for
example a `settings.json` that is not valid JSON, which the strict write path
refuses rather than overwrite), `a.settings` is left unchanged, the engine is
not touched, and the error is logged and raised as an error toast.

**Name lists.** One toggle covers every per-model limit. A configured name
list (`Fable,Opus`, set with `cswap config set`) reads as ON; the first `m`
turns it OFF (unset) and the next writes `all`. The list is not restored. The
toggle never writes a list; users who want a subset keep using `cswap config
set autoswitch.model`.

**The engine restart.** The engine fixes its model axis at construction
(`NewEngine`, 05§8); `ApplyThreshold` retargets the threshold only. So a saved
toggle rebuilds the engine with `restartEngine(m, a.dryRun)`, the dry↔live
restart path (09§4.3): the mode is kept (a LIVE engine is rebuilt LIVE with no
second confirmation, since the user confirmed going live already), and
`a.settings` carries any session threshold override into the new engine.
`NewEngine` re-pins the poll planner (`SetPollPolicyInputs`) on the new
models, so the one surface that caches the model axis — the poll-policy pin —
follows the toggle. No `Wake` is sent: a fresh `RunLoop` drains its wake
channel and ticks at once, so a wake would at best be discarded and at worst
cause a second back-to-back tick. With no engine in the build the toggle still
saves and updates the display. While the threshold is being adjusted, `m` is
neither shown in the footer nor acted on (the footer's hidden-means-inert
convention): with it, the adjusting footer overflowed 80 columns and lost
`esc Back`. A
store-only refresh follows a successful toggle, so the snapshot's at-limit
markers (`reporting.configuredModels`, which reads `settings.Load` per pass)
reflect the saved axis without waiting for the next poll. The candidates
header's `counting …` note reads `a.settings.Model` on every render. The
dashboard accounts monitor is unaffected: its axis is always 5h/7d (A18).

**Summary-line width.** The summary line was previously unfitted. It is now
fitted to the width the mode badge leaves: the widest model-limits wording
that fits is used (the names go first), and a line that still overflows is cut
with an ellipsis rather than wrapped. Because the state sits before the poll
cadence and strategy segments, the cut takes those first. Below the width of
the badge plus `auto-switch · threshold N% · model limits off` (57 columns in
dry-run, 54 live, 10 more with ` (session)`) the cut reaches the state itself;
the footer's `m Model limits` and the toggle's log line remain.

**A stopped engine never switches.** `Engine.Stop` does not interrupt a tick,
and the toggle can rebuild a LIVE engine as LIVE — the first restart path with
a live engine on both sides. Without a guard, the old engine's in-flight tick
could still switch (its at-limit and failover triggers re-check nothing under
the state lock) while the new one ticked at once on the other axis: two real
switches, the first unlogged because the screen's generation guard drops the
old engine's events. `Tick` therefore checks `stopped()` at the top of each
candidate iteration (no token refresh, quarantine write or switch once
stopped) and again in `perform` under the state lock, after the decision's
network phase. This also closes the same silent switch after LIVE→dry-run.
`cswap auto --once` never stops its engine, so it is unaffected. A residual
interleaving remains: an old engine that passed the check just before `Stop`
may still switch while the new one decides against the pre-switch active
account; both serialize on the state lock, as concurrent engines always have
(05§5). Pinned by `TestStoppedBeforeTickDoesNotSwitch` and
`TestStoppedMidTickDoesNotSwitch` (`internal/autoswitch/engine_test.go`).

**Open risks.** `a.settings` is loaded at mount; a `cswap config set
autoswitch.model …` from another terminal while the screen is open is not seen
until remount, and the toggle decides ON/OFF from the in-memory value. The
residual stop interleaving above. The behaviour is pinned by
`internal/tui/modellimits_test.go`.

Measured on 2026-12-17 (branch auto-model-toggle off 4db51fa): the new tests
pass on macOS and Linux (asus-02, all 39 packages ok; on macOS only the
pre-existing paths, sessprofile, store and testutil failures). 23 of 23
mutation probes went red, each against a named test: persistence on and off,
the on/off decision, the engine rebuild and its mode, the save-error path and
toast, `m` inert and hidden while adjusting, the footer binding, the summary
segment, width fitting, name shedding, the tiny-width clamp, the key binding,
the refresh, name-list-as-on, the scoped-name slice, the in-memory update, the
log line, and both `stopped()` checks plus `stopped()` itself.
