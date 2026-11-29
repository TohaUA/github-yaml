package validate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
)

const hdr = "# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/v0.0.2/schema/%s.schema.json\n"

func header(name string) string { return strings.Replace(hdr, "%s", name, 1) }

// tree writes files (path -> content) into a temp dir and validates it as
// running version v0.0.2.
func tree(t *testing.T, files map[string]string) []Problem {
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
	probs, err := TreeOptions(dir, githubyaml.FS, Options{RunningVersion: "v0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	return probs
}

const cfg = `owner: acme-org
kind: org
backend: {bucket: b, endpoint: "https://s3.example.test", region: main, key_prefix: github/acme-org}
`

func withCfg(files map[string]string) map[string]string {
	files["github-yaml.yaml"] = header("config") + cfg
	return files
}

func repo(body string) map[string]string {
	return withCfg(map[string]string{"repos/demo.yaml": header("repo") + body})
}

func only(t *testing.T, probs []Problem) Problem {
	t.Helper()
	if len(probs) != 1 {
		t.Fatalf("want exactly 1 problem, got %d: %+v", len(probs), probs)
	}
	return probs[0]
}

func TestValidTreeHasNoProblems(t *testing.T) {
	files := repo("description: demo\nfeatures: {wiki: false}\n")
	files["defaults.yaml"] = header("repo") + "visibility: private\n"
	files["org/members.yaml"] = header("members") + "jdoe: member\n"
	if probs := tree(t, files); len(probs) != 0 {
		t.Fatalf("unexpected: %+v", probs)
	}
}

func TestSchemaProblems(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		file  string
		path  string
		msg   string
	}{
		{"unknown feature", repo("features: {wikii: false}\n"), "repos/demo.yaml", "/features", "wikii"},
		{"unknown rule", repo("rulesets: {main: {rules: {pullrequest: {}}}}\n"), "repos/demo.yaml", "/rulesets/main/rules", "pullrequest"},
		{"internal visibility", repo("visibility: internal\n"), "repos/demo.yaml", "/visibility", ""},
		{"yaml 1.1 boolean", repo("features: {wiki: yes}\n"), "repos/demo.yaml", "/features/wiki", ""},
		{"owner role", withCfg(map[string]string{"org/members.yaml": header("members") + "jdoe: owner\n"}), "org/members.yaml", "/jdoe", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := only(t, tree(t, tc.files))
			if p.Warning {
				t.Fatalf("schema problem must not be a warning: %+v", p)
			}
			if p.File != tc.file || p.Path != tc.path || !strings.Contains(p.Message, tc.msg) {
				t.Fatalf("got %+v, want file %q path %q msg containing %q", p, tc.file, tc.path, tc.msg)
			}
		})
	}
}

func TestEmptyFilesAreEmptyObjects(t *testing.T) {
	files := withCfg(map[string]string{
		"repos/comment.yaml": header("repo"),
		"repos/zero.yaml":    "",
	})
	if probs := tree(t, files); len(probs) != 0 {
		t.Fatalf("unexpected: %+v", probs)
	}
}

func TestMalformedYAML(t *testing.T) {
	p := only(t, tree(t, repo("features: [unclosed\n")))
	if p.File != "repos/demo.yaml" || p.Warning || p.Message == "" {
		t.Fatalf("got %+v", p)
	}
}

func TestNonMappingDocumentFailsSchema(t *testing.T) {
	p := only(t, tree(t, repo("- a\n- b\n")))
	if p.Path != "" || p.Warning {
		t.Fatalf("got %+v", p)
	}
}

func TestHeader(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		p := only(t, tree(t, withCfg(map[string]string{"repos/demo.yaml": "description: x\n"})))
		if p.Warning || !strings.Contains(p.Message, "yaml-language-server") {
			t.Fatalf("got %+v", p)
		}
	})
	t.Run("version mismatch is a warning", func(t *testing.T) {
		old := strings.Replace(header("repo"), "v0.0.2", "v0.0.1", 1)
		p := only(t, tree(t, withCfg(map[string]string{"repos/demo.yaml": old + "description: x\n"})))
		if !p.Warning || !strings.Contains(p.Message, "v0.0.1") || !strings.Contains(p.Message, "v0.0.2") {
			t.Fatalf("got %+v", p)
		}
	})
	t.Run("devel skips the comparison", func(t *testing.T) {
		dir := t.TempDir()
		old := strings.Replace(header("config"), "v0.0.2", "v0.0.1", 1)
		if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(old+cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		probs, err := TreeOptions(dir, githubyaml.FS, Options{RunningVersion: "(devel)"})
		if err != nil || len(probs) != 0 {
			t.Fatalf("probs %+v err %v", probs, err)
		}
	})
	t.Run("name must match location", func(t *testing.T) {
		p := only(t, tree(t, withCfg(map[string]string{"repos/demo.yaml": header("org") + "description: x\n"})))
		if p.Warning || !strings.Contains(p.Message, `"org"`) {
			t.Fatalf("got %+v", p)
		}
	})
	t.Run("package variable feeds Tree", func(t *testing.T) {
		old := RunningVersion
		t.Cleanup(func() { RunningVersion = old })
		RunningVersion = "v0.0.9"
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(header("config")+cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		probs, err := Tree(dir, githubyaml.FS)
		if err != nil {
			t.Fatal(err)
		}
		if p := only(t, probs); !p.Warning {
			t.Fatalf("got %+v", p)
		}
	})
}

func TestYAMLRestrictions(t *testing.T) {
	tests := []struct {
		name string
		body string
		msg  string
	}{
		{"duplicate key", "description: a\ndescription: b\n", "duplicate"},
		{"anchor and alias", "features: &x {wiki: true}\nsecurity: *x\n", "anchor"},
		{"merge key", "features: &x {wiki: true}\nsecurity:\n  <<: *x\n", "merge"},
		{"explicit tag", "description: !!str 1\n", "tag"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			probs := tree(t, repo(tc.body))
			if len(probs) == 0 {
				t.Fatal("want a problem")
			}
			found := false
			for _, p := range probs {
				if p.Warning {
					t.Fatalf("restriction must not be a warning: %+v", p)
				}
				if strings.Contains(strings.ToLower(p.Message), tc.msg) {
					found = true
				}
			}
			if !found {
				t.Fatalf("no problem mentions %q: %+v", tc.msg, probs)
			}
		})
	}
	t.Run("alias is reported on its own", func(t *testing.T) {
		probs := tree(t, repo("features: &x {wiki: true}\nsecurity: *x\n"))
		var anchor, alias bool
		for _, p := range probs {
			anchor = anchor || strings.Contains(p.Message, "anchor")
			alias = alias || strings.Contains(p.Message, "alias")
		}
		if !anchor || !alias {
			t.Fatalf("anchor=%v alias=%v: %+v", anchor, alias, probs)
		}
	})
}

