package internal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// readSchemaDoc decodes one JSON Schema file for the description walker.
func readSchemaDoc(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return doc
}

// schemaUndescribed returns the sorted JSON pointers of the keys in doc that
// have no description: every properties and patternProperties entry except a
// bare false (a key that must be absent), and every object-valued
// additionalProperties. A bare $ref entry counts as
// undescribed: its key needs its own description (siblings of $ref are valid
// in draft 2020-12).
func schemaUndescribed(doc map[string]any) []string {
	_, undescribed := schemaKeys(doc)
	return undescribed
}

// schemaKeys returns the sorted JSON pointers of every key in doc and of the
// keys among them without a description.
func schemaKeys(doc map[string]any) (all, undescribed []string) {
	var walk func(node any, ptr string)
	key := func(node any, ptr string) {
		all = append(all, ptr)
		if m, ok := node.(map[string]any); !ok || m["description"] == nil {
			undescribed = append(undescribed, ptr)
		}
		walk(node, ptr)
	}
	walk = func(node any, ptr string) {
		m, ok := node.(map[string]any)
		if !ok {
			return
		}
		for _, kw := range []string{"properties", "patternProperties"} {
			if entries, ok := m[kw].(map[string]any); ok {
				for name, sub := range entries {
					// A false entry forbids the key: nothing to describe,
					// and validate's message for it relies on the bare
					// false schema.
					if sub == false {
						continue
					}
					key(sub, ptr+"/"+kw+"/"+schemaPointerEscape(name))
				}
			}
		}
		if sub, ok := m["additionalProperties"].(map[string]any); ok {
			key(sub, ptr+"/additionalProperties")
		}
		for _, kw := range []string{"$defs", "dependentSchemas"} {
			if entries, ok := m[kw].(map[string]any); ok {
				for name, sub := range entries {
					walk(sub, ptr+"/"+kw+"/"+schemaPointerEscape(name))
				}
			}
		}
		for _, kw := range []string{"items", "if", "then", "else"} {
			walk(m[kw], ptr+"/"+kw)
		}
		for _, kw := range []string{"allOf", "anyOf", "oneOf"} {
			if list, ok := m[kw].([]any); ok {
				for i, sub := range list {
					walk(sub, ptr+"/"+kw+"/"+strconv.Itoa(i))
				}
			}
		}
	}
	walk(doc, "")
	slices.Sort(all)
	slices.Sort(undescribed)
	return all, undescribed
}

// schemaPointerEscape escapes one JSON pointer reference token (RFC 6901).
func schemaPointerEscape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

func TestSchemaUndescribed_FindsPlantedKeys(t *testing.T) {
	dir := filepath.Join("testdata", "schemadescribe")
	want := []string{
		"/$defs/team/properties/slug",
		"/allOf/0/then/properties/env/additionalProperties",
		"/properties/owner",
		"/properties/rules/items/patternProperties/^x-",
	}
	if got := schemaUndescribed(readSchemaDoc(t, filepath.Join(dir, "undescribed.schema.json"))); !slices.Equal(got, want) {
		t.Errorf("undescribed.schema.json:\n got %q\nwant %q", got, want)
	}
	if got := schemaUndescribed(readSchemaDoc(t, filepath.Join(dir, "described.schema.json"))); len(got) != 0 {
		t.Errorf("described.schema.json: want no undescribed keys, got %q", got)
	}
}

// TestSchemaUndescribed_WalksEveryApplicator plants one undescribed key under
// each subschema keyword the walker must enter, so dropping one fails here.
func TestSchemaUndescribed_WalksEveryApplicator(t *testing.T) {
	sub := `{"properties": {"k": {"type": "string"}}}`
	cases := map[string]struct{ doc, want string }{
		"$defs":            {`{"$defs": {"d": ` + sub + `}}`, "/$defs/d/properties/k"},
		"items":            {`{"items": ` + sub + `}`, "/items/properties/k"},
		"allOf":            {`{"allOf": [{}, ` + sub + `]}`, "/allOf/1/properties/k"},
		"anyOf":            {`{"anyOf": [` + sub + `]}`, "/anyOf/0/properties/k"},
		"oneOf":            {`{"oneOf": [` + sub + `]}`, "/oneOf/0/properties/k"},
		"if":               {`{"if": ` + sub + `}`, "/if/properties/k"},
		"then":             {`{"then": ` + sub + `}`, "/then/properties/k"},
		"else":             {`{"else": ` + sub + `}`, "/else/properties/k"},
		"dependentSchemas": {`{"dependentSchemas": {"a": ` + sub + `}}`, "/dependentSchemas/a/properties/k"},
		"properties":       {`{"properties": {"p": {"description": "x", "properties": {"k": {}}}}}`, "/properties/p/properties/k"},
		"patternProperties": {`{"patternProperties": {"^a/b~": {"description": "x", "properties": {"k": {}}}}}`,
			"/patternProperties/^a~1b~0/properties/k"},
		"additionalProperties": {`{"additionalProperties": {"description": "x", "properties": {"k": {}}}}`,
			"/additionalProperties/properties/k"},
	}
	for name, c := range cases {
		var doc map[string]any
		if err := json.Unmarshal([]byte(c.doc), &doc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := schemaUndescribed(doc); !slices.Equal(got, []string{c.want}) {
			t.Errorf("%s: got %q, want [%q]", name, got, c.want)
		}
	}
	// A boolean additionalProperties is not a key, and a false properties
	// entry forbids its key: nothing to describe. A true entry is a key.
	for doc, want := range map[string][]string{
		`{"additionalProperties": false}`:      nil,
		`{"properties": {"k": false}}`:         nil,
		`{"patternProperties": {"^k": false}}`: nil,
		`{"properties": {"k": true}}`:          {"/properties/k"},
	} {
		var m map[string]any
		if err := json.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatal(err)
		}
		if got := schemaUndescribed(m); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", doc, got, want)
		}
	}
}

// TestSchema_EveryKeyDescribed requires a description on every key of every
// schema/*.schema.json, including a file added later. The descriptions ship
// with the pin and show in editors on hover.
func TestSchema_EveryKeyDescribed(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot(t), "schema", "*.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no schema/*.schema.json found")
	}
	for _, f := range files {
		if undescribed := schemaUndescribed(readSchemaDoc(t, f)); len(undescribed) > 0 {
			t.Errorf("%s: %d keys without a description:\n  %s",
				filepath.Base(f), len(undescribed), strings.Join(undescribed, "\n  "))
		}
	}
}
