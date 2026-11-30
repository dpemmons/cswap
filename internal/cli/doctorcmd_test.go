// Tests for the `cswap doctor` pre-dispatched subcommand (DESIGN A29): the
// pre-dispatch registration and flag grammar, the help line, and --json's
// output discipline — one document on stdout and nothing on stderr, for the
// report and for a handled error alike.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/core"
	"git.dpemmons.com/dpemmons/cswap/internal/keychain"
	"git.dpemmons.com/dpemmons/cswap/internal/oauth"
	"git.dpemmons.com/dpemmons/cswap/internal/paths"
	"git.dpemmons.com/dpemmons/cswap/internal/store"
	"git.dpemmons.com/dpemmons/cswap/internal/testutil"
)

// TestDoctorPreDispatchRegistered: `doctor` is pre-dispatched with its own
// grammar — --help prints the doctor usage (not the main help), every flag of
// the full command parses, an unknown flag and --prune-keychain without both
// --fix and --keychain are usage errors (exit 2) — and the main --help lists
// it.
func TestDoctorPreDispatchRegistered(t *testing.T) {
	code, out, errStr := runSub(t, "doctor", "--help")
	if code != 0 {
		t.Fatalf("doctor --help exit = %d, want 0 (stderr=%q)", code, errStr)
	}
	for _, want := range []string{"doctor [-h] [--json]", "--fix", "--keychain", "--refresh", "--prune-keychain"} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor --help missing %q\n%s", want, out)
		}
	}
	if code, _, errStr := runSub(t, "doctor", "--bogus"); code != 2 || !strings.Contains(errStr, "unrecognized arguments: --bogus") {
		t.Errorf("doctor --bogus = exit %d stderr %q, want 2 and the unrecognized-argument error", code, errStr)
	}
	for _, argv := range [][]string{
		{"doctor", "--prune-keychain"},
		{"doctor", "--fix", "--prune-keychain"},
		{"doctor", "--keychain", "--prune-keychain"},
	} {
		if code, _, errStr := runSub(t, argv...); code != 2 || !strings.Contains(errStr, "--prune-keychain: requires --fix and --keychain") {
			t.Errorf("%v = exit %d stderr %q, want 2: --prune-keychain needs --fix and --keychain", argv, code, errStr)
		}
	}
	var help bytes.Buffer
	renderMainHelp("cswap", &help)
	if !strings.Contains(help.String(), "cswap doctor [--json]") {
		t.Errorf("main help missing the doctor command line:\n%s", help.String())
	}
}

// TestDoctorHelpScopesTheRefreshClaims pins two promises of the --refresh
// paragraph to what refreshExpired does: a Keychain login counts as another
// holder only with --keychain (and only one it could read), and only an
// account's rejected refresh token is never retried — a Keychain login's has
// no record and is tried again on a later run.
func TestDoctorHelpScopesTheRefreshClaims(t *testing.T) {
	_, out, _ := runSub(t, "doctor", "--help")
	text := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"nor, with --keychain, a Keychain login it could read",
		"An account's refresh token the server rejects is recorded dead and never retried; a Keychain login's is reported, and tried again on a later run.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("doctor --help missing %q\n%s", want, out)
		}
	}
	if strings.Contains(text, "that nothing else holds") {
		t.Errorf("doctor --help still says --refresh needs a token \"nothing else holds\", unscoped\n%s", out)
	}
}

