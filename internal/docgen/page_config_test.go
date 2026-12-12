package docgen

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// cfgShapePaths is the path set of a JSON Schema document, by the same walk
// as schemaShape in internal/schema_sync_test.go (which this package cannot
// import): local $refs resolved, "*" for a map element, "[]" for a list
// element, and no element path below a map or list of scalars.
func cfgShapePaths(t *testing.T, file string) []string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	defs, _ := doc["$defs"].(map[string]any)
	resolve := func(n map[string]any) map[string]any {
		for {
			ref, ok := n["$ref"].(string)
			if !ok {
				return n
			}
			n = defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
		}
	}
	join := func(base, elem string) string {
		if base == "" {
			return elem
		}
		return base + "." + elem
	}
	structured := func(n map[string]any) bool {
		el := resolve(n)
		return el["properties"] != nil || el["additionalProperties"] != nil || el["items"] != nil
	}
	var out []string
	var walk func(n map[string]any, path string)
	walk = func(n map[string]any, path string) {
		out = append(out, path)
		n = resolve(n)
		if props, ok := n["properties"].(map[string]any); ok {
			for name, p := range props {
				walk(p.(map[string]any), join(path, name))
			}
		}
		if ap, ok := n["additionalProperties"].(map[string]any); ok {
			if !structured(ap) {
				return
			}
			walk(ap, join(path, "*"))
		}
		if it, ok := n["items"].(map[string]any); ok && structured(it) {
			walk(it, join(path, "[]"))
		}
	}
	walk(doc, "")
	slices.Sort(out)
	return out
}

// cfgRows maps the Key cell of every table row of a config page to the
// row's cells (Key, Type, Default, Description), the Key without backticks.
func cfgRows(page string) map[string][]string {
	rows := map[string][]string{}
	for _, l := range strings.Split(page, "\n") {
		if !strings.HasPrefix(l, "| `") {
			continue
		}
		cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(l, "| "), " |"), " | ")
		rows[strings.Trim(cells[0], "`")] = cells
	}
	return rows
}

// cfgMissingRows returns the paths (other than the root "") that have no
// row on page.
func cfgMissingRows(paths []string, page string) []string {
	rows := cfgRows(page)
	var missing []string
	for _, p := range paths {
		if _, ok := rows[p]; p != "" && !ok {
			missing = append(missing, p)
		}
	}
	return missing
}

