package internal

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
)

// TestExamplesShowNewKeys keeps one example per feature the docs point to:
// git state in both examples, a public-scope user example, and one repo file
// with labels, community and fork.
func TestExamplesShowNewKeys(t *testing.T) {
	for _, ex := range []string{"user", "org"} {
		cfg, err := config.Load(filepath.Join("..", "examples", ex))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.StateMode() != config.StateGit {
			t.Errorf("examples/%s: state mode %s, want git", ex, cfg.StateMode())
		}
		if want := map[string]string{"user": config.ScopePublic, "org": config.ScopeAll}[ex]; cfg.Scope() != want {
			t.Errorf("examples/%s: scope %s, want %s", ex, cfg.Scope(), want)
		}
	}
	found := false
	files, _ := filepath.Glob(filepath.Join("..", "examples", "*", "repos", "*.yaml"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := "\n" + string(b)
		if strings.Contains(s, "\nlabels:") && strings.Contains(s, "\ncommunity:") && strings.Contains(s, "\nfork:") {
			found = true
		}
	}
	if !found {
		t.Error("no example repo file sets labels, community and fork")
	}
}

// TestExamplesValidate keeps examples/<name>/ valid config repos: every
// example must pass validate with no errors, in the scope its
// github-yaml.yaml sets (repos.visibility), as the CLI's validate does. Warnings (the $schema header
// version) are allowed, so an engine release does not break the examples.
func TestExamplesValidate(t *testing.T) {
	root := filepath.Join("..", "examples")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n++
		dir := filepath.Join(root, e.Name())
		t.Run(e.Name(), func(t *testing.T) {
			cfg, err := config.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			mustValidateScope(t, dir, "v0.1.0", cfg.Scope(), "examples/"+e.Name())
		})
	}
	if n < 2 {
		t.Fatalf("found %d example directories under %s, want at least 2 (user, org)", n, root)
	}
}

// TestExampleSchemaHeadersMatchEngineVersion: every examples/**/*.yaml
// $schema header names the release the engine workflows pin (ENGINE_VERSION
// in .github/workflows/ghyaml-*.yml), so a release bump moves both and the
// examples validate without a version warning on that release.
func TestExampleSchemaHeadersMatchEngineVersion(t *testing.T) {
	wfs, err := filepath.Glob(filepath.Join("..", ".github", "workflows", "ghyaml-*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	envRe := regexp.MustCompile(`(?m)^\s*ENGINE_VERSION:\s*"?(v[0-9][^"\s]*)"?\s*$`)
	engine := ""
	for _, wf := range wfs {
		b, err := os.ReadFile(wf)
		if err != nil {
			t.Fatal(err)
		}
		m := envRe.FindSubmatch(b)
		if m == nil {
			t.Fatalf("%s has no ENGINE_VERSION", wf)
		}
		if engine == "" {
			engine = string(m[1])
		} else if string(m[1]) != engine {
			t.Fatalf("%s ENGINE_VERSION %s, other engine workflows %s", wf, m[1], engine)
		}
	}
	if engine == "" {
		t.Fatal("no .github/workflows/ghyaml-*.yml found")
	}
	hdrRe := regexp.MustCompile(`\$schema=https://raw\.githubusercontent\.com/[^/]+/[^/]+/([^/]+)/schema/`)
	n := 0
	err = filepath.WalkDir(filepath.Join("..", "examples"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || (filepath.Ext(p) != ".yaml" && filepath.Ext(p) != ".yml") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		n++
		m := hdrRe.FindSubmatch(b)
		if m == nil {
			t.Errorf("%s: no $schema header", p)
		} else if string(m[1]) != engine {
			t.Errorf("%s: $schema header version %s, engine workflows pin %s", p, m[1], engine)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("no example YAML files found")
	}
}
