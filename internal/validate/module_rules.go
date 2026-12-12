package validate

import (
	"os"
	"path/filepath"
	"sort"

	"github.com/TohaUA/github-yaml/internal/repofile"
	"gopkg.in/yaml.v3"
)

// moduleRuleProblems is Semantic's copy of the cross-field validation blocks
// of terraform/modules/repository/variables.tf, checked on the effective
// config (repofile.Merged) with the module's optional() defaults, so a file
// that passes validate does not fail at plan. Messages are the module's
// error_message; TestModuleValidationsHaveCounterparts keeps the two in step.
// ownerKind is github-yaml.yaml's kind ("" when unreadable: the org-only
// rule is skipped).
func moduleRuleProblems(dir, repo, file, ownerKind string) []Problem {
	m, err := repofile.Merged(dir, repo)
	if err != nil {
		return nil
	}
	var probs []Problem
	add := func(path, msg string) {
		probs = append(probs, Problem{File: file, Path: path, Message: msg})
	}
	obj := func(v any) map[string]any { o, _ := v.(map[string]any); return o }

	rulesets := obj(m["rulesets"])
	for _, name := range sortedKeys(rulesets) {
		rules := obj(obj(rulesets[name])["rules"])
		if rc, set := rules["required_checks"]; set && rc != nil {
			if checks, _ := obj(rc)["checks"].([]any); len(checks) == 0 {
				add(ptr(ptr(ptr("/rulesets", name), "rules"), "required_checks"),
					"rulesets.*.rules.required_checks needs at least one entry in checks.")
			}
		}
	}

	if a := obj(m["actions"]); a != nil && a["selected"] != nil && orDefault(a["allowed"], "all") != "selected" {
		add("/actions/selected", "actions.selected is only allowed with actions.allowed: selected.")
	}

	if p := obj(m["pages"]); p != nil {
		switch orDefault(p["build_type"], "workflow") {
		case "legacy":
			if p["source_branch"] == nil {
				add("/pages/source_branch", "pages.source_branch is required when pages.build_type is legacy.")
			}
		case "workflow":
			if p["source_branch"] != nil {
				add("/pages/source_branch", "pages.source_branch is only allowed when pages.build_type is legacy.")
			}
		}
	}

	if ownerKind == "user" {
		if teams := obj(obj(m["access"])["teams"]); len(teams) > 0 {
			add("/access/teams", "access.teams is only allowed for org owners.")
		}
	}

	if cps := obj(m["custom_properties"]); len(cps) > 0 {
		if ownerKind == "user" {
			add("/custom_properties", "custom_properties is only allowed for org owners.")
		} else if ownerKind == "org" {
			// The root passes the module each property's value_type from
			// org/custom-properties.yaml ({} when the file is absent) and
			// normalises a value to a list of strings. A list for a
			// single-value property is refused here even with one element
			// (the module only sees the length): the YAML must say what it
			// means.
			types := customPropertyTypes(dir)
			for _, name := range sortedKeys(cps) {
				path := ptr("/custom_properties", name)
				typ, defined := types[name]
				if !defined {
					add(path, "custom_properties names a property not defined in org/custom-properties.yaml (spell it as there, case included).")
					continue
				}
				v := cps[name]
				if _, isList := v.([]any); isList && typ != "multi_select" {
					add(path, "custom_properties takes one value for a property that is not multi_select.")
					continue
				}
				if typ == "true_false" {
					s, isStr := v.(string)
					if _, isBool := v.(bool); !isBool && (!isStr || (s != "true" && s != "false")) {
						add(path, "custom_properties takes true or false for a true_false property.")
					}
				}
			}
		}
	}

	envs := obj(m["environments"])
	patterns := obj(m["environment_branch_patterns"])
	policy := func(name string) string { s, _ := obj(envs[name])["branch_policy"].(string); return s }
	for _, name := range sortedKeys(envs) {
		if ps, _ := patterns[name].([]any); policy(name) == "custom" && len(ps) == 0 {
			add(ptr(ptr("/environments", name), "branch_policy"),
				"an environment with branch_policy custom needs at least one pattern in environment_branch_patterns.")
		}
	}
	for _, name := range sortedKeys(patterns) {
		if policy(name) != "custom" {
			add(ptr("/environment_branch_patterns", name),
				"environment_branch_patterns is only allowed for environments with branch_policy custom.")
		}
	}
	return probs
}

// orDefault is an optional() attribute: null takes the module default.
func orDefault(v any, def string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// customPropertyTypes reads property name -> value_type from
// dir/org/custom-properties.yaml; empty when the file is absent or
// unreadable (the schema check reports a malformed file).
func customPropertyTypes(dir string) map[string]string {
	out := map[string]string{}
	for name, d := range customPropertyDefs(dir) {
		out[name] = d.ValueType
	}
	return out
}

// customPropertyDef is one definition of org/custom-properties.yaml.
type customPropertyDef struct {
	ValueType     string   `yaml:"value_type"`
	AllowedValues []string `yaml:"allowed_values"`
}

// customPropertyDefs decodes dir/org/custom-properties.yaml; nil when the
// file is absent or unreadable.
func customPropertyDefs(dir string) map[string]customPropertyDef {
	b, err := os.ReadFile(filepath.Join(dir, "org", "custom-properties.yaml"))
	if err != nil {
		return nil
	}
	var defs map[string]customPropertyDef
	if yaml.Unmarshal(b, &defs) != nil {
		return nil
	}
	return defs
}

// ownerKind reads kind from dir/github-yaml.yaml; "" when it cannot.
func ownerKind(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "github-yaml.yaml"))
	if err != nil {
		return ""
	}
	var c struct {
		Kind string `yaml:"kind"`
	}
	if yaml.Unmarshal(b, &c) != nil {
		return ""
	}
	return c.Kind
}
