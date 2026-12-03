package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/TohaUA/github-yaml/internal/statestore"
)

// fixtureServer serves internal/export/testdata/<base>.json (route key = path
// plus the query without per_page/page), 404 for anything else.
func fixtureServer(t *testing.T, base string, extra map[string]string) *httptest.Server {
	t.Helper()
	routes := fixtureRoutes(t, base, "")
	for k, v := range extra {
		routes[k] = json.RawMessage(v)
	}
	return serveRoutes(t, routes)
}

// fixtureRoutes reads internal/export/testdata/<base>.json; with repo set,
// every "demo" in the file becomes repo, so one base serves many repos.
func fixtureRoutes(t *testing.T, base, repo string) map[string]json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "export", "testdata", base+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if repo != "" {
		b = []byte(strings.ReplaceAll(string(b), "demo", repo))
	}
	routes := map[string]json.RawMessage{}
	if err := json.Unmarshal(b, &routes); err != nil {
		t.Fatal(err)
	}
	return routes
}

// orgAndRepos serves org_base plus repo_base once per repo (the org listing
// names them all), with extra routes on top. The handler reads routes at
// request time, so a test may change them between commands.
func orgAndRepos(t *testing.T, extra map[string]string, repos ...string) (set func(path, body string)) {
	t.Helper()
	routes := fixtureRoutes(t, "org_base", "")
	var list []string
	for _, r := range repos {
		for k, v := range fixtureRoutes(t, "repo_base", r) {
			routes[k] = v
		}
		list = append(list, fmt.Sprintf(`{"name":%q,"owner":{"login":"acme-org"}}`, r))
	}
	routes["/orgs/acme-org/repos?type=all"] = json.RawMessage("[" + strings.Join(list, ",") + "]")
	for k, v := range extra {
		routes[k] = json.RawMessage(v)
	}
	_, set = serveRoutesSet(t, routes)
	return set
}

func serveRoutes(t *testing.T, routes map[string]json.RawMessage) *httptest.Server {
	t.Helper()
	srv, _ := serveRoutesSet(t, routes)
	return srv
}

// serveRoutesSet is serveRoutes plus a setter that changes a route between
// requests under the handler's lock.
func serveRoutesSet(t *testing.T, routes map[string]json.RawMessage) (*httptest.Server, func(path, body string)) {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			name := strings.Fields(strings.NewReplacer("(", " ", "{", " ").Replace(req.Query))[1]
			vars, _ := json.Marshal(req.Variables)
			data, ok := routes["graphql "+name+" "+string(vars)]
			if !ok {
				t.Errorf("unexpected GraphQL %s %s", name, vars)
				data = json.RawMessage("null")
			}
			fmt.Fprintf(w, `{"data":%s}`, data)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("%s %s: export must only GET", r.Method, r.URL)
		}
		q := r.URL.Query()
		q.Del("per_page")
		q.Del("page")
		key := r.URL.Path
		if e := q.Encode(); e != "" {
			key += "?" + e
		}
		body, ok := routes[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		if strings.Contains(string(body), `"$status"`) {
			var st struct {
				S int `json:"$status"`
			}
			_ = json.Unmarshal(body, &st)
			w.WriteHeader(st.S)
			return
		}
		// {"$redirect": path}: a 301 to path on this server, as GitHub
		// answers a renamed or transferred repository's old name.
		if strings.Contains(string(body), `"$redirect"`) {
			var rd struct {
				To string `json:"$redirect"`
			}
			_ = json.Unmarshal(body, &rd)
			w.Header().Set("Location", "http://"+r.Host+rd.To)
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("GITHUB_API_URL", srv.URL)
	return srv, func(path, body string) {
		mu.Lock()
		defer mu.Unlock()
		routes[path] = json.RawMessage(body)
	}
}

func setEngineVersion(t *testing.T, v string) {
	t.Helper()
	prev := engineVersion
	engineVersion = func() string { return v }
	t.Cleanup(func() { engineVersion = prev })
}

func TestExportCommandRepo(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	fixtureServer(t, "repo_base", map[string]string{"/repos/acme-org/demo/hooks": `[{"id":1}]`})
	dir := writeTree(t, map[string]string{})
	code, out, errs := do("export", "--repo", "demo", "--dir", dir)
	if code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	y, err := os.ReadFile(filepath.Join(dir, "repos", "demo.yaml"))
	if err != nil || !strings.HasPrefix(string(y), "# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/v0.1.0/schema/repo.schema.json\n") {
		t.Fatalf("repos/demo.yaml: %v\n%s", err, y)
	}
	// Import IDs are resolved at plan time; export writes no imports/.
	if _, err := os.Stat(filepath.Join(dir, "imports")); !os.IsNotExist(err) {
		t.Errorf("export wrote imports/: %v", err)
	}
	if strings.Contains(out, "imports/") {
		t.Errorf("export reports an imports/ write: %q", out)
	}
	if !strings.Contains(out, "unsupported: demo: webhooks: 1") {
		t.Errorf("unsupported not printed: %q", out)
	}
	if code, out, _ := do("validate", "--dir", dir); code != 0 {
		t.Errorf("exported tree does not validate: %s", out)
	}
}

func TestExportCommandAllRepos(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	fixtureServer(t, "repo_base", map[string]string{"/orgs/acme-org/repos?type=all": `[{"name":"demo","owner":{"login":"acme-org"}}]`})
	dir := writeTree(t, map[string]string{})
	if code, out, errs := do("export", "--dir", dir); code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "repos", "demo.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestExportCommandOrg(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	fixtureServer(t, "org_base", nil)
	dir := writeTree(t, map[string]string{})
	if code, _, errs := do("export", "--org", "--dir", dir); code != 2 || !strings.Contains(errs, "--protected-admins") {
		t.Fatalf("without --protected-admins and org/org.yaml: code %d err %q", code, errs)
	}
	code, out, errs := do("export", "--org", "--protected-admins", "Admin1", "--dir", dir)
	if code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	for _, f := range []string{"org/org.yaml", "org/members.yaml", "org/teams.yaml", "org/runner-groups.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(f))); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "imports")); !os.IsNotExist(err) {
		t.Errorf("export wrote imports/: %v", err)
	}
	if code, out, _ := do("validate", "--dir", dir); code != 0 {
		t.Errorf("exported tree does not validate: %s", out)
	}
}

func TestInitCommand(t *testing.T) {
	setEngineVersion(t, "(devel)")
	dir := filepath.Join(t.TempDir(), "cfg")
	args := []string{"init", "--dir", dir, "--owner", "acme-org", "--kind", "org", "--state", "s3", "--bucket", "state",
		"--endpoint", "https://s3.example.test", "--region", "main", "--key-prefix", "github/acme-org"}
	code, _, errs := do(args...)
	if code != 2 || !strings.Contains(errs, "--engine-version") {
		t.Fatalf("devel build without --engine-version: code %d err %q", code, errs)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("refused init still created the directory")
	}
	if code, _, errs := do("init", "--dir", dir, "--owner", "acme-org"); code != 2 || !strings.Contains(errs, "--kind") {
		t.Fatalf("missing flags: code %d err %q", code, errs)
	}
	// s3 needs the backend flags; git (the default) needs none and refuses them.
	if code, _, errs := do("init", "--dir", dir, "--owner", "acme-org", "--kind", "org", "--state", "s3"); code != 2 || !strings.Contains(errs, "--bucket") {
		t.Fatalf("s3 without bucket: code %d err %q", code, errs)
	}
	if code, _, errs := do("init", "--dir", dir, "--owner", "acme-org", "--kind", "org", "--visibility", "public", "--engine-version", "x"); code != 2 || !strings.Contains(errs, "vX.Y.Z") {
		t.Fatalf("git without bucket: code %d err %q (want the engine-version error, past the flag checks)", code, errs)
	}
	if code, _, errs := do("init", "--dir", dir, "--owner", "acme-org", "--kind", "org", "--bucket", "state", "--engine-version", "v0.1.0"); code != 2 || !strings.Contains(errs, "only for --state s3") {
		t.Fatalf("git with bucket: code %d err %q", code, errs)
	}
}

// placeholderSHA stands in for the engine commit a caller pins.
const placeholderSHA = "0123456789abcdef0123456789abcdef01234567"

// setResolveEngineSHA swaps the engine commit resolver, like
// setEngineVersion swaps the build version, so no test asks the Go proxy or
// GitHub.
func setResolveEngineSHA(t *testing.T, f func(string) (string, error)) {
	t.Helper()
	prev := resolveEngineSHA
	resolveEngineSHA = f
	t.Cleanup(func() { resolveEngineSHA = prev })
}

// A public-scope config repo runs CI on GitHub-hosted runners only: init
// refuses a scale-set runner there, with every other flag present, so the
// exit comes from the runner rule.
func TestInit_RefusesHostedOnlyRunnerViolation(t *testing.T) {
	setResolveEngineSHA(t, func(string) (string, error) { return placeholderSHA, nil })
	dir := filepath.Join(t.TempDir(), "d")
	code, _, errs := do("init", "--dir", dir, "--owner", "example-user", "--kind", "user", "--state", "git",
		"--visibility", "public", "--runner", "example-runner-set", "--engine-version", "v0.1.0")
	if code != 2 || !strings.Contains(errs, "GitHub-hosted") {
		t.Fatalf("code %d err %q, want 2 and the GitHub-hosted rule", code, errs)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("refused init created the directory")
	}
	// ubuntu-slim is refused in every scope: its jobs end after 15 minutes.
	for _, scope := range []string{"public", "private", "all"} {
		code, _, errs := do("init", "--dir", dir, "--owner", "example-user", "--kind", "user", "--state", "git",
			"--visibility", scope, "--runner", "ubuntu-slim", "--engine-version", "v0.1.0")
		if code != 2 || !strings.Contains(errs, "init: --runner: ci.runner ubuntu-slim") || !strings.Contains(errs, "15 minutes") {
			t.Errorf("scope %s with ubuntu-slim: code %d err %q", scope, code, errs)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("scope %s: refused init created the directory", scope)
		}
	}
	// An org has CI only in state git outside scope public.
	for name, extra := range map[string][]string{
		"org s3":         {"--state", "s3", "--bucket", "b", "--endpoint", "https://s3.example.test", "--region", "main", "--key-prefix", "github/acme-org"},
		"org git public": {"--state", "git", "--visibility", "public"},
	} {
		argv := append([]string{"init", "--dir", dir, "--owner", "acme-org", "--kind", "org", "--runner", "ubuntu-latest", "--engine-version", "v0.1.0"}, extra...)
		if code, _, errs := do(argv...); code != 2 || !strings.Contains(errs, "--runner is only for") {
			t.Errorf("%s with --runner: code %d err %q", name, code, errs)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s: refused init created the directory", name)
		}
	}
}

// cmdInit resolves the caller pin through the resolveEngineSHA seam, with
// the version it pins, before it runs go or writes anything.
func TestInitCommand_ResolvesEngineSHA(t *testing.T) {
	var asked []string
	setResolveEngineSHA(t, func(v string) (string, error) {
		asked = append(asked, v)
		return "", fmt.Errorf("refusing to guess the engine commit for %s", v)
	})
	dir := filepath.Join(t.TempDir(), "d")
	code, _, errs := do("init", "--dir", dir, "--owner", "example-user", "--kind", "user", "--visibility", "private",
		"--runner", "example-runner-set", "--engine-version", "v0.3.0")
	if code != 2 || !strings.Contains(errs, "refusing to guess") {
		t.Fatalf("code %d err %q, want 2 and the resolver's error", code, errs)
	}
	if len(asked) != 1 || asked[0] != "v0.3.0" {
		t.Errorf("resolver asked for %v, want [v0.3.0]", asked)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("init created the directory although the pin did not resolve")
	}
}

func TestUpgradeCommand(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	old := strings.Replace(hdr, "/main/", "/v0.0.9/", 1)
	dir := writeTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(old, "repo") + "description: ok\n"})
	// writeTree's github-yaml.yaml has a main header; make it agree.
	cfg := filepath.Join(dir, "github-yaml.yaml")
	b, _ := os.ReadFile(cfg)
	os.WriteFile(cfg, []byte(strings.Replace(string(b), "/main/", "/v0.0.9/", 1)), 0o644)

	code, out, errs := do("upgrade", "--dir", dir)
	if code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "repos", "demo.yaml"))
	if !strings.Contains(string(got), "/v0.1.0/schema/repo.schema.json") {
		t.Errorf("header not rewritten:\n%s", got)
	}
	if !strings.Contains(out, "repos/demo.yaml") {
		t.Errorf("changed files not printed: %q", out)
	}

	setEngineVersion(t, "(devel)")
	if code, _, errs := do("upgrade", "--dir", dir); code != 2 || !strings.Contains(errs, "version") {
		t.Errorf("devel upgrade: code %d err %q", code, errs)
	}
}

