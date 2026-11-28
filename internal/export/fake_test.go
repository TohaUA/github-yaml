package export

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/validate"
)

var update = flag.Bool("update", false, "rewrite golden files")

// fakeGitHub serves GET responses from a route table: "path?sorted-query"
// (per_page and page dropped) -> JSON body, or {"$status": N} for a bodiless
// status. Any other request fails the test: every endpoint the exporter
// reads must be in the fixture.
type fakeGitHub struct {
	t      *testing.T
	routes map[string]json.RawMessage
	mu     sync.Mutex
	seen   []string
}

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

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := routeKey(r.URL)
	f.mu.Lock()
	f.seen = append(f.seen, r.Method+" "+key)
	f.mu.Unlock()
	if r.Method != http.MethodGet {
		f.t.Errorf("exporter sent %s %s: export must only GET", r.Method, key)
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
		Status int `json:"$status"`
	}
	if json.Unmarshal(body, &st) == nil && st.Status != 0 {
		w.WriteHeader(st.Status)
		if st.Status != http.StatusNoContent {
			_, _ = w.Write([]byte(`{"message":"fixture status"}`))
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (f *fakeGitHub) requested(prefix string) []string {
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

// loadRoutes reads testdata/<base>.json, then overlays each
// testdata/<case>/api.json (a null value removes a base route).
func loadRoutes(t *testing.T, base string, cases ...string) map[string]json.RawMessage {
	t.Helper()
	routes := map[string]json.RawMessage{}
	files := []string{filepath.Join("testdata", base+".json")}
	for _, c := range cases {
		files = append(files, filepath.Join("testdata", c, "api.json"))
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

func newFake(t *testing.T, routes map[string]json.RawMessage) (*fakeGitHub, *ghapi.Client) {
	t.Helper()
	f := &fakeGitHub{t: t, routes: routes}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, ghapi.New(srv.URL, "test-token")
}

// golden compares got with testdata/<case>/<name>, or rewrites it with -update.
func golden(t *testing.T, tc, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", tc, filepath.FromSlash(name))
	if *update {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("golden %s: %v (run with -update)", p, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from golden\n--- got ---\n%s\n--- want ---\n%s", p, got, want)
	}
}

func unsupportedText(u []string) []byte {
	if len(u) == 0 {
		return []byte{}
	}
	return []byte(strings.Join(u, "\n") + "\n")
}

const testConfig = `# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/v0.1.0/schema/config.schema.json
owner: %s
kind: %s
backend: {bucket: state, endpoint: "https://s3.example.test", region: main, key_prefix: github/%s}
`

// mustValidate writes files into a fresh config tree and runs validate.Tree.
func mustValidate(t *testing.T, owner, kind string, files map[string][]byte) {
	t.Helper()
	dir := t.TempDir()
	files["github-yaml.yaml"] = []byte(strings.ReplaceAll(strings.Replace(strings.Replace(testConfig, "%s", owner, 1), "%s", kind, 1), "%s", owner))
	for p, b := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	probs, err := validate.TreeOptions(dir, githubyaml.FS, validate.Options{RunningVersion: "v0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range probs {
		t.Errorf("validate: %s (warning=%v)", p, p.Warning)
	}
}

func TestMain(m *testing.M) {
	flag.Parse()
	EngineVersion = "v0.1.0"
	os.Exit(m.Run())
}
