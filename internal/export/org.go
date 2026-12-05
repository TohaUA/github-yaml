package export

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
	"github.com/TohaUA/github-yaml/internal/repofile"
)

// Organization export: endpoint -> file and key.
//
//	GET /orgs/{org}                                org.yaml settings (table below)
//	GET /orgs/{org}/members?role=admin|member      members.yaml
//	GET /orgs/{org}/teams                          teams.yaml name, description, privacy, parent (slug),
//	                                               notification_setting
//	GraphQL organization.team.members(membership: IMMEDIATE)   teams.yaml members (direct only,
//	                                               as the provider's github_team_members Read)
//	GET /orgs/{org}/actions/runner-groups          runner-groups.yaml (Default and inherited skipped)
//	GET /orgs/{org}/actions/permissions            org.yaml actions.enabled_repositories, allowed_actions
//	GET /orgs/{org}/actions/permissions/selected-actions  org.yaml actions.selected (allowed_actions: selected)
//	GET /orgs/{org}/properties/schema              opted in (Properties): custom-properties.yaml
//	                                               (organization-level definitions; enterprise-
//	                                               level ones counted); otherwise a count only
//	GET /orgs/{org}/rulesets, /rulesets/{id}       opted in (Rulesets): rulesets.yaml (branch and
//	                                               tag rulesets of the org; push and enterprise-
//	                                               level ones counted); otherwise a count only
//	GET /orgs/{org}/hooks, /actions/variables, /actions/secrets
//	                                               counts only, reported as unsupported
//
// Members, teams, team members, runner groups and custom properties come
// from internal/imports' endpoint walk, the one `plan` resolves the org's
// import map from.
//
// org.yaml settings: github_organization_settings argument <- GET /orgs/{org}
// field. The provider's Read (resource_github_organization_settings.go,
// v6.13.0) sets each from the same field with go-github's GetX, so a null
// string reads back as "" and a field GitHub does not return (one the token
// may not see) as false or "". A key export leaves out is null, which the
// provider plans as its Default: harmless where that Default is the same
// zero value (no change is planned), but where it is not (defaulted), the
// apply would send the Default over a value nobody read. Export therefore
// fails for a defaulted field GitHub does not return, and reports the
// others. Every name is identical on both sides:
var orgSettingFields = []struct {
	key       string // provider argument = org.schema.json $defs.settings key
	isText    bool   // string attribute: null -> ""
	defaulted bool   // provider Default is true or "read", not the zero value
}{
	{"advanced_security_enabled_for_new_repositories", false, false},
	{"blog", true, false},
	{"company", true, false},
	{"default_repository_permission", false, true},
	{"dependabot_alerts_enabled_for_new_repositories", false, false},
	{"dependabot_security_updates_enabled_for_new_repositories", false, false},
	{"dependency_graph_enabled_for_new_repositories", false, false},
	{"description", true, false},
	{"email", true, false},
	{"has_organization_projects", false, true},
	{"has_repository_projects", false, true},
	{"location", true, false},
	{"members_can_create_internal_repositories", false, false},
	{"members_can_create_pages", false, true},
	{"members_can_create_private_pages", false, true},
	{"members_can_create_private_repositories", false, true},
	{"members_can_create_public_pages", false, true},
	{"members_can_create_public_repositories", false, true},
	{"members_can_create_repositories", false, true},
	{"members_can_fork_private_repositories", false, false},
	{"name", true, false},
	{"secret_scanning_enabled_for_new_repositories", false, false},
	{"secret_scanning_push_protection_enabled_for_new_repositories", false, false},
	{"twitter_username", true, false},
	{"web_commit_signoff_required", false, false},
}

type orgExport struct {
	f     fetcher
	org   string
	base  string
	props Properties
	rules Properties
	uns   []string
	// defs is the organization-level custom property definitions
	// org/custom-properties.yaml is written with, by name; nil when that file
	// is not written (not opted in, unreadable, or an adoption without a
	// definition). A ruleset whose property condition the written file
	// cannot back is left out (imports.OrgRulesets).
	defs map[string]imports.CustomPropertyDef
}

// Properties is how an org export treats custom property definitions.
// Custom properties are opt-in (README "Export, init and upgrade"): a
// config repo is opted in while org/custom-properties.yaml exists, and the
// caller (cmd/github-yaml) decides from that.
type Properties int

