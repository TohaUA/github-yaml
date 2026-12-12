package validate

import (
	"os"
	"path/filepath"
	"slices"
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

// OpenTofu's yamldecode (go-cty-yaml) resolves plain scalars by YAML 1.1
// rules, yaml.v3 by YAML 1.2, so a plain scalar the two read differently
// would be validated as one value and planned as another: `description: yes`
// plans "true", a label key `no:` plans a label "false" (and labels are
// authoritative, so the live `no` label is deleted). Such plain scalars,
// keys and values, are refused; quoted they are accepted. Observed with
// OpenTofu v1.13.10: yes/on/y -> true, no/off/n -> false, 2024-01-01 ->
// "2024-01-01T00:00:00Z", 017 -> 17 (yaml.v3: 15), 0b101 and 1_000 stay
// strings (yaml.v3: 5, 1000), 1E1000 is a number (yaml.v3: a string),
// 0X1F, +0x1F, 0B1, 0O17 and +0o17 stay strings (yaml.v3: numbers; 0x1F and
// 0o17 are numbers to both), keys 1.0 / +12 -> "1" / "12", keys True / FALSE -> "true" / "false", and
// a null or ~ key fails yamldecode.
func TestYAML11PlainScalarsRefused(t *testing.T) {
	for _, tc := range []struct{ name, body, path string }{
		{"bool word value", "description: yes\n", "/description"},
		{"bool word value capitalised", "description: Off\n", "/description"},
		{"bool words in a list", "topics: [on, off]\n", "/topics/0"},
		{"bool word key", "labels:\n  no: {color: ffffff}\n", "/labels/no"},
		{"capitalised true key", "labels:\n  True: {color: ffffff}\n", "/labels/True"},
		{"upper true key", "labels:\n  TRUE: {color: ffffff}\n", "/labels/TRUE"},
		{"capitalised false key", "labels:\n  False: {color: ffffff}\n", "/labels/False"},
		{"upper false key", "labels:\n  FALSE: {color: ffffff}\n", "/labels/FALSE"},
		{"float key", "labels:\n  1.0: {color: ffffff}\n", "/labels/1.0"},
		{"signed int key", "labels:\n  +12: {color: ffffff}\n", "/labels/+12"},
		{"leading zero key", "labels:\n  017: {color: ffffff}\n", "/labels/017"},
		{"timestamp key", "labels:\n  2024-01-02: {color: ffffff}\n", "/labels/2024-01-02"},
		{"null key", "labels:\n  null: {color: ffffff}\n", "/labels/null"},
		{"tilde key", "labels:\n  ~: {color: ffffff}\n", "/labels/~0"},
		{"bool word key and value", "variables:\n  ON: yes\n", "/variables/ON"},
		{"timestamp value", "variables:\n  RELEASE_DATE: 2024-01-01\n", "/variables/RELEASE_DATE"},
		{"leading zero value", "variables:\n  OCT: 017\n", "/variables/OCT"},
		{"binary value", "variables:\n  BIN: 0b101\n", "/variables/BIN"},
		{"underscore value", "variables:\n  US: 1_000\n", "/variables/US"},
		{"overflowing float value", "variables:\n  BIG: 1E1000\n", "/variables/BIG"},
		{"integer 0X1F", "environments:\n  prod: {wait_timer: 0X1F}\n", "/environments/prod/wait_timer"},
		{"integer +0x1F", "environments:\n  prod: {wait_timer: +0x1F}\n", "/environments/prod/wait_timer"},
		{"integer -0x1F", "environments:\n  prod: {wait_timer: -0x1F}\n", "/environments/prod/wait_timer"},
		{"integer +0X1F", "environments:\n  prod: {wait_timer: +0X1F}\n", "/environments/prod/wait_timer"},
		{"integer 0B1", "environments:\n  prod: {wait_timer: 0B1}\n", "/environments/prod/wait_timer"},
		{"integer 0O17", "environments:\n  prod: {wait_timer: 0O17}\n", "/environments/prod/wait_timer"},
		{"integer +0o17", "environments:\n  prod: {wait_timer: +0o17}\n", "/environments/prod/wait_timer"},
		{"integer -0o17", "environments:\n  prod: {wait_timer: -0o17}\n", "/environments/prod/wait_timer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probs := tree(t, repo(tc.body))
			found := false
			for _, p := range probs {
				if p.Warning {
					t.Errorf("warning %+v, want an error", p)
				}
				if p.File == "repos/demo.yaml" && p.Path == tc.path && strings.Contains(p.Message, "quote it") {
					found = true
				}
			}
			if !found {
				t.Fatalf("no \"quote it\" problem at %s: %+v", tc.path, probs)
			}
		})
	}
	t.Run("defaults.yaml too", func(t *testing.T) {
		files := repo("description: x\n")
		files["defaults.yaml"] = header("repo") + "topics: [on]\n"
		p := only(t, tree(t, files))
		if p.File != "defaults.yaml" || p.Path != "/topics/0" || !strings.Contains(p.Message, "quote it") {
			t.Fatalf("got %+v", p)
		}
	})
}

