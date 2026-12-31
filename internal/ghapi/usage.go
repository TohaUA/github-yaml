package ghapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Usage counts what the requests under one context (WithUsage) cost: HTTP
// requests sent, every attempt included, and the time spent waiting on rate
// limits and between retries. It is safe for concurrent use.
type Usage struct {
	requests atomic.Int64
	waited   atomic.Int64
}

// Requests is the number of HTTP requests sent.
func (u *Usage) Requests() int64 { return u.requests.Load() }

// Waited is the time spent waiting.
func (u *Usage) Waited() time.Duration { return time.Duration(u.waited.Load()) }

// AddWait adds d to Waited, for a wait outside the client.
func (u *Usage) AddWait(d time.Duration) { u.waited.Add(int64(d)) }

type usageKey struct{}

// WithUsage returns a context whose requests are counted in u.
func WithUsage(ctx context.Context, u *Usage) context.Context {
	return context.WithValue(ctx, usageKey{}, u)
}

func usageOf(ctx context.Context) *Usage {
	u, _ := ctx.Value(usageKey{}).(*Usage)
	return u
}

// timeWait runs wait and adds the time it took to ctx's Usage.
func (c *Client) timeWait(ctx context.Context, wait func() error) error {
	u := usageOf(ctx)
	if u == nil {
		return wait()
	}
	start := c.now()
	err := wait()
	u.AddWait(c.now().Sub(start))
	return err
}

// Rate is the token's hourly REST budget (`core`).
type Rate struct {
	Limit, Used int
	Reset       time.Time
}

// rateLimitTimeout bounds RateLimit, which only informs.
const rateLimitTimeout = 10 * time.Second

// RateLimit reads the REST budget with GET /rate_limit, which does not count
// against it. It is for reporting only: one attempt, no retry, no wait on
// the gate and nothing charged to the retry budget.
func (c *Client) RateLimit(ctx context.Context) (Rate, error) {
	ctx, cancel := context.WithTimeout(ctx, rateLimitTimeout)
	defer cancel()
	status, _, raw, err := c.send(ctx, http.MethodGet, c.base+"/rate_limit", nil)
	if err != nil {
		return Rate{}, redact(err, c.token)
	}
	if status != http.StatusOK {
		return Rate{}, fmt.Errorf("ghapi: GET /rate_limit: %d", status)
	}
	var body struct {
		Resources struct {
			Core struct {
				Limit, Used int
				Reset       int64
			}
		}
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return Rate{}, fmt.Errorf("ghapi: GET /rate_limit: decode: %w", err)
	}
	core := body.Resources.Core
	if core.Limit <= 0 {
		return Rate{}, errors.New("ghapi: GET /rate_limit: no core limit")
	}
	return Rate{Limit: core.Limit, Used: core.Used, Reset: time.Unix(core.Reset, 0)}, nil
}

// InstallationToken reports whether the token is a GitHub App installation's
// (prefix ghs_), whose budget every token of that installation shares.
func (c *Client) InstallationToken() bool { return strings.HasPrefix(c.token, "ghs_") }
