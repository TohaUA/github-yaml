package internal

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// moduleResource is one resource "<typ>" "this" of a module. Every optional,
// non-computed argument and every block of its provider schema, at every
// depth, must be set by the module (from YAML or a module constant), sit
// under a path in its lifecycle ignore_changes, or be listed in left with the
// reason it is deliberately left to the provider. A path in ignore_changes
// must not also be set by the module (itself or under it), since the YAML
// value would then never be applied after create, unless createOnly lists it
// with the reason it only matters when the resource is created. Paths are
// dot-separated names, list indexes dropped:
// rules.pull_request.required_reviewers.
type moduleResource struct {
	file       string // under terraform/modules
	typ        string
	left       map[string]string
	createOnly map[string]string
}

var moduleResources = []moduleResource{
	{file: "repository/main.tf", typ: "github_repository", left: map[string]string{
		"gitignore_template":                      "create-time only: Create sends it, Read never sets it (v6.13.0 resource_github_repository.go)",
		"license_template":                        "create-time only: Create sends it, Read never sets it",
		"ignore_vulnerability_alerts_during_read": "a provider Read option, not a GitHub setting",
		"security_and_analysis.advanced_security": "export writes no security_and_analysis when GitHub returns advanced_security " +
			"(internal/export/repo.go security), so an exported config never sets the block over it",
		"security_and_analysis.code_security":                         "Read never sets it (flattenSecurityAndAnalysis)",
		"security_and_analysis.secret_scanning_ai_detection":          "Read never sets it (flattenSecurityAndAnalysis)",
		"security_and_analysis.secret_scanning_non_provider_patterns": "Read never sets it (flattenSecurityAndAnalysis)",
	}, createOnly: map[string]string{
		"template":     "used by Create only; GitHub reports the template back, so a later change must not plan",
		"auto_init":    "used by Create only; Read never sets it",
		"fork":         "used by Create only; a change from a non-empty value replaces the repository (ForceNewIfChange)",
		"source_owner": "used by Create only; a change from a non-empty value replaces the repository (ForceNewIfChange)",
		"source_repo":  "used by Create only; a change from a non-empty value replaces the repository (ForceNewIfChange)",
	}},
	{file: "repository/main.tf", typ: "github_branch_default", left: map[string]string{
		"rename":          "selects rename instead of switch; not a GitHub setting (Default false)",
		"wait_for_rename": "only with rename; not a GitHub setting",
	}},
	{file: "repository/access.tf", typ: "github_repository_collaborators", left: map[string]string{
		"ignore_team": "a provider-side filter, not a GitHub setting; unset, every team is managed (access.teams is authoritative)",
	}},
	{file: "repository/actions.tf", typ: "github_actions_repository_permissions"},
	{file: "repository/actions.tf", typ: "github_workflow_repository_permissions"},
	{file: "repository/keys.tf", typ: "github_repository_deploy_key"},
	{file: "repository/labels.tf", typ: "github_issue_labels"},
	{file: "repository/protection.tf", typ: "github_branch_protection"},
	{file: "repository/rulesets.tf", typ: "github_repository_ruleset"},
	{file: "repository/security.tf", typ: "github_repository_dependabot_security_updates"},
	{file: "repository/vulnerability_alerts.tf", typ: "github_repository_vulnerability_alerts"},
	{file: "repository/custom_properties.tf", typ: "github_repository_custom_property"},
	{file: "repository/pages.tf", typ: "github_repository_pages"},
	{file: "repository/variables_env.tf", typ: "github_actions_variable"},
	{file: "repository/variables_env.tf", typ: "github_repository_environment"},
	{file: "repository/variables_env.tf", typ: "github_repository_environment_deployment_policy", left: map[string]string{
		"tag_pattern": "ExactlyOneOf with branch_pattern; tag policies are never imported (internal/imports Environments skips them) and export reports them",
	}},
	{file: "organization/actions.tf", typ: "github_actions_organization_permissions"},
	{file: "organization/oidc.tf", typ: "github_actions_organization_oidc_subject_claim_customization_template"},
	{file: "organization/members.tf", typ: "github_membership"},
	{file: "organization/runner_groups.tf", typ: "github_actions_runner_group"},
	{file: "organization/custom_properties.tf", typ: "github_organization_custom_properties"},
	{file: "organization/rulesets.tf", typ: "github_organization_ruleset", left: map[string]string{
		"conditions.repository_id": "repository-ID selection is out of scope; export fails on a live ruleset that uses it",
	}},
	{file: "organization/settings.tf", typ: "github_organization_settings"},
	{file: "organization/teams.tf", typ: "github_team", left: map[string]string{
		"create_default_maintainer": "create-time only; import sets false, the unset value (v6.13.0 resource_github_team.go Import)",
		"ldap_dn":                   "GitHub Enterprise Server only; Read sets it only when GitHub returns one",
	}},
	{file: "organization/teams.tf", typ: "github_team_members"},
}

