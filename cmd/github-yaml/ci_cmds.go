package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/unmanaged"
	"github.com/TohaUA/github-yaml/internal/validate"
)

// adoptMax is the most repositories one CI adoption run takes.
const adoptMax = 20

// adoptUsageError is an adopt-check input that is not a list of names at all
// (exit 2), as opposed to a name that is refused (exit 1).
type adoptUsageError struct{ msg string }

func (e adoptUsageError) Error() string { return e.msg }

// adoptRuntimeError is a failure to ask GitHub (exit 2): the name was not
// judged, so it is not a refusal.
type adoptRuntimeError struct{ err error }

func (e adoptRuntimeError) Error() string { return e.err.Error() }
func (e adoptRuntimeError) Unwrap() error { return e.err }

// adoptNames resolves the adopt workflow's repos input to the repositories
// to adopt, sorted. arg is whitespace-separated names, or the single word
// missing: every repository in the config's scope without a repos/ file, as
// export --missing finds them. Each name must pass config.ValidRepoName,
// have no repos/<n>.yaml (also ignoring case) and, per GET /repos/{o}/{n},
// belong to cfg.Owner under that exact name with an in-scope visibility; at
// most adoptMax are taken (over it, GitHub is not asked). Every refusal is
// reported (errors.Join); a name that fails a local check is never sent to
// GitHub.
func adoptNames(ctx context.Context, c *ghapi.Client, cfg config.Config, dir, arg string) ([]string, error) {
	words := strings.Fields(arg)
	if len(words) == 0 {
		return nil, adoptUsageError{"--repos is empty"}
	}
	existing, err := repoNames(dir)
	if err != nil {
		return nil, adoptRuntimeError{err}
	}
	if slices.Contains(words, "missing") {
		if len(words) > 1 {
			return nil, errors.New("missing must be the only word")
		}
		return adoptMissing(ctx, c, cfg, existing)
	}
	slices.Sort(words)
	names := slices.Compact(words)

	var errs []error
	var local []string // names that pass every local check
	for _, n := range names {
		if err := config.ValidRepoName(n); err != nil {
			errs = append(errs, err)
			continue
		}
		if slices.Contains(existing, n) {
			errs = append(errs, fmt.Errorf("%s: repos/%s.yaml already exists", n, n))
			continue
		}
		if other, ok := foldMatch(existing, n); ok {
			errs = append(errs, fmt.Errorf("%s: repos/%s.yaml already names it (names compare ignoring case)", n, other))
			continue
		}
		local = append(local, n)
	}
	for _, p := range validate.CaseCollisions(local) {
		errs = append(errs, fmt.Errorf("%s and %s name the same repository (names compare ignoring case)", p[0], p[1]))
	}
	if len(names) > adoptMax {
		// Over the cap nothing is asked of GitHub.
		errs = append(errs, fmt.Errorf("at most %d names in one run, got %d", adoptMax, len(names)))
		return nil, errors.Join(errs...)
	}
	for _, n := range local {
		if err := checkAdoptLive(ctx, c, cfg, n); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return local, nil
}

// adoptMissing is adoptNames for the word missing.
func adoptMissing(ctx context.Context, c *ghapi.Client, cfg config.Config, existing []string) ([]string, error) {
	listed, err := listRepos(ctx, c, cfg)
	if err != nil {
		return nil, adoptRuntimeError{err}
	}
	missing, mismatch := unmanaged.Diff(listed, existing)
	var errs []error
	for _, m := range mismatch {
		errs = append(errs, fmt.Errorf("%s: repos/%s.yaml already names it (names compare ignoring case)", m[0], m[1]))
	}
	for _, n := range missing {
		if err := config.ValidRepoName(n); err != nil {
			errs = append(errs, err)
		}
	}
	if len(missing) > adoptMax {
		errs = append(errs, fmt.Errorf("%d repositories are missing, at most %d are adopted in one run; pass names explicitly", len(missing), adoptMax))
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return missing, nil
}

// foldMatch returns the entry of names that equals n ignoring case.
func foldMatch(names []string, n string) (string, bool) {
	for _, e := range names {
		if strings.EqualFold(e, n) {
			return e, true
		}
	}
	return "", false
}

// checkAdoptLive checks n on GitHub: it exists, cfg.Owner owns it, GitHub spells
// it n (a rename or transfer redirects to another name), and its visibility
// is in the config's scope.
func checkAdoptLive(ctx context.Context, c *ghapi.Client, cfg config.Config, n string) error {
	var r repoInfo
	err := c.Get(ctx, "/repos/"+cfg.Owner+"/"+n, &r)
	var ae *ghapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return fmt.Errorf("%s: not found on GitHub", n)
	}
	if err != nil {
		return adoptRuntimeError{fmt.Errorf("%s: %w", n, err)}
	}
	if !strings.EqualFold(r.Owner.Login, cfg.Owner) {
		return fmt.Errorf("%s: GitHub reports owner %s, not %s (transferred or redirected)", n, r.Owner.Login, cfg.Owner)
	}
	if r.Name != n {
		return fmt.Errorf("%s: GitHub names it %s (renamed or redirected); pass that name", n, r.Name)
	}
	vis := validate.LiveVisibility(r.Visibility, r.Private)
	if scope := cfg.Scope(); !validate.InScope(scope, vis) {
		if vis == "" {
			vis = "unknown"
		}
		return fmt.Errorf("%s: its visibility is %s; this config repo manages %s repositories (repos.visibility)", n, vis, scope)
	}
	return nil
}

// cmdAdoptCheck is `adopt-check --repos "<names|missing>"`, the adopt
// workflow's gate on its repos input: it prints one resolved name per line
// (exit 0), or one `adopt-check: <reason>` line per refusal (exit 1). A
// usage error, a public-scope config or a failure to ask GitHub exits 2.
// The token is GH_TOKEN or GITHUB_TOKEN, as for export.
func cmdAdoptCheck(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("adopt-check", stderr)
	repos := fl.String("repos", "", `names separated by whitespace, or "missing"`)
	if err := fl.Parse(args); err != nil {
		return exitError
	}
	usage := func(msg string) int {
		fmt.Fprintln(stderr, "adopt-check:", msg)
		return exitError
	}
	if fl.NArg() > 0 {
		return usage("unexpected argument " + fl.Arg(0) + `; usage: github-yaml adopt-check --repos "<names|missing>" [--dir D]`)
	}
	cfg, err := config.Load(*dir)
	if err != nil {
		return usage(err.Error())
	}
	if cfg.Scope() == config.ScopePublic {
		return usage("CI adoption is not available for public scope yet; use task adopt-repo")
	}
	client, err := ghapi.NewFromEnv()
	if err != nil {
		return usage(err.Error())
	}
	names, err := adoptNames(context.Background(), client, cfg, *dir, *repos)
	if err != nil {
		parts := []error{err}
		if j, ok := err.(interface{ Unwrap() []error }); ok {
			parts = j.Unwrap()
		}
		for _, p := range parts {
			fmt.Fprintln(stderr, "adopt-check:", p)
		}
		var ue adoptUsageError
		var re adoptRuntimeError
		if errors.As(err, &ue) || errors.As(err, &re) {
			return exitError
		}
		return exitFindings
	}
	for _, n := range names {
		fmt.Fprintln(stdout, n)
	}
	return 0
}
