// Package ghapi is a small GitHub client: REST GET with pagination, and
// GraphQL queries (POST /graphql, mutations refused). Rate limits, 5xx and
// network errors are logged, waited out and retried under one shared budget
// (retry.go, gate.go). Its one write path is Do (REST PUT, PATCH, POST and
// DELETE), used only by the API step (internal/apistep) and label-rename.
package ghapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBaseURL is the public GitHub API.
	DefaultBaseURL = "https://api.github.com"

	apiVersion     = "2022-11-28"
	defaultMaxWait = 65 * time.Minute // a primary reset can be up to 1 h away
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
	log     Logger
	gate    *Gate
	short   bool // WithShortPaths

	mu     sync.Mutex
	expiry time.Time
	hasExp bool
}

// Option customises New.
type Option func(*Client)

// WithHTTPClient replaces the default http.Client.
func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.hc = hc } }

// WithMaxWait bounds a single rate-limit wait (default 65 min); a longer one
// is an error at once, without sleeping.
func WithMaxWait(d time.Duration) Option { return func(c *Client) { c.maxWait = d } }

// WithClock injects the time source and the sleep used for rate-limit waits,
// so tests never sleep for real.
func WithClock(now func() time.Time, sleep func(context.Context, time.Duration) error) Option {
	return func(c *Client) { c.now, c.sleep = now, sleep }
}

// WithLogger sets where wait and retry lines go (default: one line to
// os.Stderr, prefixed "github-yaml: ").
func WithLogger(l Logger) Option { return func(c *Client) { c.log = l } }

// WithShortPaths makes wait and retry lines, and the error of a request that
// failed on the network, name a request by its method and the path cut after
// its owner and repository (/repos/o/r/[...]), its org or user
// (/orgs/o/[...]), else its first segment: the rest of a path can name an
// environment, a branch or a hook, which a public run log must not show.
func WithShortPaths() Option { return func(c *Client) { c.short = true } }

// WithGate makes the client wait on, and charge, a gate shared with other
// clients or goroutines.
func WithGate(g *Gate) Option { return func(c *Client) { c.gate = g } }

// Gate is the gate the client waits on.
func (c *Client) Gate() *Gate { return c.gate }

// New builds a client for baseURL (no trailing slash needed) and token.
func New(baseURL, token string, opts ...Option) *Client {
	c := &Client{
		base:    strings.TrimRight(baseURL, "/"),
		token:   token,
		hc:      &http.Client{Timeout: 30 * time.Second},
		now:     time.Now,
		sleep:   realSleep,
		maxWait: defaultMaxWait,
		log:     defaultLogger,
	}
	for _, o := range opts {
		o(c)
	}
	if c.gate == nil {
		c.gate = NewGate(NewBudget(DefaultRetryBudget), c.now, c.sleep, c.log)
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
	return New(envBaseURL(), tok, opts...), nil
}

// NewFromEnvVar builds a client whose token is the environment variable
// name, with NewFromEnv's base URL. ok is false, and the client nil, when
// the variable is unset or empty.
func NewFromEnvVar(name string, opts ...Option) (c *Client, ok bool) {
	tok := os.Getenv(name)
	if tok == "" {
		return nil, false
	}
	return New(envBaseURL(), tok, opts...), true
}

// envBaseURL is GITHUB_API_URL, or the public API when it is unset.
func envBaseURL() string {
	if base := os.Getenv("GITHUB_API_URL"); base != "" {
		return base
	}
	return DefaultBaseURL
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
	Method  string // "" is GET
}

func (e *APIError) Error() string {
	m := e.Method
	if m == "" {
		m = http.MethodGet
	}
	return fmt.Sprintf("github: %s %s: %d %s", m, e.URL, e.Status, e.Message)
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

// Do sends one REST write: method PUT, PATCH, POST or DELETE on path
// (relative to the base URL), with body JSON-encoded when it is not nil, and
// decodes a non-empty 2xx body into out (out may be nil). It waits on the
// same gate and charges the same budget as Get, under the same wait policy:
// rate limits (429, secondary limits, and primary limits, which GitHub
// answers before doing anything) and 5xx responses are waited out and
// retried. A network error is not retried, since the write may have reached
// GitHub, and a 2xx is never sent again. GET and POST /graphql are refused
// without a request (use Get and GraphQL).
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	switch method {
	case http.MethodPut, http.MethodPatch, http.MethodPost, http.MethodDelete:
	default:
		return fmt.Errorf("ghapi: Do sends PUT, PATCH, POST or DELETE, not %q", method)
	}
	u := c.base + path
	if c.isGraphQL(u) {
		return errors.New("ghapi: Do does not send GraphQL; use GraphQL (queries only)")
	}
	var raw []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("ghapi: %s %s: encode: %w", method, path, err)
		}
		raw = b
	}
	_, resp, err := c.do(ctx, method, u, raw, c.classifyREST)
	if err != nil {
		return err
	}
	if out != nil && len(bytes.TrimSpace(resp)) > 0 {
		if err := json.Unmarshal(resp, out); err != nil {
			return fmt.Errorf("ghapi: %s %s: decode: %w", method, path, err)
		}
	}
	return nil
}

