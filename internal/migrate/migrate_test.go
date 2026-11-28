package migrate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	if len(Registry) != 0 {
		t.Fatalf("Registry must be empty in v0.1.0, has %d", len(Registry))
	}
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
	for _, v := range []string{"v0.0.0-20261128000000-abcdef123456", "main", "v1.0.0-rc.1"} {
		before := readFile(t, dir, "repos/demo.yaml")
		if _, err := Run(dir, v, "v0.2.0"); err == nil || !strings.Contains(err.Error(), "cannot order") {
			t.Errorf("from %q: err = %v, want cannot order", v, err)
		}
		if readFile(t, dir, "repos/demo.yaml") != before {
			t.Errorf("from %q: files changed after a refusal", v)
		}
	}
	Registry = []Migration{{From: "v0.1.0", To: "v0.2.0-rc.1", Apply: nil}}
	if _, err := Run(dir, "v0.1", "v0.3.0"); err == nil {
		t.Error("an unorderable registered migration was accepted")
	}
}