// The same scalars quoted, and the plain forms both decoders agree on, are
// accepted.
func TestYAML11QuotedScalarsAccepted(t *testing.T) {
	body := `description: "yes"
homepage: 'Off'
topics: ["on", "off", "2024-01-01"]
archived: false
is_template: true
labels:
  "no": {color: ffffff}
  "1.0": {color: ffffff}
  "+12": {color: ffffff}
  "017": {color: ffffff}
  "2024-01-02": {color: ffffff}
  "null": {color: ffffff}
  "~": {color: ffffff}
  "true": {color: ffffff}
  "True": {color: ffffff}
  'FALSE': {color: ffffff}
  1: {color: ffffff}
  bug: {color: "000000", description: "1E1000"}
variables:
  "ON": "yes"
  RELEASE_DATE: "2024-01-01"
  OCT: "017"
  BIN: '0b101'
  US: "1_000"
  BIG: "1E1000"
  EMPTY: null
environments:
  prod: {wait_timer: 10}
  staging: {wait_timer: 0x1F}
  dev: {wait_timer: 0o17}
rulesets:
  main: {rules: {pull_request: {required_approvals: 0}}}
`
	if probs := tree(t, repo(body)); len(probs) != 0 {
		t.Fatalf("unexpected: %+v", probs)
	}
}

// Strings that only look like a binary number (0b2, 0b1_2, 0b_) are strings
// to yaml.v3 and to OpenTofu alike, and export writes them plain, so they are
// accepted in every position.
func TestYAML11BinaryLookalikesAccepted(t *testing.T) {
	for _, s := range []string{"0b2", "0b9", "0b12", "0b1_2", "0b_", "0b3_"} {
		t.Run(s, func(t *testing.T) {
			body := "description: " + s + "\ntopics: [" + s + "]\nlabels:\n  " + s + ": {color: ffffff}\nvariables:\n  V: " + s + "\n"
			if probs := tree(t, repo(body)); len(probs) != 0 {
				t.Fatalf("unexpected: %+v", probs)
			}
		})
	}
}

// fork.sync: off was a warning in v0.2.x (YAML 1.1 reads it as a boolean);
// since v0.3.0 it is an error like every other plain YAML 1.1 word, and the
// quoted form passes.
func TestYAML11ForkSyncIsAnError(t *testing.T) {
	p := only(t, tree(t, repo("visibility: public\nfork: {owner: o, repo: r, sync: off}\n")))
	if p.Warning || p.Path != "/fork/sync" || !strings.Contains(p.Message, "quote it") || strings.Contains(p.Message, "v0.3.0") {
		t.Fatalf("got %+v", p)
	}
	if probs := tree(t, repo("visibility: public\nfork: {owner: o, repo: r, sync: \"off\"}\n")); len(probs) != 0 {
		t.Fatalf("quoted off: %+v", probs)
	}
	// Elsewhere off is an error too.
	p = only(t, tree(t, repo("homepage: off\n")))
	if p.Warning {
		t.Fatalf("got %+v", p)
	}
}

