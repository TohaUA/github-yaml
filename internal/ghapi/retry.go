package ghapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxTransientAttempts = 10
	transientBase        = 2 * time.Second
	transientCap         = 2 * time.Minute
	secondaryBase        = time.Minute
	secondaryCap         = 15 * time.Minute
)

// classifier decides whether a response is retried. kind names the wait in
// the log ("primary", "secondary", "retry-after", "5xx <code>"). wait is the
// required wait; 0 for "secondary" means the per-request doubling backoff,
// and 5xx kinds always use the per-request transient backoff.
type classifier func(method string, status int, h http.Header, body []byte) (kind string, wait time.Duration, retry bool)

func isTransientKind(kind string) bool { return kind == "network" || strings.HasPrefix(kind, "5xx ") }

// do sends one request under the wait policy. Before every attempt it waits
// on the client's gate. A rate limit blocks the gate (shared by every request
// on it, charged to the budget once); a 5xx or network error backs off for
// this request only. It returns the 2xx response, or the error for the first
// response the classifier declines to retry.
func (c *Client) do(ctx context.Context, method, u string, body []byte, classify classifier) (http.Header, []byte, error) {
	what := method + " " + c.logPath(u)
	var (
		failures      int // 5xx and network failures of this request
		secondaryHits int // secondary limits without a stated wait
		retried       bool
		firstFail     time.Time
	)
	markRetry := func() {
		if !retried {
			retried, firstFail = true, c.now()
		}
	}
	for {
		if err := c.timeWait(ctx, func() error { return c.gate.Wait(ctx) }); err != nil {
			return nil, nil, err
		}
		status, h, raw, err := c.send(ctx, method, u, body)
		var kind string
		var wait time.Duration
		var lastErr error
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			lastErr = fmt.Errorf("github: %s: %w", what, redact(c.shortURLError(err), c.token))
			// A write that failed on the network may have reached GitHub:
			// only reads (GET, GraphQL queries) are sent again.
			if !isNetworkError(err) || (method != http.MethodGet && !c.isGraphQL(u)) {
				return nil, nil, lastErr
			}
			kind = "network"
		default:
			var retry bool
			kind, wait, retry = classify(method, status, h, raw)
			if !retry {
				if status >= 200 && status < 300 {
					if retried {
						c.log("resumed %s after %s", what, round(c.now().Sub(firstFail)))
					}
					return h, raw, nil
				}
				return h, raw, c.statusError(method, u, status, raw)
			}
			lastErr = c.statusError(method, u, status, raw)
		}

		if isTransientKind(kind) {
			failures++
			if failures >= maxTransientAttempts || !c.gate.Budget().addRetry() {
				return nil, nil, lastErr
			}
			d := transientBackoff(failures)
			c.log("transient error (%s) on %s: retrying in %s (attempt %d/%d)", kind, what, round(d), failures, maxTransientAttempts)
			markRetry()
			if err := c.timeWait(ctx, func() error { return c.sleep(ctx, d) }); err != nil {
				return nil, nil, err
			}
			continue
		}

		if kind == "secondary" && wait == 0 {
			secondaryHits++
			wait = secondaryBackoff(secondaryHits)
		}
		if wait > c.maxWait {
			return nil, nil, &WaitTooLongError{Err: lastErr, Wait: wait, Limit: c.maxWait}
		}
		markRetry()
		if err := c.gate.Block(c.now().Add(wait), kind, what); err != nil {
			if errors.Is(err, ErrBudgetSpent) {
				r, w := c.gate.Budget().Stats()
				return nil, nil, &GiveUpError{Err: lastErr, Retries: r, Waited: w}
			}
			return nil, nil, err
		}
	}
}

// send performs one HTTP exchange; it counts the request in ctx's Usage and
// records the token expiry header.
func (c *Client) send(ctx context.Context, method, u string, body []byte) (int, http.Header, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, nil, err
	}
	if c.isGraphQL(u) {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
	} else {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", apiVersion)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if u := usageOf(ctx); u != nil {
		u.requests.Add(1)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	resp.Body.Close()
	if rerr != nil {
		return 0, nil, nil, rerr
	}
	c.recordExpiry(resp.Header)
	return resp.StatusCode, resp.Header, raw, nil
}

// statusError is the error for a non-retried (or given-up) response: a
// *GraphQLError for POST /graphql, an *APIError otherwise. A 401 adds a hint.
func (c *Client) statusError(method, u string, status int, raw []byte) error {
	var err error
	if method == http.MethodPost && c.isGraphQL(u) {
		ge := &GraphQLError{Status: status}
		for _, e := range graphQLErrors(raw) {
			ge.Messages = append(ge.Messages, c.scrub(e.Message))
		}
		if len(ge.Messages) == 0 {
			ge.Messages = []string{c.scrub(message(raw))}
		}
		err = ge
	} else {
		err = &APIError{Status: status, URL: u, Message: c.scrub(message(raw))}
		if method != http.MethodGet {
			err.(*APIError).Method = method
		}
	}
	if status == http.StatusUnauthorized {
		return fmt.Errorf("%w (token rejected; it may be expired or revoked)", err)
	}
	return err
}

