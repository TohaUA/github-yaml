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
	"sort"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

// Migration rewrites one config file written for engine From into the shape
// engine To expects. file is the slash path relative to the config repo
// (github-yaml.yaml, defaults.yaml, repos/<r>.yaml, org/<x>.yaml); doc is
// its document node. Apply reports whether it changed doc.
type Migration struct {
	From, To string
	Apply    func(file string, doc *yaml.Node) (changed bool, err error)
}

// Registry holds the engine's migrations. Empty in v0.1.0.
var Registry []Migration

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
// A version that cannot be ordered (a pseudo-version, a pre-release, a
// branch name) is an error, never a silent skip.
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
// the files it changed (slash paths), sorted.
func Run(dir, fromVersion, toVersion string) ([]string, error) {
	steps, err := chain(Registry, fromVersion, toVersion)
	if err != nil {
		return nil, err
	}
	files, schemas, err := validate.Locate(dir)
	if err != nil {
		return nil, err
	}
	var changed []string
	for i, f := range files {
		full := filepath.Join(dir, filepath.FromSlash(f))
		orig, err := os.ReadFile(full)
		if err != nil {
			return nil, err
		}
		b, err := migrateFile(f, orig, steps)
		if err != nil {
			return nil, err
		}
		b = rewriteHeader(b, schemas[i], toVersion)
		if bytes.Equal(b, orig) {
			continue
		}
		if err := os.WriteFile(full, b, 0o644); err != nil {
			return nil, err
		}
		changed = append(changed, f)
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

// compare orders vMAJOR[.MINOR[.PATCH]] release versions; ok is false
// when either is not one (pre-releases and pseudo-versions included).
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

// parse returns major, minor and patch of a release version.
func parse(v string) ([3]int, bool) {
	var out [3]int
	s, ok := strings.CutPrefix(v, "v")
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