func TestMissingConfigFile(t *testing.T) {
	probs := tree(t, map[string]string{"repos/demo.yaml": header("repo") + "description: x\n"})
	p := only(t, probs)
	if p.File != "github-yaml.yaml" || p.Warning {
		t.Fatalf("got %+v", p)
	}
}

func TestProblemString(t *testing.T) {
	got := Problem{File: "repos/demo.yaml", Path: "/features", Message: "bad"}.String()
	if got != "repos/demo.yaml:/features: bad" {
		t.Fatalf("got %q", got)
	}
}

// rename markers and forget tombstones are plain YAML without a $schema
// header; validate (and upgrade, through Locate) leaves them alone.
func TestMarkersAndTombstonesIgnored(t *testing.T) {
	files := repo("description: demo\n")
	files["renamed/old.yaml"] = "to: demo\nrenamed_on: \"2026-11-28\"\n"
	files["forgotten/gone.yaml"] = "forgotten_on: \"2026-11-28\"\nreason: other\nnew_location: null\nstate_key: null\noriginal_key: github/acme-org/repos/gone.tfstate\n"
	if probs := tree(t, files); len(probs) != 0 {
		t.Fatalf("problems: %+v", probs)
	}
	dir := t.TempDir()
	for p, c := range files {
		full := filepath.Join(dir, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	got, _, err := Locate(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range got {
		if strings.HasPrefix(f, "renamed/") || strings.HasPrefix(f, "forgotten/") {
			t.Errorf("Locate lists %s", f)
		}
	}
}

// GitHub stores Actions variable names uppercase, so a lowercase key could
// never meet its live variable at import: the schema rejects it.
func TestVariableNamesUppercase(t *testing.T) {
	p := only(t, tree(t, repo("variables: {foo: x}\n")))
	if p.File != "repos/demo.yaml" || !strings.Contains(p.String(), "foo") {
		t.Errorf("problem %q does not name foo", p.String())
	}
	if probs := tree(t, repo("variables: {FOO: x, _B2: y}\n")); len(probs) != 0 {
		t.Errorf("uppercase names rejected: %+v", probs)
	}
}

// github-yaml.yaml: state.mode and repos.visibility are accepted; backend is
// required for s3 (also when state is absent) and refused for git; unknown
// keys and values under state and repos are problems.
func TestConfigStateAndScope(t *testing.T) {
	cfgTree := func(body string) map[string]string {
		return map[string]string{"github-yaml.yaml": header("config") + "owner: acme-org\nkind: org\n" + body}
	}
	const backend = "backend: {bucket: b, endpoint: \"https://s3.example.test\", region: main, key_prefix: github/acme-org}\n"
	for name, body := range map[string]string{
		"git":                 "state: {mode: git}\n",
		"git public":          "state: {mode: git}\nrepos: {visibility: public}\n",
		"s3 explicit private": "state: {mode: s3}\nrepos: {visibility: private}\n" + backend,
		"s3 by default":       "repos: {visibility: all}\n" + backend,
	} {
		if probs := tree(t, cfgTree(body)); len(probs) != 0 {
			t.Errorf("%s: unexpected %+v", name, probs)
		}
	}
	for name, body := range map[string]string{
		"git with backend":    "state: {mode: git}\n" + backend,
		"s3 without backend":  "state: {mode: s3}\n",
		"no state no backend": "",
		"unknown mode":        "state: {mode: gcs}\n" + backend,
		"unknown state key":   "state: {mode: git, branch: x}\n",
		"unknown scope":       "state: {mode: git}\nrepos: {visibility: internal}\n",
		"unknown repos key":   "state: {mode: git}\nrepos: {visibility: all, x: 1}\n",
		"s3 public":           "state: {mode: s3}\nrepos: {visibility: public}\n" + backend,
		"default s3 public":   "repos: {visibility: public}\n" + backend,
	} {
		probs := tree(t, cfgTree(body))
		if len(probs) == 0 {
			t.Errorf("%s: no problem reported", name)
		}
		for _, p := range probs {
			if p.File != "github-yaml.yaml" {
				t.Errorf("%s: problem in %s: %+v", name, p.File, p)
			}
		}
	}
}
