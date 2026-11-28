package export

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// Organization export: endpoint -> file and key.
//
//	GET /orgs/{org}                                org.yaml settings (table below); imports settings = id
//	GET /orgs/{org}/members?role=admin|member      members.yaml
//	GET /orgs/{org}/teams                          teams.yaml name, description, privacy, parent (slug),
//	                                               notification_setting; imports teams = id
//	GraphQL organization.team.members(membership: IMMEDIATE)   teams.yaml members (direct only,
//	                                               as the provider's github_team_members Read)
//	GET /orgs/{org}/actions/runner-groups          runner-groups.yaml (Default skipped); imports runner_groups = id
//	GET /orgs/{org}/actions/permissions            org.yaml actions.enabled_repositories, allowed_actions
//	GET /orgs/{org}/actions/permissions/selected-actions  org.yaml actions.selected (allowed_actions: selected)
//	GET /orgs/{org}/rulesets, /hooks, /actions/variables, /actions/secrets, /properties/schema
//	                                               counts only, reported as unsupported
//
// org.yaml settings: github_organization_settings argument <- GET /orgs/{org}
// field. The provider's Read (resource_github_organization_settings.go,
// v6.13.0) sets each from the same field with go-github's GetX, so a null
// string reads back as "". Every name is identical on both sides:
var orgSettingFields = []struct {
	key    string // provider argument = org.schema.json $defs.settings key
	isText bool   // string attribute: null -> ""
}{
	{"advanced_security_enabled_for_new_repositories", false},
	{"blog", true},
	{"company", true},
	{"default_repository_permission", false},
	{"dependabot_alerts_enabled_for_new_repositories", false},
	{"dependabot_security_updates_enabled_for_new_repositories", false},
	{"dependency_graph_enabled_for_new_repositories", false},
	{"description", true},
	{"email", true},
	{"has_organization_projects", false},
	{"has_repository_projects", false},
	{"location", true},
	{"members_can_create_internal_repositories", false},
	{"members_can_create_pages", false},
	{"members_can_create_private_pages", false},
	{"members_can_create_private_repositories", false},
	{"members_can_create_public_pages", false},
	{"members_can_create_public_repositories", false},
	{"members_can_create_repositories", false},
	{"members_can_fork_private_repositories", false},
	{"name", true},
	{"secret_scanning_enabled_for_new_repositories", false},
	{"secret_scanning_push_protection_enabled_for_new_repositories", false},
	{"twitter_username", true},
	{"web_commit_signoff_required", false},
}

type ghRunnerGroup struct {
	ID                       int64    `json:"id"`
	Name                     string   `json:"name"`
	Visibility               string   `json:"visibility"`
	Default                  bool     `json:"default"`
	Inherited                bool     `json:"inherited"`
	AllowsPublicRepositories bool     `json:"allows_public_repositories"`
	RestrictedToWorkflows    bool     `json:"restricted_to_workflows"`
	SelectedWorkflows        []string `json:"selected_workflows"`
}

type orgExport struct {
	f       fetcher
	org     string
	base    string
	imports map[string]any
	uns     []string
}

func (e *orgExport) report(format string, args ...any) {
	e.uns = append(e.uns, fmt.Sprintf(format, args...))
}

// Org exports an organization as org/{org,members,teams,runner-groups}.yaml
// (keys are those paths), imports/org.json and the unsupported list. Every
// login in protectedAdmins must be an org admin; it is written with
// GitHub's casing. It only reads (REST GET, read-only GraphQL).
func Org(c *ghapi.Client, org string, protectedAdmins []string) (files map[string][]byte, importsJSON []byte, unsupported []string, err error) {
	e := &orgExport{f: fetcher{c: c, ctx: context.Background()}, org: org, base: "/orgs/" + seg(org), imports: map[string]any{}}
	files, err = e.build(protectedAdmins)
	if err != nil {
		return nil, nil, nil, err
	}
	return files, renderJSON(e.imports), e.uns, nil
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
	id, ok := o["id"].(json.Number)
	if !ok {
		return nil, fmt.Errorf("export: GET /orgs/%s returned no id", e.org)
	}
	e.imports["settings"] = id.String()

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
	e.imports["actions_permissions"] = e.org

	return map[string][]byte{
		"org/org.yaml":           render("org", obj{{"protected_admins", pa}, {"settings", settings}, {"actions", actions}}),
		"org/members.yaml":       render("members", sortedObj(members, caseless)),
		"org/teams.yaml":         render("teams", teams),
		"org/runner-groups.yaml": render("runner-groups", groups),
	}, nil
}

