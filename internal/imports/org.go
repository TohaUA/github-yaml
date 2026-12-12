package imports

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// Org resolves the import map of an organization: settings (the org ID),
// memberships (<org>:<login>), teams (team ID), team_members (the slug of
// each team with immediate members), runner_groups (group ID; the Default
// and inherited groups are left out) and actions_permissions (the org
// login). IDs use GitHub's spelling of the org login. An error from any
// section names it and gives no map. custom_properties is added by
// OrgCustomPropertyImports, and rulesets by OrgRulesetImports, for a config
// repo that has opted in.
func Org(ctx context.Context, c *ghapi.Client, org string) (Map, error) {
	var o map[string]any
	if err := GetJSON(ctx, c, "/orgs/"+seg(org), &o); err != nil {
		if IsStatus(err, http.StatusNotFound) {
			return nil, fmt.Errorf("imports: organization %s not found", org)
		}
		return nil, fmt.Errorf("imports: settings: %w", err)
	}
	if login, _ := o["login"].(string); login != "" {
		org = login
	}
	id, ok := o["id"].(json.Number)
	if !ok {
		return nil, fmt.Errorf("imports: settings: GET /orgs/%s returned no id", org)
	}
	ids := Map{"settings": id.String(), "actions_permissions": org}
	keyed := func(section string, m map[string]any) {
		if len(m) > 0 {
			ids[section] = m
		}
	}

	members, err := Members(ctx, c, org)
	if err != nil {
		return nil, fmt.Errorf("imports: memberships: %w", err)
	}
	m := map[string]any{}
	for login := range members {
		m[login] = org + ":" + login
	}
	keyed("memberships", m)

	teams, err := Teams(ctx, c, org)
	if err != nil {
		return nil, fmt.Errorf("imports: teams: %w", err)
	}
	m, tm := map[string]any{}, map[string]any{}
	for _, t := range teams {
		m[t.Slug] = strconv.FormatInt(t.ID, 10)
		mem, err := TeamMembers(ctx, c, org, t.Slug)
		if err != nil {
			return nil, fmt.Errorf("imports: team_members: %w", err)
		}
		if len(mem) > 0 {
			tm[t.Slug] = t.Slug
		}
	}
	keyed("teams", m)
	keyed("team_members", tm)

	groups, err := RunnerGroups(ctx, c, org)
	if err != nil {
		return nil, fmt.Errorf("imports: runner_groups: %w", err)
	}
	m = map[string]any{}
	for _, g := range groups {
		if !g.Skip {
			m[g.Name] = strconv.FormatInt(g.ID, 10)
		}
	}
	keyed("runner_groups", m)
	return ids, nil
}

// OrgCustomPropertyImports adds the custom_properties section to an org
// import map from Org: each organization-level definition by name (import
// ID: the name); enterprise-level ones are left out. Custom properties are
// opt-in: the runner calls it only while org/custom-properties.yaml exists,
// so an org that has not opted in is never asked for its definitions (GET
// /orgs/{org}/properties/schema needs the organization "Custom properties"
// read permission). It returns the organization-level definitions by name
// (never nil): the runner compares each value_type with the YAML (a type
// change is planned as a replace), and OrgRulesetImports checks property
// conditions against them. An error names the section and leaves ids
// unchanged.
func OrgCustomPropertyImports(ctx context.Context, c *ghapi.Client, org string, ids Map) (defs map[string]CustomPropertyDef, err error) {
	list, _, err := OrgCustomProperties(ctx, c, org)
	if err != nil {
		return nil, fmt.Errorf("imports: custom_properties: %w", err)
	}
	m := map[string]any{}
	for _, d := range list {
		m[d.Name] = d.Name
	}
	if len(m) > 0 {
		ids["custom_properties"] = m
	}
	return DefsByName(list), nil
}

