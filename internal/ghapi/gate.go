package ghapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// Logger writes one log line; format has no trailing newline.
type Logger func(format string, args ...any)

// defaultLogger writes one line to os.Stderr, prefixed "github-yaml: ".
func defaultLogger(format string, args ...any) {
	fmt.Fprint(os.Stderr, "github-yaml: "+fmt.Sprintf(format, args...)+"\n")
}

// DefaultRetryBudget is the wall-clock time one invocation may spend blocked
// on rate limits before it gives up.
const DefaultRetryBudget = 2 * time.Hour

// ErrBudgetSpent is returned when a wait would push a Budget over its limit.
var ErrBudgetSpent = errors.New("ghapi: retry budget spent")

// ErrRateLimited matches every error returned because a rate limit outlasted
// what the client may wait (the wait cap or the retry budget). Such an error
// also unwraps to the 403/429 that asked for the wait, so a caller that maps
// a 403 to "not readable with this token" checks this first.
var ErrRateLimited = errors.New("ghapi: rate limited")

// Budget bounds the waits and retries of one invocation. waited is the
// wall-clock time charged by the gates for their blocks; retries counts every
// retry of every kind. A limit of 0 means fail fast: no wait and no retry.
type Budget struct {
	mu      sync.Mutex
	limit   time.Duration
	retries int
	waited  time.Duration
}

// NewBudget returns a budget of limit.
func NewBudget(limit time.Duration) *Budget { return &Budget{limit: limit} }

// Limit is the budget's limit.
func (b *Budget) Limit() time.Duration { return b.limit }

// Stats reports the retries made and the time charged so far.
func (b *Budget) Stats() (retries int, waited time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.retries, b.waited
}

// tryCharge charges d and counts one retry, unless that would exceed the
// limit (or the limit is 0), in which case it changes nothing.
func (b *Budget) tryCharge(d time.Duration) (retries int, waitedBefore time.Duration, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit == 0 || b.waited+d > b.limit {
		return b.retries, b.waited, false
	}
	waitedBefore = b.waited
	b.waited += d
	b.retries++
	return b.retries, waitedBefore, true
}

// addRetry counts a retry that is not charged to waited (5xx and network
// backoff); it is refused when the limit is 0.
func (b *Budget) addRetry() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit == 0 {
		return false
	}
	b.retries++
	return true
}

// CountRetry counts one retry that blocks no gate and is not charged to
// waited (the runner's stack-level backoff for transient errors). It returns
// false, counting nothing, when the limit is 0 (fail fast).
func (b *Budget) CountRetry() bool { return b.addRetry() }

// GiveUpError is a wait the budget refused. It wraps the error that asked
// for the wait.
type GiveUpError struct {
	Err     error
	Retries int
	Waited  time.Duration
}

func (e *GiveUpError) Error() string {
	return fmt.Sprintf("%v (gave up after %d retries, waited %s)", e.Err, e.Retries, e.Waited.Round(time.Second))
}

func (e *GiveUpError) Unwrap() error { return e.Err }

// Is makes errors.Is(err, ErrBudgetSpent) and errors.Is(err, ErrRateLimited)
// true: the budget only refuses rate-limit waits.
func (e *GiveUpError) Is(target error) bool {
	return target == ErrBudgetSpent || target == ErrRateLimited
}

// WaitTooLongError is a rate limit whose single wait exceeds the client's
// wait cap. It wraps the error that asked for the wait.
type WaitTooLongError struct {
	Err         error
	Wait, Limit time.Duration
}

func (e *WaitTooLongError) Error() string {
	return fmt.Sprintf("%v (rate limited; would wait %s, limit %s)", e.Err, round(e.Wait), e.Limit)
}

func (e *WaitTooLongError) Unwrap() error { return e.Err }

// Is makes errors.Is(err, ErrRateLimited) true.
func (e *WaitTooLongError) Is(target error) bool { return target == ErrRateLimited }

// Gate is a shared block: while it is in force, every request through a
// client on this gate waits before it is sent.
type Gate struct {
	mu           sync.Mutex
	blockedUntil time.Time
	budget       *Budget
	now          func() time.Time
	sleep        func(context.Context, time.Duration) error
	log          Logger
}

// NewGate returns a gate that charges b and uses now, sleep and log.
func NewGate(b *Budget, now func() time.Time, sleep func(context.Context, time.Duration) error, log Logger) *Gate {
	if log == nil {
		log = defaultLogger
	}
	return &Gate{budget: b, now: now, sleep: sleep, log: log}
}

// Budget is the budget the gate charges.
func (g *Gate) Budget() *Budget { return g.budget }

// BlockedUntil is the end of the current (or last) block.
func (g *Gate) BlockedUntil() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.blockedUntil
}

// Block extends the block to until, charging the budget only the part that
// extends it: max(0, until − max(now, blockedUntil)). A caller that only joins
// a block in force is charged nothing. If the charge would exceed the
// budget's limit it returns ErrBudgetSpent and changes nothing. kind and what
// (e.g. "GET /repos/o/r") only go into the log line.
func (g *Gate) Block(until time.Time, kind, what string) error {
	g.mu.Lock()
	now := g.now()
	charge := max(until.Sub(later(now, g.blockedUntil)), 0)
	retries, waited, ok := g.budget.tryCharge(charge)
	if !ok {
		g.mu.Unlock()
		return ErrBudgetSpent
	}
	if until.After(g.blockedUntil) {
		g.blockedUntil = until
	}
	g.mu.Unlock()
	g.log("rate limited (%s) on %s: waiting %s until %sZ (retry %d, waited %s so far)",
		kind, what, round(max(until.Sub(now), 0)), until.UTC().Format("15:04:05"), retries, round(waited))
	return nil
}

// Wait sleeps until the block has passed, re-reading it after each sleep. It
// charges nothing and returns ctx.Err() on cancel.
func (g *Gate) Wait(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		g.mu.Lock()
		until := g.blockedUntil
		g.mu.Unlock()
		d := until.Sub(g.now())
		if d <= 0 {
			return nil
		}
		if err := g.sleep(ctx, d); err != nil {
			return err
		}
	}
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func round(d time.Duration) string { return d.Round(time.Second).String() }
