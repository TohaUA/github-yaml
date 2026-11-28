// Package ghapi is a small read-only GitHub REST client: GET with
// pagination and bounded rate-limit waits. It never writes.
package ghapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBaseURL is the public GitHub API.
	DefaultBaseURL = "https://api.github.com"

	apiVersion     = "2022-11-28"
	maxAttempts    = 4 // one request plus three rate-limit retries
	defaultMaxWait = 2 * time.Minute
	expiryHeader   = "GitHub-Authentication-Token-Expiration"
)

// Client issues GET requests against one GitHub API base URL.
type Client struct {
	base    string
	token   string
	hc      *http.Client
	now     func() time.Time
	sleep   func(context.Context, time.Duration) error
	maxWait time.Duration

	mu     sync.Mutex
	expiry time.Time
	hasExp bool
}

// Option customises New.
type Option func(*Client)

// WithHTTPClient replaces the default http.Client.
func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.hc = hc } }

// WithMaxWait bounds a single rate-limit wait; a longer one is an error.
func WithMaxWait(d time.Duration) Option { return func(c *Client) { c.maxWait = d } }

// WithClock injects the time source and the sleep used for rate-limit waits,
// so tests never sleep for real.
func WithClock(now func() time.Time, sleep func(context.Context, time.Duration) error) Option {
	return func(c *Client) { c.now, c.sleep = now, sleep }
}

// New builds a client for baseURL (no trailing slash needed) and token.
func New(baseURL, token string, opts ...Option) *Client {
	c := &Client{
		base:    strings.TrimRight(baseURL, "/"),
		token:   token,
		hc:      &http.Client{Timeout: 30 * time.Second},
		now:     time.Now,
		sleep:   realSleep,
		maxWait: defaultMaxWait,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// NewFromEnv reads the token from GH_TOKEN, falling back to GITHUB_TOKEN, and
// the base URL from GITHUB_API_URL (set by GitHub Actions; defaults to the
// public API).
func NewFromEnv(opts ...Option) (*Client, error) {
	tok := os.Getenv("GH_TOKEN")
	if tok == "" {
		tok = os.Getenv("GITHUB_TOKEN")
	}
	if tok == "" {
		return nil, errors.New("ghapi: neither GH_TOKEN nor GITHUB_TOKEN is set")
	}
	base := os.Getenv("GITHUB_API_URL")
	if base == "" {
		base = DefaultBaseURL
	}
	return New(base, tok, opts...), nil
}

func realSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// APIError is a non-2xx response.
type APIError struct {
	Status  int
	URL     string
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("github: GET %s: %d %s", e.URL, e.Status, e.Message)
}

// TokenExpiry reports when the token expires, as sent by GitHub in the
// GitHub-Authentication-Token-Expiration header of the latest response that
// carried it. ok is false when GitHub has not sent the header.
func (c *Client) TokenExpiry() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.expiry, c.hasExp
}

// Get performs one GET of path (relative to the base URL, query included) and
// decodes the JSON body into out; out may be nil.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	_, err := c.get(ctx, c.base+path, out)
	return err
}

// GetAll GETs path and every following page (Link rel="next"), decoding each
// page as a JSON array and returning the concatenated elements.
func GetAll[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	var all []T
	next := c.base + path
	for next != "" {
		var page []T
		h, err := c.get(ctx, next, &page)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		next = nextLink(h.Get("Link"))
		if next != "" {
			if err := c.sameHost(next); err != nil {
				return nil, err
			}
		}
	}
	return all, nil
}

var nextRe = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="next"`)

func nextLink(h string) string {
	if m := nextRe.FindStringSubmatch(h); m != nil {
		return m[1]
	}
	return ""
}

// sameHost refuses to send the token to a host other than the configured one.
func (c *Client) sameHost(u string) error {
	a, err1 := url.Parse(u)
	b, err2 := url.Parse(c.base)
	if err1 != nil || err2 != nil || a.Scheme != b.Scheme || a.Host != b.Host {
		return fmt.Errorf("ghapi: refusing to follow pagination link %q outside %s", u, c.base)
	}
	return nil
}

func (c *Client) get(ctx context.Context, u string, out any) (http.Header, error) {
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", apiVersion)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			return nil, err
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if rerr != nil {
			return nil, rerr
		}
		c.recordExpiry(resp.Header)

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if out != nil {
				if err := json.Unmarshal(body, out); err != nil {
					return nil, fmt.Errorf("ghapi: GET %s: decode: %w", u, err)
				}
			}
			return resp.Header, nil
		}

		apiErr := &APIError{Status: resp.StatusCode, URL: u, Message: message(body)}
		if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
			return nil, apiErr
		}
		wait, limited := c.waitFor(resp.Header)
		if !limited || attempt >= maxAttempts {
			return nil, apiErr
		}
		if wait > c.maxWait {
			return nil, fmt.Errorf("%w (rate limited; would wait %s, limit %s)", apiErr, wait.Round(time.Second), c.maxWait)
		}
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// waitFor says how long a 403/429 asks us to wait; limited is false for a
// plain permission error, which is not retried.
func (c *Client) waitFor(h http.Header) (time.Duration, bool) {
	if v := h.Get("Retry-After"); v != "" {
		if s, err := strconv.Atoi(v); err == nil && s >= 0 {
			return time.Duration(s) * time.Second, true
		}
		if t, err := http.ParseTime(v); err == nil {
			return max(t.Sub(c.now()), 0), true
		}
	}
	if h.Get("X-RateLimit-Remaining") == "0" {
		if s, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			return max(time.Unix(s, 0).Sub(c.now()), 0) + time.Second, true
		}
	}
	return 0, false
}

func (c *Client) recordExpiry(h http.Header) {
	v := h.Get(expiryHeader)
	if v == "" {
		return
	}
	t, err := time.Parse("2006-01-02 15:04:05 MST", v)
	if err != nil {
		return
	}
	c.mu.Lock()
	c.expiry, c.hasExp = t, true
	c.mu.Unlock()
}

func message(body []byte) string {
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &m) == nil && m.Message != "" {
		return m.Message
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
