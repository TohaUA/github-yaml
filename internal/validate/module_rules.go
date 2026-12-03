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