type graphQLErr struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func graphQLErrors(raw []byte) []graphQLErr {
	var r struct {
		Errors []graphQLErr `json:"errors"`
	}
	_ = json.Unmarshal(raw, &r)
	return r.Errors
}

// classifyREST is the wait policy for REST responses.
func (c *Client) classifyREST(_ string, status int, h http.Header, body []byte) (string, time.Duration, bool) {
	switch status {
	case http.StatusForbidden, http.StatusTooManyRequests:
		if d, ok := c.retryAfter(h); ok {
			return "retry-after", d, true
		}
		if d, ok := c.primaryReset(h); ok {
			return "primary", d, true
		}
		if isSecondaryText(string(body)) || status == http.StatusTooManyRequests {
			return "secondary", 0, true
		}
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return "5xx " + strconv.Itoa(status), 0, true
	}
	return "", 0, false
}

// classifyGraphQL applies the GraphQL rows (limits reported in "errors" with
// status 200 or 403), then the REST rows for any other non-2xx response.
func (c *Client) classifyGraphQL(method string, status int, h http.Header, body []byte) (string, time.Duration, bool) {
	if method == http.MethodPost && (status == http.StatusOK || status == http.StatusForbidden) {
		if errs := graphQLErrors(body); len(errs) > 0 {
			limited, secondary := h.Get("X-RateLimit-Remaining") == "0", false
			for _, e := range errs {
				limited = limited || e.Type == "RATE_LIMITED"
				secondary = secondary || isSecondaryText(e.Message)
			}
			if limited {
				if d, ok := c.primaryReset(h); ok {
					return "primary", d, true
				}
				return "primary", secondaryBase, true
			}
			if d, ok := c.retryAfter(h); ok {
				return "secondary", d, true
			}
			if secondary {
				return "secondary", 0, true
			}
		}
	}
	if status < 200 || status >= 300 {
		return c.classifyREST(method, status, h, body)
	}
	return "", 0, false
}

// retryAfter reads Retry-After (seconds or an HTTP date); 0 becomes 1 s.
func (c *Client) retryAfter(h http.Header) (time.Duration, bool) {
	v := h.Get("Retry-After")
	if v == "" {
		return 0, false
	}
	if s, err := strconv.Atoi(v); err == nil && s >= 0 {
		return max(time.Duration(s)*time.Second, time.Second), true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(c.now()), time.Second), true
	}
	return 0, false
}

// primaryReset reads X-RateLimit-Remaining: 0 with X-RateLimit-Reset; the
// wait lasts until the reset plus 1 s.
func (c *Client) primaryReset(h http.Header) (time.Duration, bool) {
	if h.Get("X-RateLimit-Remaining") != "0" {
		return 0, false
	}
	s, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return 0, false
	}
	return max(time.Unix(s, 0).Sub(c.now()), 0) + time.Second, true
}

func isSecondaryText(s string) bool {
	return strings.Contains(strings.ToLower(s), "secondary rate limit")
}

// secondaryBackoff is 60 s doubling on each repeat, capped at 15 min.
func secondaryBackoff(n int) time.Duration {
	d := secondaryBase
	for i := 1; i < n && d < secondaryCap; i++ {
		d *= 2
	}
	return min(d, secondaryCap)
}

// transientBackoff is 2 s, 4 s, 8 s … capped at 2 min, with ±20 % jitter.
func transientBackoff(n int) time.Duration {
	d := transientBase
	for i := 1; i < n && d < transientCap; i++ {
		d *= 2
	}
	d = min(d, transientCap)
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}

// isNetworkError reports a transport failure worth retrying: a net.Error,
// an unexpected EOF or a connection reset. The *url.Error wrapper that
// http.Client adds to every failure is looked through first, since it
// satisfies net.Error itself.
func isNetworkError(err error) bool {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET)
}

// logPath is u's path without the base URL or query.
func (c *Client) logPath(u string) string {
	p := strings.TrimPrefix(u, c.base)
	if pu, err := url.Parse(p); err == nil && pu.Path != "" {
		p = pu.Path
	} else if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	if c.short {
		return shortPath(p)
	}
	return p
}

// shortURLError, under WithShortPaths, drops the request URL that
// http.Client's *url.Error carries (`Get "<url>": <cause>` becomes
// `Get: <cause>`, cause still wrapped); otherwise it returns err.
func (c *Client) shortURLError(err error) error {
	var ue *url.Error
	if !c.short || !errors.As(err, &ue) {
		return err
	}
	return fmt.Errorf("%s: %w", ue.Op, ue.Err)
}

// shortPath is p cut after /repos/<owner>/<repo>, /orgs/<org> or
// /users/<user>, else after its first segment; a cut part becomes [...].
func shortPath(p string) string {
	seg := strings.Split(strings.TrimPrefix(p, "/"), "/")
	keep := 1
	switch seg[0] {
	case "repos":
		keep = 3
	case "orgs", "users":
		keep = 2
	}
	if len(seg) <= keep {
		return p
	}
	return "/" + strings.Join(seg[:keep], "/") + "/[...]"
}
