package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/runner"
)

// adoptServer answers /user, the owner listing (/user/repos, and
// /users/example-user/repos for scope public) and GET /repos/example-user/<n>
// for each entry of repos (name -> JSON object); an entry
// {"$status": s, "$message": m} answers status s with GitHub's error body
// for m. Any other path is a 404. A listed name starting with pub is public.
// It returns the requested paths.
func adoptServer(t *testing.T, listing []string, repos map[string]string) func() []string {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path)
		switch {
		case r.URL.Path == "/user":
			fmt.Fprint(w, `{"login":"example-user"}`)
			return
		case r.URL.Path == "/user/repos" || r.URL.Path == "/users/example-user/repos":
			var items []string
			for _, n := range listing {
				vis := "private"
				if strings.HasPrefix(n, "pub") {
					vis = "public"
				}
				size := ""
				if strings.HasPrefix(n, "empty") {
					size = `,"size":0` // GitHub lists an empty repository with size 0
				}
				items = append(items, fmt.Sprintf(`{"name":%q,"owner":{"login":"example-user"},"visibility":%q%s}`, n, vis, size))
			}
			fmt.Fprint(w, "["+strings.Join(items, ",")+"]")
			return
		}
		if n, ok := strings.CutPrefix(r.URL.Path, "/repos/example-user/"); ok {
			if body, ok := repos[n]; ok {
				var e struct {
					S int    `json:"$status"`
					M string `json:"$message"`
				}
				if json.Unmarshal([]byte(body), &e) == nil && e.S != 0 {
					w.WriteHeader(e.S)
					fmt.Fprintf(w, `{"message":%q}`, e.M)
					return
				}
				fmt.Fprint(w, body)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_API_URL", srv.URL)
	return func() []string { return slices.Clone(seen) }
}

func liveRepo(name, owner, vis string) string {
	return fmt.Sprintf(`{"name":%q,"owner":{"login":%q},"visibility":%q}`, name, owner, vis)
}

// adoptLive is what GitHub answers for each name in the table below.
var adoptLive = map[string]string{
	"web":      liveRepo("web", "example-user", "private"),
	"api":      liveRepo("api", "example-user", "private"),
	"existing": liveRepo("existing", "example-user", "private"),
	"Web":      liveRepo("web", "example-user", "private"),
	"foreign":  liveRepo("foreign", "other-user", "private"),
	"pub":      liveRepo("pub", "example-user", "public"),
	"old":      liveRepo("renamed", "example-user", "private"),
}

func TestAdoptNames(t *testing.T) {
	var many, manyListed []string
	for i := range 21 {
		many = append(many, fmt.Sprintf("r%02d", i))
		manyListed = append(manyListed, fmt.Sprintf("m%02d", i))
	}
	for _, tc := range []struct {
		name    string
		files   []string // repos/<f>.yaml that exist
		listing []string // the owner's repositories (for missing)
		arg     string
		code    int
		out     []string
		errs    []string // each must appear on stderr
	}{
		{name: "trim and dedupe (Review Focus 3)", arg: "  web   api \n web\n", code: 0, out: []string{"api", "web"}},
		{name: "shell metacharacters", arg: "a;b", code: 1, errs: []string{`adopt-check: invalid repository name "a;b"`}},
		{name: "path traversal", arg: "../x", code: 1, errs: []string{`adopt-check: invalid repository name "../x"`}},
		{name: "21 names", arg: strings.Join(many, " "), code: 1, errs: []string{"adopt-check: at most 20 names in one run, got 21"}},
		{name: "existing file", files: []string{"existing"}, arg: "existing", code: 1, errs: []string{"adopt-check: existing: repos/existing.yaml already exists"}},
		{name: "case variant of an existing file", files: []string{"web"}, arg: "Web", code: 1, errs: []string{"adopt-check: Web: repos/web.yaml already names it (names compare ignoring case)"}},
		{name: "case variants in the input", arg: "web Web", code: 1, errs: []string{"adopt-check: Web and web name the same repository (names compare ignoring case)"}},
		{name: "foreign owner", arg: "foreign", code: 1, errs: []string{"adopt-check: foreign: GitHub reports owner other-user, not example-user (transferred or redirected)"}},
		{name: "renamed (redirect)", arg: "old", code: 1, errs: []string{"adopt-check: old: GitHub names it renamed (renamed or redirected); pass that name"}},
		{name: "not found", arg: "gone", code: 1, errs: []string{"adopt-check: gone: not found on GitHub"}},
		{name: "public in a private-scope config", arg: "pub", code: 1, errs: []string{"adopt-check: pub: its visibility is public; this config repo manages private repositories (repos.visibility)"}},
		{name: "every refusal is reported", files: []string{"existing"}, arg: "gone a;b existing web", code: 1, errs: []string{
			`invalid repository name "a;b"`, "existing: repos/existing.yaml already exists", "gone: not found on GitHub"}},
		{name: "missing", files: []string{"existing"}, listing: []string{"existing", "web", "api", "pub"}, arg: " missing ", code: 0, out: []string{"api", "web"}},
		{name: "missing with none left", files: []string{"existing"}, listing: []string{"existing"}, arg: "missing", code: 0},
		{name: "missing, case variant listed", files: []string{"web"}, listing: []string{"Web", "api"}, arg: "missing", code: 1, errs: []string{"adopt-check: Web: repos/web.yaml already names it (names compare ignoring case)"}},
		{name: "missing over 20", listing: manyListed, arg: "missing", code: 1, errs: []string{"adopt-check: 21 repositories are missing, at most 20 are adopted in one run; pass names explicitly"}},
		{name: "missing mixed with names", arg: "missing web", code: 1, errs: []string{"adopt-check: missing must be the only word"}},
		{name: "empty", arg: " \n ", code: 2, errs: []string{"adopt-check: --repos is empty"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adoptServer(t, tc.listing, adoptLive)
			files := map[string]string{}
			for _, f := range tc.files {
				files["repos/"+f+".yaml"] = fmt.Sprintf(hdr, "repo") + "visibility: private\n"
			}
			dir := privateUserTree(t, files, "")
			code, out, errs := do("adopt-check", "--dir", dir, "--repos", tc.arg)
			var want string
			if len(tc.out) > 0 {
				want = strings.Join(tc.out, "\n") + "\n"
			}
			if code != tc.code || out != want {
				t.Fatalf("code %d stdout %q stderr %q; want code %d stdout %q", code, out, errs, tc.code, want)
			}
			for _, e := range tc.errs {
				if !strings.Contains(errs, e) {
					t.Errorf("stderr %q lacks %q", errs, e)
				}
			}
			if tc.code == 1 {
				for _, l := range strings.Split(strings.TrimSuffix(errs, "\n"), "\n") {
					if !strings.HasPrefix(l, "adopt-check: ") {
						t.Errorf("stderr line %q lacks the adopt-check: prefix", l)
					}
				}
			}
			if e, _ := os.ReadDir(filepath.Join(dir, "repos")); len(e) != len(tc.files) {
				t.Errorf("repos/ changed: %v", e)
			}
		})
	}
}

// A name that fails a local check is never sent to GitHub.
func TestAdoptNames_InvalidNameNotRequested(t *testing.T) {
	seen := adoptServer(t, nil, adoptLive)
	dir := privateUserTree(t, map[string]string{}, "")
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := ghapi.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adoptNames(context.Background(), c, cfg, dir, "../x web", io.Discard); err == nil {
		t.Fatal("no error")
	}
	for _, p := range seen() {
		if strings.Contains(p, "..") || strings.Contains(p, "%2E") {
			t.Errorf("requested %q", p)
		}
	}
}

// publicUserTree is privateUserTree for a scope-public user config.
func publicUserTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := writeTree(t, files)
	cfg := fmt.Sprintf(hdr, "config") + "owner: example-user\nkind: user\nstate: {mode: git}\nrepos:\n  visibility: public\n"
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Scope public is checked like any other scope (it was refused before
// v0.5.0): one GET per name.
func TestAdoptCheck_PublicScopeAllowed(t *testing.T) {
	seen := adoptServer(t, nil, adoptLive)
	dir := publicUserTree(t, map[string]string{})
	code, out, errs := do("adopt-check", "--dir", dir, "--repos", "pub")
	if code != 0 || out != "pub\n" || errs != "" {
		t.Fatalf("code %d stdout %q stderr %q; want 0 and pub", code, out, errs)
	}
	if s := seen(); !slices.Equal(s, []string{"/repos/example-user/pub"}) {
		t.Errorf("GitHub requests %q; want only /repos/example-user/pub", s)
	}
}

// adoptSentinels is what GitHub answers for names whose refusal in scope
// public must not say what GitHub reported.
var adoptSentinels = map[string]string{
	"priv":    liveRepo("priv", "example-user", "private"),
	"moved":   liveRepo("moved", "sentinel-owner", "public"),
	"renamed": liveRepo("sentinel-renamed", "example-user", "public"),
	"pub":     liveRepo("pub", "example-user", "public"),
	// "nope" is not listed: a 404.
}

// In scope public a private, missing, transferred or renamed repository is
// refused with one text: the log of a public config repo must not tell a
// private repository from a missing one, nor name another owner or name.
func TestAdoptCheck_PublicScopeRefusalsLookAlike(t *testing.T) {
	adoptServer(t, nil, adoptSentinels)
	dir := publicUserTree(t, map[string]string{})
	code, out, errs := do("adopt-check", "--dir", dir, "--repos", "priv nope moved renamed")
	want := "adopt-check: moved: not a public repository of this owner\n" +
		"adopt-check: nope: not a public repository of this owner\n" +
		"adopt-check: priv: not a public repository of this owner\n" +
		"adopt-check: renamed: not a public repository of this owner\n"
	if code != 1 || out != "" || errs != want {
		t.Fatalf("code %d stdout %q stderr %q; want 1 and stderr %q", code, out, errs, want)
	}
	for _, leak := range []string{"private", "sentinel", "visibility"} {
		if strings.Contains(out+errs, leak) {
			t.Errorf("output contains %q: %q", leak, out+errs)
		}
	}
}

// The same four cases in scope private keep their texts.
func TestAdoptCheck_PrivateScopeMessagesUnchanged(t *testing.T) {
	dir := privateUserTree(t, map[string]string{}, "")
	live := maps.Clone(adoptSentinels)
	live["moved"] = liveRepo("moved", "sentinel-owner", "private")
	live["renamed"] = liveRepo("sentinel-renamed", "example-user", "private")
	adoptServer(t, nil, live)
	code, out, errs := do("adopt-check", "--dir", dir, "--repos", "pub nope moved renamed")
	want := "adopt-check: moved: GitHub reports owner sentinel-owner, not example-user (transferred or redirected)\n" +
		"adopt-check: nope: not found on GitHub\n" +
		"adopt-check: pub: its visibility is public; this config repo manages private repositories (repos.visibility)\n" +
		"adopt-check: renamed: GitHub names it sentinel-renamed (renamed or redirected); pass that name\n"
	if code != 1 || out != "" || errs != want {
		t.Fatalf("code %d stdout %q stderr %q; want 1 and stderr %q", code, out, errs, want)
	}
}

// In scope public a failure to ask GitHub prints the HTTP status only, never
// GitHub's message. The command row answers 422: a 5xx is retried for
// minutes (ghapi's transient backoff), so 500 is checked on adoptNames with a
// clock that does not sleep.
func TestAdoptCheck_PublicScopeRuntimeErrorScrubbed(t *testing.T) {
	t.Run("command", func(t *testing.T) {
		adoptServer(t, nil, map[string]string{"x": `{"$status":422,"$message":"SENTINEL_MESSAGE"}`})
		dir := publicUserTree(t, map[string]string{})
		code, out, errs := do("adopt-check", "--dir", dir, "--repos", "x")
		want := "adopt-check: x: cannot check it on GitHub (HTTP 422)\n"
		if code != 2 || out != "" || errs != want {
			t.Fatalf("code %d stdout %q stderr %q; want 2 and stderr %q", code, out, errs, want)
		}
	})

	// fastClient retries without sleeping and logs nothing.
	fastClient := func(base string) *ghapi.Client {
		noSleep := func(context.Context, time.Duration) error { return nil }
		return ghapi.New(base, "tok", ghapi.WithClock(time.Now, noSleep), ghapi.WithLogger(func(string, ...any) {}))
	}
	// failing answers every request 500 with a sentinel message; with
	// listEmpty, the public listing instead names one empty repository.
	failing := func(t *testing.T, listEmpty bool) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/users/example-user/repos" && listEmpty {
				fmt.Fprint(w, `[{"name":"empty-x","owner":{"login":"example-user"},"visibility":"public","size":0}]`)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"SENTINEL_MESSAGE"}`)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for _, tc := range []struct {
		name, arg string
		base      func(t *testing.T) string
		want      string
	}{
		{name: "name", arg: "x", base: func(t *testing.T) string { return failing(t, false) },
			want: "x: cannot check it on GitHub (HTTP 500)"},
		{name: "listing", arg: "missing", base: func(t *testing.T) string { return failing(t, false) },
			want: "repository listing: cannot check it on GitHub (HTTP 500)"},
		{name: "empty probe", arg: "missing", base: func(t *testing.T) string { return failing(t, true) },
			want: "empty-x: cannot check it on GitHub (HTTP 500)"},
		{name: "network", arg: "x", base: func(t *testing.T) string {
			srv := httptest.NewServer(http.NotFoundHandler())
			srv.Close() // nothing listens: a network error, no status
			return srv.URL
		}, want: "x: cannot check it on GitHub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := publicUserTree(t, map[string]string{})
			cfg, err := config.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			c := fastClient(tc.base(t))
			_, err = adoptNames(context.Background(), c, cfg, dir, tc.arg, io.Discard)
			var re adoptRuntimeError
			if err == nil || err.Error() != tc.want || !errors.As(err, &re) {
				t.Fatalf("err %v; want adoptRuntimeError %q", err, tc.want)
			}
		})
	}

	// Scope private keeps GitHub's message (unchanged).
	t.Run("private keeps the message", func(t *testing.T) {
		dir := privateUserTree(t, map[string]string{}, "")
		cfg, err := config.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		c := fastClient(failing(t, false))
		_, err = adoptNames(context.Background(), c, cfg, dir, "x", io.Discard)
		var re adoptRuntimeError
		if err == nil || !strings.Contains(err.Error(), "SENTINEL_MESSAGE") || !errors.As(err, &re) {
			t.Fatalf("err %v; want an adoptRuntimeError with GitHub's message", err)
		}
	})
}

// missing in scope public lists the owner's public repositories
// (/users/<owner>/repos, never /user/repos) and takes the unmanaged ones.
func TestAdoptCheck_PublicScopeMissing(t *testing.T) {
	seen := adoptServer(t, []string{"pub", "pub-two", "web"}, adoptLive)
	dir := publicUserTree(t, map[string]string{"repos/pub-two.yaml": fmt.Sprintf(hdr, "repo") + "visibility: public\n"})
	code, out, errs := do("adopt-check", "--dir", dir, "--repos", "missing")
	if code != 0 || out != "pub\n" || errs != "" {
		t.Fatalf("code %d stdout %q stderr %q; want 0 and only pub", code, out, errs)
	}
	if s := seen(); !slices.Equal(s, []string{"/users/example-user/repos"}) {
		t.Errorf("GitHub requests %q; want only /users/example-user/repos", s)
	}
}

// Usage errors exit 2: no --repos, a stray argument.
func TestAdoptCheck_Usage(t *testing.T) {
	adoptServer(t, nil, adoptLive)
	dir := privateUserTree(t, map[string]string{}, "")
	for _, args := range [][]string{{"adopt-check", "--dir", dir}, {"adopt-check", "--dir", dir, "--repos", "web", "extra"}} {
		if code, out, errs := do(args...); code != 2 || out != "" {
			t.Errorf("%q: code %d stdout %q stderr %q; want exit 2", args, code, out, errs)
		}
	}
}

// workflowServer answers GET /repos/example-user/r/actions/workflows/<file>
// from states: a state string is a 200 with that state, a number is that
// HTTP status. Any other path is a 404. It returns the requested paths.
func workflowServer(t *testing.T, states map[string]any) (string, func() []string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path)
		file, ok := strings.CutPrefix(r.URL.Path, "/repos/example-user/r/actions/workflows/")
		v, found := states[file]
		switch st := v.(type) {
		case string:
			if ok && found {
				fmt.Fprintf(w, `{"path":".github/workflows/%s","state":%q}`, file, st)
				return
			}
		case int:
			w.WriteHeader(st)
			fmt.Fprint(w, `{"message":"no"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string { return slices.Clone(seen) }
}

// watchStates is what GitHub answers for each watched workflow of r.
var watchStates = map[string]any{
	"active.yml":          "active",
	"github-as-code.yml":  "disabled_inactivity",
	"manual.yml":          "disabled_manually",
	"deleted.yml":         "deleted",
	"fork.yml":            "disabled_fork",
	"gone.yml":            http.StatusNotFound,
	"forbidden.yml":       http.StatusForbidden,
	"broken.yml":          http.StatusInternalServerError,
	"unauthenticated.yml": http.StatusUnauthorized,
}

func TestWatchWorkflows(t *testing.T) {
	for _, tc := range []struct {
		file string
		want []string
	}{
		{"active.yml", nil},
		{"github-as-code.yml", []string{"error: workflow r/github-as-code.yml is disabled_inactivity; run: gh workflow enable github-as-code.yml -R example-user/r"}},
		{"manual.yml", []string{"error: workflow r/manual.yml is disabled_manually; run: gh workflow enable manual.yml -R example-user/r"}},
		{"deleted.yml", []string{"error: workflow r/deleted.yml is deleted"}},
		{"fork.yml", []string{"error: workflow r/fork.yml is disabled_fork"}},
		{"gone.yml", []string{"error: workflow r/gone.yml not found or not readable (the token needs Actions: read on r)"}},
		{"forbidden.yml", []string{"error: workflow r/forbidden.yml not found or not readable (the token needs Actions: read on r)"}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			base, seen := workflowServer(t, watchStates)
			cfg := config.Config{Owner: "example-user", CI: config.CI{Watch: []string{"r/" + tc.file}}}
			bad, err := watchWorkflows(context.Background(), ghapi.New(base, "tok"), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(bad, tc.want) {
				t.Errorf("bad %q, want %q", bad, tc.want)
			}
			if want := []string{"/repos/example-user/r/actions/workflows/" + tc.file}; !slices.Equal(seen(), want) {
				t.Errorf("requests %q, want %q", seen(), want)
			}
		})
	}
}

// One GET per entry, in the config's order; every bad workflow is reported.
func TestWatchWorkflows_AllEntries(t *testing.T) {
	base, seen := workflowServer(t, watchStates)
	cfg := config.Config{Owner: "example-user", CI: config.CI{Watch: []string{"r/manual.yml", "r/active.yml", "r/gone.yml"}}}
	bad, err := watchWorkflows(context.Background(), ghapi.New(base, "tok"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) != 2 || !strings.Contains(bad[0], "r/manual.yml") || !strings.Contains(bad[1], "r/gone.yml") {
		t.Errorf("bad %q", bad)
	}
	if len(seen()) != 3 {
		t.Errorf("requests %q, want 3", seen())
	}
}

// A 500 (after the client's retries) is an error, not a finding.
func TestWatchWorkflows_ServerError(t *testing.T) {
	base, _ := workflowServer(t, watchStates)
	noSleep := func(context.Context, time.Duration) error { return nil }
	c := ghapi.New(base, "tok", ghapi.WithClock(time.Now, noSleep), ghapi.WithLogger(func(string, ...any) {}))
	cfg := config.Config{Owner: "example-user", CI: config.CI{Watch: []string{"r/active.yml", "r/broken.yml"}}}
	if bad, err := watchWorkflows(context.Background(), c, cfg); err == nil {
		t.Fatalf("no error; bad %q", bad)
	}
}

// A primary-limit 403 whose reset is past the client's wait cap is a rate
// limit (ghapi.ErrRateLimited), not a missing Actions: read: err, exit 2.
func TestWatchWorkflows_RateLimitPastCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(5*time.Hour).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
	}))
	t.Cleanup(srv.Close)
	c := ghapi.New(srv.URL, "tok", ghapi.WithLogger(func(string, ...any) {}))
	cfg := config.Config{Owner: "example-user", CI: config.CI{Watch: []string{"r/active.yml"}}}
	bad, err := watchWorkflows(context.Background(), c, cfg)
	if !errors.Is(err, ghapi.ErrRateLimited) || bad != nil {
		t.Fatalf("bad %q err %v, want nil and an ErrRateLimited error", bad, err)
	}
}

