package validate

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
)

// writeDir writes files (path -> content) into a temp dir.
func writeDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, c := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// An effective visibility outside the scope is an error naming the file;
// defaults.yaml counts (b inherits public), an archived repo ignores it and
// falls back to the module default, private (c), and scope all (or none
// given) allows every visibility.
func TestSemantic_VisibilityOutsideScope(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"defaults.yaml": header("repo") + "visibility: public\n",
		"repos/a.yaml":  header("repo") + "visibility: private\n",
		"repos/b.yaml":  header("repo") + "description: b\n",
		"repos/c.yaml":  header("repo") + "archived: true\n",
	}))
	files := func(probs []Problem) []string {
		var out []string
		for _, p := range probs {
			if p.Warning {
				t.Errorf("warning %+v, want an error", p)
			}
			if p.Path != "/visibility" {
				t.Errorf("path %q, want /visibility", p.Path)
			}
			out = append(out, p.File)
		}
		slices.Sort(out)
		return out
	}
	for _, tc := range []struct {
		scope string
		want  []string
	}{
		{"public", []string{"repos/a.yaml", "repos/c.yaml"}},
		{"private", []string{"repos/b.yaml"}},
		{"all", nil},
		{"", nil},
	} {
		got := files(Semantic(dir, Options{Scope: tc.scope}))
		if !slices.Equal(got, tc.want) {
			t.Errorf("scope %q: problems in %q, want %q", tc.scope, got, tc.want)
		}
	}
	p := Semantic(dir, Options{Scope: "private"})
	if len(p) != 1 || p[0].Message != "effective visibility public is outside this config repo's scope (repos.visibility: private)" {
		t.Fatalf("message %+v", p)
	}
	// TreeOptions runs Semantic with its scope.
	probs, err := TreeOptions(dir, githubyaml.FS, Options{RunningVersion: "v0.0.2", Scope: "private"})
	if err != nil {
		t.Fatal(err)
	}
	if got := files(probs); !slices.Equal(got, []string{"repos/b.yaml"}) {
		t.Fatalf("TreeOptions problems %+v", probs)
	}
}
