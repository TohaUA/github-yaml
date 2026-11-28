package ghapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGate_JoinerNotCharged(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	g := NewGate(NewBudget(time.Hour), ck.Now, ck.Sleep, lb.log)
	now := ck.Now()
	for _, tc := range []struct {
		until time.Duration
		want  time.Duration
	}{{10 * time.Minute, 10 * time.Minute}, {5 * time.Minute, 10 * time.Minute}, {12 * time.Minute, 12 * time.Minute}} {
		if err := g.Block(now.Add(tc.until), "primary", "GET /x"); err != nil {
			t.Fatal(err)
		}
		if _, waited := g.Budget().Stats(); waited != tc.want {
			t.Fatalf("after Block(now+%v): waited %v, want %v", tc.until, waited, tc.want)
		}
	}
	if got := g.BlockedUntil(); !got.Equal(now.Add(12 * time.Minute)) {
		t.Fatalf("blockedUntil %v", got)
	}
}

func TestGate_BlockOverBudget(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	g := NewGate(NewBudget(time.Hour), ck.Now, ck.Sleep, lb.log)
	now := ck.Now()
	if err := g.Block(now.Add(61*time.Minute), "primary", "GET /x"); !errors.Is(err, ErrBudgetSpent) {
		t.Fatalf("err %v, want ErrBudgetSpent", err)
	}
	if !g.BlockedUntil().IsZero() {
		t.Fatalf("a refused Block changed blockedUntil to %v", g.BlockedUntil())
	}
	if r, w := g.Budget().Stats(); r != 0 || w != 0 {
		t.Fatalf("a refused Block charged %d retries, %v", r, w)
	}
	if err := g.Block(now.Add(60*time.Minute), "primary", "GET /x"); err != nil {
		t.Fatalf("exactly at the limit: %v", err)
	}
	if g.Budget().Limit() != time.Hour {
		t.Fatalf("limit %v", g.Budget().Limit())
	}
}

func TestGate_WaitHonoursCancel(t *testing.T) {
	ck := newBlockingClock(time.Unix(1_700_000_000, 0))
	g := NewGate(NewBudget(time.Hour), ck.Now, ck.Sleep, (&logBuf{}).log)
	if err := g.Block(ck.Now().Add(time.Minute), "primary", "GET /x"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.Wait(ctx) }()
	pollUntil(t, "1 waiter", func() bool { return len(ck.Waiters()) == 1 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

func TestRetry_CapCheckedBeforeBudget(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(primaryIn(ck.Now, 66*time.Minute), okJSON(`{}`))
	g := NewGate(NewBudget(time.Hour), ck.Now, ck.Sleep, lb.log)
	err := newTestClient(f, ck, lb, WithGate(g)).Get(context.Background(), "/x", nil)
	if err == nil || !strings.Contains(err.Error(), "would wait") || strings.Contains(err.Error(), "gave up after") {
		t.Fatalf("err %v", err)
	}
	if f.Calls() != 1 {
		t.Fatalf("calls %d", f.Calls())
	}
	wantSleeps(t, ck)
}

func newBlockingClient(f *fakeRT, ck *blockingClock, lb *logBuf, budget time.Duration) *Client {
	g := NewGate(NewBudget(budget), ck.Now, ck.Sleep, lb.log)
	return New("https://api.example.test", testToken,
		WithHTTPClient(&http.Client{Transport: f}),
		WithClock(ck.Now, ck.Sleep),
		WithLogger(lb.log),
		WithGate(g))
}

func TestRetry_SharedBlockAcrossGoroutines(t *testing.T) {
	ck, lb := newBlockingClock(time.Unix(1_700_000_000, 0)), &logBuf{}
	reset := ck.Now().Add(10 * time.Minute)
	f := rt(primaryIn(ck.Now, 10*time.Minute), okJSON(`{}`))
	c := newBlockingClient(f, ck, lb, 2*time.Hour)
	errs := make(chan error, 2)
	go func() { errs <- c.Get(context.Background(), "/one", nil) }()
	pollUntil(t, "1 waiter", func() bool { return len(ck.Waiters()) == 1 })
	ck.Advance(time.Second)
	go func() { errs <- c.Get(context.Background(), "/two", nil) }()
	pollUntil(t, "2 waiters", func() bool { return len(ck.Waiters()) == 2 })
	for _, d := range ck.Waiters() {
		if !d.Equal(reset.Add(time.Second)) {
			t.Fatalf("waiters %v, want both at %v", ck.Waiters(), reset.Add(time.Second))
		}
	}
	if f.Calls() != 1 {
		t.Fatalf("transport calls %d, want 1 (the second request must wait unsent)", f.Calls())
	}
	ck.Advance(10 * time.Minute)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if f.Calls() != 3 {
		t.Fatalf("transport calls %d, want 3", f.Calls())
	}
}

func TestRetry_ContextCancelDuringWait(t *testing.T) {
	ck, lb := newBlockingClock(time.Unix(1_700_000_000, 0)), &logBuf{}
	f := rt(primaryIn(ck.Now, 10*time.Minute), okJSON(`{}`))
	c := newBlockingClient(f, ck, lb, 2*time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 1)
	go func() { errs <- c.Get(ctx, "/x", nil) }()
	pollUntil(t, "1 waiter", func() bool { return len(ck.Waiters()) == 1 })
	cancel()
	select {
	case err := <-errs:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Get did not return within 1 s of cancel")
	}
	if f.Calls() != 1 {
		t.Fatalf("transport calls %d", f.Calls())
	}
}

func TestRetry_BudgetChargedOncePerBlock(t *testing.T) {
	ck, lb := newBlockingClock(time.Unix(1_700_000_000, 0)), &logBuf{}
	reset := ck.Now().Add(40 * time.Minute)
	f := rt(primaryIn(ck.Now, 40*time.Minute), okJSON(`{}`))
	c := newBlockingClient(f, ck, lb, time.Hour)
	errs := make(chan error, 4)
	var wg sync.WaitGroup
	get := func(p string) {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- c.Get(context.Background(), p, nil) }()
	}
	get("/1")
	pollUntil(t, "1 waiter", func() bool { return len(ck.Waiters()) == 1 })
	get("/2")
	get("/3")
	get("/4")
	pollUntil(t, "4 waiters", func() bool { return len(ck.Waiters()) == 4 })
	for _, d := range ck.Waiters() {
		if !d.Equal(reset.Add(time.Second)) {
			t.Fatalf("waiters %v, want all at %v", ck.Waiters(), reset.Add(time.Second))
		}
	}
	if f.Calls() != 1 {
		t.Fatalf("transport calls %d, want 1", f.Calls())
	}
	ck.Advance(40*time.Minute + time.Second)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("err %v", err)
		}
	}
	if f.Calls() != 5 {
		t.Fatalf("transport calls %d, want 5", f.Calls())
	}
	if _, waited := c.Gate().Budget().Stats(); waited != 40*time.Minute+time.Second {
		t.Fatalf("waited %v, want 40m1s", waited)
	}
}

func TestBudget_CountRetry(t *testing.T) {
	b := NewBudget(time.Hour)
	if !b.CountRetry() || !b.CountRetry() {
		t.Fatal("CountRetry refused under a non-zero limit")
	}
	if r, w := b.Stats(); r != 2 || w != 0 {
		t.Fatalf("Stats() = %d, %s; want 2, 0s", r, w)
	}
	z := NewBudget(0)
	if z.CountRetry() {
		t.Fatal("CountRetry allowed with limit 0")
	}
	if r, _ := z.Stats(); r != 0 {
		t.Fatalf("retries %d with limit 0", r)
	}
}
