package internal

import (
	"os"
	"path/filepath"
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
