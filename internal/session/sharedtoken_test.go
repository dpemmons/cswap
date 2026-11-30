// Tests for the shared-token refusal in session bootstrap (DESIGN A29): a slot
// whose stored credential the live login or a differently-labelled slot also
// holds gets no session. Skipping cswap's own refresh is not enough: the
// session's Claude Code would be a second holder of the refresh token and
// refresh it itself, leaving the other holder a consumed generation. So
// `cswap run` / `cswap env` refuse, pointing at `cswap doctor`, before any
// write.
package session

import (
	"path/filepath"
	"strings"
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/platform"
)

const sharedTokenMsg = "Account-2 holds a token another login also holds; a session on it would refresh that token"

// TestRunAndEnvRefuseSharedToken pins the refusal on SetupSession (bootstrap)
// and on both entry points: a SessionError naming `cswap doctor`, with nothing
// refreshed, no backup written, no session profile created and nothing exec'd.
// The same slot without the flag bootstraps and refreshes once
// (TestBootstrapSeedsProfile), so the refusal is the flag's.
func TestRunAndEnvRefuseSharedToken(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry string // "setup", "run" or "env"
	}{
		{"bootstrap", "setup"},
		{"run N", "run"},
		{"env N", "env"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backup := t.TempDir()
			accts := newFakeAccounts(backup, platform.Linux)
			accts.add("2", "user@example.com", "", oauthCreds).sharedToken = true
			rr := &refreshRecorder{outcome: refreshSuccess(rotatedCreds)}
			runner := &fakeRunner{probeFn: profileProbe}
			m, _ := newManager(t, accts, Options{
				Runner:  runner,
				OAuth:   rr.client(),
				Environ: func() []string { return []string{"PATH=/usr/bin"} },
			})

			var err error
			switch tc.entry {
			case "setup":
				_, _, _, err = m.SetupSession("2", false, false)
			case "env":
				_, err = m.SetupEnv("2", false, false)
			default:
				err = m.Run("2", nil, false, false)
			}
			assertSessionError(t, err, sharedTokenMsg)
			if !strings.Contains(err.Error(), "cswap doctor") {
				t.Errorf("err = %q, want it to point at cswap doctor", err)
			}

			if len(runner.execCalls) != 0 {
				t.Errorf("exec calls = %d, want 0", len(runner.execCalls))
			}
			if rr.called != 0 {
				t.Errorf("RefreshFn called %d times, want 0: the slot shares its token", rr.called)
			}
			if len(accts.written) != 0 {
				t.Errorf("WriteAccountCredentials = %+v, want none", accts.written)
			}
			if fileExists(sessionDirFor(t, backup, "2", "user@example.com")) {
				t.Error("a session profile was bootstrapped for a shared-token slot")
			}
		})
	}
}

// TestBootstrapSeedsSharedSetupToken: a setup token has no refresh token, so
// sharing it rotates nothing and the refusal does not apply; bootstrap seeds
// it as it seeds any setup token.
func TestBootstrapSeedsSharedSetupToken(t *testing.T) {
	backup := t.TempDir()
	accts := newFakeAccounts(backup, platform.Linux)
	a := accts.add("2", "user@example.com", "", setupTokenCreds)
	a.creds = setupTokenCreds
	a.sharedToken = true
	rr := &refreshRecorder{outcome: refreshSuccess(rotatedCreds)}

	m, _ := newSetupManager(t, accts, rr, false)
	if _, _, _, err := m.SetupSession("2", false, false); err != nil {
		t.Fatalf("SetupSession: %v", err)
	}
	sessionDir := sessionDirFor(t, backup, "2", "user@example.com")
	if got := readFileString(t, filepath.Join(sessionDir, ".credentials.json")); got != setupTokenCreds {
		t.Errorf(".credentials.json = %q, want the setup token", got)
	}
	if rr.called != 0 {
		t.Errorf("RefreshFn called %d times, want 0 for a setup token", rr.called)
	}
}