// DefsByName maps definitions by name; never nil, so it marks "opted in"
// for OrgRulesets even without a definition.
func DefsByName(defs []CustomPropertyDef) map[string]CustomPropertyDef {
	m := make(map[string]CustomPropertyDef, len(defs))
	for _, d := range defs {
		m[d.Name] = d
	}
	return m
}

// OrgRulesetImports adds the rulesets section to an org import map from
// Org: each branch or tag ruleset of the organization by name (import ID:
// the ruleset ID). Rulesets OrgRulesets skips or only counts are left out,
// and returned in unmanaged (live name -> why github-yaml does not manage
// it), so the runner can refuse a YAML name that would collide with one.
// defs is as for OrgRulesets. Org rulesets are opt-in: the runner calls it
// only while org/rulesets.yaml
// exists, so an org that has not opted in is never asked for them (GitHub's
// permission data lists organization Administration write even for the GET
// endpoints; see OrgRulesets). An error names the section and leaves ids
// unchanged.
func OrgRulesetImports(ctx context.Context, c *ghapi.Client, org string, defs map[string]CustomPropertyDef, ids Map) (unmanaged map[string]string, err error) {
	rs, other, err := OrgRulesets(ctx, c, org, defs)
	if err != nil {
		return nil, fmt.Errorf("imports: rulesets: %w", err)
	}
	m := map[string]any{}
	unmanaged = map[string]string{}
	for _, r := range rs {
		if r.Skip {
			unmanaged[r.Name] = r.SkipReason
			continue
		}
		m[r.Name] = strconv.FormatInt(r.ID, 10)
	}
	for kind, names := range other {
		why := "a " + kind + " ruleset"
		if kind == "enterprise" {
			why = "an enterprise-level ruleset"
		}
		for _, n := range names {
			unmanaged[n] = why
		}
	}
	if len(m) > 0 {
		ids["rulesets"] = m
	}
	return unmanaged, nil
}

// OrgRulesets lists the organization's rulesets (GET /orgs/{org}/rulesets,
// every page) and reads each branch or tag ruleset of the organization in
// full (GET /orgs/{org}/rulesets/{id}), sorted by name. Rulesets with
// another target (push, repository) or another source (source_type other
// than Organization) are only counted in other, by target or as
// "enterprise" (other holds their names by kind), and never read in full; a
// list entry without a target is read in full to learn it. A ruleset the
// contract cannot hold is returned with Skip, its unsupported entry and its
// SkipReason, and is neither exported nor imported (it stays live and
// unmanaged, as a repository ruleset the repo contract cannot hold):
// repository_id conditions, no repository_name or repository_property
// condition, a property condition whose source is not custom (a system
// property), a bypass actor type the org contract does not take (User), a
// required_status_checks rule without checks (provider v6.13.0 requires
// one), any rule provider v6.13.0 cannot keep (orgRulesetLost), and a
// property condition the YAML cannot hold (orgRulesetProperties): defs is
// the organization-level custom property definitions by name, or nil when
// org/custom-properties.yaml does not exist (no property condition can be
// written then).
//
// Whether this list returns enterprise-level rulesets at all is not
// verified live (the REST description, github/rest-api-description@
// b92256ce46b5b43d8b43e016c9a8158167a23b0a, lists source_type Repository,
// Organization or Enterprise for a ruleset). Ruleset names are keyed as
// GitHub returns them; GitHub requires them to be unique ignoring case
// (verified against the GitHub REST API on 2026-12-05: creating
// "GHYAML-PROBE" next to "ghyaml-probe" returned 422 "Name must be
// unique"), and the runner refuses a YAML name that differs from a live one
// only in case. GitHub's permission data
// (github/docs@65078419f0c9041fbb2540a2d561b490af7d558c,
// src/github-apps/data/fpt-2022-11-28) lists organization Administration
// write for GET /orgs/{org}/rulesets and GET /orgs/{org}/rulesets/{id};
// not verified live.
func OrgRulesets(ctx context.Context, c *ghapi.Client, org string, defs map[string]CustomPropertyDef) (rs []Ruleset, other map[string][]string, err error) {
	base := "/orgs/" + seg(org) + "/rulesets"
	all, err := List[Ruleset](ctx, c, base)
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	other = map[string][]string{}
	for _, s := range all {
		if s.SourceType != "" && s.SourceType != "Organization" {
			other["enterprise"] = append(other["enterprise"], s.Name)
			continue
		}
		if s.Target != "" && s.Target != "branch" && s.Target != "tag" {
			other[s.Target] = append(other[s.Target], s.Name)
			continue
		}
		var r Ruleset
		if err := c.Get(ctx, fmt.Sprintf("%s/%d", base, s.ID), &r); err != nil {
			return nil, nil, err
		}
		if r.Target != "branch" && r.Target != "tag" {
			other[r.Target] = append(other[r.Target], r.Name)
			continue
		}
		if rule := orgRulesetLost(r); rule != "" {
			r.Skip = true
			r.SkipReason = rule + ": provider v6.13.0 cannot keep it"
			r.Unsupported = fmt.Sprintf("org ruleset %s: %s (not managed: provider v6.13.0 cannot keep it; the whole ruleset is left unmanaged)", r.Name, rule)
		} else if why := orgRulesetUnmodeled(r); why != "" {
			r.Skip = true
			r.SkipReason = why + " is not modeled"
			r.Unsupported = fmt.Sprintf("org ruleset %s: %s is not modeled; not exported (not managed)", r.Name, why)
		} else if why := orgRulesetProperties(r, defs); why != "" {
			r.Skip = true
			r.SkipReason = why
			r.Unsupported = fmt.Sprintf("org ruleset %s: %s; not exported (not managed)", r.Name, why)
		}
		rs = append(rs, r)
	}
	return rs, other, nil
}

