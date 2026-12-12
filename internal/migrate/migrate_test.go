package migrate

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/dependabot"
	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

func copyTree(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// setDescription returns a migration step that rewrites description in repo
// files with f, and records each call in log.
func setDescription(log *[]string, name string, f func(string) string) func(string, *yaml.Node) (bool, error) {
	return func(file string, doc *yaml.Node) (bool, error) {
		*log = append(*log, name+" "+file)
		if !strings.HasPrefix(file, "repos/") {
			return false, nil
		}
		m := doc.Content[0]
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == "description" {
				m.Content[i+1].Value = f(m.Content[i+1].Value)
				return true, nil
			}
		}
		return false, nil
	}
}

func testRegistry(log *[]string) []Migration {
	return []Migration{
		// Out of order on purpose: Run follows the From/To chain.
		{From: "v0.2", To: "v0.3", Apply: setDescription(log, "m2", func(s string) string { return s + "+m2" })},
		{From: "v0.1", To: "v0.2", Apply: setDescription(log, "m1", func(string) string { return "m1" })},
	}
}

func readFile(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMigrateRunsInOrder(t *testing.T) {
	saved := Registry
	t.Cleanup(func() { Registry = saved })

	// From v0.1: both migrations, m1 first.
	var log []string
	Registry = testRegistry(&log)
	dir := copyTree(t, "testdata/v01")
	from, err := ConfigVersion(dir)
	if err != nil || from != "v0.1" {
		t.Fatalf("ConfigVersion = %q, %v", from, err)
	}
	changed, err := Run(dir, from, "v0.3")
	if err != nil {
		t.Fatal(err)
	}
	if i, j := slices.Index(log, "m1 repos/demo.yaml"), slices.Index(log, "m2 repos/demo.yaml"); i < 0 || j < 0 || i > j {
		t.Errorf("migration order: %q", log)
	}
	demo := readFile(t, dir, "repos/demo.yaml")
	if !strings.Contains(demo, "description: m1+m2") {
		t.Errorf("demo after v0.1 -> v0.3:\n%s", demo)
	}
	if !strings.Contains(demo, "# a comment the migration must keep") {
		t.Errorf("comment lost:\n%s", demo)
	}
	for _, f := range []string{"github-yaml.yaml", "defaults.yaml", "repos/demo.yaml"} {
		got := readFile(t, dir, f)
		if !strings.Contains(got, "/github-yaml/v0.3/schema/") || strings.Contains(got, "/v0.1/") {
			t.Errorf("%s header not rewritten:\n%s", f, got)
		}
	}
	slices.Sort(changed)
	if want := []string{"defaults.yaml", "github-yaml.yaml", "repos/demo.yaml"}; !slices.Equal(changed, want) {
		t.Errorf("changed = %q, want %q", changed, want)
	}
	if v, _ := ConfigVersion(dir); v != "v0.3" {
		t.Errorf("ConfigVersion after upgrade = %q", v)
	}

	// From v0.2: only the second.
	log = nil
	Registry = testRegistry(&log)
	dir = copyTree(t, "testdata/v01")
	if _, err := Run(dir, "v0.2", "v0.3"); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(log, func(s string) bool { return strings.HasPrefix(s, "m1 ") }) {
		t.Errorf("m1 ran from v0.2: %q", log)
	}
	if demo := readFile(t, dir, "repos/demo.yaml"); !strings.Contains(demo, "description: orig+m2") {
		t.Errorf("demo after v0.2 -> v0.3:\n%s", demo)
	}
}

func TestMigrateStopsAtTarget(t *testing.T) {
	saved := Registry
	t.Cleanup(func() { Registry = saved })
	var log []string
	Registry = testRegistry(&log)
	dir := copyTree(t, "testdata/v01")
	if _, err := Run(dir, "v0.1", "v0.2"); err != nil {
		t.Fatal(err)
	}
	if demo := readFile(t, dir, "repos/demo.yaml"); !strings.Contains(demo, "description: m1\n") {
		t.Errorf("demo after v0.1 -> v0.2:\n%s", demo)
	}
}

func TestEmptyRegistryRewritesHeadersOnly(t *testing.T) {
	saved := Registry
	t.Cleanup(func() { Registry = saved })
	Registry = nil
	dir := copyTree(t, "testdata/v01")
	before := readFile(t, dir, "repos/demo.yaml")
	if _, err := Run(dir, "v0.1", "v0.1.0"); err != nil {
		t.Fatal(err)
	}
	after := readFile(t, dir, "repos/demo.yaml")
	if after != strings.Replace(before, "/v0.1/", "/v0.1.0/", 1) {
		t.Errorf("only the header may change:\n%s", after)
	}
}

func TestConfigVersionDisagreement(t *testing.T) {
	dir := copyTree(t, "testdata/v01")
	p := filepath.Join(dir, "defaults.yaml")
	if err := os.WriteFile(p, []byte(strings.Replace(readFile(t, dir, "defaults.yaml"), "/v0.1/", "/v0.2/", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfigVersion(dir); err == nil || !strings.Contains(err.Error(), "v0.2") {
		t.Errorf("err = %v, want a disagreement naming both versions", err)
	}
}

// TestMigratePatchVersionHeader: a config written by v0.1.3 still gets the
// v0.1.0 -> v0.2.0 migration (ordered by semver, not matched by string).
func TestMigratePatchVersionHeader(t *testing.T) {
	saved := Registry
	t.Cleanup(func() { Registry = saved })
	var log []string
	Registry = []Migration{
		{From: "v0.1.0", To: "v0.2.0", Apply: setDescription(&log, "m1", func(string) string { return "m1" })},
		{From: "v0.0.1", To: "v0.1.0", Apply: setDescription(&log, "old", func(string) string { return "old" })},
	}
	dir := copyTree(t, "testdata/v01")
	for _, f := range []string{"github-yaml.yaml", "defaults.yaml", "repos/demo.yaml"} {
		p := filepath.Join(dir, f)
		if err := os.WriteFile(p, []byte(strings.Replace(readFile(t, dir, f), "/v0.1/", "/v0.1.3/", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	from, err := ConfigVersion(dir)
	if err != nil || from != "v0.1.3" {
		t.Fatalf("ConfigVersion = %q, %v", from, err)
	}
	if _, err := Run(dir, from, "v0.2.0"); err != nil {
		t.Fatal(err)
	}
	demo := readFile(t, dir, "repos/demo.yaml")
	if !strings.Contains(demo, "description: m1\n") || !strings.Contains(demo, "/github-yaml/v0.2.0/schema/") {
		t.Errorf("v0.1.3 -> v0.2.0 did not apply the v0.1.0 -> v0.2.0 migration:\n%s", demo)
	}
	if slices.ContainsFunc(log, func(s string) bool { return strings.HasPrefix(s, "old ") }) {
		t.Errorf("a migration that ends before v0.1.3 ran: %q", log)
	}
}

func TestMigrateRefusesUnorderableVersions(t *testing.T) {
	saved := Registry
	t.Cleanup(func() { Registry = saved })
	Registry = nil
	dir := copyTree(t, "testdata/v01")
	for _, v := range []string{"v0.0.0-20261130000000-abcdefabcdef", "main", "v0.3.0-beta", "v0.3.0-rc.0", "v0.3.0-rc.01", "v0.3.0-rc.1+meta"} {
		before := readFile(t, dir, "repos/demo.yaml")
		if _, err := Run(dir, v, "v0.2.0"); err == nil || !strings.Contains(err.Error(), "cannot order") {
			t.Errorf("from %q: err = %v, want cannot order", v, err)
		}
		if readFile(t, dir, "repos/demo.yaml") != before {
			t.Errorf("from %q: files changed after a refusal", v)
		}
	}
	if _, err := Run(dir, "v0.2.0", "v0.3.0-beta"); err == nil || !strings.Contains(err.Error(), "cannot order") {
		t.Errorf("to v0.3.0-beta: err = %v, want cannot order", err)
	}
	Registry = []Migration{{From: "v0.1.0", To: "v0.2.0-beta", Apply: nil}}
	if _, err := Run(dir, "v0.1", "v0.3.0"); err == nil {
		t.Error("an unorderable registered migration was accepted")
	}
}

// replaceHeaderVersion swaps the `$schema` version of every header in s.
func replaceHeaderVersion(s, from, to string) string {
	return strings.ReplaceAll(s, "/github-yaml/"+from+"/schema/", "/github-yaml/"+to+"/schema/")
}

const ciDefaults = "ci:\n  runner: ubuntu-latest\n  watch: []\n"

func TestMigrate_AddsCIForUserGit(t *testing.T) {
	dir := copyTree(t, "testdata/v026_user_git")
	before := readFile(t, dir, "github-yaml.yaml")
	if _, err := Run(dir, "v0.2.6", "v0.3.0"); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, dir, "github-yaml.yaml")
	if want := replaceHeaderVersion(before, "v0.2.6", "v0.3.0") + ciDefaults; got != want {
		t.Errorf("github-yaml.yaml after v0.2.6 -> v0.3.0:\n%s\nwant:\n%s", got, want)
	}
	for _, f := range []string{"defaults.yaml", "repos/demo.yaml"} {
		if got := readFile(t, dir, f); strings.Contains(got, "ci:") || !strings.Contains(got, "/github-yaml/v0.3.0/schema/") {
			t.Errorf("%s: want only the header rewritten:\n%s", f, got)
		}
	}

	// A second run changes nothing.
	changed, err := Run(dir, "v0.3.0", "v0.3.0")
	if err != nil || len(changed) != 0 {
		t.Errorf("second run: changed %q, err %v", changed, err)
	}
	if again := readFile(t, dir, "github-yaml.yaml"); again != got {
		t.Errorf("second run rewrote github-yaml.yaml:\n%s", again)
	}
	// Re-running the migration itself on an already-migrated file is a no-op.
	if changed, err := Run(dir, "v0.2.6", "v0.3.0"); err != nil || len(changed) != 0 {
		t.Errorf("re-run from v0.2.6: changed %q, err %v", changed, err)
	}
}

func TestMigrate_NoCIOutsideUserGit(t *testing.T) {
	cases := map[string]func(string) string{
		"kind org":         func(s string) string { return strings.Replace(s, "kind: user", "kind: org", 1) },
		"state s3":         func(s string) string { return strings.Replace(s, "mode: git", "mode: s3", 1) },
		"state absent":     func(s string) string { return strings.Replace(s, "state:\n  mode: git\n", "", 1) },
		"ci already there": func(s string) string { return s + "ci:\n  runner: example-runner-set\n" },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			dir := copyTree(t, "testdata/v026_user_git")
			p := filepath.Join(dir, "github-yaml.yaml")
			before := edit(readFile(t, dir, "github-yaml.yaml"))
			if err := os.WriteFile(p, []byte(before), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Run(dir, "v0.2.6", "v0.3.0"); err != nil {
				t.Fatal(err)
			}
			if got, want := readFile(t, dir, "github-yaml.yaml"), replaceHeaderVersion(before, "v0.2.6", "v0.3.0"); got != want {
				t.Errorf("want only the header rewritten:\n%s", got)
			}
		})
	}
}

func TestMigrate_RCTarget(t *testing.T) {
	dir := copyTree(t, "testdata/v026_user_git")
	before := readFile(t, dir, "github-yaml.yaml")
	if _, err := Run(dir, "v0.2.6", "v0.3.0-rc.1"); err != nil {
		t.Fatal(err)
	}
	rc1 := readFile(t, dir, "github-yaml.yaml")
	if want := replaceHeaderVersion(before, "v0.2.6", "v0.3.0-rc.1") + ciDefaults; rc1 != want {
		t.Errorf("github-yaml.yaml after v0.2.6 -> v0.3.0-rc.1:\n%s", rc1)
	}
	if v, err := ConfigVersion(dir); err != nil || v != "v0.3.0-rc.1" {
		t.Errorf("ConfigVersion = %q, %v", v, err)
	}
	for _, step := range [][2]string{{"v0.3.0-rc.1", "v0.3.0-rc.2"}, {"v0.3.0-rc.2", "v0.3.0"}} {
		prev := map[string]string{}
		for _, f := range []string{"github-yaml.yaml", "defaults.yaml", "repos/demo.yaml"} {
			prev[f] = readFile(t, dir, f)
		}
		if _, err := Run(dir, step[0], step[1]); err != nil {
			t.Fatalf("%s -> %s: %v", step[0], step[1], err)
		}
		for f, p := range prev {
			if got, want := readFile(t, dir, f), replaceHeaderVersion(p, step[0], step[1]); got != want {
				t.Errorf("%s -> %s: %s: want only the header rewritten:\n%s", step[0], step[1], f, got)
			}
		}
	}
}

// A file that does not parse fails the run before any file is written.
func TestMigrate_ParseFailureWritesNothing(t *testing.T) {
	dir := copyTree(t, "testdata/v026_user_git")
	bad := filepath.Join(dir, "repos", "zz.yaml")
	if err := os.WriteFile(bad, []byte(strings.SplitN(readFile(t, dir, "repos/demo.yaml"), "\n", 2)[0]+"\ntopics: [a, b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	for _, f := range []string{"github-yaml.yaml", "defaults.yaml", "repos/demo.yaml", "repos/zz.yaml"} {
		before[f] = readFile(t, dir, f)
	}
	if _, err := Run(dir, "v0.2.6", "v0.3.0"); err == nil || !strings.Contains(err.Error(), "repos/zz.yaml") {
		t.Fatalf("err = %v, want one naming repos/zz.yaml", err)
	}
	for f, want := range before {
		if got := readFile(t, dir, f); got != want {
			t.Errorf("%s was written although the run failed:\n%s", f, got)
		}
	}
}

// github-yaml.yaml is written last: when another file cannot be written,
// it does not yet hold the default ci block, which a rerun could not tell
// from one the owner wrote.
func TestMigrate_WriteFailureLeavesConfigFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes read-only files")
	}
	dir := copyTree(t, "testdata/v026_user_git")
	before := readFile(t, dir, "github-yaml.yaml")
	if err := os.Chmod(filepath.Join(dir, "repos", "demo.yaml"), 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(dir, "v0.2.6", "v0.3.0"); err == nil {
		t.Fatal("Run succeeded although repos/demo.yaml is read-only")
	}
	if got := readFile(t, dir, "github-yaml.yaml"); got != before {
		t.Errorf("github-yaml.yaml was written before the failing file:\n%s", got)
	}
}

// A bare `ci:` (null) is an empty ci block (config.Load reads it so): the
// migration gives it the defaults, as it does when the key is absent.
func TestMigrate_NullCIGetsDefaults(t *testing.T) {
	for _, null := range []string{"ci:\n", "ci: ~\n", "ci: null\n"} {
		dir := copyTree(t, "testdata/v026_user_git")
		before := readFile(t, dir, "github-yaml.yaml")
		if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(before+null), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Run(dir, "v0.2.6", "v0.3.0"); err != nil {
			t.Fatal(err)
		}
		if got, want := readFile(t, dir, "github-yaml.yaml"), replaceHeaderVersion(before, "v0.2.6", "v0.3.0")+ciDefaults; got != want {
			t.Errorf("%q: github-yaml.yaml after v0.2.6 -> v0.3.0:\n%s\nwant:\n%s", null, got, want)
		}
	}
}

// v042Tree returns a v0.4.2 config tree (github-yaml.yaml and defaults.yaml
// from testdata) with files (slash path -> body) added under a v0.4.2
// `$schema` header.
func v042Tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := copyTree(t, "testdata/v026_user_git")
	for _, f := range []string{"github-yaml.yaml", "defaults.yaml", "repos/demo.yaml"} {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.WriteFile(p, []byte(replaceHeaderVersion(readFile(t, dir, f), "v0.2.6", "v0.4.2")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for f, body := range files {
		schema := "repo"
		if f == "github-yaml.yaml" {
			schema = "config"
		}
		hdr := "# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/v0.4.2/schema/" + schema + ".schema.json\n"
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(f)), []byte(hdr+body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// body returns s without its `$schema` header line.
func body(s string) string {
	_, rest, _ := strings.Cut(s, "\n")
	return rest
}

func TestMigrate_DropsDownloads(t *testing.T) {
	dir := v042Tree(t, map[string]string{"repos/a.yaml": "features:\n  wiki: false\n  downloads: true\n"})
	if _, err := Run(dir, "v0.4.2", "v0.5.0"); err != nil {
		t.Fatal(err)
	}
	if got, want := body(readFile(t, dir, "repos/a.yaml")), "features:\n  wiki: false\n"; got != want {
		t.Errorf("repos/a.yaml:\n%s\nwant:\n%s", got, want)
	}
}

func TestMigrate_DropsEmptyFeatures(t *testing.T) {
	dir := v042Tree(t, map[string]string{
		"repos/a.yaml":  "description: a\nfeatures:\n  downloads: false\n",
		"defaults.yaml": "visibility: private\nfeatures: {downloads: true}\n",
	})
	changed, err := Run(dir, "v0.4.2", "v0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := body(readFile(t, dir, "repos/a.yaml")), "description: a\n"; got != want {
		t.Errorf("repos/a.yaml:\n%s\nwant:\n%s", got, want)
	}
	if got, want := body(readFile(t, dir, "defaults.yaml")), "visibility: private\n"; got != want {
		t.Errorf("defaults.yaml:\n%s\nwant:\n%s", got, want)
	}
	if !slices.Contains(changed, "repos/a.yaml") || !slices.Contains(changed, "defaults.yaml") {
		t.Errorf("changed = %q", changed)
	}
}

func TestMigrate_DropDownloadsKeepsComments(t *testing.T) {
	dir := v042Tree(t, map[string]string{"repos/a.yaml": "features: # repo features\n  # keep the wiki off\n  wiki: false\n  downloads: true\n"})
	if _, err := Run(dir, "v0.4.2", "v0.5.0"); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, dir, "repos/a.yaml")
	for _, c := range []string{"# repo features", "# keep the wiki off"} {
		if !strings.Contains(got, c) {
			t.Errorf("comment %q lost:\n%s", c, got)
		}
	}
	if strings.Contains(got, "downloads") {
		t.Errorf("downloads kept:\n%s", got)
	}
}

// A features block that held only downloads goes, but the comments on it
// stay in the file: before it, after it, on its key line and on the
// downloads line, with features first, last or alone in the file.
func TestMigrate_DropFeaturesKeepsComments(t *testing.T) {
	for name, c := range map[string]struct {
		in       string
		comments []string
	}{
		"first, with a leading comment": {"# Owner note about this repo\nfeatures:\n  downloads: true\ndescription: x\n", []string{"# Owner note about this repo"}},
		"after a blank line":            {"description: x\n\n# Owner note\nfeatures:\n  downloads: true\ntopics:\n  - t\n", []string{"# Owner note"}},
		"last, with a trailing comment": {"description: x\nfeatures:\n  downloads: true\n# trailing note\n", []string{"# trailing note"}},
		"line comments":                 {"description: x\nfeatures: # f\n  downloads: true # d\n", []string{"# f", "# d"}},
		"alone in the file":             {"# only features\nfeatures: # f\n  # about downloads\n  downloads: true # d\n# end\n", []string{"# only features", "# f", "# about downloads", "# d", "# end"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := v042Tree(t, map[string]string{"repos/a.yaml": c.in})
			if _, err := Run(dir, "v0.4.2", "v0.5.0"); err != nil {
				t.Fatal(err)
			}
			got := readFile(t, dir, "repos/a.yaml")
			if n := strings.Count(got, "$schema="); n != 1 || !strings.HasPrefix(got, "# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/v0.5.0/") {
				t.Errorf("want one v0.5.0 header, first:\n%s", got)
			}
			for _, cm := range c.comments {
				if !strings.Contains(got, cm) {
					t.Errorf("comment %q lost:\n%s", cm, got)
				}
			}
			if strings.Contains(got, "features:") || strings.Contains(got, "downloads: true") {
				t.Errorf("features kept:\n%s", got)
			}
			if strings.Contains(c.in, "description: x") && !strings.Contains(got, "description: x") {
				t.Errorf("description lost:\n%s", got)
			}
		})
	}
}

// Comments on a removed downloads line move to the features that stay.
func TestMigrate_DropDownloadsMovesItsComments(t *testing.T) {
	dir := v042Tree(t, map[string]string{"repos/a.yaml": "features:\n  wiki: false\n  # about downloads\n  downloads: true # d\n  # after downloads\n"})
	if _, err := Run(dir, "v0.4.2", "v0.5.0"); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, dir, "repos/a.yaml")
	for _, cm := range []string{"# about downloads", "# d", "# after downloads", "wiki: false"} {
		if !strings.Contains(got, cm) {
			t.Errorf("%q lost:\n%s", cm, got)
		}
	}
	if strings.Contains(got, "downloads: true") {
		t.Errorf("downloads kept:\n%s", got)
	}
}

func TestMigrate_DropDownloadsLeavesOtherFilesByteIdentical(t *testing.T) {
	// Odd but valid formatting a re-encode would change.
	other := "description:   b   # spaced\nfeatures: {wiki: false,   issues: true}\ntopics:\n- x\n"
	dir := v042Tree(t, map[string]string{"repos/b.yaml": other})
	before := map[string]string{}
	for _, f := range []string{"github-yaml.yaml", "defaults.yaml", "repos/b.yaml"} {
		before[f] = readFile(t, dir, f)
	}
	if _, err := Run(dir, "v0.4.2", "v0.5.0"); err != nil {
		t.Fatal(err)
	}
	for f, b := range before {
		if got, want := readFile(t, dir, f), replaceHeaderVersion(b, "v0.4.2", "v0.5.0"); got != want {
			t.Errorf("%s: want only the header rewritten:\n%s", f, got)
		}
	}
}

// testdata/v042_export/demo.yaml is the v0.4.2 export golden
// internal/export/testdata/plain/repos/demo.yaml, frozen: the live golden no
// longer writes features.downloads.
func TestMigrate_DropDownloadsExportStyle(t *testing.T) {
	golden := readFile(t, "testdata/v042_export", "demo.yaml")
	dir := v042Tree(t, map[string]string{"repos/demo.yaml": body(golden)})
	if !strings.Contains(golden, "\n  downloads: true\n") {
		t.Fatalf("golden has no downloads line:\n%s", golden)
	}
	if _, err := Run(dir, "v0.4.2", "v0.5.0"); err != nil {
		t.Fatal(err)
	}
	if got, want := body(readFile(t, dir, "repos/demo.yaml")), strings.Replace(body(golden), "  downloads: true\n", "", 1); got != want {
		t.Errorf("repos/demo.yaml:\n%s\nwant:\n%s", got, want)
	}
}

// v07Tree returns a v0.7.1 config tree (github-yaml.yaml, defaults.yaml and
// repos/demo.yaml from testdata) with files (slash path -> body) added under
// a v0.7.1 `$schema` header for their location.
func v07Tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := copyTree(t, "testdata/v026_user_git")
	for _, f := range []string{"github-yaml.yaml", "defaults.yaml", "repos/demo.yaml"} {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.WriteFile(p, []byte(replaceHeaderVersion(readFile(t, dir, f), "v0.2.6", "v0.7.1")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for f, body := range files {
		schema := "repo"
		switch {
		case f == "github-yaml.yaml":
			schema = "config"
		case f == "dependabot-policy.yaml":
			schema = "dependabot-policy"
		case strings.HasPrefix(f, "dependabot/"):
			schema = "dependabot-repo"
		}
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(validate.Header(schema, "v0.7.1")+"\n"+body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const splitShared = `labels:
  deps: {color: "123456"}
ecosystems:
  gomod:
    - directory: /
      labels: [deps]
      schedule: {interval: weekly}
`

const splitDemo = `labels: {deps: {color: "aaaaaa"}}
ecosystems:
  gomod:
    - directory: /three
      labels: [deps]
      schedule: {interval: daily}
`

const splitAPI = `labels:
  infra: {color: "bbbbbb"}
`

func splitPolicy() string {
	indent := func(s string) string {
		lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
		return "    " + strings.Join(lines, "\n    ") + "\n"
	}
	return splitShared + "repositories:\n  demo:\n" + indent(splitDemo) + "  api:\n" + indent(splitAPI)
}

// snapshotTree maps every file under dir (slash path) to its content.
func snapshotTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		m[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMigrate_SplitDependabotRepositories(t *testing.T) {
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": splitPolicy(), "repos/api.yaml": "description: api\n"})
	changed, err := Run(dir, "v0.7.1", "v0.8.0")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, dir, "dependabot/demo.yaml"), validate.Header("dependabot-repo", "v0.8.0")+"\n"+splitDemo; got != want {
		t.Errorf("dependabot/demo.yaml:\n%s\nwant:\n%s", got, want)
	}
	if got, want := readFile(t, dir, "dependabot/api.yaml"), validate.Header("dependabot-repo", "v0.8.0")+"\n"+splitAPI; got != want {
		t.Errorf("dependabot/api.yaml:\n%s\nwant:\n%s", got, want)
	}
	if got, want := readFile(t, dir, "dependabot-policy.yaml"), validate.Header("dependabot-policy", "v0.8.0")+"\n"+splitShared; got != want {
		t.Errorf("dependabot-policy.yaml:\n%s\nwant:\n%s", got, want)
	}
	for _, f := range []string{"dependabot/api.yaml", "dependabot/demo.yaml", "dependabot-policy.yaml"} {
		if !slices.Contains(changed, f) {
			t.Errorf("changed = %q, want %s in it", changed, f)
		}
	}
	if v, err := ConfigVersion(dir); v != "v0.8.0" || err != nil {
		t.Errorf("ConfigVersion = %q, %v", v, err)
	}
	probs, err := validate.Tree(dir, githubyaml.FS)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range probs {
		if strings.HasPrefix(p.File, "dependabot") && !p.Warning {
			t.Errorf("validate: %s", p)
		}
	}
}

// Moving an entry renders the same Dependabot file, or apply would refuse
// with "Dependabot policy changed; run plan again".
func TestMigrate_SplitRendersIdentically(t *testing.T) {
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": splitPolicy()})
	eff := map[string]any{"dependabot": map[string]any{"ecosystems": []any{"gomod"}}}
	before, err := dependabot.Resolve(dir, "demo", eff)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(dir, "v0.7.1", "v0.8.0"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := dependabot.OverrideFile(dir, "demo"); !ok {
		t.Fatal("dependabot/demo.yaml not written")
	}
	after, err := dependabot.Resolve(dir, "demo", eff)
	if err != nil {
		t.Fatal(err)
	}
	if before.Content != after.Content || !reflect.DeepEqual(before.Labels, after.Labels) {
		t.Errorf("before:\n%s%v\nafter:\n%s%v", before.Content, before.Labels, after.Content, after.Labels)
	}
	if !strings.Contains(after.Content, "/three") {
		t.Errorf("override not applied:\n%s", after.Content)
	}
}

func TestMigrate_SplitKeepsComments(t *testing.T) {
	policy := splitShared + "# above repositories\nrepositories:\n  # demo head\n  demo: # demo line\n    # inside\n" +
		"    ecosystems:\n      gomod:\n        - directory: /three\n  # trailing note about demo\n\n" +
		"  # api head\n  api:\n    labels:\n      infra: {color: \"bbbbbb\"}\n  # end of repositories\n"
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": policy, "repos/api.yaml": "description: api\n"})
	if _, err := Run(dir, "v0.7.1", "v0.8.0"); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range []string{"dependabot-policy.yaml", "dependabot/demo.yaml", "dependabot/api.yaml"} {
		files[f] = readFile(t, dir, f)
	}
	for c, home := range map[string]string{
		"# above repositories":       "dependabot-policy.yaml",
		"# demo head":                "dependabot/demo.yaml",
		"# demo line":                "dependabot/demo.yaml",
		"# inside":                   "dependabot/demo.yaml",
		"# trailing note about demo": "dependabot/demo.yaml",
		"# api head":                 "dependabot/api.yaml",
		"# end of repositories":      "dependabot/api.yaml",
	} {
		n := 0
		for _, b := range files {
			n += strings.Count(b, c)
		}
		if n != 1 || !strings.Contains(files[home], c) {
			t.Errorf("%q: %d copies, want one in %s:\n%v", c, n, home, files)
		}
	}
	// A comment before the first key stays above it, after the header.
	if got := files["dependabot/demo.yaml"]; !strings.HasPrefix(got, validate.Header("dependabot-repo", "v0.8.0")+"\n# demo head\n") {
		t.Errorf("dependabot/demo.yaml:\n%s", got)
	}
}

func TestMigrate_SplitIsIdempotent(t *testing.T) {
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": splitPolicy()})
	if _, err := Run(dir, "v0.7.1", "v0.8.0"); err != nil {
		t.Fatal(err)
	}
	first := snapshotTree(t, dir)
	changed, err := Run(dir, "v0.7.1", "v0.8.0")
	if err != nil || changed != nil {
		t.Fatalf("second run: changed %q, err %v", changed, err)
	}
	if got := snapshotTree(t, dir); !reflect.DeepEqual(got, first) {
		t.Errorf("second run changed files:\n%v\nwant:\n%v", got, first)
	}
}

// The split is a standing step: a config whose headers already name
// v0.8.0 still has its repositories entries moved.
func TestMigrate_SplitRunsFromCurrentVersion(t *testing.T) {
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": splitShared + "repositories:\n  demo:\n    labels: {deps: {color: \"aaaaaa\"}}\n"})
	for f, b := range snapshotTree(t, dir) {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(f)), []byte(replaceHeaderVersion(b, "v0.7.1", "v0.8.0")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	changed, err := Run(dir, "v0.8.0", "v0.8.0")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, dir, "dependabot/demo.yaml"), validate.Header("dependabot-repo", "v0.8.0")+"\nlabels: {deps: {color: \"aaaaaa\"}}\n"; got != want {
		t.Errorf("dependabot/demo.yaml:\n%s\nwant:\n%s", got, want)
	}
	if got := readFile(t, dir, "dependabot-policy.yaml"); strings.Contains(got, "repositories") {
		t.Errorf("repositories kept:\n%s", got)
	}
	if want := []string{"dependabot-policy.yaml", "dependabot/demo.yaml"}; !slices.Equal(changed, want) {
		t.Errorf("changed = %q, want %q", changed, want)
	}
}

// An empty repositories goes (the next schema refuses the key) with its
// comments kept, and writes no dependabot/ folder.
func TestMigrate_SplitDropsEmptyRepositories(t *testing.T) {
	for _, empty := range []string{"repositories: {}\n", "repositories:\n", "repositories: ~\n"} {
		dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": splitShared + "# note\n" + empty})
		if _, err := Run(dir, "v0.7.1", "v0.8.0"); err != nil {
			t.Fatalf("%q: %v", empty, err)
		}
		got := readFile(t, dir, "dependabot-policy.yaml")
		if strings.Contains(got, "repositories") || strings.Count(got, "# note") != 1 {
			t.Errorf("%q: dependabot-policy.yaml:\n%s", empty, got)
		}
		if !strings.HasPrefix(got, validate.Header("dependabot-policy", "v0.8.0")+"\n"+splitShared) {
			t.Errorf("%q: shared keys changed:\n%s", empty, got)
		}
		if _, err := os.Stat(filepath.Join(dir, "dependabot")); !os.IsNotExist(err) {
			t.Errorf("%q: dependabot/ written: %v", empty, err)
		}
	}
}

func TestMigrate_SplitRefusesExistingDifferentFile(t *testing.T) {
	for _, name := range []string{"demo", "Demo"} {
		dir := v07Tree(t, map[string]string{
			"dependabot-policy.yaml":       splitPolicy(),
			"dependabot/" + name + ".yaml": "labels: {deps: {color: \"cccccc\"}}\n",
		})
		before := snapshotTree(t, dir)
		_, err := Run(dir, "v0.7.1", "v0.8.0")
		if err == nil || !strings.Contains(err.Error(), "dependabot/"+name+".yaml already exists with other content") || !strings.Contains(err.Error(), "upgrade --from v0.7.1") {
			t.Errorf("%s: err = %v", name, err)
		}
		if got := snapshotTree(t, dir); !reflect.DeepEqual(got, before) {
			t.Errorf("%s: files changed after the refusal", name)
		}
	}
}

func TestMigrate_SplitRefusesBadKeys(t *testing.T) {
	for name, keys := range map[string][]string{"path": {"../x"}, "case": {"Web", "web"}} {
		policy := splitShared + "repositories:\n"
		for _, k := range keys {
			policy += "  " + strconv.Quote(k) + ":\n    labels: {deps: {color: \"aaaaaa\"}}\n"
		}
		dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": policy})
		before := snapshotTree(t, dir)
		if _, err := Run(dir, "v0.7.1", "v0.8.0"); err == nil || !strings.Contains(err.Error(), keys[len(keys)-1]) {
			t.Errorf("%s: err = %v", name, err)
		}
		if got := snapshotTree(t, dir); !reflect.DeepEqual(got, before) {
			t.Errorf("%s: files changed after the refusal", name)
		}
		if _, err := os.Stat(filepath.Join(dir, "dependabot")); !os.IsNotExist(err) {
			t.Errorf("%s: dependabot/ written: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "x.yaml")); !os.IsNotExist(err) {
			t.Errorf("%s: x.yaml written outside dependabot/", name)
		}
	}
}

func TestMigrate_SplitNoRepositoriesOnlyHeaders(t *testing.T) {
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": "# shared rules\n" + splitShared})
	before := readFile(t, dir, "dependabot-policy.yaml")
	if _, err := Run(dir, "v0.7.1", "v0.8.0"); err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, dir, "dependabot-policy.yaml"), replaceHeaderVersion(before, "v0.7.1", "v0.8.0"); got != want {
		t.Errorf("dependabot-policy.yaml:\n%s\nwant:\n%s", got, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "dependabot")); !os.IsNotExist(err) {
		t.Errorf("dependabot/ written: %v", err)
	}
}

// New files are written first and github-yaml.yaml last: a failed write
// leaves a tree a rerun from the old version finishes.
func TestMigrate_SplitWriteOrder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes read-only files")
	}
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": splitPolicy()})
	policy := filepath.Join(dir, "dependabot-policy.yaml")
	if err := os.Chmod(policy, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(dir, "v0.7.1", "v0.8.0"); err == nil {
		t.Fatal("Run succeeded although dependabot-policy.yaml is read-only")
	}
	if _, err := os.Stat(filepath.Join(dir, "dependabot", "demo.yaml")); err != nil {
		t.Errorf("dependabot/demo.yaml not written before the policy: %v", err)
	}
	if got := readFile(t, dir, "github-yaml.yaml"); !strings.Contains(got, "/v0.7.1/") {
		t.Errorf("github-yaml.yaml written before the failing file:\n%s", got)
	}
	if err := os.Chmod(policy, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(dir, "v0.7.1", "v0.8.0"); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if v, err := ConfigVersion(dir); v != "v0.8.0" || err != nil {
		t.Errorf("ConfigVersion after rerun = %q, %v", v, err)
	}
	if got := readFile(t, dir, "dependabot-policy.yaml"); strings.Contains(got, "repositories") {
		t.Errorf("repositories kept after rerun:\n%s", got)
	}
}

// splitAnchored shares an update block by anchor; demo uses it by alias
// and through a merge key.
const splitAnchored = `labels:
  deps: {color: "123456"}
ecosystems:
  gomod:
    - &base
      directory: /
      labels: [deps]
      schedule: {interval: weekly}
repositories:
  demo:
    ecosystems:
      gomod:
        - <<: *base
          directory: /three
        - *base
`

// An alias or merge key in a moved entry is expanded: the new file stands
// alone (an alias to an anchor in another file does not parse) and renders
// what the entry rendered.
func TestMigrate_SplitExpandsAliasesAndMergeKeys(t *testing.T) {
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": splitAnchored})
	eff := map[string]any{"dependabot": map[string]any{"ecosystems": []any{"gomod"}}}
	before, err := dependabot.Resolve(dir, "demo", eff)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(dir, "v0.7.1", "v0.8.0"); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, dir, "dependabot/demo.yaml")
	if strings.Contains(got, "*base") || strings.Contains(got, "&base") || strings.Contains(got, "<<") {
		t.Errorf("dependabot/demo.yaml keeps an alias, anchor or merge key:\n%s", got)
	}
	after, err := dependabot.Resolve(dir, "demo", eff)
	if err != nil {
		t.Fatal(err)
	}
	if before.Content != after.Content || !reflect.DeepEqual(before.Labels, after.Labels) {
		t.Errorf("before:\n%s\nafter:\n%s", before.Content, after.Content)
	}
	if !strings.Contains(after.Content, "/three") || strings.Count(after.Content, "interval: weekly") != 2 {
		t.Errorf("override not applied:\n%s", after.Content)
	}
}

// An explicit key wins over a merged one, wherever the merge key sits.
func TestMigrate_SplitMergeKeyExplicitWins(t *testing.T) {
	policy := splitShared + "multi-ecosystem-groups:\n  weekly: &grp {schedule: {interval: weekly}, labels: [deps]}\n" +
		"repositories:\n  demo:\n    multi-ecosystem-groups:\n      weekly:\n        labels: []\n        <<: *grp\n"
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": policy})
	if _, err := Run(dir, "v0.7.1", "v0.8.0"); err != nil {
		t.Fatal(err)
	}
	var rules dependabot.Rules
	if err := yaml.Unmarshal([]byte(readFile(t, dir, "dependabot/demo.yaml")), &rules); err != nil {
		t.Fatal(err)
	}
	g := rules.Groups["weekly"]
	if labels, ok := g["labels"].([]any); !ok || len(labels) != 0 || g["schedule"] == nil {
		t.Errorf("weekly = %v, want the explicit labels: [] and the merged schedule", g)
	}
}

// An anchor defined in one entry and used by another: each file gets its
// own copy.
func TestMigrate_SplitAnchorAcrossEntries(t *testing.T) {
	policy := splitShared + "repositories:\n  demo:\n    labels: &lab {infra: {color: \"bbbbbb\"}}\n  api:\n    labels: *lab\n"
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": policy, "repos/api.yaml": "description: api\n"})
	if _, err := Run(dir, "v0.7.1", "v0.8.0"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"dependabot/demo.yaml", "dependabot/api.yaml"} {
		got := readFile(t, dir, f)
		var rules dependabot.Rules
		if err := yaml.Unmarshal([]byte(got), &rules); err != nil || rules.Labels["infra"].Color != "bbbbbb" || strings.ContainsAny(got, "&*") {
			t.Errorf("%s (%v):\n%s", f, err, got)
		}
	}
}

// A shared key that uses an anchor defined inside repositories would point
// at nothing once the entry moves: refused, nothing written.
func TestMigrate_SplitRefusesAnchorUsedOutsideRepositories(t *testing.T) {
	// An alias must follow its anchor in the file.
	policy := "repositories:\n  demo:\n    labels: &lab {deps: {color: \"aaaaaa\"}}\n" +
		"labels: *lab\necosystems:\n  gomod:\n    - directory: /\n      labels: [deps]\n"
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": policy})
	before := snapshotTree(t, dir)
	_, err := Run(dir, "v0.7.1", "v0.8.0")
	if err == nil || !strings.Contains(err.Error(), "&lab") || !strings.Contains(err.Error(), "inline") {
		t.Errorf("err = %v, want a refusal naming &lab and saying to inline it", err)
	}
	if got := snapshotTree(t, dir); !reflect.DeepEqual(got, before) {
		t.Error("files changed after the refusal")
	}
}

// What the step writes must decode as the engine reads it: an entry with a
// key Rules does not know is refused, nothing written.
func TestMigrate_SplitRefusesUndecodableEntry(t *testing.T) {
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": splitShared + "repositories:\n  demo:\n    bogus: 1\n"})
	before := snapshotTree(t, dir)
	_, err := Run(dir, "v0.7.1", "v0.8.0")
	if err == nil || !strings.Contains(err.Error(), "dependabot/demo.yaml") || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("err = %v, want a refusal naming dependabot/demo.yaml and the key", err)
	}
	if got := snapshotTree(t, dir); !reflect.DeepEqual(got, before) {
		t.Error("files changed after the refusal")
	}
}

// A policy the engine's YAML decoder rejects is refused with its message
// before any node is walked: a self-referencing anchor would recurse
// forever, and an invalid merge would be dropped silently.
func TestMigrate_SplitRefusesUndecodablePolicy(t *testing.T) {
	for name, c := range map[string]struct{ policy, want string }{
		"self-referencing anchor": {splitShared + "repositories:\n  demo:\n    registries: &r {x: *r}\n", "contains itself"},
		"invalid merge":           {splitShared + "repositories:\n  demo:\n    multi-ecosystem-groups:\n      weekly:\n        <<: oops\n", "merge"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": c.policy})
			before := snapshotTree(t, dir)
			_, err := Run(dir, "v0.7.1", "v0.8.0")
			if err == nil || !strings.Contains(err.Error(), "dependabot-policy.yaml: ") || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want the decoder's %q", err, c.want)
			}
			if got := snapshotTree(t, dir); !reflect.DeepEqual(got, before) {
				t.Error("files changed after the refusal")
			}
		})
	}
}

// <<: [*a, *b]: the earlier source wins a key both define; a merge inside a
// merge source is expanded too. The moved entry renders as before.
func TestMigrate_SplitMergeSequenceAndNested(t *testing.T) {
	policy := `labels:
  deps: {color: "123456"}
multi-ecosystem-groups:
  a: &a {schedule: {interval: weekly}}
  b: &b {schedule: {interval: daily}, labels: [deps]}
  c: &c
    <<: *b
    commit-message: {prefix: deps}
ecosystems:
  gomod:
    - directory: /
      multi-ecosystem-group: both
repositories:
  demo:
    multi-ecosystem-groups:
      both:
        <<: [*a, *b]
      nested:
        <<: *c
    ecosystems:
      gomod:
        - directory: /
          multi-ecosystem-group: both
        - directory: /n
          multi-ecosystem-group: nested
`
	dir := v07Tree(t, map[string]string{"dependabot-policy.yaml": policy})
	eff := map[string]any{"dependabot": map[string]any{"ecosystems": []any{"gomod"}}}
	before, err := dependabot.Resolve(dir, "demo", eff)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(dir, "v0.7.1", "v0.8.0"); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, dir, "dependabot/demo.yaml")
	if strings.ContainsAny(got, "*&") || strings.Contains(got, "<<") {
		t.Errorf("dependabot/demo.yaml keeps an alias, anchor or merge key:\n%s", got)
	}
	var rules dependabot.Rules
	if err := yaml.Unmarshal([]byte(got), &rules); err != nil {
		t.Fatal(err)
	}
	if s := rules.Groups["both"]["schedule"].(map[string]any)["interval"]; s != "weekly" {
		t.Errorf("both.schedule.interval = %v, want weekly (the earlier source wins)", s)
	}
	if n := rules.Groups["nested"]; n["commit-message"] == nil || n["labels"] == nil {
		t.Errorf("nested = %v, want commit-message and the labels merged from b", n)
	}
	after, err := dependabot.Resolve(dir, "demo", eff)
	if err != nil {
		t.Fatal(err)
	}
	if before.Content != after.Content || !reflect.DeepEqual(before.Labels, after.Labels) {
		t.Errorf("before:\n%s\nafter:\n%s", before.Content, after.Content)
	}
}
