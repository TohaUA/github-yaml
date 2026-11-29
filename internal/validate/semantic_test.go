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

// GitHub treats label names case-insensitively, so two effective labels that
// differ only in case are an error: within one file, and across defaults.yaml
// and a repo file (the repo must null the defaults spelling). A repo that
// nulls it is fine. An archived repo file that sets labels is a warning:
// the root ignores them.
func TestSemantic_LabelNamesCaseInsensitiveUnique(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"defaults.yaml":       header("repo") + "labels: {bug: {color: d73a4a}}\n",
		"repos/ok.yaml":       header("repo") + "labels: {Bug: {color: d73a4a}, bug: null}\n",
		"repos/clash.yaml":    header("repo") + "labels: {BUG: {color: d73a4a}}\n",
		"repos/own.yaml":      header("repo") + "labels: {bug: null, Docs: {color: \"000000\"}, docs: {color: \"000000\"}}\n",
		"repos/frozen.yaml":   header("repo") + "archived: true\nlabels: {x: {color: \"000000\"}}\n",
		"repos/frozen0.yaml":  header("repo") + "archived: true\nlabels: null\n",
		"repos/inherits.yaml": header("repo") + "description: x\n",
	}))
	probs, err := TreeOptions(dir, githubyaml.FS, Options{RunningVersion: "v0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range probs {
		got = append(got, p.String())
	}
	want := []string{
		"repos/clash.yaml:/labels: label names BUG and bug differ only in case (GitHub treats label names case-insensitively); set the other spelling to null",
		"repos/frozen.yaml:/labels: labels are ignored for an archived repository",
		"repos/own.yaml:/labels: label names Docs and docs differ only in case (GitHub treats label names case-insensitively); set the other spelling to null",
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("problems\n %q\nwant\n %q", got, want)
	}
	for _, p := range probs {
		if p.Warning != (p.File == "repos/frozen.yaml") {
			t.Errorf("%s: Warning = %v", p, p.Warning)
		}
	}
}

func problemStrings(t *testing.T, dir string) ([]string, []Problem) {
	t.Helper()
	probs, err := TreeOptions(dir, githubyaml.FS, Options{RunningVersion: "v0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range probs {
		got = append(got, p.String())
	}
	slices.Sort(got)
	return got, probs
}

// community.interaction_limit is reserved: the schema knows the key, and
// validate rejects it with "not supported yet" (design "Decisions after
// builder check" 6), wherever the effective value comes from. A null value
// is unmanaged and passes.
func TestSemantic_InteractionLimitReserved(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"repos/own.yaml":  header("repo") + "visibility: public\ncommunity: {interaction_limit: none}\n",
		"repos/null.yaml": header("repo") + "visibility: public\ncommunity: {interaction_limit: null, private_vulnerability_reporting: true}\n",
	}))
	got, probs := problemStrings(t, dir)
	want := []string{"repos/own.yaml:/community/interaction_limit: community.interaction_limit is not supported yet (reserved)"}
	if !slices.Equal(got, want) {
		t.Fatalf("problems\n %q\nwant\n %q", got, want)
	}
	if probs[0].Warning {
		t.Fatal("a warning, want an error")
	}
}

// fork_pr_approval and pull_request_creation govern public repositories'
// outside contributors: an effective value on a private repository is an
// error, also when it comes from defaults.yaml; a null opt-out passes, and
// private_vulnerability_reporting and code_scanning_default_setup are not
// limited. An archived repo file that sets community gets a warning.
func TestSemantic_PublicOnlyKeysOnPrivateRepo(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"defaults.yaml":      header("repo") + "community: {pull_request_creation: collaborators_only}\n",
		"repos/pub.yaml":     header("repo") + "visibility: public\ncommunity: {fork_pr_approval: all_external_contributors}\n",
		"repos/priv.yaml":    header("repo") + "visibility: private\ncommunity: {fork_pr_approval: first_time_contributors, code_scanning_default_setup: configured}\n",
		"repos/optout.yaml":  header("repo") + "community: {pull_request_creation: null, private_vulnerability_reporting: false}\n",
		"repos/frozen.yaml":  header("repo") + "archived: true\ncommunity: {private_vulnerability_reporting: true}\n",
		"repos/inherit.yaml": header("repo") + "description: x\n",
	}))
	got, probs := problemStrings(t, dir)
	want := []string{
		"repos/frozen.yaml:/community: community is ignored for an archived repository",
		"repos/inherit.yaml:/community/pull_request_creation: community.pull_request_creation applies to public repositories only; this repository's effective visibility is private (set it to null here to opt out of defaults.yaml)",
		"repos/priv.yaml:/community/fork_pr_approval: community.fork_pr_approval applies to public repositories only; this repository's effective visibility is private (set it to null here to opt out of defaults.yaml)",
		"repos/priv.yaml:/community/pull_request_creation: community.pull_request_creation applies to public repositories only; this repository's effective visibility is private (set it to null here to opt out of defaults.yaml)",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("problems\n %q\nwant\n %q", got, want)
	}
	for _, p := range probs {
		if p.Warning != (p.File == "repos/frozen.yaml") {
			t.Errorf("%s: Warning = %v", p, p.Warning)
		}
	}
}
