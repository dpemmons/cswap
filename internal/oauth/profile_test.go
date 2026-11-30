// Tests for ProfileDetailed (DESIGN A29): the four-way classification, the
// rule that the status code (never the body) decides, the no-beta-header
// request, the 401 logging split between Profile and ProfileDetailed, and the
// FakeClient's derivation from ProfileFn. Driven by httptest servers.

package oauth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.dpemmons.com/dpemmons/cswap/internal/logging"
)

// measuredProfileBody is the /api/oauth/profile shape measured 2026-11-29
// (DESIGN A29 lead decision 6), with placeholder values.
const measuredProfileBody = `{
  "account": {"uuid": " acc-uuid ", "full_name": "A B", "display_name": "A",
    "email": "a@b.c", "has_claude_max": true, "created_at": "2025-01-01T00:00:00Z"},
  "organization": {"uuid": "org-uuid", "name": "a@b.c's Organization",
    "organization_type": "claude_max", "billing_type": "stripe_subscription",
    "rate_limit_tier": "default_claude_max_20x", "subscription_status": "active",
    "plan_display_name": "Max"},
  "application": {"uuid": "app-uuid", "name": "Claude Code", "slug": "claude-code"}
}`

// decoyProfileBody parses as a valid profile. Error statuses below send it so
// that a classifier reading the body instead of the status would find an owner.
const decoyProfileBody = `{"account": {"uuid": "decoy-uuid", "email": "decoy@x.com"},
  "organization": {"uuid": "decoy-org", "name": "Decoy"}}`

// profileServer replies with a fixed status, optional Retry-After and body.
func profileServer(t *testing.T, status int, retryAfter, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// assertNoVerdict fails unless res carries no identity at all.
func assertNoVerdict(t *testing.T, res ProfileResult) {
	t.Helper()
	if res.Status == ProfileOK {
		t.Errorf("status = ok, want a non-verdict")
	}
	if id := res.Identity(); id != nil {
		t.Errorf("Identity() = %+v, want nil", id)
	}
	if res.AccountUUID != "" || res.Email != "" || res.OrgUUID != "" || res.OrgName != "" {
		t.Errorf("identity fields set on a non-verdict: %+v", res)
	}
}

func TestProfileDetailedOKParsesMeasuredShapeWithoutBetaHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != userAgent {
			t.Errorf("User-Agent = %q, want %q", got, userAgent)
		}
		if got, present := r.Header["Anthropic-Beta"]; present {
			t.Errorf("anthropic-beta = %q, want no header (decision 6)", got)
		}
		_, _ = io.WriteString(w, measuredProfileBody)
	}))
	defer srv.Close()
	c := clientFor("", srv.URL, "")

	res := c.ProfileDetailed(context.Background(), "tok")
	want := ProfileResult{
		Status:      ProfileOK,
		AccountUUID: "acc-uuid", // trimmed
		Email:       "a@b.c",
		OrgUUID:     "org-uuid",
		OrgName:     "a@b.c's Organization",
	}
	if res.Status != want.Status || res.AccountUUID != want.AccountUUID || res.Email != want.Email ||
		res.OrgUUID != want.OrgUUID || res.OrgName != want.OrgName || res.Detail != "" || res.RetryAfterS != nil {
		t.Errorf("result = %+v, want %+v", res, want)
	}
	id := res.Identity()
	if id == nil || *id != (Identity{UUID: "acc-uuid", Email: "a@b.c", OrgUUID: "org-uuid"}) {
		t.Errorf("Identity() = %+v", id)
	}
}

func TestProfileDetailedOKWithoutOrganization(t *testing.T) {
	srv := profileServer(t, 200, "", `{"account": {"uuid": "acc-uuid"}}`)
	res := clientFor("", srv.URL, "").ProfileDetailed(context.Background(), "tok")
	if res.Status != ProfileOK || res.AccountUUID != "acc-uuid" || res.Email != "" || res.OrgUUID != "" || res.OrgName != "" {
		t.Errorf("result = %+v, want ok with only the account uuid", res)
	}
}

