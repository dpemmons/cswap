# cswap — Command Reference

## NAME

cswap — multi-account switcher for Claude Code.

## SYNOPSIS

```
cswap                                       open the interactive dashboard (TTY only)
cswap help                                  print the command list and options
cswap list [--json] [--token-status]        list managed accounts
cswap status [--json]                       show the active account
cswap switch [--json]                       rotate to the next account
cswap switch <NUM|EMAIL|ALIAS> [--json] [--force]
                                            switch to a specific account
cswap switch --strategy {best|next-available} [--model NAMES] [--json]
                                            pick the target by remaining quota
cswap add [--slot NUM] [--alias NAME]       snapshot the current login as an account
cswap add-token [TOKEN|-] [--email EMAIL] [--slot NUM]
                                            register a setup-token or API key
cswap login [<NUM|EMAIL|ALIAS>] [--sso] [--warn-days N]
                                            sign an account in again; the live login is untouched
cswap login --check [--json] [--warn-days N]
                                            list the accounts that need a login
cswap remove <NUM|EMAIL|ALIAS>              remove an account (prompts to confirm)
cswap disable <NUM|EMAIL|ALIAS>             hold an account out of auto-rotation
cswap enable <NUM|EMAIL|ALIAS>              return a disabled account to rotation
cswap alias [<NUM|EMAIL|ALIAS> <NAME>]      set / list account aliases
cswap alias <NUM|EMAIL|ALIAS> --unset       remove an account's alias
cswap move <NUM|EMAIL|ALIAS> <SLOT>         assign an account to a slot (swaps if taken)
cswap swap <A> <B>                          exchange two accounts' slot numbers
cswap run [<NUM|EMAIL|ALIAS>] [--no-share] [--share-history|--no-share-history] [-- ARGS...]
                                            launch Claude Code as an account, this terminal only
cswap env [<NUM|EMAIL|ALIAS>] [--no-share] [--share-history] [--shell {sh|fish|pwsh}] [--unset]
                                            print eval-able env lines that pin this shell
cswap map [<NUM|EMAIL|ALIAS> [PATH]]        map a directory to an account / list mappings
cswap unmap [PATH]                          remove a directory mapping
cswap auto [--once] [--json] [--interval SECONDS] [--threshold PCT] [--cooldown SECONDS]
           [--model NAMES] [--include-api-key-accounts|--no-include-api-key-accounts]
           [--dry-run]                      auto-switch when nearing rate limits
cswap config [list] [--json]                show settings
cswap config get <KEY> [--json]             read one setting
cswap config set <KEY> <VALUE>              change one setting
cswap config unset <KEY>                    clear one setting
cswap config path                           print the settings.json path
cswap export <PATH> [--account NUM|EMAIL] [--full]
                                            export accounts to a file ("-" = stdout)
cswap import <PATH> [--force]               import accounts from a file ("-" = stdin)
cswap doctor [--json] [--fix] [--keychain] [--refresh] [--prune-keychain]
                                            check that each login holds its own account's token
cswap tui                                    interactive dashboard
cswap watch                                  interactive dashboard, live watch page
cswap menubar                                macOS menu bar app (not available in this build)
cswap upgrade                                self-upgrade to the latest release
cswap purge                                  remove all claude-swap data (prompts to confirm)
cswap --version                              print the program name and version
```

Every subcommand also accepts `--debug` (enable debug logging) and `-h` / `--help`.

Legacy flag spellings are equivalent to the verbs and remain supported:
`--list`, `--status`, `--switch`, `--switch-to <id>`, `--add-account`,
`--add-token [tok]`, `--remove-account <id>`, `--disable-account <id>`,
`--enable-account <id>`, `--export <path>`, `--import <path>`, `--tui`,
`--watch`, `--menubar`, `--upgrade`, `--purge`. `ls` is an alias for `list`,
`rm` for `remove`, `update` for `upgrade`. A verb, or the leading legacy flag,
must be the first argument; `cswap --debug run 2` is not accepted (place the
verb first).

## Account resolution: NUM | EMAIL | ALIAS

Commands that name an account accept any of three forms, resolved in this order:

- **NUM** — the account's slot number (`2`). Slot numbers are stable and need
  not be contiguous.
- **EMAIL** — the account's exact recorded email address (`bob@example.com`).
- **ALIAS** — a short display name previously set with `cswap alias`
  (`dev`). An all-numeric string is never treated as an alias; it resolves as
  a slot number.

A form that matches no account raises `AccountNotFoundError`
(`No account found with identifier: <id>`), exit status 1.

---

## cswap list

### Synopsis

```
cswap list [--json] [--token-status] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `--json` | flag | off | Mutually exclusive with `--token-status`. |
| `--token-status` | flag | off | Cannot combine with `--json`. |
| `--debug` | flag | off | — |

### Description

Lists every managed account in slot order with its usage summary. For each
account `list` shows the slot number, email (and alias when set), the
organization tag (`[personal]` or the organization name), and status markers:
`(active)` for the current default login, `(disabled)` for an account held out
of auto-rotation, and `at limit: <windows>` — the comma-separated labels of the
limiting windows (for example `5h`, `7d`, or a per-model name such as
`Fable 5`) — when a relevant rate-limit window is at or over its limit.
Accounts registered from an API key show `API key (no quota)`. `--token-status` adds an OAuth token expiry line per account.
When usage cannot be fetched the row reads `usage unavailable (<reason>)` where
`<reason>` is the last fetch error (for example `http-401`, `network`).

A fetch the usage endpoint refused with `http-429` is not reported as a
failure. The endpoint limits requests per token, and every client of the token
shares that limit, so the running Claude Code sessions usually exhaust it for
the active account. Such a row reads `rate-limited by your running sessions`
on the active account and `rate-limited by the usage endpoint` on any other.
Two clauses may follow:

- `estimated ~62%`: the active account only, when the auto-switch engine can
  project the last reading forward at a burn rate cswap measured. This is the
  same projection `cswap auto` decides on (see the reads that fail with
  `http-429` under `cswap auto`). It is absent for an account that reports a
  5-hour window, for a reading already at its limit, and when no rate has
  been measured.
- `retry in 3m`: the wait the usage endpoint asked for (its Retry-After),
  rounded up to whole minutes, while that wait lasts. In the TUI a refresh
  fetches the account once the wait has passed. cswap's own next unattended
  attempt follows its failure backoff, which can be longer, so running
  `cswap list` again after that time may still show the row rate-limited,
  without the clause.

The last reading, if there is one, is printed under the note with its age.

Two states come from `cswap doctor`'s ownership checks:

- A **set-aside** account is one `cswap doctor --fix` verified to hold another
  account's token. Its row carries `(set aside: holds <owner>'s token)`, or
  `(set aside: holds another account's token)` when no owner was recorded.
  An inactive set-aside account is not fetched; its usage line reads
  `set aside — holds another account's token; not fetched or switched to`.
  No surface switches to it, runs it or rotates onto it (see `cswap switch`,
  `cswap run`, `cswap auto`) until a credential lands in the slot: `cswap add`,
  `cswap add --slot <n>`, `cswap add-token`, `cswap import`, or a `cswap doctor`
  adoption. `cswap add` will not land the very credential the verdict was
  reached on unless the profile endpoint has verified it as the own login of
  the account it is saved under (see `cswap add`). Switching away from a set-aside account
  that is active lifts the verdict too, when the login saved into it is
  verified as its own. The verdict is stored as the `setAside` key of the
  slot's record in `sequence.json`.
- A **shared-token** account is an inactive account whose stored credential the
  live login also holds, or another account with a different email or
  organization holds. It is derived on every read and never stored. Its usage
  line reads `shared token — another login holds this token; not fetched or
  refreshed`. cswap does not fetch its usage or refresh its token, because a
  refresh would consume the credential the other holder is using, and
  `cswap run` and `cswap env` will not bootstrap a session on it.
  `cswap doctor` says which holder's label is wrong.

Neither usage sentinel is ever put on the active account's row, whose usage is
fetched from the live login as usual; the set-aside marker is shown on any
set-aside row, active or not. Neither sentinel prints a `last seen` line,
because the stored reading may be another account's quota.

**Renewal hints.** The four usage lines `cswap login` fixes end with the
command that fixes them. On an inactive OAuth account that is `run: cswap
login <n>`, with the account's own slot number. It follows the line's cause
after `; `, or the dash when the line has no cause: `re-login needed — login
expired or refresh token dead; run: cswap login 4`, `no credentials — run:
cswap login 4`, and the set-aside and shared-token lines above followed by
`; run: cswap login 4`. `cswap login` refuses the active account, so on the
active row (in `cswap list` and `cswap status`) the two lines read `re-login
needed — login expired or refresh token dead; renew with /login in Claude
Code, then cswap add` and `no credentials — renew with /login in Claude Code,
then cswap add` instead. On Windows, where `cswap login` is not supported,
every account gets the `/login` route, and the set-aside and shared-token
lines name no command. An API-key account's line names no command. The
`--json` output is unchanged.

**Login expiry.** A Claude Code login has a hard expiry, which Claude Code
records in the credential as `claudeAiOauth.refreshTokenExpiresAt` (epoch
milliseconds). Refreshing the access token does not move it; after it, the
refresh token is refused and the account must be signed in again. The active
row reads the live login's expiry and every other row reads its stored
credential's. A value that is absent, not a number, not positive, below
`1e12` (a seconds epoch) or above `1e14` is treated as unknown, and an
unknown expiry changes nothing. A login counts as expired 2 minutes after its
expiry, to allow for clock skew.

- The row carries a yellow `(login expired <age> ago)` marker once the login
  has expired, and `(login expires in <time>)` while the expiry is at most the
  warn window away: `CSWAP_LOGIN_WARN_DAYS` days (0–90; default 7; `0` hides
  the second marker only). The time is one unit, rounded down: `4d`, `5h`,
  `12m` or `<1m`.
- With `--token-status`, the token line ends with `, login expires <clock> in
  <countdown>` or `, login expired <clock> (<age> ago)`.
- An inactive account whose login has expired is not fetched or refreshed,
  because its refresh token can only be refused. Its `usageStatus` is
  `relogin_required`, and its usage line reads `re-login needed — login
  expired or refresh token dead; run: cswap login <n>`, with the account's
  own slot number. `cswap auto` does not
  switch to it, because it has no headroom. The state is derived on every read
  and never stored, so it clears as soon as a new login lands in the slot.
  There is one exception: the account's session profile (`cswap run`,
  `cswap env`) holds a login of the account's own identity, with an access
  token, whose own login has not expired (or has no known expiry). If that
  access token is still fresh, usage is fetched through the profile as before.
  If it has expired but a session using the profile is running, the account
  reads `token_expired` and nothing is refreshed; the running session renews
  it. A profile whose access token has expired with no session running does
  not count, because the fetch would fall back to the expired stored login.
  The expiry is checked again just before that fallback, so a profile that
  ages out in between still gets `relogin_required` with no refresh.
  The active account never gets this state, because its credential is the live
  login, which Claude Code owns.
- An inactive set-aside account (see above) carries no login-expiry marker,
  `loginExpiresAt` key or expiry note, here, in `list --json` or in the TUI.
  Its stored credential is another account's, so that expiry says nothing
  about this account. An active set-aside account keeps the live login's
  expiry.

**Estimated renewal.** No Anthropic endpoint reports when a subscription is
next billed. Claude Code records when it was created, as
`oauthAccount.subscriptionCreatedAt` in its config (an ISO-8601 UTC time), and
a monthly subscription renews on that day of the month at that time of day,
UTC. `list` (and the account list a human `cswap switch` prints after it
switches) shows the next such time after now as a dim line under the usage
lines: `renews ~Dec 14 (estimated from subscription date)`, the month and day
in local time. When the month is shorter than the day, it renews on the
month's last day: a subscription created on the 31st renews on Feb 28 (29 in
a leap year) and Apr 30, and on the 31st in months that have one.

- The active row reads the live config (`~/.claude.json`, or
  `$CLAUDE_CONFIG_DIR/.claude.json`), which Claude Code keeps current. Every
  other row reads the account's stored config copy (`configs/`), which is as
  old as the last time cswap saved the account.
- The date is used only when the config's `oauthAccount` is the row's own
  account: the same email and organization UUID.
- There is no line when the date is absent or unparseable, on an API-key
  account, or on an inactive set-aside account, whose stored files were saved
  alongside another account's token. An active set-aside account keeps the
  live config's date. A missing estimate is never an error.
- It is an estimate. A plan change can move the billing date, annual billing
  cannot be told apart from monthly, and a cancellation or a failed payment
  does not show.

`cswap status` and the TUI do not show it. See `docs/DESIGN.md` A33.

`cswap login --check` lists the accounts that need a login, and `cswap login`
signs them in again (see `cswap login`).

### Files

Reads `sequence.json`, per-account `configs/` and `credentials/`, and
`cache/usage.json` from the backup root, and Claude Code's live config
(`~/.claude.json`, or `$CLAUDE_CONFIG_DIR/.claude.json`). Writes nothing.

### Exit status

`0` on success. `1` on a handled error. `2` on a usage error (for example
`--token-status` combined with `--json`).

### Output

Human output is a titled `Accounts:` block, one stanza per account.

With `--json`, exactly one indented JSON document is written to stdout:

```
{
  "schemaVersion": 1,
  "activeAccountNumber": <int|null>,
  "accounts": [ <account-row>, ... ]
}
```

An `<account-row>` object contains these keys.

Always present:

| Key | Type | Meaning |
|-----|------|---------|
| `number` | int | Slot number. |
| `email` | string | Recorded email. |
| `organizationName` | string | Organization name, or `""`. |
| `organizationUuid` | string | Organization UUID, or `""`. |
| `isOrganization` | bool | `true` when `organizationUuid` is non-empty. |
| `active` | bool | `true` for the current default login. |
| `usageStatus` | string | One of the nine values below. |
| `usage` | object \| null | Usage windows when `usageStatus` is `ok`; otherwise `null`. |

Present only when applicable (additive, schemaVersion 1):

| Key | Type | Present when |
|-----|------|--------------|
| `alias` | string | An alias is set. |
| `disabled` | `true` | The account is disabled. |
| `atLimit` | `true` | A relevant window is at/over its limit. |
| `limitingWindows` | array of string | Emitted with `atLimit`; the windows at/over limit, in relevant-window order. |
| `usageFetchedAt` | string (ISO-8601 UTC) | `usage` is non-null and the measurement time is known. |
| `usageAgeSeconds` | number | Emitted with `usageFetchedAt`. |
| `setAside` | object | The account is set aside. The object is the roster's verdict verbatim: `reason` (`foreign-token`), `ownerEmail`, `ownerOrg` (the token owner's organization UUID), `fingerprint` (the credential fingerprint the verdict was reached on, never a token), `at` (when it was written) and `via` (`profile`). |
| `loginExpiresAt` | string (ISO-8601 UTC) | The login's hard expiry is known (see Login expiry above). Second precision, `Z` suffix. The active row's value comes from the live login. Present whether or not `usage` is. Absent on an inactive set-aside row, whose stored credential is another account's. |
| `usageRateLimited` | `true` | The usage endpoint refused the account's most recent recorded fetch with `http-429` (the row reads rate-limited in the human list). Present whatever `usageStatus` says: `ok` while the last reading is still trusted, `unavailable` after. It says why the reading is old; it carries no retry time and no estimate. |
| `estimatedRenewalAt` | string (ISO-8601 UTC) | A monthly renewal could be estimated from the account's subscription date (see Estimated renewal above). Second precision, `Z` suffix. An estimate, not a billing record. `list --json` only; the `status --json` active object never carries it. |

The `usageStatus` enumeration:

| Value | Meaning |
|-------|---------|
| `ok` | Usage was fetched; `usage` is populated. |
| `token_expired` | The OAuth token is expired. |
| `api_key` | The account authenticates with an API key (no OAuth quota). |
| `keychain_unavailable` | The macOS Keychain could not be read. |
| `relogin_required` | The account must be logged in again: its refresh token is dead, or (inactive accounts only) its login is past its hard expiry. `cswap login` signs an inactive account in again; the active account is renewed with `/login` in Claude Code, then `cswap add`. |
| `no_credentials` | No stored credentials. |
| `set_aside` | An inactive set-aside account; not fetched. |
| `shared_token` | An inactive account holding a token another login also holds; not fetched or refreshed. |
| `unavailable` | Usage could not be determined for any other reason. |

The `usage` object (present when `usageStatus` is `ok`) holds these keys, each
present only when its data exists in the source: `fiveHour` and `sevenDay`
(each `{pct, resetsAt?, countdown?, clock?}`), `spend`
(`{used, limit, pct, currency, resetsAt?, countdown?, clock?}`), and `scoped`
(an array of per-model weekly windows `{name, pct, resetsAt?, countdown?, clock?}`).
`pct` is a number; `resetsAt` is an ISO-8601 string; `countdown` and `clock`
are human strings recomputed at serialization time.

### Errors

| Message (exit 2) | Condition |
|------------------|-----------|
| `--token-status cannot be combined with --json` | Both flags given. |
| `--json can only be used with 'list', 'status', or 'switch'` | `--json` on a command that does not emit it (caught by the parser, not `list`). |

### Example

```
$ cswap list
Accounts:
  1: alice@example.com [personal] (active)
     rate-limited by your running sessions · retry in 3m
     renews ~Dec 14 (estimated from subscription date)

  2: dev (bob@example.com) [personal]
     rate-limited by the usage endpoint
     renews ~Dec 27 (estimated from subscription date)

  3: key@example.com [personal]
     API key (no quota)

  5: carol@example.com [personal] (disabled)
     rate-limited by the usage endpoint
     renews ~Jan 3 (estimated from subscription date)
```

### See also

