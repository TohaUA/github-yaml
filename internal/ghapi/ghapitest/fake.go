// Package ghapitest is a GitHub API stand-in for tests of the packages that
// read GitHub through ghapi (export, imports, the new command): a route
// table served by an httptest server.
package ghapitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// Fake serves GET responses from a route table: "path?sorted-query"
// (per_page and page dropped) -> JSON body, {"$status": N} for a status
// with the body {"message": "fixture status"} (or "$message" when given;
// none for 204), or {"$redirect": "<path>"} for a 301 to that path on the same
// server (as GitHub answers for a renamed or transferred repository).
// GraphQL queries (POST /graphql) are keyed
// "graphql <OperationName> <variables as sorted JSON>" -> the "data" object.
// Any other request fails the test: every endpoint the code under test
// reads must be in the fixture.
type Fake struct {
	t      *testing.T
	routes map[string]json.RawMessage
	url    string
	mu     sync.Mutex
	seen   []string
}

// New starts a Fake for routes and returns it with a client on it (token
// "test-token"); opts are passed to ghapi.New.
func New(t *testing.T, routes map[string]json.RawMessage, opts ...ghapi.Option) (*Fake, *ghapi.Client) {
	t.Helper()
	f := &Fake{t: t, routes: routes}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f, ghapi.New(srv.URL, "test-token", opts...)
}

// URL is the fake's base URL, for code that builds its own client (through
// GITHUB_API_URL and ghapi.NewFromEnv).
func (f *Fake) URL() string { return f.url }

func routeKey(u *url.URL) string {
	q := u.Query()
	q.Del("per_page")
	q.Del("page")
	if len(q) == 0 {
		return u.Path
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, k+"="+q.Get(k))
	}
	return u.Path + "?" + strings.Join(parts, "&")
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := routeKey(r.URL)
	if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
		f.graphql(w, r)
		return
	}
	f.mu.Lock()
	f.seen = append(f.seen, r.Method+" "+key)
	f.mu.Unlock()
	if r.Method != http.MethodGet {
		f.t.Errorf("sent %s %s: GitHub reads must only GET (or query GraphQL)", r.Method, key)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, ok := f.routes[key]
	if !ok {
		f.t.Errorf("unexpected request GET %s (not in fixture)", key)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		return
	}
	var st struct {
		Status   int    `json:"$status"`
		Message  string `json:"$message"`
		Redirect string `json:"$redirect"`
	}
	if json.Unmarshal(body, &st) == nil {
		switch {
		case st.Redirect != "":
			w.Header().Set("Location", f.url+st.Redirect)
			w.WriteHeader(http.StatusMovedPermanently)
			return
		case st.Status != 0:
			w.WriteHeader(st.Status)
			if st.Status != http.StatusNoContent {
				msg := st.Message
				if msg == "" {
					msg = "fixture status"
				}
				b, _ := json.Marshal(map[string]string{"message": msg})
				_, _ = w.Write(b)
			}
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

var opName = regexp.MustCompile(`^\s*query\s+([A-Za-z0-9_]+)`)

func (f *Fake) graphql(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.t.Errorf("graphql body: %v", err)
		return
	}
	m := opName.FindStringSubmatch(req.Query)
	if m == nil {
		f.t.Errorf("graphql: not a named query: %q", req.Query)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	vars, _ := json.Marshal(req.Variables)
	key := "graphql " + m[1] + " " + string(vars)
	f.mu.Lock()
	f.seen = append(f.seen, key)
	f.mu.Unlock()
	data, ok := f.routes[key]
	if !ok {
		f.t.Errorf("unexpected GraphQL request %s (not in fixture)", key)
		_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"not in fixture"}]}`))
		return
	}
	_, _ = w.Write([]byte(`{"data":` + string(data) + `}`))
}

// Requested lists the GET requests ("GET <route key>") whose route key
// starts with prefix, in order.
func (f *Fake) Requested(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.seen {
		if strings.HasPrefix(s, "GET "+prefix) {
			out = append(out, s)
		}
	}
	return out
}

// LoadRoutes reads <base>.json, then overlays each <case>/api.json (a null
// value removes a base route; a case without api.json adds nothing). base
// and the cases are paths relative to the test's working directory.
func LoadRoutes(t *testing.T, base string, cases ...string) map[string]json.RawMessage {
	t.Helper()
	routes := map[string]json.RawMessage{}
	files := []string{base + ".json"}
	for _, c := range cases {
		files = append(files, filepath.Join(c, "api.json"))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			if os.IsNotExist(err) && f != files[0] {
				continue
			}
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for k, v := range m {
			if string(v) == "null" {
				delete(routes, k)
				continue
			}
			routes[k] = v
		}
	}
	return routes
}