// orgRulesetKept are the rule types provider v6.13.0's
// github_organization_ruleset schema has a rules field for
// (resource_github_organization_ruleset.go; required_workflows and
// required_code_scanning are the workflows and code_scanning types).
// GitHub's REST description (github/rest-api-description@
// b92256ce46b5b43d8b43e016c9a8158167a23b0a, components/schemas/
// repository-rule, which GET /orgs/{org}/rulesets/{id} returns) also lists
// merge_queue, required_deployments, code_quality, code_coverage and
// license_compliance_scanning, which the schema has no field for:
// flattenRules (util_rules.go) with org=true leaves them out of state, or
// go-github v88 drops the type on read, and an in-place update PUTs the
// rules from state, deleting such a rule on GitHub. A type GitHub adds later
// is unknown here and treated the same.
var orgRulesetKept = map[string]bool{
	"creation": true, "update": true, "deletion": true, "required_linear_history": true,
	"required_signatures": true, "pull_request": true, "required_status_checks": true,
	"non_fast_forward": true, "commit_message_pattern": true, "commit_author_email_pattern": true,
	"committer_email_pattern": true, "branch_name_pattern": true, "tag_name_pattern": true,
	"file_path_restriction": true, "max_file_path_length": true, "file_extension_restriction": true,
	"max_file_size": true, "workflows": true, "code_scanning": true, "copilot_code_review": true,
}

// orgRulesetLost names the first rule of r that provider v6.13.0 cannot keep
// in state (orgRulesetKept), or update_allows_fetch_and_merge for an update
// rule that sets it (flattenRules with org=true drops the parameter, so an
// update would send it false), or "".
func orgRulesetLost(r Ruleset) string {
	for _, rule := range r.Rules {
		if !orgRulesetKept[rule.Type] {
			return rule.Type
		}
		if rule.Type == "update" {
			var fetch bool
			_ = json.Unmarshal(rule.Parameters["update_allows_fetch_and_merge"], &fetch)
			if fetch {
				return "update_allows_fetch_and_merge"
			}
		}
	}
	return ""
}