// The CLI: exit 0 when all watched workflows are active or watch is empty,
// 1 with one error: line per bad workflow on stdout, 2 on another API error.
func TestWatchWorkflowsCommand(t *testing.T) {
	base, _ := workflowServer(t, watchStates)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "tok")
	// No state key: the command only reads GitHub, and the workflow step
	// passes it the token alone.
	t.Setenv(runner.EnvStateKey, "")
	t.Setenv("GITHUB_API_URL", base)
	watch := func(files ...string) string {
		if files == nil {
			return ""
		}
		return "ci:\n  watch: [r/" + strings.Join(files, ", r/") + "]\n"
	}
	for _, tc := range []struct {
		name  string
		files []string
		code  int
		out   string
	}{
		{name: "no watch", code: 0},
		{name: "active", files: []string{"active.yml"}, code: 0},
		{name: "disabled", files: []string{"active.yml", "github-as-code.yml", "gone.yml"}, code: 1,
			out: "error: workflow r/github-as-code.yml is disabled_inactivity; run: gh workflow enable github-as-code.yml -R example-user/r\n" +
				"error: workflow r/gone.yml not found or not readable (the token needs Actions: read on r)\n"},
		{name: "other API error", files: []string{"unauthenticated.yml"}, code: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.files == nil {
				// An empty watch list needs no token and makes no request.
				t.Setenv("GITHUB_TOKEN", "")
				t.Setenv("GITHUB_API_URL", "http://127.0.0.1:1")
			}
			dir := privateUserTree(t, map[string]string{}, watch(tc.files...))
			code, out, errs := do("watch-workflows", "--secrets", "env", "--dir", dir)
			if code != tc.code || out != tc.out {
				t.Fatalf("code %d stdout %q stderr %q; want code %d stdout %q", code, out, errs, tc.code, tc.out)
			}
			if tc.code == 2 && !strings.Contains(errs, "watch-workflows: ") {
				t.Errorf("stderr %q lacks the watch-workflows: prefix", errs)
			}
		})
	}
	if code, _, _ := do("watch-workflows", "--secrets", "env", "--dir", privateUserTree(t, map[string]string{}, ""), "extra"); code != 2 {
		t.Errorf("stray argument: code %d, want 2", code)
	}
	// With a watch list the token is required, and it alone.
	t.Setenv("GITHUB_TOKEN", "")
	code, out, errs := do("watch-workflows", "--secrets", "env", "--dir", privateUserTree(t, map[string]string{}, watch("active.yml")))
	if code != 2 || out != "" || !strings.Contains(errs, "GITHUB_TOKEN") || strings.Contains(errs, runner.EnvStateKey) {
		t.Errorf("no token: code %d stdout %q stderr %q; want 2 and a message naming GITHUB_TOKEN only", code, out, errs)
	}
}

// missing leaves out an empty repository (no first commit): export --repo
// refuses one, so adopting it would fail the whole run. It is named on
// stderr, as unmanaged lists it apart.
func TestAdoptCheck_MissingSkipsEmpty(t *testing.T) {
	live := maps.Clone(adoptLive)
	live["empty-new"] = `{"name":"empty-new","owner":{"login":"example-user"},"visibility":"private","size":0}`
	adoptServer(t, []string{"existing", "web", "empty-new"}, live)
	dir := privateUserTree(t, map[string]string{"repos/existing.yaml": fmt.Sprintf(hdr, "repo") + "visibility: private\n"}, "")
	code, out, errs := do("adopt-check", "--dir", dir, "--repos", "missing")
	if code != 0 || out != "web\n" {
		t.Fatalf("code %d stdout %q stderr %q; want 0 and only web", code, out, errs)
	}
	if !strings.Contains(errs, "adopt-check: empty-new: empty repository, skipped") {
		t.Errorf("stderr %q does not name the skipped empty repository", errs)
	}
}
