// Package repofile computes the few effective repository settings the CLI
// itself needs (visibility, runner_group, archived, the keys of the keyed
// sections, the effective labels and community, and the whole merged
// document for validate) from repos/<repo>.yaml and defaults.yaml, with the
// same layering as terraform/root/repo:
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

	"github.com/TohaUA/github-yaml/internal/dependabot"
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
var keyedSections = []string{"rulesets", "branch_protections", "deploy_keys", "variables", "environments", "environment_branch_patterns", "labels", "custom_properties"}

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
		if k == "labels" && !labelsManaged(r, d) {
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

// objectSections are the sections merged one level deep (load.tf
// object_sections).
var objectSections = []string{"features", "merge", "security", "actions", "pages"}

// Merged returns load.tf's effective document for dir/repos/<repo>.yaml
// (the module's config before its optional() defaults): plain keys whole,
// the later file winning; object sections merged one level deep, null when
// the repo file sets them to null or neither file holds an object; keyed
// sections merged by key with null entries dropped ({} when the repo file
// sets the section to null; labels only while managed); access one level
// deep with its maps merged by key (a repo-file null sub-map empties it).
// defaults.yaml is ignored for an archived repo.
func Merged(dir, repo string) (map[string]any, error) {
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
	has := func(m map[string]any, k string) bool { _, ok := m[k]; return ok }
	repoNull := func(k string) bool { return has(r, k) && r[k] == nil }
	asMap := func(v any) map[string]any { m, _ := v.(map[string]any); return m }
	merge := func(ms ...map[string]any) map[string]any {
		out := map[string]any{}
		for _, m := range ms {
			for k, v := range m {
				out[k] = v
			}
		}
		return out
	}
	structured := map[string]bool{"access": true}
	for _, k := range objectSections {
		structured[k] = true
	}
	for _, k := range keyedSections {
		structured[k] = true
	}

	out := map[string]any{}
	for _, src := range []map[string]any{d, r} {
		for k, v := range src {
			if !structured[k] {
				out[k] = v
			}
		}
	}
	for _, k := range objectSections {
		if !has(d, k) && !has(r, k) {
			continue
		}
		if repoNull(k) || (d[k] == nil && r[k] == nil) {
			out[k] = nil
		} else {
			out[k] = merge(asMap(d[k]), asMap(r[k]))
		}
	}
	for _, k := range keyedSections {
		if (!has(d, k) && !has(r, k)) || (k == "labels" && !labelsManaged(r, d)) {
			continue
		}
		m := map[string]any{}
		if !repoNull(k) {
			for ek, ev := range merge(asMap(d[k]), asMap(r[k])) {
				if ev != nil {
					m[ek] = ev
				}
			}
		}
		out[k] = m
	}
	if has(d, "access") || has(r, "access") {
		accessNull := d["access"] == nil
		if has(r, "access") {
			accessNull = r["access"] == nil
		}
		if accessNull {
			out["access"] = nil
		} else {
			da, ra := asMap(d["access"]), asMap(r["access"])
			acc := map[string]any{}
			for _, src := range []map[string]any{da, ra} {
				for sk := range src {
					m := map[string]any{}
					if !(has(ra, sk) && ra[sk] == nil) {
						for ek, ev := range merge(asMap(da[sk]), asMap(ra[sk])) {
							if ev != nil {
								m[ek] = ev
							}
						}
					}
					acc[sk] = m
				}
			}
			out["access"] = acc
		}
	}
	return out, nil
}

// Dependabot compiles the selected ecosystems using the effective repo settings.
func Dependabot(dir, repo string) (dependabot.Desired, error) {
	effective, err := Merged(dir, repo)
	if err != nil {
		return dependabot.Desired{}, err
	}
	return dependabot.Resolve(dir, repo, effective)
}

// labelsManaged is load.tf's labels_managed: a non-null labels map applies
// (the repo file's when it has the key, else defaults.yaml's) and the repo
// is not archived. d is the defaults document as layered (empty for an
// archived repo).
func labelsManaged(r, d map[string]any) bool {
	if r["archived"] == true {
		return false
	}
	if v, set := r["labels"]; set {
		return v != nil
	}
	return d["labels"] != nil
}

// Labels returns the sorted names of the effective labels of
// dir/repos/<repo>.yaml and whether labels are managed at all: merged by
// key like the other keyed sections, but a labels: null (in either file)
// and an archived repository leave labels unmanaged rather than empty.
// ignored reports an archived repo file that sets a non-null labels, which
// the root ignores.
func Labels(dir, repo string) (names []string, managed, ignored bool, err error) {
	r, err := load(filepath.Join(dir, "repos", repo+".yaml"), true)
	if err != nil {
		return nil, false, false, err
	}
	if r["archived"] == true {
		return nil, false, r["labels"] != nil, nil
	}
	d, err := load(filepath.Join(dir, "defaults.yaml"), false)
	if err != nil {
		return nil, false, false, err
	}
	if !labelsManaged(r, d) {
		return nil, false, false, nil
	}
	keys, err := KeyedKeys(dir, repo)
	if err != nil {
		return nil, false, false, err
	}
	return keys["labels"], true, false, nil
}

// Community returns the effective community section of
// dir/repos/<repo>.yaml (the API step's settings,
// docs/reference/config/repo.md#community), merged one
// level deep like load.tf's object sections: a key the repo file sets
// replaces the defaults.yaml key, and a null key (in either file, the repo
// file's winning) leaves that setting unmanaged and is dropped. community:
// null in the repo file drops the defaults section whole. An archived
// repository ignores community (frozen, as with defaults.yaml) and returns
// nil, false; so does an effective section with no key.
func Community(dir, repo string) (map[string]any, bool, error) {
	r, err := load(filepath.Join(dir, "repos", repo+".yaml"), true)
	if err != nil {
		return nil, false, err
	}
	if r["archived"] == true {
		return nil, false, nil
	}
	if v, set := r["community"]; set && v == nil {
		return nil, false, nil
	}
	d, err := load(filepath.Join(dir, "defaults.yaml"), false)
	if err != nil {
		return nil, false, err
	}
	merged := map[string]any{}
	for _, src := range []map[string]any{d, r} {
		m, _ := src["community"].(map[string]any)
		for k, v := range m {
			merged[k] = v
		}
	}
	for k, v := range merged {
		if v == nil {
			delete(merged, k)
		}
	}
	if len(merged) == 0 {
		return nil, false, nil
	}
	return merged, true, nil
}

// CreateSources reports whether the effective config of
// dir/repos/<repo>.yaml sets a non-null fork and a non-null template, the
// create-only sources of a repository's content. Both are plain keys: a key
// the repo file sets (even to null) wins over defaults.yaml, and an archived
// repo ignores defaults.yaml.
func CreateSources(dir, repo string) (fork, template bool, err error) {
	r, err := load(filepath.Join(dir, "repos", repo+".yaml"), true)
	if err != nil {
		return false, false, err
	}
	d := map[string]any{}
	if r["archived"] != true {
		if d, err = load(filepath.Join(dir, "defaults.yaml"), false); err != nil {
			return false, false, err
		}
	}
	set := func(k string) bool {
		v, ok := r[k]
		if !ok {
			v = d[k]
		}
		return v != nil
	}
	return set("fork"), set("template"), nil
}

// CommunityIgnored reports an archived repo file that sets a non-null
// community, which the engine ignores.
func CommunityIgnored(dir, repo string) (bool, error) {
	r, err := load(filepath.Join(dir, "repos", repo+".yaml"), true)
	if err != nil {
		return false, err
	}
	return r["archived"] == true && r["community"] != nil, nil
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
