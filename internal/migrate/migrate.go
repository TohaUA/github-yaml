// Package migrate upgrades a config repository's YAML between engine
// versions (github-yaml upgrade): it applies the registered migrations
// along the From -> To chain and rewrites every `$schema` header to the new
// version.
package migrate

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

// Migration rewrites config written for engine From into the shape engine
// To expects. Exactly one of Apply and Tree is set.
//
// Apply rewrites one file: file is the slash path relative to the config
// repo (github-yaml.yaml, defaults.yaml, repos/<r>.yaml, org/<x>.yaml); doc
// is its document node. Apply reports whether it changed doc.
//
// Tree rewrites the config as a whole: it receives every located file
// (slash path -> bytes, after the Apply steps, before the headers are
// rewritten) and returns the files to replace or create, a new one with
// its `$schema` header for toVersion. A Tree step is standing: Run applies
// it on every run whose target is not before its To, whatever the
// from-version, so it must be idempotent.
type Migration struct {
	From, To string
	Apply    func(file string, doc *yaml.Node) (changed bool, err error)
	Tree     func(files map[string][]byte, toVersion string) (map[string][]byte, error)
}

// Registry holds the engine's migrations.
var Registry = []Migration{
	{From: "v0.2.0", To: "v0.3.0", Apply: addCI},
	{From: "v0.4.0", To: "v0.5.0", Apply: dropDownloads},
	{From: "v0.7.0", To: "v0.8.0", Tree: splitDependabot},
}

// dropDownloads deletes features.downloads, removed in v0.5.0 (the provider
// deprecates has_downloads), from defaults.yaml and repos/*.yaml. A
// `features` mapping it leaves empty goes too: a bare `features:` in a repo
// file is null, which would drop the features of defaults.yaml.
func dropDownloads(file string, doc *yaml.Node) (bool, error) {
	if file != "defaults.yaml" && (!strings.HasPrefix(file, "repos/") || !strings.HasSuffix(file, ".yaml")) {
		return false, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return false, nil // not a repo file the schema accepts; validate reports it
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "features" {
			continue
		}
		f := root.Content[i+1]
		if f.Kind != yaml.MappingNode {
			return false, nil
		}
		for j := 0; j+1 < len(f.Content); j += 2 {
			if f.Content[j].Value != "downloads" {
				continue
			}
			kept := nodeComments(f.Content[j], f.Content[j+1])
			f.Content = append(f.Content[:j], f.Content[j+2:]...)
			if len(f.Content) > 0 {
				keepComments(doc, f, j, kept)
				return true, nil
			}
			// The features key, its mapping and the downloads pair, in
			// file order: the key's head and line comments, then the
			// mapping's own, then the pair's.
			kept = append(nodeComments(root.Content[i]), append([]string{f.HeadComment, f.LineComment}, append(kept, f.FootComment)...)...)
			root.Content = append(root.Content[:i], root.Content[i+2:]...)
			keepComments(doc, root, i, kept)
			return true, nil
		}
		return false, nil
	}
	return false, nil
}

// nodeComments returns the comments on nodes and their descendants, in
// file order, empty ones included (keepComments drops them).
func nodeComments(nodes ...*yaml.Node) []string {
	var out []string
	for _, n := range nodes {
		out = append(out, n.HeadComment, n.LineComment)
		out = append(out, nodeComments(n.Content...)...)
		out = append(out, n.FootComment)
	}
	return out
}

// keepComments puts the comments of a pair removed from mapping m at key
// index i back into the document: above the key that now sits at i, else
// below m's last value, else (m is now empty) at the document's head, where
// a `$schema` header among them stays the first line. Line comments become
// lines of their own.
func keepComments(doc, m *yaml.Node, i int, comments []string) {
	var lines []string
	for _, c := range comments {
		if c != "" {
			lines = append(lines, c)
		}
	}
	if len(lines) == 0 {
		return
	}
	join := func(a, b string) string {
		if a == "" {
			return b
		}
		if b == "" {
			return a
		}
		return a + "\n" + b
	}
	text := strings.Join(lines, "\n")
	switch {
	case i < len(m.Content):
		m.Content[i].HeadComment = join(text, m.Content[i].HeadComment)
	case len(m.Content) > 0:
		last := m.Content[len(m.Content)-2]
		last.FootComment = join(last.FootComment, text)
	default:
		doc.HeadComment = join(doc.HeadComment, text)
	}
}

