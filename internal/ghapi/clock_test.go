package ghapi

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"
)

// blockingClock is a fake clock for the concurrency tests. Sleep registers a
// waiter with deadline now+d and blocks until Advance moves now to or past
// it (nil), or until ctx is done (ctx.Err()). Every field is guarded by mu.
type blockingClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []*clockWaiter
}

type clockWaiter struct {
	deadline time.Time
	done     chan struct{}
}

func newBlockingClock(t0 time.Time) *blockingClock { return &blockingClock{now: t0} }

func (c *blockingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *blockingClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	w := &clockWaiter{deadline: c.now.Add(d), done: make(chan struct{})}
	if !c.now.Before(w.deadline) {
		c.mu.Unlock()
		return nil
	}
	c.waiters = append(c.waiters, w)
	c.mu.Unlock()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		for i, x := range c.waiters {
			if x == w {
				c.waiters = append(c.waiters[:i], c.waiters[i+1:]...)
				break
			}
		}
		c.mu.Unlock()
		return ctx.Err()
	}
}

// Advance moves now by d and releases every waiter whose deadline is reached.
func (c *blockingClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	kept := c.waiters[:0]
	for _, w := range c.waiters {
		if !c.now.Before(w.deadline) {
			close(w.done)
			continue
		}
		kept = append(kept, w)
	}
	c.waiters = kept
}

// Waiters returns the deadlines of the sleeps still blocked, sorted.
func (c *blockingClock) Waiters() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]time.Time, 0, len(c.waiters))
	for _, w := range c.waiters {
		out = append(out, w.deadline)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

// pollUntil polls cond (real time, 1 ms steps, 5 s limit). It only
// synchronises with goroutines; no test waits out a rate limit for real.
func pollUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestBlockingClock(t *testing.T) {
	ck := newBlockingClock(time.Unix(1000, 0))
	done := make(chan error, 1)
	go func() { done <- ck.Sleep(context.Background(), time.Minute) }()
	pollUntil(t, "1 waiter", func() bool { return len(ck.Waiters()) == 1 })
	ck.Advance(59 * time.Second)
	select {
	case <-done:
		t.Fatal("woke before its deadline")
	case <-time.After(10 * time.Millisecond):
	}
	ck.Advance(time.Second)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- ck.Sleep(ctx, time.Minute) }()
	pollUntil(t, "1 waiter", func() bool { return len(ck.Waiters()) == 1 })
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("got %v", err)
	}
	if n := len(ck.Waiters()); n != 0 {
		t.Fatalf("cancelled waiter kept: %d", n)
	}
}
