// Package validate checks a config repository against the embedded JSON
// Schemas and the YAML restrictions the Terraform side depends on.
//
// Go's yaml.v3 and Terraform's yamldecode may disagree on anchors, aliases,
// merge keys, explicit tags and duplicate keys, so those are refused outright.
// So are plain (unquoted) scalars that OpenTofu's YAML 1.1 resolver reads
// differently from yaml.v3: yes/no/on/off words, timestamps, numbers with a
// leading 0 or an underscore, integers in a form OpenTofu does not read (0X1F,
// +0x1F, 0B1, 0O17), and (as keys) null, True/FALSE and
// non-canonical numbers.
package validate

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/dependabot"
	"github.com/TohaUA/github-yaml/internal/repofile"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"gopkg.in/yaml.v3"
)

// Problem is one finding. Warning problems do not fail validation: a `$schema`
// header written for another engine version is reported this way so a
// Dependabot bump of the engine does not turn CI red.
type Problem struct {
	File    string // path relative to the config repo, slash separated
	Path    string // JSON pointer into the document; empty for the whole file
	Message string
	Warning bool
}

// String renders the problem as `file:path: message`.
func (p Problem) String() string {
	return p.File + ":" + p.Path + ": " + p.Message
}

// RunningVersion is the engine version Tree compares `$schema` headers with.
// The CLI sets it from build info; empty or "(devel)" / "(unknown)" skips the
// comparison.
var RunningVersion string

// Options configures TreeOptions.
type Options struct {
	RunningVersion string
	// Scope is the config's repos.visibility (public, private or all; ""
	// is all), for Semantic.
	Scope string
}

// Tree validates dir with RunningVersion as the engine version.
func Tree(dir string, schemas fs.FS) ([]Problem, error) {
	return TreeOptions(dir, schemas, Options{RunningVersion: RunningVersion})
}

var headerRe = regexp.MustCompile(`^#\s*yaml-language-server:\s*\$schema=(\S+)\s*$`)

// schemaURLBase is where the published schemas live; <version> follows it.
const schemaURLBase = "https://raw.githubusercontent.com/TohaUA/github-yaml/"

var urlRe = regexp.MustCompile("^" + regexp.QuoteMeta(schemaURLBase) + `([^/]+)/schema/([a-z-]+)\.schema\.json$`)

// SchemaRef is the URL path segment for an engine version: the version
// itself, or "main" for a build without one ("", "(devel)", "(unknown)").
func SchemaRef(engineVersion string) string {
	switch engineVersion {
	case "", "(devel)", "(unknown)":
		return "main"
	}
	return engineVersion
}

// Header is the first line of every config file: the yaml-language-server
// $schema comment for schema name (config, dependabot-policy,
// dependabot-repo, repo, org, members, teams, runner-groups,
// custom-properties, org-rulesets) at engineVersion. No trailing newline.
func Header(name, engineVersion string) string {
	return "# yaml-language-server: $schema=" + schemaURLBase + SchemaRef(engineVersion) + "/schema/" + name + ".schema.json"
}

// ParseHeader reads a header line written by Header; ok is false for any
// other line.
func ParseHeader(line string) (version, name string, ok bool) {
	m := headerRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return "", "", false
	}
	u := urlRe.FindStringSubmatch(m[1])
	if u == nil {
		return "", "", false
	}
	return u[1], u[2], true
}

// Locate lists the config files validate checks, as slash paths relative to
// dir, each with its schema name (github-yaml.yaml only when it exists).
func Locate(dir string) (files, schemas []string, err error) {
	ts, err := locate(dir)
	if err != nil {
		return nil, nil, err
	}
	for _, t := range ts {
		if t.schema != "" {
			files = append(files, t.file)
			schemas = append(schemas, t.schema)
		}
	}
	return files, schemas, nil
}

type target struct{ file, schema string }

