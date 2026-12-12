package internal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// The JSON Schemas and the modules' variable types describe the same YAML.
// These tests parse each variable's `type` with hcl/v2 (typeexpr, which
// understands optional()) and walk it next to the schema: every property
// path of one must exist in the other, down to the depth both describe.
// Paths use "*" for a map element (additionalProperties) and "[]" for a list
// element (items).

// tfShape is the path set of a variable type (root path ""): path -> true
// for a leaf (primitive, or a collection of primitives).
func tfShape(t *testing.T, file, variable string) map[string]bool {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	f, diags := hclsyntax.ParseConfig(src, file, hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatal(diags)
	}
	content, _, diags := f.Body.PartialContent(&hcl.BodySchema{
		Blocks: []hcl.BlockHeaderSchema{{Type: "variable", LabelNames: []string{"name"}}},
	})
	if diags.HasErrors() {
		t.Fatal(diags)
	}
	for _, b := range content.Blocks {
		if b.Labels[0] != variable {
			continue
		}
		// The variable's nested validation blocks make JustAttributes report
		// diagnostics; the attributes it returns are still complete.
		attrs, _ := b.Body.JustAttributes()
		a, ok := attrs["type"]
		if !ok {
			t.Fatalf("%s: variable %q has no type", file, variable)
		}
		ty, _, diags := typeexpr.TypeConstraintWithDefaults(a.Expr)
		if diags.HasErrors() {
			t.Fatal(diags)
		}
		out := map[string]bool{}
		walkType(ty, "", out)
		return out
	}
	t.Fatalf("%s: no variable %q", file, variable)
	return nil
}

func join(base, elem string) string {
	if base == "" || elem == "" {
		return base + elem
	}
	return base + "." + elem
}

func walkType(ty cty.Type, path string, out map[string]bool) {
	switch {
	case ty.IsObjectType():
		out[path] = false
		for name, at := range ty.AttributeTypes() {
			walkType(at, join(path, name), out)
		}
	case ty.IsMapType():
		if et := ty.ElementType(); et.IsPrimitiveType() {
			out[path] = true
		} else {
			out[path] = false
			walkType(et, join(path, "*"), out)
		}
	case ty.IsListType() || ty.IsSetType():
		if et := ty.ElementType(); et.IsPrimitiveType() {
			out[path] = true
		} else {
			out[path] = false
			walkType(et, join(path, "[]"), out)
		}
	default:
		out[path] = true
	}
}

// schemaShape is the path set of a JSON Schema document (root path ""),
// resolving local $refs; the same leaf rule as tfShape.
func schemaShape(t *testing.T, file string) map[string]bool {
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
			name, ok := strings.CutPrefix(ref, "#/$defs/")
			if !ok {
				t.Fatalf("%s: unsupported $ref %q", file, ref)
			}
			n, ok = defs[name].(map[string]any)
			if !ok {
				t.Fatalf("%s: unknown $ref %q", file, ref)
			}
		}
	}
	out := map[string]bool{}
	var walk func(n map[string]any, path string)
	walk = func(n map[string]any, path string) {
		n = resolve(n)
		structured := false
		if props, ok := n["properties"].(map[string]any); ok {
			structured = true
			for name, p := range props {
				walk(p.(map[string]any), join(path, name))
			}
		}
		if ap, ok := n["additionalProperties"].(map[string]any); ok {
			if el := resolve(ap); el["properties"] != nil || el["additionalProperties"] != nil || el["items"] != nil {
				structured = true
				walk(ap, join(path, "*"))
			} else {
				out[path] = true // a map of scalars is a leaf
				return
			}
		}
		if it, ok := n["items"].(map[string]any); ok {
			if el := resolve(it); el["properties"] != nil || el["additionalProperties"] != nil || el["items"] != nil {
				structured = true
				walk(it, join(path, "[]"))
			} else {
				out[path] = true // a list of scalars is a leaf
				return
			}
		}
		out[path] = !structured
	}
	walk(doc, "")
	return out
}

// prefix puts every path of m under p (the root path "" becomes p).
func prefix(p string, m map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k, v := range m {
		out[join(p, k)] = v
	}
	return out
}