// isGraphQL reports the GraphQL endpoint of the client's base URL.
func (c *Client) isGraphQL(u string) bool { return u == c.base+"/graphql" }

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
	h, body, err := c.do(ctx, http.MethodGet, u, nil, c.classifyREST)
	if err != nil {
		return nil, err
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return nil, fmt.Errorf("ghapi: GET %s: decode: %w", u, err)
		}
	}
	return h, nil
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

// GraphQLError is a GraphQL request that failed: a non-2xx response or a
// response with "errors". It never carries the token or request headers.
type GraphQLError struct {
	Status   int
	Messages []string
}

func (e *GraphQLError) Error() string {
	if len(e.Messages) == 0 {
		return fmt.Sprintf("github: POST /graphql: %d", e.Status)
	}
	return fmt.Sprintf("github: POST /graphql: %d %s", e.Status, strings.Join(e.Messages, "; "))
}

// isMutation reports whether checkReadOnly refuses query.
func isMutation(query string) bool { return checkReadOnly(query) != nil }

// checkReadOnly fails when any top-level definition of query (outside
// braces, strings and # comments) is a mutation or subscription operation,
// e.g. the second definition of `fragment F on X { a } mutation { b }`. It
// fails closed: a query it cannot tokenise (an unterminated "…" or """…"""
// string, a line break inside "…", unbalanced braces) is refused as well.
// Inside a block string `\"""` is an escaped quote triple, not the end.
func checkReadOnly(query string) error {
	unparsable := func(why string) error {
		return fmt.Errorf("ghapi: refusing a GraphQL query the read-only guard cannot parse (%s); this client only runs queries, never a mutation", why)
	}
	isName := func(c byte) bool {
		return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
	}
	depth := 0
	for i := 0; i < len(query); {
		c := query[i]
		switch {
		case c == '#':
			for i < len(query) && query[i] != '\n' && query[i] != '\r' {
				i++
			}
		case strings.HasPrefix(query[i:], `"""`):
			j := i + 3
			for {
				if j >= len(query) {
					return unparsable("unterminated block string")
				}
				if strings.HasPrefix(query[j:], `\"""`) {
					j += 4
					continue
				}
				if strings.HasPrefix(query[j:], `"""`) {
					break
				}
				j++
			}
			i = j + 3
		case c == '"':
			j := i + 1
			for {
				if j >= len(query) || query[j] == '\n' || query[j] == '\r' {
					return unparsable("unterminated string")
				}
				if query[j] == '\\' {
					j += 2
					continue
				}
				if query[j] == '"' {
					break
				}
				j++
			}
			i = j + 1
		case c == '{':
			depth++
			i++
		case c == '}':
			depth--
			if depth < 0 {
				return unparsable("unbalanced braces")
			}
			i++
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			j := i
			for j < len(query) && isName(query[j]) {
				j++
			}
			word := query[i:j]
			if depth == 0 && (i == 0 || query[i-1] != '$') && (word == "mutation" || word == "subscription") {
				return errors.New("ghapi: refusing a GraphQL mutation; this client is read-only")
			}
			i = j
		default:
			i++
		}
	}
	if depth != 0 {
		return unparsable("unbalanced braces")
	}
	return nil
}

// GraphQL runs one read-only GraphQL query (POST {base}/graphql with
// {query, variables}) and decodes its "data" into out. A query that holds a
// mutation or subscription operation, or that the guard cannot parse, is
// refused without a request (checkReadOnly).
func (c *Client) GraphQL(ctx context.Context, query string, variables map[string]any, out any) error {
	if err := checkReadOnly(query); err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	_, raw, err := c.do(ctx, http.MethodPost, c.base+"/graphql", body, c.classifyGraphQL)
	if err != nil {
		return err
	}
	var r struct {
		Data json.RawMessage `json:"data"`
	}
	_ = json.Unmarshal(raw, &r)
	if len(graphQLErrors(raw)) > 0 {
		// A 2xx with "errors" that the classifier did not retry. do returns
		// only 2xx responses, and GitHub answers GraphQL with 200.
		return c.statusError(http.MethodPost, c.base+"/graphql", http.StatusOK, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(r.Data, out); err != nil {
		return fmt.Errorf("github: POST /graphql: decode: %w", err)
	}
	return nil
}

// scrub removes the token from text that goes into an error.
func (c *Client) scrub(s string) string {
	if c.token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.token, "[token]")
}

// redact removes the token from a transport error's text.
func redact(err error, token string) error {
	if token == "" || !strings.Contains(err.Error(), token) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), token, "[token]"))
}