// TreeOptions validates every YAML file of the config repo at dir, mapped to
// its schema by location. The schemas FS holds schema/<name>.schema.json (the
// engine's githubyaml.FS). It returns an error only when the problem is not
// the config's: unreadable directory, unusable schemas.
func TreeOptions(dir string, schemas fs.FS, opts Options) ([]Problem, error) {
	sch, err := loadSchemas(schemas)
	if err != nil {
		return nil, err
	}
	targets, err := locate(dir)
	if err != nil {
		return nil, err
	}
	var probs []Problem
	for _, t := range targets {
		if t.schema == "" {
			probs = append(probs, Problem{File: t.file, Message: "required file is missing"})
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(t.file)))
		if err != nil {
			return nil, err
		}
		probs = append(probs, checkFile(t, b, sch[t.schema], opts)...)
	}
	return append(probs, Semantic(dir, opts)...), nil
}

// locate maps files to schemas: github-yaml.yaml -> config,
// dependabot-policy.yaml -> dependabot-policy, dependabot/*.yaml ->
// dependabot-repo, defaults.yaml and repos/*.yaml -> repo, org/<x>.yaml -> its
// own schema. A missing github-yaml.yaml is returned as a target with an empty
// schema; a dependabot that is not a directory lists no files (Semantic
// reports it).
func locate(dir string) ([]target, error) {
	var ts []target
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
		return err == nil
	}
	if exists("github-yaml.yaml") {
		ts = append(ts, target{"github-yaml.yaml", "config"})
	} else {
		ts = append(ts, target{"github-yaml.yaml", ""})
	}
	if exists("dependabot-policy.yaml") {
		ts = append(ts, target{"dependabot-policy.yaml", "dependabot-policy"})
	}
	overrides, err := dependabot.OverrideNames(dir)
	if err != nil && !errors.Is(err, dependabot.ErrNotDir) {
		return nil, err
	}
	for _, n := range overrides { // sorted
		ts = append(ts, target{dependabot.OverrideDir + "/" + n + ".yaml", "dependabot-repo"})
	}
	if exists("defaults.yaml") {
		ts = append(ts, target{"defaults.yaml", "repo"})
	}
	for _, n := range []string{"org", "members", "teams", "runner-groups", "custom-properties"} {
		if rel := "org/" + n + ".yaml"; exists(rel) {
			ts = append(ts, target{rel, n})
		}
	}
	// org/rulesets.yaml has its own schema name: repo files have rulesets
	// too, under schema repo.
	if exists("org/rulesets.yaml") {
		ts = append(ts, target{"org/rulesets.yaml", "org-rulesets"})
	}
	entries, err := os.ReadDir(filepath.Join(dir, "repos"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries { // ReadDir is sorted
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			ts = append(ts, target{"repos/" + e.Name(), "repo"})
		}
	}
	return ts, nil
}

func loadSchemas(fsys fs.FS) (map[string]*jsonschema.Schema, error) {
	files, err := fs.Glob(fsys, "schema/*.schema.json")
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("validate: no schema/*.schema.json in the schema filesystem")
	}
	c := jsonschema.NewCompiler()
	ids := map[string]string{}
	for _, f := range files {
		b, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, err
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf("validate: %s: %w", f, err)
		}
		m, _ := doc.(map[string]any)
		id, _ := m["$id"].(string)
		if id == "" {
			return nil, fmt.Errorf("validate: %s has no $id", f)
		}
		if err := c.AddResource(id, doc); err != nil {
			return nil, fmt.Errorf("validate: %s: %w", f, err)
		}
		name := strings.TrimSuffix(filepath.Base(f), ".schema.json")
		ids[name] = id
	}
	out := map[string]*jsonschema.Schema{}
	for name, id := range ids {
		s, err := c.Compile(id)
		if err != nil {
			return nil, fmt.Errorf("validate: compile %s: %w", name, err)
		}
		out[name] = s
	}
	for _, need := range []string{"config", "dependabot-policy", "dependabot-repo", "repo", "org", "members", "teams", "runner-groups", "custom-properties", "org-rulesets"} {
		if out[need] == nil {
			return nil, fmt.Errorf("validate: schema %q is missing", need)
		}
	}
	return out, nil
}