type login struct {
	Login string `json:"login"`
}

func (e *orgExport) members() (map[string]string, error) {
	out := map[string]string{}
	ids := map[string]any{}
	for _, role := range []string{"admin", "member"} {
		ls, err := list[login](e.f, e.base+"/members?role="+role)
		if err != nil {
			return nil, err
		}
		for _, l := range ls {
			out[l.Login] = role
			ids[l.Login] = e.org + ":" + l.Login
		}
	}
	if len(ids) > 0 {
		e.imports["memberships"] = ids
	}
	return out, nil
}

func (e *orgExport) actions() (obj, error) {
	var p struct {
		EnabledRepositories string `json:"enabled_repositories"`
		AllowedActions      string `json:"allowed_actions"`
	}
	if err := e.f.get(e.base+"/actions/permissions", &p); err != nil {
		return nil, err
	}
	a := obj{}
	if p.EnabledRepositories == "selected" {
		e.report("org actions: enabled_repositories selected is not supported (no repository list in the contract); key omitted")
	} else {
		a.set("enabled_repositories", p.EnabledRepositories)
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
	type team struct {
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
	ts, err := list[team](e.f, e.base+"/teams")
	if err != nil {
		return nil, err
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].Slug < ts[j].Slug })
	out := obj{}
	ids, memberIDs := map[string]any{}, map[string]any{}
	for _, t := range ts {
		members, err := e.teamMembers(t.Slug)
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
		ids[t.Slug] = strconv.FormatInt(t.ID, 10)
		if len(members) > 0 {
			memberIDs[t.Slug] = t.Slug
		}
	}
	if len(ids) > 0 {
		e.imports["teams"] = ids
	}
	if len(memberIDs) > 0 {
		e.imports["team_members"] = memberIDs
	}
	return out, nil
}

func (e *orgExport) runnerGroups() (obj, error) {
	gs, err := wrapped[ghRunnerGroup](e.f, e.base+"/actions/runner-groups", "runner_groups")
	if err != nil {
		return nil, err
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].Name < gs[j].Name })
	out := obj{}
	ids := map[string]any{}
	for _, g := range gs {
		if g.SelectedWorkflows == nil {
			g.SelectedWorkflows = []string{}
		}
		if g.Default {
			// GitHub's defaults for the built-in group.
			if g.Visibility != "all" || g.AllowsPublicRepositories || g.RestrictedToWorkflows || len(g.SelectedWorkflows) > 0 {
				e.report("runner group Default: not managed (its settings differ from GitHub's defaults)")
			}
			continue
		}
		if g.Inherited {
			e.report("runner group %s: inherited from the enterprise; not managed", g.Name)
			continue
		}
		out.set(g.Name, obj{
			{"visibility", g.Visibility},
			{"allows_public_repositories", g.AllowsPublicRepositories},
			{"restricted_to_workflows", g.RestrictedToWorkflows},
			{"selected_workflows", g.SelectedWorkflows},
		})
		ids[g.Name] = strconv.FormatInt(g.ID, 10)
	}
	if len(ids) > 0 {
		e.imports["runner_groups"] = ids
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

// teamMembers lists a team's direct members. The REST members endpoint
// also returns members of child teams; the provider reads IMMEDIATE members
// over GraphQL (resource_github_team_members.go getTeamMembers), so this
// does too. Role MAINTAINER/MEMBER -> maintainer/member.
func (e *orgExport) teamMembers(slug string) (map[string]string, error) {
	out := map[string]string{}
	vars := map[string]any{"org": e.org, "slug": slug, "cursor": nil}
	for {
		var data struct {
			Organization *struct {
				Team *struct {
					Members struct {
						PageInfo pageInfo `json:"pageInfo"`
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
		if err := e.f.c.GraphQL(e.f.ctx, teamMembersQuery, vars, &data); err != nil {
			return nil, err
		}
		if data.Organization == nil || data.Organization.Team == nil {
			return nil, fmt.Errorf("export: GraphQL found no team %s in %s", slug, e.org)
		}
		m := data.Organization.Team.Members
		for _, ed := range m.Edges {
			switch ed.Role {
			case "MAINTAINER":
				out[ed.Node.Login] = "maintainer"
			case "MEMBER":
				out[ed.Node.Login] = "member"
			default:
				return nil, fmt.Errorf("export: team %s: unknown member role %q for %s", slug, ed.Role, ed.Node.Login)
			}
		}
		if !m.PageInfo.HasNextPage {
			return out, nil
		}
		vars["cursor"] = m.PageInfo.EndCursor
	}
}