// An argument a module leaves out (optional and not computed) is planned
// back to null or to the provider's Default whenever it differs live, so a
// setting made in the UI that export reports as not modeled is reverted by
// the next apply. A provider bump that adds an argument fails here until it
// is modeled, ignored or listed in left with a reason.
func TestModuleArgumentsSetOrIgnored(t *testing.T) {
	for _, mr := range moduleResources {
		t.Run(mr.typ, func(t *testing.T) {
			sch := resourceSchema(t, mr.typ)
			f := filepath.Join("..", "terraform", "modules", mr.file)
			file, diags := hclparse.NewParser().ParseHCLFile(f)
			if diags.HasErrors() {
				t.Fatalf("%s: %s", f, diags)
			}
			var res *hclsyntax.Block
			for _, b := range file.Body.(*hclsyntax.Body).Blocks {
				if b.Type == "resource" && len(b.Labels) == 2 && b.Labels[0] == mr.typ && b.Labels[1] == "this" {
					res = b
				}
			}
			if res == nil {
				t.Fatalf("%s: no resource %s.this", f, mr.typ)
			}
			set := map[string]bool{}
			var ignored []string
			for _, b := range res.Body.Blocks {
				if b.Type != "lifecycle" {
					continue
				}
				attr, ok := b.Body.Attributes["ignore_changes"]
				if !ok {
					continue
				}
				tuple, ok := attr.Expr.(*hclsyntax.TupleConsExpr)
				if !ok {
					t.Fatalf("%s: ignore_changes is not a list", f)
				}
				for _, e := range tuple.Exprs {
					tr, ok := e.(*hclsyntax.ScopeTraversalExpr)
					if !ok {
						t.Fatalf("%s: ignore_changes entry is not a traversal", f)
					}
					ignored = append(ignored, traversalPath(tr.Traversal))
				}
			}
			collectSet(res.Body, "", set)

			covered := func(p string) bool {
				return slices.ContainsFunc(ignored, func(i string) bool { return p == i || strings.HasPrefix(p, i+".") })
			}
			seen := map[string]bool{}
			var missing []string
			var walk func(b schemaBlock, prefix string)
			walk = func(b schemaBlock, prefix string) {
				for name, a := range b.Attributes {
					p := prefix + name
					seen[p] = true
					// Computed arguments keep the live value when unset;
					// required ones cannot be left out; id is never configured.
					if !a.Optional || a.Computed || name == "id" {
						continue
					}
					if !set[p] && !covered(p) && mr.left[p] == "" {
						missing = append(missing, p)
					}
				}
				for name, bt := range b.BlockTypes {
					p := prefix + name
					seen[p] = true
					switch {
					case covered(p) || mr.left[p] != "":
					case set[p]:
						walk(bt.Block, p+".")
					default:
						missing = append(missing, p)
					}
				}
			}
			walk(sch, "")
			slices.Sort(missing)
			if len(missing) > 0 {
				t.Errorf("%s.this neither sets nor ignores %v; the next apply would revert them on GitHub", mr.typ, missing)
			}
			for p := range mr.left {
				switch {
				case !seen[p]:
					t.Errorf("left lists %s, which is not in the %s schema", p, mr.typ)
				case set[p] || covered(p):
					t.Errorf("left lists %s, which the module sets or ignores", p)
				}
			}
			for _, p := range ignored {
				if !seen[p] {
					t.Errorf("ignore_changes lists %s, which is not in the %s schema", p, mr.typ)
				}
				// An ignored argument or block the module also sets (itself or
				// under it) never applies its YAML value after create.
				if mr.createOnly[p] != "" {
					continue
				}
				for s := range set {
					if s == p || strings.HasPrefix(s, p+".") {
						t.Errorf("ignore_changes lists %s, which the module also sets (%s); its YAML value would never be applied", p, s)
					}
				}
			}
			for p := range mr.createOnly {
				if !set[p] || !slices.Contains(ignored, p) {
					t.Errorf("createOnly lists %s, which the module does not both set and ignore", p)
				}
			}
		})
	}
}

// collectSet records the path of every attribute and block body sets:
// literal blocks, dynamic blocks (by label, recursing into content) and
// attributes. lifecycle and other meta blocks are skipped.
func collectSet(body *hclsyntax.Body, prefix string, set map[string]bool) {
	for name := range body.Attributes {
		set[prefix+name] = true
	}
	for _, b := range body.Blocks {
		switch {
		case b.Type == "lifecycle", b.Type == "provisioner", b.Type == "connection":
		case b.Type == "dynamic" && len(b.Labels) == 1:
			p := prefix + b.Labels[0]
			set[p] = true
			for _, c := range b.Body.Blocks {
				if c.Type == "content" {
					collectSet(c.Body, p+".", set)
				}
			}
		default:
			set[prefix+b.Type] = true
			collectSet(b.Body, prefix+b.Type+".", set)
		}
	}
}

// traversalPath is an ignore_changes traversal as a dot path, indexes
// dropped: rules[0].merge_queue -> rules.merge_queue.
func traversalPath(tr hcl.Traversal) string {
	var parts []string
	for _, s := range tr {
		switch s := s.(type) {
		case hcl.TraverseRoot:
			parts = append(parts, s.Name)
		case hcl.TraverseAttr:
			parts = append(parts, s.Name)
		}
	}
	return strings.Join(parts, ".")
}