// copyTree copies the files under src into a new temp dir.
func copyTree(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		return os.WriteFile(full, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// A release candidate upgrades a v0.2.6 config repo offline (the resolver
// seam stands in for the proxy, before the RC tag exists): the callers pin
// the RC, README.md.patch is written, and a hand edit then gives .new and
// exit 1.
func TestCmdUpgrade_RCVersion(t *testing.T) {
	setEngineVersion(t, "v0.3.0-rc.1")
	var asked []string
	setResolveEngineSHA(t, func(v string) (string, error) {
		asked = append(asked, v)
		return placeholderSHA, nil
	})
	dir := copyTree(t, filepath.Join("..", "..", "internal", "scaffold", "testdata", "v0.2.6", "private"))
	code, out, errs := do("upgrade", "--dir", dir)
	if code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	if len(asked) == 0 || asked[0] != "v0.3.0-rc.1" {
		t.Errorf("resolver asked for %v, want v0.3.0-rc.1", asked)
	}
	for _, f := range []string{".github/workflows/github-as-code.yml", ".github/workflows/rotate-state-key.yml", ".github/workflows/adopt.yml"} {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "@"+placeholderSHA+" # v0.3.0-rc.1\n") {
			t.Errorf("%s does not pin the RC:\n%s", f, b)
		}
		if !strings.Contains(out, "updated "+f+"\n") {
			t.Errorf("out does not report %s: %q", f, out)
		}
	}
	if strings.Count(out, "updated github-yaml.yaml\n") != 1 {
		t.Errorf("github-yaml.yaml not reported exactly once: %q", out)
	}
	// README.md.patch is written only when the README template changed
	// since v0.2.6 (scaffold's TestUpgrade_ReadmePatch covers the patch);
	// either way the message and the file go together.
	reported := strings.Contains(out, "wrote README.md.patch: apply it with git apply README.md.patch (README.md is not managed), then delete it\n")
	if _, err := os.Stat(filepath.Join(dir, "README.md.patch")); (err == nil) != reported {
		t.Errorf("README.md.patch reported %v, stat %v", reported, err)
	}

	// A second run changes nothing.
	os.Remove(filepath.Join(dir, "README.md.patch"))
	code, out, errs = do("upgrade", "--dir", dir)
	if code != 0 || strings.Contains(out, "updated") || strings.Contains(out, "README.md.patch") {
		t.Errorf("second run: code %d out %q err %q", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "README.md.patch")); !os.IsNotExist(err) {
		t.Error("second run wrote README.md.patch")
	}

	// A hand edit below the managed header: .new and exit 1.
	f := filepath.Join(dir, ".github", "workflows", "github-as-code.yml")
	b, _ := os.ReadFile(f)
	edited := strings.Replace(string(b), "name: github-as-code", "name: github-as-cod3", 1)
	os.WriteFile(f, []byte(edited), 0o644)
	code, _, errs = do("upgrade", "--dir", dir)
	want := "conflict: .github/workflows/github-as-code.yml: hand-edited; wrote .github/workflows/github-as-code.yml.new. " +
		"A managed file cannot keep a hand edit: replace it (mv .github/workflows/github-as-code.yml.new .github/workflows/github-as-code.yml) and run upgrade again\n"
	if code != 1 || !strings.Contains(errs, want) {
		t.Errorf("hand edit: code %d err %q", code, errs)
	}
	if got, _ := os.ReadFile(f); string(got) != edited {
		t.Error("hand-edited caller was overwritten")
	}
	if _, err := os.Stat(f + ".new"); err != nil {
		t.Error(err)
	}

	// What the message says to do ends the conflict.
	if err := os.Rename(f+".new", f); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := do("upgrade", "--dir", dir); code != 0 || errs != "" {
		t.Errorf("after mv .new: code %d out %q err %q", code, out, errs)
	}
}

// tree hashes: every file under dir (path -> content).
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		m[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func mustExport(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errs := do(append([]string{"export"}, args...)...)
	if code != 0 {
		t.Fatalf("export %q: code %d out %q err %q", args, code, out, errs)
	}
	return out
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// adopted is an org config repo exported from the fixtures: the org, then
// every listed repo.
func adopted(t *testing.T, extra map[string]string, repos ...string) (string, func(path, body string)) {
	t.Helper()
	setEngineVersion(t, "v0.1.0")
	set := orgAndRepos(t, extra, repos...)
	dir := writeTree(t, map[string]string{})
	mustExport(t, "--org", "--protected-admins", "Admin1", "--dir", dir)
	mustExport(t, "--dir", dir)
	return dir, set
}

const hooksOne = `[{"id":1}]`

func TestExportWritesUnsupportedTxt(t *testing.T) {
	dir, _ := adopted(t, map[string]string{"/repos/acme-org/b/hooks": hooksOne, "/repos/acme-org/a/hooks": `[{"id":1},{"id":2}]`}, "b", "a")
	if got, want := readFile(t, filepath.Join(dir, "unsupported.txt")), "repos/a: webhooks: 2 (not managed)\nrepos/b: webhooks: 1 (not managed)\n"; got != want {
		t.Fatalf("unsupported.txt %q, want %q", got, want)
	}
}

func TestExportOrg_WritesEmptyUnsupported(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	fixtureServer(t, "org_base", nil)
	dir := writeTree(t, map[string]string{})
	mustExport(t, "--org", "--protected-admins", "Admin1", "--dir", dir)
	st, err := os.Stat(filepath.Join(dir, "unsupported.txt"))
	if err != nil || st.Size() != 0 {
		t.Fatalf("unsupported.txt: %v %v", st, err)
	}
}

func TestExportOrg_DefaultsProtectedAdmins(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	fixtureServer(t, "org_base", nil)
	dir := writeTree(t, map[string]string{})
	mustExport(t, "--org", "--protected-admins", "Admin1", "--dir", dir)
	before := snapshot(t, dir)
	mustExport(t, "--org", "--dir", dir)
	if after := snapshot(t, dir); !maps.Equal(before, after) {
		t.Fatalf("export --org without the flag wrote different files")
	}
}

func TestExportMissingSkipsExisting(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	orgAndRepos(t, map[string]string{"/repos/acme-org/b/hooks": hooksOne}, "a", "b")
	dir := writeTree(t, map[string]string{"repos/a.yaml": "sentinel\n", "unsupported.txt": "repos/a: kept\n"})
	out := mustExport(t, "--missing", "--dir", dir)
	if got := readFile(t, filepath.Join(dir, "repos", "a.yaml")); got != "sentinel\n" {
		t.Errorf("repos/a.yaml overwritten: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "repos", "b.yaml")); err != nil {
		t.Errorf("repos/b.yaml: %v (%s)", err, out)
	}
	if got, want := readFile(t, filepath.Join(dir, "unsupported.txt")), "repos/a: kept\nrepos/b: webhooks: 1 (not managed)\n"; got != want {
		t.Errorf("unsupported.txt %q, want %q", got, want)
	}
}

// emptyRepo makes repo e of orgAndRepos empty: size 0 (in the listing too)
// and HTTP 409 for its commits.
func emptyRepo(t *testing.T, set func(path, body string), repos ...string) {
	t.Helper()
	live := string(fixtureRoutes(t, "repo_base", "e")["/repos/acme-org/e"])
	if !strings.Contains(live, `"size": 42`) {
		t.Fatalf("fixture has no size 42: %s", live)
	}
	set("/repos/acme-org/e", strings.Replace(live, `"size": 42`, `"size": 0`, 1))
	set("/repos/acme-org/e/commits", `{"$status":409}`)
	var list []string
	for _, r := range repos {
		size := 42
		if r == "e" {
			size = 0
		}
		list = append(list, fmt.Sprintf(`{"name":%q,"owner":{"login":"acme-org"},"size":%d}`, r, size))
	}
	set("/orgs/acme-org/repos?type=all", "["+strings.Join(list, ",")+"]")
}

// An empty repository cannot be adopted: export --missing, a full export
// and export --repo skip it (no file, no unsupported lines, one note), and
// unmanaged lists it apart without failing, so task verify runs all its
// steps while one exists.
func TestExport_EmptyRepositorySkipped(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	set := orgAndRepos(t, nil, "a", "e")
	emptyRepo(t, set, "a", "e")
	note := "skipped e: empty repository: push a first commit before adopting\n"
	for _, args := range [][]string{{"--missing"}, {"--overwrite"}} {
		dir := writeTree(t, map[string]string{"unsupported.txt": "repos/a: kept\n"})
		out := mustExport(t, append(args, "--dir", dir)...)
		if !strings.Contains(out, note) || strings.Contains(strings.Replace(out, note, "", 1), "repos/e") {
			t.Errorf("%q: stdout %q, want the note %q and nothing else about e", args, out, note)
		}
		if _, err := os.Stat(filepath.Join(dir, "repos", "e.yaml")); !os.IsNotExist(err) {
			t.Errorf("%q: repos/e.yaml written: %v", args, err)
		}
		if got := readFile(t, filepath.Join(dir, "unsupported.txt")); strings.Contains(got, "repos/e") {
			t.Errorf("%q: unsupported.txt %q names e", args, got)
		}
	}

	// export --repo names the empty repository on purpose (task adopt-repo
	// runs it, then plans the file): it fails, so the task stops before a
	// plan of a file that was never written.
	{
		dir := writeTree(t, map[string]string{"unsupported.txt": "repos/a: kept\n"})
		before := snapshot(t, dir)
		code, out, errs := do("export", "--repo", "e", "--dir", dir)
		if code != 1 || !strings.Contains(errs, "export: e: empty repository: push a first commit before adopting") {
			t.Errorf("--repo e: code %d stdout %q stderr %q; want exit 1 and the empty-repository error", code, out, errs)
		}
		if after := snapshot(t, dir); !maps.Equal(before, after) {
			t.Errorf("--repo e on an empty repository wrote files")
		}
	}

	dir := writeTree(t, map[string]string{"repos/a.yaml": fmt.Sprintf(hdr, "repo")})
	code, out, errs := do("unmanaged", "--dir", dir)
	if code != 0 || out != "empty (not adoptable yet): e\n" {
		t.Errorf("unmanaged: code %d stdout %q stderr %q; want exit 0 and only the empty line", code, out, errs)
	}
	code, out, _ = do("unmanaged", "--dir", dir, "--log", "summary")
	if code != 0 || out != "unmanaged: missing=0 case-mismatch=0 empty=1\n" {
		t.Errorf("unmanaged summary: code %d stdout %q", code, out)
	}
	// A missing non-empty repository still fails, listed apart from e.
	os.Remove(filepath.Join(dir, "repos", "a.yaml"))
	code, out, _ = do("unmanaged", "--dir", dir)
	if code != 1 || !strings.Contains(out, "missing: a has no repos/a.yaml") || !strings.Contains(out, "empty (not adoptable yet): e") || strings.Contains(out, "missing: e") {
		t.Errorf("unmanaged with a missing repo: code %d stdout %q", code, out)
	}
}

// A file already committed for an empty repository stays managed, and so do
// its baseline lines: export --overwrite skips the repository and keeps its
// lines as they were, and --check-unsupported (and --check's baseline) take
// the same lines, so the two agree whether or not the baseline names it.
func TestExport_EmptyRepositoryWithFileKeepsBaseline(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	set := orgAndRepos(t, nil, "a", "e")
	emptyRepo(t, set, "a", "e")
	for _, base := range []string{"", "repos/e: webhooks: 1 (not managed)\n"} {
		dir := writeTree(t, map[string]string{
			"repos/a.yaml":    fmt.Sprintf(hdr, "repo"),
			"repos/e.yaml":    "sentinel\n",
			"unsupported.txt": base,
		})
		mustExport(t, "--overwrite", "--dir", dir)
		if got := readFile(t, filepath.Join(dir, "repos", "e.yaml")); got != "sentinel\n" {
			t.Errorf("baseline %q: repos/e.yaml rewritten: %q", base, got)
		}
		after := readFile(t, filepath.Join(dir, "unsupported.txt"))
		var eLines []string
		for _, l := range strings.Split(after, "\n") {
			if strings.HasPrefix(l, "repos/e:") {
				eLines = append(eLines, l+"\n")
			}
		}
		if got := strings.Join(eLines, ""); got != base {
			t.Errorf("baseline %q: export --overwrite left e's lines %q", base, got)
		}
		if code, out, errs := do("export", "--check-unsupported", "--dir", dir); code != 0 {
			t.Errorf("baseline %q: --check-unsupported after --overwrite: code %d stdout %q stderr %q", base, code, out, errs)
		}
		mustExport(t, "--check-unsupported", "--update", "--dir", dir)
		if got := readFile(t, filepath.Join(dir, "unsupported.txt")); got != after {
			t.Errorf("baseline %q: --check-unsupported --update rewrote %q to %q", base, after, got)
		}
	}
}

// export --missing refuses, writing nothing, when a listed repository has a
// repos/ file whose name differs only in case: it is not missing, and a
// second file would name the same repository.
func TestExportMissing_CaseVariantFileRefused(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	orgAndRepos(t, nil, "a", "MixedCase")
	dir := writeTree(t, map[string]string{"repos/mixedcase.yaml": "sentinel\n"})
	before := snapshot(t, dir)
	code, out, errs := do("export", "--missing", "--dir", dir)
	if code != 2 || !strings.Contains(errs, "export: repos/mixedcase.yaml exists for MixedCase; its name equals MixedCase ignoring case") {
		t.Fatalf("code %d stdout %q stderr %q", code, out, errs)
	}
	if after := snapshot(t, dir); !maps.Equal(before, after) {
		t.Fatalf("a refused export wrote files")
	}
}

func TestExportRefusesOverwrite(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	orgAndRepos(t, nil, "a", "b")
	dir := writeTree(t, map[string]string{"repos/a.yaml": "sentinel\n"})
	before := snapshot(t, dir)
	code, _, errs := do("export", "--dir", dir)
	if code != 2 || !strings.Contains(errs, "repos/a.yaml") {
		t.Fatalf("code %d err %q", code, errs)
	}
	if after := snapshot(t, dir); !maps.Equal(before, after) {
		t.Fatalf("a refused export wrote files")
	}
	mustExport(t, "--overwrite", "--dir", dir)
	if got := readFile(t, filepath.Join(dir, "repos", "a.yaml")); got == "sentinel\n" {
		t.Error("--overwrite did not overwrite")
	}
	os.WriteFile(filepath.Join(dir, "repos", "a.yaml"), []byte("sentinel\n"), 0o644)
	mustExport(t, "--repo", "a", "--dir", dir)
	if got := readFile(t, filepath.Join(dir, "repos", "a.yaml")); got == "sentinel\n" {
		t.Error("--repo a did not overwrite")
	}
}

func TestExportCheck_DiffListed(t *testing.T) {
	dir, _ := adopted(t, nil, "a")
	if code, out, errs := do("export", "--check", "--dir", dir); code != 0 || out != "" {
		t.Fatalf("identical: code %d out %q err %q", code, out, errs)
	}
	p := filepath.Join(dir, "repos", "a.yaml")
	b := readFile(t, p)
	os.WriteFile(p, []byte(b+"#"), 0o644)
	if code, out, _ := do("export", "--check", "--dir", dir); code != 1 || out != "differs: repos/a.yaml\n" {
		t.Fatalf("changed: code %d out %q", code, out)
	}
	os.Remove(p)
	os.WriteFile(filepath.Join(dir, "repos", "zz.yaml"), []byte(b), 0o644)
	// A committed file GitHub does not have is an error, not a pass.
	if code, _, _ := do("export", "--check", "--dir", dir); code == 0 {
		t.Fatal("check passed with a repo file GitHub does not have")
	}
}

func TestExportCheck_UnsupportedDiffers(t *testing.T) {
	dir, _ := adopted(t, map[string]string{"/repos/acme-org/a/hooks": hooksOne}, "a")
	os.WriteFile(filepath.Join(dir, "unsupported.txt"), nil, 0o644)
	if code, out, _ := do("export", "--check", "--dir", dir); code != 1 || out != "differs: unsupported.txt\n" {
		t.Fatalf("code %d out %q", code, out)
	}
	os.Remove(filepath.Join(dir, "unsupported.txt"))
	if code, out, _ := do("export", "--check", "--dir", dir); code != 1 || out != "missing: unsupported.txt\n" {
		t.Fatalf("missing: code %d out %q", code, out)
	}
}

func TestExportCheck_OrgReadsProtectedAdmins(t *testing.T) {
	dir, _ := adopted(t, nil, "a")
	p := filepath.Join(dir, "org", "members.yaml")
	os.WriteFile(p, []byte(readFile(t, p)+"#"), 0o644)
	if code, out, errs := do("export", "--check", "--dir", dir); code != 1 || out != "differs: org/members.yaml\n" {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

func TestExportCheck_OrgMissingOrgYAML(t *testing.T) {
	dir, _ := adopted(t, nil, "a")
	os.Remove(filepath.Join(dir, "org", "org.yaml"))
	code, _, errs := do("export", "--check", "--dir", dir)
	if code != 1 || !strings.Contains(errs, "org/org.yaml") {
		t.Fatalf("code %d err %q", code, errs)
	}
}

func TestExportCheckUnsupported_NewHook(t *testing.T) {
	dir, set := adopted(t, nil, "a")
	set("/repos/acme-org/a/hooks", hooksOne)
	code, out, _ := do("export", "--check-unsupported", "--dir", dir)
	if code != 1 || out != "+ repos/a: webhooks: 1 (not managed)\n" {
		t.Fatalf("code %d out %q", code, out)
	}
	// And the reverse: a baseline line GitHub no longer reports.
	set("/repos/acme-org/a/hooks", `[]`)
	os.WriteFile(filepath.Join(dir, "unsupported.txt"), []byte("repos/a: webhooks: 1 (not managed)\n"), 0o644)
	if code, out, _ := do("export", "--check-unsupported", "--dir", dir); code != 1 || out != "- repos/a: webhooks: 1 (not managed)\n" {
		t.Fatalf("removed: code %d out %q", code, out)
	}
}

// A count the token cannot read is unknown (Q1): the CI READ PAT cannot see
// webhooks the owner's baseline counts, and that is no finding; --update
// keeps the known count, and a reader that sees it replaces an unreadable
// baseline line.
func TestExportCheckUnsupported_UnreadableIsUnknown(t *testing.T) {
	dir, set := adopted(t, map[string]string{"/repos/acme-org/a/hooks": hooksOne}, "a")
	known := "repos/a: webhooks: 1 (not managed)\n"
	if got := readFile(t, filepath.Join(dir, "unsupported.txt")); !strings.Contains(got, known) {
		t.Fatalf("baseline %q has no %q", got, known)
	}
	// The key that was not compared is named on stderr, once; stdout and the
	// exit code say "no difference".
	const notice = "export: repos/a: webhooks: not readable, not compared\n"
	set("/repos/acme-org/a/hooks", `{"$status":403}`)
	if code, out, errs := do("export", "--check-unsupported", "--dir", dir); code != 0 || out != "" || strings.Count(errs, notice) != 1 {
		t.Fatalf("live unreadable: code %d out %q err %q", code, out, errs)
	}
	mustExport(t, "--check-unsupported", "--update", "--dir", dir)
	if got := readFile(t, filepath.Join(dir, "unsupported.txt")); !strings.Contains(got, known) || strings.Contains(got, "not readable") {
		t.Fatalf("--update with live unreadable: %q", got)
	}
	// The reverse: an unreadable baseline line against a live count.
	unread := "repos/a: webhooks: not readable with this token (HTTP 403 Forbidden)\n"
	os.WriteFile(filepath.Join(dir, "unsupported.txt"), []byte(unread), 0o644)
	set("/repos/acme-org/a/hooks", `[{"id":1},{"id":2}]`)
	if code, out, errs := do("export", "--check-unsupported", "--dir", dir); code != 0 || out != "" || strings.Count(errs, notice) != 1 {
		t.Fatalf("baseline unreadable: code %d out %q err %q", code, out, errs)
	}
	mustExport(t, "--check-unsupported", "--update", "--dir", dir)
	if got := readFile(t, filepath.Join(dir, "unsupported.txt")); got != "repos/a: webhooks: 2 (not managed)\n" {
		t.Fatalf("--update with baseline unreadable: %q", got)
	}
	// Two known counts that differ are still findings.
	set("/repos/acme-org/a/hooks", hooksOne)
	code, out, errs := do("export", "--check-unsupported", "--dir", dir)
	if code != 1 || out != "+ repos/a: webhooks: 1 (not managed)\n- repos/a: webhooks: 2 (not managed)\n" {
		t.Fatalf("known counts differ: code %d out %q", code, out)
	}
	if strings.Contains(errs, "not compared") {
		t.Fatalf("known counts differ: stderr %q has a not-compared notice", errs)
	}
}

func TestExportCheckUnsupported_IgnoresYAMLEdits(t *testing.T) {
	dir, _ := adopted(t, nil, "a")
	p := filepath.Join(dir, "repos", "a.yaml")
	os.WriteFile(p, []byte(readFile(t, p)+"# edited\n"), 0o644)
	if code, out, errs := do("export", "--check-unsupported", "--dir", dir); code != 0 || out != "" {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

func TestExportCheckUnsupported_UpdateRewritesBaselineOnly(t *testing.T) {
	dir, set := adopted(t, nil, "a")
	set("/repos/acme-org/a/hooks", hooksOne)
	before := snapshot(t, dir)
	mustExport(t, "--check-unsupported", "--update", "--dir", dir)
	after := snapshot(t, dir)
	if got := after["unsupported.txt"]; got != "repos/a: webhooks: 1 (not managed)\n" {
		t.Fatalf("unsupported.txt %q", got)
	}
	delete(before, "unsupported.txt")
	delete(after, "unsupported.txt")
	if !maps.Equal(before, after) {
		t.Fatal("--update changed a file other than unsupported.txt")
	}
	if code, out, _ := do("export", "--check-unsupported", "--dir", dir); code != 0 {
		t.Fatalf("after --update: code %d out %q", code, out)
	}
}

// serveWeb serves a public-scope config repo's GitHub (publicRepo) with
// jdoe/web public: hooks is its webhooks body, and it has secrets actions
// secrets.
func serveWeb(t *testing.T, hooks string, secrets int) {
	t.Helper()
	publicRepo(t, "web", map[string]string{
		"/repos/jdoe/web/hooks":           hooks,
		"/repos/jdoe/web/actions/secrets": fmt.Sprintf(`{"total_count":%d}`, secrets),
	})
}

// In public CI (runner.PublicCI) export prints one count per stack instead
// of its unsupported items, and nothing for a stack without any; the
// baseline in the state clone still lists every item.
func TestExport_PublicCIRedactsUnsupported(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	dir, _ := publicGitTree(t, map[string]string{})
	serveWeb(t, `[{"id":1},{"id":2}]`, 1)
	t.Setenv("CI", "true")
	code, out, errs := do("export", "--repo", "web", "--dir", dir)
	if code != 0 || !strings.Contains(out, "unsupported: repos/web: 2 item(s) (listed in the state repository's unsupported.txt)\n") ||
		strings.Contains(out+errs, "webhooks:") || strings.Contains(out+errs, "secrets:") {
		t.Fatalf("code %d stdout %q stderr %q", code, out, errs)
	}
	const want = "repos/web: actions secrets: 1 (values are never read; not managed)\nrepos/web: webhooks: 2 (not managed)\n"
	if got := readFile(t, filepath.Join(dir, statestore.Dir, "unsupported.txt")); got != want {
		t.Fatalf(".state/unsupported.txt = %q, want %q", got, want)
	}

	serveWeb(t, `[]`, 0)
	if out := mustExport(t, "--repo", "web", "--dir", dir); strings.Contains(out, "unsupported:") {
		t.Fatalf("no items: stdout %q", out)
	}
}

// Outside CI a public-scope export prints the unsupported items as before.
func TestExport_LocalPublicPrintsItems(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	dir, _ := publicGitTree(t, map[string]string{})
	serveWeb(t, `[{"id":1},{"id":2}]`, 1)
	t.Setenv("CI", "")
	out := mustExport(t, "--repo", "web", "--dir", dir)
	for _, want := range []string{
		"unsupported: web: actions secrets: 1 (values are never read; not managed)\n",
		"unsupported: web: webhooks: 2 (not managed)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, "item(s)") {
		t.Errorf("stdout %q has a count line", out)
	}
}

// In public CI --check-unsupported prints counts, never baseline lines: one
// line for the difference (same exit code) and one for the keys it could
// not compare. Locally the same check prints the line, so it can fail.
func TestExportCheckUnsupported_PublicCIPrintsCounts(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	dir, _ := publicGitTree(t, map[string]string{})
	serveWeb(t, `[]`, 1)
	t.Setenv("CI", "")
	mustExport(t, "--repo", "web", "--dir", dir)
	serveWeb(t, hooksOne, 1)
	if code, out, errs := do("export", "--check-unsupported", "--dir", dir); code != 1 || out != "+ repos/web: webhooks: 1 (not managed)\n" {
		t.Fatalf("local: code %d stdout %q stderr %q (the test cannot fail)", code, out, errs)
	}

	t.Setenv("CI", "true")
	code, out, errs := do("export", "--check-unsupported", "--dir", dir)
	if code != 1 || out != "unsupported: 1 added, 0 removed\n" || strings.Contains(errs, "webhooks") {
		t.Fatalf("public CI: code %d stdout %q stderr %q", code, out, errs)
	}

	serveWeb(t, `{"$status":403}`, 1)
	code, out, errs = do("export", "--check-unsupported", "--dir", dir)
	if code != 0 || out != "" || errs != "export: 1 unsupported item(s) not readable, not compared\n" {
		t.Fatalf("public CI, unreadable: code %d stdout %q stderr %q", code, out, errs)
	}
}

// --no-baseline writes the YAML and no unsupported.txt; the unsupported
// items still print.
func TestExport_NoBaselineWritesNoUnsupported(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	t.Setenv("CI", "")
	serveRoutes(t, fixtureRoutes(t, "user_base", "web"))
	dir := writeTree(t, map[string]string{})
	cfg := fmt.Sprintf(hdr, "config") + "owner: jdoe\nkind: user\nstate: {mode: git}\nrepos: {visibility: private}\n"
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustExport(t, "--repo", "web", "--no-baseline", "--dir", dir)
	if _, err := os.Stat(filepath.Join(dir, "repos", "web.yaml")); err != nil {
		t.Fatalf("repos/web.yaml: %v (stdout %q)", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "unsupported.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unsupported.txt written: %v", err)
	}
	if strings.Contains(out, "unsupported.txt") {
		t.Errorf("stdout %q names unsupported.txt", out)
	}
}

// In scope public, --no-baseline opens no state store: with no state
// repository configured the export still runs, and prints its unsupported
// items through the same path (a count line in public CI).
func TestExport_NoBaselinePublicOpensNoStore(t *testing.T) {
	setEngineVersion(t, "v0.1.0")
	dir, _ := publicGitTree(t, map[string]string{})
	serveWeb(t, `[{"id":1},{"id":2}]`, 0)
	t.Setenv(statestore.EnvStateRepo, "")
	t.Setenv("CI", "true")
	if code, out, errs := do("export", "--repo", "web", "--dir", dir); code != exitError {
		t.Fatalf("without --no-baseline: code %d stdout %q stderr %q, want a store error", code, out, errs)
	}
	code, out, errs := do("export", "--repo", "web", "--no-baseline", "--dir", dir)
	if code != 0 || !strings.Contains(out, "unsupported: repos/web: 1 item(s) (listed in the state repository's unsupported.txt)\n") ||
		strings.Contains(out+errs, "webhooks:") {
		t.Fatalf("code %d stdout %q stderr %q", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "repos", "web.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, statestore.Dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s exists: %v", statestore.Dir, err)
	}
}

// --no-baseline only applies to an export that writes files.
func TestExport_NoBaselineRefusedWithChecks(t *testing.T) {
	dir := writeTree(t, map[string]string{})
	for _, chk := range []string{"--check", "--check-unsupported"} {
		code, out, errs := do("export", chk, "--no-baseline", "--dir", dir)
		if code != exitError || out != "" || errs != "export: --no-baseline only applies to an export that writes files\n" {
			t.Errorf("%s: code %d stdout %q stderr %q", chk, code, out, errs)
		}
	}
}

func TestExportFlagConflicts(t *testing.T) {
	dir := writeTree(t, map[string]string{})
	for _, args := range [][]string{
		{"--missing", "--repo", "a"},
		{"--missing", "--org"},
		{"--check", "--repo", "a"},
		{"--check", "--check-unsupported"},
		{"--update"},
		{"--check-unsupported", "--overwrite"},
	} {
		if code, _, errs := do(append(append([]string{"export"}, args...), "--dir", dir)...); code != 2 || errs == "" {
			t.Errorf("%q: code %d err %q", args, code, errs)
		}
	}
}

// v026 is a copy of scaffold's v0.2.6 init render of scope (a config repo
// before upgrade), with the engine at v0.3.0 and an offline pin resolver.
func v026(t *testing.T, scope string) string {
	t.Helper()
	setEngineVersion(t, "v0.3.0")
	setResolveEngineSHA(t, func(string) (string, error) { return placeholderSHA, nil })
	return copyTree(t, filepath.Join("..", "..", "internal", "scaffold", "testdata", "v0.2.6", scope))
}

// replaceIn replaces every match of re in dir/rel with repl and fails when
// nothing matches.
func replaceIn(t *testing.T, dir, rel, re, repl string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	b := readFile(t, p)
	out := regexp.MustCompile(re).ReplaceAllString(b, repl)
	if out == b {
		t.Fatalf("%s: nothing matches %s", rel, re)
	}
	if err := os.WriteFile(p, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
}

const (
	ciCaller     = ".github/workflows/github-as-code.yml"
	rotateCaller = ".github/workflows/rotate-state-key.yml"
)

// The owner sets ci.runner before upgrading, while the v0.2.6 workflows
// still run on ubuntu-latest: the explicit value stays, the callers carry
// it, and upgrade says that the workflows' runs-on was not carried over.
func TestCmdUpgrade_ExplicitRunnerBeatsLegacyRunsOn(t *testing.T) {
	dir := v026(t, "private")
	cfg := filepath.Join(dir, "github-yaml.yaml")
	if err := os.WriteFile(cfg, []byte(readFile(t, cfg)+"ci:\n  runner: example-runner-set\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := do("upgrade", "--dir", dir)
	if code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	if got := readFile(t, cfg); !strings.Contains(got, "runner: example-runner-set\n") || strings.Contains(got, "ubuntu-latest") {
		t.Errorf("ci.runner did not stay example-runner-set:\n%s", got)
	}
	for _, f := range []string{ciCaller, rotateCaller, ".github/workflows/adopt.yml"} {
		if got := readFile(t, filepath.Join(dir, filepath.FromSlash(f))); !strings.Contains(got, "      runner: example-runner-set\n") {
			t.Errorf("%s does not carry the explicit runner:\n%s", f, got)
		}
	}
	for _, want := range []string{"note: ", "ci.runner example-runner-set", "ubuntu-latest", ciCaller, rotateCaller} {
		if !strings.Contains(out, want) {
			t.Errorf("out lacks %q: %q", want, out)
		}
	}
}

// After a conflict the owner sets ci.runner and takes one <file>.new, while
// the other workflow is still the v0.2.6 one: the rerun keeps the owner's
// ci.runner, renders both callers with it, and says so.
func TestCmdUpgrade_ExplicitRunnerSurvivesRerunWithLegacyFile(t *testing.T) {
	dir := v026(t, "private")
	for _, f := range []string{ciCaller, rotateCaller} {
		replaceIn(t, dir, f, `runs-on: ubuntu-latest`, "runs-on: example-runner-two")
	}
	// Two hand edits beyond runs-on: both workflows conflict.
	replaceIn(t, dir, ciCaller, `cron: "23 5 \* \* \*"`, `cron: "0 1 * * *"`)
	replaceIn(t, dir, rotateCaller, `name: rotate-state-key`, "name: rotate-state-keY")
	code, out, errs := do("upgrade", "--dir", dir)
	if code != 1 || strings.Count(errs, "conflict: ") != 2 {
		t.Fatalf("first run: code %d out %q err %q, want 1 and two conflicts", code, out, errs)
	}

	// The owner picks a runner, takes the CI caller's .new and drops the
	// edit to the rotate workflow, which is a v0.2.6 workflow still.
	replaceIn(t, dir, "github-yaml.yaml", `runner: \S+`, "runner: example-runner-set")
	ci := filepath.Join(dir, filepath.FromSlash(ciCaller))
	if err := os.Rename(ci+".new", ci); err != nil {
		t.Fatal(err)
	}
	replaceIn(t, dir, rotateCaller, `name: rotate-state-keY`, "name: rotate-state-key")
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(rotateCaller)) + ".new"); err != nil {
		t.Fatal(err)
	}

	code, out, errs = do("upgrade", "--dir", dir)
	if code != 0 {
		t.Fatalf("rerun: code %d out %q err %q", code, out, errs)
	}
	if got := readFile(t, filepath.Join(dir, "github-yaml.yaml")); !strings.Contains(got, "runner: example-runner-set\n") {
		t.Errorf("the rerun replaced the owner's ci.runner:\n%s", got)
	}
	for _, f := range []string{ciCaller, rotateCaller} {
		if got := readFile(t, filepath.Join(dir, filepath.FromSlash(f))); !strings.Contains(got, "      runner: example-runner-set\n") {
			t.Errorf("%s does not carry the owner's runner:\n%s", f, got)
		}
	}
	for _, want := range []string{"note: ", "ci.runner example-runner-set", "example-runner-two", rotateCaller} {
		if !strings.Contains(out, want) {
			t.Errorf("rerun out lacks %q: %q", want, out)
		}
	}
}

// The reverse still holds: a config without ci.runner takes it from the
// v0.2.6 workflows (migrate's default is not the owner's choice), silently.
func TestCmdUpgrade_LegacyRunsOnSeedsAbsentRunner(t *testing.T) {
	dir := v026(t, "private")
	for _, f := range []string{ciCaller, rotateCaller} {
		replaceIn(t, dir, f, `runs-on: ubuntu-latest`, "runs-on: example-runner-set")
	}
	code, out, errs := do("upgrade", "--dir", dir)
	if code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	if got := readFile(t, filepath.Join(dir, "github-yaml.yaml")); !strings.Contains(got, "runner: example-runner-set\n") {
		t.Errorf("ci.runner was not taken from the workflows:\n%s", got)
	}
	if strings.Contains(out, "note: ") {
		t.Errorf("a seeded runner is not a conflict, but upgrade noted one: %q", out)
	}
}

// The pin does not resolve on the first run (network down): the config is
// migrated, the workflows are not touched, and the rerun still takes
// ci.runner from them, since the owner never chose the migrate default.
func TestCmdUpgrade_ResolverFailureThenRerunKeepsLegacyRunner(t *testing.T) {
	dir := v026(t, "private")
	for _, f := range []string{ciCaller, rotateCaller} {
		replaceIn(t, dir, f, `runs-on: ubuntu-latest`, "runs-on: example-runner-set")
	}
	workflow := readFile(t, filepath.Join(dir, filepath.FromSlash(ciCaller)))
	setResolveEngineSHA(t, func(string) (string, error) { return "", errors.New("proxy unreachable") })
	if code, _, errs := do("upgrade", "--dir", dir); code != 2 || !strings.Contains(errs, "proxy unreachable") {
		t.Fatalf("first run: code %d err %q, want 2 and the resolver's error", code, errs)
	}
	if got := readFile(t, filepath.Join(dir, filepath.FromSlash(ciCaller))); got != workflow {
		t.Error("the first run touched a workflow although the pin did not resolve")
	}

	setResolveEngineSHA(t, func(string) (string, error) { return placeholderSHA, nil })
	code, out, errs := do("upgrade", "--dir", dir)
	if code != 0 {
		t.Fatalf("rerun: code %d out %q err %q", code, out, errs)
	}
	if got := readFile(t, filepath.Join(dir, "github-yaml.yaml")); !strings.Contains(got, "runner: example-runner-set\n") {
		t.Errorf("the rerun lost the workflows' runner:\n%s", got)
	}
	for _, f := range []string{ciCaller, rotateCaller} {
		if got := readFile(t, filepath.Join(dir, filepath.FromSlash(f))); !strings.Contains(got, "      runner: example-runner-set\n") {
			t.Errorf("%s does not carry the workflows' runner:\n%s", f, got)
		}
	}
	if strings.Contains(out, "note: ") {
		t.Errorf("rerun noted a runner conflict the owner never made: %q", out)
	}
}

// A public config repo whose v0.2.6 workflows run on a scale set cannot be
// upgraded as it is: upgrade refuses before it writes anything (not even
// the migrated github-yaml.yaml) and says how to go on.
func TestCmdUpgrade_PublicScaleSetRefusedBeforeAnyWrite(t *testing.T) {
	dir := v026(t, "public")
	for _, f := range []string{ciCaller, rotateCaller} {
		replaceIn(t, dir, f, `runs-on: ubuntu-latest`, "runs-on: example-runner-set")
	}
	before := snapshot(t, dir)
	code, out, errs := do("upgrade", "--dir", dir)
	if code != 2 {
		t.Fatalf("code %d out %q err %q, want 2", code, out, errs)
	}
	if after := snapshot(t, dir); !maps.Equal(before, after) {
		for p := range after {
			if before[p] != after[p] {
				t.Errorf("%s was written before the refusal", p)
			}
		}
	}
	if out != "" {
		t.Errorf("out %q, want nothing reported as updated", out)
	}
	for _, want := range []string{"example-runner-set", "GitHub-hosted", "nothing was written", "runs-on", "ci.runner", ciCaller, rotateCaller, "run upgrade again"} {
		if !strings.Contains(errs, want) {
			t.Errorf("err lacks %q: %q", want, errs)
		}
	}

	// The way out the message names: an explicit hosted ci.runner wins.
	cfg := filepath.Join(dir, "github-yaml.yaml")
	if err := os.WriteFile(cfg, []byte(readFile(t, cfg)+"ci:\n  runner: ubuntu-24.04\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs = do("upgrade", "--dir", dir)
	if code != 0 || !strings.Contains(out, "note: ") {
		t.Fatalf("with ci.runner set: code %d out %q err %q", code, out, errs)
	}
	if got := readFile(t, filepath.Join(dir, filepath.FromSlash(ciCaller))); !strings.Contains(got, "      runner: ubuntu-24.04\n") {
		t.Errorf("caller does not carry ubuntu-24.04:\n%s", got)
	}
}

// An explicit ci.runner a public config repo cannot use is refused the same
// way: before any write, naming the key to change.
func TestCmdUpgrade_PublicExplicitScaleSetRefused(t *testing.T) {
	dir := v026(t, "public")
	cfg := filepath.Join(dir, "github-yaml.yaml")
	if err := os.WriteFile(cfg, []byte(readFile(t, cfg)+"ci:\n  runner: example-runner-set\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dir)
	code, out, errs := do("upgrade", "--dir", dir)
	if code != 2 || !strings.Contains(errs, "GitHub-hosted") || !strings.Contains(errs, "ci.runner") {
		t.Fatalf("code %d out %q err %q, want 2 and the GitHub-hosted rule", code, out, errs)
	}
	if after := snapshot(t, dir); !maps.Equal(before, after) {
		t.Error("files were written before the refusal")
	}
}

// runs-on edited in one job only: the v0.2.6 workflows name two runners and
// the config has no ci.runner. upgrade exits 2 with the repo untouched (no
// migrated config, no <file>.new rendered with a runner nobody chose) and
// names each line; setting ci.runner is the way on.
func TestCmdUpgrade_DisagreeingRunsOnRefusedBeforeAnyWrite(t *testing.T) {
	dir := v026(t, "private")
	ci := filepath.Join(dir, filepath.FromSlash(ciCaller))
	if err := os.WriteFile(ci, []byte(strings.Replace(readFile(t, ci), "runs-on: ubuntu-latest", "runs-on: example-runner-set", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dir)
	code, out, errs := do("upgrade", "--dir", dir)
	if code != 2 || out != "" {
		t.Fatalf("code %d out %q err %q, want 2 and no output", code, out, errs)
	}
	if !maps.Equal(before, snapshot(t, dir)) {
		t.Error("files were written before the refusal")
	}
	for _, want := range []string{
		"  " + ciCaller + ":43: runs-on: example-runner-set\n",
		"  " + ciCaller + ":76: runs-on: ubuntu-latest\n",
		"  " + rotateCaller + ":36: runs-on: ubuntu-latest\n",
		"nothing was written", "set ci.runner in github-yaml.yaml", "run upgrade again",
	} {
		if !strings.Contains(errs, want) {
			t.Errorf("err lacks %q:\n%s", want, errs)
		}
	}

	cfg := filepath.Join(dir, "github-yaml.yaml")
	if err := os.WriteFile(cfg, []byte(readFile(t, cfg)+"ci:\n  runner: example-runner-set\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs = do("upgrade", "--dir", dir)
	if code != 0 || errs != "" {
		t.Fatalf("with ci.runner set: code %d out %q err %q", code, out, errs)
	}
	for _, f := range []string{ciCaller, rotateCaller} {
		if got := readFile(t, filepath.Join(dir, filepath.FromSlash(f))); !strings.Contains(got, "      runner: example-runner-set\n") {
			t.Errorf("%s does not carry ci.runner:\n%s", f, got)
		}
	}
	if !strings.Contains(out, "note: ci.runner example-runner-set in github-yaml.yaml is used; runs-on ubuntu-latest of the v0.2.6 workflows ("+ciCaller+", "+rotateCaller+") is not carried over\n") {
		t.Errorf("out does not note the value left behind: %q", out)
	}
}

// repos.visibility moved from private to public after the upgrade: the next
// upgrade removes the managed adopt.yml and says so; a hand-edited one
// stays, as a conflict (exit 1).
func TestCmdUpgrade_ScopeChangeRemovesAdopt(t *testing.T) {
	const adopt = ".github/workflows/adopt.yml"
	dir := v026(t, "private")
	if code, out, errs := do("upgrade", "--dir", dir); code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	os.Remove(filepath.Join(dir, "README.md.patch"))
	full := filepath.Join(dir, filepath.FromSlash(adopt))
	managed := readFile(t, full)
	replaceIn(t, dir, "github-yaml.yaml", `visibility: private`, "visibility: public")

	// Hand-edited first: left alone, exit 1.
	edited := strings.Replace(managed, "name: adopt", "name: adopT", 1)
	if err := os.WriteFile(full, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := do("upgrade", "--dir", dir)
	want := "conflict: " + adopt + ": hand-edited, and repos.visibility public has no such workflow; delete it (upgrade will not remove your edits) and run upgrade again\n"
	if code != 1 || !strings.Contains(errs, want) || strings.Contains(out, "removed") {
		t.Fatalf("hand-edited adopt.yml: code %d out %q err %q", code, out, errs)
	}
	if got := readFile(t, full); got != edited {
		t.Error("the hand-edited adopt.yml was changed")
	}
	if _, err := os.Stat(full + ".new"); !os.IsNotExist(err) {
		t.Error("a .new was written for a file this scope does not render")
	}

	// Intact: removed and reported.
	if err := os.WriteFile(full, []byte(managed), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs = do("upgrade", "--dir", dir)
	if code != 0 || !strings.Contains(out, "removed "+adopt+"\n") || strings.Contains(out, "already at") {
		t.Fatalf("managed adopt.yml: code %d out %q err %q", code, out, errs)
	}
	if _, err := os.Stat(full); !os.IsNotExist(err) {
		t.Errorf("adopt.yml is still there (stat: %v)", err)
	}
}

// migrate fails on a config file that does not parse: nothing is written,
// so no default ci.runner stands in github-yaml.yaml for the owner's choice,
// and the rerun after the fix still takes the runner from the v0.2.6
// workflows.
func TestCmdUpgrade_MigrateFailureWritesNothingAndRerunKeepsLegacyRunner(t *testing.T) {
	dir := v026(t, "private")
	for _, f := range []string{ciCaller, rotateCaller} {
		replaceIn(t, dir, f, `runs-on: ubuntu-latest`, "runs-on: example-runner-set")
	}
	header := strings.Replace(strings.SplitN(readFile(t, filepath.Join(dir, "github-yaml.yaml")), "\n", 2)[0], "config.schema.json", "repo.schema.json", 1)
	bad := filepath.Join(dir, "repos", "zz.yaml")
	if err := os.MkdirAll(filepath.Dir(bad), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte(header+"\ntopics: [a, b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dir)
	code, out, errs := do("upgrade", "--dir", dir)
	if code != 2 || !strings.Contains(errs, "repos/zz.yaml") {
		t.Fatalf("first run: code %d out %q err %q, want 2 naming repos/zz.yaml", code, out, errs)
	}
	after := snapshot(t, dir)
	for p := range after {
		if before[p] != after[p] {
			t.Errorf("%s was written although migrate failed", p)
		}
	}

	if err := os.WriteFile(bad, []byte(header+"\ntopics: [a, b]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs = do("upgrade", "--dir", dir)
	if code != 0 {
		t.Fatalf("rerun: code %d out %q err %q", code, out, errs)
	}
	if got := readFile(t, filepath.Join(dir, "github-yaml.yaml")); !strings.Contains(got, "runner: example-runner-set\n") {
		t.Errorf("the rerun lost the workflows' runner:\n%s", got)
	}
	for _, f := range []string{ciCaller, rotateCaller, ".github/workflows/adopt.yml"} {
		if got := readFile(t, filepath.Join(dir, filepath.FromSlash(f))); !strings.Contains(got, "      runner: example-runner-set\n") {
			t.Errorf("%s does not carry the workflows' runner:\n%s", f, got)
		}
	}
	if strings.Contains(out, "note: ") {
		t.Errorf("rerun noted a runner conflict the owner never made: %q", out)
	}
}

// A bare `ci:` (null) loads as an empty ci block, and upgrade treats it as
// one: the block gets its keys (the runner from the v0.2.6 workflows) and
// the upgraded config validates.
func TestCmdUpgrade_NullCIIsAnEmptyBlock(t *testing.T) {
	for _, null := range []string{"ci:\n", "ci: ~\n"} {
		for _, runner := range []string{"example-runner-set", "ubuntu-latest"} {
			t.Run(strings.TrimSpace(null)+" "+runner, func(t *testing.T) {
				dir := v026(t, "private")
				cfg := filepath.Join(dir, "github-yaml.yaml")
				if err := os.WriteFile(cfg, []byte(readFile(t, cfg)+null), 0o644); err != nil {
					t.Fatal(err)
				}
				if runner != "ubuntu-latest" {
					for _, f := range []string{ciCaller, rotateCaller} {
						replaceIn(t, dir, f, `runs-on: ubuntu-latest`, "runs-on: "+runner)
					}
				}
				code, out, errs := do("upgrade", "--dir", dir)
				if code != 0 {
					t.Fatalf("code %d out %q err %q", code, out, errs)
				}
				if got := readFile(t, cfg); !strings.Contains(got, "ci:\n  runner: "+runner+"\n") {
					t.Errorf("ci is not a block with runner %s:\n%s", runner, got)
				}
				if got := readFile(t, filepath.Join(dir, filepath.FromSlash(ciCaller))); !strings.Contains(got, "      runner: "+runner+"\n") {
					t.Errorf("caller does not carry %s:\n%s", runner, got)
				}
				if code, out, errs := do("validate", "--dir", dir); code != 0 {
					t.Errorf("validate after upgrade: code %d out %q err %q", code, out, errs)
				}
			})
		}
	}
}

// init's closing line names the steps that remain: create the GitHub
// repository and push to it as origin (state mode git reads origin, except
// in scope public, where GITHUB_YAML_STATE_REPO names the state repository),
// fill in op.env, then task adopt (the runbook's first adoption).
func TestInitCommand_NextStepLine(t *testing.T) {
	setResolveEngineSHA(t, func(string) (string, error) { return placeholderSHA, nil })
	prev := initExec
	t.Cleanup(func() { initExec = prev })
	initExec = func(dir, name string, args ...string) error {
		if args[0] == "mod" {
			return os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n"), 0o644)
		}
		return nil
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--owner", "example-user", "--kind", "user"},
			"next: git init and commit it, create the GitHub repository and push it as origin (state mode git reads origin), fill in op.env, then run task adopt\n"},
		{[]string{"--owner", "example-user", "--kind", "user", "--visibility", "private"},
			"next: git init and commit it, create the GitHub repository and push it as origin (state mode git reads origin), fill in op.env, then run task adopt\n"},
		{[]string{"--owner", "example-user", "--kind", "user", "--visibility", "public"},
			"next: git init and commit it, create the GitHub repository and push it as origin (scope public keeps the state in the private repository GITHUB_YAML_STATE_REPO names, not origin), fill in op.env, then run task adopt\n"},
		{[]string{"--owner", "acme-org", "--kind", "org", "--state", "s3", "--bucket", "state",
			"--endpoint", "https://s3.example.test", "--region", "main", "--key-prefix", "github/acme-org"},
			"next: git init and commit it, create the GitHub repository and push it as origin, fill in op.env, then run task adopt\n"},
	} {
		dir := filepath.Join(t.TempDir(), "cfg")
		args := append([]string{"init", "--dir", dir, "--engine-version", "v0.3.0"}, tc.args...)
		code, out, errs := do(args...)
		if code != 0 {
			t.Fatalf("%q: code %d stderr %q", args, code, errs)
		}
		first, _, _ := strings.Cut(out, "\n")
		if want := "created config repository in " + dir + " (engine v0.3.0); " + tc.want; first+"\n" != want {
			t.Errorf("%q: first line\n %q\nwant %q", args, first+"\n", want)
		}
		if strings.Contains(out, "then export") {
			t.Errorf("%q: still says then export: %q", args, out)
		}
	}
}