// No false positives: every YAML file the engine ships (export goldens,
// compat fixtures, examples) has no error under checkFile with the schema
// its location maps to.
func TestShippedYAMLHasNoErrors(t *testing.T) {
	sch, err := loadSchemas(githubyaml.FS)
	if err != nil {
		t.Fatal(err)
	}
	schemaFor := func(p string) string {
		base := strings.TrimSuffix(filepath.Base(p), ".yaml")
		switch {
		case base == "github-yaml":
			return "config"
		case base == "defaults" || filepath.Base(filepath.Dir(p)) == "repos":
			return "repo"
		case filepath.Base(filepath.Dir(p)) == "org" && base == "rulesets":
			return "org-rulesets" // as validate's locate: repo files have rulesets
		case filepath.Base(filepath.Dir(p)) == "org":
			return base
		case base == "dependabot-policy":
			return "dependabot-policy"
		case filepath.Base(filepath.Dir(p)) == "dependabot":
			return "dependabot-repo"
		}
		return ""
	}
	n := 0
	for _, root := range []string{"../export/testdata", "../../compat", "../../examples"} {
		err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".yaml") {
				return err
			}
			name := schemaFor(p)
			if sch[name] == nil {
				t.Errorf("%s: no schema for this location", p)
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			n++
			for _, pr := range checkFile(target{p, name}, b, sch[name], Options{}) {
				if !pr.Warning {
					t.Errorf("%s", pr)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if n < 40 {
		t.Fatalf("only %d files checked; testdata moved?", n)
	}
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
	if probs := tree(t, repo("variables: {FOO: x, _B2: z}\n")); len(probs) != 0 {
		t.Errorf("uppercase names rejected: %+v", probs)
	}
}

// org/custom-properties.yaml is checked against the custom-properties
// schema: a valid file passes, and each broken definition is one problem at
// the definition's path.
func TestCustomPropertiesSchema(t *testing.T) {
	cp := func(body string) map[string]string {
		return withCfg(map[string]string{"org/custom-properties.yaml": header("custom-properties") + body})
	}
	valid := "tier:\n  value_type: single_select\n  allowed_values: [prod, staging, internal]\n  required: true\n  default_value: internal\n  description: Deployment tier\n  values_editable_by: org_actors\n" +
		"languages: {value_type: multi_select, allowed_values: [go, dart]}\n" +
		"team: {value_type: string}\n" +
		"public_ok: {value_type: true_false}\n" +
		"public_ok_select: {value_type: single_select, allowed_values: [\"true\", \"false\"], required: true, default_value: \"false\"}\n" +
		"docs_url: {value_type: url, values_editable_by: org_and_repo_actors}\n" +
		"cost_center$#_-9: {value_type: string, required: false}\n"
	if probs := tree(t, cp(valid)); len(probs) != 0 {
		t.Fatalf("valid custom-properties.yaml: %+v", probs)
	}
	if probs := tree(t, cp("{}\n")); len(probs) != 0 {
		t.Fatalf("empty custom-properties.yaml: %+v", probs)
	}
	for name, tc := range map[string]struct{ body, path string }{
		"missing value_type":               {"tier: {description: x}\n", "/tier"},
		"allowed_values on string":         {"team: {value_type: string, allowed_values: [a]}\n", "/team/allowed_values"},
		"select without allowed_values":    {"tier: {value_type: single_select}\n", "/tier"},
		"multi without allowed_values":     {"langs: {value_type: multi_select}\n", "/langs"},
		"required without default_value":   {"team: {value_type: string, required: true}\n", "/team"},
		"values_editable_by everyone":      {"team: {value_type: string, values_editable_by: everyone}\n", "/team/values_editable_by"},
		"unknown key":                      {"team: {value_type: string, regex: x}\n", "/team"},
		"unknown value_type":               {"team: {value_type: text}\n", "/team/value_type"},
		"default with several values":      {"langs: {value_type: multi_select, allowed_values: [go], default_value: [go]}\n", "/langs/default_value"},
		"true_false default not a boolean": {"ok: {value_type: true_false, default_value: \"yes\"}\n", "/ok/default_value"},
		"true_false with a default":        {"ok: {value_type: true_false, default_value: \"false\"}\n", "/ok/default_value"},
		"multi_select with a default":      {"langs: {value_type: multi_select, allowed_values: [go], default_value: go}\n", "/langs/default_value"},
		"required true_false":              {"ok: {value_type: true_false, required: true}\n", "/ok/required"},
		"required multi_select":            {"langs: {value_type: multi_select, allowed_values: [go], required: true}\n", "/langs/required"},
		"name with a space":                {"\"cost center\": {value_type: string}\n", ""},
		"name over 75 characters":          {strings.Repeat("a", 76) + ": {value_type: string}\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			p := only(t, tree(t, cp(tc.body)))
			if p.File != "org/custom-properties.yaml" || p.Path != tc.path || p.Warning {
				t.Fatalf("got %+v, want an error in org/custom-properties.yaml at %q", p, tc.path)
			}
		})
	}
}

// A key a conditional forbids is a false schema; validate names the key and
// points at the description instead of the library's "false schema" text, or
// a "'not' failed" from a {"not": {}} stand-in.
func TestCustomPropertiesForbiddenKeyMessage(t *testing.T) {
	files := withCfg(map[string]string{"org/custom-properties.yaml": header("custom-properties") +
		"team: {value_type: string, allowed_values: [a]}\n"})
	p := only(t, tree(t, files))
	want := Problem{File: "org/custom-properties.yaml", Path: "/team/allowed_values",
		Message: "not allowed here (see the schema description)"}
	if p != want {
		t.Fatalf("got %+v, want %+v", p, want)
	}
}

// GitHub refuses a default_value on a definition that is not required (422
// "Validation failed: Default value must be empty", verified against the
// GitHub REST API on 2026-12-05): default_value needs required: true, and
// validate says so at default_value.
func TestCustomPropertiesDefaultNeedsRequired(t *testing.T) {
	cp := func(body string) map[string]string {
		return withCfg(map[string]string{"org/custom-properties.yaml": header("custom-properties") + body})
	}
	for name, body := range map[string]string{
		"required left out":   "team: {value_type: string, default_value: core}\n",
		"required false":      "team: {value_type: string, required: false, default_value: core}\n",
		"single_select":       "tier: {value_type: single_select, allowed_values: [a, b], default_value: a}\n",
		"url, required false": "docs: {value_type: url, required: false, default_value: \"https://example.test\"}\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := only(t, tree(t, cp(body)))
			if p.File != "org/custom-properties.yaml" || !strings.HasSuffix(p.Path, "/default_value") || p.Warning {
				t.Fatalf("got %+v, want an error at default_value", p)
			}
			for _, w := range []string{"required: true", "Default value must be empty"} {
				if !strings.Contains(p.Message, w) {
					t.Errorf("message %q lacks %q", p.Message, w)
				}
			}
		})
	}
}

