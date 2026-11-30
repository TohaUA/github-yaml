package runner

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// Preflight refuses a repo stack whose live visibility is outside the
// config repo's scope, naming only the repo the YAML already names; a repo
// GitHub does not have yet (404) is a create and passes. Scope all reads the
// repo too (for the merge-settings check) but never refuses its visibility.
func TestPreflight_LiveVisibilityOutsideScope(t *testing.T) {
	e := setup(t)
	e.gh.routes["/rate_limit"] = `{"resources":{}}`
	e.gh.routes["/repos/jdoe/pub/actions/runners"] = `{"total_count":0}`
	cfg := tree(t, "user", "", map[string]string{
		"repos/pub.yaml":  "@repo visibility: public\n",
		"repos/priv.yaml": "@repo description: p\n",
	})
	stack := func(r string) []Stack { return []Stack{RepoStack(r)} }

	cfg.Repos.Visibility = config.ScopePublic
	e.gh.routes["/repos/jdoe/pub"] = `{"name":"pub","visibility":"private","private":true}`
	_, err := Preflight(testClient(e), cfg, stack("pub"))
	if err == nil || err.Error() != "preflight: repo pub is private on GitHub; this config repo manages public repositories" {
		t.Fatalf("public scope, live private: err = %v", err)
	}
	e.gh.routes["/repos/jdoe/pub"] = `{"name":"pub","visibility":"public","private":false,"allow_squash_merge":true}`
	if _, err := Preflight(testClient(e), cfg, stack("pub")); err != nil {
		t.Fatalf("public scope, live public: %v", err)
	}
	delete(e.gh.routes, "/repos/jdoe/pub") // 404: not created yet
	if _, err := Preflight(testClient(e), cfg, stack("pub")); err != nil {
		t.Fatalf("public scope, 404: %v", err)
	}
	e.gh.routes["/repos/jdoe/pub"] = `{"name":"pub"}`
	if _, err := Preflight(testClient(e), cfg, stack("pub")); err == nil || !strings.Contains(err.Error(), "did not report") {
		t.Fatalf("no visibility reported: err = %v", err)
	}

	cfg.Repos.Visibility = config.ScopePrivate
	e.gh.routes["/repos/jdoe/priv"] = `{"name":"priv","visibility":"public","private":false}`
	_, err = Preflight(testClient(e), cfg, stack("priv"))
	if err == nil || err.Error() != "preflight: repo priv is public on GitHub; this config repo manages private repositories" {
		t.Fatalf("private scope, live public: err = %v", err)
	}
	e.gh.routes["/repos/jdoe/priv"] = `{"name":"priv","visibility":"private","private":true,"allow_squash_merge":true}`
	if _, err := Preflight(testClient(e), cfg, stack("priv")); err != nil {
		t.Fatalf("private scope, live private: %v", err)
	}

	cfg.Repos.Visibility = ""
	e.gh.routes["/repos/jdoe/priv"] = `{"name":"priv","visibility":"public","private":false,"allow_squash_merge":true}`
	if _, err := Preflight(testClient(e), cfg, stack("priv")); err != nil {
		t.Fatalf("scope all, live public: %v", err)
	}
}

// Preflight fails a repo stack whose live, non-archived repository comes
// back without merge settings: GitHub shows them only to a token with
// Contents read and write, and a plan without them drifts on every merge
// attribute. An archived repository (merge settings are state-only there),
// a repository with them, and one GitHub does not have yet (404) pass. Every
// scope sends exactly one GET of the repository per repo stack, and the
// error names both causes (the permission and the token's repository
// selection), never the token. A public repository outside a fine-grained
// PAT's selection reads like one the token cannot push to: GitHub answers 200
// with archived false and no merge fields.
func TestPreflight_MergeSettingsHidden(t *testing.T) {
	const want = "preflight: repo a: the token cannot see merge settings (GitHub shows them only to a token that can push: Contents read and write, and the repository in its selection); give the plan token Contents: read and write and make sure it covers this repository"
	for _, scope := range []string{"", config.ScopePublic, config.ScopePrivate} {
		t.Run("scope="+scope, func(t *testing.T) {
			e := setup(t)
			e.gh.routes["/rate_limit"] = `{"resources":{}}`
			e.gh.routes["/repos/jdoe/a/actions/runners"] = `{"total_count":0}`
			vis := `"visibility":"private","private":true`
			body := "@repo description: a\n"
			if scope == config.ScopePublic {
				vis = `"visibility":"public","private":false`
				body += "visibility: public\n"
			}
			cfg := tree(t, "user", "", map[string]string{"repos/a.yaml": body})
			cfg.Repos.Visibility = scope
			c := func() *ghapi.Client { return ghapi.New(e.gh.srv.URL, "ghp_secret_token") }
			repoGets := func(from int) int {
				n := 0
				for _, h := range e.gh.hitsCopy()[from:] {
					if h == "/repos/jdoe/a" {
						n++
					}
				}
				return n
			}

			e.gh.routes["/repos/jdoe/a"] = `{"name":"a",` + vis + `}`
			before := len(e.gh.hitsCopy())
			_, err := Preflight(c(), cfg, []Stack{RepoStack("a")})
			if err == nil || err.Error() != want {
				t.Fatalf("no merge fields: err = %v, want %q", err, want)
			}
			if strings.Contains(err.Error(), "ghp_secret_token") {
				t.Errorf("error leaks the token: %v", err)
			}
			if n := repoGets(before); n != 1 {
				t.Errorf("GET /repos/jdoe/a sent %d times, want 1", n)
			}

			e.gh.routes["/repos/jdoe/a"] = `{"name":"a",` + vis + `,"allow_squash_merge":null}`
			if _, err := Preflight(c(), cfg, []Stack{RepoStack("a")}); err == nil || err.Error() != want {
				t.Fatalf("allow_squash_merge null: err = %v, want %q", err, want)
			}

			if scope == config.ScopePublic {
				// Outside the PAT's selection: readable, not pushable.
				e.gh.routes["/repos/jdoe/a"] = `{"archived":false,"visibility":"public"}`
				_, err := Preflight(c(), cfg, []Stack{RepoStack("a")})
				if err == nil {
					t.Fatal("public, outside the selection: no error")
				}
				for _, hint := range []string{"Contents: read and write", "make sure it covers this repository"} {
					if !strings.Contains(err.Error(), hint) {
						t.Errorf("public, outside the selection: err = %v, want hint %q", err, hint)
					}
				}
			}

			e.gh.routes["/repos/jdoe/a"] = `{"name":"a",` + vis + `,"archived":true}`
			if _, err := Preflight(c(), cfg, []Stack{RepoStack("a")}); err != nil {
				t.Fatalf("archived without merge fields: %v", err)
			}

			e.gh.routes["/repos/jdoe/a"] = `{"name":"a",` + vis + `,"allow_squash_merge":false}`
			before = len(e.gh.hitsCopy())
			if _, err := Preflight(c(), cfg, []Stack{RepoStack("a")}); err != nil {
				t.Fatalf("with merge fields: %v", err)
			}
			if n := repoGets(before); n != 1 {
				t.Errorf("GET /repos/jdoe/a sent %d times, want 1", n)
			}

			delete(e.gh.routes, "/repos/jdoe/a") // 404: not created yet
			if _, err := Preflight(c(), cfg, []Stack{RepoStack("a")}); err != nil {
				t.Fatalf("404: %v", err)
			}
		})
	}
}

