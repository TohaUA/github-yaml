package export

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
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
//	GET /orgs/{org}/rulesets, /hooks, /actions/variables, /actions/secrets, /properties/schema
//	                                               counts only, reported as unsupported
//
// Members, teams, team members and runner groups come from internal/imports'
// endpoint walk, the one `plan` resolves the org's import map from.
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
	f    fetcher
	org  string
	base string
	uns  []string
}

func (e *orgExport) report(format string, args ...any) {
	e.uns = append(e.uns, fmt.Sprintf(format, args...))
}

// Org exports an organization as org/{org,members,teams,runner-groups}.yaml
// (keys are those paths) and the unsupported list. Every login in
// protectedAdmins must be an org admin; it is written with GitHub's casing.
// It only reads (REST GET, read-only GraphQL).
func Org(c *ghapi.Client, org string, protectedAdmins []string) (files map[string][]byte, unsupported []string, err error) {
	e := &orgExport{f: fetcher{c: c, ctx: context.Background()}, org: org, base: "/orgs/" + seg(org)}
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
	if err := e.unmodeled(); err != nil {
		return nil, err
	}

	return map[string][]byte{
		"org/org.yaml":           render("org", obj{{"protected_admins", pa}, {"settings", settings}, {"actions", actions}}),
		"org/members.yaml":       render("members", sortedObj(members, caseless)),
		"org/teams.yaml":         render("teams", teams),
		"org/runner-groups.yaml": render("runner-groups", groups),
	}, nil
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
		{"/rulesets", "org rulesets"},
		{"/hooks", "org webhooks"},
		{"/properties/schema", "org custom properties"},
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