// A true_false or multi_select definition cannot have a default_value (nor,
// so, be required): provider v6.13.0 reads such a default back as "" and
// plans an update on every run. validate says why and what to use instead,
// not the schema library's generic text.
func TestCustomPropertiesNoDefaultMessage(t *testing.T) {
	cp := func(body string) map[string]string {
		return withCfg(map[string]string{"org/custom-properties.yaml": header("custom-properties") + body})
	}
	for name, tc := range map[string]struct{ body, path, typ, workaround string }{
		"true_false default":   {"ok: {value_type: true_false, default_value: \"false\"}\n", "/ok/default_value", "true_false", `single_select with allowed_values ["true", "false"]`},
		"multi_select default": {"langs: {value_type: multi_select, allowed_values: [go, dart], default_value: [go, dart]}\n", "/langs/default_value", "multi_select", "single_select"},
		"true_false required":  {"ok: {value_type: true_false, required: true}\n", "/ok/required", "true_false", `single_select with allowed_values ["true", "false"]`},
	} {
		t.Run(name, func(t *testing.T) {
			p := only(t, tree(t, cp(tc.body)))
			if p.Path != tc.path {
				t.Fatalf("got %+v, want a problem at %q", p, tc.path)
			}
			for _, w := range []string{tc.typ, "v6.13.0", "every", tc.workaround} {
				if !strings.Contains(p.Message, w) {
					t.Errorf("message %q lacks %q", p.Message, w)
				}
			}
		})
	}
	// Both keys set: one problem each, still with the reason.
	probs := tree(t, cp("ok: {value_type: true_false, required: true, default_value: \"false\"}\n"))
	if len(probs) != 2 || probs[0].Path != "/ok/default_value" || probs[1].Path != "/ok/required" {
		t.Fatalf("got %+v, want problems at /ok/default_value and /ok/required", probs)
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

// github-yaml.yaml ci: the schema takes it for kind user with state git and
// for kind org with state git when ci.runner is set, and nowhere else.
func TestConfigCI(t *testing.T) {
	const backend = "backend: {bucket: b, endpoint: \"https://s3.example.test\", region: main, key_prefix: github/acme-org}\n"
	cfgTree := func(body string) map[string]string {
		return map[string]string{"github-yaml.yaml": header("config") + body}
	}
	for name, body := range map[string]string{
		"org git runner":    "owner: acme-org\nkind: org\nstate: {mode: git}\nci: {runner: example-runner-set}\n",
		"org git private":   "owner: acme-org\nkind: org\nstate: {mode: git}\nrepos: {visibility: private}\nci: {runner: example-runner-set}\n",
		"user git empty ci": "owner: example-user\nkind: user\nstate: {mode: git}\nci: {}\n",
		"user git auto":     "owner: example-user\nkind: user\nstate: {mode: git}\nci: {unsafe: auto}\n",
		"user git hold":     "owner: example-user\nkind: user\nstate: {mode: git}\nrepos: {visibility: public}\nci: {unsafe: hold}\n",
		"user git all auto": "owner: example-user\nkind: user\nstate: {mode: git}\nrepos: {visibility: all}\nci: {unsafe: auto}\n",
		"org git auto":      "owner: acme-org\nkind: org\nstate: {mode: git}\nci: {runner: example-runner-set, unsafe: auto}\n",
	} {
		if probs := tree(t, cfgTree(body)); len(probs) != 0 {
			t.Errorf("%s: unexpected %+v", name, probs)
		}
	}
	for name, body := range map[string]string{
		"org git empty ci":       "owner: acme-org\nkind: org\nstate: {mode: git}\nci: {}\n",
		"org git public ci":      "owner: acme-org\nkind: org\nstate: {mode: git}\nrepos: {visibility: public}\nci: {runner: example-runner-set}\n",
		"org s3 runner":          "owner: acme-org\nkind: org\n" + backend + "ci: {runner: example-runner-set}\n",
		"org explicit s3 runner": "owner: acme-org\nkind: org\nstate: {mode: s3}\n" + backend + "ci: {runner: example-runner-set}\n",
		"user s3 ci":             "owner: example-user\nkind: user\n" + backend + "ci: {runner: example-runner-set}\n",
		"unsafe unknown":         "owner: example-user\nkind: user\nstate: {mode: git}\nci: {unsafe: always}\n",
		"unsafe auto public":     "owner: example-user\nkind: user\nstate: {mode: git}\nrepos: {visibility: public}\nci: {unsafe: auto}\n",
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

func TestValidate_FeaturesDownloadsRemoved(t *testing.T) {
	const msg = "features.downloads was removed in v0.5.0 (the provider deprecates has_downloads); delete it, or run github-yaml upgrade"
	files := repo("features:\n  wiki: false\n  downloads: true\n")
	files["repos/a.yaml"] = files["repos/demo.yaml"]
	delete(files, "repos/demo.yaml")
	files["defaults.yaml"] = header("repo") + "features: {downloads: false}\n"
	probs := tree(t, files)
	if len(probs) != 2 {
		t.Fatalf("want 2 problems, got %d: %+v", len(probs), probs)
	}
	for i, file := range []string{"defaults.yaml", "repos/a.yaml"} {
		want := Problem{File: file, Path: "/features/downloads", Message: msg}
		if probs[i] != want {
			t.Errorf("problem %d = %+v, want %+v", i, probs[i], want)
		}
	}
}

// org/rulesets.yaml is checked against the org-rulesets schema: a valid file
// passes, and each key the org contract does not have is one problem at its
// path. repositories (exactly one of properties or names) and the property
// conditions are Semantic's (TestSemantic_OrgRulesets).
func TestOrgRulesetsSchema(t *testing.T) {
	rs := func(body string) map[string]string {
		return withCfg(map[string]string{
			"org/custom-properties.yaml": cpDefs,
			"org/rulesets.yaml":          header("org-rulesets") + body,
		})
	}
	valid := "prod-main:\n  target: branch\n  enforcement: active\n  include: [\"~DEFAULT_BRANCH\", release/*]\n  exclude: []\n" +
		"  bypass:\n    - {actor_type: OrganizationAdmin, mode: always}\n    - {actor_type: Team, actor_id: 42, mode: pull_request}\n" +
		"  repositories:\n    properties:\n      include: [{name: tier, values: [prod]}, {name: langs, values: [go, dart]}]\n      exclude: [{name: team, values: [sandbox]}]\n" +
		"  rules:\n    creation: true\n    update: false\n    deletion: true\n    non_fast_forward: true\n    required_linear_history: true\n    required_signatures: false\n" +
		"    pull_request: {required_approvals: 1, dismiss_stale: true, code_owner_review: false, last_push_approval: true, resolve_threads: true}\n" +
		"    required_checks: {strict: true, checks: [{context: ci}, {context: lint, integration_id: 15368}]}\n" +
		"tags:\n  target: tag\n  include: [\"~ALL\"]\n  repositories:\n    names: {include: [\"~ALL\"], exclude: [sandbox-*], protected: true}\n  rules: {deletion: true}\n"
	if probs := tree(t, rs(valid)); len(probs) != 0 {
		t.Fatalf("valid rulesets.yaml: %+v", probs)
	}
	if probs := tree(t, rs("{}\n")); len(probs) != 0 {
		t.Fatalf("empty rulesets.yaml: %+v", probs)
	}
	names := "  repositories: {names: {include: [\"~ALL\"]}}\n"
	for name, tc := range map[string]struct{ body, path string }{
		"update_allows_fetch_and_merge": {"main:\n" + names + "  rules: {update: true, update_allows_fetch_and_merge: true}\n", "/main/rules"},
		"target push":                   {"main:\n  target: push\n" + names, "/main/target"},
		"no repositories":               {"main:\n  target: branch\n", "/main"},
		"unknown repositories key":      {"main:\n  repositories: {ids: [1]}\n", "/main/repositories"},
		"names without include":         {"main:\n  repositories: {names: {exclude: [a]}}\n", "/main/repositories/names"},
		"property values not a list":    {"main:\n  repositories: {properties: {include: [{name: tier, values: prod}]}}\n", "/main/repositories/properties/include/0/values"},
		"property selection as a map":   {"main:\n  repositories: {properties: {include: {tier: [prod]}}}\n", "/main/repositories/properties/include"},
		"property condition extra key":  {"main:\n  repositories: {properties: {include: [{name: tier, values: [prod], source: custom}]}}\n", "/main/repositories/properties/include/0"},
		"property condition no values":  {"main:\n  repositories: {properties: {include: [{name: tier}]}}\n", "/main/repositories/properties/include/0"},
		"bypass User":                   {"main:\n" + names + "  bypass: [{actor_type: User, actor_id: 1, mode: always}]\n", "/main/bypass/0/actor_type"},
		"bypass without mode":           {"main:\n" + names + "  bypass: [{actor_type: OrganizationAdmin}]\n", "/main/bypass/0"},
	} {
		t.Run(name, func(t *testing.T) {
			p := only(t, tree(t, rs(tc.body)))
			if p.File != "org/rulesets.yaml" || p.Path != tc.path || p.Warning {
				t.Fatalf("got %+v, want an error in org/rulesets.yaml at %q", p, tc.path)
			}
		})
	}
}

// org.yaml oidc: two optional lists. A claim key takes only alphanumerics
// and underscores (GitHub's REST description,
// oidc/update-oidc-custom-sub-template-for-org), and the provider requires
// at least one (include_claim_keys MinItems 1).
func TestOIDCSchema(t *testing.T) {
	org := func(body string) map[string]string {
		return withCfg(map[string]string{
			"org/custom-properties.yaml": cpDefs,
			"org/org.yaml":               header("org") + body,
		})
	}
	for name, body := range map[string]string{
		"both":           "oidc:\n  custom_properties: [tier, team]\n  subject_claims: [repo, context, repo_property_tier]\n",
		"empty list":     "oidc:\n  custom_properties: []\n",
		"subject only":   "oidc:\n  subject_claims: [repository_owner_id]\n",
		"empty oidc map": "oidc: {}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if probs := tree(t, org(body)); len(probs) != 0 {
				t.Fatalf("valid org.yaml: %+v", probs)
			}
		})
	}
	for name, tc := range map[string]struct{ body, path string }{
		"unknown key":            {"oidc:\n  use_immutable_subject: true\n", "/oidc"},
		"subject_claims empty":   {"oidc:\n  subject_claims: []\n", "/oidc/subject_claims"},
		"claim key charset":      {"oidc:\n  subject_claims: [repo, job-workflow-ref]\n", "/oidc/subject_claims/1"},
		"property not string":    {"oidc:\n  custom_properties: [{tier: x}]\n", "/oidc/custom_properties/0"},
		"property empty":         {"oidc:\n  custom_properties: [\"\"]\n", "/oidc/custom_properties/0"},
		"custom_properties null": {"oidc:\n  custom_properties: null\n", "/oidc/custom_properties"},
	} {
		t.Run(name, func(t *testing.T) {
			p := only(t, tree(t, org(tc.body)))
			if p.File != "org/org.yaml" || p.Path != tc.path || p.Warning {
				t.Fatalf("got %+v, want an error in org/org.yaml at %q", p, tc.path)
			}
		})
	}
}

// dependabot/<repo>.yaml is validated against schema dependabot-repo, with
// the same header rules as every other config file.
func TestTree_DependabotRepoFileSchema(t *testing.T) {
	const file = "dependabot/demo.yaml"
	files := func(body string) map[string]string {
		return withCfg(map[string]string{
			"repos/demo.yaml": header("repo") + "description: demo\n",
			file:              body,
		})
	}
	onFile := func(probs []Problem) []Problem {
		var out []Problem
		for _, p := range probs {
			if p.File == file {
				out = append(out, p)
			}
		}
		return out
	}
	t.Run("unknown key", func(t *testing.T) {
		p := only(t, onFile(tree(t, files(header("dependabot-repo")+"repositories: {}\n"))))
		if p.Warning {
			t.Fatalf("want an error, got %+v", p)
		}
	})
	t.Run("missing header", func(t *testing.T) {
		p := only(t, onFile(tree(t, files("labels: {}\n"))))
		if !strings.Contains(p.Message, "missing `# yaml-language-server") {
			t.Fatalf("message %q", p.Message)
		}
	})
	t.Run("wrong schema name", func(t *testing.T) {
		p := only(t, onFile(tree(t, files(header("repo")+"labels: {}\n"))))
		if !strings.Contains(p.Message, `names schema "repo" but this file is validated as "dependabot-repo"`) {
			t.Fatalf("message %q", p.Message)
		}
	})
	t.Run("valid", func(t *testing.T) {
		body := header("dependabot-repo") + "ecosystems:\n  gomod:\n    - directory: /\n      schedule: {interval: weekly}\n"
		if got := onFile(tree(t, files(body))); len(got) != 0 {
			t.Fatalf("problems %+v, want none", got)
		}
	})
	t.Run("block without schedule", func(t *testing.T) {
		body := header("dependabot-repo") + "ecosystems:\n  gomod:\n    - directory: /\n"
		if got := onFile(tree(t, files(body))); len(got) == 0 {
			t.Fatal("want a problem: a block needs schedule or multi-ecosystem-group")
		}
	})
}

// Locate lists dependabot/<n>.yaml (direct children, .yaml only) under schema
// dependabot-repo, after dependabot-policy.yaml and before defaults.yaml.
func TestLocate_ListsDependabotFiles(t *testing.T) {
	dir := writeDir(t, withCfg(map[string]string{
		"dependabot-policy.yaml": header("dependabot-policy"),
		"defaults.yaml":          header("repo"),
		"repos/demo.yaml":        header("repo"),
		"dependabot/demo.yaml":   header("dependabot-repo"),
		"dependabot/sub/x.yaml":  header("dependabot-repo"),
		"dependabot/x.yml":       header("dependabot-repo"),
	}))
	files, schemas, err := Locate(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"github-yaml.yaml", "dependabot-policy.yaml", "dependabot/demo.yaml", "defaults.yaml", "repos/demo.yaml"}
	if !slices.Equal(files, want) {
		t.Fatalf("files %q, want %q", files, want)
	}
	if schemas[2] != "dependabot-repo" {
		t.Fatalf("schema of %s = %q, want dependabot-repo", files[2], schemas[2])
	}
}

// A regular file named dependabot is a finding, not an error that stops
// validate. It is reported once, on dependabot, also when a repository
// selects an ecosystem (and so reads the folder).
func TestTree_DependabotNotADirectory(t *testing.T) {
	policy := header("dependabot-policy") + "ecosystems:\n  gomod:\n    - directory: /\n      schedule: {interval: weekly}\n"
	for name, files := range map[string]map[string]string{
		"selects nothing": {"repos/demo.yaml": header("repo") + "description: demo\n"},
		"selects gomod":   {"repos/demo.yaml": header("repo") + "dependabot: {ecosystems: [gomod]}\n", "dependabot-policy.yaml": policy},
	} {
		t.Run(name, func(t *testing.T) {
			files["dependabot"] = "x\n"
			p := only(t, tree(t, withCfg(files)))
			if p.File != "dependabot" || p.Warning || !strings.Contains(p.Message, "must be a directory") {
				t.Fatalf("problem %+v, want an error on dependabot: must be a directory", p)
			}
		})
	}
}
