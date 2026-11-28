package runner

import (
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
)

// Preflight refuses a repo stack whose live visibility is outside the
// config repo's scope, naming only the repo the YAML already names; a repo
// GitHub does not have yet (404) is a create and passes. Scope all sends no
// visibility request.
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
	e.gh.routes["/repos/jdoe/pub"] = `{"name":"pub","visibility":"public","private":false}`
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
	e.gh.routes["/repos/jdoe/priv"] = `{"name":"priv","visibility":"private","private":true}`
	if _, err := Preflight(testClient(e), cfg, stack("priv")); err != nil {
		t.Fatalf("private scope, live private: %v", err)
	}

	cfg.Repos.Visibility = ""
	e.gh.routes["/repos/jdoe/priv"] = `{"name":"priv","visibility":"public","private":false}`
	before := len(e.gh.hitsCopy())
	if _, err := Preflight(testClient(e), cfg, stack("priv")); err != nil {
		t.Fatalf("scope all: %v", err)
	}
	if slices.Contains(e.gh.hitsCopy()[before:], "/repos/jdoe/priv") {
		t.Errorf("scope all asked GitHub for the repo's visibility: %q", e.gh.hitsCopy()[before:])
	}
}