// orgBypassTypes are the bypass actor types schema/org-rulesets.schema.json
// takes: provider v6.13.0's github_organization_ruleset validation list
// (it has no User, which GitHub's REST description lists).
var orgBypassTypes = map[string]bool{
	"RepositoryRole": true, "Team": true, "Integration": true,
	"OrganizationAdmin": true, "DeployKey": true, "EnterpriseOwner": true,
}

// orgRulesetUnmodeled says why the org contract cannot hold r, or "".
func orgRulesetUnmodeled(r Ruleset) string {
	if _, ok := r.Conditions["repository_id"]; ok {
		return "repository_id condition"
	}
	_, byProp := r.Conditions["repository_property"]
	_, byName := r.Conditions["repository_name"]
	if !byProp && !byName {
		return "a ruleset without a repository_name or repository_property condition"
	}
	for _, a := range r.BypassActors {
		if !orgBypassTypes[a.ActorType] {
			return "bypass actor type " + a.ActorType
		}
	}
	var prop struct {
		Include []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"include"`
		Exclude []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"exclude"`
	}
	if b, ok := r.Conditions["repository_property"]; ok {
		_ = json.Unmarshal(b, &prop)
	}
	for _, p := range append(prop.Include, prop.Exclude...) {
		if p.Source != "" && p.Source != "custom" {
			return p.Source + " property " + p.Name
		}
	}
	if emptyRequiredChecks(r) {
		return "required_status_checks without checks"
	}
	return ""
}

// orgRulesetProperties says why the YAML cannot hold r's property condition,
// or "": validate (orgRulesetProblems) takes only a property that
// org/custom-properties.yaml defines (it holds the organization-level
// definitions, defs; nil when the file does not exist), spelled as defined,
// with the allowed values of a select property and true or false for a
// true_false one. Run after orgRulesetUnmodeled (sources other than custom
// are reported there).
func orgRulesetProperties(r Ruleset, defs map[string]CustomPropertyDef) string {
	b, ok := r.Conditions["repository_property"]
	if !ok {
		return ""
	}
	if defs == nil {
		return "property condition without org/custom-properties.yaml"
	}
	type cond struct {
		Name   string   `json:"name"`
		Values []string `json:"property_values"`
	}
	var p struct {
		Include []cond `json:"include"`
		Exclude []cond `json:"exclude"`
	}
	_ = json.Unmarshal(b, &p)
	for _, c := range append(p.Include, p.Exclude...) {
		d, ok := defs[c.Name]
		if !ok {
			return "property condition on " + c.Name + ", which has no organization-level definition"
		}
		allowed := d.AllowedValues
		switch d.ValueType {
		case "true_false":
			allowed = []string{"true", "false"}
		case "single_select", "multi_select":
		default:
			continue
		}
		for _, v := range c.Values {
			if !slices.Contains(allowed, v) {
				return fmt.Sprintf("property condition on %s: %s is not one of %s", c.Name, v, strings.Join(allowed, ", "))
			}
		}
	}
	return ""
}

// Members maps every org member's login to its role (admin or member).
func Members(ctx context.Context, c *ghapi.Client, org string) (map[string]string, error) {
	type login struct {
		Login string `json:"login"`
	}
	out := map[string]string{}
	for _, role := range []string{"admin", "member"} {
		ls, err := List[login](ctx, c, "/orgs/"+seg(org)+"/members?role="+role)
		if err != nil {
			return nil, err
		}
		for _, l := range ls {
			out[l.Login] = role
		}
	}
	return out, nil
}

// Team is one org team as GET /orgs/{org}/teams lists it.
type Team struct {
	ID                  int64   `json:"id"`
	Slug                string  `json:"slug"`
	Name                string  `json:"name"`
	Description         *string `json:"description"`
	Privacy             string  `json:"privacy"`
	NotificationSetting string  `json:"notification_setting"`
	Parent              *struct {
		Slug string `json:"slug"`
	} `json:"parent"`
}

