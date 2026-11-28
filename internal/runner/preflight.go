package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/repofile"
	"gopkg.in/yaml.v3"
)

// tokenWarnWithin is how close a token expiry must be to warn.
const tokenWarnWithin = 30 * 24 * time.Hour

// Preflight runs the read-only GitHub checks for stacks before any Terraform
// call. Failures are joined into err; warnings never fail.
//
// Org stack: every org member, team (slug) and runner group (except the
// built-in default group) on GitHub must be in YAML, because members are
// authoritative and the others would be orphaned; logins and names compare
// case-insensitively. members.yaml logins beyond the org's free seats
// (plan.filled_seats of plan.seats) warn that they add a paid seat.
//
// Repo stack: a repository whose effective visibility is public must not
// use self-hosted runners: it fails when the effective runner_group is set
// (repofile.Effective) or GitHub reports total_count > 0 for its runners.
//
// Any stack: one info line gives the token's expiry date (or that GitHub
// did not report one); a token expiring within 30 days warns.
func Preflight(c *ghapi.Client, cfg config.Config, stacks []Stack) (warnings []string, err error) {
	ctx := context.Background()
	var errs []error
	for _, s := range stacks {
		var w []string
		var e error
		if s.Kind == "org" {
			w, e = preflightOrg(ctx, c, cfg)
		} else {
			e = preflightRepo(ctx, c, cfg, s.Repo)
		}
		warnings = append(warnings, w...)
		if e != nil {
			errs = append(errs, e)
		}
	}
	if exp, ok := c.TokenExpiry(); ok {
		logf("info: token expires: %s", exp.UTC().Format("2006-01-02"))
		if exp.Sub(now()) < tokenWarnWithin {
			warnings = append(warnings, fmt.Sprintf("the GitHub token expires on %s (within 30 days)", exp.UTC().Format("2006-01-02")))
		}
	} else {
		logf("info: token expiry: not reported")
	}
	return warnings, errors.Join(errs...)
}

func preflightRepo(ctx context.Context, c *ghapi.Client, cfg config.Config, repo string) error {
	m, err := repofile.Effective(cfg.Dir, repo)
	if err != nil {
		return err
	}
	if m.Visibility != "public" {
		return nil
	}
	full := cfg.Owner + "/" + repo
	if m.RunnerGroup != "" {
		return fmt.Errorf("preflight: %s is public and uses runner_group %s; self-hosted runners must not serve public repositories", full, m.RunnerGroup)
	}
	var runners struct {
		TotalCount int `json:"total_count"`
	}
	err = c.Get(ctx, "/repos/"+full+"/actions/runners?per_page=1", &runners)
	var ae *ghapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil // not created yet
	}
	if err != nil {
		return fmt.Errorf("preflight: %s: %w", full, err)
	}
	if runners.TotalCount > 0 {
		return fmt.Errorf("preflight: %s is public and has %d self-hosted runner(s); remove them or keep it private", full, runners.TotalCount)
	}
	return nil
}

func preflightOrg(ctx context.Context, c *ghapi.Client, cfg config.Config) ([]string, error) {
	org := cfg.Owner
	yMembers, err := yamlKeys(filepath.Join(cfg.Dir, "org", "members.yaml"))
	if err != nil {
		return nil, err
	}
	yTeams, err := yamlKeys(filepath.Join(cfg.Dir, "org", "teams.yaml"))
	if err != nil {
		return nil, err
	}
	yGroups, err := yamlKeys(filepath.Join(cfg.Dir, "org", "runner-groups.yaml"))
	if err != nil {
		return nil, err
	}

	type login struct {
		Login string `json:"login"`
	}
	members, err := ghapi.GetAll[login](ctx, c, "/orgs/"+org+"/members?per_page=100")
	if err != nil {
		return nil, fmt.Errorf("preflight: members: %w", err)
	}
	type team struct {
		Slug string `json:"slug"`
	}
	teams, err := ghapi.GetAll[team](ctx, c, "/orgs/"+org+"/teams?per_page=100")
	if err != nil {
		return nil, fmt.Errorf("preflight: teams: %w", err)
	}
	groups, err := runnerGroups(ctx, c, org)
	if err != nil {
		return nil, err
	}

	var errs []error
	live := map[string]bool{}
	var missing []string
	for _, m := range members {
		live[strings.ToLower(m.Login)] = true
		if !yMembers[strings.ToLower(m.Login)] {
			missing = append(missing, m.Login)
		}
	}
	if len(missing) > 0 {
		errs = append(errs, fmt.Errorf("preflight: %s members not in org/members.yaml (members are authoritative; add them or they are removed): %s", org, strings.Join(sorted(missing), ", ")))
	}
	missing = nil
	for _, t := range teams {
		if !yTeams[strings.ToLower(t.Slug)] {
			missing = append(missing, t.Slug)
		}
	}
	if len(missing) > 0 {
		errs = append(errs, fmt.Errorf("preflight: %s teams not in org/teams.yaml: %s", org, strings.Join(sorted(missing), ", ")))
	}
	missing = nil
	for _, g := range groups {
		if !yGroups[strings.ToLower(g)] {
			missing = append(missing, g)
		}
	}
	if len(missing) > 0 {
		errs = append(errs, fmt.Errorf("preflight: %s runner groups not in org/runner-groups.yaml: %s", org, strings.Join(sorted(missing), ", ")))
	}

	var warnings []string
	var added []string
	for l := range yMembers {
		if !live[l] {
			added = append(added, l)
		}
	}
	if len(added) > 0 {
		var o struct {
			Plan *struct {
				Seats       int `json:"seats"`
				FilledSeats int `json:"filled_seats"`
			} `json:"plan"`
		}
		if err := c.Get(ctx, "/orgs/"+org, &o); err != nil {
			errs = append(errs, fmt.Errorf("preflight: %s: %w", org, err))
		} else if o.Plan != nil && o.Plan.FilledSeats+len(added) > o.Plan.Seats {
			warnings = append(warnings, fmt.Sprintf("org/members.yaml adds %s; %d of %d seats are filled, so this adds a paid seat",
				strings.Join(sorted(added), ", "), o.Plan.FilledSeats, o.Plan.Seats))
		}
	}
	return warnings, errors.Join(errs...)
}

// runnerGroups lists the org's runner group names, without the default one.
func runnerGroups(ctx context.Context, c *ghapi.Client, org string) ([]string, error) {
	var names []string
	for page := 1; ; page++ {
		var r struct {
			TotalCount   int `json:"total_count"`
			RunnerGroups []struct {
				Name    string `json:"name"`
				Default bool   `json:"default"`
			} `json:"runner_groups"`
		}
		if err := c.Get(ctx, fmt.Sprintf("/orgs/%s/actions/runner-groups?per_page=100&page=%d", org, page), &r); err != nil {
			return nil, fmt.Errorf("preflight: runner groups: %w", err)
		}
		for _, g := range r.RunnerGroups {
			if !g.Default && !strings.EqualFold(g.Name, "Default") {
				names = append(names, g.Name)
			}
		}
		if len(r.RunnerGroups) == 0 || page*100 >= r.TotalCount {
			return names, nil
		}
	}
}

// yamlKeys is the lower-cased top-level keys of a mapping file; an absent,
// empty or comment-only file has none.
func yamlKeys(path string) (map[string]bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("preflight: %w", err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("preflight: %s: %w", filepath.Base(path), err)
	}
	keys := map[string]bool{}
	for k := range m {
		keys[strings.ToLower(k)] = true
	}
	return keys, nil
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.SortFunc(s, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return s
}
