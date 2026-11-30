// Tests for the set-aside refusal in session mode (DESIGN A29): `cswap run N`
// and `cswap env N` refuse a slot whose stored credential holds another
// account's token in setupPreamble — before the same-active fast path, before
// bootstrap (which refreshes unconditionally), before any exec.
package session

import (
	"testing"

	"git.dpemmons.com/dpemmons/cswap/internal/platform"
)

const setAsideMsg = "Account-2 (user@example.com) is set aside: its stored credential holds owner@example.com's token, not its own."

// TestRunAndEnvRefuseSetAside pins both entry points, plus the case the
// fast path would otherwise take (the set-aside slot is the active default
// login). Every refusal is a SessionError carrying the store's message, and
// nothing is refreshed, written, bootstrapped or exec'd.
func TestRunAndEnvRefuseSetAside(t *testing.T) {
	for _, tc := range []struct {
		name   string
		env    bool
		active bool
	}{
		{name: "run N"},
		{name: "env N", env: true},
		{name: "run N, slot is the active default login", active: true},
		{name: "env N, slot is the active default login", env: true, active: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backup := t.TempDir()
			accts := newFakeAccounts(backup, platform.Linux)
			a := accts.add("2", "user@example.com", "", oauthCreds)
			a.setAsideMsg = setAsideMsg
			if tc.active {
				two := "2"
				accts.current = &two
			}
			rr := &refreshRecorder{outcome: refreshSuccess(rotatedCreds)}
			runner := &fakeRunner{probeFn: profileProbe}
			m, _ := newManager(t, accts, Options{
				Runner:  runner,
				OAuth:   rr.client(),
				Environ: func() []string { return []string{"PATH=/usr/bin"} },
			})

			var err error
			if tc.env {
				_, err = m.SetupEnv("2", false, false)
			} else {
				err = m.Run("2", nil, false, false)
			}
			assertSessionError(t, err, setAsideMsg)

			if len(runner.execCalls) != 0 {
				t.Errorf("exec calls = %d, want 0", len(runner.execCalls))
			}
			if rr.called != 0 {
				t.Errorf("refresh called %d times, want 0 (the token is another account's)", rr.called)
			}
			if len(accts.written) != 0 {
				t.Errorf("credential writes = %d, want 0", len(accts.written))
			}
			if fileExists(sessionDirFor(t, backup, "2", "user@example.com")) {
				t.Error("a session profile was bootstrapped for a set-aside slot")
			}
		})
	}
}