// Teams lists the org's teams by slug.
func Teams(ctx context.Context, c *ghapi.Client, org string) ([]Team, error) {
	ts, err := List[Team](ctx, c, "/orgs/"+seg(org)+"/teams")
	if err != nil {
		return nil, err
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].Slug < ts[j].Slug })
	return ts, nil
}

const teamMembersQuery = `query TeamMembers($org: String!, $slug: String!, $cursor: String) {
  organization(login: $org) {
    team(slug: $slug) {
      members(membership: IMMEDIATE, first: 100, after: $cursor) {
        pageInfo { hasNextPage endCursor }
        edges { role node { login } }
      }
    }
  }
}`

// TeamMembers maps a team's direct members to maintainer or member. The
// REST members endpoint also returns members of child teams; the provider
// reads IMMEDIATE members over GraphQL (resource_github_team_members.go
// getTeamMembers), so this does too.
func TeamMembers(ctx context.Context, c *ghapi.Client, org, slug string) (map[string]string, error) {
	out := map[string]string{}
	vars := map[string]any{"org": org, "slug": slug, "cursor": nil}
	for {
		var data struct {
			Organization *struct {
				Team *struct {
					Members struct {
						PageInfo PageInfo `json:"pageInfo"`
						Edges    []struct {
							Role string `json:"role"`
							Node struct {
								Login string `json:"login"`
							} `json:"node"`
						} `json:"edges"`
					} `json:"members"`
				} `json:"team"`
			} `json:"organization"`
		}
		if err := c.GraphQL(ctx, teamMembersQuery, vars, &data); err != nil {
			return nil, err
		}
		if data.Organization == nil || data.Organization.Team == nil {
			return nil, fmt.Errorf("GraphQL found no team %s in %s", slug, org)
		}
		m := data.Organization.Team.Members
		for _, ed := range m.Edges {
			switch ed.Role {
			case "MAINTAINER":
				out[ed.Node.Login] = "maintainer"
			case "MEMBER":
				out[ed.Node.Login] = "member"
			default:
				return nil, fmt.Errorf("team %s: unknown member role %q for %s", slug, ed.Role, ed.Node.Login)
			}
		}
		if !m.PageInfo.HasNextPage {
			return out, nil
		}
		vars["cursor"] = m.PageInfo.EndCursor
	}
}

// RunnerGroup is one org runner group. Skip marks the built-in Default
// group and groups inherited from the enterprise, which are not managed;
// Unsupported is then their unsupported entry, if any.
type RunnerGroup struct {
	ID                       int64    `json:"id"`
	Name                     string   `json:"name"`
	Visibility               string   `json:"visibility"`
	Default                  bool     `json:"default"`
	Inherited                bool     `json:"inherited"`
	AllowsPublicRepositories bool     `json:"allows_public_repositories"`
	RestrictedToWorkflows    bool     `json:"restricted_to_workflows"`
	SelectedWorkflows        []string `json:"selected_workflows"`

	Skip        bool   `json:"-"`
	Unsupported string `json:"-"`
}

// RunnerGroups lists the org's runner groups by name (selected_workflows
// never nil).
func RunnerGroups(ctx context.Context, c *ghapi.Client, org string) ([]RunnerGroup, error) {
	gs, err := Wrapped[RunnerGroup](ctx, c, "/orgs/"+seg(org)+"/actions/runner-groups", "runner_groups")
	if err != nil {
		return nil, err
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].Name < gs[j].Name })
	for i := range gs {
		g := &gs[i]
		if g.SelectedWorkflows == nil {
			g.SelectedWorkflows = []string{}
		}
		switch {
		case g.Default:
			g.Skip = true
			// GitHub's defaults for the built-in group.
			if g.Visibility != "all" || g.AllowsPublicRepositories || g.RestrictedToWorkflows || len(g.SelectedWorkflows) > 0 {
				g.Unsupported = "runner group Default: not managed (its settings differ from GitHub's defaults)"
			}
		case g.Inherited:
			g.Skip = true
			g.Unsupported = fmt.Sprintf("runner group %s: inherited from the enterprise; not managed", g.Name)
		}
	}
	return gs, nil
}

