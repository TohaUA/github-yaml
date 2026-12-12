package validate

import (
	"encoding/json"
	"io/fs"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
)

// The Terraform roots derive allowed keys from the schemas with a bounded
// breadth-first HCL walk (terraform/root/{repo,org}/checks.tf). That walk reads
// only "properties", "additionalProperties" (a schema), "items" and "$ref"
// into "$defs", and stops after a fixed depth. These tests keep the schemas
// inside what the walk can see.

// walked are the keywords the HCL walk follows.
var walked = []string{"properties", "additionalProperties", "items", "$ref", "$defs"}

// leaf keywords constrain or describe a value and never introduce keys.
var leaf = []string{
	"$schema", "$id", "title", "description", "default", "type", "enum", "const",
	"required", "pattern", "format", "minLength", "maxLength", "minimum", "maximum", "minItems", "maxItems", "uniqueItems",
}

// invisible keywords are applicators the HCL walk does not read. Each entry is
// a known, reviewed exception: it must stay key-neutral (see the test below).
var invisible = map[string][]string{
	"org":           {"if", "then"},
	"runner-groups": {"propertyNames", "not"},
	// propertyNames: GitHub's name rule, a pure name constraint. allOf holds
	// only if/then/else rules, checked key-neutral against the definition's
	// properties below.
	"custom-properties": {"propertyNames", "allOf", "if", "then", "else"},
	// variables.propertyNames: the uppercase-name pattern only constrains
	// the key text, so the walk misses no key.
	"repo": {"propertyNames"},
}

// maxLevel is the deepest value level whose object keys the HCL walk checks.
var maxLevel = map[string]int{
	"repo": 6, "org": 2, "members": 2, "teams": 2, "runner-groups": 2, "custom-properties": 2, "org-rulesets": 5,
}

func rawSchemas(t *testing.T) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	files, err := fs.Glob(githubyaml.FS, "schema/*.schema.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no schemas: %v", err)
	}
	for _, f := range files {
		b, err := fs.ReadFile(githubyaml.FS, f)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		out[strings.TrimSuffix(path.Base(f), ".schema.json")] = m
	}
	return out
}

// subschemas returns the schema-valued children of n, by keyword.
func subschemas(n map[string]any) []map[string]any {
	return append(direct(n), allOf(n)...)
}

// direct is subschemas without the allOf entries.
func direct(n map[string]any) (kids []map[string]any) {
	for _, k := range []string{"additionalProperties", "items", "if", "then", "else", "not", "propertyNames"} {
		if m, ok := n[k].(map[string]any); ok {
			kids = append(kids, m)
		}
	}
	for _, k := range []string{"properties", "$defs"} {
		if m, ok := n[k].(map[string]any); ok {
			for _, v := range m {
				if s, ok := v.(map[string]any); ok {
					kids = append(kids, s)
				}
			}
		}
	}
	return kids
}

