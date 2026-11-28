package imports

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// Org resolves the import map of an organization: settings (the org ID),
// memberships (<org>:<login>), teams (team ID), team_members (the slug of
// each team with immediate members), runner_groups (group ID; the Default
// and inherited groups are left out) and actions_permissions (the org
// login). IDs use GitHub's spelling of the org login. An error from any
// section names it and gives no map.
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
