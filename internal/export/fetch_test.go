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
