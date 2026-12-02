package export

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// A rate limit that outlasts the wait cap or the retry budget unwraps to the
// 403 that asked for the wait. It is not "not readable with this token": an
// optional endpoint must fail the export, not record an unsupported line.
func TestOptional_RateLimitIsHardError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(30*time.Minute).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	}))
	t.Cleanup(srv.Close)
	noSleep := func(context.Context, time.Duration) error { return nil }
	for name, opts := range map[string][]ghapi.Option{
		"wait over cap": {ghapi.WithMaxWait(time.Minute)},
		"budget spent":  {ghapi.WithGate(ghapi.NewGate(ghapi.NewBudget(time.Minute), time.Now, noSleep, t.Logf))},
	} {
		c := ghapi.New(srv.URL, "test-token", append(opts, ghapi.WithClock(time.Now, noSleep), ghapi.WithLogger(t.Logf))...)
		err := c.Get(context.Background(), "/repos/acme-org/demo/vulnerability-alerts", nil)
		if !status(err, http.StatusForbidden) {
			t.Fatalf("%s: err %v does not unwrap to the 403", name, err)
		}
		if optional(err) {
			t.Errorf("%s: optional(%v) = true, want a hard error", name, err)
		}
	}
	if !optional(&ghapi.APIError{Status: http.StatusForbidden}) || !optional(&ghapi.APIError{Status: http.StatusNotFound}) {
		t.Error("a plain 403/404 is no longer optional")
	}
}

// A 403 from code scanning default setup on a repository without Advanced
// Security (GitHub now sells the code scanning part as Code Security) is a
// plan limit, not a token problem, and only the response body tells the two
// apart. The plan-limit line does not start with "not readable", so
// export --check-unsupported compares it like any other known line; every
// other 403 keeps the token wording. The two plan-limit messages are what
// GitHub answered on 2026-12-03 for a private repository owned by a user and
// by an organization without Code Security.
func TestUnreadable_CodeScanningPlanLimit(t *testing.T) {
	const what = "community.code_scanning_default_setup"
	plan := what + ": not available without Advanced Security (HTTP 403 Forbidden)"
	token := what + ": not readable with this token (HTTP 403 Forbidden)"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"user-owned private repository", `{"message":"Code scanning is not enabled for this repository. Please enable code scanning in the repository settings.","status":"403"}`, plan},
		{"organization without Code Security", `{"message":"Code Security must be enabled for this repository to use code scanning.","status":"403"}`, plan},
		{"fine-grained token without the permission", `{"message":"Resource not accessible by personal access token","status":"403"}`, token},
		{"GitHub App without the permission", `{"message":"Resource not accessible by integration","status":"403"}`, token},
		{"no message", ``, token},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			c := ghapi.New(srv.URL, "test-token", ghapi.WithLogger(t.Logf))
			err := c.Get(context.Background(), "/repos/acme-org/demo/code-scanning/default-setup", nil)
			if !optional(err) {
				t.Fatalf("optional(%v) = false, want an unsupported line", err)
			}
			if got := unreadable(what, err); got != tc.want {
				t.Errorf("unreadable = %q, want %q", got, tc.want)
			}
		})
	}
}
