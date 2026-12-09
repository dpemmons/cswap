// Tests for spec 04§1.3/§1.4 (extract), 04§1.6 (is_oauth_token_expired),
// 04§1.13 (build_token_status), and the login hard-expiry accessor and its
// token-status suffix (DESIGN A30).

package oauth

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestExtractOAuthData(t *testing.T) {
	if got := ExtractOAuthData(`{"claudeAiOauth": {"accessToken": "sk"}}`); got == nil || got["accessToken"] != "sk" {
		t.Errorf("ExtractOAuthData valid = %v", got)
	}
	// Non-JSON (raw API key) -> nil.
	if got := ExtractOAuthData("sk-ant-api03-xyz"); got != nil {
		t.Errorf("ExtractOAuthData(raw key) = %v, want nil", got)
	}
	// JSON scalar -> nil (guard data is a dict before .get).
	if got := ExtractOAuthData("5"); got != nil {
		t.Errorf("ExtractOAuthData(scalar) = %v, want nil", got)
	}
	// claudeAiOauth not a dict -> nil.
	if got := ExtractOAuthData(`{"claudeAiOauth": "notadict"}`); got != nil {
		t.Errorf("ExtractOAuthData(non-dict oauth) = %v, want nil", got)
	}
	// Missing key -> nil.
	if got := ExtractOAuthData(`{"other": 1}`); got != nil {
		t.Errorf("ExtractOAuthData(missing) = %v, want nil", got)
	}
}

func TestExtractAccessToken(t *testing.T) {
	if got := ExtractAccessToken(`{"claudeAiOauth": {"accessToken": "sk-tok"}}`); got != "sk-tok" {
		t.Errorf("ExtractAccessToken = %q, want sk-tok", got)
	}
	if got := ExtractAccessToken(""); got != "" {
		t.Errorf("ExtractAccessToken(empty) = %q, want ''", got)
	}
	if got := ExtractAccessToken("not json"); got != "" {
		t.Errorf("ExtractAccessToken(invalid) = %q, want ''", got)
	}
}

func TestIsOAuthTokenExpired(t *testing.T) {
	now := mustTime(t, "2026-07-05T18:00:00Z")
	nowMs := now.UnixMilli()

	tests := []struct {
		name      string
		expiresAt any
		want      bool
	}{
		{"far future not expired", nowMs + 10*60*1000, false},
		{"within buffer expired", nowMs + 3*60*1000, true},
		{"at buffer boundary expired", nowMs + 5*60*1000, true},
		{"already past expired", nowMs - 1000, true},
		{"non-numeric unknown is not expired", "sometime", false},
		{"nil unknown is not expired", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsOAuthTokenExpired(tc.expiresAt, now); got != tc.want {
				t.Errorf("IsOAuthTokenExpired(%v) = %v, want %v", tc.expiresAt, got, tc.want)
			}
		})
	}
}

func TestBuildTokenStatus(t *testing.T) {
	now := mustTime(t, "2026-07-05T18:00:00Z")

	t.Run("fresh with refresh token", func(t *testing.T) {
		expiresAt := now.UnixMilli() + 90*60*1000
		creds := `{"claudeAiOauth": {"refreshToken": "rt", "expiresAt": ` +
			strconv.FormatInt(expiresAt, 10) + `}}`
		got, ok := BuildTokenStatus(creds, now)
		if !ok {
			t.Fatal("ok=false")
		}
		if !strings.Contains(got, "oauth: fresh, refresh token yes") {
			t.Errorf("status %q missing fresh/yes prefix", got)
		}
		if !strings.Contains(got, "in 1h 30m") {
			t.Errorf("status %q missing 'in 1h 30m'", got)
		}
	})

	t.Run("unknown expiry", func(t *testing.T) {
		got, ok := BuildTokenStatus(`{"claudeAiOauth": {"refreshToken": "rt"}}`, now)
		if !ok || got != "oauth: unknown expiry, refresh token yes" {
			t.Errorf("status = %q,%v, want exact unknown-expiry line", got, ok)
		}
	})

	t.Run("no oauth data", func(t *testing.T) {
		if _, ok := BuildTokenStatus("raw-api-key", now); ok {
			t.Error("ok=true for non-oauth creds, want false")
		}
	})
}

