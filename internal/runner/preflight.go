package runner

import (
	"context"
	"encoding/base64"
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
	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

// tokenWarnWithin is how close a token expiry must be to warn.
const tokenWarnWithin = 30 * 24 * time.Hour

// Preflight runs the read-only GitHub checks for stacks before any Terraform
// call. Failures are joined into err; warnings never fail.
//
// Org stack: members.yaml logins beyond the org's free seats
// (plan.filled_seats of plan.seats) warn that they add a paid seat. Live
// objects missing from YAML are checked after the plan (orgUnlisted).
//
// Repo stack: a repository whose effective visibility is public must not
// use self-hosted runners: it fails when the effective runner_group is set
// (repofile.Effective) or GitHub reports total_count > 0 for its runners.
//
// Repo stack whose effective config manages labels: a label that the live
// .github/dependabot.yml names and the effective labels lack warns
// (dependabotLabels).
//
// Repo stack, any scope: one GET /repos/{o}/{r} (preflightLive). In scope
// public or private the live visibility must be inside the scope. A live,
// non-archived repository must come back with its merge settings: GitHub
// shows them only to a token that can push (Contents read and write, and the
// repository in a fine-grained PAT's selection), and a plan
// without them reads every merge attribute as unset and plans an update. A
// 404 is a create and passes both checks. The org stack has no merge
// settings and is not checked.
//
// Any stack: one info line gives the token's expiry date (or that GitHub
// did not report one); a token expiring within 30 days warns. When the checks
// above sent no request that reported it, one GET /rate_limit asks.
func Preflight(c *ghapi.Client, cfg config.Config, stacks []Stack) (warnings []string, err error) {
	return preflight(context.Background(), c, cfg, stacks)
}

// preflight is Preflight, with ctx's Usage counting its requests.
func preflight(ctx context.Context, c *ghapi.Client, cfg config.Config, stacks []Stack) (warnings []string, err error) {
	var errs []error
	for _, s := range stacks {
		var w []string
		var e error
		if s.Kind == "org" {
			w, e = preflightOrg(ctx, c, cfg)
		} else {
			w, e = preflightRepo(ctx, c, cfg, s.Repo)
		}
		warnings = append(warnings, w...)
		if e != nil {
			errs = append(errs, e)
		}
	}
	if _, ok := c.TokenExpiry(); !ok {
		// The per-stack checks may send nothing (a user config with only
		// private repos), and the expiry arrives only as a response header.
		// GET /rate_limit is authenticated and does not count against the
		// quota; its error is left to the plan's own requests to report.
		_ = c.Get(ctx, "/rate_limit", nil)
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

func preflightRepo(ctx context.Context, c *ghapi.Client, cfg config.Config, repo string) ([]string, error) {
	m, err := repofile.Effective(cfg.Dir, repo)
	if err != nil {
		return nil, err
	}
	if err := preflightLive(ctx, c, cfg, repo); err != nil {
		return nil, err
	}
	warns, err := dependabotLabels(ctx, c, cfg, repo)
	if err != nil {
		return nil, err
	}
	return warns, preflightRunners(ctx, c, cfg, repo, m)
}

// preflightRunners refuses self-hosted runners for a repository whose
// effective visibility is public.
func preflightRunners(ctx context.Context, c *ghapi.Client, cfg config.Config, repo string, m repofile.Meta) error {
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
	err := c.Get(ctx, "/repos/"+full+"/actions/runners?per_page=1", &runners)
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

// dependabotLabels warns when the effective config manages labels and the
// live .github/dependabot.yml (default branch, GET .../contents) names a
// label the effective labels lack, compared case-insensitively as GitHub
// compares label names: labels is authoritative, so apply deletes such a
// live label, and Dependabot does not apply a label the repository lacks.
// No file (404), or labels not managed, is no warning and, for the latter,
// no request. A file that cannot be read or parsed is a warning that the
// check was skipped, never a failure.
func dependabotLabels(ctx context.Context, c *ghapi.Client, cfg config.Config, repo string) ([]string, error) {
	names, managed, _, err := repofile.Labels(cfg.Dir, repo)
	if err != nil || !managed {
		return nil, err
	}
	desired, err := repofile.Dependabot(cfg.Dir, repo)
	if err != nil {
		return nil, err
	}
	for label := range desired.Labels {
		names = append(names, label)
	}
	file := "repos/" + repo + ".yaml"
	skipped := func(err error) []string {
		return []string{fmt.Sprintf("%s: dependabot label check skipped: %v", file, err)}
	}
	var f struct {
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	err = c.Get(ctx, "/repos/"+cfg.Owner+"/"+repo+"/contents/.github/dependabot.yml", &f)
	var ae *ghapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return skipped(err), nil
	}
	if f.Encoding != "base64" {
		return skipped(fmt.Errorf(".github/dependabot.yml: content encoding %q", f.Encoding)), nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
	if err != nil {
		return skipped(fmt.Errorf(".github/dependabot.yml: %w", err)), nil
	}
	var doc struct {
		Updates []struct {
			Labels []string `yaml:"labels"`
		} `yaml:"updates"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return skipped(fmt.Errorf(".github/dependabot.yml: %w", err)), nil
	}
	have := map[string]bool{}
	for _, n := range names {
		have[strings.ToLower(n)] = true
	}
	missing := map[string]bool{}
	for _, u := range doc.Updates {
		for _, l := range u.Labels {
			if !have[strings.ToLower(l)] {
				missing[l] = true
			}
		}
	}
	if len(missing) == 0 {
		return nil, nil
	}
	list := make([]string, 0, len(missing))
	for l := range missing {
		list = append(list, l)
	}
	return []string{fmt.Sprintf("%s: .github/dependabot.yml names labels that labels does not declare: %s", file, strings.Join(sorted(list), ", "))}, nil
}

// preflightLive reads the live repository once and refuses it when, in
// scope public or private, its visibility is outside the scope, or when it
// is not archived and GitHub withheld its merge settings (allow_squash_merge
// absent or null: the token cannot push, because it lacks Contents read and
// write or the repository is outside its selection). An archived
// repository's merge settings are state-only, so it is not refused for
// them. Errors name only repo, which the repo file already names.
func preflightLive(ctx context.Context, c *ghapi.Client, cfg config.Config, repo string) error {
	var r struct {
		Visibility       string `json:"visibility"`
		Private          *bool  `json:"private"`
		Archived         bool   `json:"archived"`
		AllowSquashMerge *bool  `json:"allow_squash_merge"`
	}
	err := c.Get(ctx, "/repos/"+cfg.Owner+"/"+repo, &r)
	var ae *ghapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil // not created yet
	}
	if err != nil {
		return fmt.Errorf("preflight: repo %s: %w", repo, err)
	}
	if scope := cfg.Scope(); scope != config.ScopeAll {
		vis := validate.LiveVisibility(r.Visibility, r.Private)
		if vis == "" {
			return fmt.Errorf("preflight: repo %s: GitHub did not report its visibility", repo)
		}
		if !validate.InScope(scope, vis) {
			return fmt.Errorf("preflight: repo %s is %s on GitHub; this config repo manages %s repositories", repo, vis, scope)
		}
	}
	if !r.Archived && r.AllowSquashMerge == nil {
		return fmt.Errorf("preflight: repo %s: the token cannot see merge settings (GitHub shows them only to a token that can push: Contents read and write, and the repository in its selection); give the plan token Contents: read and write and make sure it covers this repository", repo)
	}
	return nil
}

// preflightOrg warns when members.yaml adds logins beyond the org's free
// seats. Live members, teams and runner groups missing from YAML are no
// longer refused here: a key still in state plans a delete (so a member can
// be removed through YAML), and one in neither YAML nor state fails the org
// plan afterwards (orgUnlisted, from the root's unmanaged output).
func preflightOrg(ctx context.Context, c *ghapi.Client, cfg config.Config) ([]string, error) {
	org := cfg.Owner
	yMembers, err := yamlKeys(filepath.Join(cfg.Dir, "org", "members.yaml"))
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
	live := map[string]bool{}
	for _, m := range members {
		live[strings.ToLower(m.Login)] = true
	}
	var added []string
	for l := range yMembers {
		if !live[l] {
			added = append(added, l)
		}
	}
	if len(added) == 0 {
		return nil, nil
	}
	var o struct {
		Plan *struct {
			Seats       int `json:"seats"`
			FilledSeats int `json:"filled_seats"`
		} `json:"plan"`
	}
	if err := c.Get(ctx, "/orgs/"+org, &o); err != nil {
		return nil, fmt.Errorf("preflight: %s: %w", org, err)
	}
	if o.Plan != nil && o.Plan.FilledSeats+len(added) > o.Plan.Seats {
		return []string{fmt.Sprintf("org/members.yaml adds %s; %d of %d seats are filled, so this adds a paid seat",
			strings.Join(sorted(added), ", "), o.Plan.FilledSeats, o.Plan.Seats)}, nil
	}
	return nil, nil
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
