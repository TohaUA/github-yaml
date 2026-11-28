// Package repofile computes the few effective repository settings the CLI
// itself needs (visibility, runner_group, archived) from repos/<repo>.yaml
// and defaults.yaml, with the same layering as terraform/root/repo:
//
//   - a key the repo file sets (even to null) wins over defaults.yaml;
//   - an archived repo (archived: true in its own file) ignores defaults.yaml;
//   - visibility falls back to the module default, private.
//
// Keep it the single Go copy of this rule.
package repofile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Meta is the effective subset of one repository's settings.
type Meta struct {
	Visibility  string // public | private | internal
	RunnerGroup string // "" when none (absent, or null opt-out)
	Archived    bool
}

// Effective reads dir/repos/<repo>.yaml and dir/defaults.yaml (optional).
func Effective(dir, repo string) (Meta, error) {
	r, err := load(filepath.Join(dir, "repos", repo+".yaml"), true)
	if err != nil {
		return Meta{}, err
	}
	m := Meta{Archived: r["archived"] == true}
	d := map[string]any{}
	if !m.Archived {
		if d, err = load(filepath.Join(dir, "defaults.yaml"), false); err != nil {
			return Meta{}, err
		}
	}
	pick := func(k string) string {
		v, ok := r[k]
		if !ok {
			v = d[k]
		}
		s, _ := v.(string)
		return s
	}
	m.Visibility = pick("visibility")
	if m.Visibility == "" {
		m.Visibility = "private"
	}
	m.RunnerGroup = pick("runner_group")
	return m, nil
}

// load decodes a YAML mapping; an empty or comment-only file is {}.
func load(path string, required bool) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) && !required {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("repofile: %w", err)
	}
	m := map[string]any{}
	if strings.TrimSpace(string(b)) == "" {
		return m, nil
	}
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("repofile: %s: %w", filepath.Base(path), err)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}
