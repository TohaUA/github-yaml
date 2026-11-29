package repofile

import (
	"os"
	"path/filepath"
	"reflect"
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

// TestLabels follows terraform/root/repo/load.tf: labels merge by key, but
// unlike the other keyed sections a null labels (either file) and an
// archived repo leave labels unmanaged rather than empty.
func TestLabels(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"defaults.yaml":         "labels: {bug: {color: d73a4a}, wontfix: {color: ffffff}}\n",
		"repos/merge.yaml":      "labels: {wontfix: null, Feature: {color: A2EEEF}}\n",
		"repos/inherit.yaml":    "description: x\n",
		"repos/off.yaml":        "labels: null\n",
		"repos/empty.yaml":      "labels: {}\n",
		"repos/archived.yaml":   "archived: true\nlabels: {bug: {color: d73a4a}}\n",
		"repos/archived0.yaml":  "archived: true\n",
		"repos/archivednl.yaml": "archived: true\nlabels: null\n",
	})
	type want struct {
		names            string
		managed, ignored bool
	}
	cases := map[string]want{
		"merge":      {"Feature,bug", true, false},
		"inherit":    {"bug,wontfix", true, false},
		"off":        {"", false, false},
		"empty":      {"bug,wontfix", true, false}, // {} merges like any keyed section
		"archived":   {"", false, true},
		"archived0":  {"", false, false},
		"archivednl": {"", false, false},
	}
	for repo, w := range cases {
		names, managed, ignored, err := Labels(dir, repo)
		if err != nil {
			t.Fatalf("%s: %v", repo, err)
		}
		if g := strings.Join(names, ","); g != w.names || managed != w.managed || ignored != w.ignored {
			t.Errorf("%s: names %q managed %v ignored %v, want %+v", repo, g, managed, ignored, w)
		}
	}

	dir2 := t.TempDir()
	write(t, dir2, map[string]string{"defaults.yaml": "labels: null\n", "repos/a.yaml": "description: a\n", "repos/b.yaml": "labels: {}\n"})
	if _, managed, _, err := Labels(dir2, "a"); err != nil || managed {
		t.Errorf("defaults labels: null: managed %v err %v, want unmanaged", managed, err)
	}
	if names, managed, _, err := Labels(dir2, "b"); err != nil || !managed || len(names) != 0 {
		t.Errorf("labels: {}: names %v managed %v err %v, want managed and empty", names, managed, err)
	}
	// KeyedKeys reports labels like the root: none for an archived repo.
	got, err := KeyedKeys(dir, "archived")
	if err != nil || got["labels"] != nil {
		t.Errorf("KeyedKeys(archived) labels = %v (%v), want none", got["labels"], err)
	}
	if got, _ := KeyedKeys(dir, "merge"); strings.Join(got["labels"], ",") != "Feature,bug" {
		t.Errorf("KeyedKeys(merge) labels = %v", got["labels"])
	}
}

// community merges one level deep: a repo key replaces the defaults key, a
// null key (either file) leaves that setting unmanaged, community: null in
// the repo file drops the whole section, and an archived repository ignores
// community (its own and defaults.yaml's).
func TestCommunity(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"defaults.yaml":       "community:\n  pull_request_creation: collaborators_only\n  private_vulnerability_reporting: true\n",
		"repos/inherit.yaml":  "description: x\n",
		"repos/own.yaml":      "community:\n  private_vulnerability_reporting: false\n  fork_pr_approval: all_external_contributors\n",
		"repos/optkey.yaml":   "community:\n  pull_request_creation: null\n",
		"repos/optout.yaml":   "community: null\n",
		"repos/archived.yaml": "archived: true\ncommunity:\n  private_vulnerability_reporting: true\n",
	})
	cases := map[string]map[string]any{
		"inherit": {"pull_request_creation": "collaborators_only", "private_vulnerability_reporting": true},
		"own":     {"pull_request_creation": "collaborators_only", "private_vulnerability_reporting": false, "fork_pr_approval": "all_external_contributors"},
		"optkey":  {"private_vulnerability_reporting": true},
	}
	for repo, want := range cases {
		got, ok, err := Community(dir, repo)
		if err != nil || !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v %v %v, want %v", repo, got, ok, err, want)
		}
	}
	for _, repo := range []string{"optout", "archived"} {
		if got, ok, err := Community(dir, repo); err != nil || ok || got != nil {
			t.Errorf("%s: got %v %v %v, want nil, false", repo, got, ok, err)
		}
	}
	if ign, err := CommunityIgnored(dir, "archived"); err != nil || !ign {
		t.Errorf("archived: ignored %v %v", ign, err)
	}
	if ign, err := CommunityIgnored(dir, "own"); err != nil || ign {
		t.Errorf("own: ignored %v %v", ign, err)
	}

	// Without defaults.yaml or a community key: not managed.
	dir2 := t.TempDir()
	write(t, dir2, map[string]string{"repos/a.yaml": "description: a\n"})
	if got, ok, err := Community(dir2, "a"); err != nil || ok || got != nil {
		t.Errorf("no community: %v %v %v", got, ok, err)
	}
}

// CreateSources layers fork and template like load.tf's plain keys: the repo
// file's key wins (null opts out), defaults.yaml fills an absent key, and an
// archived repo ignores defaults.yaml.
func TestCreateSources(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"defaults.yaml":       "fork: {owner: example-user, repo: widget}\n",
		"repos/inherit.yaml":  "description: x\n",
		"repos/optout.yaml":   "fork: null\ntemplate: {owner: example-user, repo: starter}\n",
		"repos/both.yaml":     "template: {owner: example-user, repo: starter}\n",
		"repos/archived.yaml": "archived: true\n",
		"repos/frozen.yaml":   "archived: true\nfork: {owner: example-user, repo: widget}\n",
	})
	cases := map[string][2]bool{
		"inherit":  {true, false},
		"optout":   {false, true},
		"both":     {true, true},
		"archived": {false, false},
		"frozen":   {true, false},
	}
	for repo, want := range cases {
		fork, template, err := CreateSources(dir, repo)
		if err != nil {
			t.Fatalf("%s: %v", repo, err)
		}
		if got := [2]bool{fork, template}; got != want {
			t.Errorf("%s: fork, template = %v, want %v", repo, got, want)
		}
	}
	if _, _, err := CreateSources(dir, "missing"); err == nil {
		t.Error("missing repo file accepted")
	}
}