`cswap status`, `cswap switch`, [JSON OUTPUT CONTRACT](#json-output-contract).

---

## cswap status

### Synopsis

```
cswap status [--json] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `--json` | flag | off | — |
| `--debug` | flag | off | — |

### Description

Reports the current default login (the account Claude Code will use) and the
number of managed accounts. When the live account is not one cswap manages, the
active record is reported as unmanaged.

When the live account is managed and its login's hard expiry (see `cswap list`)
is within the warn window or has passed, a dim line follows the account count:

```
  Login expires in 4d — renew with /login in Claude Code, then cswap add
  Login expired 1d ago — renew with /login in Claude Code, then cswap add
```

`cswap login` does not sign in the live account, so the line gives Claude Code's
own `/login` as the way to renew it.

### Files

Reads `sequence.json`, the live `~/.claude.json` (or a custom `CLAUDE_CONFIG_DIR`
equivalent; a cswap session pin is ignored — see ENVIRONMENT), and
`cache/usage.json`. Writes nothing.

### Exit status

`0` on success; `1` on a handled error.

### Output

Human output is a `Status:` line plus a managed-account count and a usage
summary. With `--json`:

```
{
  "schemaVersion": 1,
  "totalManagedAccounts": <int>,
  "active": <active-object>
}
```

The `<active-object>` always contains: `number` (int, or `null` for an
unmanaged live account), `email`, `organizationName`, `organizationUuid`,
`isOrganization`, `managed` (bool), `usageStatus` (same enum as `list`), and
`usage` (object or `null`). The same additive keys `list` emits per row —
`alias`, `atLimit`, `limitingWindows`, `usageFetchedAt`, `usageAgeSeconds`,
`loginExpiresAt`, `usageRateLimited` — appear here under the same conditions. `loginExpiresAt` is
the live login's expiry; it is omitted when that is unknown, even if the
account's stored copy records one. The active account never reads
`set_aside` or `shared_token`: those values are only put on inactive rows.

### Errors

Handled errors (exit 1) surface as `Error: <message>` on stderr, or as the JSON
error envelope on stdout under `--json`.

### Example

```
$ cswap status
Status: Account-1 (alice@example.com [personal])
  Total managed accounts: 4
  rate-limited by your running sessions · retry in 3m
```

```
$ cswap status --json
{
  "active": {
    "email": "alice@example.com",
    "isOrganization": false,
    "managed": true,
    "number": 1,
    "organizationName": "",
    "organizationUuid": "",
    "usage": null,
    "usageRateLimited": true,
    "usageStatus": "unavailable"
  },
  "schemaVersion": 1,
  "totalManagedAccounts": 4
}
```

To extract the active account's email in a script:

```
$ cswap status --json | jq -r '.active.email'
alice@example.com
```

### See also

`cswap list`, `cswap switch`.

---

## cswap switch

### Synopsis

```
cswap switch [--json] [--debug]
cswap switch <NUM|EMAIL|ALIAS> [--json] [--force] [--debug]
cswap switch --strategy {best|next-available} [--model NAMES] [--json] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `--json` | flag | off | — |
| `--force` | flag | off | Only with `switch <NUM\|EMAIL\|ALIAS>`; activates without backing up the current login first. |
| `--strategy` | choice `best` \| `next-available` | unset | Only with bare `switch` (no target). |
| `--model` | string (comma-separated names) | unset | Only with `switch --strategy`. |
| `--debug` | flag | off | — |

### Description

Bare `cswap switch` rotates to the next account in the sequence. `cswap switch
<NUM|EMAIL|ALIAS>` activates a specific account. `--strategy best` picks the
account with the most remaining 5h/7d quota; `--strategy next-available`
rotates, skipping rate-limited accounts. `--model` adds the named models'
per-model weekly limits to the quota computation for the usage-aware
strategies. A switch never requires restarting Claude Code to be correct; the
post-switch note is informational (see NOTES). The switch cooperates with
Claude Code's own credential lock, so it never interleaves with a token
refresh.

A set-aside account (see `cswap list`) is never switched to. `switch <n>` onto
one fails with the error below, with or without `--force`; there is no flag that
overrides it, since the credential in the slot would log Claude Code in as
another account. `switch <n>` naming the active account without `--force` is
still the usual "already active" no-op. A bare rotation, `--strategy
next-available`, `--strategy best` and the first switch on a machine with no
live login all pass over a set-aside account. All but `best` say so:
`Skipping Account-<n> (set aside: holds <owner>'s token)`, or a `Skipped ...`
warning under `--json`. When that first switch finds every account with stored
credentials set aside, it fails with the set-aside error (see Errors below) for
the first of them, prefixed `No accounts remain in rotation: `, as a
`ConfigError`. It suggests `cswap enable` only while an account that is merely
disabled remains.

A shared-token account can still be switched to by name, by a bare rotation and
by `--strategy next-available`. `--strategy best` does not pick it, because it
has no usage reading.

When the live login no longer matches the outgoing account's stored credential,
the switch asks the profile endpoint whose login it is before backing it up
(spec 02§9). A login the endpoint attributes to an email that differs from the
outgoing account's and matches no managed account is not written into the
outgoing slot; it is kept in the unclaimed stash and the switch proceeds. This
applies to personal accounts as well as organization accounts. Emails are
compared ignoring case, and an add-token placeholder label
(`setup-token-<n>@token.local` or `api-key-<n>@token.local`) is no evidence
either way, so for a personal
login under such a label the switch backs up as before.

### Files

Reads and writes `sequence.json` (the active pointer), the live Claude Code
config/credentials, and per-account `configs/`/`credentials/`. Acquires the
backup-root and Claude Code credential locks.

### Exit status

`0` on success (including a no-op "already active"); `1` on a handled error;
`2` on a usage error (for example `--strategy` without bare `switch`).

### Output

Human output is `Switched to Account-<n> (<email>)` (or `Already on ...`), then
a refreshed account list and the post-switch note. With `--json`:

```
{
  "schemaVersion": 1,
  "switched": <bool>,
  "from": <ref|null>,
  "to": <ref>,
  "strategy": "<string>",
  "reason": "<string>",
  "message": "<string>",
  "warnings": [ <string>, ... ]
}
```

A `<ref>` is `{"number": <int|null>, "email": "<string>"}`. `switched` is
`true` when `from` and `to` differ. `strategy` is `direct` for a named target,
`rotation` for a bare rotate, or `best` / `next-available`. `reason` is one of
`switched`, `already-active`, `activated` (with `--force`), `unmanaged-account`,
`only-one-account`, `candidates-exhausted`, `no-valid-target`,
`usage-unavailable`, or `already-best`. A bare `switch --strategy` with
`--model` additionally emits `models` (array of string) and `modelSource`
(`cli` or `autoswitch.model`).

### Errors

| Message | Type / exit |
|---------|-------------|
| `No account found with identifier: <id>` | `AccountNotFoundError`, exit 1 |
| `Account-<n> (<email>) is set aside: its stored credential holds <owner>'s token, not its own. It cannot be switched to or run until the right login lands there — log in to Claude Code as <email>, then run: cswap add --slot <n>` | `SwitchError`, exit 1 |
| `No accounts remain in rotation: Account-<n> (<email>) is set aside: ...` (as above) | `ConfigError`, exit 1 |
| `argument --strategy: invalid choice: '<v>' (choose from 'best', 'next-available')` | usage, exit 2 |
| `--strategy can only be used with bare 'switch'` | usage, exit 2 |
| `--model can only be used with 'switch --strategy best' or 'switch --strategy next-available'` | usage, exit 2 |
| `--force can only be used with 'import' or 'switch <num\|email>'` | usage, exit 2 |

### Example

```
$ cswap switch 2 --json
{
  "from": {
    "email": "alice@example.com",
    "number": 1
  },
  "message": "Switched to Account-2 (bob@example.com)",
  "reason": "switched",
  "schemaVersion": 1,
  "strategy": "direct",
  "switched": true,
  "to": {
    "email": "bob@example.com",
    "number": 2
  },
  "warnings": []
}
```

### See also

`cswap auto`, `cswap list`, `cswap status`, [SETTINGS](#settings).

---

## cswap add

### Synopsis

```
cswap add [--slot NUM] [--alias NAME] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `--slot` | int | next free slot | Only with `add` or `add-token`. |
| `--alias` | string | none | Only with `add`. Letters/digits/`.`/`-`/`_`; not all-numeric. |
| `--debug` | flag | off | — |

### Description

Snapshots the account currently logged into Claude Code as a new managed
account, copying its credentials and `oauthAccount` config into the backup
root. `--slot` places it in a specific slot (swapping if occupied); `--alias`
sets a short display name at the same time.

When the current login's identity `(email, organizationUuid)` already belongs to
a managed account and no `--slot` is given, `add` refreshes that account's
stored credentials and config in place rather than allocating a second slot, and
reports `Updated credentials for Account <n> (<email> [<tag>]).`. This is how
the live account is renewed when its login nears or passes its hard expiry:
`/login` in Claude Code, then `cswap add`. An inactive account whose refresh
token has died or whose login has expired (`usageStatus: relogin_required`) is
easier to repair with `cswap login <n>`, which does the same refresh in place
without touching the live login. The refresh also clears any `cswap auto`
quarantine on that slot.

An API-key account (`kind: api_key`, see `cswap add-token`) is never refreshed
by an OAuth login. When the identity being added is already held by an API-key
account, `add` refuses (`ValidationError`, exit 1) before it reads or writes
anything, and the stored key is kept:

```
Account <n> (<email>) is an API-key account; an OAuth login cannot refresh it.
Replace its key with 'cswap add-token', or remove the account first.
```

Any add that stores a credential in a slot, new or refreshed, also drops that
slot's poll schedule, failure backoff and dead-token state, so the slot is
fetched again on the next poll. Without this, a slot whose old reading said
100% would not be polled again until that window reset. The old reading stays
on screen until that fetch replaces it.

To add an account without disturbing the default login (and every Claude Code
session using it), run `cswap login` and choose `n` (see `cswap login`). It
signs in under a throwaway profile of its own and deletes that profile
afterwards. To do the same by hand, log in under a throwaway config dir and add
from there:

```
d=$(mktemp -d)
CLAUDE_CONFIG_DIR=$d claude          # /login as the account, then /exit
CLAUDE_CONFIG_DIR=$d cswap add
```

`add` reads both the identity and the credential from that login. On macOS,
Claude Code keeps it in the Keychain under `Claude Code-credentials-<hash>`,
where the hash is the first 8 hex digits of the SHA-256 of the
`CLAUDE_CONFIG_DIR` value, and `add` reads that item. A managed API key for that
dir lives under `Claude Code-<hash>`. Do not run `/logout` in
that session: it revokes the token `add` just stored. Remove the dir afterwards
(and, on macOS, the Keychain item); a later `claude` run there would refresh
the token and invalidate cswap's copy.

`add` refuses to store a credential whose token another managed account already
holds:

```
The current login's token is already stored for Account <n> (<other>), but the
current login says it is <email>. One login belongs to one account, so either
the current credential and account details come from different logins, or
Account <n> was saved under the wrong account. ...
```

A login is one account's credential, so a match means one side is wrong, and
`add` cannot tell which. Either the live credential and identity come from
different logins, or the named slot was stored under the wrong name. Earlier
releases did the latter on macOS with a custom `CLAUDE_CONFIG_DIR`: `add`
paired the dir's identity with the default login's token. To repair such a
slot, log in as its account and re-add it, or overwrite it with
`add --slot <n>`: the slot being overwritten is exempt from the check. Re-adding
an account whose own slot already holds the same token is not a clash either.
Nor is a set-aside account (see `cswap list`) whose verdict was reached on
exactly this credential and names the current login's account as its owner:
the profile endpoint has already said which side is wrong, and it is the
set-aside account. That account keeps its verdict and its credential. This is
the state `cswap doctor --fix` can leave after relabelling the live login, when
the old label's account held the same login; its `cswap add --slot <n>` remedy
then works.

The token-clash check is offline, so it cannot catch a token no slot holds
yet. When the live access token is unexpired, `add` also asks the profile
endpoint whose token it is, once, before it takes the backup-root lock. When the server names an
account other than the one the login's `.claude.json` names, `add` refuses
(`ValidationError`, exit 1) and saves nothing:

```
The current login's token belongs to <owner>, but the current login says it is
<email> (<differences>). Saving it would file that account's token under
<email>'s name, so nothing was saved. Log in again as <email> and retry;
'cswap doctor' shows which account each slot's token belongs to.
```

A refusal needs positive evidence: a different account UUID; a different email
(ignoring case) with no account UUID match to explain it; or two different
recorded organizations. An organization recorded on one side only, or an
add-token placeholder email, is not a mismatch. Nor is an email that differs
while the account UUIDs agree: an account whose email changed keeps its UUID,
so the add proceeds (though, for a set-aside account, the credential is not
thereby verified as its own; see below). Any answer other than a successful one — a 401, a 429, a timeout — an
expired access token, or an API-key login lets the add proceed as before; the
token is never refreshed for the check. If the credential changes between the
check and the write and the check had found a mismatch, `add` refuses and asks
for a re-run instead.

`add` also refuses (`ValidationError`, exit 1, nothing saved) to put back into a
set-aside account (see `cswap list`) the very credential its verdict was
reached on, unless the check above has just verified that credential as the
account's own. This holds for the account being refreshed, for `--slot <n>`
naming it, and for a `--slot <m>` that would move it. A fresh login has a
different credential and lifts the verdict as usual:

```
Account-<n> (<email>) is set aside because this same login was verified to hold
<owner>'s token, and it has not changed since. Nothing was saved. Log in to
Claude Code as <email> (/login), then re-run; 'cswap doctor' shows whose token
each slot holds.
```

When the current login carries that very credential, `--slot <n>` naming the
set-aside account under another identity (another email, or the same email
under another organization) would replace the account, verdict and all, and
file the foreign credential under the current login's name. That is refused
too, with nothing saved, unless the check above has just verified the
credential as the current login's own, or the current login is labelled as the
verdict's owner, whose token the verdict already says it is:

```
Account-<n> (<email>) is set aside because its credential was verified to hold
<owner>'s token, and the current login, labelled <label>, carries that same
credential. Overwriting the slot would file that token under <label>'s name, so
nothing was saved. Log in to Claude Code as <label> (/login), then re-run;
'cswap doctor' shows whose token each slot holds.
```

### Files

Reads the live `~/.claude.json` (or `<CLAUDE_CONFIG_DIR>/.claude.json`) and the
live credential: on macOS the Keychain item for that config dir, otherwise the
`.credentials.json` file in it. Reads every other slot's backup to check for a
token clash. Writes `sequence.json`, `configs/`, `credentials/` (or the macOS
Keychain), and the slot's row in `cache/usage.json`.

### Exit status

`0` on success; `1` on a handled error (for example no current login, or an
invalid alias).

### Output

`Added Account <n>: <email> [<tag>]` on a new account, or `Updated credentials
for Account <n> (<email> [<tag>]).` when refreshing an already-managed identity
in place.

### Errors

An invalid alias raises `ConfigError` (exit 1). A missing or unreadable Claude
config raises `ConfigError` (`Claude config file not found`,
`Permission denied reading Claude config`, or a wrapped read error). An
OAuth login whose identity an API-key account holds raises `ValidationError`
(exit 1; see above).

### Example (illustrative — requires a current Claude Code login to snapshot)

```
$ cswap add --slot 3 --alias work
Added Account 3: me@example.com [personal]
```

### See also

`cswap add-token`, `cswap alias`, `cswap remove`.

---

## cswap add-token

### Synopsis

```
cswap add-token [TOKEN|-] [--email EMAIL] [--slot NUM] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `TOKEN` | positional string | read interactively if omitted | A lone `-` reads the token from stdin. |
| `--email` | string | derived if possible | Only with `add-token`. |
| `--slot` | int | next free slot | Only with `add` or `add-token`. |
| `--debug` | flag | off | — |

### Description

Registers an account from a setup token (`sk-ant-oat01-...`) or an API key
(`sk-ant-api03-...`) without an interactive Claude Code login. API-key accounts
are marked `kind: api_key` and carry no OAuth quota.

### Files

Writes `sequence.json`, `configs/`, and `credentials/` (or the macOS Keychain).

### Exit status

`0` on success; `1` on a handled error.

### Output

`Added Account <n>: <email> [<tag>] (from token)`.

### Errors

Handled errors surface as `Error: <message>` (exit 1).

### Example (illustrative token)

```
$ cswap add-token sk-ant-oat01-EXAMPLE --email me@example.com
Added Account 6: me@example.com [personal] (from token)
```

### See also

`cswap add`, `cswap remove`.

---

## cswap remove

### Synopsis

```
cswap remove <NUM|EMAIL|ALIAS> [--debug]
```

Legacy: `cswap --remove-account <id>`. Alias: `cswap rm <id>`.

### Options

Only `--debug`. The account identifier is required.

### Description

Permanently removes a managed account: its `sequence.json` entry, stored
config, and stored credentials. Prompts for confirmation on an interactive
terminal (`[y/N]`); any answer other than `y` cancels.

### Files

Removes the account's `configs/` and `credentials/` entries and its
`sequence.json` record.

### Exit status

`0` on success or a cancelled prompt; `1` on a handled error.

### Output

`Removed Account-<n> (<email>).` on success; `Cancelled` when declined.

### Errors

`No account found with identifier: <id>` (`AccountNotFoundError`, exit 1).

### Example

```
$ cswap remove 5
Are you sure you want to permanently remove Account-5 (carol@example.com)? [y/N] Cancelled
```

### See also

`cswap disable`, `cswap add`.

---

## cswap disable

### Synopsis

```
cswap disable <NUM|EMAIL|ALIAS> [--debug]
```

Legacy: `cswap --disable-account <id>`.

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `NUM\|EMAIL\|ALIAS` | positional | — | Required. The account to disable. |
| `--debug` | flag | off | — |

### Description

Holds an account out of auto-rotation. `cswap auto` and the usage-aware `switch`
strategies skip a disabled account; a direct `switch <id>` still activates it.
The account and its credentials are retained.

### Files

Writes the `disabled` flag on the account's `sequence.json` record.

### Exit status

`0` on success; `1` on a handled error.

### Output

`Disabled Account-<n> (<email>).` When the disabled account is also the active
login, a second line follows: `  It is the active account — it stays live until
you switch away; it just won't be an automatic switch target.`

### Errors

`No account found with identifier: <id>` (`AccountNotFoundError`, exit 1).

### Example

```
$ cswap disable 1
Disabled Account-1 (alice@example.com).
  It is the active account — it stays live until you switch away; it just won't be an automatic switch target.
```

### See also

`cswap enable`, `cswap auto`.

---

## cswap enable

### Synopsis

```
cswap enable <NUM|EMAIL|ALIAS> [--debug]
```

Legacy: `cswap --enable-account <id>`.

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `NUM\|EMAIL\|ALIAS` | positional | — | Required. The account to enable. |
| `--debug` | flag | off | — |

### Description

Returns a disabled account to auto-rotation, clearing its `disabled` flag.

### Files

Clears the `disabled` flag on the account's `sequence.json` record.

### Exit status

`0` on success; `1` on a handled error.

### Output

For an account that was disabled:

```
Enabled Account-<n> (<email>).
  It is back in the rotation.
```

For an account that is already enabled:
`Account-<n> (<email>) is already enabled.`

### Errors

`No account found with identifier: <id>` (`AccountNotFoundError`, exit 1).

### Example

```
$ cswap enable 5
Enabled Account-5 (carol@example.com).
  It is back in the rotation.
```

### See also

`cswap disable`, `cswap auto`.

---

## cswap alias

### Synopsis

```
cswap alias                                 list all aliases
cswap alias <NUM|EMAIL|ALIAS> <NAME>        set an alias
cswap alias <NUM|EMAIL|ALIAS> --unset       remove an alias
cswap alias [...] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `--unset` | flag | off | Requires an account; takes no `NAME`. |
| `--debug` | flag | off | — |

### Description

With no arguments, lists every account that has an alias. With an account and a
name, sets the alias. With an account and `--unset`, removes it. A valid alias
is letters, digits, `.`, `-`, or `_`, and is not purely numeric (which would be
ambiguous with a slot number).

### Files

Writes the `alias` field on the account's `sequence.json` record.

### Exit status

`0` on success; `1` on a handled error (for example an invalid alias name);
`2` on a usage error.

### Output

- List: `Aliases:` followed by `  <n>: <alias> (<email>)` lines, or
  `No aliases set`.
- Set: `Set alias '<alias>' for Account <n>`.
- Unset: `Removed alias for Account <n>`.

### Errors

| Message | Exit |
|---------|------|
| `--unset does not take a NAME argument` | 2 |
| `NUM\|EMAIL is required with --unset` | 2 |
| `NAME is required (or pass --unset to remove the alias)` | 2 |
| `unrecognized arguments: <tok>` | 2 |
| Invalid alias name (`ConfigError`) | 1 |
| Corrupt or unreadable `sequence.json` (`ConfigError`, names the file and the repair/restart options) | 1 |

A corrupt roster refuses rather than reporting `No aliases set` (list) or
silently writing over it (set/unset): the roster's records may still be
hand-repairable, and every account's stored credential and config backup is
intact even though the roster naming it is not.

### Example

```
$ cswap alias
Aliases:
  2: dev (bob@example.com)
```

### See also

`cswap add`, [Account resolution](#account-resolution-num--email--alias).

---

## cswap move

### Synopsis

```
cswap move <NUM|EMAIL|ALIAS> <SLOT> [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `NUM\|EMAIL\|ALIAS` | positional | — | Required. The account to move. |
| `SLOT` | positional int | — | Required. The destination slot; a positive integer. |
| `--debug` | flag | off | — |

### Description

Assigns an account to a specific slot number. If the target slot is occupied by
another account, the two accounts exchange slots. If the account is already in
the target slot, nothing changes.

### Files

Rewrites the affected `sequence.json` records and renames the per-account
`configs/`, `credentials/`, and `sessions/` entries to match the new slot
numbers.

### Exit status

`0` on success; `1` on a handled error; `2` on a usage error (missing
argument).

### Output

- Moved onto a free slot: `Moved <email> to slot <n>`.
- Swapped with an occupant: `Swapped Account <a> and Account <b>:` then a
  numbered two-line list.
- Already there: `Already in slot <n>: <email>`.

### Errors

| Message | Exit |
|---------|------|
| `the following arguments are required: NUM\|EMAIL\|ALIAS, SLOT` (or `SLOT`) | 2 |
| `unrecognized arguments: <tok>` | 2 |
| `No account found with identifier: <id>` | 1 |
| `Target slot must be a positive slot number, got: '<v>' (use \`swap\` to trade two accounts by identifier)` | 1 |

### Example

```
$ cswap move 1 3
Swapped Account 1 and Account 3:
  1: key@example.com
  3: alice@example.com
```

### See also

`cswap swap`.

---

## cswap swap

### Synopsis

```
cswap swap <A> <B> [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `A` | positional `NUM\|EMAIL\|ALIAS` | — | Required. The first account. |
| `B` | positional `NUM\|EMAIL\|ALIAS` | — | Required. The second account. |
| `--debug` | flag | off | — |

### Description

Exchanges the slot numbers of two accounts. Both accounts must exist.

### Files

Rewrites the two `sequence.json` records and renames the corresponding
`configs/`, `credentials/`, and `sessions/` entries.

### Exit status

`0` on success; `1` on a handled error; `2` on a usage error.

### Output

`Swapped Account <a> and Account <b>:` followed by two `  <n>: <email>` lines
in numeric order.

### Errors

| Message | Exit |
|---------|------|
| `the following arguments are required: NUM\|EMAIL\|ALIAS` | 2 |
| `unrecognized arguments: <tok>` | 2 |
| `No account found with identifier: <id>` | 1 |

### Example

```
$ cswap swap 1 2
Swapped Account 1 and Account 2:
  1: bob@example.com
  2: alice@example.com
```

### See also

`cswap move`.

---

## cswap run

### Synopsis

```
cswap run [<NUM|EMAIL|ALIAS>] [--no-share] [--share-history|--no-share-history] [--debug] [-- ARGS...]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `--no-share` | flag | off (session shares the default profile's MCP/config) | — |
| `--share-history` | flag | off | Mutually last-wins with `--no-share-history`. |
| `--no-share-history` | flag | on (history not shared) | — |
| `--debug` | flag | off | — |
| `-- ARGS...` | passthrough | — | Everything after the first `--` is forwarded to `claude` verbatim. |

### Description

Launches Claude Code as a stored account in the current terminal only, without
changing the machine-wide default login. It prepares the account's persistent
session profile (bootstrap, token validate, MCP mirror, credential scrub) and
then execs `claude` with `CLAUDE_CONFIG_DIR` pointed at that profile. With no
account argument, the account is resolved from the current directory's mapping
(see `cswap map`); if the directory has no usable mapping, `claude` launches as
the default login. This is an experimental feature.

`run` refuses a set-aside account (see `cswap list`) before it prepares
anything, including when the account is the active default login: preparing the
profile refreshes the stored credential, and that credential is another
account's. The message is the one `cswap switch` prints, as a `SessionError`.
It also refuses to bootstrap a profile for a shared-token account (see
`cswap list`) whose credential carries a refresh token, before writing
anything, with a `SessionError`:
`Account-<n> holds a token another login also holds; a session on it would
refresh that token and log the other login out, so none was started. Find out
which account the token is with: cswap doctor`. A session would be a second
holder of that refresh token, and the first of the two to refresh it logs the
other out. A profile that is already valid is reused without this check.

### Files

Reads `sequence.json`, `mappings.json`, per-account `configs/`/`credentials/`.
Creates and maintains the account's `sessions/<n>-<email>` profile directory.

### Exit status

The exit status of the launched `claude` process. `1` on a pre-exec failure;
`2` on a usage error. On POSIX the process is replaced by `claude`, so cswap
itself does not return on success.

### Output

Preparation notices (`Launching Account-<n> (<email>) [session mode]`, warnings)
are printed before the handoff. A directory with no mapping prints
`No account mapped for <dir> — launching the default account.`; a mapping to a
removed account prints a warning and launches the default.

### Errors

| Message | Exit |
|---------|------|
| `unrecognized arguments: <tok>` | 2 |
| A `SessionError` / bootstrap failure (`Error: <message>`) | 1 |
| `Account-<n> (<email>) is set aside: ...` (`SessionError`; full text under `cswap switch`) | 1 |
| `Account-<n> holds a token another login also holds; ...` (`SessionError`; full text under `cswap run`) | 1 |
| Corrupt or unreadable `sequence.json` (`ConfigError`, names the file and the repair/restart options) | 1 |

An API-key account cannot be run in session mode and is rejected.

Account resolution — an explicit account, or the current directory's
mapping — refuses on a corrupt roster; with no account argument this means
`run` refuses rather than falling back to the default login.

### Example (illustrative — requires a real Claude Code install)

```
$ cswap run 2 -- --resume
Launching Account-2 (bob@example.com) [session mode]
# ... claude starts as account 2 with --resume ...
```

### See also

`cswap env`, `cswap map`.

---

## cswap env

### Synopsis

```
cswap env [<NUM|EMAIL|ALIAS>] [--no-share] [--share-history] [--shell {sh|fish|pwsh}] [--unset] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `--shell` | choice `sh` \| `fish` \| `pwsh` | `sh` | Selects the output syntax. |
| `--no-share` | flag | off | — |
| `--share-history` | flag | off | — |
| `--unset` | flag | off | Takes no account argument; skips bootstrap. |
| `--debug` | flag | off | — |

### Description

Prints shell-evalable lines that pin the current shell to a stored account's
session profile without launching `claude`. It prepares the same profile
`cswap run` does (bootstrap / validate / mirror / `--no-share` /
`--share-history` all apply), then prints a `CLAUDE_CONFIG_DIR` export instead
of exec'ing. Intended for `eval "$(cswap env 2)"`. `--unset` prints only the
`CLAUDE_CONFIG_DIR` unset line for the chosen shell, dropping the pin. With no
account, the account is resolved from the current directory's mapping; unlike
`run`, `env` has no default-login fallback and errors when nothing is mapped.

When the chosen account is already the active default login and
`CLAUDE_CONFIG_DIR` is not already set, `cswap env` does nothing: it prepares no
profile, creates no second credential copy, and exports nothing. It writes one
note to stderr and exits 0, so `eval "$(cswap env <n>)"` is a safe no-op. When
`CLAUDE_CONFIG_DIR` is already set, the preset-override behavior applies instead:
the profile is prepared and exported for this shell, overriding the preset,
identical to `cswap run`.

A set-aside account is refused, and so is bootstrapping a profile for a
shared-token account, exactly as for `cswap run`. The refusal comes before the
no-op above, so `cswap env <n>` naming a set-aside active account also fails.

Output discipline: stdout carries only the eval-able lines. Before the export,
one unset line is emitted for each currently-set authentication-override
variable (see ENVIRONMENT) so it cannot shadow the pinned account. All notices
and warnings go to stderr.

### Files

Same as `cswap run`: reads the registry and mappings, prepares the account's
`sessions/<n>-<email>` profile.

### Exit status

`0` on success; `1` on a handled error (including "nothing to prepare"); `2` on
a usage error.

### Output

The eval stream, per shell:

| Shell | Export | Unset |
|-------|--------|-------|
| `sh` | `export CLAUDE_CONFIG_DIR='<dir>'` | `unset CLAUDE_CONFIG_DIR` |
| `fish` | `set -gx CLAUDE_CONFIG_DIR '<dir>'` | `set -e CLAUDE_CONFIG_DIR` |
| `pwsh` | `$env:CLAUDE_CONFIG_DIR = '<dir>'` | `Remove-Item Env:CLAUDE_CONFIG_DIR -ErrorAction SilentlyContinue` |

When the chosen account is already the active default login and no
`CLAUDE_CONFIG_DIR` preset is set, stdout is empty; only the stderr note is
written (see Description).

### Errors

| Message | Exit |
|---------|------|
| `argument --shell: invalid choice: '<v>' (choose from sh, fish, pwsh)` | 2 |
| `--unset does not take a NUM\|EMAIL\|ALIAS argument` | 2 |
| `argument --shell: expected one argument` | 2 |
| `unrecognized arguments: <tok>` | 2 |
| `Nothing to prepare an environment for (...). Pass an account ..., map this directory ..., or clear a pinned profile with cswap env --unset.` | 1 |
| `Account-<n> (<email>) is set aside: ...` (`SessionError`; full text under `cswap switch`) | 1 |
| `Account-<n> holds a token another login also holds; ...` (`SessionError`; full text under `cswap run`) | 1 |
| Corrupt or unreadable `sequence.json` (`ConfigError`, names the file and the repair/restart options) | 1 |

Account resolution (an explicit `NUM\|EMAIL\|ALIAS`, or the current
directory's mapping) refuses on a corrupt roster rather than reporting that
no such account exists.

### Example

```
$ cswap env 2
Prepared Account-2 (bob@example.com) [session mode]      # (stderr)
export CLAUDE_CONFIG_DIR='~/.local/share/claude-swap/sessions/2-bob_example.com'
$ cswap env 1                                            # already the active default login
Account-1 (alice@example.com) is the active default login — an unpinned shell already uses it; nothing exported.      # (stderr; exit 0, nothing exported)
$ cswap env --unset
unset CLAUDE_CONFIG_DIR
$ cswap env --unset --shell fish
set -e CLAUDE_CONFIG_DIR
```

`cswap env` has no counterpart in claude-swap (Python); it is defined by this
implementation.

### See also

`cswap run`, `cswap map`, ENVIRONMENT.

---

## cswap map

### Synopsis

```
cswap map                                   list directory mappings
cswap map <NUM|EMAIL|ALIAS> [PATH]          map a directory to an account
cswap map [...] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `NUM\|EMAIL\|ALIAS` | positional | — | Optional. Omit (with no `PATH`) to list mappings; supply it to map a directory. |
| `PATH` | positional string | the current directory | The directory to map. A non-existent directory is mapped with a warning. |
| `--debug` | flag | off | — |

### Description

With no arguments, lists directory→account mappings. With an account and an
optional path (defaulting to the current directory), records that a bare
`cswap run` / `cswap env` in that directory resolves to the given account. A
path that is not an existing directory is mapped anyway with a warning.

### Files

Reads and writes `mappings.json` in the backup root.

### Exit status

`0` on success; `1` on a handled error; `2` on a usage error.

### Output

- List: `Directory mappings:` and one `  <path> → <n>: <email> [<tag>]` line
  per mapping (or `... (account removed)` for a dangling mapping); or the empty
  notice `No directory mappings yet.` plus a hint.
- Set: `Mapped <path> → Account-<n> (<email>)`, with `(was <prev-email>)`
  appended when the path was previously mapped to a different account.

### Errors

| Message | Exit |
|---------|------|
| `unrecognized arguments: <tok>` | 2 |
| `No account found with identifier: <id>` | 1 |
| Corrupt or unreadable `sequence.json`, given an account argument (`ConfigError`, names the file and the repair/restart options) | 1 |

A non-directory path prints
`Warning: <path> is not an existing directory (mapping it anyway)` on stdout
and proceeds.

The corrupt-roster refusal applies only when an account is given: account
resolution refuses rather than reporting "no such account." The bare,
no-argument listing does not detect a corrupt roster at all and exits 0 —
every mapping prints as `... (account removed)`, whether or not the account
it names still exists, because the listing cannot tell corruption from
absence.

### Example

```
$ cswap map
Directory mappings:
  ~/work/client-app → 2: bob@example.com [personal]
```

### See also

`cswap unmap`, `cswap run`, `cswap env`.

---

## cswap unmap

### Synopsis

```
cswap unmap [PATH] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `PATH` | positional string | the current directory | The directory whose mapping is removed. |
| `--debug` | flag | off | — |

### Description

Removes the mapping for a directory (defaulting to the current directory).

### Files

Reads and writes `mappings.json`.

### Exit status

`0` on success (including "no mapping present"); `2` on a usage error.

### Output

`Unmapped <path>` when a mapping was removed, else `No mapping for <path>`.

### Errors

`unrecognized arguments: <tok>` (exit 2).

### Example

```
$ cswap unmap ~/work/client-app
Unmapped ~/work/client-app
```

### See also

`cswap map`.

---

## cswap auto

### Synopsis

```
cswap auto [--once] [--json] [--interval SECONDS] [--threshold PCT] [--cooldown SECONDS]
           [--model NAMES] [--include-api-key-accounts|--no-include-api-key-accounts]
           [--dry-run] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `--once` | flag | off (loop) | Runs a single tick; the exit status is the tick outcome. |
| `--json` | flag | off | Emit JSONL events (compact) instead of human lines. |
| `--interval` | float seconds | `autoswitch.intervalSeconds` (60) | Clamped to 15–3600. |
| `--threshold` | float percent | `autoswitch.threshold` (90) | Clamped to 50–99.9. |
| `--cooldown` | float seconds | `autoswitch.cooldownSeconds` (300) | Clamped to 0–86400. |
| `--model` | string (comma names) | `autoswitch.model` | Adds per-model weekly limits. |
| `--include-api-key-accounts` | flag | `autoswitch.includeApiKeyAccounts` (false) | Allow rotating onto API-key accounts. |
| `--no-include-api-key-accounts` | flag | — | The negated form. |
| `--dry-run` | flag | off | Evaluate and report but never switch. |
| `--debug` | flag | off | — |

Command-line values override the corresponding `settings.json` values for this
run only, then are re-clamped to the ranges above.

### Description

Watches the active account's usage and proactively switches before it reaches
the threshold. In loop mode it polls every interval; in `--once` mode it
evaluates a single tick and exits with the outcome as the status code — the
form intended for cron. Switching proactively (while the old account is still
valid) is what keeps the change safe under the macOS Keychain propagation
latency.

When the active account's usage cannot be read, `auto` keeps deciding on the
last good reading for up to an hour, then counts `autoswitch.unhealthyTicks`
ticks (`active-usage-unknown`) and fails over.

Reads that fail with `http-429` are handled differently, as long as the
account reports no 5-hour window. A 429 means the usage endpoint's per-token
request budget, which Claude Code shares, is spent; it says nothing about the
account's quota. In that case `auto` decides on a projection: the last good
reading plus how far the account has probably moved since, at a burn rate
cswap has measured. For each window it uses the largest of these that it has:

- the account's own rate, from its readings since it last became the active
  account, up to four hours back. Readings from while it sat idle as a
  candidate do not count;
- this machine's most recent measured rate on an account of the same plan
  tier, if it was measured within two hours before the last good reading.
  Right after a switch this is the previous account's rate, since the same
  sessions carry their load across;
- the `autoswitch.burnPercentile` percentile (default 90) of the rates this
  machine measured over the last `autoswitch.burnHistoryHours` hours (default
  4), once there are at least 6.

With none of them, for example on a fresh install, there is no projection,
and the account is counted unhealthy and failed over as usual.

- While the projection is below the threshold, `auto` holds the account
  (`active-rate-limited`). It slows to one tick every five minutes, or
  sooner if the projection will reach the threshold before then. It still
  polls at most one due candidate per tick, but does not refresh every
  candidate until the projection comes within 15 points of the threshold.
- Once the projection reaches the threshold, `auto` switches right away, as
  it would for a measured reading over the threshold. If no account qualifies
  for that (every other account is over the threshold too), it fails over as
  usual after `autoswitch.unhealthyTicks` ticks.
- A window that resets during the run of 429s is projected from zero at its
  reset.
- A last reading already at 100% is not projected. Within its first hour
  `auto` switches as for an account at its limit; after that it fails over as
  for any account whose usage cannot be read.
- The projection also applies during the first hour, while the old reading is
  still trusted: at 10 points an hour, an 85% reading 40 minutes old counts as
  about 92%.

The hold's event names the rate and where it came from, for example
`projected 84% < 90% (13.5%/h on 7d, this machine's most recent rate)`.

Rates are measured only while the account is the one the default login is
using, and never across a stretch when it sat idle, so they record this
machine's load. Another machine using the same accounts would distort them.
In `cache/usage.json`, each account keeps a short history of good readings
(at most one every five minutes, none older than four hours), and the file
keeps a machine-wide burn log (one rate per account and window per 20
minutes, kept for a day).

Which accounts qualify as targets is governed by the threshold, hysteresis,
cooldown, and quarantine rules; the order in which qualifying targets are
tried is governed by `autoswitch.strategy` — most headroom first (`best`,
the default) or earliest weekly renewal first (`soonest-reset`). See
[SETTINGS](#settings) for the ordering rules.

A set-aside account is never a candidate, and the engine's switch onto one is
refused if it were attempted. A shared-token account has no usage reading, so
it is never a candidate either, and the engine never refreshes its token before
a switch. Neither state is put on the active account: its usage is read from
the live login as usual, so `auto` does not fail over because the active
account's slot is set aside or shares its token.

### Files

Reads `sequence.json`, `settings.json`, `cache/usage.json`. Reads and writes
`autoswitch_state.json` (cooldown / quarantine state) under
`.autoswitch_state.lock`. A real switch writes the same files `cswap switch`
does.

### Exit status

Loop mode returns `0` on a clean stop. `--once` returns the tick outcome:

| Code | Outcome |
|------|---------|
| `0` | Switched (or, in `--dry-run`, would have switched). |
| `1` | Error (network trouble, lock contention, transient freshen failure). |
| `2` | No action needed (below threshold, cooldown, idle). |
| `3` | Blocked: a switch was wanted but no viable target exists / all exhausted. |

A construction or configuration error before the first tick exits `1`.

### Output

Human mode prints one timestamped line per event, colored by kind. `--json`
prints one compact JSON object per event on its own line (JSONL). Every event
object carries `schemaVersion` (1), `event` (the kind), `ts` (RFC3339 UTC with
a `Z` suffix), plus per-kind fields:

| `event` | Fields |
|---------|--------|
| `poll` | `active` (`{number,email}` or null), `headroomPct` (`{num: float|null}`), `threshold` (float), `fetchErrors` (`{num: msg}`, optional), `windowsPct` (`{num: {label: float}}`, optional) |
| `switch` | `trigger` (`proactive`\|`at-limit`\|`failover`), `from` (ref), `to` (ref), `warnings` (array), `dryRun` (bool) |
| `no-switch` | `reason` (string), `detail` (string) |
| `account-quarantined` | `number`, `email`, `reason` |
| `account-unquarantined` | `number`, `email`, `reason` |
| `all-exhausted` | `earliestResetAt` (string or null) |
| `sleep` | `seconds` (float), `until` (string) |
| `error` | `message` (string), `transient` (bool) |
| `config-warning` | `message` (string) |

A handled error in `--json` mode is emitted as the compact error envelope
(see JSON OUTPUT CONTRACT) on stdout.

### Errors

| Message | Exit |
|---------|------|
| `argument --interval: invalid float value: '<v>'` (and `--threshold`, `--cooldown`) | 2 |
| `argument --interval: expected one argument` (and the others) | 2 |
| `unrecognized arguments: <tok>` | 2 |
| A `ClaudeSwitchError` before the loop | 1 |

### Example

```
$ cswap auto --once --json
{"active":{"email":"alice@example.com","number":1},"event":"poll","fetchErrors":{"1":"http-429","2":"http-429","5":"http-401"},"headroomPct":{"1":null,"2":null,"3":null,"5":null},"schemaVersion":1,"threshold":80.0,"ts":"2026-07-17T20:52:55Z"}
{"detail":"1/3 before failover","event":"no-switch","reason":"active-usage-unknown","schemaVersion":1,"ts":"2026-07-17T20:52:55Z"}
$ echo $?
2
```

A cron entry that checks every five minutes and appends output to a log:

```
*/5 * * * * cswap auto --once --json >> cswap-auto.log 2>&1
```

cron runs with a minimal `PATH`; the entry finds `cswap` only when its install
directory is on cron's `PATH`. Either set a `PATH=` line at the top of the
crontab that includes that directory, or place `cswap` in a directory cron
already searches.

### See also

`cswap switch`, [SETTINGS](#settings), [SIGNALS](#signals).

---

## cswap config

### Synopsis

```
cswap config [list] [--json] [--debug]
cswap config get <KEY> [--json] [--debug]
cswap config set <KEY> <VALUE> [--debug]
cswap config unset <KEY> [--debug]
cswap config path [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `--json` | flag | off | Only with `list` or `get`. |
| `--debug` | flag | off | — |

`KEY` is a dotted settings key (see SETTINGS). The default action with no
positional is `list`.

### Description

Reads and edits `settings.json` in the backup root. `list` shows every key with
its effective value and whether it is explicitly set; `get` reads one key; `set`
validates and stores one key (writing only that key, never freezing the other
defaults into the file); `unset` removes one key; `path` prints the settings
file path. Values are validated strictly on `set`: an out-of-range or mistyped
value is rejected rather than silently clamped.

### Files

Reads and writes `settings.json`.

### Exit status

`0` on success; `1` on a handled error (`ConfigError` — unknown key, out of
range, wrong type, corrupt file); `2` on a usage error.

### Output

- `list` (human): aligned `key  value` rows; unset keys are tagged `(default)`.
- `list --json`:
  ```
  {"schemaVersion":1,"path":"<settings.json>","settings":[{"key":"<k>","value":<v>,"isSet":<bool>},...]}
  ```
- `get` (human): the bare value; `get --json`:
  `{"schemaVersion":1,"key":"<k>","value":<v>,"isSet":<bool>}`.
- `set`: `<key> = <value>`.
- `unset`: `<key> unset (default: <default>)`, or the stderr notice
  `<key> is not set; nothing to do` (exit 0) when it was not set.
- `path`: the absolute settings file path.

### Errors

| Message | Exit |
|---------|------|
| `argument {list,get,set,unset,path}: invalid choice: '<a>' (...)` | 2 |
| `the following arguments are required: KEY` (or `KEY, VALUE`, `VALUE`) | 2 |
| `unrecognized arguments: <tok>` | 2 |
| `--json can only be used with list or get` | 2 |
| `unknown setting '<key>'\nValid keys: ...` | 1 |
| `<key> must be between <lo> and <hi>` | 1 |
| `<key> expects an integer, got '<v>'` / `expects a number, got '<v>'` | 1 |
| `<key> expects true or false (or 1/0, yes/no), got '<v>'` | 1 |
| `<key> must be one of: <choices>` | 1 |
| `<key> expects a non-empty value; use 'cswap config unset <key>' to clear it` | 1 |

### Example

```
$ cswap config set autoswitch.threshold 80
autoswitch.threshold = 80
$ cswap config get autoswitch.threshold
80
$ cswap config set autoswitch.threshold 40
Error: autoswitch.threshold must be between 50 and 99.9
$ echo $?
1
```

### See also

[SETTINGS](#settings), `cswap auto`.

---

## cswap export

### Synopsis

```
cswap export <PATH> [--account NUM|EMAIL] [--full] [--debug]
```

Legacy: `cswap --export <path>`.

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `PATH` | positional string | — | `-` writes to stdout. |
| `--account` | string `NUM\|EMAIL` | all accounts | Only with `export`. Limits the export to one account. |
| `--full` | flag | off | Only with `export`. Embeds the entire `~/.claude.json` per account instead of just `oauthAccount`. |
| `--debug` | flag | off | — |

### Description

Serializes managed accounts (with their credentials) to a `.cswap` JSON file
for transfer to another machine. By default each account carries only its
`oauthAccount` config; `--full` embeds the whole per-account config. The active
account is read from the live vault for the freshest tokens. In a bulk export, a
single broken account is skipped with a stderr warning; a named single-account
export treats the same condition as a hard failure. A missing `oauthAccount` is
always fatal.

### Files

Reads `sequence.json`, `configs/`, `credentials/` (or Keychain). Writes the
`.cswap` file (or stdout).

### Exit status

`0` on success; `1` on a handled error.

### Output

`Exported <n> account(s) to <path>`. The file is a JSON envelope:

```
{
  "version": 1,
  "exportedAt": "<ISO-8601 UTC>",
  "exportedFrom": "<platform>",
  "swapVersion": "<version>",
  "encrypted": false,
  "activeAccountNumber": <int|null>,
  "accounts": [ { "number", "email", "uuid", "organizationUuid",
                  "organizationName", "added", "credentials", "config",
                  "kind"?, "alias"? }, ... ]
}
```

`encrypted` is always `false`. `credentials` is an OAuth object or a raw
API-key string; `config` is `{"oauthAccount": ...}` (default) or the full
config (`--full`). `kind` and `alias` are omitted when empty.

### Errors

Handled errors surface as `Error: <message>` (`TransferError` or a credential
error), exit 1. A corrupt or unreadable `sequence.json` surfaces a
`ConfigError` naming the file and the repair/restart options instead of the
`TransferError` an absent or empty roster reports (`no accounts to
export — run cswap --add-account first`).

### Example

```
$ cswap export backup.cswap
Exported 4 account(s) to backup.cswap
```

### See also

`cswap import`, [COMPATIBILITY](#compatibility).

---

## cswap import

### Synopsis

```
cswap import <PATH> [--force] [--debug]
```

Legacy: `cswap --import <path>`.

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `PATH` | positional string | — | `-` reads from stdin. |
| `--force` | flag | off | Only with `import` (or `switch <id>`). Overwrites an existing matching local account in place. |
| `--debug` | flag | off | — |

### Description

Reads a `.cswap` envelope and writes its accounts into the local store. It
validates every account first (path-traversal defence, credential shape,
duplicate-identity and alias-collision checks) with zero writes, so a malformed
account late in the file never half-imports an earlier one. Each account is then
matched on its `(email, organizationUuid)` identity: an existing match is
skipped, or overwritten with `--force`; a new identity gets a freshly allocated
slot. Only a destination with no prior preference inherits the file's
`activeAccountNumber`. Encrypted exports are rejected.

### Files

Reads the `.cswap` file (or stdin). Writes `sequence.json`, `configs/`,
`credentials/` under one lock spanning the write pass.

### Exit status

`0` on success (including an all-skipped import); `1` on a handled error.

### Output

Per-account lines (`Imported ...`, `Overwrote ...`, `Skipped <email> (already
exists, use --force)`) then a summary
`Done: <i> imported, <o> overwritten, <s> skipped`.

### Errors

| Message | Type |
|---------|------|
| `export file is not valid JSON: <detail>` | `TransferError` |
| `export file must be a JSON object` | `TransferError` |
| `unsupported export version: <v> (expected 1)` | `TransferError` |
| `encrypted exports are not supported in this version — decrypt before piping (e.g. gpg -d backup.gpg \| cswap --import -)` | `TransferError` |
| `export file has no accounts to import` | `TransferError` |

All are exit 1.

### Example

```
$ cswap import backup-acct2.cswap
Skipped bob@example.com (already exists, use --force)
Done: 0 imported, 0 overwritten, 1 skipped
```

### See also

`cswap export`, [COMPATIBILITY](#compatibility).

---

## cswap doctor

### Synopsis

```
cswap doctor [--json] [--fix] [--keychain] [--refresh] [--prune-keychain] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `--json` | flag | off | — |
| `--fix` | flag | off | — |
| `--keychain` | flag | off | Acts on macOS only. Elsewhere it is accepted and adds a "not applicable" notice. |
| `--refresh` | flag | off | — |
| `--prune-keychain` | flag | off | Requires both `--fix` and `--keychain`. |
| `--debug` | flag | off | — |

### Description

Checks that every login cswap knows about holds its own account's token: Claude
Code's live login, every account's stored credential, and with `--keychain` on
macOS the logins Claude Code keeps in the Keychain for each `CLAUDE_CONFIG_DIR`
it has been run with. An account's label, its recorded email and organization,
is only what was recorded when it was added. The token's owner is what the
profile endpoint (`/api/oauth/profile`) answers when asked with the token
itself. Without `--fix` or `--refresh`, doctor changes nothing and takes no
lock.

**Detection.**

1. Every holder is grouped by credential fingerprint (a SHA-256 of the refresh
   token, or of the whole credential when it has none). Holders in one group
   hold one login.
2. A group whose holders carry two or more labels is a `shared-token` finding,
   with no network call: at least one label is wrong, whoever the owner is. A
   set-aside account, a Keychain login and a holder with no recorded email add
   no label.
3. Each group is asked about once, with the first unexpired access token among
   its holders, the live login's first. The live login is therefore checked
   whenever its access token is unexpired. A group with no unexpired access
   token is not asked, and doctor does not refresh to get one (unless
   `--refresh`); it reads `unverified (expired)`, or `unverified (no OAuth
   token)` when it holds no access token at all.
4. Only a successful answer is evidence. A 401, a 429, any other HTTP error, a
   timeout or a network failure leaves the group `unverified`, with the reason
   `unauthorized`, `rate_limited` or `transient`. An unverified holder is never
   a `live-mislabelled` or `foreign-token` finding and is never relabelled or
   set aside. With `--fix --keychain`, an account whose token got a 401, or
   whose refresh token `--refresh` found dead, can still be given a login that
   itself verified as the account's own (see Keychain adoption).
5. Each holder's label is judged against the owner. The verdict is `mismatch`
   only on positive evidence: both account UUIDs recorded and different; the
   emails different, ignoring case, with no UUID match to explain it; or both
   organizations recorded and different. An organization recorded on one side
   only is not a mismatch; it is noted `org unrecorded`. The verdict is `match`
   when the emails agree, or when the account UUIDs agree and the emails do not
   disagree. Two emails that differ under one account UUID are `inconclusive`
   (`email differs but account uuid matches`): an account whose email changed
   keeps its UUID, but cswap can fill a blank UUID from the token an account
   holds, so the UUID alone does not prove the label. A missing email, or an
   add-token placeholder email (`setup-token-<n>@token.local`,
   `api-key-<n>@token.local`), is no evidence either way: with nothing else to
   compare, the verdict is `inconclusive`.

On macOS the live login is Claude Code's Keychain item. When that item cannot
be read (a timeout, or a locked or denied Keychain), doctor does not fall back
to `.credentials.json`, which is not what Claude Code reads while the item
exists. The live login reads `unverified (keychain unreadable)`, joins no
group, and a notice says so, also when it is the read made again after a
`--refresh` that could not read the item. Nothing that depends on knowing the live login is
done: no relabel, no `--refresh` (with its own notice), and every adoption
planned is reported `refused`. Accounts are still checked by their own tokens,
and `--fix` still sets aside one that holds another account's token. Re-run
when the Keychain is available. When the item is read but `.credentials.json`
is present and cannot be read, doctor runs on the Keychain item and a notice
says the file's drift was not checked.

**Findings.** Each finding carries a remedy.

| Kind | Meaning |
|------|---------|
| `live-mislabelled` | The live login's token belongs to another account than its label names. Its `slots` are the owner's own accounts. Until it is fixed, switching away or running `cswap add` would save the owner's token under the label's name. |
| `foreign-token` | One or more accounts hold another account's verified token. Switching to one would log Claude Code in as that account. |
| `shared-token` | One token is held under two or more labels (above). cswap does not fetch usage for, or refresh, the inactive holders while it is shared (see `cswap list`). |
| `orphan-login` | With `--keychain`: an account that needs a login (below) has exactly one login that is verifiably its own, and `--fix --keychain` would adopt it. |
| `ambiguous-adoption` | With `--keychain`: an account that needs a login has suitable logins, but not exactly one, or one of them suits another account too. Nothing is adopted. Not raised for an account already set aside. |

A set-aside account, an `unverified` holder and an `inconclusive` one are listed
in the report and are not findings in themselves, so alone they never make the
exit status 4. With `--keychain`, an account whose token was rejected (a 401,
or dead under `--refresh`) and that has candidate logins is an `orphan-login`
or `ambiguous-adoption` finding, which does.

**Repairs (`--fix`).** `--fix` repairs only what a successful profile answer
in this run established, in this order:

1. **Relabel the live login** (`relabel-live`), when its verdict is `mismatch`.
   Doctor rewrites `oauthAccount` in `~/.claude.json` (or the
   `CLAUDE_CONFIG_DIR` one) from the owner's account's saved config, keeping
   every other key, and makes that account the active one in `sequence.json`.
   The live credential is never written. The relabel is refused when the owner
   has no account, or more than one, that is not set aside; when
   `.claude.json` is missing or not a JSON object; when the owner's saved
   config has no `oauthAccount` or names another email; or when the live
   credential changed since it was checked. If Claude Code is running the
   relabel still goes ahead, and its detail says to re-run doctor after
   restarting Claude Code, which keeps its own copy of the label.
2. **Adopt** (`adopt`; macOS with `--keychain` only). See Keychain adoption
   below.
3. **Set aside** (`set-aside`) every other account whose verdict is `mismatch`
   and that is not already set aside or adopted this run. The account's record
   gets a `setAside` key (see `cswap list`). The credential stays where it is;
   no account is deleted. The way back is to log in to Claude Code as the
   account and run `cswap add --slot <n>`. This includes the account step 1
   just relabelled the live login onto, when its stored credential holds
   another account's token; its detail says the live login is already that
   account's and to save it with `cswap add --slot <n>`, and the first switch
   away that verifies the live login lifts the verdict too. That add works
   even when the old label's account held the same login: that account is
   set aside in the same step, with a verdict naming the live login's account
   as the token's owner, and such an account does not block the add (see
   `cswap add`). It stays set aside until its own login lands.
4. **Prune** (`prune-keychain`; `--prune-keychain` only). See below.

Then doctor drops the stored usage reading of every account set aside in this
run, and after an applied relabel the reading of the account the old label
named, since those readings were another account's quota. The burn-rate log is
kept.

The relabel, each adoption and each set-aside takes its own lock and makes no
network call inside it. Inside the lock it reads what it acts on again (the
live credential, the account's recorded email and credential, the login being
adopted) and refuses with `state changed, re-run` when any of them is no longer
what was checked. The prune takes no lock: its only guard is the read and
byte-compare of the Keychain item immediately before the delete, since the
process that could change the item, a Claude Code using that directory, takes
no cswap lock. Each repair is reported as `applied`, `refused` (nothing was
changed; the detail says why) or `failed`. After any applied repair, doctor reads every holder
again and reports what remains; the run's profile answers are reused by
fingerprint, so only a credential that appeared meanwhile is asked about.

**Keychain adoption (`--keychain`, macOS).** A `CLAUDE_CONFIG_DIR` used once
leaves its login in the Keychain under the service
`Claude Code-credentials-<hash>` (see `cswap add`). That login may be the one an
account holding another account's token should have had.

- The scan runs `security dump-keychain` on the login keychain without `-d`, so
  it lists item attributes and decrypts nothing. It considers only items whose
  service matches `Claude Code-credentials-` followed by exactly eight
  lower-case hex digits and whose account is the one Claude Code writes under
  (`$USER`, else the OS user name). It skips the hash of every directory under
  `sessions/`, of every account's session profile path, of the current
  `CLAUDE_CONFIG_DIR`, and of every `cswap login` sign-in profile that is still
  in use (see `cswap login`), so `--prune-keychain` cannot delete a login that
  is being signed in. A profile left behind by a crashed `cswap login` is not
  skipped, and its login is listed like any other. It then reads each remaining item's credential, one at a
  time. The scan never reads, writes or deletes Claude Code's default login
  (`Claude Code-credentials`) or cswap's own `claude-swap` items. A listing
  that fails, or an item that cannot be read, becomes a notice, and the rest of
  the report stands.
- Each login joins the fingerprint grouping, so each distinct token is asked
  about once. A login carries no label and takes no part in the label findings.
- An account needs a login (is a target) when its verdict is `mismatch`, when
  the endpoint answered 401 for its token, or when `--refresh` found its
  refresh token dead.
- A login is a candidate when nothing else (no account, the live login or
  another Keychain login) holds its token and its owner was verified. A
  target's own previous credential generation (`.prev`) is a candidate for that
  account alone, when no holder and no other target's `.prev` holds it and it
  verifies. `.prev` generations are read only in a `--keychain` run.
- A candidate suits a target only when the owner's email equals the account's
  (ignoring case, and not a placeholder), the organizations are equal exactly
  (an unrecorded organization equals only an unrecorded one), and the account
  UUIDs are equal when both are recorded.
- A target adopts only when it has exactly one suitable candidate and that
  candidate suits no other target. A mismatched target that cannot adopt is set
  aside instead.
- The adoption runs under the backup-root lock. It first checks that the
  account and the login still hold the bytes verified. A `.prev` that is
  neither the account's current credential nor the incoming one is copied to
  the unclaimed stash before anything is written; if that copy fails, nothing
  is written. Then the login is written into the account, which keeps what the
  account held as its new `.prev`, the account's set-aside verdict and dead-token
  state are cleared, and its stored usage reading is dropped.
- The adopted Keychain item is left where it is. With `--prune-keychain`, each
  login adopted in this run is read again immediately before deletion and
  deleted only if it still holds exactly the adopted bytes. One that changed
  (a Claude Code still running in that directory may have refreshed it) is
  kept and the prune is reported `refused`.

Without `--keychain` on macOS, a notice points at `cswap doctor --keychain`
whenever an account holds another account's token. On Linux, WSL and Windows
no login is adopted: Claude Code's per-directory logins there are files cswap
cannot enumerate.

**Refreshing (`--refresh`).** A refresh consumes the stored credential
generation, so doctor refreshes nothing unless `--refresh` is given, with or
without `--fix`. With it, doctor refreshes a holder whose access token has
expired, so that it can be checked, only when all of these hold:

- it is not the live login, which belongs to Claude Code, and the live login
  was read (nothing is refreshed while it reads `keychain unreadable`);
- nothing else doctor read this run holds its token: no account, not the live
  login, and (only with `--keychain` on macOS, and only for logins the scan
  could read) no Keychain login. Without `--keychain`, a per-directory
  Keychain login holding the same token is not seen, and the refresh leaves it
  holding a used generation;
- it has a refresh token;
- for an account: it is not set aside; it is not the live login's own account,
  the active one in `sequence.json` or one labelled as the live login (a
  `refused` refresh, whether or not Claude Code is running: its stored copy is
  the generation the live login had when it was saved, already used once
  Claude Code refreshes; the detail says when Claude Code is running, or could
  not be ruled out); no `cswap run` session is using it (also `refused`); and
  its refresh token is not already recorded dead in `cache/usage.json`, by the
  poller or an earlier doctor run (also `refused`; a dead token is never
  retried);
- it still holds what doctor read: it is read again just before the refresh,
  and one that changed meanwhile is a `refused` refresh saying
  `state changed, re-run`. An account is read again under the backup-root
  lock, and is also `refused` that way if it has become the live login's own
  account since it was read (a `cswap switch` to it landed meanwhile). A
  switch that lands while the refresh itself is in flight is not seen.

The new credential is written back where it came from before anything uses it:
into the account's stored credential under the backup-root lock, keeping
`.prev`, or into the same Keychain item. The write is made only if the holder
still holds the bytes that were refreshed. If it fails, the refresh is reported
`failed` with `REFRESHED BUT NOT SAVED`, and the new credential is put in the
unclaimed stash and not used. After a write error the holder holds a used
generation that needs a fresh login; a holder whose credential changed while
the refresh was in flight keeps the credential that replaced it. A refresh token the server rejects (`invalid_grant`) is a
`failed` refresh: the holder reads `unverified (token dead)`, an account so
judged is an adoption target, and the account is recorded dead in
`cache/usage.json` exactly as the poller records it. The rejection counts only
while the holder still holds the credential refreshed: an account is checked
and recorded dead under the backup-root lock, and one whose stored credential
changed while the refresh was in flight (the usage poller refreshed it, say) is
a `failed` refresh saying `state changed, re-run`, and is not recorded dead.
If the poller's new credential is written only after the account was recorded
dead, the record stays unless the usage read the poller makes with it
succeeds, and otherwise until a credential lands in the account (`cswap add
--slot <n>`). A
Keychain login has no such record, so a later `--refresh` run tries it again. Any other refresh
failure is reported `failed` and writes nothing. After an applied refresh,
doctor reads every holder again and checks the refreshed ones like any
unexpired token; the notices are that read's. Every refresh attempted is reported as a `refreshed` repair.

### Files

Reads `sequence.json`, every account's stored credential (`credentials/` or the
macOS Keychain service `claude-swap`), the owner's saved config in `configs/`
(for a relabel), `~/.claude.json` (or `<CLAUDE_CONFIG_DIR>/.claude.json`), and
the live credential. On macOS the live
credential's Keychain item and `.credentials.json` are read separately, and a
notice reports a `.credentials.json` holding a different login from the item
Claude Code reads. With `--keychain` on macOS: the login keychain's item
attributes, the credential of each allowlisted `Claude Code-credentials-<hash>`
item, `sessions/`, and each target account's `.prev`. With `--refresh`:
`cache/usage.json`, the records of live `cswap run` sessions, and, when an
expired account is the live login's own, Claude Code's running-session and IDE
records under `~/.claude` (or `CLAUDE_CONFIG_DIR`), to say whether Claude
Code is running.

Without `--fix` or `--refresh`, doctor writes nothing.

- `--fix` writes `~/.claude.json`'s `oauthAccount` (relabel), `sequence.json`
  (`activeAccountNumber`, `setAside`), the adopted account's stored credential
  and `.prev`, the unclaimed stash (`credentials/.unclaimed-*`), and
  `cache/usage.json`. The relabel takes the same locks `cswap switch` does; the
  adoption and the set-aside take the backup-root lock.
- `--prune-keychain` deletes adopted `Claude Code-credentials-<hash>` items. No
  lock is taken: each item is read again and deleted only if it still holds
  the adopted bytes.
- `--refresh` writes the refreshed account's stored credential or Keychain item,
  `cache/usage.json` (a dead token), and the unclaimed stash (a write-back that
  failed).

### Exit status

| Code | Meaning |
|------|---------|
| `0` | No actionable finding remains. |
| `1` | A handled error: the roster or the live credential could not be read, or the command was run as root outside a container. |
| `2` | A usage error. |
| `4` | Actionable findings remain. After `--fix`, these are the findings its repairs did not resolve. |

### Output

The human report goes to stdout. A header says whether anything was changed
(`report only; nothing was changed`, or `nothing was changed but the refreshes
below` when `--refresh` without `--fix` attempted a refresh) and which live login was
inspected (a custom `CLAUDE_CONFIG_DIR` is named). It is followed by these
sections:

- **Live login**: its label, its shortened fingerprint and its verdict.
- **Accounts**: one line per account with its slot, email, fingerprint, verdict
  and the other holders of its token, and the set-aside marker.
- **Keychain logins**: present only after a `--keychain` scan.
- **Repairs**: present only when a repair was attempted; each is `applied` or
  `failed`.
- **Skipped**: present only when a repair was refused before anything was
  changed, each with the reason (for example the live login's own account under
  `--refresh`). `--json` reports these among `repairs` with result `refused`.
- **Findings**: each with its remedy.
- **Notices**.

A closing line counts the actionable findings. Fingerprints are shortened to
12 hex digits. No token is ever printed.

With `--json`, exactly one indented JSON document is written to stdout, and
nothing to stderr. The exceptions are the pre-existing notes every command can
print: a shell pinned by `cswap env`, and a migration notice; and, as for every
command, a usage error (exit 2) and the root refusal, which are written to
stderr as plain text with nothing on stdout. `--debug` also logs to stderr.

```
{
  "schemaVersion": 1,
  "platform": "macos" | "linux" | "wsl" | "windows",
  "fix": <bool>,
  "keychainScanned": <bool>,
  "live": <live>,
  "slots": [ <slot>, ... ],
  "findings": [ <finding>, ... ],
  "orphans": [ <orphan>, ... ],
  "repairs": [ <repair>, ... ],
  "notices": [ <string>, ... ],
  "ok": <bool>
}
```

`fix` is whether `--fix` was given. `keychainScanned` is whether the Keychain
listing ran and succeeded. `ok` is `true` when `findings` is empty. Every array
is always present, possibly empty. After an applied repair, `live`, `slots`,
`findings`, `orphans` and `ok` describe the state the repairs left.

`<live>`:

| Key | Type | Meaning |
|-----|------|---------|
| `labelEmail`, `labelOrg` | string | The live login's recorded email and organization UUID, or `""`. |
| `slot` | int \| null | The account carrying the live label (the first, if several), or `null` when the login is not managed. |
| `fingerprint` | string \| null | The live credential's fingerprint, or `null` when there is none or it could not be read. |
| `owner` | object | Present when the token's owner was verified: `email`, `org` (organization UUID), `uuid` (account UUID), and `orgName` when known. |
| `verdict` | string | `match`, `mismatch`, `inconclusive` or `unverified`. |
| `reason` | string | Present when non-empty. For `unverified`: `expired`, `token dead`, `no credential`, `no OAuth token`, `unauthorized`, `rate_limited` or `transient`, and for the live login on macOS `keychain unreadable` (Claude Code's Keychain item could not be read, so the live login is unknown; see below). Otherwise the comparison's notes, comma-separated (for example `email differs, organization differs`, or `org unrecorded`). |
| `configDir` | string | Present when `CLAUDE_CONFIG_DIR` is set: the directory whose login was inspected. |
| `shadowFingerprint` | string | macOS only, present when `.credentials.json` holds a different login from the Keychain item. |

`<slot>`: `number` (int), `email`, `fingerprint` (string or `null`),
`verdict`, `reason` and `owner` as for `<live>`, plus `sharedWith` (present
when other holders share the token: slot numbers as strings, `live`, and the
service names of Keychain logins) and `setAside` (present when the account is
set aside; the same object `cswap list --json` emits).

`<finding>`:

| Key | Type | Meaning |
|-----|------|---------|
| `kind` | string | `live-mislabelled`, `foreign-token`, `shared-token`, `orphan-login` or `ambiguous-adoption`. |
| `slots` | array of int | The accounts the finding concerns. |
| `live` | `true` | Present when the live login is part of it. |
| `fingerprint` | string | The token concerned. |
| `owner` | object | Present when the owner was verified. |
| `evidence` | object | `via` (`profile` or `fingerprint`), `outcome` (`ok`, `unauthorized`, `rate_limited`, `transient`, `expired`, `no OAuth token` or `token dead`), and `retryAfterS` when the server sent a Retry-After. |
| `remedy` | string | What to do. |

`<orphan>` (one per Keychain login the scan read, including logins another
holder also holds):

| Key | Type | Meaning |
|-----|------|---------|
| `service` | string | The Keychain service, `Claude Code-credentials-<hash>`. |
| `fingerprint` | string | Its token's fingerprint. |
| `owner` | object | Present when its owner was verified. |
| `verdict` | string | `adoptable`, `ambiguous`, `no-target` (verified, but no account needs it), `held` (an account, the live login or another Keychain login holds the same token) or `unverified`. |
| `reason` | string | Present for `unverified`, as for `<live>`. |
| `candidateSlots` | array of int | The accounts it suits. |
| `created`, `modified` | string | The Keychain's timestamps (`20261127185518Z`), when known. |

`<repair>`: `kind` (`refreshed`, `relabel-live`, `adopt`, `set-aside` or
`prune-keychain`, in the order they ran), `slot` (int; the owner's account for a
relabel, `0` when there is none), `service` (present for a Keychain login),
`result` (`applied`, `refused` or `failed`) and `detail`.

### Errors

| Message | Exit |
|---------|------|
| `unrecognized arguments: <tok>` | 2 |
| `argument --prune-keychain: requires --fix and --keychain` | 2 |
| `Failed to read the account roster: <error>` (`ConfigError`) | 1 |
| `Failed to read credentials for current account` (`CredentialReadError`): `.credentials.json` is present but cannot be read and no Keychain item was read | 1 |
| `Do not run this script as root (unless running in a container)` | 1 |

A handled domain error (`ConfigError`, `CredentialReadError`) prints
`Error: <message>` on stderr, or the JSON error envelope on stdout under
`--json`. Usage errors (exit 2) and the root refusal are always written to
stderr as plain text, even under `--json`. A repair that is refused or fails is not an error: it
is reported in `repairs`, and the exit status follows the findings that remain.

### Example (illustrative)

Claude Code's live login is labelled `alice@example.com` but holds
`bob@example.com`'s token, and an earlier switch saved it into Account-1 (on
Linux; on macOS a notice also points at `--keychain`):

```
$ cswap doctor
cswap doctor — report only; nothing was changed.
Inspecting Claude Code's default login.

Live login
  label    alice@example.com (Account-1)
  token    sha256:5d41402abc4b
  verdict  mismatch: holds bob@example.com's token (account uuid differs, email differs, organization differs)

Accounts
    1  alice@example.com  sha256:5d41402abc4b       mismatch: holds bob@example.com's token (account uuid differs, email differs, organization differs); shared with live, 2
    2  bob@example.com    sha256:5d41402abc4b       match; shared with live, 1
    3  carol@example.com  sha256:7e2f0c91d3a8       match

Findings (3)
  ! live-mislabelled sha256:5d41402abc4b
    Claude Code is logged in as bob@example.com, but its config labels the login alice@example.com. Do not switch away or run `cswap add` until this is fixed: either would save bob@example.com's token under alice@example.com's name. Log in to Claude Code again (/login) as the account you mean to use. bob@example.com's own slot is Account-2: `cswap doctor --fix` relabels the login as it, without touching the token.
  ! shared-token sha256:5d41402abc4b
    the live login (alice@example.com), Account-1 (alice@example.com) and Account-2 (bob@example.com) hold one token under different labels, so at least one label is wrong. cswap does not fetch usage for or refresh the inactive holders while it is shared. The token is bob@example.com's; see the other findings for the holders labelled otherwise.
  ! foreign-token sha256:5d41402abc4b
    Account-1 (alice@example.com) holds bob@example.com's token, not its own. Switching to it would log you in as bob@example.com. `cswap doctor --fix` sets it aside so nothing switches to it meanwhile. For each, log in to Claude Code as the account it is labelled, then run: cswap add --slot N.

3 actionable findings.
$ echo $?
4

$ cswap doctor --fix
cswap doctor --fix — the accounts below are as the repairs left them.
Inspecting Claude Code's default login.

Live login
  label    bob@example.com (Account-2)
  token    sha256:5d41402abc4b
  verdict  match

Accounts
    1  alice@example.com  sha256:5d41402abc4b       mismatch: holds bob@example.com's token (account uuid differs, email differs, organization differs); shared with live, 2 (set aside: holds bob@example.com's token)
    2  bob@example.com    sha256:5d41402abc4b       match; shared with live, 1
    3  carol@example.com  sha256:7e2f0c91d3a8       match

Repairs (2)
  + relabel-live applied
    Relabelled the live login from alice@example.com to Account-2 (bob@example.com); its token was not touched.
  + set-aside applied
    Set Account-1 (alice@example.com) aside: it holds bob@example.com's token. It will not be switched to, run or fetched until you log in to Claude Code as alice@example.com and run: cswap add --slot 1.

No actionable findings.
```

To list the findings' kinds in a script:

```
$ cswap doctor --json | jq -r '.findings[].kind'
live-mislabelled
shared-token
foreign-token
```

### See also

`cswap list`, `cswap add`, `cswap switch`,
[JSON OUTPUT CONTRACT](#json-output-contract), and `docs/DESIGN.md` A29.

---

## cswap login

### Synopsis

```
cswap login [<NUM|EMAIL|ALIAS>] [--sso] [--warn-days N] [--debug]
cswap login --check [--json] [--warn-days N] [--debug]
```

### Options

| Option | Type | Default | Constraints |
|--------|------|---------|-------------|
| `NUM\|EMAIL\|ALIAS` | positional | none (menu) | At most one. Not with `--check`. |
| `--check` | flag | off | List the accounts that need a login and exit. Needs no terminal. |
| `--json` | flag | off | Requires `--check`. |
| `--warn-days N` | int | `$CSWAP_LOGIN_WARN_DAYS`, else 7 | 0–90. Also `--warn-days=N`. |
| `--sso` | flag | off | Passed to `claude auth login`. Not with `--check`. |
| `--debug` | flag | off | — |

### Description

Signs a managed account in again without touching the live login. A login
dies when its hard expiry passes (see Login expiry under `cswap list`) or when
its refresh token is revoked. The only repair used to be logging Claude Code
itself in as that account and running `cswap add`, which replaced the live
login for every running session. `cswap login` runs Claude Code's sign-in in a
throwaway profile instead and saves the result as the account's stored
credential. The live login, the roster's active account and running sessions
are not changed. Use it for inactive accounts; renew the live account with
`/login` in Claude Code, then `cswap add`.

The interactive form needs a terminal on both stdin and stdout, and `claude`
on `PATH`. It is refused on Windows. `--check` has none of these requirements.

**One round.** Each sign-in attempt:

1. Creates a sign-in profile, `<backup_root>/login-tmp/r-<digits>/`, holding
   `cfg/` and `work/`. All three directories are mode 0700.
2. Prints

   ```
   Opening Claude Code's sign-in for <email> in a throwaway profile.
   Your live login and running sessions are not touched.
   ```

3. Runs `claude auth login`, with `--email <email>` when an account was named
   or chosen and `--sso` when given. The environment has
   `CLAUDE_CONFIG_DIR=<profile>/cfg` and the authentication-override variables
   removed (see ENVIRONMENT), and the working directory is `<profile>/work`,
   so a project `.claude/` in the current directory cannot run hooks or MCP
   servers under the new login. `claude` owns the terminal until it exits.
4. Reads the login `claude` left in the profile, whatever its exit status. The
   identity and config come from `cfg/.config.json` when present, else
   `cfg/.claude.json`. On macOS the credential comes from the Keychain item
   `Claude Code-credentials-<hash>`, where `<hash>` is the first 8 hex digits
   of the SHA-256 of the `cfg` path. If that item is absent or the Keychain
   is unusable, it comes from `cfg/.credentials.json`, which is the only
   source on other platforms. If the Keychain was unusable, there is no such
   file, and the config does carry the signed-in identity, the round fails
   with a `CredentialReadError`: `The sign-in completed, but its login could
   not be read from the Keychain (<cause>) and it left no credentials file.
   Nothing was saved.` It is not reported as a sign-in that did not complete,
   and no retry is offered.
5. Checks the login's identity (below), asking a question first where one is
   needed. Nothing is written before the answer.
6. Saves the login. This is the same operation as `cswap add`, with four
   differences. It stores exactly the bytes read in step 4. It does not make
   the account active. Under the backup-root lock it checks again that the
   identity is still the one confirmed and, for a refresh, that the account
   still holds it; an account removed or moved meanwhile is refused. And if
   the profile endpoint answers 401 for an unexpired access token, the login
   was revoked before it could be saved, and it is refused. `cswap add`'s other
   refusals apply too (a token another account holds, a token owned by another
   account, a set-aside account's own credential), worded for "the new login".
   On success `cswap add`'s `Updated credentials for Account <n> …` or
   `Added Account <n>: …` line is followed by a dim
   `Login expires <YYYY-MM-DD> (in <Nd>).` when the expiry is known (the date
   in local time).
7. Deletes the profile (see Cleanup).

If the profile holds no login, the round prints `No login found: the sign-in
did not complete (claude exited <n>). Nothing was saved.`, where the exit
status is included only when it is non-zero, and asks `Try again? [y/N]`. A
login that is present is used even when `claude` exited non-zero. An API-key
login (a managed key, a `primaryApiKey` in the config, or an `sk-ant-api`
credential) is refused; use `cswap add-token`. A retry always starts in a new
profile.

**Choosing the account.**

- **An account** (`cswap login 3`, an email or an alias). One round for that
  account, with no further question when the sign-in matches it. Refused before
  `claude` starts when the account is the live login, an API-key account, or
  an identity two slots hold.
- **A number with no account in it.** The login is added as a new account in
  that slot after `Add <email> [<tag>] as Account <n>? [Y/n]`. No `--email` is
  passed.
- **An email or alias cswap does not know** is refused with
  `AccountNotFoundError`, pointing at the menu's `n`.
- **No argument.** The accounts that need a login (see `--check` below) are
  listed as a menu. A number signs that account in. `n` signs in an account
  cswap does not manage yet and asks `Add <email> [<tag>] as Account <n>?
  [Y/n]` before adding it in the next free slot. `q`, or end of input, quits.
  The live account is listed with `-` in place of a number and cannot be
  chosen. After each round the menu asks `Another login? [y/N]`. A corrupt or
  unreadable `sequence.json` is refused before each listing, with nothing
  listed, asked or started.

**Identity rules.** Once the sign-in is read:

- **The live account is refused on every path**, including `n`. Its stored
  copy is overwritten by the live login at the next switch away, so a second
  login saved into it would be lost, and the live login itself belongs to
  Claude Code. The refusal says to use `/login` in Claude Code and then
  `cswap add`, or to switch to another account first and then run
  `cswap login <n>`.
- **An identity held by two or more slots is refused.** Remove the duplicate
  first.
- **A different account than the one asked for.** The round asks:

  ```
  Logged in as bob@example.com [personal], not alice@corp.com [Corp].
    r) retry as alice@corp.com (sign out of bob@example.com in the browser first)
    a) refresh Account 5 (bob@example.com [personal]) with this login instead
    q) discard this login
  ```

  `q` discards the login; from the menu, it ends only that round. When the
  login is not managed, `a` reads `add <email> [<tag>] as a new account
  (Account <k>) instead`. The same email in a different organization is a
  different account: the header says so, and `a` is never worded as a refresh
  of the account asked for. It adds the login as a new account, or, when that
  other-organization identity is already managed in slot M, reads `refresh
  Account M (...) with this login instead`. Signing out would only sign the
  same user back in, so `r` reads `retry as <email> [<tag>] (choose that
  organization when signing in)`:

  ```
  Logged in as alice@corp.com [Other]: the same email in a different organization than Account 3 (alice@corp.com [Corp]).
    r) retry as alice@corp.com [Corp] (choose that organization when signing in)
    a) add alice@corp.com [Other] as a new account (Account 6) instead
    q) discard this login
  ```

  When an API-key account holds the login's identity, `a` is not offered: a
  dim note says why, and the prompt is `Choose r or q: `.
- **A numeric empty slot whose login is already managed** in slot M offers
  only `a) refresh Account M with this login` or `q) discard this login and
  quit`. `cswap login` never moves an account; the message gives the
  `cswap move` command for that.
- **`n` with a login that is already managed** asks `<email> [<tag>] is already
  Account <m>. Refresh it with this login? [Y/n]`.
- **A login whose identity an API-key account holds**, from `n` or a numeric
  empty slot, is refused, because the only place to save it would be that
  account and an OAuth login cannot refresh an API-key account (see
  `cswap add`): `<email> [<tag>] is Account <n>, an API-key account; an OAuth
  login cannot refresh it. Replace its key with 'cswap add-token', or remove
  the account first. Nothing was saved.`

**`--check`.** Lists the accounts that need a login, from one read of the
stored state. It makes no network call and refreshes no token. A corrupt or
unreadable `sequence.json` is an error (exit 1), never an empty list; an
absent one lists nothing and exits 0. An account is
listed when it has at least one of these reasons. Its row lists them in this
order:

| Reason | Condition | Menu wording |
|--------|-----------|--------------|
| `relogin_required` | The account reads `relogin_required` and its login has not expired: its refresh token is dead. | `re-login needed (refresh token dead)` |
| `login_expired` | The login's known hard expiry, plus 2 minutes, has passed. It replaces `relogin_required` on the same row. | `login expired 2d ago` |
| `no_credentials` | The account has no usable stored credential. | `no stored credentials` |
| `set_aside` | The account is set aside (see `cswap list`). | `set aside: holds <owner>'s token` |
| `shared_token` | Another login holds the account's token (see `cswap list`). | `shared token (another login holds this token)` |
| `login_expiring` | The login expires within the warn window and has not expired. | `login expires in 3d` |

API-key accounts are never listed. A set-aside account's stored credential is
another account's, so its row carries no expiry reason and no expiry. An
account whose session profile kept its usage readable (see Login expiry under
`cswap list`) is still listed as `login_expired`, because its stored login is
expired and a switch would install it. Rows with any reason other than
`login_expiring` come first, by slot number. Then come the rows whose only
reason is `login_expiring`, soonest expiry first, with ties by slot number.
The live account is listed like any other.

The warn window is `--warn-days`, else `CSWAP_LOGIN_WARN_DAYS`, else 7 days.
`0` turns `login_expiring` off; the other reasons are unaffected. The window
affects only what is listed and marked: it never changes what is fetched or
switched to.

**Cleanup.** Every sign-in profile is deleted when its round ends: on success,
on a refusal or error, on a retry or quit, on Ctrl-C at a cswap prompt, and on
SIGHUP or SIGTERM. On macOS the profile's Keychain items go with it:

- After a successful save, the `Claude Code-credentials-<hash>` item is deleted
  only if it still holds the bytes that were saved. If it has changed, it is
  left in place with the warning `The sign-in's Keychain login changed after
  cswap read it, so it was left in place; 'cswap doctor --keychain' lists it.`
- On every other path the item is deleted if present.
- The managed-key item `Claude Code-<hash>` is deleted if present.

These items are addressed only through the hash of a profile path cswap
created. Each round holds a lock on `<profile>/owner.lock` while it runs. A
profile whose lock nobody holds was left by a crashed or killed `cswap login`.
The next interactive `cswap login` deletes such profiles, and their Keychain
items, before it does anything else, and prints `Discarded <n> leftover
sign-in profile(s) from an interrupted cswap login.` A leftover is never
offered for adding. On Linux and WSL a leftover profile keeps its login in a
plaintext `cfg/.credentials.json`, in a 0700 directory, until that sweep.

**Signals.** While `claude` runs, Ctrl-C belongs to it. cswap catches and
drops the SIGINT, so that it can read and delete the profile afterwards. Ctrl-C
at one of cswap's own prompts cancels as usual: the profile is deleted and
cswap exits 130. A SIGHUP or SIGTERM while a sign-in profile exists silences
cswap's output, sends SIGTERM to `claude`, waits up to 3 seconds and then kills
it, deletes the profile, and exits 129 (SIGHUP) or 143 (SIGTERM). If the
signal arrives before `claude` has started, `claude` is never started. A
`claude` that is killed may leave the terminal in raw mode; cswap does not
restore it.

### Files

Reads `sequence.json`, every account's stored credential, the live
`~/.claude.json` (or the honoured `CLAUDE_CONFIG_DIR` one), `cache/usage.json`,
and the session profile of an inactive account whose login has expired. The
menu and `--check` also read the live credential, for the live account's row.
It never writes the live login. The interactive form
also creates and deletes `<backup_root>/login-tmp/` entries: the creation
lock `login-tmp/.lock` and each profile `login-tmp/r-<digits>/` with its
`owner.lock`, `cfg/` and `work/`. It reads the profile, writes the account's
record in `sequence.json`, its `configs/` and `credentials/` files (or the
macOS Keychain service `claude-swap`) and its row in `cache/usage.json`, and
on macOS deletes the profile's Keychain items. `--check` creates no profile.

### Exit status

| Code | Meaning |
|------|---------|
| `0` | Success. `--check`: no account needs a login. The menu: no round failed, including when the user quit or declined. |
| `1` | A handled error, or a named account that was not signed in (the reason is already printed). The menu: at least one round ended in an error. `--check`: a corrupt or unreadable `sequence.json`. |
| `2` | A usage error, or the interactive form without a terminal. |
| `4` | `--check`: at least one account needs a login. |
| `129`, `143` | Terminated by SIGHUP or SIGTERM during a round. |
| `130` | Interrupted by SIGINT at a cswap prompt. |

### Output

The interactive form writes its prompts and messages to stdout and the errors
of a menu round to stderr.

The `--check` human output is one line per account, its columns aligned: the
slot, `<email> [<tag>]` (with `(active)` on the live account), the reasons
joined by commas, and the expiry in ISO-8601 UTC when known. With nothing to
list it prints `No account needs a login.`

With `--check --json`, exactly one indented JSON document is written to stdout:

```
{
  "schemaVersion": 1,
  "warnDays": <int>,
  "needsLogin": [ <row>, ... ]
}
```

`warnDays` is the window used. `needsLogin` is in the order above and is `[]`
when nothing needs a login. A `<row>` holds `number` (int), `email`,
`organizationName`, `organizationUuid`, `active` (bool) and `reasons` (array
of the codes above). It also holds `alias` when one is set, and
`loginExpiresAt` (ISO-8601 UTC, the same format as `list --json`) when the
expiry is known.

### Errors

| Message | Exit |
|---------|------|
| `unrecognized arguments: <tok>` (an unknown flag or a second account) | 2 |
| `argument --json: requires --check` | 2 |
| `argument --check: not allowed with an account argument` | 2 |
| `argument --sso: not allowed with --check` | 2 |
| `argument --warn-days: expected one argument` | 2 |
| `argument --warn-days: login warn days <n> is outside 0-90`, or `… is not a whole number of days` | 2 |
| `cswap login needs an interactive terminal. To list accounts that need a login: cswap login --check` | 2 |
| `cswap login is not supported on Windows. …` (`SessionError`) | 1 |
| `Claude Code ('claude') was not found on PATH. …` (`SessionError`) | 1 |
| `No account found with identifier: <id>. …` (`AccountNotFoundError`) | 1 |
| `<email> [<tag>] is the live login, which cswap login never touches. …` (`ValidationError`) | 1 |
| `<email> [<tag>] is held by more than one account (<slots>). …` (`ConfigError`) | 1 |
| `Account <n> (<email>) is an API-key account; …`, `<email> [<tag>] is Account <n>, an API-key account; an OAuth login cannot refresh it. …` and `This sign-in produced an API-key login, …` (`ValidationError`) | 1 |
| `The sign-in completed, but its login could not be read from the Keychain (<cause>) and it left no credentials file. Nothing was saved.` (`CredentialReadError`, macOS) | 1 |
| Corrupt or unreadable `sequence.json` (`ConfigError`, names the file and the repair/restart options) | 1 |
| `The server rejected the new login's access token as unauthorized: …` (`ValidationError`) | 1 |
| `Account <n> no longer holds <email>: it was removed while the login ran. …`, `<email> moved from Account <n> to Account <m> while the login ran. …` (`ConfigError`) | 1 |

The terminal refusal is checked before Windows, and before anything reads
stdin, so piped input is never consumed. Usage errors are written to stderr as
plain text. A handled error prints `Error: <message>` on stderr, or the JSON
error envelope on stdout under `--check --json`. In the menu, an error ends
only that round.

### Example (illustrative — requires an interactive terminal and Claude Code)

```
$ cswap login
Accounts that need a login:
  1)  3  alice@corp.com [Corp]       re-login needed (refresh token dead)
  2)  5  bob@example.com [personal]  login expired 2d ago
  3)  7  carol@corp.com [Corp]       login expires in 3d
  -   1  dave@corp.com [Corp]        login expires in 5d — active account: renew with /login in Claude Code, then 'cswap add'
                                     (or switch to another account first, then 'cswap login 1')
Choose 1-3, n = new account, q = quit: 2

Opening Claude Code's sign-in for bob@example.com in a throwaway profile.
Your live login and running sessions are not touched.
... claude auth login runs ...
Logged in as bob@example.com [personal].
Updated credentials for Account 5 (bob@example.com [personal]).
Login expires 2027-01-06 (in 30d).
Another login? [y/N] n
```

Without a terminal:

```
$ cswap login --check
3  alice@corp.com [Corp]          relogin_required
5  bob@example.com [personal]     login_expired     2026-12-05T10:11:12Z
7  carol@corp.com [Corp]          login_expiring    2026-12-10T09:00:00Z
1  dave@corp.com [Corp] (active)  login_expiring    2026-12-12T09:00:00Z
$ echo $?
4
```

To list the slots that need a login in a script:

```
$ cswap login --check --json | jq -r '.needsLogin[] | select(.active | not) | .number'
3
5
7
```

### See also

`cswap add`, `cswap list`, `cswap doctor`,
[JSON OUTPUT CONTRACT](#json-output-contract), and `docs/DESIGN.md` A30.

---

## cswap tui

### Synopsis

```
cswap tui [--debug]
```

Legacy: `cswap --tui`. A bare `cswap` in an interactive terminal opens the TUI.

### Description

Opens the full-screen interactive dashboard (accounts, usage, live switching,
an auto-switch screen). Requires an interactive terminal on both stdin and
stdout; a bare `cswap` invoked from a pipe or non-interactive context prints the
`no command given` usage error instead of opening the dashboard.

A keybinding bar at the bottom of each screen lists the keys available there:
on the dashboard, `s` switch accounts, `w` watch, `r` refresh all, `q` quit; on
the switch screen, `enter` switch, `b` best pick, `r` refresh this, `esc` back;
on the watch screen, `s` switch, `r` refresh all (while a target is selected,
`enter` confirm and `r` refresh this), `esc` back; on the auto-switch screen,
`l` go live / dry-run, `t` threshold (with `←`/`→` to adjust and `enter` to
finish while adjusting), `m` model limits (not while adjusting), `esc` back.

On the auto-switch screen, `m` turns per-model weekly limits on or off for the
switch decision, and **saves** the choice to `settings.json` as
`autoswitch.model` (on writes `all`, off removes the key), so `cswap auto` and
later sessions decide the same way. This differs from `t`, whose threshold
change lasts only for the session. A configured name list such as `Fable,Opus`
counts as on: the first `m` turns it off, and the next writes `all`. The running
engine restarts in its current mode (dry-run or live) on the new setting,
keeping a session threshold; `m` does nothing while the threshold is being
adjusted (finish with `enter` first). A switch the old engine had already
decided on is dropped rather than made. The summary line beside the mode badge
states the setting — `model limits off`, or `model limits on (Fable)` naming
the per-model windows the accounts report; on a narrow terminal the names drop
first, and below about 57 columns the line is cut and the setting with it — and
the event log records each change, for example `— per-model limits off (saved):
switching on account-wide 5h/7d only —`. If `settings.json` cannot be written
(for example, it is not valid JSON), the setting and the engine are unchanged
and the log and a toast give the error.

The refresh keys fetch usage now. "Refresh all" fetches every account; "refresh
this" fetches the account under the cursor. Both bypass the pacing that
governs the dashboard's own polling: an account read recently, one in a
failure backoff, and one whose poll is parked until its window resets are all
fetched, including one whose last fetch failed a moment ago. Some accounts are
still not fetched:

- one whose fetch is still in flight, claimed by any `cswap` within the last
  10 seconds;
- one with nothing to fetch with: a dead refresh token, no stored credentials,
  or an API key;
- the active account while its access token has expired and Claude Code or a
  live session is running, because only that owner may refresh it;
- one the usage endpoint told to wait: its last fetch was refused with
  `http-429` and a Retry-After that has not yet passed. Its row says `retry in
  Xm`, which is the endpoint's wait, not cswap's own backoff (that one is
  bypassed). After that time a refresh fetches it. A 429 that named no wait,
  or `Retry-After: 0`, and every other failure stay refreshable. The toast
  says so instead of promising a fetch: `<name> is rate-limited · retry in
  3m`, or for refresh all `Refreshing usage for all accounts… (skipping
  <name>: retry in 3m)`, `(skipping k rate-limited accounts)`, or `Every
  account is rate-limited · retry in Xm`. In the "Refresh usage…" submenu
  such an account's row carries `(rate-limited · retry in 3m)`.

A refresh pressed while a poll is running starts as soon as that poll
finishes. `f` still works as refresh
all, the key that action had when it was hidden.

The dashboard's menu nests: "Refresh usage…", "Add account…", "Disable /
enable account…" and "Remove account…" each open a submenu, and `esc` or `←`
returns to the level above. "Refresh usage…" lists "All accounts" and then
each account; choosing an account refreshes it and stays in the submenu, so
several can be refreshed in turn. The submenus that list accounts show one row
per managed account, and those rows track the roster as it changes: an account removed,
added, renamed, or disabled from another `cswap` instance or by the
auto-switch engine appears, disappears, or relabels itself on the next
poll, rather than at the next visit to the submenu. A remove row also
carries the account's state, in the account card's colors — `● active` for
the account currently signed in, `(disabled)` in the warning color for one
held out of rotation, and `(set aside: holds <owner>'s token)` in the warning
color for one `cswap doctor --fix` set aside (see `cswap list`). The account
card carries the same set-aside marker. An inactive set-aside or shared-token
account's card shows its usage note and no `last seen` line. The account card
and the remove and refresh rows also carry `cswap list`'s login-expiry marker
in the warning color, `(login expires in 5h)` or `(login expired 2d ago)`,
under the same warn window (`CSWAP_LOGIN_WARN_DAYS`), and likewise omit it on
an inactive set-aside account. The monitor's
per-account rows do not carry it, because they are laid out without a clock;
an inactive account whose login has expired shows the re-login note there
instead.

The TUI's notes for the states `cswap login` fixes name the command with the
account's slot number and say to run it in another terminal, since this one is
running the TUI: `re-login needed — run cswap login 4 in another terminal
(login expired or refresh token dead)`, `no credentials — run cswap login 4 in
another terminal`, and the same for a set-aside or shared-token account, with
its explanation in the parentheses. On the active account the note reads
`re-login needed — /login in Claude Code, then cswap add (…)` or `no
credentials — /login in Claude Code, then cswap add`, because `cswap login`
refuses the active account. Where the row is too narrow for the whole note, it
drops the parenthesised explanation first, then `in another terminal`, and the
command last: `re-login needed — run cswap login 4`. Each shorter form is the
start of the longer one, and a row draws the longest form that fits beside
the account's whole identity before it narrows the identity at all.

While the disable or remove submenu is open, the accounts monitor above it shows
only the active account's card, without the per-account rows it shows on
every other screen. The submenu is already listing the roster; the card
above states which account the terminal is signed in to now, which is what
the list itself cannot say about the row the cursor happens to be on. The
refresh submenu keeps the per-account rows, because they are what a refresh
changes.

Selecting an account in any of these submenus acts on the roster as it is at that
moment, not as it was when the submenu was drawn. An account that has left
the roster in between is reported and nothing is done — including on the
disable path, which has no confirmation step. The removal confirmation
names an account by email; if the slot changes hands while that
confirmation is on screen, answering it removes nothing and reports who
holds the slot instead. Two accounts sharing an email are told apart by
organization, which is the only thing that distinguishes them. A completed
removal or disable reports itself; both previously completed without
acknowledgement.

Disabled accounts appear in the switch and watch lists and remain valid
explicit targets there, since disabling holds an account out of automatic
rotation rather than out of the roster. The auto-switch screen's ranked
"Next best" candidates panel excludes disabled accounts entirely — an
account held out of automatic rotation never appears in a ranking of
automatic-switch targets. A quarantined account (one the auto engine has
sidelined for a dead or identity-mismatched stored credential; see
`cswap auto` below) is not excluded the same way: the panel keeps its row
but labels it "quarantined (<reason>)" in place of a usage figure, rather
than ranking it as a target, since quarantine is transient and clears
itself once the account's stored credential is replaced. Recovery is
logging in with the account and running `cswap add`.

A candidate with a readable usage figure lists every rate-limit window the
account reports, not only the one it is ranked by, laid out as one shared
table rather than repeated per row: a header line names each window once,
in a fixed relative order — `5h` before `7d` before every per-model weekly
window — regardless of which candidate's row happens to report one first.
The per-model columns follow those two, ordered by name. No part of the
header depends on the ranking: were a column's place decided by which
candidate happens to report it first, an account reporting only a `7d` figure
ranked ahead of one reporting both would print `7d` before `5h`, and two
accounts reporting different models would swap their columns as they
re-ranked — the header reshuffling itself from one poll to the next with no
resize and nothing about any account changed, which no other usage display in
`cswap` does, since the account card, the minimized account line, and
`cswap list` all read `5h` before `7d` always. Every candidate below the header supplies only its own figures
under those headings. A candidate that does not report a given column's
window shows an em dash there, in plain muted text rather than an empty
cell — plain, never the dimming an unmatched window's own figure carries
and never the color an exhausted one's would, so a missing figure is never
mistaken for either.

A quarantined, sentinel, or usage-unknown candidate reports no window at
all and so occupies no column: its row carries the reason in place of the
figures, starting right after that row's OWN email and running to the row's
own width budget from there — not a column shared with the window rows, so
two labeled rows can start their reasons at different columns when their own
emails differ in length. What IS shared, and laid out against the SAME
width on every row, is how far the identity column as a WHOLE may narrow: a
labeled row's own reason may narrow it only as far as the reason's own
guaranteed floor requires, never by its full length: a single long reason
(the re-login sentinel's note runs past 90 characters) narrowing the shared
column on behalf of its own full text would buy itself room out of every
OTHER candidate's email, on the panel and the monitor alike. The floor a
reason is guaranteed is its classifying first word plus a trailing
ellipsis — "quarantined…", "re-login…", "usage…" — since "quarantined",
"re-login", or "usage" is the reason's classification, and a cut landing
inside that word ("quarantin…") would state nothing a reader could act on;
the reason never clips shorter than that, or the whole reason when it is
already shorter. A reason with no word to keep — an unrecognized state
identifier the store reported verbatim, carrying no mapped wording of its
own — has no classification to protect, so it may clip inside itself once
it runs past twelve columns; a prefix of an identifier still identifies it
as well as anything short of the whole does. Down to that floor, and no
further, does a labeled row's
reason narrow the shared identity column; a reason that still does not fit
past that point clips ITSELF instead, in its own color — the warning color
for a quarantine reason, muted for a sentinel or "usage unknown" — never the
plain muted marker a narrowed email carries. Because the reason is drawn
against that row's OWN email rather than the widest one on the panel, a row
whose own email is shorter than the panel's widest is charged nothing for
the difference and states more of its reason than the shared floor alone
guarantees. In practice this means a labeled row spends its OWN email first
as the terminal narrows — clipping toward its own bare ellipsis while its
reason stays whole — and only once its own email is fully spent does the
reason itself begin to clip, toward its floor. The shared identity column
every OTHER row's email draws from is a separate, later concession: it
narrows only once even the widest reason's floor no longer fits beside a
full shared column, and even then it costs a row nothing until its own
email would not have fit the narrower column anyway. A width too narrow to
hold even a table's widest floor
is not a width this table renders a reason row at all — it is a width at
which the table gives up, in its entirety, the same way it gives up when a
readable row's slot number and fully-narrowed email do not fit: never a row
stating half a reason, never a row stating none.

A cell holds two figures: the utilization percentage, right-aligned, and
beside it, in its own aligned sub-column, the reset countdown, left-aligned.
Each column is exactly as wide as its widest FIGURE, so a percentage always
sits under its heading regardless of how many digits it or its neighbors
carry — and a column costs what its numbers cost, never what its window is
called. A utilization past 999%, in either direction, prints as `>999%` or
`<-999%` rather than the true figure, so one absurd measurement never sets
the width every account on the row pays for; the ranking, the severity
color, and whether a window counts as exhausted are unaffected and still
read the real, unbounded number. The
account card and `cswap list` do not share a column with any other account
and always print the real figure, however large. A heading too wide for the
room it sits over is shortened instead, and
every heading on the row is shortened together, never past the point at which
two different models would read alike: an ambiguous heading is terse, a
colliding one is false. So the same three accounts cost the same width whether
their model is called `Fable` or `claude-opus-4-5-20251101`. On this panel a
heading never shortens past four columns — a whole syllable — because the
panel's own per-line fallback (below) always spells a model's name in full,
and a heading trimmed any further would name a window worse than that
fallback does. The countdown is recomputed from the window's reset
timestamp at render time, never served from the countdown string the
measurement was fetched with — a stored string is correct only at fetch time
and drifts as the measurement ages — and reads `now` once the reset has
elapsed, or nothing when the reset timestamp is absent or unparseable. It
keeps the wording `cswap tui` uses everywhere else (`2d 4h`, `6d`, `now`),
minus the leading "resets": the column heading above it already names the
window, so the cell does not repeat it on every row.

Which windows count toward a row's rank — and toward the auto engine's own
pick — is a narrower set: `5h` and `7d` always, plus a per-model window named
by `autoswitch.model` (see SETTINGS below). Every other per-model window
still gets a column — so it can be watched before it is configured to
matter — but never moves any row's rank. Emphasis is per cell, not per row,
since which window binds a candidate's rank varies from row to row within
one column, and it reads three ways, not two. Severity color states what a
figure MEANS, and every COUNTED figure carries it — the same color the
account card's bars, the monitor's own per-row fallback line, and
`cswap list` already show a used-up window in — whether or not that figure
happens to be the one the row is ranked by. A window that has run out — at
or over its limit — carries that same severity color too, whether or not it
counts: an EXHAUSTED figure is the single most important number on its row,
the one that says the account cannot serve that window at all, and it never
fades into the muted background merely because nothing presently counts it.
Bold states a third, separate fact: which figure the ranking and the engine
act on. Only the binding window — the counted window with that row's
highest percentage — renders bold; a counted window that is not binding
carries the identical severity color, not bold, and neither does an
exhausted-but-uncounted one, since bold marks the ranking figure and an
uncounted window is never that. Only a window that is BOTH uncounted and
short of its limit carries neither color nor bold: muted and dim. This
third level matters most on the dashboard's accounts monitor, whose columns
are never counted at all — its ranking axis is always the bare `5h`/`7d`
pair, never `autoswitch.model` — so without it a per-model window that had
run completely out would read there exactly as one sitting at 40% does; the
per-row layout the table replaces has always flagged that case outright (as
`Fable (!)`, further below), and the table states the same fact in color
rather than in nothing. A countdown beside a cell always stays
muted and never bold, whichever cell it sits beside and whichever of the
three levels its own figure carries, since a reset time is supporting
detail and never the ranking figure itself.

An account that reports two windows under the same display name — two
per-model weekly windows sharing a name is the practical case — gets two
columns of that name, not one shared column: the table never merges same-
label figures from one row into a single cell. A merge would have to pick
which of the two figures a reader sees and which one is silently dropped,
the row's ranking figure among the candidates for dropping, so the table
gives every reported window its own column instead, at the cost of a
repeated heading exactly when, and only when, an account repeats a label.
Whichever windows a row reports and however its labels land, one fact never
varies: the cell carrying the row's ranking figure is on the table, and it
is the row's one bold cell.

A column heading is always muted, and additionally dim when its window is
uncounted on the currently configured axis, so a dimmed heading and the
header's own `Next best · counting 5h, 7d` note (`Next best · counting 5h, 7d, Fable` with
`autoswitch.model` set; `Next best · counting 5h, 7d, all models` for the
`all` sentinel) always agree about which columns matter to the ranking.
The note names `5h` only when some listed account reports a 5-hour window.
A verified Ultra account has none, so a panel listing only such accounts
reads `Next best · counting 7d`.

No line of the table ever wraps, regardless of terminal width. A table that
does not fit narrows one reduction at a time, re-measuring after each: the
column headings shorten first, all together, down to the narrowest spelling
that still tells two different models apart — a heading names a column
whose figures are on the screen regardless of how it is spelled, so it gives
ground before anything a reader cannot infer some other way does. Once every
heading is at its narrowest, the countdowns give way next: uncounted
columns first, then counted ones, rightmost column first within each, with
the ranking figure's own countdown held back to last on this panel — the
same order this panel's per-line layout gives them up in. Then the row's
email narrows toward a bare ellipsis, because a row's figures are what the
row is there to show and the slot number alone still identifies it once the
email is gone; a labeled row's reason concedes the other way around, itself
first and this shared column only once its own floor is reached (above).
Only past that does a whole column go.

Three kinds of column never go at all. A counted one — some row's rank may
rest on exactly that column, and dropping it would hide that row's ranking
figure to make room for a column that matters less to every other row. The
column carrying any row's own ranking figure, or, for a row nothing counts on
at all, its highest figure — so no account is ever left a line of bare dashes.
And, on the accounts monitor, a column some account has exhausted (used up, at
or over 100%) in: a window that has run out is the single most important
figure on that row, and that monitor's own per-line layout states it
unconditionally, so the table does too. This panel does not pin an exhausted
per-model column, because its own per-line layout drops that figure at every
width as well; pinning it here would cost the whole panel its table to protect
something the layout replacing it then discards.

Among the columns that CAN go, the one the FEWEST accounts report goes first —
a model one account reports before a model three do — and all the columns of
one model name go together or not at all, so an account that does report that
model is never shown a dash under a heading it belongs under. A table that has
dropped columns says so, once, at the end of its heading row: a muted `+2`.

The width below which no table can exist at all is not a fixed column count
and is not guesswork: it is the width of the fully narrowed table — every
droppable column gone, every heading at its shortest, every email down to
its ellipsis — and it moves with the data, more pinned columns, longer
labels, a longer reason or a wider slot number all pushing it out. Below
it the panel never attempts a table; laying out each candidate on its own
line is the only option there is.

At or above that width a table CAN be built, but building one is not
reason enough to show it. Comparing the two layouts at the SAME width
turns out not to be safe on its own: a table and a candidate's own line
each grow more informative as the terminal widens, but not always at the
same pace, so a bare side-by-side comparison taken at one width can favor
the per-line layout, then the table, then the per-line layout again as the
terminal keeps growing — measured, not hypothesized: on real rosters the
naive comparison can cost several figures on a panel exactly one column
WIDER, the opposite of what widening a terminal is supposed to do. So the
panel instead prices the table against a FIXED target: what each
candidate's own line would state at the width the table itself needs to
show everything it has, never at the narrower width actually on screen.
Because a candidate's own line only ever gains detail as it is given more
room, that fixed target already states at least as much as comparing at
the render width would demand, and it does not move as the terminal is
resized — which is what keeps the comparison well behaved as the terminal
grows: once a wider terminal earns the table, every terminal wider still
keeps it.

The fixed target depends on neither the width of the terminal nor on
anything that changes between two polls of the same terminal. It does not
depend on how long any one candidate's reason is: sizing it by the widest
reason on the panel would let one account's own text — not even shown at
the width in question — decide whether every OTHER account gets the
table, so a reason costs nothing beyond its own row. Nor does it read a
clock: every reset countdown priced into it is stated at the widest a
countdown's wording can ever be, never at how much time a window actually
has left, so the choice between the table and the per-line layout is the
same at every moment a terminal holds still — a countdown ticking down
between two polls narrows what a chosen layout draws; it never flips which
layout is chosen.

Held to that fixed target, the panel counts what each layout actually puts
on the screen: how many utilization figures survive whole, how many reset
countdowns survive whole, and, for a quarantined, sentinel, or
usage-unknown row, how many characters of its reason survive the cut. The
table is drawn only when it states no fewer of each of those than the
per-line layout would; the moment it states fewer of any one of them, the
whole panel falls back instead, to laying out every candidate on its own
line — `5h 12% (resets 3h 20m) · 7d 88% (resets 2d 4h) · Fable 40%
(resets 6d)`, narrowing on its own down to a bare slot number, a labeled
row narrowing its email before its reason. A tie goes to the table: where
both layouts would state the same figures, the same resets and the same
reasons, the table's aligned columns are pure gain the reader pays nothing
for. The choice is a property of the whole panel, never of one row: at a
given width every candidate goes through the table or every candidate goes
through the per-line layout.

The reason a wider shared table can still lose this comparison is
structural, not a defect in how it narrows. Its columns are the union
across every candidate, so a row pays the width of every OTHER candidate's
windows too — including an em dash under a column it has nothing to
report there — while a candidate's own per-line layout pays only for what
that candidate has. On a roster where accounts report different per-model
windows, the table can therefore end up stating the same figures spread
over more columns, and buys the room by shedding countdowns a candidate's
own line still affords. No reordering of what narrows first changes that;
it is the price a shared column pays for lining every account's figures up
under one heading, and it is why the comparison, not the width alone,
decides which layout a reader sees.

One thing this comparison deliberately leaves out: how much of a
candidate's own identity — the alias or email — is on the screen. A
shared table buys its column alignment out of that very cell, so weighing
identity in the same comparison would refuse the table at exactly the
widths where lining every account's figures up under one heading is what
it is for; the slot number still names the account for `cswap switch`
either way. Identity is measured, not compared, and it is the one respect
in which the panel does not simply give back more of everything as the
terminal widens: at the exact width where the panel switches into table
mode, the visible email can be SHORTER than it was one column narrower, in
the per-line layout the panel just left behind.

The dashboard's always-visible accounts monitor (the panel above the menu on
the main screen) lays its non-active accounts out through this same table,
so a window reads the same way in both places. Each row's label cell carries
the account's identity exactly as it always has: the alias form
`alias (email)` when an alias is set, else the bare email, then `[tag]`,
then a `(disabled)` marker in the warning color when the account is
disabled. Which windows count stays `5h` and `7d` here regardless of
`autoswitch.model` — the axis this monitor has always used — so a per-model
window is always an uncounted column: muted and dim short of its limit, but
carrying its full severity color, the same as a counted figure, from the
moment it runs out — an exhausted per-model window is the one figure on
that row a reader most needs to see, on this axis or any other. A sentinel
state or an account with no usable measurement carries its reason the same
way a candidate's does on the panel: the row's own email narrows first,
down to a bare ellipsis, then the reason itself narrows toward its own
floor, and only past that point does the shared label cell narrow in turn.
The table is laid out once across every non-active
account, so its columns still line up above and below the active account's
own full card wherever
that account falls in roster order — the active account is not moved to
the top, and its card can visually split the table into two blocks that
still share one column layout.

Narrowing inside a table follows the identical ladder wherever a table is
built, but the monitor's fallback is its own long-standing one-line-per-account
shape, not the panel's: only `5h` and `7d` appear, a reset countdown appears
only once that window has reached 100%, and a per-model window appears only
once it too has reached 100% (as `Fable (!)`). Because that fallback never
names a per-model window until it has run out, a heading on this table may
shorten all the way to two columns — the width of `5h`/`7d` and of a
percentage — rather than stopping at the panel's four-column syllable floor:
there is no fuller naming here for a shorter heading to fall short of.

Which shape renders is decided by the identical priced comparison the panel
makes, not by fitting alone: below the width at which a table can exist at
all, the monitor shows every account on its own mini line, the same shape
it has always used. At or above that width, existence is necessary but not
sufficient — the monitor prices the fully-shed table against what the mini
lines would state, and shows the table only where it states no fewer
utilization figures, reset countdowns, and characters of a sentinel or
unusable account's reason than the mini lines would. On this surface that
comparison is close to a formality rather than a real contest: the mini
line's own long-standing contract already states nothing the table's
protected columns do not also guarantee, so a terminal wide enough for the
table almost never finds the mini lines ahead on any count — unlike the
panel, where the comparison regularly decides things. Table mode does not
imply the full picture even so: the table can already have dropped an
uncounted column's countdown, or the column itself, and still be the one
shown, so a terminal only wide enough for a heavily-shed table still
renders in table mode with a countdown or a per-model column missing. Only
once the fully-shed table — its label narrowed to a bare ellipsis, every
droppable column gone, every heading at its shortest — no longer states at
least what the mini lines would, does the monitor fall back, in its
entirety, to this narrower shape rather than wrapping or clipping the
table. That narrower shape is itself held to the terminal's width: it clips
its own line, like everything else on the monitor, rather than running off
the screen. The one thing this comparison leaves out, here as on the
panel, is how much of an account's own alias or email is on the screen:
the table can show a shorter one at the width where it takes over than the
mini line showed one column narrower.

The dashboard also caps how many lines this monitor may use when the
terminal is too short for both it and the menu below, dropping trailing
accounts behind a muted "· N more accounts" note. This is a SECOND,
independent price, layered on top of the comparison above: that first
comparison decides table against per-row shape by what each states at the
FULL content width; the height cap, only when the monitor does not fit the
terminal's height at all, prices the same two shapes again under a fixed
LINE budget instead, counting accounts shown rather than figures,
countdowns, or reason characters, and can still choose the per-row shape
even where the first comparison favored the table. The table's column
header is bound to the first non-active account's row for that cap: a
budget too small for that row drops the header along with it, so the
monitor never shows a header naming columns with no row visible under it,
and never drops the header while a row it describes is still shown.

That header spends a line the monitor's per-row, one-line-per-account shape
does not, and at a tight budget a line is an account, so the cap prices the
SAME budget in both shapes and keeps whichever shows more of them. The
table wins unless the per-row shape fits strictly more accounts at that
budget, or fits exactly as many while also keeping the muted "· N more
accounts" note where the table's own attempt loses it — in either case the
monitor renders in the per-row shape instead, buying back the line the
header cost. A budget too tight for either shape to keep
the note at all renders as the table regardless (with its lone-header
rescue, above): the column header naming what is on screen is what is left
to show, in place of a count of what is not.

### Files

Reads and writes the same files the underlying commands do while the dashboard
is open.

### Exit status

`0` on a clean quit; `1` when a terminal is unavailable.

### Output

Full-screen terminal UI (no JSON). `--json` does not apply.

### Errors

| Message | Condition | Exit |
|---------|-----------|------|
| (terminal error, no dashboard opened) | stdin or stdout is not an interactive terminal (`cswap tui` from a pipe or redirect). | 1 |
| `no command given — try 'cswap help'` | A bare `cswap` (which would open the TUI) in a non-interactive context. | 2 |

### Example (illustrative — requires an interactive terminal)

```
$ cswap
# ... full-screen dashboard ...
```

### See also

`cswap watch`, `cswap list`.

---

## cswap watch

### Synopsis

```
cswap watch [--debug]
```

Legacy: `cswap --watch`.

### Description

Opens the same interactive dashboard as `cswap tui`, starting on the live watch
page.

### Files

As for `cswap tui`.

### Exit status

As for `cswap tui`: `0` on a clean quit; `1` when a terminal is unavailable.

### Output

As for `cswap tui`: a full-screen terminal UI (no JSON).

### Errors

As for `cswap tui`: a terminal error (exit 1) when stdin or stdout is not an
interactive terminal.

### Example (illustrative — requires an interactive terminal)

```
$ cswap watch
# ... dashboard on the watch page ...
```

### See also

`cswap tui`.

---

## cswap menubar

### Synopsis

```
cswap menubar
```

Legacy: `cswap --menubar`.

### Description

The macOS menu bar app. It is not available in this build. On macOS the command
reports that menu bar mode is not available; on every other platform it reports
that the menu bar is macOS-only. Either way it exits 1.

### Files

None. `cswap menubar` touches no files.

### Exit status

Always `1`.

### Output

- macOS: `Menu bar mode is not available in this build.` (stderr)
- Other platforms: `The menu bar is only available on macOS.` (stderr)

### Errors

| Message | Condition | Exit |
|---------|-----------|------|
| `Menu bar mode is not available in this build.` | Invoked on macOS. | 1 |
| `The menu bar is only available on macOS.` | Invoked on any non-macOS platform. | 1 |

### Example

```
$ cswap menubar
The menu bar is only available on macOS.
$ echo $?
1
```

### See also

`cswap tui`.

---

## cswap upgrade

### Synopsis

```
cswap upgrade
```

Legacy: `cswap --upgrade`. Alias: `cswap update`.

### Description

Self-upgrades to the latest release. It runs before the switcher is
constructed, so upgrading never touches config or credentials. When the running
binary lives in a Go-managed bin directory (`$GOBIN`, `$GOPATH/bin`, or
`$HOME/go/bin`), it re-runs `go install
git.dpemmons.com/dpemmons/cswap/cmd/cswap@latest`. Otherwise it prints manual
upgrade guidance. On Windows the running executable is locked, so the command
always prints the upgrade command rather than running it.

### Files

None of cswap's data files. On a `go install` upgrade, the Go toolchain
replaces the binary.

### Exit status

The exit status of the `go install` subprocess on a `go install` layout; `1`
when only guidance was printed (unknown layout, Windows, `go` missing from
PATH).

### Output

On an unknown layout:

```
Could not detect a `go install` layout (looked for $GOBIN, $GOPATH/bin, $HOME/go/bin).
  binary: <path>
To upgrade manually, run:
  go install git.dpemmons.com/dpemmons/cswap/cmd/cswap@latest
Or download a release from:
  https://git.dpemmons.com/dpemmons/cswap/releases
```

On Windows: `To upgrade claude-swap on Windows, run:` followed by the
`go install` command.

### Errors

`Detected a go install layout but \`go\` is not on PATH. Run the upgrade
manually from a shell where it is available.` (exit 1).

### Example

```
$ cswap upgrade
Could not detect a `go install` layout (looked for $GOBIN, $GOPATH/bin, $HOME/go/bin).
  binary: ~/go/bin/cswap
To upgrade manually, run:
  go install git.dpemmons.com/dpemmons/cswap/cmd/cswap@latest
Or download a release from:
  https://git.dpemmons.com/dpemmons/cswap/releases
$ echo $?
1
```

### See also

The passive update notice under NOTES.

---

## cswap purge

### Synopsis

```
cswap purge [--debug]
```

Legacy: `cswap --purge`.

### Description

Removes all claude-swap data — the backup directory and every stored account
credential file. It does not affect the current Claude Code login. Prompts for
confirmation (`[y/N]`) on an interactive terminal; any answer other than `y`
cancels. The passive update notice is suppressed for this command.

### Files

Removes the backup root and its contents (and the macOS Keychain entries under
service `claude-swap`).

### Exit status

`0` on success or a cancelled prompt; `1` on a handled error.

### Output

A warning block naming the backup directory, then the prompt. `Cancelled` when
declined.

### Errors

A filesystem or Keychain removal failure surfaces as `Error: <message>`
(`ClaudeSwitchError`), exit 1.

### Example

```
$ cswap purge
This will remove ALL claude-swap data from your system:
  - Backup directory: ~/.local/share/claude-swap
  - All stored account credential files

Note: This does NOT affect your current Claude Code login.

Are you sure you want to purge all data? [y/N] Cancelled
```

### See also

`cswap remove`.

---

## cswap help

### Synopsis

```
cswap help
cswap -h | --help
```

### Description

Prints the usage line, the command list, the visible options, and the flag
examples. `-h` / `--help` after any subcommand prints that subcommand's usage
line instead.

### Files

None. `cswap help` touches no files.

### Exit status

`0`.

### Output

The full help text (usage line, `Commands:` block, `options:` block, examples,
and the legacy-spelling note).

### Errors

None. `cswap help` cannot fail.

### Example

```
$ cswap help
usage: cswap <command> [args] [options]

Multi-Account Switcher for Claude Code

Commands:
  cswap help                       show this help
  cswap list                       list managed accounts
  ...
Aliases: ls=list  rm=remove  update=upgrade
  ...
```

### See also

`cswap --version`.

---

# Global reference

## ENVIRONMENT

cswap reads the following environment variables.

| Variable | Effect |
|----------|--------|
| `CLAUDE_CONFIG_DIR` | Overrides the Claude Code config home: the global config is `<dir>/.claude.json` and credentials are `<dir>/.credentials.json`, or on macOS the Keychain item `Claude Code-credentials-<hash>` (the first 8 hex digits of the SHA-256 of the value), which is where Claude Code keeps a custom config dir's login; a managed API key for the dir is under `Claude Code-<hash>`. `cswap env` and `cswap run` treat any set value as a preset and override it with the session profile they prepare. For every other command the effect depends on the value: a cswap session pin — a value inside `<backup_root>/sessions/`, as set by `cswap env` — is ignored, and the command operates on the default login and prints `This shell is pinned via cswap env; operating on the default login.` to stderr; a custom value outside `<backup_root>/sessions/` is honored. The default-profile mirror used by session sharing deliberately ignores this and reads the real `~/.claude` profile. |
| `XDG_DATA_HOME` | On Linux/WSL, selects the backup-root parent: `<XDG_DATA_HOME>/claude-swap`. Ignored when unset, empty, or non-absolute; a leading `~` is expanded. |
| `HOME` | The user's home directory; the base for `~/.claude.json`, `~/.claude/`, `~/.local/share`, `~/.claude-swap-backup`, and `~/go/bin`. |
| `WSL_DISTRO_NAME` | When non-empty, the platform is detected as WSL (which uses the Linux/WSL backup-root layout). |
| `CONTAINER`, `container` | When either is non-empty, the root-user guard is bypassed (running as root is permitted in a container). |
| `NO_COLOR` | When present (even empty), disables ANSI color. Highest color precedence. |
| `FORCE_COLOR` | When present, forces color on (unless `NO_COLOR` is also present). |
| `TERM` | `TERM=dumb` disables color on a TTY. |
| `GOBIN`, `GOPATH` | Consulted by `cswap upgrade` and the passive update notice to detect a `go install` layout. |
| `CSWAP_LOGIN_WARN_DAYS` | The login-expiry warn window in days, 0–90 (default 7): a login whose hard expiry is at most this far away is marked `login expires in …` by `cswap list`, `cswap status` and the TUI, and is listed by `cswap login` (see Login expiry under `cswap list`). `0` turns that marker off; an expired login is still marked. An unset, empty, non-integer or out-of-range value means 7. `cswap login --warn-days` takes precedence. There is no settings key. |

Color precedence: `NO_COLOR` present → off; else `FORCE_COLOR` present → on;
else non-TTY → off; else `TERM=dumb` → off; else on. The result is computed once
per process and cached.

**Authentication-override variables (scrubbed).** The following make `claude`
bypass account OAuth. `cswap run` and `cswap env` scrub them from the prepared
session environment (and `cswap env` emits an unset line for each one currently
set, so the calling shell drops it too), and `cswap login` scrubs them from the
environment of the `claude auth login` it runs:

- `ANTHROPIC_API_KEY`
- `ANTHROPIC_AUTH_TOKEN`
- `CLAUDE_CODE_OAUTH_TOKEN`
- `CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR`
- `CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR`

They are not scrubbed on the same-account fast path or when `cswap run` falls
through to launching the default login.

## FILES

The **backup root** is platform-dependent:

| Platform | Backup root | Credential store |
|----------|-------------|------------------|
| Linux / WSL | `${XDG_DATA_HOME:-~/.local/share}/claude-swap/` | file-based, under the backup root |
| macOS | `~/.claude-swap-backup/` | login Keychain, service `claude-swap` |
| Windows | `~/.claude-swap-backup/` | file-based, under the backup root |

A legacy `~/.claude-swap-backup/` on Linux/WSL is migrated to the XDG location
on first use.

Inside the backup root:

| Path | Contents |
|------|----------|
| `sequence.json` | The account registry: `activeAccountNumber`, `lastUpdated`, the `sequence` array of slot numbers, and an `accounts` map keyed by slot (`email`, `uuid`, `organizationUuid`, `organizationName`, `added`, and optional `alias`, `kind: "api_key"`, `disabled: true`, and `setAside`, the verdict `cswap doctor --fix` writes; see `cswap list`). |
| `settings.json` | Settings (see SETTINGS). |
| `mappings.json` | Directory→account mappings (`schemaVersion`, `mappings` keyed by absolute path). |
| `autoswitch_state.json` | `cswap auto` cooldown / quarantine state, guarded by `.autoswitch_state.lock`. |
| `configs/` | Per-account config snapshots, `.claude-config-<n>-<email>.json`. |
| `credentials/` | Per-account credential files, `.creds-<n>-<email>.enc` (file backend). macOS stores these in the Keychain instead. |
| `sessions/` | Per-account session-mode profiles, `<n>-<email>` (the `@` in the email replaced by `_`), created by `cswap run` / `cswap env`. |
| `login-tmp/` | `cswap login`'s throwaway sign-in profiles, `r-<digits>/` (with `owner.lock`, `cfg/` and `work/`), and their creation lock `.lock`. Each profile is deleted when its round ends; one left by a crashed run is deleted by the next interactive `cswap login`. Mode 0700. |
| `cache/usage.json` | Cached usage measurements. |
| `cache/update_check.json` | Last passive update-check result (`{"timestamp": <epoch-seconds>, "data": <latest-version>}`). |
| `claude-swap.log` | Rotating log file, 1 MB per file, 3 backups (`claude-swap.log.1`, `.2`, `.3`). |

Claude Code's own files that cswap reads and writes:

| Path | Role |
|------|------|
| `~/.claude.json` (or `<CLAUDE_CONFIG_DIR>/.claude.json`, or the legacy `<config_home>/.config.json` when present) | The global config; the active `oauthAccount` lives here. |
| `~/.claude/.credentials.json` (file backend) | The active OAuth credentials. |

## SETTINGS

`settings.json` holds one section, `autoswitch`, plus a `schemaVersion` (1).
Every key, with its type, range, default, and meaning:

| Key | Type | Range | Default | Meaning |
|-----|------|-------|---------|---------|
| `autoswitch.threshold` | float (percent) | 50–99.9 | 90 | Switch when the binding 5h/7d window reaches this percent. |
| `autoswitch.intervalSeconds` | float (seconds) | 15–3600 | 60 | Poll interval for the `cswap auto` loop. |
| `autoswitch.cooldownSeconds` | float (seconds) | 0–86400 | 300 | Minimum seconds between proactive switches. |
| `autoswitch.hysteresisPct` | float (percent) | 0–50 | 10 | A switch target must beat the active account by at least this many percent. |
| `autoswitch.strategy` | choice | `best`, `soonest-reset` | `best` | How auto-switch orders qualifying targets: `best` (most headroom) or `soonest-reset` (earliest weekly renewal). See below. |
| `autoswitch.includeApiKeyAccounts` | bool | — | false | Allow rotating onto managed API-key accounts (billed per token). |
| `autoswitch.unhealthyTicks` | int | 1–100 | 3 | Consecutive failed polls before an account is treated as unhealthy. |
| `autoswitch.burnPercentile` | float (percent) | 50–100 | 90 | While usage reads are rate-limited, project with this percentile of the burn rates measured on this machine. See `cswap auto`. |
| `autoswitch.burnHistoryHours` | float (hours) | 1–24 | 4 | Hours of measured burn rates that percentile is taken over. |
| `autoswitch.model` | string | — | (none) | Also switch on these models' weekly limits (for example `Fable`, `Fable,Opus`, or `all`). |

Reads are forgiving: a missing file, a bad type, or an out-of-range value
degrades to the (clamped) default without error. Writes via `cswap config set`
are strict: an out-of-range or mistyped value is rejected with a `ConfigError`.
A whole-number float is stored and shown without a fractional part
(`80.0` → `80`).

**`autoswitch.strategy` ordering.** The strategy governs only the order in
which already-qualifying candidates are offered to `cswap auto`; it changes
none of the qualification gates. Known and positive headroom, the cooldown,
quarantine exclusion, and the API-key last resort apply identically under
both values and for every trigger (`proactive`, `at-limit`, `failover`). The
threshold-landing and hysteresis checks apply only under the `proactive`
trigger — an `at-limit` or `failover` tick must leave the active account
regardless, so refusing every imperfect target would strand it — and a
qualifying candidate reached by either of those two triggers may therefore
sit at or above the threshold.

- `best` orders candidates by headroom, most remaining first; accounts tied
  on headroom keep sequence order. This is the setting's default.
- `soonest-reset` orders candidates by *renewal time*, in two tiers. The
  first tier holds every candidate below the threshold — headroom such that
  `100` minus headroom is under `autoswitch.threshold` — and ranks by the
  latest parseable `resets_at` among the account's weekly-scope windows: the
  7-day window plus every per-model scoped window matched by
  `autoswitch.model`. The 5h window is never part of the renewal, since it
  is not weekly. A window whose `resets_at` is absent or unparseable is
  skipped; an account with no parseable weekly `resets_at` at all has an
  *unknown* renewal. Within this tier, a known renewal sorts before an
  unknown one; among known renewals the earliest sorts first; ties — an
  equal renewal, or two unknown renewals — fall back to headroom descending,
  then to sequence order. The second tier holds every candidate at or above
  the threshold and ranks by headroom descending, as a last resort. This
  tier is reachable only under the `at-limit` and `failover` triggers: under
  `proactive`, the threshold-landing gate above already excludes such a
  candidate from qualifying at all, so the second tier is always empty and
  `soonest-reset` orders proactive candidates exactly as the first tier
  describes. Every first-tier candidate sorts before every second-tier
  candidate — a candidate at or above the threshold is never preferred over
  one below it merely for an earlier renewal.

```
$ cswap config set autoswitch.strategy soonest-reset
autoswitch.strategy = soonest-reset
```

**`autoswitch.model` name matching.** A model name is matched against the
scoped weekly window's display name, compared case-insensitively and exactly.
The value stored and matched is the bare display name (for example `Fable`), not
a decorated form; a name that matches no window is silently inert (no window is
counted and no error is raised). The `--strategy` command-line flag and the
usage-aware `switch`/`auto` strategies accept `best` and `next-available` — a
separate vocabulary from the persisted `autoswitch.strategy` setting, which
accepts `best` and `soonest-reset`.

This matching decision is visible, not just enforced: `cswap tui`'s
auto-switch screen (above) lists every per-model weekly window an account
reports in its "Next best" candidates panel whether or not `autoswitch.model`
names it, but only a window this setting matches counts toward that row's
binding percentage and rank. An unmatched window renders muted for
visibility alone while it still has room left, so a user can watch a
model's weekly window climb before deciding to fold it into the switching
decision; once it runs out it carries its usual severity color regardless
of the match, the same as any other exhausted window (above).
The auto-switch screen's `m` key sets this key to `all` or removes it (see
`cswap tui` above).

## EXIT STATUS

| Code | Meaning |
|------|---------|
| `0` | Success. For `switch`, includes a no-op "already active". |
| `1` | A handled domain error (a `ClaudeSwitchError`: config, switch, session, credential, lock, transfer, or migration). Also printed for guidance-only `upgrade`. |
| `2` | A usage error: an unknown flag, a bad value, a missing required argument, or an illegal flag combination (the argument-parser surface). |
| `3` | `cswap auto --once` only: blocked — a switch was wanted but no viable target exists / all accounts exhausted. |
| `4` | Findings remain: for `cswap doctor`, actionable findings; for `cswap login --check`, at least one account needs a login. No other command exits 4. |
| `130` | Interrupted by SIGINT (Ctrl-C). |

For `cswap auto --once` the status is the tick outcome: `0` switched, `1` error,
`2` no action, `3` blocked. `cswap login` exits `129` or `143` when a SIGHUP or
SIGTERM ends a sign-in round (see SIGNALS). `cswap run` on success is replaced by the launched
`claude` and exits with its status. `cswap menubar` always exits `1` in this
build.

## JSON OUTPUT CONTRACT

`--json` is accepted by `list`, `status`, `switch` (and `switch <id>`),
`config list`, `config get`, `doctor`, and `login --check`; `cswap auto --json`
emits JSONL. Every JSON
payload carries `"schemaVersion": 1`.

- **One document per command.** `list`, `status`, `switch`, `config`,
  `doctor`, and `login --check` write exactly one indented (2-space) JSON
  document to stdout. The `doctor` document is specified under `cswap doctor`;
  it carries credential fingerprints, never a token. The `login --check`
  document is specified under `cswap login`.
- **JSONL for `auto`.** `cswap auto --json` writes one compact JSON object per
  event, one per line.
- **Additive rule.** Under schemaVersion 1 the schema only grows: optional keys
  (`alias`, `disabled`, `atLimit`, `limitingWindows`, `usageFetchedAt`,
  `usageAgeSeconds`, `setAside`, `loginExpiresAt`, `usageRateLimited`,
  `estimatedRenewalAt`, and the window sub-keys
  `resetsAt`, `countdown`, `clock`)
  are present only when they apply and omitted otherwise; no existing key
  changes type or meaning. Consumers must ignore unknown keys and, for `auto`,
  unknown `event` kinds.
- **Error envelope.** A handled error under `--json` is emitted as:
  ```
  {
    "schemaVersion": 1,
    "error": { "type": "<ErrorClass>", "message": "<text>" }
  }
  ```
  On the main commands the envelope is indented on stdout; for `cswap auto` it
  is compact on stdout. `<ErrorClass>` is one of `ConfigError`, `SwitchError`,
  `SessionError`, `ValidationError`, `AccountNotFoundError`, `CredentialError`,
  `CredentialReadError`, `CredentialWriteError`, `LockError`,
  `ClaudeCodeLockTimeout`, `TransferError`, `MigrationError`, or
  `MigrationIncomplete`.
- **`auto` event kinds** and their fields are enumerated under `cswap auto`
  above (`poll`, `switch`, `no-switch`, `account-quarantined`,
  `account-unquarantined`, `all-exhausted`, `sleep`, `error`,
  `config-warning`). Every event also carries `event` and `ts` (RFC3339 UTC,
  `Z` suffix).

## SIGNALS

| Signal | Effect |
|--------|--------|
| `SIGINT` (Ctrl-C) | Prints a dimmed cancellation note (to stderr under `--json`, otherwise stdout) and exits `130`. During `cswap auto` the note reads `Auto-switch stopped`; elsewhere `Operation cancelled`. While `cswap login` runs `claude auth login`, cswap catches and drops each SIGINT, leaving it to `claude`, which receives it from the same terminal; cswap keeps running so that it can delete the sign-in profile. |
| `SIGTERM` | During the `cswap auto` loop, stops the loop cleanly and exits `0` (the systemd-stop path). While a `cswap login` sign-in profile exists, sends SIGTERM to `claude`, kills it after 3 seconds if it is still running, deletes the profile and exits `143`. Other commands take the default action. |
| `SIGHUP` | While a `cswap login` sign-in profile exists, the same as SIGTERM, exiting `129`. Otherwise the default action. |

## COMPATIBILITY

- The on-disk formats are shared with claude-swap (Python): `sequence.json`,
  `settings.json`, `mappings.json`, the per-account `configs/` and
  `credentials/` files, `cache/usage.json`, and the log format are read and
  written identically. A backup directory created by either implementation
  works in place with the other.
- The `.cswap` export file format is identical; either implementation reads the
  other's export files byte-for-byte. Exports are always written with
  `"encrypted": false`, and an export marked `"encrypted": true` is rejected on
  import by both.
- The command grammar, `--json` schemas, exit codes, and the Claude Code
  credential-lock protocol are preserved. The legacy `--flag` spellings work
  alongside the memorable verbs.
- This implementation defines these behaviors differently from claude-swap
  (Python):
  - It ships as a single static binary; there is no Python runtime.
  - The macOS menu bar app is not included (`cswap menubar` exits 1).
  - `cswap upgrade` and the passive update notice use this repository's releases
    and `go install`, not PyPI/uv/pipx. Pre-release builds do receive update
    notices.
  - `cswap env` is provided; it has no claude-swap (Python) counterpart.
  - `cswap doctor` is provided; it has no claude-swap (Python) counterpart. The
    `setAside` record key it writes, and the `set_aside` and `shared_token`
    `usageStatus` values, are Go-only. claude-swap (Python) does not know the
    key, so it does not refuse a set-aside account.
  - `cswap add` asks the profile endpoint who owns the live token and refuses a
    token the server says belongs to another account than the login's label.
    It also refuses to put back into a set-aside account, or onto one by
    `--slot`, the credential its verdict was reached on (see `cswap add`).
    And it refuses to refresh an API-key account with an OAuth login;
    claude-swap (Python) overwrites the key and keeps `kind: api_key`.
  - A switch keeps a personal account's login it cannot attribute to the
    outgoing account out of the outgoing slot (see `cswap switch`); claude-swap
    (Python) backs it up into that slot.
  - `cswap login` is provided; it has no claude-swap (Python) counterpart. The
    `loginExpiresAt` key of `list --json` and `status --json`, the login-expiry
    markers, and the `relogin_required` status of an inactive account whose
    login has expired are Go-only. claude-swap (Python) does not read the
    login's expiry.
  - `cswap list` / `cswap status` (human and `--json`) and the TUI surface an
    at-limit marker that folds in the per-model weekly windows configured by
    `autoswitch.model`. The additive `--json` fields `atLimit` and
    `limitingWindows` are present only when an account is at limit.
  - A usage fetch refused with `http-429` reads rate-limited, not `usage
    unavailable (http-429)`, in `cswap list`, `cswap status` and the TUI; the
    active account's row carries the auto-switch engine's estimate. The
    additive `--json` key `usageRateLimited` is Go-only. The TUI's refresh
    keys wait out the usage endpoint's Retry-After instead of fetching inside
    it. cswap records that wait in a `retryAfterUntil` key of
    `cache/usage.json` rows, which claude-swap (Python) ignores and does not
    clear.
  - `cswap list` shows an estimated monthly renewal date (`renews ~Dec 14
    (estimated from subscription date)`). The line and the additive
    `list --json` key `estimatedRenewalAt` are Go-only. claude-swap (Python)
    does not read `subscriptionCreatedAt`.

## NOTES

- **macOS Keychain propagation (~30 s).** On macOS, a running Claude Code
  process reads credentials through a Keychain cache and may take up to about 30
  seconds to observe a just-switched account. `cswap switch` on macOS prints
  `Restart Claude Code to apply immediately — otherwise the session can take up
  to ~30 seconds to pick up the new account.` Restarting Claude Code applies the
  change at once. `cswap auto` switches proactively (while the old account is
  still valid) so this latency is harmless.
- **A switch never requires a restart to be correct.** On the file-credential
  platforms (Linux, WSL, Windows) the new account is active on the next message;
  `cswap switch` prints `New account is active on your next message — no restart
  needed.` The restart advice on macOS is only about applying the change sooner
  than the Keychain cache would.
- **Same account in two places can drift.** An account held as both the default
  login and a session-mode profile can make one copy's token go stale if the
  server rotates it, because each profile refreshes independently. `cswap run`
  and `cswap env` do not create a second copy for an account that is already the
  active default login — `run` launches the default login directly and `env`
  exports nothing — so this arises only when the two roles are established
  separately, for example pinning an account with `cswap env` and later making it
  the default login with `cswap switch`. If a session later fails to
  authenticate, exit it and re-run `cswap run <n>`. `cswap list` flags two slots
  that report identical usage and reset times as possibly the same account.
- **At-limit is independent of `usageStatus`.** `atLimit` reflects a relevant
  rate-limit window (including a per-model weekly window from `autoswitch.model`)
  being at or over its limit. An account can be `usageStatus: "ok"` and still
  `atLimit: true` when a scoped weekly window is exhausted even though the
  account-wide 7d window has room; conversely `atLimit` is absent whenever no
  window is at its limit. Treat the two fields as orthogonal.
- **macOS Keychain unavailable.** When the login Keychain is locked or busy,
  cswap does not misreport the active account as having no credentials. A read of
  the active account's OAuth credential is retried briefly and, on continued
  failure, surfaces as `usageStatus: "keychain_unavailable"` (human line
  `keychain unavailable — locked or in use; try again`) rather than
  `no_credentials`. Backup-store credential reads and writes fall back to
  file-based storage for the rest of the process run, so a flaky Keychain never
  blocks a switch.
- **Auto-switch quarantine.** During a real (non-`--dry-run`) `cswap auto` tick,
  a slot whose token cannot be freshened is quarantined: excluded from the
  auto-switch candidate pool until recovered. A quarantine is raised for
  `invalid_grant` (the stored refresh-token lineage is dead) or
  `identity-conflict` (the stored credential now authenticates as a different
  account or organization); the `account-quarantined` event carries the slot
  `number`, `email`, and this `reason`, and its human line is `Account-<n>
  (<email>) quarantined: <reason>. Run 'cswap login <n>' to recover.` The state
  persists in `autoswitch_state.json`.
  Quarantine affects only `cswap auto`; a direct `cswap switch <n>` still
  activates a quarantined account. A quarantine is released automatically at the
  next real tick once the slot's recorded email changes (`account-replaced`) or
  its stored credential fingerprint changes (`credentials-replaced`) — which is
  exactly what `cswap login <n>` produces, as does re-running `cswap add --slot
  <n>` (or `cswap add-token ... --slot <n>`) after logging the account back in;
  an `account-unquarantined` event is then emitted.
- **Passive update notice.** After most commands, a muted one-line update notice
  may be printed to stderr when a newer release is known. It is suppressed in
  `--json` mode and after `purge` and `upgrade`, and it never affects the exit
  status.

## See also

Project overview: `README.md`. Architecture and design decisions:
`docs/DESIGN.md`.