// loginCreds is a credential whose claudeAiOauth carries refreshTokenExpiresAt
// as the given raw JSON literal (so a test can plant a string, a null, or a
// seconds-epoch value exactly as it would appear on disk).
func loginCreds(rawExpiry string) string {
	return `{"claudeAiOauth": {"accessToken": "at", "refreshToken": "rt", "refreshTokenExpiresAt": ` + rawExpiry + `}}`
}

// TestRefreshTokenExpiresAt pins the accessor's unknown rule (DESIGN A30): only
// a positive millisecond epoch in range is a known expiry; absent, string,
// null, zero, negative, seconds-epoch and absurdly large values are unknown.
// The range is inclusive at both ends: exactly 1e12 and exactly 1e14 are known
// (these rows redden if either comparison turns strict, the floor is raised or
// the ceiling lowered), and one past either end is unknown (these redden if the
// floor is lowered or the ceiling raised).
func TestRefreshTokenExpiresAt(t *testing.T) {
	want := mustTime(t, "2027-01-06T10:11:12Z")
	ms := strconv.FormatInt(want.UnixMilli(), 10)

	cases := []struct {
		name     string
		creds    string
		wantOK   bool
		wantTime time.Time // the expected expiry when known; zero means want
	}{
		{"milliseconds epoch is known", loginCreds(ms), true, time.Time{}},
		{"float milliseconds is known", loginCreds(ms + ".0"), true, time.Time{}},
		{"exactly 1e12 is known", loginCreds("1000000000000"), true, time.UnixMilli(1e12).UTC()},
		{"exactly 1e14 is known", loginCreds("100000000000000"), true, time.UnixMilli(1e14).UTC()},
		{"absent is unknown", `{"claudeAiOauth": {"accessToken": "at"}}`, false, time.Time{}},
		{"string is unknown", loginCreds(`"` + ms + `"`), false, time.Time{}},
		{"null is unknown", loginCreds("null"), false, time.Time{}},
		{"bool is unknown", loginCreds("true"), false, time.Time{}},
		{"zero is unknown", loginCreds("0"), false, time.Time{}},
		{"negative is unknown", loginCreds("-" + ms), false, time.Time{}},
		{"seconds epoch is unknown", loginCreds(strconv.FormatInt(want.Unix(), 10)), false, time.Time{}},
		{"just below 1e12 is unknown", loginCreds("999999999999"), false, time.Time{}},
		{"just above 1e14 is unknown", loginCreds("100000000000001"), false, time.Time{}},
		{"absurdly large is unknown", loginCreds("1e300"), false, time.Time{}},
		{"no oauth data is unknown", "sk-ant-api03-raw", false, time.Time{}},
		{"empty is unknown", "", false, time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := RefreshTokenExpiresAt(tc.creds)
			if ok != tc.wantOK {
				t.Fatalf("RefreshTokenExpiresAt ok = %v, want %v (got %v)", ok, tc.wantOK, got)
			}
			expect := tc.wantTime
			if expect.IsZero() {
				expect = want
			}
			if ok && !got.Equal(expect) {
				t.Errorf("RefreshTokenExpiresAt = %v, want %v", got, expect)
			}
			if ok && got.Location() != time.UTC {
				t.Errorf("RefreshTokenExpiresAt location = %v, want UTC", got.Location())
			}
		})
	}
}

