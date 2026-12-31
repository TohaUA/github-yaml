package runner

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

// dependabotFake answers jdoe/demo's Dependabot endpoints (the file, the
// proposal branch, the comparison and the pull request) and records the
// Authorization header of each request to them.
type dependabotFake struct {
	mu      sync.Mutex
	auth    map[string][]string // "<method> <path>" -> Authorization values
	branch  bool                // the proposal branch exists
	content string              // the file on the proposal branch
	pulls   int
}

func (f *dependabotFake) install(e *env) {
	const base = "/repos/jdoe/demo/"
	e.gh.mu.Lock()
	defer e.gh.mu.Unlock()
	e.gh.handle = func(w http.ResponseWriter, r *http.Request) bool {
		rest, ok := strings.CutPrefix(r.URL.Path, base)
		if !ok {
			return false
		}
		head, _, _ := strings.Cut(rest, "/")
		if !slices.Contains([]string{"contents", "git", "compare", "pulls"}, head) {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.auth == nil {
			f.auth = map[string][]string{}
		}
		k := r.Method + " " + r.URL.Path
		f.auth[k] = append(f.auth[k], r.Header.Get("Authorization"))
		notFound := func() {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
		switch {
		case r.Method == http.MethodGet && rest == "contents/.github/dependabot.yml" && r.URL.Query().Get("ref") != "" && f.content != "":
			fmt.Fprintf(w, `{"sha":"f1","encoding":"base64","content":%q}`, f.content)
		case r.Method == http.MethodGet && head == "contents":
			notFound()
		case r.Method == http.MethodPut && rest == "contents/.github/dependabot.yml":
			f.content = base64.StdEncoding.EncodeToString([]byte("x"))
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodGet && rest == "git/ref/heads/main":
			fmt.Fprint(w, `{"object":{"sha":"b1"}}`)
		case r.Method == http.MethodGet && strings.HasPrefix(rest, "git/ref/heads/"):
			if !f.branch {
				notFound()
				break
			}
			fmt.Fprint(w, `{"object":{"sha":"b1"}}`)
		case r.Method == http.MethodPost && rest == "git/refs":
			f.branch = true
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodGet && head == "compare":
			fmt.Fprint(w, `{"status":"ahead","files":[{"filename":".github/dependabot.yml","status":"added"}]}`)
		case r.Method == http.MethodGet && rest == "pulls":
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodPost && rest == "pulls":
			f.pulls++
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return true
	}
}

func (f *dependabotFake) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = nil
}

// tokens is the sorted set of Authorization values the fake saw.
func (f *dependabotFake) tokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, vs := range f.auth {
		for _, v := range vs {
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	slices.Sort(out)
	return out
}

const (
	dependabotRepo   = "@repo description: d\nlabels: {}\ndependabot:\n  ecosystems: [gomod]\n"
	dependabotPolicy = "@dependabot-policy ecosystems:\n  gomod:\n    - directory: /\n      schedule: {interval: weekly}\n"
)

// With GITHUB_YAML_DEPENDABOT_TOKEN set, plan-all inspects the Dependabot
// file and apply-all proposes it with that token alone. Without it, the
// invocation's token does both.
func TestDependabotToken(t *testing.T) {
	for _, tc := range []struct{ name, token, want string }{
		{"separate token", "dep-token", "Bearer dep-token"},
		{"unset", "", "Bearer gh-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			t.Setenv(EnvDependabotToken, tc.token)
			f := &dependabotFake{}
			liveRepo(e, "jdoe", "demo")
			e.gh.routes["/repos/jdoe/demo"] = `{"name":"demo","full_name":"jdoe/demo","owner":{"login":"jdoe"},"default_branch":"main","visibility":"public","allow_squash_merge":true}`
			f.install(e)
			cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": dependabotRepo, "dependabot-policy.yaml": dependabotPolicy})
			res, err := PlanAll(cfg, 1, DefaultOptions())
			if err != nil {
				t.Fatal(err)
			}
			everyRequestCounted(t, e)
			if r := res[RepoStack("demo")]; !slices.Contains(r.APIChanges, "dependabot.file") {
				t.Fatalf("demo result %+v", r)
			}
			// Preflight's label warning reads the file of every repository,
			// opted in or not, so it keeps the invocation's token.
			if got := f.tokens(); !slices.Contains(got, tc.want) || len(got) > 1 && tc.token == "" {
				t.Fatalf("plan read the Dependabot file with %q, want %q", got, tc.want)
			}
			f.reset()
			if err := ApplyAll(cfg, DefaultOptions()); err != nil {
				t.Fatal(err)
			}
			if f.pulls != 1 {
				t.Fatalf("pull requests opened: %d, want 1", f.pulls)
			}
			if got := f.tokens(); !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("apply wrote the Dependabot file with %q, want only %q", got, tc.want)
			}
		})
	}
}

// The Dependabot token never reaches an OpenTofu child.
func TestDependabotToken_NotInChildEnv(t *testing.T) {
	t.Setenv(EnvDependabotToken, "dep-token")
	e := &engine{}
	for _, env := range [][]string{e.childEnv(t.TempDir()), credentialFreeEnv()} {
		for _, kv := range env {
			if strings.HasPrefix(kv, EnvDependabotToken+"=") {
				t.Fatalf("%s is in a child environment", EnvDependabotToken)
			}
		}
	}
}