// CustomPropertyDef is one organization-level custom property definition,
// in org/custom-properties.yaml's terms (Name is the YAML key). Description
// and ValuesEditableBy are "" when GitHub reports none.
type CustomPropertyDef struct {
	Name             string
	ValueType        string
	AllowedValues    []string
	Required         bool
	DefaultValue     *string
	Description      string
	ValuesEditableBy string

	// DefaultValues is set when GitHub reports default_value as a list
	// (a multi_select default). DefaultValue is then nil. Export refuses
	// any multi_select or true_false default (repofile.NoDefault).
	DefaultValues []string
	// Regex and RequireExplicitValues are settings provider v6.13.0 does
	// not model; export reports a definition that has them.
	Regex                 string
	RequireExplicitValues bool
}

// OrgCustomProperties lists the organization's custom property definitions
// (GET /orgs/{org}/properties/schema), sorted by name, and the names of the
// enterprise-level ones it leaves out (sorted). The source_type field
// ("organization" | "enterprise") is from GitHub's REST description
// (github/rest-api-description@77e13304f13e3fa816cbb535784b439097f16446,
// components/schemas/custom-property); it is not a required field there, so
// a definition without it is taken as the organization's. Not verified
// live.
func OrgCustomProperties(ctx context.Context, c *ghapi.Client, org string) (defs []CustomPropertyDef, enterprise []string, err error) {
	var raw []struct {
		Name                  string          `json:"property_name"`
		SourceType            string          `json:"source_type"`
		ValueType             string          `json:"value_type"`
		Required              bool            `json:"required"`
		DefaultValue          json.RawMessage `json:"default_value"`
		Description           *string         `json:"description"`
		AllowedValues         []string        `json:"allowed_values"`
		ValuesEditableBy      *string         `json:"values_editable_by"`
		Regex                 *string         `json:"regex"`
		RequireExplicitValues bool            `json:"require_explicit_values"`
	}
	// A JSON array that GitHub does not paginate (no per_page in the REST
	// description); a plain GET.
	if err := GetJSON(ctx, c, "/orgs/"+seg(org)+"/properties/schema", &raw); err != nil {
		return nil, nil, err
	}
	for _, r := range raw {
		if r.SourceType == "enterprise" {
			enterprise = append(enterprise, r.Name)
			continue
		}
		d := CustomPropertyDef{
			Name:                  r.Name,
			ValueType:             r.ValueType,
			AllowedValues:         r.AllowedValues,
			Required:              r.Required,
			RequireExplicitValues: r.RequireExplicitValues,
		}
		if r.Description != nil {
			d.Description = *r.Description
		}
		if r.ValuesEditableBy != nil {
			d.ValuesEditableBy = *r.ValuesEditableBy
		}
		if r.Regex != nil {
			d.Regex = *r.Regex
		}
		switch v := bytes.TrimSpace(r.DefaultValue); {
		case len(v) == 0 || string(v) == "null":
		case v[0] == '[':
			if err := json.Unmarshal(v, &d.DefaultValues); err != nil {
				return nil, nil, fmt.Errorf("custom property %s: default_value: %w", r.Name, err)
			}
		default:
			var str string
			if err := json.Unmarshal(v, &str); err != nil {
				return nil, nil, fmt.Errorf("custom property %s: default_value: %w", r.Name, err)
			}
			d.DefaultValue = &str
		}
		defs = append(defs, d)
	}
	sort.Slice(defs, func(i, j int) bool { return defs[i].Name < defs[j].Name })
	sort.Strings(enterprise)
	return defs, enterprise, nil
}