func checkFile(t target, b []byte, schema *jsonschema.Schema, opts Options) []Problem {
	prob := func(path, msg string) Problem { return Problem{File: t.file, Path: path, Message: msg} }
	if len(bytes.TrimSpace(b)) == 0 {
		return nil // zero-byte file: {}
	}
	probs := checkHeader(t, b, opts)

	var root yaml.Node
	if err := yaml.Unmarshal(b, &root); err != nil {
		return append(probs, prob("", "invalid YAML: "+firstLine(err.Error())))
	}
	var doc any = map[string]any{} // comment-only file
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		blocking := false
		for _, r := range restrict(root.Content[0], "") {
			// fork.sync: off (a YAML 1.1 word) was a warning in v0.2.x; it is
			// an error since v0.3.0, like every other plain YAML 1.1 word.
			blocking = true
			probs = append(probs, prob(r.path, r.msg))
		}
		if blocking {
			return probs // the tree is not trustworthy enough to validate
		}
		v, vp := toValue(root.Content[0], "")
		if len(vp) > 0 {
			for _, r := range vp {
				probs = append(probs, prob(r.path, r.msg))
			}
			return probs
		}
		doc = v
	}
	if t.schema == "repo" && dropRemovedDownloads(doc) {
		probs = append(probs, prob("/features/downloads", removedDownloads))
	}
	if err := schema.Validate(doc); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			ls := leaves(ve)
			if t.schema == "custom-properties" {
				ls = noDefaultFindings(doc, ls)
			}
			for _, l := range ls {
				probs = append(probs, prob(l.path, l.msg))
			}
		} else {
			probs = append(probs, prob("", err.Error()))
		}
	}
	return probs
}

const removedDownloads = "features.downloads was removed in v0.5.0 (the provider deprecates has_downloads); delete it, or run github-yaml upgrade"

// dropRemovedDownloads deletes features.downloads from a repo-file document
// and reports whether it was there, so validate names the removed key
// instead of the schema's generic unknown-key error.
func dropRemovedDownloads(doc any) bool {
	m, _ := doc.(map[string]any)
	f, _ := m["features"].(map[string]any)
	if _, ok := f["downloads"]; !ok {
		return false
	}
	delete(f, "downloads")
	return true
}

func checkHeader(t target, b []byte, opts Options) []Problem {
	var url string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			break // header lives in the leading comment block
		}
		if m := headerRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			url = m[1]
			break
		}
	}
	p := func(msg string, warn bool) []Problem {
		return []Problem{{File: t.file, Message: msg, Warning: warn}}
	}
	want := fmt.Sprintf("# yaml-language-server: $schema=%s<version>/schema/%s.schema.json", schemaURLBase, t.schema)
	if url == "" {
		return p("missing `# yaml-language-server: $schema=...` header; expected `"+want+"`", false)
	}
	m := urlRe.FindStringSubmatch(url)
	if m == nil {
		return p("unrecognised $schema URL "+strconv.Quote(url)+"; expected `"+want+"`", false)
	}
	ver, name := m[1], m[2]
	if name != t.schema {
		return p(fmt.Sprintf("$schema header names schema %q but this file is validated as %q", name, t.schema), false)
	}
	run := opts.RunningVersion
	if run == "" || run == "(devel)" || run == "(unknown)" || ver == run {
		return nil
	}
	return p(fmt.Sprintf("$schema header is for engine %s but the running engine is %s; run `github-yaml upgrade`", ver, run), true)
}

type finding struct{ path, msg string }

func ptr(base string, key string) string {
	key = strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
	return base + "/" + key
}

// restrict reports anchors, aliases, merge keys, explicit tags and duplicate
// keys anywhere under n.
func restrict(n *yaml.Node, path string) []finding {
	var out []finding
	if n.Kind == yaml.AliasNode {
		out = append(out, finding{path, "aliases (*" + n.Value + ") are not allowed"})
		return out // do not descend into the anchor target
	}
	if n.Anchor != "" {
		out = append(out, finding{path, "anchors (&" + n.Anchor + ") are not allowed"})
	}
	if n.Style&yaml.TaggedStyle != 0 {
		out = append(out, finding{path, "explicit tags (" + n.Tag + ") are not allowed"})
	}
	switch n.Kind {
	case yaml.MappingNode:
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Kind == yaml.ScalarNode && (k.Tag == "!!merge" || (k.Value == "<<" && k.Style == 0)) {
				out = append(out, finding{path, "merge keys (<<) are not allowed"})
				out = append(out, restrict(v, path)...)
				continue
			}
			if k.Kind != yaml.ScalarNode {
				out = append(out, finding{path, "mapping keys must be plain strings"})
				continue
			}
			out = append(out, restrict(k, ptr(path, k.Value))...)
			if why := yaml11Key(k); why != "" {
				out = append(out, finding{ptr(path, k.Value), plainMsg("key", k.Value, why)})
			}
			if seen[k.Value] {
				out = append(out, finding{path, "duplicate key " + strconv.Quote(k.Value)})
			}
			seen[k.Value] = true
			out = append(out, restrict(v, ptr(path, k.Value))...)
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			out = append(out, restrict(c, path+"/"+strconv.Itoa(i))...)
		}
	case yaml.ScalarNode:
		if why := yaml11Value(n); why != "" {
			out = append(out, finding{path, plainMsg("scalar", n.Value, why)})
		}
	}
	return out
}

