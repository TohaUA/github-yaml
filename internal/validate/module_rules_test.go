package validate

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"testing"
)

// cfgKind is github-yaml.yaml for an owner of kind (user or org).
func cfgKind(kind string) string {
	return header("config") + "owner: acme\nkind: " + kind + "\nbackend: {bucket: b, endpoint: \"https://s3.example.test\", region: main, key_prefix: github/acme}\n"
}

// moduleRuleCases are the cross-field validation blocks of
// terraform/modules/repository/variables.tf that the schema cannot express,
// checked by Semantic on the effective config (defaults.yaml <- repo file,
// as load.tf merges them). Each case's want holds the exact problems.
var moduleRuleCases = []struct {
	name  string
	files map[string]string
	want  []string
}{
	{
		"required_checks without checks",
		map[string]string{
			"github-yaml.yaml":   cfgKind("org"),
			"defaults.yaml":      header("repo") + "rulesets: {main: {rules: {required_checks: {strict: true}}}}\n",
			"repos/inherit.yaml": header("repo") + "description: x\n",
			"repos/own.yaml":     header("repo") + "rulesets: {main: null, rel: {rules: {required_checks: {}}}}\n",
			"repos/ok.yaml":      header("repo") + "rulesets: {main: {rules: {required_checks: {strict: true, checks: [{context: ci}]}}}}\n",
		},
		[]string{
			"repos/inherit.yaml:/rulesets/main/rules/required_checks: rulesets.*.rules.required_checks needs at least one entry in checks.",
			"repos/own.yaml:/rulesets/rel/rules/required_checks: rulesets.*.rules.required_checks needs at least one entry in checks.",
		},
	},
	{
		"actions.selected without allowed selected",
		map[string]string{
			"github-yaml.yaml":   cfgKind("org"),
			"defaults.yaml":      header("repo") + "actions: {allowed: selected, selected: {github_owned_allowed: true}}\n",
			"repos/inherit.yaml": header("repo") + "description: x\n",
			"repos/all.yaml":     header("repo") + "actions: {allowed: all}\n",
			"repos/nullsel.yaml": header("repo") + "actions: {allowed: local_only, selected: null}\n",
		},
		[]string{
			"repos/all.yaml:/actions/selected: actions.selected is only allowed with actions.allowed: selected.",
		},
	},
	{
		"actions.selected with the module default allowed",
		map[string]string{
			"github-yaml.yaml": cfgKind("org"),
			"repos/a.yaml":     header("repo") + "actions: {selected: {github_owned_allowed: true}}\n",
		},
		[]string{
			"repos/a.yaml:/actions/selected: actions.selected is only allowed with actions.allowed: selected.",
		},
	},
	{
		"pages legacy without source_branch",
		map[string]string{
			"github-yaml.yaml":   cfgKind("org"),
			"defaults.yaml":      header("repo") + "pages: {build_type: legacy, source_branch: gh-pages}\n",
			"repos/inherit.yaml": header("repo") + "description: x\n",
			"repos/nulled.yaml":  header("repo") + "pages: {source_branch: null}\n",
			"repos/flow.yaml":    header("repo") + "pages: {build_type: workflow, source_branch: null}\n",
			"repos/optout.yaml":  header("repo") + "pages: null\n",
		},
		[]string{
			"repos/nulled.yaml:/pages/source_branch: pages.source_branch is required when pages.build_type is legacy.",
		},
	},
	{
		"pages source_branch with a workflow build",
		map[string]string{
			"github-yaml.yaml":    cfgKind("org"),
			"defaults.yaml":       header("repo") + "pages: {build_type: legacy, source_branch: gh-pages}\n",
			"repos/inherit.yaml":  header("repo") + "description: x\n",
			"repos/flow.yaml":     header("repo") + "pages: {build_type: workflow}\n",
			"repos/flownull.yaml": header("repo") + "pages: {build_type: workflow, source_branch: null}\n",
		},
		[]string{
			"repos/flow.yaml:/pages/source_branch: pages.source_branch is only allowed when pages.build_type is legacy.",
		},
	},
	{
		"pages source_branch with the module default build",
		map[string]string{
			"github-yaml.yaml":  cfgKind("org"),
			"repos/def.yaml":    header("repo") + "pages: {source_branch: gh-pages}\n",
			"repos/legacy.yaml": header("repo") + "pages: {build_type: legacy, source_branch: gh-pages}\n",
		},
		[]string{
			"repos/def.yaml:/pages/source_branch: pages.source_branch is only allowed when pages.build_type is legacy.",
		},
	},
	{
		"access.teams for a user owner",
		map[string]string{
			"github-yaml.yaml":   cfgKind("user"),
			"defaults.yaml":      header("repo") + "access: {teams: {core: push}}\n",
			"repos/inherit.yaml": header("repo") + "description: x\n",
			"repos/collab.yaml":  header("repo") + "access: {collaborators: {jdoe: push}}\n",
			"repos/removed.yaml": header("repo") + "access: {teams: {core: null}}\n",
			"repos/optout.yaml":  header("repo") + "access: null\n",
		},
		[]string{
			"repos/collab.yaml:/access/teams: access.teams is only allowed for org owners.",
			"repos/inherit.yaml:/access/teams: access.teams is only allowed for org owners.",
		},
	},
	{
		"access.teams for an org owner",
		map[string]string{
			"github-yaml.yaml": cfgKind("org"),
			"repos/a.yaml":     header("repo") + "access: {teams: {core: push}}\n",
		},
		nil,
	},
	{
		"branch_policy custom without patterns",
		map[string]string{
			"github-yaml.yaml":   cfgKind("org"),
			"defaults.yaml":      header("repo") + "environments: {prod: {branch_policy: custom}}\nenvironment_branch_patterns: {prod: [main]}\n",
			"repos/inherit.yaml": header("repo") + "description: x\n",
			"repos/nulled.yaml":  header("repo") + "environment_branch_patterns: {prod: null}\n",
			"repos/own.yaml":     header("repo") + "environments: {stage: {branch_policy: custom}}\n",
			"repos/ok.yaml":      header("repo") + "environments: {stage: {branch_policy: custom}}\nenvironment_branch_patterns: {stage: [release/*]}\n",
		},
		[]string{
			"repos/nulled.yaml:/environments/prod/branch_policy: an environment with branch_policy custom needs at least one pattern in environment_branch_patterns.",
			"repos/own.yaml:/environments/stage/branch_policy: an environment with branch_policy custom needs at least one pattern in environment_branch_patterns.",
		},
	},
	{
		"patterns for a non-custom environment",
		map[string]string{
			"github-yaml.yaml":   cfgKind("org"),
			"defaults.yaml":      header("repo") + "environments: {prod: {branch_policy: custom}}\nenvironment_branch_patterns: {prod: [main]}\n",
			"repos/inherit.yaml": header("repo") + "description: x\n",
			"repos/policy.yaml":  header("repo") + "environments: {prod: {branch_policy: protected}}\n",
			"repos/missing.yaml": header("repo") + "environments: {prod: null}\nenvironment_branch_patterns: {stage: [main], prod: null}\n",
			"repos/unset.yaml":   header("repo") + "environments: {prod: {wait_timer: 5}}\n",
		},
		[]string{
			"repos/missing.yaml:/environment_branch_patterns/stage: environment_branch_patterns is only allowed for environments with branch_policy custom.",
			"repos/policy.yaml:/environment_branch_patterns/prod: environment_branch_patterns is only allowed for environments with branch_policy custom.",
			"repos/unset.yaml:/environment_branch_patterns/prod: environment_branch_patterns is only allowed for environments with branch_policy custom.",
		},
	},
	{
		"custom_properties for a user owner",
		map[string]string{
			"github-yaml.yaml":   cfgKind("user"),
			"defaults.yaml":      header("repo") + "custom_properties: {team: platform}\n",
			"repos/inherit.yaml": header("repo") + "description: x\n",
			"repos/nulled.yaml":  header("repo") + "custom_properties: {team: null}\n",
		},
		[]string{
			"defaults.yaml:/custom_properties: custom_properties is only allowed for org owners.",
			"repos/inherit.yaml:/custom_properties: custom_properties is only allowed for org owners.",
		},
	},
	{
		"custom_properties naming an undefined property",
		map[string]string{
			"github-yaml.yaml":           cfgKind("org"),
			"org/custom-properties.yaml": cpDefs,
			"repos/ok.yaml":              header("repo") + "custom_properties: {team: core, tier: prod, langs: [go], public_ok: true}\n",
			"repos/bad.yaml":             header("repo") + "custom_properties: {owner: jdoe}\n",
		},
		[]string{
			"repos/bad.yaml:/custom_properties/owner: custom_properties names a property not defined in org/custom-properties.yaml (spell it as there, case included).",
		},
	},
	{
		// GitHub matches property names case-insensitively, but provider
		// v6.13.0 reads a repository's value back by the exact name: a
		// re-cased name is refused like an undefined one.
		"custom_properties naming a property in another case",
		map[string]string{
			"github-yaml.yaml":           cfgKind("org"),
			"org/custom-properties.yaml": cpDefs,
			"repos/bad.yaml":             header("repo") + "custom_properties: {TEAM: core}\n",
		},
		[]string{
			"repos/bad.yaml:/custom_properties/TEAM: custom_properties names a property not defined in org/custom-properties.yaml (spell it as there, case included).",
		},
	},
	{
		"custom_properties without org/custom-properties.yaml",
		map[string]string{
			"github-yaml.yaml": cfgKind("org"),
			"repos/a.yaml":     header("repo") + "custom_properties: {team: core}\n",
		},
		[]string{
			"repos/a.yaml:/custom_properties/team: custom_properties names a property not defined in org/custom-properties.yaml (spell it as there, case included).",
		},
	},
	{
		"custom_properties with several values for a single-value property",
		map[string]string{
			"github-yaml.yaml":           cfgKind("org"),
			"org/custom-properties.yaml": cpDefs,
			"defaults.yaml":              header("repo") + "custom_properties: {tier: [prod, internal]}\n",
			"repos/inherit.yaml":         header("repo") + "description: x\n",
			"repos/own.yaml":             header("repo") + "custom_properties: {tier: prod, team: [a, b]}\n",
			"repos/multi.yaml":           header("repo") + "custom_properties: {tier: null, langs: [go, dart]}\n",
		},
		[]string{
			"repos/inherit.yaml:/custom_properties/tier: custom_properties takes one value for a property that is not multi_select.",
			"repos/own.yaml:/custom_properties/team: custom_properties takes one value for a property that is not multi_select.",
		},
	},
	{
		"custom_properties true_false not true or false",
		map[string]string{
			"github-yaml.yaml":           cfgKind("org"),
			"org/custom-properties.yaml": cpDefs,
			"repos/yes.yaml":             header("repo") + "custom_properties: {public_ok: \"yes\"}\n",
			"repos/bool.yaml":            header("repo") + "custom_properties: {public_ok: false}\n",
			"repos/str.yaml":             header("repo") + "custom_properties: {public_ok: \"true\"}\n",
		},
		[]string{
			"repos/yes.yaml:/custom_properties/public_ok: custom_properties takes true or false for a true_false property.",
		},
	},
}

