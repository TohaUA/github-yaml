// Package repofile computes the few effective repository settings the CLI
// itself needs (visibility, runner_group, archived, the keys of the keyed
// sections) from repos/<repo>.yaml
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
	"sort"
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

// keyedSections are the sections merged by key (load.tf keyed_sections).
var keyedSections = []string{"rulesets", "branch_protections", "deploy_keys", "variables", "environments", "environment_branch_patterns"}

// KeyedKeys returns, per keyed section, the sorted keys of the effective
// config of dir/repos/<repo>.yaml: defaults.yaml and the repo file merged by
// key, a null entry removing the defaults entry, a section the repo file
// sets to null dropped whole, and defaults.yaml ignored for an archived
// repo. A section with no keys is absent.
func KeyedKeys(dir, repo string) (map[string][]string, error) {
	r, err := load(filepath.Join(dir, "repos", repo+".yaml"), true)
	if err != nil {
		return nil, err
	}
	d := map[string]any{}
	if r["archived"] != true {
		if d, err = load(filepath.Join(dir, "defaults.yaml"), false); err != nil {
			return nil, err
		}
	}
	out := map[string][]string{}
	for _, k := range keyedSections {
		if v, set := r[k]; set && v == nil {
			continue
		}
		merged := map[string]any{}
		for _, src := range []map[string]any{d, r} {
			m, _ := src[k].(map[string]any)
			for ek, ev := range m {
				merged[ek] = ev
			}
		}
		var keys []string
		for ek, ev := range merged {
			if ev != nil {
				keys = append(keys, ek)
			}
		}
		if len(keys) > 0 {
			sort.Strings(keys)
			out[k] = keys
		}
	}
	return out, nil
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