// allOf returns the schema entries of n's allOf.
func allOf(n map[string]any) (out []map[string]any) {
	all, _ := n["allOf"].([]any)
	for _, a := range all {
		if m, ok := a.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func TestSchemaKeywordsAreWalkable(t *testing.T) {
	for name, s := range rawSchemas(t) {
		if name == "config" || name == "dependabot-policy" || name == "dependabot-repo" {
			continue // not read by the Terraform roots
		}
		var visit func(n map[string]any, where string)
		visit = func(n map[string]any, where string) {
			for k := range n {
				if slices.Contains(walked, k) || slices.Contains(leaf, k) || slices.Contains(invisible[name], k) {
					continue
				}
				t.Errorf("%s %s: keyword %q is neither walked by checks.tf nor a reviewed exception", name, where, k)
			}
			for _, kid := range subschemas(n) {
				visit(kid, where+"/…")
			}
		}
		visit(s, "")
	}
}

// Invisible applicators must not hide keys: every property named inside an
// if/then/else must also be declared by the enclosing schema's properties.
func TestInvisibleApplicatorsAreKeyNeutral(t *testing.T) {
	for name, s := range rawSchemas(t) {
		var visit func(n map[string]any)
		visit = func(n map[string]any) {
			declared, _ := n["properties"].(map[string]any)
			// An allOf entry is part of n: its own keys and its if/then/else
			// are checked against n's properties.
			for _, a := range allOf(n) {
				for k := range a {
					if k != "if" && k != "then" && k != "else" {
						t.Errorf("%s: allOf entry uses %q; only if/then/else are reviewed", name, k)
					}
				}
			}
			for _, branch := range append([]map[string]any{n}, allOf(n)...) {
				for _, k := range []string{"if", "then", "else"} {
					sub, ok := branch[k].(map[string]any)
					if !ok {
						continue
					}
					props, _ := sub["properties"].(map[string]any)
					for p := range props {
						if _, ok := declared[p]; !ok {
							t.Errorf("%s: %s declares property %q that the parent does not", name, k, p)
						}
					}
					if _, ok := sub["additionalProperties"]; ok {
						t.Errorf("%s: %s uses additionalProperties, which the HCL walk cannot see", name, k)
					}
				}
			}
			if pn, ok := n["propertyNames"].(map[string]any); ok {
				for k := range pn {
					if k != "not" && k != "pattern" && k != "enum" {
						t.Errorf("%s: propertyNames.%s is not a pure name constraint", name, k)
					}
				}
			}
			for _, kid := range direct(n) {
				visit(kid)
			}
			for _, a := range allOf(n) { // checked above as part of n
				for _, k := range []string{"if", "then", "else"} {
					if sub, ok := a[k].(map[string]any); ok {
						visit(sub)
					}
				}
			}
		}
		visit(s)
	}
}

// refs resolves "$ref": "#/$defs/x" against the file's own $defs.
func resolve(root, n map[string]any, t *testing.T) map[string]any {
	ref, ok := n["$ref"].(string)
	if !ok {
		return n
	}
	name, found := strings.CutPrefix(ref, "#/$defs/")
	if !found {
		t.Fatalf("$ref %q is not a local $defs reference", ref)
	}
	defs, _ := root["$defs"].(map[string]any)
	d, ok := defs[name].(map[string]any)
	if !ok {
		t.Fatalf("$ref %q does not resolve", ref)
	}
	merged := map[string]any{}
	for k, v := range n {
		if k != "$ref" {
			merged[k] = v
		}
	}
	for k, v := range d {
		merged[k] = v
	}
	return merged
}

func TestSchemaDepthWithinWalk(t *testing.T) {
	for name, s := range rawSchemas(t) {
		limit, ok := maxLevel[name]
		if !ok {
			continue
		}
		deepest := 0
		var visit func(n map[string]any, level int, seen int)
		visit = func(n map[string]any, level int, seen int) {
			if seen > 40 {
				t.Fatalf("%s: $ref cycle", name)
			}
			n = resolve(s, n, t)
			props, _ := n["properties"].(map[string]any)
			ap, hasAP := n["additionalProperties"].(map[string]any)
			if len(props) > 0 || hasAP {
				// The walk checks this object's keys at this level.
				deepest = max(deepest, level)
				if level > limit {
					t.Errorf("%s: object with keys at level %d, HCL walk stops at %d", name, level, limit)
				}
			}
			for _, v := range props {
				if m, ok := v.(map[string]any); ok {
					visit(m, level+1, seen+1)
				}
			}
			if hasAP {
				visit(ap, level+1, seen+1)
			}
			if it, ok := n["items"].(map[string]any); ok {
				visit(it, level+1, seen+1)
			}
		}
		visit(s, 0, 0)
		t.Logf("%s: deepest keyed object at level %d (walk limit %d)", name, deepest, limit)
	}
}

// schemaDrift lists where the dependabot-repo schema differs from the rules
// dependabot-policy holds for one repository (its $defs/rules and the $defs
// those refer to). Both describe dependabot.Rules.
func schemaDrift(policy, repo map[string]any) []string {
	var out []string
	pDefs, _ := policy["$defs"].(map[string]any)
	rDefs, _ := repo["$defs"].(map[string]any)
	for _, d := range []string{"ecosystems", "registries", "groups", "labels"} {
		if pDefs[d] == nil || !reflect.DeepEqual(pDefs[d], rDefs[d]) {
			out = append(out, "$defs/"+d)
		}
	}
	rules, _ := pDefs["rules"].(map[string]any)
	if rules["properties"] == nil || !reflect.DeepEqual(rules["properties"], repo["properties"]) {
		out = append(out, "properties")
	}
	if repo["additionalProperties"] != false {
		out = append(out, "additionalProperties")
	}
	return out
}

func TestDependabotRepoSchema_MatchesPolicyRules(t *testing.T) {
	raw := rawSchemas(t)
	if d := schemaDrift(raw["dependabot-policy"], raw["dependabot-repo"]); len(d) != 0 {
		t.Fatalf("schema/dependabot-repo.schema.json drifted from dependabot-policy $defs/rules at %q", d)
	}
}

func TestDependabotRepoSchemaDrift_FindsPlantedChange(t *testing.T) {
	raw := rawSchemas(t) // a fresh decode: safe to change
	repo := raw["dependabot-repo"]
	defs, _ := repo["$defs"].(map[string]any)
	eco, _ := defs["ecosystems"].(map[string]any)
	if eco == nil {
		t.Fatal("dependabot-repo has no $defs/ecosystems")
	}
	eco["description"] = "changed"
	if d := schemaDrift(raw["dependabot-policy"], repo); !slices.Equal(d, []string{"$defs/ecosystems"}) {
		t.Fatalf("drift %q, want [$defs/ecosystems]", d)
	}
}