const (
	// PropertiesOff: not opted in. The definitions are only counted, in the
	// unsupported line `org custom properties: N (not managed)`, as before
	// custom properties were managed; no file is written, and no definition
	// fails the export.
	PropertiesOff Properties = iota
	// PropertiesAdopt: the first export of an org (no org/org.yaml yet).
	// org/custom-properties.yaml is written when the organization has an
	// organization-level definition, which opts the config repo in.
	PropertiesAdopt
	// PropertiesOn: opted in. org/custom-properties.yaml is always written
	// ({} without a definition), so export --check compares it.
	PropertiesOn
)

func (e *orgExport) report(format string, args ...any) {
	e.uns = append(e.uns, fmt.Sprintf(format, args...))
}

// Org exports an organization as org/{org,members,teams,runner-groups}.yaml,
// plus org/custom-properties.yaml as props says and org/rulesets.yaml as
// rulesets says (the same three modes, for org/rulesets.yaml: org rulesets
// are opt-in too; keys are those paths), and the unsupported list. Every
// login in protectedAdmins must be an org admin; it is written with
// GitHub's casing. It only reads (REST GET, read-only GraphQL).
func Org(c *ghapi.Client, org string, protectedAdmins []string, props, rulesets Properties) (files map[string][]byte, unsupported []string, err error) {
	e := &orgExport{f: fetcher{c: c, ctx: context.Background()}, org: org, base: "/orgs/" + seg(org), props: props, rules: rulesets}
	files, err = e.build(protectedAdmins)
	if err != nil {
		return nil, nil, err
	}
	return files, e.uns, nil
}

func (e *orgExport) build(protectedAdmins []string) (map[string][]byte, error) {
	var o map[string]any
	if err := e.f.get(e.base, &o); err != nil {
		if status(err, http.StatusNotFound) {
			return nil, fmt.Errorf("export: organization %s not found", e.org)
		}
		return nil, err
	}
	if login, _ := o["login"].(string); login != "" {
		e.org = login
	}
	if _, ok := o["id"].(json.Number); !ok {
		return nil, fmt.Errorf("export: GET /orgs/%s returned no id", e.org)
	}

	settings := obj{}
	for _, s := range orgSettingFields {
		v, present := o[s.key]
		switch {
		case s.isText && present && v == nil:
			settings.set(s.key, "")
		case s.isText:
			if str, ok := v.(string); ok {
				settings.set(s.key, str)
				continue
			}
			e.report("org setting %s: not returned for this token", s.key)
		default:
			switch x := v.(type) {
			case bool, string:
				settings.set(s.key, x)
			default:
				if s.defaulted {
					return nil, fmt.Errorf("export: GET /orgs/%s returned no %s (the token may not see it); a missing key would apply the provider default over the live value, so nothing is written (export with an org owner's token)", e.org, s.key)
				}
				e.report("org setting %s: not returned for this token", s.key)
			}
		}
	}

	members, err := e.members()
	if err != nil {
		return nil, err
	}
	pa := []string{}
	for _, want := range protectedAdmins {
		found := ""
		for login, role := range members {
			if strings.EqualFold(login, want) && role == "admin" {
				found = login
			}
		}
		if found == "" {
			return nil, fmt.Errorf("export: protected admin %q is not an admin of %s", want, e.org)
		}
		pa = append(pa, found)
	}

	actions, err := e.actions()
	if err != nil {
		return nil, err
	}
	teams, err := e.teams()
	if err != nil {
		return nil, err
	}
	groups, err := e.runnerGroups()
	if err != nil {
		return nil, err
	}
	var props obj
	readable := false
	if e.props != PropertiesOff {
		if props, readable, err = e.customProperties(); err != nil {
			return nil, err
		}
	}
	writeProps := readable && (len(props) > 0 || e.props == PropertiesOn)
	if !writeProps {
		e.defs = nil
	}
	var rulesets obj
	rulesetsReadable := false
	if e.rules != PropertiesOff {
		if rulesets, rulesetsReadable, err = e.rulesets(); err != nil {
			return nil, err
		}
	}
	if err := e.unmodeled(); err != nil {
		return nil, err
	}

	files := map[string][]byte{
		"org/org.yaml":           render("org", obj{{"protected_admins", pa}, {"settings", settings}, {"actions", actions}}),
		"org/members.yaml":       render("members", sortedObj(members, caseless)),
		"org/teams.yaml":         render("teams", teams),
		"org/runner-groups.yaml": render("runner-groups", groups),
	}
	// The file is authoritative once it exists: adoption writes it only for
	// an org with a definition, so an org without one stays unchecked until
	// the owner opts in; opted in, it is always written. Definitions the
	// token cannot read write nothing (reported), which leaves the
	// committed file as it is.
	if writeProps {
		files["org/custom-properties.yaml"] = render("custom-properties", props)
	}
	// Likewise org/rulesets.yaml (e.rulesets leaves rulesetsReadable false
	// for an adoption without a branch or tag ruleset).
	if rulesetsReadable {
		files["org/rulesets.yaml"] = render("org-rulesets", rulesets)
	}
	return files, nil
}