// leafAbove reports whether some proper ancestor of path is a leaf in m,
// i.e. m does not describe that deep.
func leafAbove(m map[string]bool, path string) bool {
	parts := strings.Split(path, ".")
	for i := 1; i < len(parts); i++ {
		if leaf, ok := m[strings.Join(parts[:i], ".")]; ok && leaf {
			return true
		}
	}
	return false
}

// diffShapes returns the paths of a missing from b, ignoring paths below a
// leaf of b.
func diffShapes(a, b map[string]bool) []string {
	var out []string
	for p := range a {
		if _, ok := b[p]; !ok && !leafAbove(b, p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func compareShapes(t *testing.T, schemaName string, schema, module map[string]bool, moduleName string) {
	t.Helper()
	for _, p := range diffShapes(schema, module) {
		t.Errorf("%s has %s, which %s does not", schemaName, p, moduleName)
	}
	for _, p := range diffShapes(module, schema) {
		t.Errorf("%s has %s, which %s does not", moduleName, p, schemaName)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// apiStepSections are repo-file sections that the API step
// (internal/apistep) applies through the REST API, not the module: the
// schema has them and var.config must not.
var apiStepSections = []string{"community", "dependabot"}

// orgAPIStepPaths are org.yaml paths that the org stack's API step applies
// through the REST API, not the module (provider v6.13.0 has no resource
// for the OIDC custom property inclusion list).
var orgAPIStepPaths = []string{"oidc.custom_properties"}

func TestRepoSchemaMatchesModuleConfig(t *testing.T) {
	root := repoRoot(t)
	schema := schemaShape(t, filepath.Join(root, "schema", "repo.schema.json"))
	module := tfShape(t, filepath.Join(root, "terraform", "modules", "repository", "variables.tf"), "config")
	if len(schema) < 50 || len(module) < 50 {
		t.Fatalf("suspiciously small shapes: schema %d paths, module %d", len(schema), len(module))
	}
	for _, sec := range apiStepSections {
		if _, ok := schema[sec]; !ok {
			t.Errorf("schema/repo.schema.json has no %s section (apiStepSections is stale)", sec)
		}
		for p := range schema {
			if p == sec || strings.HasPrefix(p, sec+".") {
				delete(schema, p)
			}
		}
		for p := range module {
			if p == sec || strings.HasPrefix(p, sec+".") {
				t.Errorf("modules/repository var.config has %s, which the API step applies, not the module", p)
			}
		}
	}
	compareShapes(t, "schema/repo.schema.json", schema, module, "modules/repository var.config")
}

func TestOrgSchemasMatchModuleVariables(t *testing.T) {
	root := repoRoot(t)
	vars := filepath.Join(root, "terraform", "modules", "organization", "variables.tf")
	sch := func(n string) map[string]bool {
		return schemaShape(t, filepath.Join(root, "schema", n+".schema.json"))
	}
	// org.yaml holds protected_admins, settings, actions and oidc, each one
	// module variable; members/teams/runner-groups/custom-properties.yaml and
	// rulesets.yaml (schema org-rulesets) are one variable each.
	module := map[string]bool{"": false}
	for _, v := range []string{"protected_admins", "settings", "actions", "oidc"} {
		for k, leaf := range prefix(v, tfShape(t, vars, v)) {
			module[k] = leaf
		}
	}
	org := sch("org")
	for _, p := range orgAPIStepPaths {
		if _, ok := org[p]; !ok {
			t.Errorf("schema/org.schema.json has no %s (orgAPIStepPaths is stale)", p)
		}
		delete(org, p)
		if _, ok := module[p]; ok {
			t.Errorf("modules/organization has %s, which the API step applies, not the module", p)
		}
	}
	compareShapes(t, "schema/org.schema.json", org, module, "modules/organization variables")

	for _, c := range []struct{ schema, variable string }{
		{"members", "members"}, {"teams", "teams"}, {"runner-groups", "runner_groups"},
		{"custom-properties", "custom_properties"}, {"org-rulesets", "rulesets"},
	} {
		s := prefix(c.variable, sch(c.schema))
		m := prefix(c.variable, tfShape(t, vars, c.variable))
		compareShapes(t, "schema/"+c.schema+".schema.json", s, m, "modules/organization var."+c.variable)
	}
}