func cfgRender(t *testing.T, name string) string {
	t.Helper()
	for _, c := range configPages {
		if c.name == name {
			b, err := renderConfigPage(repoRoot, c)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
	t.Fatalf("no config page %q", name)
	return ""
}

func TestConfigPages_EveryKeyHasARow(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot, "schema", "*.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(configPages) {
		t.Fatalf("%d schemas, %d config pages: every schema/*.schema.json needs a page", len(files), len(configPages))
	}
	total := 0
	for _, c := range configPages {
		paths := cfgShapePaths(t, filepath.Join(repoRoot, filepath.FromSlash(c.schema)))
		total += len(paths)
		page := cfgRender(t, c.name)
		for _, p := range cfgMissingRows(paths, page) {
			t.Errorf("docs/reference/config/%s.md has no row for %s (%s)", c.name, p, c.schema)
		}
	}
	if total < 150 {
		t.Fatalf("suspiciously few schema paths: %d", total)
	}
}

// The row check can fail: a page without the visibility row is reported,
// and only for that row.
func TestConfigPages_MissingRowIsReported(t *testing.T) {
	page := cfgRender(t, "repo")
	var kept []string
	for _, l := range strings.Split(page, "\n") {
		if !strings.HasPrefix(l, "| `visibility` |") {
			kept = append(kept, l)
		}
	}
	paths := cfgShapePaths(t, filepath.Join(repoRoot, "schema", "repo.schema.json"))
	got := cfgMissingRows(paths, strings.Join(kept, "\n"))
	if !slices.Equal(got, []string{"visibility"}) {
		t.Fatalf("missing rows = %v, want [visibility]", got)
	}
}

func TestConfigPages_ModuleDefault(t *testing.T) {
	cases := []struct{ page, key, want string }{
		{"repo", "visibility", "`private`"},          // optional(string, "private")
		{"repo", "description", "`null`"},            // optional(string): null, no default
		{"repo", "template", "`null`"},               // optional(object({...}))
		{"repo", "template.owner", "required"},       // owner = string
		{"repo", "features", "`{}`"},                 // optional(object({...}), {})
		{"repo", "features.discussions", "`false`"},  // optional(bool, false)
		{"repo", "topics", "`[]`"},                   // optional(list(string), [])
		{"repo", "rulesets.*.enforcement", "`null`"}, // optional(string)
		{"repo", "merge.squash_title", "`COMMIT_OR_PR_TITLE`"},
		{"repo", "community", "not managed"}, // API step, not the module
		{"repo", "community.fork_pr_approval", "not managed"},
		{"repo", "dependabot", "not managed"},
		{"repo", "dependabot.ecosystems", "required"}, // required when dependabot is set
		{"org", "protected_admins", "`[]`"},           // variable default
		{"org", "settings", "`{}`"},
		{"org", "oidc", "`{}`"},
		{"org", "oidc.subject_claims", "`null`"},
		{"org", "oidc.custom_properties", "not managed"}, // API step, not the module
		{"custom-properties", "*.required", "`false`"},
		{"org-rulesets", "*.repositories", "required"},
		{"members", "*", ""}, // a map element has no default
		{"teams", "*.name", "required"},
		{"runner-groups", "*.allows_public_repositories", "`false`"},
		{"github-yaml", "env_file", "`op.env`"}, // schema default
		{"github-yaml", "owner", "required"},
		{"github-yaml", "ci.watch", "not set"},
	}
	for _, c := range cases {
		row, ok := cfgRows(cfgRender(t, c.page))[c.key]
		if !ok {
			t.Errorf("%s.md: no row %s", c.page, c.key)
			continue
		}
		if row[2] != c.want {
			t.Errorf("%s.md %s: Default = %q, want %q", c.page, c.key, row[2], c.want)
		}
	}
}

// Every top-level key of repo.yaml has its own section, so #community and
// #fork resolve.
func TestConfigPages_TopLevelSections(t *testing.T) {
	page := cfgRender(t, "repo")
	for _, h := range []string{"\n## community\n", "\n## fork\n", "\n## visibility\n"} {
		if !strings.Contains(page, h) {
			t.Errorf("repo.md has no section %q", strings.TrimSpace(h))
		}
	}
}

// A collection whose element type has more than one alternative
// parenthesizes it, so "or null" reads as the collection's own.
func TestConfigPages_TypeTextParenthesizesElements(t *testing.T) {
	cases := []struct{ page, key, want string }{
		{"repo", "labels", "map of (object or null) or null"},
		{"repo", "environment_branch_patterns", "map of (array of string or null)"},
		{"repo", "rulesets", "map of (object or null)"},
		{"repo", "access.collaborators", "map of (string or null)"},
		{"repo", "topics", "array of string"},
	}
	for _, c := range cases {
		row, ok := cfgRows(cfgRender(t, c.page))[c.key]
		if !ok {
			t.Errorf("%s.md: no row %s", c.page, c.key)
			continue
		}
		if row[1] != c.want {
			t.Errorf("%s.md %s: Type = %q, want %q", c.page, c.key, row[1], c.want)
		}
	}
	doc, err := decodeOrdered([]byte(`{"type": "array", "items": {"enum": ["a", "b"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := cfgSchema{doc: doc}.typeText(doc)
	if err != nil {
		t.Fatal(err)
	}
	if want := "array of (one of `a`, `b`)"; got != want {
		t.Errorf("enum element: %q, want %q", got, want)
	}
}

// A key with its own description and a $ref renders both, the key's first,
// so the $def's text is not hidden behind the key's.
func TestConfigPages_DescriptionKeepsDefText(t *testing.T) {
	doc, err := decodeOrdered([]byte(`{"properties": {
		"both": {"description": "Key text.", "$ref": "#/$defs/d"},
		"ref": {"$ref": "#/$defs/d"},
		"own": {"description": "Own text."},
		"bare": {"$ref": "#/$defs/e"}
	}, "$defs": {"d": {"description": "Def text.", "type": "object"}, "e": {"type": "object"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	s := cfgSchema{doc: doc, defs: doc.obj("$defs")}
	for key, want := range map[string]string{
		"both": "Key text. Def text.",
		"ref":  "Def text.",
		"own":  "Own text.",
		"bare": "",
	} {
		got, err := s.description(doc.obj("properties").obj(key))
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
}
