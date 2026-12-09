// childenv_test.go — pins for session.ChildEnv, the env construction
// `cswap login` hands its `claude auth login` child (DESIGN A30).
package session

import (
	"slices"
	"testing"
)

// TestChildEnvScrubsAllFiveOverrides: DESIGN A30. Every one of the five
// auth-override variables is removed — listed literally here, independent of
// AuthOverrideEnvVars, so dropping one from that list (or ChildEnv skipping the
// scrub) reddens this test. Unrelated variables survive in order.
func TestChildEnvScrubsAllFiveOverrides(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"ANTHROPIC_API_KEY=k",
		"ANTHROPIC_AUTH_TOKEN=t",
		"HOME=/home/u",
		"CLAUDE_CODE_OAUTH_TOKEN=o",
		"CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR=3",
		"CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR=4",
		"ANTHROPIC_API_KEY=duplicate",
	}
	got := ChildEnv(in, "/backup/login-tmp/r-1/cfg")
	for _, k := range []string{
		"ANTHROPIC_API_KEY",
		"ANTHROPIC_AUTH_TOKEN",
		"CLAUDE_CODE_OAUTH_TOKEN",
		"CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR",
		"CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR",
	} {
		for _, e := range got {
			if envKey(e) == k {
				t.Errorf("%s survived ChildEnv: %q", k, e)
			}
		}
	}
	want := []string{"PATH=/usr/bin", "HOME=/home/u", "CLAUDE_CONFIG_DIR=/backup/login-tmp/r-1/cfg"}
	if !slices.Equal(got, want) {
		t.Errorf("ChildEnv = %q, want %q", got, want)
	}
}

// TestChildEnvSetsConfigDirOnceVerbatim: an inherited CLAUDE_CONFIG_DIR (a
// custom profile, or a session pin) is replaced, never duplicated, and the new
// value is the caller's string byte-for-byte — not cleaned or resolved, since
// the Keychain service name is hashed from the exact string (DESIGN A30).
func TestChildEnvSetsConfigDirOnceVerbatim(t *testing.T) {
	const cfg = "/var/x/../login-tmp/r-2/cfg/"
	got := ChildEnv([]string{"CLAUDE_CONFIG_DIR=/old/profile", "FOO=bar"}, cfg)
	n := 0
	for _, e := range got {
		if envKey(e) == "CLAUDE_CONFIG_DIR" {
			n++
			if e != "CLAUDE_CONFIG_DIR="+cfg {
				t.Errorf("CLAUDE_CONFIG_DIR entry = %q, want the verbatim %q", e, cfg)
			}
		}
	}
	if n != 1 {
		t.Errorf("CLAUDE_CONFIG_DIR appears %d times in %q, want once", n, got)
	}
	if envValue(got, "FOO") != "bar" {
		t.Errorf("FOO dropped: %q", got)
	}
}

// TestChildEnvLeavesInputUntouched: ChildEnv returns a fresh slice; the
// caller's environ — cswap's own environment, which `cswap login` must never
// mutate (DESIGN A30) — is unchanged, including when it already carries
// CLAUDE_CONFIG_DIR (the case setEnvVar would otherwise overwrite in place).
func TestChildEnvLeavesInputUntouched(t *testing.T) {
	in := []string{"CLAUDE_CONFIG_DIR=/live", "ANTHROPIC_API_KEY=k", "PATH=/bin"}
	orig := slices.Clone(in)
	_ = ChildEnv(in, "/tmp-cfg")
	if !slices.Equal(in, orig) {
		t.Errorf("ChildEnv mutated its input: got %q, want %q", in, orig)
	}
}
