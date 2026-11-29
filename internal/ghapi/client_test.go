package ghapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type item struct {
	Name string `json:"name"`
}

func TestPaginationFollowsLink(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/vnd.github+json" || r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Errorf("bad headers: %v", r.Header)
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth: %q", r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("page") == "2" {
			fmt.Fprint(w, `[{"name":"c"}]`)
			return
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s/orgs/o/repos?page=2>; rel="next", <%s/orgs/o/repos?page=2>; rel="last"`, srv.URL, srv.URL))
		fmt.Fprint(w, `[{"name":"a"},{"name":"b"}]`)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok")
	got, err := GetAll[item](context.Background(), c, "/orgs/o/repos?per_page=2")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Name != "a" || got[2].Name != "c" {
		t.Fatalf("got %+v", got)
	}
}

func TestPaginationRefusesForeignHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<https://evil.example.test/x>; rel="next"`)
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()
	if _, err := GetAll[item](context.Background(), New(srv.URL, "tok"), "/x"); err == nil {
		t.Fatal("want error for a next link on another host")
	}
}

func TestTokenExpiry(t *testing.T) {
	withHeader := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if withHeader {
			w.Header().Set("GitHub-Authentication-Token-Expiration", "2027-11-18 10:00:00 UTC")
		}
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	if _, ok := c.TokenExpiry(); ok {
		t.Fatal("no response yet")
	}
	if err := c.Get(context.Background(), "/user", nil); err != nil {
		t.Fatal(err)
	}
	got, ok := c.TokenExpiry()
	want := time.Date(2027, 11, 18, 10, 0, 0, 0, time.UTC)
	if !ok || !got.Equal(want) {
		t.Fatalf("got %v %v", got, ok)
	}

	withHeader = false
	c2 := New(srv.URL, "tok")
	if err := c2.Get(context.Background(), "/user", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := c2.TokenExpiry(); ok {
		t.Fatal("header absent must report false")
	}
}

type clock struct {
	now    time.Time
	slept  []time.Duration
	sleeps int
}

func (c *clock) Now() time.Time { return c.now }
func (c *clock) Sleep(_ context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	c.now = c.now.Add(d)
	return nil
}

func TestRetryAfter(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `[{"name":"a"}]`)
	}))
	defer srv.Close()
	ck := &clock{now: time.Unix(1000, 0)}
	c := New(srv.URL, "tok", WithClock(ck.Now, ck.Sleep))
	got, err := GetAll[item](context.Background(), c, "/x")
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v %v", got, err)
	}
	if len(ck.slept) != 1 || ck.slept[0] != 7*time.Second {
		t.Fatalf("slept %v", ck.slept)
	}
}

func TestRateLimitReset(t *testing.T) {
	ck := &clock{now: time.Unix(1000, 0)}
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(ck.now.Add(30*time.Second).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	c := New(srv.URL, "tok", WithClock(ck.Now, ck.Sleep))
	if err := c.Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	if len(ck.slept) != 1 || ck.slept[0] < 30*time.Second || ck.slept[0] > 32*time.Second {
		t.Fatalf("slept %v", ck.slept)
	}
}

func TestWaitIsBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	ck := &clock{now: time.Unix(1000, 0)}
	c := New(srv.URL, "tok", WithClock(ck.Now, ck.Sleep), WithMaxWait(time.Minute))
	if err := c.Get(context.Background(), "/x", nil); err == nil {
		t.Fatal("want error")
	}
	if len(ck.slept) != 0 {
		t.Fatalf("must not sleep past the bound: %v", ck.slept)
	}
}

func TestPlainForbiddenIsNotRetried(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible"}`)
	}))
	defer srv.Close()
	ck := &clock{now: time.Unix(1000, 0)}
	err := New(srv.URL, "tok", WithClock(ck.Now, ck.Sleep)).Get(context.Background(), "/x", nil)
	if err == nil || n.Load() != 1 || len(ck.slept) != 0 {
		t.Fatalf("err %v calls %d slept %v", err, n.Load(), ck.slept)
	}
}

func TestNewFromEnv(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	if _, err := NewFromEnv(); err == nil {
		t.Fatal("want error without a token")
	}
	t.Setenv("GITHUB_TOKEN", "fallback")
	c, err := NewFromEnv()
	if err != nil || c.token != "fallback" {
		t.Fatalf("got %v %v", c, err)
	}
	t.Setenv("GH_TOKEN", "primary")
	c, _ = NewFromEnv()
	if c.token != "primary" {
		t.Fatalf("GH_TOKEN must win, got %q", c.token)
	}
	t.Setenv("GITHUB_API_URL", "https://ghe.example.test/api/v3/")
	c, _ = NewFromEnv()
	if c.base != "https://ghe.example.test/api/v3" {
		t.Fatalf("base %q", c.base)
	}
}