// addCI adds the v0.3.0 `ci:` block with its defaults to github-yaml.yaml
// when the config repo can run the engine's CI workflows: kind user with
// state.mode git (an absent state.mode is s3). A file that already has a
// `ci:` block is left alone, so the migration is idempotent.
func addCI(file string, doc *yaml.Node) (bool, error) {
	if file != "github-yaml.yaml" {
		return false, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return false, fmt.Errorf("top level is not a mapping")
	}
	// A bare `ci:` (null) is an empty block to config.Load, and no block to
	// the schema: it gets the defaults in place, like an absent key.
	null := mapValue(root, "ci")
	if null != nil && (null.Kind != yaml.ScalarNode || null.ShortTag() != "!!null") {
		return false, nil
	}
	kind := mapValue(root, "kind")
	if kind == nil || kind.Value != "user" {
		return false, nil
	}
	state := mapValue(root, "state")
	if state == nil || state.Kind != yaml.MappingNode {
		return false, nil
	}
	if mode := mapValue(state, "mode"); mode == nil || mode.Value != "git" {
		return false, nil
	}
	str := func(v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v} }
	ci := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		str("runner"), str("ubuntu-latest"),
		str("watch"), {Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle},
	}}
	if null != nil {
		ci.HeadComment, ci.LineComment, ci.FootComment = null.HeadComment, null.LineComment, null.FootComment
		*null = *ci
		return true, nil
	}
	root.Content = append(root.Content, str("ci"), ci)
	return true, nil
}

// mapValue returns the value node of key in mapping m, or nil.
func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// headerLine returns the index of the `$schema` header among the file's
// leading comment lines, or -1.
func headerLine(lines []string) (int, string, string) {
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if !strings.HasPrefix(t, "#") {
			break
		}
		if v, name, ok := validate.ParseHeader(t); ok {
			return i, v, name
		}
	}
	return -1, "", ""
}

// ConfigVersion is the engine version the config repo at dir was last
// written for, read from the `$schema` headers. Headers that disagree are an
// error: fix them by hand, then upgrade.
func ConfigVersion(dir string) (string, error) {
	files, _, err := validate.Locate(dir)
	if err != nil {
		return "", err
	}
	byVersion := map[string][]string{}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil {
			return "", err
		}
		if i, v, _ := headerLine(strings.Split(string(b), "\n")); i >= 0 {
			byVersion[v] = append(byVersion[v], f)
		}
	}
	switch len(byVersion) {
	case 0:
		return "", fmt.Errorf("migrate: no `$schema` header in %s; pass the version the config was written for", dir)
	case 1:
		for v := range byVersion {
			return v, nil
		}
	}
	var parts []string
	for v, fs := range byVersion {
		parts = append(parts, fmt.Sprintf("%s (%s)", v, strings.Join(fs, ", ")))
	}
	sort.Strings(parts)
	return "", fmt.Errorf("migrate: `$schema` headers disagree: %s", strings.Join(parts, "; "))
}

// chain picks, in From order, every migration that moves past fromVersion
// without passing toVersion: To > from and To <= to. Versions compare as
// semver, so a config at v0.1.3 still gets a v0.1.0 -> v0.2.0 migration.
// A release candidate vX.Y.Z-rc.N orders as its release vX.Y.Z, so
// v0.2.6 -> v0.3.0-rc.1 runs the v0.3.0 migrations and rc.1 -> rc.2 -> the
// release only rewrites headers. Any other version that cannot be ordered
// (a pseudo-version, another pre-release, a branch name) is an error, never
// a silent skip.
func chain(reg []Migration, from, to string) ([]Migration, error) {
	cmp, ok := compare(from, to)
	if !ok {
		return nil, fmt.Errorf("migrate: cannot order versions %q and %q (need vMAJOR.MINOR.PATCH)", from, to)
	}
	if cmp > 0 {
		return nil, fmt.Errorf("migrate: config is for %s, newer than the running engine %s; downgrades are not supported", from, to)
	}
	var steps []Migration
	for _, m := range reg {
		c, ok1 := compare(m.From, m.To)
		_, ok2 := compare(m.To, to)
		if !ok1 || !ok2 || c >= 0 {
			return nil, fmt.Errorf("migrate: registered migration %q -> %q cannot be ordered", m.From, m.To)
		}
		pastFrom, _ := compare(m.To, from)
		notPastTo, _ := compare(m.To, to)
		if pastFrom > 0 && notPastTo <= 0 {
			steps = append(steps, m)
		}
	}
	sort.SliceStable(steps, func(i, j int) bool {
		c, _ := compare(steps[i].From, steps[j].From)
		return c < 0
	})
	return steps, nil
}