// OpenTofu's yamldecode (go-cty-yaml) resolves plain scalars by YAML 1.1
// rules and yaml.v3 by YAML 1.2, so a plain scalar the two read differently
// would be validated as one value and planned as another. yaml11Value and
// yaml11Key name the reason such a plain scalar is refused, or return "".
// Quoted scalars mean the same to both and are never refused.
//
// yaml11Words and floatLike are the export package's quoting rules (export
// quotes these strings when it writes a file).
var (
	yaml11Words = map[string]bool{"y": true, "n": true, "yes": true, "no": true, "on": true, "off": true}
	floatLike   = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)
	// leadingZero is 017 (yaml.v3: octal 15; OpenTofu: 17) and 0b101 (yaml.v3:
	// 5; OpenTofu: the string "0b101"). It counts only when yaml.v3 reads a
	// number: 0b2 or 0b1_2 is a string to both.
	leadingZero = regexp.MustCompile(`^[-+]?0(b[0-9_]+|[0-9_]+)$`)
	// agreedInt is the integer forms OpenTofu reads as the same number as
	// yaml.v3: decimal, 0x<hex> and 0o<octal>. Other forms yaml.v3 reads as
	// integers (0X1F, +0x1F, 0B1, 0O17, +0o17) are strings to OpenTofu.
	agreedInt = regexp.MustCompile(`^([-+]?(0|[1-9][0-9]*)|0x[0-9a-fA-F]+|0o[0-7]+)$`)
	// canonicalInt is the only number form a key may take: OpenTofu turns a
	// number key into its canonical decimal string (1.0 -> "1", +12 -> "12").
	canonicalInt = regexp.MustCompile(`^(0|-?[1-9][0-9]*)$`)
)

func yaml11Value(n *yaml.Node) string {
	if n.Kind != yaml.ScalarNode || n.Style != 0 {
		return ""
	}
	tag := n.ShortTag()
	switch {
	case yaml11Words[strings.ToLower(n.Value)]:
		return "a YAML 1.1 boolean"
	case tag == "!!timestamp":
		return "a timestamp, which OpenTofu rewrites as RFC 3339"
	case (tag == "!!int" || tag == "!!float") && leadingZero.MatchString(n.Value):
		return "a number OpenTofu and yaml.v3 read differently"
	case (tag == "!!int" || tag == "!!float") && strings.Contains(n.Value, "_"):
		return "a number here but a string in OpenTofu"
	case tag == "!!str" && floatLike.MatchString(n.Value):
		return "a string here but a number in OpenTofu"
	case tag == "!!int" && !agreedInt.MatchString(n.Value):
		why := "a number here but a string in OpenTofu"
		var i int64
		if n.Decode(&i) == nil {
			why += " (write " + strconv.FormatInt(i, 10) + " for the number)"
		}
		return why
	}
	return ""
}

// yaml11Key adds the key-only reasons; a reason yaml11Value gives is
// reported by restrict's scalar case already.
func yaml11Key(n *yaml.Node) string {
	if n.Kind != yaml.ScalarNode || n.Style != 0 || yaml11Value(n) != "" {
		return ""
	}
	switch tag := n.ShortTag(); {
	case tag == "!!null":
		return "null, which OpenTofu refuses as a mapping key"
	case tag == "!!bool" && n.Value != "true" && n.Value != "false":
		return "a boolean OpenTofu rewrites as the key " + strconv.Quote(strings.ToLower(n.Value))
	case (tag == "!!int" || tag == "!!float") && !canonicalInt.MatchString(n.Value):
		return "a number OpenTofu rewrites as a different key"
	}
	return ""
}