// doctorSwitcher builds a switcher over a fresh $HOME with the fake Keychain and
// oc, seeds the 2026-11-29 shape (the live login labelled a@x.com holding
// b@x.com's fresh token, slot 1 a@x.com and slot 2 b@x.com sharing it), and
// makes newSwitcher return it.
func doctorSwitcher(t *testing.T, oc oauth.Client) *core.Switcher {
	t.Helper()
	cleanHome(t)
	s, err := store.New(store.Options{
		Clock: testutil.FixedClock(t, "2026-11-29T12:00:00Z"), OAuth: oc,
		Keychain: keychain.NewFake(), Stderr: &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	if err := s.SetupDirectories(); err != nil {
		t.Fatal(err)
	}
	roster := `{"activeAccountNumber": 1, "lastUpdated": "", "sequence": [1, 2], "accounts": {` +
		`"1": {"email": "a@x.com", "organizationUuid": "org-a", "uuid": "u-a"},` +
		`"2": {"email": "b@x.com", "organizationUuid": "org-b", "uuid": "u-b"}}}`
	if err := os.WriteFile(s.SequenceFile, []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	exp := time.Date(2026, 11, 29, 13, 0, 0, 0, time.UTC).UnixMilli()
	creds, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken": "SECRET-AT-B", "refreshToken": "SECRET-RT-B", "expiresAt": exp,
	}})
	cfg := `{"oauthAccount": {"emailAddress": "a@x.com", "organizationUuid": "org-a"}}`
	if err := os.WriteFile(paths.GetGlobalConfigPath(), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.GetCredentialsPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.GetCredentialsPath(), creds, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, slot := range [][2]string{{"1", "a@x.com"}, {"2", "b@x.com"}} {
		if err := s.Creds.WriteBackup(slot[0], slot[1], string(creds)); err != nil {
			t.Fatal(err)
		}
	}
	sw := &core.Switcher{Store: s}
	prev := newSwitcher
	newSwitcher = func(store.Options) (*core.Switcher, error) { return sw, nil }
	t.Cleanup(func() { newSwitcher = prev })
	return sw
}

// TestDoctorJSONModeKeepsStderrEmpty pins --json's output discipline: the
// report (findings present, exit 4) and a handled error (an unreadable live
// credentials file, exit 1) each write exactly one JSON document to stdout and
// nothing at all to stderr, with every not-available flag passed and the
// profile endpoint answering 401.
func TestDoctorJSONModeKeepsStderrEmpty(t *testing.T) {
	argv := []string{"doctor", "--json", "--fix", "--keychain", "--refresh", "--prune-keychain"}
	unauthorized := &oauth.FakeClient{ProfileDetailedFn: func(context.Context, string) oauth.ProfileResult {
		return oauth.ProfileResult{Status: oauth.ProfileUnauthorized, Detail: "http-401"}
	}}

	t.Run("report", func(t *testing.T) {
		doctorSwitcher(t, unauthorized)
		code, out, errStr := runSub(t, argv...)
		if errStr != "" {
			t.Errorf("stderr = %q, want empty in --json mode", errStr)
		}
		if code != 4 {
			t.Errorf("exit = %d, want 4 (the shared token remains)", code)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("stdout is not one JSON document: %v\n%s", err, out)
		}
		if doc["schemaVersion"] != float64(1) {
			t.Errorf("schemaVersion = %v, want 1", doc["schemaVersion"])
		}
		if r, isArr := doc["repairs"].([]any); !isArr || len(r) != 0 {
			t.Errorf("repairs = %#v, want an empty array", doc["repairs"])
		}
		if strings.Contains(out, "SECRET-") {
			t.Errorf("stdout carries a token:\n%s", out)
		}
	})

	t.Run("handled error", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can read 0000-mode files")
		}
		doctorSwitcher(t, unauthorized)
		if err := os.Chmod(paths.GetCredentialsPath(), 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(paths.GetCredentialsPath(), 0o600) })
		code, out, errStr := runSub(t, argv...)
		if errStr != "" {
			t.Errorf("stderr = %q, want empty in --json mode", errStr)
		}
		if code != 1 {
			t.Errorf("exit = %d, want 1", code)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("stdout is not one JSON document: %v\n%s", err, out)
		}
		if _, isErr := doc["error"].(map[string]any); !isErr {
			t.Errorf("stdout = %s, want the error envelope", out)
		}
	})
}