// Run applies the migrations from fromVersion to toVersion to every config
// file of dir, then rewrites every `$schema` header to toVersion. It returns
// the files it changed or created (slash paths), sorted.
//
// The Apply steps of the chain run first, file by file; then every Tree
// step whose To is not past toVersion, in From order, whatever fromVersion
// is (a standing step). Tree steps run after every Apply step of the
// chain: correct while the only Tree step is the newest migration.
//
// Every file is read and migrated before the first one is written, so a
// file that does not parse fails the run with the config repo as it was.
// New files are written first, so a rerun finds them. github-yaml.yaml is
// written last: if a write fails, it does not yet hold what a migration
// added (the default ci block), which a rerun could not tell from what the
// owner wrote.
func Run(dir, fromVersion, toVersion string) ([]string, error) {
	steps, err := chain(Registry, fromVersion, toVersion)
	if err != nil {
		return nil, err
	}
	files, schemas, err := validate.Locate(dir)
	if err != nil {
		return nil, err
	}
	orig := map[string][]byte{}
	cur := map[string][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil {
			return nil, err
		}
		orig[f] = b
		if cur[f], err = migrateFile(f, b, steps); err != nil {
			return nil, err
		}
	}
	var trees []Migration
	for _, m := range Registry {
		if notPastTo, _ := compare(m.To, toVersion); m.Tree != nil && notPastTo <= 0 {
			trees = append(trees, m)
		}
	}
	sort.SliceStable(trees, func(i, j int) bool {
		c, _ := compare(trees[i].From, trees[j].From)
		return c < 0
	})
	var created []string
	for _, m := range trees {
		out, err := m.Tree(cur, toVersion)
		if err != nil {
			return nil, err
		}
		for f, b := range out {
			if _, ok := cur[f]; !ok {
				created = append(created, f)
			}
			cur[f] = b
		}
	}
	sort.Strings(created)
	type write struct {
		file string
		b    []byte
	}
	var writes, last []write
	for _, f := range created {
		writes = append(writes, write{f, cur[f]})
	}
	for i, f := range files {
		b := rewriteHeader(cur[f], schemas[i], toVersion)
		if bytes.Equal(b, orig[f]) {
			continue
		}
		if f == config.FileName {
			last = append(last, write{f, b})
			continue
		}
		writes = append(writes, write{f, b})
	}
	var changed []string
	for _, w := range append(writes, last...) {
		p := filepath.Join(dir, filepath.FromSlash(w.file))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, w.b, 0o644); err != nil {
			return nil, err
		}
		changed = append(changed, w.file)
	}
	sort.Strings(changed)
	return changed, nil
}

func migrateFile(file string, b []byte, steps []Migration) ([]byte, error) {
	if len(steps) == 0 {
		return b, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("migrate: %s: %w", file, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return b, nil // empty or comment-only: nothing to migrate
	}
	anyChanged := false
	for _, m := range steps {
		if m.Apply == nil {
			continue // a Tree step: Run applies it to the whole config
		}
		ch, err := m.Apply(file, &doc)
		if err != nil {
			return nil, fmt.Errorf("migrate: %s (%s -> %s): %w", file, m.From, m.To, err)
		}
		anyChanged = anyChanged || ch
	}
	if !anyChanged {
		return b, nil
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("migrate: %s: %w", file, err)
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// rewriteHeader sets the `$schema` header to version, adding it as the
// first line when the file has none.
func rewriteHeader(b []byte, schema, version string) []byte {
	want := validate.Header(schema, version)
	lines := strings.Split(string(b), "\n")
	if i, _, _ := headerLine(lines); i >= 0 {
		lines[i] = want
		return []byte(strings.Join(lines, "\n"))
	}
	return []byte(want + "\n" + string(b))
}

// compare orders vMAJOR[.MINOR[.PATCH]] release versions, a -rc.N
// candidate as its release; ok is false when either is not one (other
// pre-releases and pseudo-versions included).
func compare(a, b string) (int, bool) {
	pa, oka := parse(a)
	pb, okb := parse(b)
	if !oka || !okb {
		return 0, false
	}
	for i := range pa {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1, true
			}
			return 1, true
		}
	}
	return 0, true
}

// rcSuffix is the only pre-release suffix parse accepts.
var rcSuffix = regexp.MustCompile(`^-rc\.[1-9][0-9]*$`)

// parse returns major, minor and patch of a release version or of a
// release candidate (vX.Y.Z-rc.N, ordered as vX.Y.Z).
func parse(v string) ([3]int, bool) {
	var out [3]int
	s, ok := strings.CutPrefix(v, "v")
	if i := strings.IndexByte(s, '-'); ok && i >= 0 {
		if !rcSuffix.MatchString(s[i:]) {
			return out, false
		}
		s = s[:i]
	}
	if !ok || s == "" || strings.ContainsAny(s, "-+") {
		return out, false
	}
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