func plainMsg(what, value, why string) string {
	return fmt.Sprintf("plain %s %q is %s; quote it", what, value, why)
}

// toValue converts a restriction-free node into JSON-schema-validatable data.
// Scalars follow yaml.v3's resolution, so `yes` stays the string "yes" and
// fails a boolean schema; timestamps and binary stay strings.
func toValue(n *yaml.Node, path string) (any, []finding) {
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		var fs []finding
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			v, f := toValue(n.Content[i+1], ptr(path, k))
			m[k] = v
			fs = append(fs, f...)
		}
		return m, fs
	case yaml.SequenceNode:
		a := make([]any, 0, len(n.Content))
		var fs []finding
		for i, c := range n.Content {
			v, f := toValue(c, path+"/"+strconv.Itoa(i))
			a = append(a, v)
			fs = append(fs, f...)
		}
		return a, fs
	case yaml.ScalarNode:
		switch n.ShortTag() {
		case "!!null":
			return nil, nil
		case "!!bool":
			var b bool
			if err := n.Decode(&b); err == nil {
				return b, nil
			}
		case "!!int":
			var i int64
			if err := n.Decode(&i); err == nil {
				return i, nil
			}
			var f float64
			if err := n.Decode(&f); err == nil {
				return f, nil
			}
		case "!!float":
			var f float64
			if err := n.Decode(&f); err == nil {
				return f, nil
			}
		}
		return n.Value, nil
	}
	return nil, []finding{{path, "unsupported YAML node"}}
}

var printer = message.NewPrinter(language.English)

// leaves flattens a validation error tree to its leaf causes, deduplicated and
// ordered by instance path then message.
func leaves(ve *jsonschema.ValidationError) []finding {
	seen := map[finding]bool{}
	var out []finding
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			p := ""
			if len(e.InstanceLocation) > 0 {
				var sb strings.Builder
				for _, tok := range e.InstanceLocation {
					sb.WriteString(ptr("", tok))
				}
				p = sb.String()
			}
			msg := e.ErrorKind.LocalizedString(printer)
			if _, ok := e.ErrorKind.(*kind.FalseSchema); ok {
				// A key a conditional forbids ("allowed_values": false); the
				// library's text is "false schema".
				msg = "not allowed here (see the schema description)"
			}
			f := finding{p, msg}
			if !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
			return
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	sort.SliceStable(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

// noDefaultFindings replaces the schema's findings at default_value and
// required of a true_false or multi_select definition (a false schema, a
// const false, or a list default's type error) with one finding per key
// that says why the key is refused and what to use instead
// (repofile.NoDefaultReason, repofile.NoDefaultInstead). For the other
// types, a default_value refused because required is not true says that
// GitHub refuses it.
func noDefaultFindings(doc any, ls []finding) []finding {
	defs, _ := doc.(map[string]any)
	var out []finding
	done := map[string]bool{}
	for _, l := range ls {
		i := strings.LastIndexByte(l.path, '/')
		if i <= 0 {
			out = append(out, l)
			continue
		}
		key := l.path[i+1:]
		def, _ := defs[strings.ReplaceAll(strings.ReplaceAll(l.path[1:i], "~1", "/"), "~0", "~")].(map[string]any)
		typ, _ := def["value_type"].(string)
		if key == "default_value" && !repofile.NoDefault(typ) && def["required"] != true {
			out = append(out, finding{l.path, "default_value is allowed only with required: true: GitHub refuses a default for a property " +
				"that is not required (422 \"Validation failed: Default value must be empty\"); set required: true, or leave default_value out"})
			continue
		}
		if (key != "default_value" && key != "required") || !repofile.NoDefault(typ) {
			out = append(out, l)
			continue
		}
		if done[l.path] {
			continue
		}
		done[l.path] = true
		msg := fmt.Sprintf("default_value is not allowed for a %s property: %s; leave it out, or %s",
			typ, repofile.NoDefaultReason(typ), repofile.NoDefaultInstead(typ))
		if key == "required" {
			msg = fmt.Sprintf("required: true is not allowed for a %s property, since GitHub needs a default_value for it: %s; leave required out, or %s",
				typ, repofile.NoDefaultReason(typ), repofile.NoDefaultInstead(typ))
		}
		out = append(out, finding{l.path, msg})
	}
	return out
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