// TestLoginExpired pins the 2-minute slack and the unknown-is-never-expired
// rule (DESIGN A30).
func TestLoginExpired(t *testing.T) {
	exp := mustTime(t, "2026-12-05T10:00:00Z")
	creds := loginCreds(strconv.FormatInt(exp.UnixMilli(), 10))

	cases := []struct {
		name  string
		creds string
		now   time.Time
		want  bool
	}{
		{"a day before is live", creds, exp.Add(-24 * time.Hour), false},
		{"at expiry is still within slack", creds, exp, false},
		{"one second short of the slack is live", creds, exp.Add(LoginExpirySlack - time.Second), false},
		{"at expiry plus slack is expired", creds, exp.Add(LoginExpirySlack), true},
		{"a day after is expired", creds, exp.Add(24 * time.Hour), true},
		{"unknown expiry is never expired", `{"claudeAiOauth": {"accessToken": "at"}}`, exp.Add(1000 * time.Hour), false},
		{"seconds epoch is never expired", loginCreds(strconv.FormatInt(exp.Unix(), 10)), exp.Add(1000 * time.Hour), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := LoginExpired(tc.creds, tc.now); got != tc.want {
				t.Errorf("LoginExpired at %v = %v, want %v", tc.now, got, tc.want)
			}
		})
	}
	if LoginExpirySlack != 2*time.Minute {
		t.Errorf("LoginExpirySlack = %v, want 2m", LoginExpirySlack)
	}
}

// TestLoginCountdown pins the one-unit floored wording both tenses share.
func TestLoginCountdown(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{4*24*time.Hour + 23*time.Hour, "4d"},
		{24 * time.Hour, "1d"},
		{23*time.Hour + 59*time.Minute, "23h"},
		{time.Hour, "1h"},
		{59*time.Minute + 59*time.Second, "59m"},
		{time.Minute, "1m"},
		{59 * time.Second, "<1m"},
		{-time.Minute, "<1m"},
	}
	for _, tc := range cases {
		if got := LoginCountdown(tc.d); got != tc.want {
			t.Errorf("LoginCountdown(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

// TestBuildTokenStatusLoginSuffix pins the --token-status login clause in both
// tenses, on both the known- and unknown-access-expiry lines, and its absence
// when the login expiry is unknown (DESIGN A30).
func TestBuildTokenStatusLoginSuffix(t *testing.T) {
	now := mustTime(t, "2026-07-05T18:00:00Z")
	accessMs := strconv.FormatInt(now.UnixMilli()+90*60*1000, 10)
	withLogin := func(loginExp time.Time, access bool) string {
		oa := `"refreshToken": "rt", "refreshTokenExpiresAt": ` + strconv.FormatInt(loginExp.UnixMilli(), 10)
		if access {
			oa += `, "expiresAt": ` + accessMs
		}
		return `{"claudeAiOauth": {` + oa + `}}`
	}

	t.Run("future login expiry", func(t *testing.T) {
		got, ok := BuildTokenStatus(withLogin(now.Add(29*24*time.Hour+3*time.Hour), true), now)
		if !ok {
			t.Fatal("ok=false")
		}
		if !strings.HasPrefix(got, "oauth: fresh, refresh token yes, expires ") {
			t.Errorf("status %q lost its access-token prefix", got)
		}
		if !strings.Contains(got, ", login expires ") || !strings.HasSuffix(got, " in 29d 3h") {
			t.Errorf("status %q missing the future login clause", got)
		}
	})

	t.Run("past login expiry", func(t *testing.T) {
		got, _ := BuildTokenStatus(withLogin(now.Add(-2*24*time.Hour-time.Hour), true), now)
		if !strings.Contains(got, ", login expired ") || !strings.HasSuffix(got, " (2d ago)") {
			t.Errorf("status %q missing the past-tense login clause", got)
		}
		if strings.Contains(got, "login expires") {
			t.Errorf("status %q uses the future tense for an expired login", got)
		}
	})

	t.Run("unknown access expiry still carries the clause", func(t *testing.T) {
		got, _ := BuildTokenStatus(withLogin(now.Add(-3*24*time.Hour), false), now)
		if !strings.HasPrefix(got, "oauth: unknown expiry, refresh token yes, login expired ") {
			t.Errorf("status = %q", got)
		}
	})

	t.Run("unknown login expiry adds nothing", func(t *testing.T) {
		creds := `{"claudeAiOauth": {"refreshToken": "rt", "refreshTokenExpiresAt": "soon"}}`
		got, _ := BuildTokenStatus(creds, now)
		if got != "oauth: unknown expiry, refresh token yes" {
			t.Errorf("status = %q, want the bare unknown-expiry line", got)
		}
	})
}