// dependabotContents is a GET .../contents response for body.
func dependabotContents(body string) string {
	enc := base64.StdEncoding.EncodeToString([]byte(body))
	// GitHub wraps the base64 content at 60 characters.
	var lines []string
	for len(enc) > 60 {
		lines = append(lines, enc[:60])
		enc = enc[60:]
	}
	lines = append(lines, enc)
	b, _ := json.Marshal(map[string]string{"type": "file", "encoding": "base64", "content": strings.Join(lines, "\n") + "\n"})
	return string(b)
}

// A repo whose effective config manages labels warns when the live
// .github/dependabot.yml names a label the effective labels lack (compared
// case-insensitively, as GitHub does). A missing file, a file without
// labels, and a repo whose labels are unmanaged give no warning; the last
// sends no request. A file that cannot be read is a warning, not a failure.
func TestPreflight_DependabotLabelWarning(t *testing.T) {
	e := setup(t)
	e.gh.routes["/rate_limit"] = `{"resources":{}}`
	cfg := tree(t, "user", "", map[string]string{
		"defaults.yaml":   "@repo labels: {dependencies: {color: \"0366d6\"}}\n",
		"repos/a.yaml":    "@repo labels: {Go: {color: \"00ADD8\"}}\n",
		"repos/off.yaml":  "@repo labels: null\n",
		"repos/none.yaml": "@repo description: no dependabot.yml\n",
	})
	const path = "/repos/jdoe/a/contents/.github/dependabot.yml"
	e.gh.routes[path] = dependabotContents(`version: 2
updates:
  - package-ecosystem: gomod
    directory: /
    schedule: {interval: weekly}
    labels: [dependencies, go, security]
  - package-ecosystem: github-actions
    directory: /
    schedule: {interval: weekly}
    labels: [automerge, security]
`)
	warns, err := Preflight(testClient(e), cfg, []Stack{RepoStack("a")})
	if err != nil {
		t.Fatal(err)
	}
	want := "repos/a.yaml: .github/dependabot.yml names labels that labels does not declare: automerge, security"
	if !slices.Contains(warns, want) {
		t.Fatalf("warnings %q, want %q", warns, want)
	}

	e.gh.routes[path] = dependabotContents("version: 2\nupdates:\n  - package-ecosystem: gomod\n    directory: /\n    schedule: {interval: weekly}\n")
	if warns, err = Preflight(testClient(e), cfg, []Stack{RepoStack("a")}); err != nil || slices.ContainsFunc(warns, func(w string) bool { return strings.Contains(w, "dependabot") }) {
		t.Fatalf("no labels in dependabot.yml: warnings %q err %v", warns, err)
	}

	// none: 404 on the contents path (not routed).
	if warns, err = Preflight(testClient(e), cfg, []Stack{RepoStack("none")}); err != nil || slices.ContainsFunc(warns, func(w string) bool { return strings.Contains(w, "dependabot") }) {
		t.Fatalf("missing dependabot.yml: warnings %q err %v", warns, err)
	}

	before := len(e.gh.hitsCopy())
	if _, err = Preflight(testClient(e), cfg, []Stack{RepoStack("off")}); err != nil {
		t.Fatal(err)
	}
	for _, h := range e.gh.hitsCopy()[before:] {
		if strings.Contains(h, "/contents/") {
			t.Errorf("labels unmanaged, but preflight read %s", h)
		}
	}

	e.gh.fail[path] = ghFail{Status: 403, Body: `{"message":"Resource not accessible by integration"}`}
	warns, err = Preflight(testClient(e), cfg, []Stack{RepoStack("a")})
	if err != nil {
		t.Fatalf("unreadable dependabot.yml must not fail preflight: %v", err)
	}
	if !slices.ContainsFunc(warns, func(w string) bool {
		return strings.HasPrefix(w, "repos/a.yaml: dependabot label check skipped: ")
	}) {
		t.Fatalf("warnings %q, want a skipped-check warning", warns)
	}
}