// The status code decides, never the body: every error status here carries a
// body that parses as a profile, and none of them may yield an owner.
func TestProfileDetailedStatusDecidesNotBody(t *testing.T) {
	f42 := 42.0
	tests := []struct {
		name       string
		status     int
		retryAfter string
		body       string
		wantStatus ProfileStatus
		wantDetail string
		wantRetry  *float64
	}{
		{"401 is unauthorized", 401, "", decoyProfileBody, ProfileUnauthorized, "http-401", nil},
		{"429 is rate limited with retry-after", 429, "42", decoyProfileBody, ProfileRateLimited, "http-429", &f42},
		{"429 without retry-after", 429, "", decoyProfileBody, ProfileRateLimited, "http-429", nil},
		{"429 with HTTP-date retry-after", 429, "Wed, 21 Oct 2026 07:28:00 GMT", decoyProfileBody, ProfileRateLimited, "http-429", nil},
		{"403 is transient", 403, "", decoyProfileBody, ProfileTransient, "http-403", nil},
		{"500 is transient", 500, "", decoyProfileBody, ProfileTransient, "http-500", nil},
		{"503 keeps retry-after", 503, "42", decoyProfileBody, ProfileTransient, "http-503", &f42},
		{"200 undecodable body", 200, "", "{not json", ProfileTransient, ErrBadResponse, nil},
		{"200 without account", 200, "", `{"organization": {"uuid": "o", "name": "n"}}`, ProfileTransient, ErrBadResponse, nil},
		{"200 without account uuid", 200, "", `{"account": {"email": "a@b.c"}}`, ProfileTransient, ErrBadResponse, nil},
		{"200 with blank account uuid", 200, "", `{"account": {"uuid": "  ", "email": "a@b.c"}}`, ProfileTransient, ErrBadResponse, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := profileServer(t, tc.status, tc.retryAfter, tc.body)
			res := clientFor("", srv.URL, "").ProfileDetailed(context.Background(), "tok")
			if res.Status != tc.wantStatus {
				t.Errorf("status = %v, want %v", res.Status, tc.wantStatus)
			}
			if res.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", res.Detail, tc.wantDetail)
			}
			switch {
			case tc.wantRetry == nil && res.RetryAfterS != nil:
				t.Errorf("retry-after = %v, want nil", *res.RetryAfterS)
			case tc.wantRetry != nil && (res.RetryAfterS == nil || *res.RetryAfterS != *tc.wantRetry):
				t.Errorf("retry-after = %v, want %v", res.RetryAfterS, *tc.wantRetry)
			}
			assertNoVerdict(t, res)
		})
	}
}

// A timeout is never an answer: neither when the server never responds, nor
// when it sends a 200 and a (decoy) body prefix and then stalls.
func TestProfileDetailedTimeoutIsTransient(t *testing.T) {
	block := func(r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}

	t.Run("no response", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			block(r)
		}))
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		res := clientFor("", srv.URL, "").ProfileDetailed(ctx, "tok")
		if res.Status != ProfileTransient || res.Detail != ErrTimeout {
			t.Errorf("result = %+v, want transient/%s", res, ErrTimeout)
		}
		assertNoVerdict(t, res)
	})

	t.Run("stalled body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(200)
			_, _ = io.WriteString(w, `{"account": {"uuid": "decoy-uuid", "email": "decoy@x.com"`)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			block(r)
		}))
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		res := clientFor("", srv.URL, "").ProfileDetailed(ctx, "tok")
		if res.Status != ProfileTransient {
			t.Errorf("status = %v, want transient", res.Status)
		}
		assertNoVerdict(t, res)
	})
}

func TestProfileDetailedNetworkErrorIsTransient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // force connection refused
	res := clientFor("", url, "").ProfileDetailed(context.Background(), "tok")
	if res.Status != ProfileTransient || res.Detail != ErrNetwork {
		t.Errorf("result = %+v, want transient/%s", res, ErrNetwork)
	}
	assertNoVerdict(t, res)
}

// installTestLog points the package logger at a temp dir and returns a reader
// for everything logged so far ("" when nothing was written).
func installTestLog(t *testing.T) func() string {
	t.Helper()
	dir := t.TempDir()
	Log = logging.New(dir, false)
	t.Cleanup(func() { Log = nil })
	return func() string {
		data, err := os.ReadFile(filepath.Join(dir, "claude-swap.log"))
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		return string(data)
	}
}

const profile401Warning = "proceeding without identity"

