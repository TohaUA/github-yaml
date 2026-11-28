package repofile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEffective(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"defaults.yaml":       "# defaults\nvisibility: public\nrunner_group: ci\n",
		"repos/inherit.yaml":  "description: x\n",
		"repos/own.yaml":      "visibility: internal\nrunner_group: other\n",
		"repos/optout.yaml":   "runner_group: null\nvisibility: null\n",
		"repos/archived.yaml": "archived: true\n",
		"repos/comment.yaml":  "# only a comment\n",
		"repos/empty.yaml":    "",
	})
	cases := map[string]Meta{
		"inherit":  {Visibility: "public", RunnerGroup: "ci"},
		"own":      {Visibility: "internal", RunnerGroup: "other"},
		"optout":   {Visibility: "private"},
		"archived": {Visibility: "private", Archived: true},
		"comment":  {Visibility: "public", RunnerGroup: "ci"},
		"empty":    {Visibility: "public", RunnerGroup: "ci"},
	}
	for repo, want := range cases {
		got, err := Effective(dir, repo)
		if err != nil {
			t.Fatalf("%s: %v", repo, err)
		}
		if got != want {
			t.Errorf("%s: got %+v want %+v", repo, got, want)
		}
	}
	if _, err := Effective(dir, "missing"); err == nil {
		t.Error("missing repo file accepted")
	}

	// No defaults.yaml: module default private, no runner group.
	dir2 := t.TempDir()
	write(t, dir2, map[string]string{"repos/a.yaml": "description: a\n"})
	if got, err := Effective(dir2, "a"); err != nil || got != (Meta{Visibility: "private"}) {
		t.Errorf("no defaults: %+v %v", got, err)
	}

	write(t, dir2, map[string]string{"repos/bad.yaml": "visibility: [\n"})
	if _, err := Effective(dir2, "bad"); err == nil {
		t.Error("malformed YAML accepted")
	}
}

// TestKeyedKeys follows terraform/root/repo/load.tf: a keyed section merges
// by key, a null entry removes the defaults entry, a section set to null
// drops it whole, and an archived repo ignores defaults.yaml.
func TestKeyedKeys(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"defaults.yaml":       "rulesets: {main: {}, tags: {}}\nenvironments: {prod: {}}\n",
		"repos/merge.yaml":    "rulesets: {tags: null, extra: {}}\ndeploy_keys: {bot: {key: k}}\n",
		"repos/nulled.yaml":   "rulesets: null\n",
		"repos/archived.yaml": "archived: true\nenvironments: {Staging: {}}\n",
		"repos/empty.yaml":    "",
	})
	cases := map[string]map[string][]string{
		"merge":    {"rulesets": {"extra", "main"}, "deploy_keys": {"bot"}, "environments": {"prod"}},
		"nulled":   {"environments": {"prod"}},
		"archived": {"environments": {"Staging"}},
		"empty":    {"rulesets": {"main", "tags"}, "environments": {"prod"}},
	}
	for repo, want := range cases {
		got, err := KeyedKeys(dir, repo)
		if err != nil {
			t.Fatalf("%s: %v", repo, err)
		}
		for _, k := range []string{"rulesets", "branch_protections", "deploy_keys", "variables", "environments", "environment_branch_patterns"} {
			if g, w := strings.Join(got[k], ","), strings.Join(want[k], ","); g != w {
				t.Errorf("%s: %s = %q, want %q", repo, k, g, w)
			}
		}
	}
}