// rulesets (opted in, or adopting) writes each branch or tag ruleset of the
// organization as the org module sends it
// (terraform/modules/organization/rulesets.tf), so adoption plans imports
// only: every key at the module's default is written too, as for a
// repository ruleset, and bypass actors as GitHub lists them. Rules and
// rule parameters the contract has no key for stay as GitHub has them (the
// module's ignore_changes) and are reported; a ruleset the contract cannot
// hold at all (imports.OrgRulesets Skip) is reported and left out, and
// stays live and unmanaged. Push and enterprise-level rulesets are counted.
// Adopting, ok is false when the org has no branch or tag ruleset to
// write: the old count line is reported instead, and the config repo stays
// not opted in. A token that cannot read the rulesets (403/404) is
// reported and ok is false, which leaves the committed file as it is.
func (e *orgExport) rulesets() (out obj, ok bool, err error) {
	rs, other, err := imports.OrgRulesets(e.f.ctx, e.f.c, e.org, e.defs)
	switch {
	case err != nil && optional(err):
		e.report("%s", unreadable("org rulesets", err))
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	out = obj{}
	var skipped []string
	for _, r := range rs {
		if r.Skip {
			skipped = append(skipped, r.Unsupported)
			continue
		}
		out.set(r.Name, e.orgRuleset(r))
	}
	if len(out) == 0 && e.rules == PropertiesAdopt {
		if n := len(rs) + len(other["push"]) + len(other["repository"]) + len(other["enterprise"]); n > 0 {
			e.report("org rulesets: %d (not managed)", n)
		}
		return nil, false, nil
	}
	for _, k := range []string{"push", "repository"} {
		if len(other[k]) > 0 {
			e.report("org rulesets (%s): %d (not managed)", k, len(other[k]))
		}
	}
	if len(other["enterprise"]) > 0 {
		e.report("org rulesets (enterprise): %d (not managed)", len(other["enterprise"]))
	}
	for _, s := range skipped {
		e.report("%s", s)
	}
	return out, true, nil
}

// orgRuleset maps one org ruleset: the shared keys of a repository ruleset
// (without update_allows_fetch_and_merge) and repositories, the property
// or name selection.
func (e *orgExport) orgRuleset(r imports.Ruleset) obj {
	o := obj{{"target", r.Target}, {"enforcement", r.Enforcement}}
	include, exclude := rulesetRefs(r)
	o.set("include", include)
	o.set("exclude", exclude)
	o.set("bypass", rulesetBypass(r))
	rules, unmodeled := rulesetRules(r, false)
	for _, u := range unmodeled {
		switch {
		case u.param == "":
			e.report("org ruleset %s: %s (not managed)", r.Name, u.rule)
		case u.count > 0:
			e.report("org ruleset %s: %s %s: %d (not managed)", r.Name, u.rule, u.param, u.count)
		default:
			e.report("org ruleset %s: %s %s (not managed)", r.Name, u.rule, u.param)
		}
	}
	o.set("rules", rules)
	repos := obj{}
	if b, ok := r.Conditions["repository_property"]; ok {
		type cond struct {
			Name   string   `json:"name"`
			Values []string `json:"property_values"`
		}
		var p struct {
			Include []cond `json:"include"`
			Exclude []cond `json:"exclude"`
		}
		_ = json.Unmarshal(b, &p)
		// GitHub's order, conditions and values both: the module sends the
		// lists as written, and GitHub keeps the order sent (verified
		// against the GitHub REST API on 2026-12-05), so adoption plans no
		// reorder.
		sel := func(cs []cond) []obj {
			out := []obj{}
			for _, c := range cs {
				if c.Values == nil {
					c.Values = []string{}
				}
				out = append(out, obj{{"name", c.Name}, {"values", c.Values}})
			}
			return out
		}
		repos.set("properties", obj{{"include", sel(p.Include)}, {"exclude", sel(p.Exclude)}})
	}
	if b, ok := r.Conditions["repository_name"]; ok {
		var n struct {
			Include   []string `json:"include"`
			Exclude   []string `json:"exclude"`
			Protected bool     `json:"protected"`
		}
		_ = json.Unmarshal(b, &n)
		if n.Include == nil {
			n.Include = []string{}
		}
		if n.Exclude == nil {
			n.Exclude = []string{}
		}
		repos.set("names", obj{{"include", n.Include}, {"exclude", n.Exclude}, {"protected", n.Protected}})
	}
	o.set("repositories", repos)
	return o
}

// customProperties (opted in, or adopting) writes each organization-level
// definition as the org module sends it
// (terraform/modules/organization/custom_properties.tf), so adoption plans
// imports only: keys at the module's unset value (no allowed_values,
// required false, no default, description "") are left out, and so is a
// values_editable_by GitHub does not report (the module then sends none and
// keeps GitHub's). A true_false or multi_select definition with a default
// fails the export (repofile.NoDefault): provider v6.13.0 reads such a
// default back as "", so the file would plan an update on every run. Not
// opted in, customProperties is not called, so it never fails. A token
// that cannot read the definitions (403/404) is reported and readable is
// false: no file is written, which leaves the org's definitions unchecked
// rather than planned away.
func (e *orgExport) customProperties() (out obj, readable bool, err error) {
	defs, enterprise, err := imports.OrgCustomProperties(e.f.ctx, e.f.c, e.org)
	switch {
	case err != nil && optional(err):
		e.report("%s", unreadable("org custom properties", err))
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	if enterprise > 0 {
		e.report("org custom properties (enterprise): %d (not managed)", enterprise)
	}
	e.defs = imports.DefsByName(defs)
	out = obj{}
	for _, d := range defs {
		// An empty default ("" or []) is none: the module sends "" for it,
		// which the provider reads back unchanged.
		hasDefault := d.DefaultValue != nil && *d.DefaultValue != "" || len(d.DefaultValues) > 0
		switch {
		case hasDefault && repofile.NoDefault(d.ValueType):
			return nil, false, fmt.Errorf("export: custom property %s: a %s property with a default_value cannot be managed: %s; remove the default on GitHub, or %s",
				d.Name, d.ValueType, repofile.NoDefaultReason(d.ValueType), repofile.NoDefaultInstead(d.ValueType))
		case len(d.DefaultValues) > 0:
			// A list default for a type that takes one value: the YAML
			// holds one string.
			return nil, false, fmt.Errorf("export: custom property %s: GitHub reports a list default for a %s property, which the YAML cannot express", d.Name, d.ValueType)
		}
		o := obj{{"value_type", d.ValueType}}
		if len(d.AllowedValues) > 0 {
			o.set("allowed_values", d.AllowedValues)
		}
		if d.Required {
			o.set("required", true)
		}
		// GitHub keeps a default only on a required definition (it refuses
		// one otherwise: 422 "Default value must be empty", verified against
		// the GitHub REST API on 2026-12-05), which the schema also asks.
		if d.DefaultValue != nil && *d.DefaultValue != "" {
			o.set("default_value", *d.DefaultValue)
		}
		if d.Description != "" {
			o.set("description", d.Description)
		}
		// Written whenever GitHub reports it, so a change on GitHub shows
		// in the plan. GitHub always reports it (org_actors for a definition
		// created without it; verified against the GitHub REST API on
		// 2026-12-05); "" is still left out, harmlessly: the module then
		// sends none, and the provider (Optional+Computed) keeps what GitHub
		// has.
		if d.ValuesEditableBy != "" {
			o.set("values_editable_by", d.ValuesEditableBy)
		}
		if d.Regex != "" {
			e.report("custom property %s: regex is not managed (provider v6.13.0 has no argument for it)", d.Name)
		}
		if d.RequireExplicitValues {
			e.report("custom property %s: require_explicit_values is not managed (provider v6.13.0 has no argument for it)", d.Name)
		}
		out.set(d.Name, o)
	}
	return out, true, nil
}

func (e *orgExport) members() (map[string]string, error) {
	return imports.Members(e.f.ctx, e.f.c, e.org)
}

func (e *orgExport) actions() (obj, error) {
	var p struct {
		EnabledRepositories string `json:"enabled_repositories"`
		AllowedActions      string `json:"allowed_actions"`
	}
	if err := e.f.get(e.base+"/actions/permissions", &p); err != nil {
		return nil, err
	}
	// selected is written: without the key the module's default all would
	// apply over it. Its repository list is not modeled; the module keeps
	// GitHub's (enabled_repositories_config in ignore_changes).
	a := obj{{"enabled_repositories", p.EnabledRepositories}}
	if p.EnabledRepositories == "selected" {
		e.report("org actions: enabled_repositories selected: the repository list is not modeled (kept as GitHub has it)")
	}
	if p.AllowedActions != "" {
		a.set("allowed_actions", p.AllowedActions)
	}
	var sel any
	if p.AllowedActions == "selected" {
		s, err := selectedActions(e.f, e.base+"/actions/permissions/selected-actions")
		if err != nil {
			return nil, err
		}
		sel = s
	}
	a.set("selected", sel)
	return a, nil
}

func (e *orgExport) teams() (obj, error) {
	ts, err := imports.Teams(e.f.ctx, e.f.c, e.org)
	if err != nil {
		return nil, err
	}
	out := obj{}
	for _, t := range ts {
		members, err := imports.TeamMembers(e.f.ctx, e.f.c, e.org, t.Slug)
		if err != nil {
			return nil, err
		}
		o := obj{{"name", t.Name}}
		var desc any
		if t.Description != nil && *t.Description != "" {
			desc = *t.Description
		}
		o.set("description", desc)
		o.set("privacy", t.Privacy)
		var parent any
		if t.Parent != nil {
			parent = t.Parent.Slug
		}
		o.set("parent", parent)
		if t.NotificationSetting != "" {
			o.set("notification_setting", t.NotificationSetting)
		}
		o.set("members", sortedObj(members, caseless))
		out.set(t.Slug, o)
	}
	return out, nil
}

func (e *orgExport) runnerGroups() (obj, error) {
	gs, err := imports.RunnerGroups(e.f.ctx, e.f.c, e.org)
	if err != nil {
		return nil, err
	}
	out := obj{}
	for _, g := range gs {
		if g.Skip {
			if g.Unsupported != "" {
				e.report("%s", g.Unsupported)
			}
			continue
		}
		out.set(g.Name, obj{
			{"visibility", g.Visibility},
			{"allows_public_repositories", g.AllowsPublicRepositories},
			{"restricted_to_workflows", g.RestrictedToWorkflows},
			{"selected_workflows", g.SelectedWorkflows},
		})
	}
	return out, nil
}

func (e *orgExport) unmodeled() error {
	lists := []struct{ path, what string }{
		{"/hooks", "org webhooks"},
	}
	if e.rules == PropertiesOff {
		// Not opted in: counted as before org rulesets were managed (first,
		// as before).
		lists = append([]struct{ path, what string }{{"/rulesets", "org rulesets"}}, lists...)
	}
	if e.props == PropertiesOff {
		// Not opted in: counted as before custom properties were managed.
		lists = append(lists, struct{ path, what string }{"/properties/schema", "org custom properties"})
	}
	for _, l := range lists {
		items, err := list[json.RawMessage](e.f, e.base+l.path)
		switch {
		case err == nil && len(items) > 0:
			e.report("%s: %d (not managed)", l.what, len(items))
		case err != nil && optional(err):
			e.report("%s", unreadable(l.what, err))
		case err != nil:
			return err
		}
	}
	counts := []struct{ path, what, note string }{
		{"/actions/variables", "org actions variables", "not managed"},
		{"/actions/secrets", "org actions secrets", "values are never read; not managed"},
	}
	for _, c := range counts {
		n, err := e.f.count(e.base + c.path)
		switch {
		case err == nil && n > 0:
			e.report("%s: %d (%s)", c.what, n, c.note)
		case err != nil && optional(err):
			e.report("%s", unreadable(c.what, err))
		case err != nil:
			return err
		}
	}
	return nil
}
