package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixtureServer serves internal/export/testdata/<base>.json (route key = path
// plus the query without per_page/page), 404 for anything else.
func fixtureServer(t *testing.T, base string, extra map[string]string) *httptest.Server {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "export", "testdata", base+".json"))
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]json.RawMessage{}
	if err := json.Unmarshal(b, &routes); err != nil {
		t.Fatal(err)
	}
	for k, v := range extra {
		routes[k] = json.RawMessage(v)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("GITHUB_API_URL", srv.URL)
	return srv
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
		t.Fatalf("without --protected-admins: code %d err %q", code, errs)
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
	args := []string{"init", "--dir", dir, "--owner", "acme-org", "--kind", "org", "--bucket", "state",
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