// ProfileDetailed reports a 401 as a result, not as Profile's fail-open
// WARNING: doctor has no fail-open path, and the line would land in the log
// (and on stderr in debug mode) for every expired token it checks.
func TestProfileDetailed401DoesNotEmitFailOpenWarning(t *testing.T) {
	readLog := installTestLog(t)
	srv := profileServer(t, 401, "", "")
	res := clientFor("", srv.URL, "").ProfileDetailed(context.Background(), "tok")
	if res.Status != ProfileUnauthorized {
		t.Fatalf("status = %v, want unauthorized", res.Status)
	}
	if log := readLog(); strings.Contains(log, profile401Warning) || strings.Contains(log, "WARNING") {
		t.Errorf("ProfileDetailed 401 logged a warning: %s", log)
	}
}

// Profile, now built on ProfileDetailed, keeps its 04§1.12 fail-open WARNING.
func TestProfile401StillEmitsFailOpenWarning(t *testing.T) {
	readLog := installTestLog(t)
	srv := profileServer(t, 401, "", decoyProfileBody)
	if id := clientFor("", srv.URL, "").Profile(context.Background(), "tok"); id != nil {
		t.Errorf("401 profile = %+v, want nil", id)
	}
	if log := readLog(); !strings.Contains(log, profile401Warning) {
		t.Errorf("Profile 401 did not log the fail-open warning; log: %q", log)
	}
}

// Profile returns exactly ProfileDetailed's identity, including the org uuid,
// and drops nothing the old parser kept.
func TestProfileMatchesProfileDetailedIdentity(t *testing.T) {
	srv := profileServer(t, 200, "", measuredProfileBody)
	c := clientFor("", srv.URL, "")
	id := c.Profile(context.Background(), "tok")
	if id == nil || *id != (Identity{UUID: "acc-uuid", Email: "a@b.c", OrgUUID: "org-uuid"}) {
		t.Errorf("Profile = %+v", id)
	}
	for _, status := range []int{429, 403, 500} {
		srv := profileServer(t, status, "", decoyProfileBody)
		if id := clientFor("", srv.URL, "").Profile(context.Background(), "tok"); id != nil {
			t.Errorf("HTTP %d profile = %+v, want nil", status, id)
		}
	}
}

func TestFakeClientProfileDetailedDerivesFromProfileFn(t *testing.T) {
	owner := &Identity{UUID: "u-1", Email: "a@b.c", OrgUUID: "org-1"}
	tests := []struct {
		name string
		fake *FakeClient
		want ProfileResult
	}{
		{"no functions set", &FakeClient{}, ProfileResult{Status: ProfileTransient}},
		{"ProfileFn identity is ok", &FakeClient{
			ProfileFn: func(context.Context, string) *Identity { return owner },
		}, ProfileResult{Status: ProfileOK, AccountUUID: "u-1", Email: "a@b.c", OrgUUID: "org-1"}},
		{"ProfileFn nil is transient", &FakeClient{
			ProfileFn: func(context.Context, string) *Identity { return nil },
		}, ProfileResult{Status: ProfileTransient}},
		{"ProfileDetailedFn wins", &FakeClient{
			ProfileFn: func(context.Context, string) *Identity { return owner },
			ProfileDetailedFn: func(context.Context, string) ProfileResult {
				return ProfileResult{Status: ProfileRateLimited, Detail: "http-429"}
			},
		}, ProfileResult{Status: ProfileRateLimited, Detail: "http-429"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.fake.ProfileDetailed(context.Background(), "tok")
			if got.Status != tc.want.Status || got.AccountUUID != tc.want.AccountUUID || got.Email != tc.want.Email ||
				got.OrgUUID != tc.want.OrgUUID || got.OrgName != tc.want.OrgName || got.Detail != tc.want.Detail {
				t.Errorf("ProfileDetailed = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestProfileStatusZeroValueIsTransient(t *testing.T) {
	var res ProfileResult
	if res.Status != ProfileTransient {
		t.Errorf("zero status = %v, want transient", res.Status)
	}
	if res.Identity() != nil {
		t.Error("zero result has an identity")
	}
	for status, want := range map[ProfileStatus]string{
		ProfileOK:           "ok",
		ProfileUnauthorized: "unauthorized",
		ProfileRateLimited:  "rate_limited",
		ProfileTransient:    "transient",
	} {
		if got := status.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", int(status), got, want)
		}
	}
}
