package ghapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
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

func TestRetriesAreBounded(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	ck := &clock{now: time.Unix(1000, 0)}
	if err := New(srv.URL, "tok", WithClock(ck.Now, ck.Sleep)).Get(context.Background(), "/x", nil); err == nil {
		t.Fatal("want error")
	}
	if n.Load() > 5 {
		t.Fatalf("too many attempts: %d", n.Load())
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
