package ghapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestUsage_CountsAttemptsAndWaits(t *testing.T) {
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	ck, lb := newClock(), &logBuf{}
	c := New(srv.URL, "t", WithClock(ck.Now, ck.Sleep), WithLogger(lb.log))
	var u, other Usage
	if err := c.Get(WithUsage(context.Background(), &u), "/x", nil); err != nil {
		t.Fatal(err)
	}
	if u.Requests() != 2 {
		t.Errorf("requests %d, want 2: every attempt counts", u.Requests())
	}
	if u.Waited() < 30*time.Second {
		t.Errorf("waited %s, want the stated 30s at least", u.Waited())
	}
	// Another stack's usage, and a context without one, stay apart.
	if err := c.Get(WithUsage(context.Background(), &other), "/x", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	if u.Requests() != 2 || other.Requests() != 1 || other.Waited() != 0 {
		t.Errorf("usage %d, other %d waited %s", u.Requests(), other.Requests(), other.Waited())
	}
}

func TestUsage_TransientBackOffIsAWait(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	c := newTestClient(rt(fixed(reply{status: 502}), okJSON(`{}`)), ck, lb)
	var u Usage
	if err := c.Get(WithUsage(context.Background(), &u), "/x", nil); err != nil {
		t.Fatal(err)
	}
	if u.Requests() != 2 || u.Waited() <= 0 {
		t.Errorf("requests %d, waited %s", u.Requests(), u.Waited())
	}
}

func TestRateLimit(t *testing.T) {
	for _, c := range []struct {
		name, body string
		status     int
		want       Rate
		ok         bool
	}{
		{"core", `{"resources":{"core":{"limit":5000,"used":12,"reset":1700003600}}}`, 200,
			Rate{Limit: 5000, Used: 12, Reset: time.Unix(1700003600, 0)}, true},
		{"no core", `{"resources":{}}`, 200, Rate{}, false},
		{"not JSON", `<html>`, 200, Rate{}, false},
		{"limits off (GHES)", `{"message":"Rate limiting is not enabled."}`, 404, Rate{}, false},
		{"server error", ``, 502, Rate{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var n atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n.Add(1)
				if r.URL.Path != "/rate_limit" {
					t.Errorf("path %s", r.URL.Path)
				}
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			ck, lb := newClock(), &logBuf{}
			got, err := New(srv.URL, "t", WithClock(ck.Now, ck.Sleep), WithLogger(lb.log)).RateLimit(context.Background())
			if (err == nil) != c.ok || got != c.want {
				t.Fatalf("got %+v, %v", got, err)
			}
			if n.Load() != 1 {
				t.Fatalf("%d requests, want exactly one attempt", n.Load())
			}
			wantSleeps(t, ck)
		})
	}
}

func TestInstallationToken(t *testing.T) {
	for tok, want := range map[string]bool{"ghs_x": true, "github_pat_x": false, "ghp_x": false, "": false} {
		if got := New("https://api.example.test", tok).InstallationToken(); got != want {
			t.Errorf("%q: %v", tok, got)
		}
	}
}
