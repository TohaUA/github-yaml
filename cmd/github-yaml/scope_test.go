package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/runner"
	"github.com/TohaUA/github-yaml/internal/statestore"
)

// listServer answers every listing path in lists (path?query without
// per_page/page -> JSON array) and records each request.
func listServer(t *testing.T, lists map[string]string) (*ghapi.Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		q.Del("per_page")
		q.Del("page")
		key := r.URL.Path
		if e := q.Encode(); e != "" {
			key += "?" + e
		}
		mu.Lock()
		seen = append(seen, key)
		mu.Unlock()
		body, ok := lists[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return ghapi.New(srv.URL, "tok"), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// Scope public lists /users/{u}/repos?type=owner (a user) or
// /orgs/{o}/repos?type=public (an org), never /user/repos, and keeps only
// repositories GitHub reports as public.
func TestListRepos_PublicScopeUsesUsersEndpoint(t *testing.T) {
	c, seen := listServer(t, map[string]string{
		"/users/example-user/repos?type=owner": `[{"name":"pub","owner":{"login":"example-user"},"visibility":"public"},
			{"name":"odd","owner":{"login":"example-user"},"visibility":"private"},
			{"name":"unknown","owner":{"login":"example-user"}}]`,
		"/orgs/acme-org/repos?type=public": `[{"name":"site","owner":{"login":"acme-org"},"visibility":"public"},
			{"name":"inner","owner":{"login":"acme-org"},"visibility":"internal"}]`,
		"/user/repos?affiliation=owner": `[{"name":"hidden","owner":{"login":"example-user"},"visibility":"private"}]`,
	})
	pub := config.Repos{Visibility: config.ScopePublic}
	got, err := listRepos(context.Background(), c, config.Config{Owner: "example-user", Kind: "user", Repos: pub})
	if err != nil || !slices.Equal(got, []string{"pub"}) {
		t.Fatalf("user: %q, %v", got, err)
	}
	got, err = listRepos(context.Background(), c, config.Config{Owner: "acme-org", Kind: "org", Repos: pub})
	if err != nil || !slices.Equal(got, []string{"site"}) {
		t.Fatalf("org: %q, %v", got, err)
	}
	want := []string{"/users/example-user/repos?type=owner", "/orgs/acme-org/repos?type=public"}
	if s := seen(); !slices.Equal(s, want) {
		t.Fatalf("requests %q, want %q", s, want)
	}
}

// Scope private lists as before and drops what GitHub reports as public;
// scope all keeps everything.
func TestListRepos_PrivateScopeDropsPublic(t *testing.T) {
	c, _ := listServer(t, map[string]string{
		"/user": `{"login":"example-user"}`,
		"/user/repos?affiliation=owner": `[{"name":"pub","owner":{"login":"example-user"},"visibility":"public"},
			{"name":"priv","owner":{"login":"example-user"},"visibility":"private"},
			{"name":"theirs","owner":{"login":"someone-else"},"visibility":"private"}]`,
		"/orgs/acme-org/repos?type=all": `[{"name":"site","owner":{"login":"acme-org"},"visibility":"public"},
			{"name":"inner","owner":{"login":"acme-org"},"visibility":"internal"},
			{"name":"priv","owner":{"login":"acme-org"},"visibility":"private"}]`,
	})
	for _, tc := range []struct {
		kind, owner, scope string
		want               []string
	}{
		{"user", "example-user", config.ScopePrivate, []string{"priv"}},
		{"org", "acme-org", config.ScopePrivate, []string{"inner", "priv"}},
		{"user", "example-user", config.ScopeAll, []string{"pub", "priv"}},
		{"org", "acme-org", "", []string{"site", "inner", "priv"}},
	} {
		cfg := config.Config{Owner: tc.owner, Kind: tc.kind, Repos: config.Repos{Visibility: tc.scope}}
		got, err := listRepos(context.Background(), c, cfg)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s scope %q: %q, %v; want %q", tc.kind, tc.scope, got, err, tc.want)
		}
	}
}

// /user/repos lists the token holder's repositories, so a user config repo
// outside scope public refuses a token of another account (that listing
// would hold none of the owner's repositories and read as clean). The login
// compares ignoring case; scope public lists /users/{u}/repos and needs no
// check.
func TestListRepos_UserKindRefusesOtherAccountsToken(t *testing.T) {
	for _, tc := range []struct {
		login, scope string
		wantErr      bool
	}{
		{"someone-else", config.ScopePrivate, true},
		{"someone-else", config.ScopeAll, true},
		{"Example-User", config.ScopePrivate, false},
		{"someone-else", config.ScopePublic, false},
	} {
		c, seen := listServer(t, map[string]string{
			"/user":                                `{"login":"` + tc.login + `"}`,
			"/user/repos?affiliation=owner":        `[{"name":"theirs","owner":{"login":"someone-else"},"visibility":"private"},{"name":"mine","owner":{"login":"example-user"},"visibility":"private"}]`,
			"/users/example-user/repos?type=owner": `[{"name":"pub","owner":{"login":"example-user"},"visibility":"public"}]`,
		})
		cfg := config.Config{Owner: "example-user", Kind: "user", Repos: config.Repos{Visibility: tc.scope}}
		got, err := listRepos(context.Background(), c, cfg)
		if !tc.wantErr {
			if err != nil || len(got) != 1 {
				t.Errorf("%s/%s: %q, %v", tc.login, tc.scope, got, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "the token belongs to someone-else, not example-user") {
			t.Errorf("%s/%s: %q, err %v; want the token owner refused", tc.login, tc.scope, got, err)
		}
		if s := seen(); slices.Contains(s, "/user/repos?affiliation=owner") {
			t.Errorf("%s/%s: listed %q after the token check failed", tc.login, tc.scope, s)
		}
	}
}

// unmanaged and export --missing refuse another account's token with exit 2
// and write nothing.
func TestUserKind_OtherAccountsTokenRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			fmt.Fprint(w, `{"login":"someone-else"}`)
		case "/user/repos":
			fmt.Fprint(w, `[{"name":"theirs","owner":{"login":"someone-else"},"visibility":"private"}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("GITHUB_API_URL", srv.URL)
	dir := writeTree(t, map[string]string{})
	os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(strings.NewReplacer("kind: org", "kind: user", "acme-org", "jdoe").Replace(cfgBody)), 0o644)
	for _, args := range [][]string{{"unmanaged"}, {"export", "--missing"}, {"export"}} {
		code, out, errs := do(append(args, "--dir", dir)...)
		if code != exitError || !strings.Contains(errs, "the token belongs to someone-else, not jdoe") {
			t.Errorf("%q: code %d stdout %q stderr %q; want exit 2 naming the token owner", args, code, out, errs)
		}
	}
	if e, _ := os.ReadDir(filepath.Join(dir, "repos")); len(e) != 0 {
		t.Errorf("repos/ written: %v", e)
	}
}

// A listing entry without a visibility field falls back to the private
// flag (as preflight does): in scope private, private:false is public and
// dropped; in scope public it is kept.
func TestListRepos_NoVisibilityFallsBackToPrivateFlag(t *testing.T) {
	c, _ := listServer(t, map[string]string{
		"/orgs/acme-org/repos?type=all": `[{"name":"open","owner":{"login":"acme-org"},"private":false},
			{"name":"closed","owner":{"login":"acme-org"},"private":true}]`,
		"/orgs/acme-org/repos?type=public": `[{"name":"open","owner":{"login":"acme-org"},"private":false},
			{"name":"closed","owner":{"login":"acme-org"},"private":true}]`,
	})
	for _, tc := range []struct {
		scope string
		want  []string
	}{
		{config.ScopePrivate, []string{"closed"}},
		{config.ScopePublic, []string{"open"}},
		{config.ScopeAll, []string{"open", "closed"}},
	} {
		cfg := config.Config{Owner: "acme-org", Kind: "org", Repos: config.Repos{Visibility: tc.scope}}
		got, err := listRepos(context.Background(), c, cfg)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("scope %q: %q, %v; want %q", tc.scope, got, err, tc.want)
		}
	}
}

// export --repo's scope check falls back to the private flag too: in scope
// private, a repository GitHub reports only as private:false is refused.
func TestExportInScope_NoVisibilityFallsBackToPrivateFlag(t *testing.T) {
	c, _ := listServer(t, map[string]string{
		"/repos/acme-org/open":   `{"name":"open","private":false}`,
		"/repos/acme-org/closed": `{"name":"closed","private":true}`,
	})
	for _, tc := range []struct {
		scope, repo string
		want        int
	}{
		{config.ScopePrivate, "open", exitError},
		{config.ScopePrivate, "closed", 0},
		{config.ScopePublic, "open", 0},
		{config.ScopePublic, "closed", exitError},
	} {
		var errs strings.Builder
		x := exporter{cfg: config.Config{Owner: "acme-org", Kind: "org", Repos: config.Repos{Visibility: tc.scope}}, c: c, stderr: &errs}
		if got := x.inScope(tc.repo); got != tc.want {
			t.Errorf("scope %q repo %s: code %d, want %d (%s)", tc.scope, tc.repo, got, tc.want, errs.String())
		}
	}
}

// publicGitTree is a user-kind (jdoe) public-scope config repo in state
// mode git, its state in the private repository jdoe/state behind a bare
// file:// remote; it returns the config dir and the bare remote. Git runs
// without the machine's global or system config.
func publicGitTree(t *testing.T, files map[string]string) (dir, bare string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GITHUB_REPOSITORY", "jdoe/cfg")
	t.Setenv("GITHUB_SHA", "0123abc")
	t.Setenv(statestore.EnvStateRepo, "jdoe/state")
	t.Setenv(statestore.EnvStateBranch, "")
	t.Setenv(statestore.EnvStatePath, "")
	t.Setenv(runner.EnvStateKey, "k1:dummy-passphrase-for-scope-tests-0001")
	base := t.TempDir()
	old := statestore.GitHubURL
	statestore.GitHubURL = "file://" + base
	t.Cleanup(func() { statestore.GitHubURL = old })
	bare = filepath.Join(base, "jdoe", "state.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, bare, "init", "--quiet", "--bare", "--initial-branch=main")
	dir = writeTree(t, files)
	cfg := fmt.Sprintf(hdr, "config") + "owner: jdoe\nkind: user\nstate: {mode: git}\nrepos: {visibility: public}\n"
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, bare
}

// publicDemo serves user_base with jdoe/demo public and one webhook (an
// unsupported line), the private state repository, and extra; it returns the
// recorded request keys.
func publicDemo(t *testing.T, extra map[string]string) func() []string {
	t.Helper()
	return publicRepo(t, "demo", extra)
}

// publicRepo is publicDemo for the public repository jdoe/<name>.
func publicRepo(t *testing.T, name string, extra map[string]string) func() []string {
	t.Helper()
	routes := fixtureRoutes(t, "user_base", name)
	repo := "/repos/jdoe/" + name
	var v any
	if err := json.Unmarshal(routes[repo], &v); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(v) // compact, so the replacements below match
	live := strings.NewReplacer(`"private":true`, `"private":false`, `"visibility":"private"`, `"visibility":"public"`,
		`"archived":false`, `"archived":false,"pull_request_creation_policy":"collaborators_only"`).
		Replace(string(b))
	if !strings.Contains(live, `"visibility":"public"`) || !strings.Contains(live, `"pull_request_creation_policy"`) {
		t.Fatalf("fixture not made public: %s", live)
	}
	routes[repo] = json.RawMessage(live)
	routes[repo+"/hooks"] = json.RawMessage(`[{"id":1}]`)
	// A public repository's community settings (export reads all four).
	routes[repo+"/actions/permissions/fork-pr-contributor-approval"] = json.RawMessage(`{"approval_policy":"first_time_contributors"}`)
	routes[repo+"/private-vulnerability-reporting"] = json.RawMessage(`{"enabled":false}`)
	routes["/repos/jdoe/state"] = json.RawMessage(`{"full_name":"jdoe/state","visibility":"private","private":true}`)
	for k, v := range extra {
		routes[k] = json.RawMessage(v)
	}
	srv, _ := serveRoutesSet(t, routes)
	var mu sync.Mutex
	var seen []string
	inner := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		inner.ServeHTTP(w, r)
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// In scope public, export writes unsupported.txt into the state clone
// (.state/<path>/unsupported.txt), never into the config repo, and commits
// and pushes it to the state repository in its own state commit.
func TestPublicScope_UnsupportedGoesToStateRepo(t *testing.T) {
	fakeTofu(t)
	setEngineVersion(t, "v0.1.0")
	dir, bare := publicGitTree(t, map[string]string{})
	publicDemo(t, nil)
	mustExport(t, "--repo", "demo", "--dir", dir)
	if _, err := os.Stat(filepath.Join(dir, "unsupported.txt")); !os.IsNotExist(err) {
		t.Fatalf("unsupported.txt written into the config repo: %v", err)
	}
	const want = "repos/demo: webhooks: 1 (not managed)\n"
	if got := readFile(t, filepath.Join(dir, statestore.Dir, "unsupported.txt")); got != want {
		t.Fatalf(".state/unsupported.txt = %q, want %q", got, want)
	}
	files := gitOut(t, bare, "show", "--name-only", "--format=%s", "tfstate")
	if lines := strings.Split(files, "\n"); lines[0] != "state: unsupported (jdoe/cfg@0123abc)" || !slices.Contains(lines, "unsupported.txt") {
		t.Fatalf("the export's state commit:\n%s", files)
	}
	for _, args := range [][]string{{"plan", "--repo", "demo"}, {"apply", "--repo", "demo"}} {
		if code, out, errs := do(append(args, "--dir", dir)...); code != 0 {
			t.Fatalf("%q: code %d stdout %q stderr %q", args, code, out, errs)
		}
	}
	files = gitOut(t, bare, "show", "--name-only", "--format=%s", "tfstate")
	if lines := strings.Split(files, "\n"); lines[0] != "state: repos/demo (jdoe/cfg@0123abc)" || !slices.Contains(lines, "repos/demo.tfstate") {
		t.Fatalf("the apply's state commit:\n%s", files)
	}
	if got := gitOut(t, bare, "show", "tfstate:unsupported.txt"); got+"\n" != want {
		t.Fatalf("remote unsupported.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "unsupported.txt")); !os.IsNotExist(err) {
		t.Fatalf("unsupported.txt in the config repo after apply: %v", err)
	}
	// --check-unsupported reads the baseline from the state clone.
	if code, out, errs := do("export", "--check-unsupported", "--dir", dir); code != 0 {
		t.Fatalf("check-unsupported: code %d stdout %q stderr %q", code, out, errs)
	}
}

// In scope public, every export that writes the baseline commits and
// pushes it to the state repository, so the state clone is left clean and
// the next run is not refused for uncommitted state: --repo R, a full
// export, and --check-unsupported --update.
func TestPublicScope_ExportPushesBaseline(t *testing.T) {
	fakeTofu(t)
	setEngineVersion(t, "v0.1.0")
	dir, bare := publicGitTree(t, map[string]string{})
	list := map[string]string{"/users/jdoe/repos?type=owner": `[{"name":"demo","owner":{"login":"jdoe"},"visibility":"public","private":false}]`}
	clean := func(step string) {
		t.Helper()
		if st := gitOut(t, filepath.Join(dir, statestore.Dir), "status", "--porcelain"); st != "" {
			t.Fatalf("%s: the state clone is not clean:\n%s", step, st)
		}
	}
	remote := func() string {
		out, err := exec.Command("git", "-C", bare, "show", "tfstate:unsupported.txt").CombinedOutput()
		if err != nil {
			return "<missing: " + strings.TrimSpace(string(out)) + ">"
		}
		return string(out)
	}

	publicDemo(t, list)
	mustExport(t, "--repo", "demo", "--dir", dir)
	clean("export --repo")
	if got := remote(); got != "repos/demo: webhooks: 1 (not managed)\n" {
		t.Fatalf("export --repo: remote unsupported.txt = %q", got)
	}

	list["/repos/jdoe/demo/hooks"] = `[{"id":1},{"id":2}]`
	publicDemo(t, list)
	mustExport(t, "--overwrite", "--dir", dir)
	clean("full export")
	if got := remote(); got != "repos/demo: webhooks: 2 (not managed)\n" {
		t.Fatalf("full export: remote unsupported.txt = %q", got)
	}

	list["/repos/jdoe/demo/hooks"] = `[]`
	publicDemo(t, list)
	mustExport(t, "--check-unsupported", "--update", "--dir", dir)
	clean("--check-unsupported --update")
	if got := remote(); got != "" {
		t.Fatalf("--check-unsupported --update: remote unsupported.txt = %q", got)
	}
	// The next run opens the clone without a refusal.
	if code, out, errs := do("plan", "--repo", "demo", "--dir", dir); code != 0 {
		t.Fatalf("plan after export: code %d stdout %q stderr %q", code, out, errs)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A private repository's name never reaches a public config repo's output:
// unmanaged and export --missing never even fetch it; plan-all with a repo
// file naming it (live private) prints it only in the preflight refusal.
func TestPublicScope_NoPrivateNamesInOutput(t *testing.T) {
	const marker = "zz-private-marker"
	fakeTofu(t)
	setEngineVersion(t, "v0.1.0")
	dir, _ := publicGitTree(t, map[string]string{})
	priv := `{"name":"` + marker + `","owner":{"login":"jdoe"},"visibility":"private","private":true}`
	demo := `{"name":"demo","owner":{"login":"jdoe"},"visibility":"public","private":false}`
	seen := publicDemo(t, map[string]string{
		"/users/jdoe/repos?type=owner":  "[" + demo + "]",
		"/user/repos?affiliation=owner": "[" + demo + "," + priv + "]",
		"/repos/jdoe/" + marker:         priv,
	})
	var all strings.Builder
	for _, args := range [][]string{{"unmanaged"}, {"export", "--missing"}, {"unmanaged"}} {
		code, out, errs := do(append(args, "--dir", dir)...)
		fmt.Fprintf(&all, "%q: code %d\n%s%s", args, code, out, errs)
	}
	if strings.Contains(all.String(), marker) {
		t.Fatalf("a private name in the output:\n%s", all.String())
	}
	if !strings.Contains(all.String(), "missing: demo has no repos/demo.yaml") || !strings.Contains(all.String(), "wrote repos/demo.yaml") {
		t.Fatalf("the test cannot fail; output:\n%s", all.String())
	}
	for _, s := range seen() {
		if strings.HasPrefix(s, "/user/repos") || strings.Contains(s, marker) {
			t.Errorf("requested %s", s)
		}
	}

	// An explicit --repo outside the scope is refused before anything is
	// written, without saying what GitHub reports for it.
	code, out, errs := do("export", "--repo", marker, "--dir", dir)
	if code != 2 || !strings.Contains(errs, "export: repo "+marker+" is not one this config repo manages") ||
		strings.Contains(strings.ReplaceAll(out+errs, marker, ""), "private") {
		t.Fatalf("export --repo out of scope: code %d stdout %q stderr %q", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "repos", marker+".yaml")); !os.IsNotExist(err) {
		t.Fatalf("repos/%s.yaml written: %v", marker, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "repos", marker+".yaml"), []byte(fmt.Sprintf(hdr, "repo")+"visibility: public\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ci := range []string{"", "true"} {
		t.Setenv("CI", ci)
		code, out, errs := do("plan-all", "--dir", dir)
		if code != 2 {
			t.Fatalf("CI=%q plan-all: code %d stdout %q stderr %q", ci, code, out, errs)
		}
		found := false
		for _, l := range strings.Split(out+errs, "\n") {
			if !strings.Contains(l, marker) {
				continue
			}
			if !strings.Contains(l, "preflight: repo "+marker+" is private on GitHub; this config repo manages public repositories") {
				t.Errorf("CI=%q: the name outside the preflight line: %q", ci, l)
			}
			found = true
		}
		if !found {
			t.Fatalf("CI=%q: no preflight refusal:\nstdout %q\nstderr %q", ci, out, errs)
		}
	}
}

// A managed public repository renamed and made private: GitHub answers its
// old name with a 301 to the new one. In scope public no command prints the
// new (private) name: plan-all stops at preflight's scope check, and the
// commands that read the repository without it (export --check,
// --check-unsupported, new) say only that it resolves to a repository that
// is not public.
func TestPublicScope_RenamedPrivateNameNotPrinted(t *testing.T) {
	const marker = "zz-renamed-marker"
	fakeTofu(t)
	setEngineVersion(t, "v0.1.0")
	dir, _ := publicGitTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "visibility: public\n"})
	priv := `{"name":"` + marker + `","full_name":"jdoe/` + marker + `","owner":{"login":"jdoe"},"visibility":"private","private":true}`
	publicDemo(t, map[string]string{
		"/repos/jdoe/demo":      `{"$redirect":"/repos/jdoe/` + marker + `"}`,
		"/repos/jdoe/" + marker: priv,
		"/repos/jdoe/web":       `{"$redirect":"/repos/jdoe/` + marker + `"}`,
		"/users/jdoe":           `{"login":"jdoe"}`,
	})
	var all strings.Builder
	for _, args := range [][]string{{"plan-all"}, {"export", "--check-unsupported"}, {"export", "--check"}, {"new", "--repo", "web"}} {
		code, out, errs := do(append(args, "--dir", dir)...)
		fmt.Fprintf(&all, "%q: code %d\n%s%s", args, code, out, errs)
		if code == 0 {
			t.Errorf("%q: exit 0", args)
		}
	}
	if strings.Contains(all.String(), marker) {
		t.Fatalf("the private name in the output:\n%s", all.String())
	}
	for _, want := range []string{
		"preflight: repo demo is private on GitHub",
		"export: demo: imports: jdoe/demo resolves to a repository that is not public; use task rename or task forget",
		"new: imports: jdoe/web resolves to a repository that is not public; use task rename or task forget",
	} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, all.String())
		}
	}
}
