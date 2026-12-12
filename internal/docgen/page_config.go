package docgen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// configPage is one page of docs/reference/config/: the schema it lists and
// where its Default column comes from: the module variables
// named in vars, or, with no vars, the schema's own "default".
type configPage struct {
	name   string // page file name without .md
	schema string // repository-relative schema path
	module string // repository-relative variables.tf; "" = schema defaults
	// vars maps a top-level key to its module variable; the key "" makes
	// the whole document one variable (the document root is that variable).
	vars map[string]string
}

const (
	repoModuleVars = "terraform/modules/repository/variables.tf"
	orgModuleVars  = "terraform/modules/organization/variables.tf"
)

// configPages lists every schema/*.schema.json; TestConfigPages_EveryKeyHasARow
// fails when a schema has no page.
var configPages = []configPage{
	{name: "github-yaml", schema: "schema/config.schema.json"},
	{name: "dependabot-policy", schema: "schema/dependabot-policy.schema.json"},
	{name: "dependabot-repo", schema: "schema/dependabot-repo.schema.json"},
	{name: "repo", schema: "schema/repo.schema.json", module: repoModuleVars, vars: map[string]string{"": "config"}},
	{name: "org", schema: "schema/org.schema.json", module: orgModuleVars, vars: map[string]string{
		"protected_admins": "protected_admins", "settings": "settings", "actions": "actions", "oidc": "oidc",
	}},
	{name: "members", schema: "schema/members.schema.json", module: orgModuleVars, vars: map[string]string{"": "members"}},
	{name: "teams", schema: "schema/teams.schema.json", module: orgModuleVars, vars: map[string]string{"": "teams"}},
	{name: "runner-groups", schema: "schema/runner-groups.schema.json", module: orgModuleVars, vars: map[string]string{"": "runner_groups"}},
	{name: "custom-properties", schema: "schema/custom-properties.schema.json", module: orgModuleVars, vars: map[string]string{"": "custom_properties"}},
	{name: "org-rulesets", schema: "schema/org-rulesets.schema.json", module: orgModuleVars, vars: map[string]string{"": "rulesets"}},
}

// source is the page's header source: the schema, and the module file.
func (c configPage) source() string {
	if c.module == "" {
		return c.schema
	}
	return c.schema + " and " + c.module
}

// apiStepKeys are, per page, the keys (dotted paths) that internal/apistep
// applies through the REST API, not the module: absent or null = not
// managed. A key covers every key below it.
var apiStepKeys = map[string][]string{
	"repo": {"community", "dependabot"},
	"org":  {"oidc.custom_properties"},
}

func init() {
	for _, c := range configPages {
		register(Page{Path: "docs/reference/config/" + c.name + ".md", Source: c.source(), Render: func(root string) ([]byte, error) {
			return renderConfigPage(root, c)
		}})
	}
}

// --- ordered JSON ---

// jobj is a JSON object that keeps its key order.
type jobj struct {
	keys []string
	m    map[string]any
}

func (o *jobj) obj(k string) *jobj {
	if o == nil {
		return nil
	}
	v, _ := o.m[k].(*jobj)
	return v
}

func (o *jobj) str(k string) string {
	if o == nil {
		return ""
	}
	s, _ := o.m[k].(string)
	return s
}

func decodeOrdered(b []byte) (*jobj, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	o, ok := v.(*jobj)
	if !ok {
		return nil, fmt.Errorf("not a JSON object")
	}
	return o, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		o := &jobj{m: map[string]any{}}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k := kt.(string)
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			o.keys = append(o.keys, k)
			o.m[k] = v
		}
		_, err := dec.Token() // }
		return o, err
	case json.Delim('['):
		var a []any
		for dec.More() {
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err := dec.Token() // ]
		return a, err
	}
	return tok, nil
}

// jsonText renders a decoded JSON value compactly, keys in file order.
func jsonText(v any) string {
	switch x := v.(type) {
	case *jobj:
		parts := make([]string, len(x.keys))
		for i, k := range x.keys {
			parts[i] = strconv.Quote(k) + ":" + jsonText(x.m[k])
		}
		return "{" + strings.Join(parts, ",") + "}"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = jsonText(e)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case string:
		return strconv.Quote(x)
	case nil:
		return "null"
	}
	return fmt.Sprint(v)
}

