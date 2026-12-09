// Tests for the renewal hint on the needs-login sentinel notes in cswap list
// and cswap status (DESIGN A32): an inactive slot's note names `cswap login N`
// with its own slot number, the active account's names Claude Code's /login
// then cswap add, an API-key slot names neither, and no note here says "in
// another terminal" (that is the TUI's wording).
package reporting

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/jsonout"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
	"git.dpemmons.com/dpemmons/cswap/internal/usage"
)

// TestSentinelNoteFor_NamesTheRenewal pins every hinted wording, row by row.
func TestSentinelNoteFor_NamesTheRenewal(t *testing.T) {
	inactive := noteSlot{num: "18", kind: "oauth"}
	active := noteSlot{num: "1", active: true, kind: "oauth"}
	cases := []struct {
		name, sentinel string
		slot           noteSlot
		want           string
	}{
		{"relogin inactive", jsonout.UsageReloginRequired, inactive,
			"re-login needed — login expired or refresh token dead; run: cswap login 18"},
		{"no creds inactive", jsonout.UsageNoCredentials, inactive,
			"no credentials — run: cswap login 18"},
		{"set aside inactive", jsonout.UsageSetAside, inactive,
			"set aside — holds another account's token; not fetched or switched to; run: cswap login 18"},
		{"shared token inactive", jsonout.UsageSharedToken, inactive,
			"shared token — another login holds this token; not fetched or refreshed; run: cswap login 18"},
		{"relogin active", jsonout.UsageReloginRequired, active,
			"re-login needed — login expired or refresh token dead; renew with /login in Claude Code, then cswap add"},
		{"no creds active", jsonout.UsageNoCredentials, active,
			"no credentials — renew with /login in Claude Code, then cswap add"},
		// Inactive-only sentinels never sit on the active row; if one did, it would
		// name no command rather than one cswap login refuses.
		{"set aside active", jsonout.UsageSetAside, active, sentinelNotes[jsonout.UsageSetAside]},
		// cswap login refuses an API-key account.
		{"no creds api key", jsonout.UsageNoCredentials, noteSlot{num: "4", kind: "api_key"}, "no credentials"},
		// Not a login fault: unchanged.
		{"token expired", jsonout.UsageTokenExpired, inactive, sentinelNotes[jsonout.UsageTokenExpired]},
		// No row known: the account-agnostic note.
		{"relogin no row", jsonout.UsageReloginRequired, noteSlot{}, sentinelNotes[jsonout.UsageReloginRequired]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := usageEntryLines(usage.WithSentinel(usage.UsageEntry{}, tc.sentinel), tc.slot)
			if len(got) != 1 || got[0] != tc.want {
				t.Errorf("note = %q, want %q", got, tc.want)
			}
			if strings.Contains(got[0], "another terminal") {
				t.Errorf("cswap list/status note %q says \"another terminal\"; only the TUI does", got[0])
			}
		})
	}
}

// TestHintedSentinelParts_MatchTheBaseNotes: the parts the hints are built from
// are the base notes' own words, so a hinted note never rewords the state it
// extends.
func TestHintedSentinelParts_MatchTheBaseNotes(t *testing.T) {
	for _, s := range []string{jsonout.UsageSetAside, jsonout.UsageSharedToken} {
		head, cause, ok := SentinelParts(s)
		if !ok || hintedNote(head, cause, "") != sentinelNotes[s] {
			t.Errorf("%s: parts %q / %q do not rebuild its note %q", s, head, cause, sentinelNotes[s])
		}
	}
	head, cause, _ := SentinelParts(jsonout.UsageReloginRequired)
	if want := hintedNote(head, cause, "run: cswap login"); want != sentinelNotes[jsonout.UsageReloginRequired] {
		t.Errorf("re-login parts rebuild %q, want the base note %q", want, sentinelNotes[jsonout.UsageReloginRequired])
	}
}

// hintStore is an active alice whose live login holds no token (no_credentials
// on the active row) and an inactive bob whose login expired three days ago
// (re-login needed).
func hintStore(t *testing.T) (*bytes.Buffer, func() string) {
	t.Helper()
	now := mustNow(t)
	s := seedLoginExpiryStore(t, "{}", oauthCreds("at1b", "rt1b", 0),
		loginCreds("at2", "rt2", now.Add(-3*24*time.Hour)))
	infos := BuildAccountsInfo(s)
	var list bytes.Buffer
	renderAccounts(&list, s, infos, CollectUsageEntries(s, infos, map[string]bool{}), false)
	status := func() string {
		var buf bytes.Buffer
		renderStatus(&buf, s)
		return buf.String()
	}
	return &list, status
}

// TestRenderAccounts_ReloginHintNamesSlot: cswap list names the inactive
// slot's own number, and not "another terminal".
func TestRenderAccounts_ReloginHintNamesSlot(t *testing.T) {
	list, _ := hintStore(t)
	out := list.String()
	if want := "re-login needed — login expired or refresh token dead; run: cswap login 2\n"; !strings.Contains(out, want) {
		t.Errorf("list lacks %q:\n%s", want, out)
	}
	if strings.Contains(out, "another terminal") {
		t.Errorf("list says \"another terminal\":\n%s", out)
	}
}

// TestRenderAccounts_ActiveRowGetsClaudeCodeRenewal: the active row's note
// never suggests cswap login.
func TestRenderAccounts_ActiveRowGetsClaudeCodeRenewal(t *testing.T) {
	list, _ := hintStore(t)
	out := list.String()
	if want := "no credentials — renew with /login in Claude Code, then cswap add\n"; !strings.Contains(out, want) {
		t.Errorf("list lacks the active row's renewal %q:\n%s", want, out)
	}
	if strings.Contains(out, "cswap login 1") {
		t.Errorf("list suggests cswap login for the active account:\n%s", out)
	}
}

// TestRenderStatus_ActiveSentinelGetsClaudeCodeRenewal: cswap status shows the
// active account, so its needs-login note is Claude Code's /login, never
// cswap login.
func TestRenderStatus_ActiveSentinelGetsClaudeCodeRenewal(t *testing.T) {
	_, status := hintStore(t)
	out := status()
	if want := "  no credentials — renew with /login in Claude Code, then cswap add\n"; !strings.Contains(out, want) {
		t.Errorf("status lacks %q:\n%s", want, out)
	}
	if strings.Contains(out, "cswap login") || strings.Contains(out, "another terminal") {
		t.Errorf("status suggests cswap login or another terminal:\n%s", out)
	}
}

// TestWindowsSlotGetsClaudeCodeRenewal pins the Windows rule (DESIGN A32):
// login.Run refuses every cswap login there, so an inactive slot is pointed at
// Claude Code's /login (re-login, no credentials) or at nothing (set aside,
// shared token), never at cswap login.
func TestWindowsSlotGetsClaudeCodeRenewal(t *testing.T) {
	saved := renewalPlatform
	renewalPlatform = func() platform.Platform { return platform.Windows }
	t.Cleanup(func() { renewalPlatform = saved })
	cases := map[string]Renewal{
		jsonout.UsageReloginRequired: RenewalClaudeCode,
		jsonout.UsageNoCredentials:   RenewalClaudeCode,
		jsonout.UsageSetAside:        RenewalNone,
		jsonout.UsageSharedToken:     RenewalNone,
	}
	for sentinel, want := range cases {
		if got := SentinelRenewal(sentinel, false, "oauth"); got != want {
			t.Errorf("SentinelRenewal(%q, inactive) on Windows = %v, want %v", sentinel, got, want)
		}
	}
}
