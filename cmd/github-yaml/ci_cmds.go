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
	"github.com/TohaUA/github-yaml/internal/export"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/runner"
	"github.com/TohaUA/github-yaml/internal/scaffold"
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
// warn receives a note for each empty repository missing leaves out.
func adoptNames(ctx context.Context, c *ghapi.Client, cfg config.Config, dir, arg string, warn io.Writer) ([]string, error) {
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
		return adoptMissing(ctx, c, cfg, existing, warn)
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

// adoptMissing is adoptNames for the word missing. An empty repository (no
// first commit) is left out with a note on warn, as unmanaged lists it
// apart: export --repo refuses one, so it would fail the run. The listing's
// size is 0 for one; only those are probed (export.Empty).
func adoptMissing(ctx context.Context, c *ghapi.Client, cfg config.Config, existing []string, warn io.Writer) ([]string, error) {
	infos, err := listRepoInfo(ctx, c, cfg)
	if err != nil {
		if cfg.Scope() == config.ScopePublic {
			return nil, publicAskError("repository listing", err)
		}
		return nil, adoptRuntimeError{err}
	}
	var listed []string
	size := map[string]*int64{}
	for _, r := range infos {
		listed = append(listed, r.Name)
		size[r.Name] = r.Size
	}
	all, mismatch := unmanaged.Diff(listed, existing)
	var missing []string
	for _, m := range all {
		if s := size[m]; s != nil && *s == 0 {
			isEmpty, err := export.Empty(c, cfg.Owner, m)
			if err != nil {
				if cfg.Scope() == config.ScopePublic {
					return nil, publicAskError(m, err)
				}
				return nil, adoptRuntimeError{fmt.Errorf("%s: %w", m, err)}
			}
			if isEmpty {
				fmt.Fprintf(warn, "adopt-check: %s: empty repository, skipped (push a first commit before adopting)\n", m)
				continue
			}
		}
		missing = append(missing, m)
	}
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
// is in the config's scope. In scope public every refusal is the same
// `<n>: not a public repository of this owner`, and a failure to ask is
// publicAskError: the log of a public config repo must not tell a private
// repository from a missing one, nor show another owner or name.
func checkAdoptLive(ctx context.Context, c *ghapi.Client, cfg config.Config, n string) error {
	public := cfg.Scope() == config.ScopePublic
	var r repoInfo
	err := c.Get(ctx, "/repos/"+cfg.Owner+"/"+n, &r)
	var ae *ghapi.APIError
	switch {
	case public && errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return fmt.Errorf("%s: not a public repository of this owner", n)
	case public && err != nil:
		return publicAskError(n, err)
	case public && (!strings.EqualFold(r.Owner.Login, cfg.Owner) || r.Name != n ||
		!validate.InScope(config.ScopePublic, validate.LiveVisibility(r.Visibility, r.Private))):
		return fmt.Errorf("%s: not a public repository of this owner", n)
	case public:
		return nil
	}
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

// publicAskError is, in scope public, a failure to ask GitHub about what:
// `<what>: cannot check it on GitHub (HTTP <status>)`, without the status
// when there is none (a network error). It carries neither GitHub's message
// nor the request URL, and does not wrap err, so neither can reach a public
// log.
func publicAskError(what string, err error) error {
	status := 0
	var ae *ghapi.APIError
	var ge *ghapi.GraphQLError
	switch {
	case errors.As(err, &ae):
		status = ae.Status
	case errors.As(err, &ge):
		status = ge.Status
	}
	if status == 0 {
		return adoptRuntimeError{fmt.Errorf("%s: cannot check it on GitHub", what)}
	}
	return adoptRuntimeError{fmt.Errorf("%s: cannot check it on GitHub (HTTP %d)", what, status)}
}

// cmdAdoptCheck is `adopt-check --repos "<names|missing>"`, the adopt
// workflow's gate on its repos input: it prints one resolved name per line
// (exit 0), or one `adopt-check: <reason>` line per refusal (exit 1). A
// usage error or a failure to ask GitHub exits 2. In scope public the
// refusals and failures say no more than checkAdoptLive and publicAskError
// allow, and ghapi's retry lines use short paths.
// The token is GH_TOKEN or GITHUB_TOKEN, as for export.
func cmdAdoptCheck(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("adopt-check", stderr)
	repos := fl.String("repos", "", `names separated by whitespace, or "missing"`)
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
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
	var opts []ghapi.Option
	if cfg.Scope() == config.ScopePublic {
		opts = append(opts, ghapi.WithShortPaths())
	}
	client, err := ghapi.NewFromEnv(opts...)
	if err != nil {
		return usage(err.Error())
	}
	names, err := adoptNames(context.Background(), client, cfg, *dir, *repos, stderr)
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

// watchWorkflows checks each ci.watch entry <repo>/<file> with one
// GET /repos/{cfg.Owner}/{repo}/actions/workflows/{file}, in order, and
// returns one `error: …` line per workflow that is not active: disabled by
// inactivity or by hand (with the command that enables it again), in any
// other state, or not found or not readable (404 or 403: the token lacks
// Actions: read). A rate limit the client may not wait out
// (ghapi.ErrRateLimited) and any other API error is err.
func watchWorkflows(ctx context.Context, c *ghapi.Client, cfg config.Config) (bad []string, err error) {
	for _, w := range cfg.CI.Watch {
		repo, file, _ := strings.Cut(w, "/")
		var wf struct {
			State string `json:"state"`
		}
		err := c.Get(ctx, "/repos/"+cfg.Owner+"/"+repo+"/actions/workflows/"+file, &wf)
		var ae *ghapi.APIError
		switch {
		case errors.Is(err, ghapi.ErrRateLimited):
			// Checked first: a limit past the wait cap or budget also
			// unwraps to its 403, which is not a missing Actions: read.
			return nil, fmt.Errorf("%s: %w", w, err)
		case errors.As(err, &ae) && (ae.Status == http.StatusNotFound || ae.Status == http.StatusForbidden):
			bad = append(bad, fmt.Sprintf("error: workflow %s not found or not readable (the token needs Actions: read on %s)", w, repo))
		case err != nil:
			return nil, fmt.Errorf("%s: %w", w, err)
		case wf.State == "active":
		case wf.State == "disabled_inactivity" || wf.State == "disabled_manually":
			bad = append(bad, fmt.Sprintf("error: workflow %s is %s; run: gh workflow enable %s -R %s/%s", w, wf.State, file, cfg.Owner, repo))
		default:
			bad = append(bad, fmt.Sprintf("error: workflow %s is %s", w, wf.State))
		}
	}
	return bad, nil
}

// cmdWatchWorkflows is `watch-workflows [--secrets op|env]`, the scheduled
// drift run's check that GitHub has not disabled a watched workflow (G11):
// exit 0 when every ci.watch workflow is active or watch is empty, 1 with
// one `error: …` line per bad workflow on stdout, 2 on any other failure.
// The token is GITHUB_TOKEN (the READ PAT in CI), which is all the command
// needs: with --secrets env no state key is required.
func cmdWatchWorkflows(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("watch-workflows", stderr)
	secrets := secretsFlag(fl)
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if fl.NArg() > 0 {
		fmt.Fprintln(stderr, "watch-workflows: unexpected argument "+fl.Arg(0)+"; usage: github-yaml watch-workflows [--secrets op|env] [--dir D]")
		return exitError
	}
	// An empty watch list needs no token: return before the secrets check
	// and op re-exec.
	cfg, err := config.Load(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "watch-workflows:", err)
		return exitError
	}
	if len(cfg.CI.Watch) == 0 {
		return 0
	}
	// Not inOp: its env-mode check (runner.EnsureInOp) also demands what a
	// tofu run needs, the state key in state mode git. This command only
	// reads GitHub, so in env mode the token ghapi.NewFromEnv finds is all
	// it requires.
	fromEnv, err := runner.SecretsFromEnv(cfg, *secrets)
	if err != nil {
		fmt.Fprintln(stderr, "watch-workflows:", err)
		return exitError
	}
	if !fromEnv {
		re, err := runner.EnsureInOp(cfg, false)
		if re {
			return opExit("watch-workflows", err, stderr)
		}
		if err != nil {
			fmt.Fprintln(stderr, "watch-workflows:", err)
			return exitError
		}
	}
	client, err := ghapi.NewFromEnv()
	if err != nil {
		fmt.Fprintln(stderr, "watch-workflows:", err)
		return exitError
	}
	bad, err := watchWorkflows(context.Background(), client, cfg)
	if err != nil {
		fmt.Fprintln(stderr, "watch-workflows:", err)
		return exitError
	}
	for _, b := range bad {
		fmt.Fprintln(stdout, b)
	}
	if len(bad) > 0 {
		return exitFindings
	}
	return 0
}

// resolveEngineRelease resolves a stable engine release; tests swap it so
// they never ask the Go proxy or GitHub.
var resolveEngineRelease = scaffold.ResolveEngineRelease

// cmdUpdateResolve is the updater workflow's one look at a release: every
// later step of the run takes the version, commit and module hashes it
// prints, as key=value lines, and never resolves again.
func cmdUpdateResolve(args []string, stdout, stderr io.Writer) int {
	fl, _ := newFlags("update-resolve", stderr) // --dir is accepted like everywhere; no config is read
	version := fl.String("version", "", "the stable engine release to resolve, vX.Y.Z")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if fl.NArg() > 0 || *version == "" {
		fmt.Fprintln(stderr, "update-resolve: usage: github-yaml update-resolve --version vX.Y.Z")
		return exitError
	}
	rel, err := resolveEngineRelease(*version)
	if err != nil {
		fmt.Fprintln(stderr, "update-resolve:", err)
		return exitError
	}
	fmt.Fprintf(stdout, "version=%s\ncommit=%s\nsum=%s\ngomod_sum=%s\n", rel.Version, rel.Commit, rel.Sum, rel.GoModSum)
	return 0
}

// cmdUpdateCheck verifies the engine upgrade staged in --dir against the
// release update-resolve printed (scaffold.VerifyEngineUpdate). It runs
// nothing from --dir.
func cmdUpdateCheck(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("update-check", stderr)
	var rel scaffold.EngineRelease
	fl.StringVar(&rel.Version, "version", "", "the release the upgrade must move to, vX.Y.Z")
	fl.StringVar(&rel.Commit, "commit", "", "the commit of that release, which every caller must pin")
	fl.StringVar(&rel.Sum, "sum", "", "the go.sum hash of the engine module at that release, h1:…")
	fl.StringVar(&rel.GoModSum, "gomod-sum", "", "the go.sum hash of its go.mod, h1:…")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if fl.NArg() > 0 {
		fmt.Fprintln(stderr, "update-check: unexpected argument", fl.Arg(0))
		return exitError
	}
	finds, err := scaffold.VerifyEngineUpdate(*dir, rel)
	if err != nil {
		fmt.Fprintln(stderr, "update-check:", err)
		return exitError
	}
	for _, f := range finds {
		fmt.Fprintln(stderr, "update-check:", f)
	}
	if len(finds) > 0 {
		return exitFindings
	}
	fmt.Fprintf(stdout, "the staged change is an engine upgrade to %s (%s) and nothing else\n", rel.Version, rel.Commit)
	return 0
}