// Do sends a REST write with the JSON body and the REST headers, waits out a
// 429 (and a 5xx) under the same policy as GET, and never repeats a write
// GitHub answered with a 2xx. A network error is not retried for a write:
// the request may have reached GitHub.
func TestDo_RetriesOn429NotOn2xx(t *testing.T) {
	type seen struct{ method, path, body, ctype, accept, version, auth string }
	var (
		mu  sync.Mutex
		got []seen
	)
	statuses := []int{http.StatusTooManyRequests, http.StatusBadGateway, http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		i := len(got)
		got = append(got, seen{r.Method, r.URL.Path, string(b), r.Header.Get("Content-Type"), r.Header.Get("Accept"),
			r.Header.Get("X-GitHub-Api-Version"), r.Header.Get("Authorization")})
		mu.Unlock()
		if i < len(statuses)-1 {
			w.WriteHeader(statuses[i])
			fmt.Fprint(w, `{"message":"slow down"}`)
			return
		}
		fmt.Fprint(w, `{"pull_request_creation_policy":"collaborators_only"}`)
	}))
	defer srv.Close()
	ck := &clock{now: time.Unix(1000, 0)}
	c := New(srv.URL, "tok", WithClock(ck.Now, ck.Sleep), WithLogger(func(string, ...any) {}))
	var out struct {
		Policy string `json:"pull_request_creation_policy"`
	}
	if err := c.Do(context.Background(), http.MethodPatch, "/repos/acme-org/demo", map[string]any{"pull_request_creation_policy": "collaborators_only"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Policy != "collaborators_only" {
		t.Fatalf("decoded %+v", out)
	}
	if len(got) != 3 {
		t.Fatalf("%d requests, want 3 (429, 502, then the 2xx once): %+v", len(got), got)
	}
	for _, s := range got {
		want := seen{"PATCH", "/repos/acme-org/demo", `{"pull_request_creation_policy":"collaborators_only"}`,
			"application/json", "application/vnd.github+json", apiVersion, "Bearer tok"}
		if s != want {
			t.Fatalf("request %+v, want %+v", s, want)
		}
	}
	if len(ck.slept) != 2 || ck.slept[0] != time.Minute {
		t.Fatalf("sleeps %v: want the bare 429's 60 s backoff, then one 5xx backoff", ck.slept)
	}

	// A 2xx without a body (204) and a nil out are fine; the write is sent once.
	got = nil
	statuses = []int{http.StatusNoContent}
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, seen{method: r.Method, path: r.URL.Path})
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.Do(context.Background(), http.MethodDelete, "/repos/acme-org/demo/private-vulnerability-reporting", nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].method != "DELETE" {
		t.Fatalf("requests %+v, want one DELETE", got)
	}

	// A 422 is returned at once as an *APIError naming the method.
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"message":"Validation Failed"}`)
	})
	err := c.Do(context.Background(), http.MethodPut, "/repos/acme-org/demo/x", map[string]any{"a": 1}, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 422 || !strings.Contains(err.Error(), "PUT ") || strings.Contains(err.Error(), "GET ") {
		t.Fatalf("err %v, want a 422 *APIError for PUT", err)
	}
}

// A write that fails on the network is not retried.
func TestDo_NetworkErrorNotRetried(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{err: io.ErrUnexpectedEOF}), fixed(reply{status: 204}))
	err := newTestClient(f, ck, lb).Do(context.Background(), http.MethodPut, "/repos/o/r/private-vulnerability-reporting", nil, nil)
	if err == nil || f.Calls() != 1 {
		t.Fatalf("err %v calls %d, want an error after 1 call", err, f.Calls())
	}
}

// Do only writes: GET (use Get) and the GraphQL endpoint are refused without
// a request.
func TestDo_RefusesReadsAndGraphQL(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 200, body: `{}`}))
	c := newTestClient(f, ck, lb)
	for _, tc := range []struct{ method, path string }{{"GET", "/repos/o/r"}, {"POST", "/graphql"}, {"HEAD", "/x"}} {
		if err := c.Do(context.Background(), tc.method, tc.path, nil, nil); err == nil {
			t.Errorf("%s %s accepted", tc.method, tc.path)
		}
	}
	if f.Calls() != 0 {
		t.Fatalf("%d requests sent", f.Calls())
	}
}