// cpDefs is an org/custom-properties.yaml for the custom_properties cases.
var cpDefs = header("custom-properties") + "tier: {value_type: single_select, allowed_values: [prod, internal]}\n" +
	"docs: {value_type: url}\n" +
	"langs: {value_type: multi_select, allowed_values: [go, dart]}\n" +
	"team: {value_type: string}\n" +
	"public_ok: {value_type: true_false}\n"

func TestSemantic_ModuleRules(t *testing.T) {
	for _, tc := range moduleRuleCases {
		t.Run(tc.name, func(t *testing.T) {
			got, probs := problemStrings(t, writeDir(t, tc.files))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("problems\n %q\nwant\n %q", got, tc.want)
			}
			for _, p := range probs {
				if p.Warning {
					t.Errorf("%s: a warning, want an error", p)
				}
			}
		})
	}
}

// Every validation block of the repository module has a validate
// counterpart, so a file that passes validate does not fail at plan. A new
// validation block fails this test until it is listed here: "schema" for a
// rule repo.schema.json expresses (proved by the body, which validate must
// refuse), a moduleRuleCases name for a Semantic rule (whose problems must
// carry the error_message), or "input" for a variable that is not config.
func TestModuleValidationsHaveCounterparts(t *testing.T) {
	type counterpart struct{ kind, arg string }
	covered := map[string]counterpart{
		"name must be 1-100 characters of letters, digits, '-', '_' or '.'.":                                               {"input", "repo file name, checked by config.ValidRepoName"},
		"owner_kind must be user or org.":                                                                                  {"input", "github-yaml.yaml kind, config schema"},
		"visibility must be private or public.":                                                                            {"schema", "visibility: internal\n"},
		"merge.squash_title must be PR_TITLE or COMMIT_OR_PR_TITLE.":                                                       {"schema", "merge: {squash_title: X}\n"},
		"merge.squash_message must be PR_BODY, COMMIT_MESSAGES or BLANK.":                                                  {"schema", "merge: {squash_message: X}\n"},
		"merge.merge_title must be PR_TITLE or MERGE_MESSAGE.":                                                             {"schema", "merge: {merge_title: X}\n"},
		"merge.merge_message must be PR_BODY, PR_TITLE or BLANK.":                                                          {"schema", "merge: {merge_message: X}\n"},
		"security.secret_scanning and security.secret_scanning_push_protection must be enabled, disabled or null.":         {"schema", "security: {secret_scanning: X}\n"},
		"actions.allowed must be all, local_only or selected.":                                                             {"schema", "actions: {allowed: X}\n"},
		"actions.selected is only allowed with actions.allowed: selected.":                                                 {"semantic", "actions.selected without allowed selected"},
		"actions.default_token must be read or write.":                                                                     {"schema", "actions: {default_token: X}\n"},
		"pages.build_type must be legacy or workflow.":                                                                     {"schema", "pages: {build_type: X}\n"},
		"pages.source_branch is required when pages.build_type is legacy.":                                                 {"semantic", "pages legacy without source_branch"},
		"pages.source_branch is only allowed when pages.build_type is legacy.":                                             {"semantic", "pages source_branch with the module default build"},
		"rulesets.*.target must be branch or tag.":                                                                         {"schema", "rulesets: {main: {target: X}}\n"},
		"rulesets.*.rules.required_checks needs at least one entry in checks.":                                             {"semantic", "required_checks without checks"},
		"access.teams is only allowed for org owners.":                                                                     {"semantic", "access.teams for a user owner"},
		"environments.*.branch_policy must be protected, custom or none.":                                                  {"schema", "environments: {prod: {branch_policy: X}}\n"},
		"an environment with branch_policy custom needs at least one pattern in environment_branch_patterns.":              {"semantic", "branch_policy custom without patterns"},
		"environment_branch_patterns is only allowed for environments with branch_policy custom.":                          {"semantic", "patterns for a non-custom environment"},
		"labels.*.color must be six hex digits without the leading #.":                                                     {"schema", "labels: {bug: {color: \"#ffffff\"}}\n"},
		"custom_properties is only allowed for org owners.":                                                                {"semantic", "custom_properties for a user owner"},
		"custom_properties names a property not defined in org/custom-properties.yaml (spell it as there, case included).": {"semantic", "custom_properties naming an undefined property"},
		"custom_properties takes one value for a property that is not multi_select.":                                       {"semantic", "custom_properties with several values for a single-value property"},
		"custom_properties takes true or false for a true_false property.":                                                 {"semantic", "custom_properties true_false not true or false"},
	}
	src, err := os.ReadFile("../../terraform/modules/repository/variables.tf")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?s)validation \{.*?error_message\s*=\s*("(?:[^"\\]|\\.)*")`)
	ms := re.FindAllSubmatch(src, -1)
	if len(ms) < 20 {
		t.Fatalf("found %d validation blocks; the parser is broken", len(ms))
	}
	seen := map[string]bool{}
	for _, m := range ms {
		msg, err := strconv.Unquote(string(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		seen[msg] = true
		c, ok := covered[msg]
		if !ok {
			t.Errorf("module validation %q has no validate counterpart: add a schema rule or a Semantic rule, and list it here", msg)
			continue
		}
		switch c.kind {
		case "schema":
			if probs := tree(t, repo(c.arg)); len(probs) == 0 {
				t.Errorf("%q: validate accepts %q", msg, c.arg)
			}
		case "semantic":
			i := slices.IndexFunc(moduleRuleCases, func(tc struct {
				name  string
				files map[string]string
				want  []string
			}) bool {
				return tc.name == c.arg
			})
			if i < 0 || len(moduleRuleCases[i].want) == 0 {
				t.Errorf("%q: no moduleRuleCases entry %q with problems", msg, c.arg)
				continue
			}
			for _, w := range moduleRuleCases[i].want {
				if !regexp.MustCompile(regexp.QuoteMeta(": "+msg) + "$").MatchString(w) {
					t.Errorf("%q: case %q expects %q", msg, c.arg, w)
				}
			}
		}
	}
	for msg := range covered {
		if !seen[msg] {
			t.Errorf("listed %q is no longer a module validation", msg)
		}
	}
}