// --- the schema walk ---

type cfgRow struct {
	path     []string
	node     *jobj // the key's own node ($ref not resolved)
	required bool
}

type cfgSchema struct {
	doc  *jobj
	defs *jobj
}

func (s cfgSchema) resolve(n *jobj) (*jobj, error) {
	for n != nil {
		ref := n.str("$ref")
		if ref == "" {
			return n, nil
		}
		name, ok := strings.CutPrefix(ref, "#/$defs/")
		if !ok {
			return nil, fmt.Errorf("unsupported $ref %q", ref)
		}
		def := s.defs.obj(name)
		if def == nil {
			return nil, fmt.Errorf("unknown $ref %q", ref)
		}
		n = def
	}
	return n, nil
}

func structured(n *jobj) bool {
	return n != nil && (n.m["properties"] != nil || n.obj("additionalProperties") != nil || n.obj("items") != nil)
}

// rows walks the schema as schema_sync_test.go's schemaShape does
// (properties, object additionalProperties as "*", structured items as
// "[]"), in file order. Every object additionalProperties gets a row, also
// a map of scalars, because its element has its own description.
func (s cfgSchema) rows(n *jobj, path []string) ([]cfgRow, error) {
	n, err := s.resolve(n)
	if err != nil {
		return nil, err
	}
	var out []cfgRow
	sub := func(child *jobj, p []string, req bool) error {
		out = append(out, cfgRow{path: p, node: child, required: req})
		more, err := s.rows(child, p)
		out = append(out, more...)
		return err
	}
	req := map[string]bool{}
	if r, ok := n.m["required"].([]any); ok {
		for _, k := range r {
			req[k.(string)] = true
		}
	}
	if props := n.obj("properties"); props != nil {
		for _, k := range props.keys {
			if err := sub(props.obj(k), appendPath(path, k), req[k]); err != nil {
				return nil, err
			}
		}
	}
	if ap := n.obj("additionalProperties"); ap != nil {
		if err := sub(ap, appendPath(path, "*"), false); err != nil {
			return nil, err
		}
	}
	if it := n.obj("items"); it != nil {
		el, err := s.resolve(it)
		if err != nil {
			return nil, err
		}
		if structured(el) {
			if err := sub(it, appendPath(path, "[]"), false); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func appendPath(p []string, e string) []string {
	return append(append([]string(nil), p...), e)
}

// typeText describes a schema node's type: its enum or const values, or
// its JSON types, with "array of" / "map of" for collections. An element
// type with more than one alternative is parenthesized: "map of (object or
// null) or null".
func (s cfgSchema) typeText(n *jobj) (string, error) {
	t, _, err := s.typeAlts(n)
	return t, err
}

// typeAlts is typeText and the number of alternatives it names.
func (s cfgSchema) typeAlts(n *jobj) (string, int, error) {
	n, err := s.resolve(n)
	if err != nil {
		return "", 0, err
	}
	if c, ok := n.m["const"]; ok {
		return "`" + jsonText(c) + "`", 1, nil
	}
	if e, ok := n.m["enum"].([]any); ok {
		vals := make([]string, len(e))
		for i, v := range e {
			if sv, ok := v.(string); ok {
				vals[i] = code(sv)
			} else {
				vals[i] = "`" + jsonText(v) + "`"
			}
		}
		return "one of " + strings.Join(vals, ", "), len(e), nil
	}
	var types []string
	switch t := n.m["type"].(type) {
	case string:
		types = []string{t}
	case []any:
		for _, x := range t {
			types = append(types, x.(string))
		}
	}
	if len(types) == 0 {
		return "any", 1, nil
	}
	elem := func(e *jobj) (string, error) {
		t, alts, err := s.typeAlts(e)
		if alts > 1 {
			t = "(" + t + ")"
		}
		return t, err
	}
	for i, t := range types {
		switch {
		case t == "array" && n.obj("items") != nil:
			el, err := elem(n.obj("items"))
			if err != nil {
				return "", 0, err
			}
			types[i] = "array of " + el
		case t == "object" && n.obj("properties") == nil && n.obj("additionalProperties") != nil:
			el, err := elem(n.obj("additionalProperties"))
			if err != nil {
				return "", 0, err
			}
			types[i] = "map of " + el
		}
	}
	return strings.Join(types, " or "), len(types), nil
}

// description is the key's own description followed by its $def's, so a
// key that says how it is used here keeps what its $def says of the type.
func (s cfgSchema) description(n *jobj) (string, error) {
	own := n.str("description")
	r, err := s.resolve(n)
	if err != nil {
		return "", err
	}
	if r == n {
		return own, nil
	}
	return strings.TrimSpace(own + " " + r.str("description")), nil
}

// --- module defaults ---

type moduleVar struct {
	ty   cty.Type
	defs *typeexpr.Defaults
	def  *cty.Value // the variable's own default, nil when it has none
}

func loadModuleVars(file string) (map[string]moduleVar, error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	f, diags := hclsyntax.ParseConfig(src, file, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, diags
	}
	content, _, diags := f.Body.PartialContent(&hcl.BodySchema{
		Blocks: []hcl.BlockHeaderSchema{{Type: "variable", LabelNames: []string{"name"}}},
	})
	if diags.HasErrors() {
		return nil, diags
	}
	out := map[string]moduleVar{}
	for _, b := range content.Blocks {
		// Nested validation blocks make JustAttributes report diagnostics;
		// the attributes it returns are still complete.
		attrs, _ := b.Body.JustAttributes()
		a, ok := attrs["type"]
		if !ok {
			continue
		}
		ty, defs, diags := typeexpr.TypeConstraintWithDefaults(a.Expr)
		if diags.HasErrors() {
			return nil, diags
		}
		v := moduleVar{ty: ty, defs: defs}
		if d, ok := attrs["default"]; ok {
			val, diags := d.Expr.Value(nil)
			if diags.HasErrors() {
				return nil, diags
			}
			v.def = &val
		}
		out[b.Labels[0]] = v
	}
	return out, nil
}

// typeDefault is the Default cell of the attribute at segs below a type:
// "required" for a non-optional attribute, the optional() default
// (`null` when it has none), and "" for a map or list element.
func typeDefault(ty cty.Type, d *typeexpr.Defaults, segs []string) (string, error) {
	for i, seg := range segs {
		last := i == len(segs)-1
		switch {
		case seg == "*" || seg == "[]":
			if !ty.IsMapType() && !ty.IsListType() && !ty.IsSetType() {
				return "", fmt.Errorf("%s: the module type is %s, not a collection", strings.Join(segs[:i+1], "."), ty.FriendlyName())
			}
			ty = ty.ElementType()
			d = defaultsChild(d, "")
			if last {
				return "", nil
			}
		case ty.IsObjectType() && ty.HasAttribute(seg):
			if last {
				if !ty.AttributeOptional(seg) {
					return "required", nil
				}
				if d != nil {
					if v, ok := d.DefaultValues[seg]; ok {
						return ctyText(v)
					}
				}
				return code("null"), nil
			}
			ty = ty.AttributeType(seg)
			d = defaultsChild(d, seg)
		default:
			return "", fmt.Errorf("%s: not in the module type", strings.Join(segs[:i+1], "."))
		}
	}
	return "", fmt.Errorf("empty path")
}

func defaultsChild(d *typeexpr.Defaults, k string) *typeexpr.Defaults {
	if d == nil {
		return nil
	}
	return d.Children[k]
}

// ctyText renders a module default: a string as itself, anything else as
// JSON, in backticks.
func ctyText(v cty.Value) (string, error) {
	if v.IsNull() {
		return code("null"), nil
	}
	if v.Type() == cty.String {
		return code(v.AsString()), nil
	}
	// optional(object({...}), {}) stores {} converted to the object type,
	// every attribute null; each attribute then takes its own default.
	if v.Type().IsObjectType() {
		empty := true
		for it := v.ElementIterator(); it.Next(); {
			if _, ev := it.Element(); !ev.IsNull() {
				empty = false
			}
		}
		if empty {
			return code("{}"), nil
		}
	}
	b, err := ctyjson.Marshal(v, v.Type())
	if err != nil {
		return "", err
	}
	return code(string(b)), nil
}

// --- the page ---

func renderConfigPage(root string, c configPage) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(c.schema)))
	if err != nil {
		return nil, err
	}
	doc, err := decodeOrdered(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.schema, err)
	}
	s := cfgSchema{doc: doc, defs: doc.obj("$defs")}
	var vars map[string]moduleVar
	if c.module != "" {
		if vars, err = loadModuleVars(filepath.Join(root, filepath.FromSlash(c.module))); err != nil {
			return nil, err
		}
	}
	rows, err := s.rows(doc, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.schema, err)
	}

	defaultOf := func(r cfgRow) (string, error) {
		if c.module == "" {
			if r.required {
				return "required", nil
			}
			if v, ok := r.node.m["default"]; ok {
				if sv, ok := v.(string); ok {
					return code(sv), nil
				}
				return "`" + jsonText(v) + "`", nil
			}
			if r.path[len(r.path)-1] == "*" || r.path[len(r.path)-1] == "[]" {
				return "", nil
			}
			return "not set", nil
		}
		for _, k := range apiStepKeys[c.name] {
			key := strings.Split(k, ".")
			if len(r.path) >= len(key) && slices.Equal(r.path[:len(key)], key) {
				if r.required && len(r.path) > len(key) {
					return "required", nil
				}
				return "not managed", nil
			}
		}
		if name, ok := c.vars[""]; ok {
			v, ok := vars[name]
			if !ok {
				return "", fmt.Errorf("%s: no variable %q", c.module, name)
			}
			return typeDefault(v.ty, v.defs, r.path)
		}
		name, ok := c.vars[r.path[0]]
		if !ok {
			return "", fmt.Errorf("%s: no module variable for top-level key %q", c.schema, r.path[0])
		}
		v, ok := vars[name]
		if !ok {
			return "", fmt.Errorf("%s: no variable %q", c.module, name)
		}
		if len(r.path) == 1 {
			if v.def == nil {
				return "required", nil
			}
			return ctyText(*v.def)
		}
		return typeDefault(v.ty, v.defs, r.path[1:])
	}

	var b strings.Builder
	b.WriteString(Header(c.source()) + "\n\n")
	fmt.Fprintf(&b, "# %s\n\n%s\n\n", doc.str("title"), doc.str("description"))
	b.WriteString("Key is the path below the document root: `*` stands for a map key, `[]` for a list element. ")
	if c.module == "" {
		b.WriteString("Default is the schema's `default`: what applies when the key is absent. ")
		b.WriteString("`required` marks a key the file must set; `not set` means the schema names no default, and the Description says what absence means.\n")
	} else {
		fmt.Fprintf(&b, "Default is the default of the module variable in `%s`, the value OpenTofu uses when the key is absent. ", c.module)
		b.WriteString("`required` marks a key that must be set when its parent is; `null` means the module gets no value, and the Description says what that does.")
		if c.name == "repo" {
			b.WriteString(" A key in `defaults.yaml` overrides the module default for every repository that is not archived; the repo file overrides both.")
		}
		if keys := apiStepKeys[c.name]; len(keys) > 0 {
			secs := make([]string, len(keys))
			for i, s := range keys {
				secs[i] = code(s)
			}
			verb := "is"
			if len(keys) > 1 {
				verb = "are"
			}
			fmt.Fprintf(&b, " %s %s applied through the GitHub REST API, not the module: absent means not managed.", strings.Join(secs, " and "), verb)
		}
		b.WriteString("\n")
	}

	// One section per top-level key; a document that is one map has a
	// single "Entries" section.
	header := []string{"Key", "Type", "Default", "Description"}
	var section string
	var table [][]string
	flush := func() {
		if table != nil {
			fmt.Fprintf(&b, "\n## %s\n\n%s", section, Table(header, table))
		}
		table = nil
	}
	for _, r := range rows {
		top := r.path[0]
		if top == "*" {
			top = "Entries"
		}
		if top != section {
			flush()
			section = top
		}
		ty, err := s.typeText(r.node)
		if err != nil {
			return nil, err
		}
		def, err := defaultOf(r)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.name, err)
		}
		desc, err := s.description(r.node)
		if err != nil {
			return nil, err
		}
		table = append(table, []string{code(strings.Join(r.path, ".")), ty, def, desc})
	}
	flush()
	return []byte(b.String()), nil
}
