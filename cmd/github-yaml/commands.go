package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/changes"
	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/export"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/runner"
	"github.com/TohaUA/github-yaml/internal/scaffold"
	"github.com/TohaUA/github-yaml/internal/statestore"
	"github.com/TohaUA/github-yaml/internal/unmanaged"
	"github.com/TohaUA/github-yaml/internal/validate"
)

// validateVersion is the engine version `validate` compares headers with.
var validateVersion = version

// Exit codes: 0 clean, 1 findings (problems, stacks unmanaged), 2 usage or
// runtime error, 75 a temporary failure (an apply interrupted after writes
// began, or a held state lock; see docs/reference/limits.md).
const (
	exitFindings = 1
	exitError    = 2
	exitTempFail = 75
)

// exitCodeFor maps a runner error to the exit code: 75 for
// *runner.ApplyInterruptedError and *runner.LockedError, 1 for a failed
// --require gate (*runner.GateError), 2 for any other error, 0 for nil. A
// joined error (plan-all joins every stack's) is 75 only when every part is
// temporary; a failed gate among them (plan-all joins it too) makes it 1,
// and otherwise one permanent failure makes it 2.
func exitCodeFor(err error) int {
	if err == nil {
		return 0
	}
	var ge *runner.GateError
	switch {
	case onlyTemp(err):
		return exitTempFail
	case errors.As(err, &ge):
		return exitFindings
	}
	return exitError
}

// onlyTemp reports whether err is, or wraps, a temporary-failure error on
// every branch of its tree.
func onlyTemp(err error) bool {
	switch e := err.(type) {
	case nil:
		return false
	case *runner.ApplyInterruptedError, *runner.LockedError:
		return true
	case interface{ Unwrap() []error }:
		parts := e.Unwrap()
		for _, p := range parts {
			if !onlyTemp(p) {
				return false
			}
		}
		return len(parts) > 0
	case interface{ Unwrap() error }:
		return onlyTemp(e.Unwrap())
	}
	return false
}

func newFlags(name string, stderr io.Writer) (*flag.FlagSet, *string) {
	fl := newFlagSet(name, stderr)
	dir := fl.String("dir", ".", "config repository root")
	return fl, dir
}

// newFlagSet is a flag set whose usage parseFlags prints: the flag package
// itself prints only a parse error (to stderr), never the usage.
func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fl := flag.NewFlagSet(name, flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {}
	return fl
}

// parseFlags parses args into fl (from newFlagSet). -h, -help or --help
// print the usage to stdout and stop with exit 0; any other parse error
// (the flag package has printed it to stderr) adds the usage on stderr and
// stops with exitError. stop is false when the command should go on.
func parseFlags(fl *flag.FlagSet, args []string, stdout io.Writer) (code int, stop bool) {
	if h := regCapture.Load(); h != nil {
		(*h)(fl)
	}
	err := fl.Parse(args)
	switch {
	case err == nil:
		return 0, false
	case errors.Is(err, flag.ErrHelp):
		printFlagUsage(fl, stdout)
		return 0, true
	}
	printFlagUsage(fl, fl.Output())
	return exitError, true
}

// printFlagUsage writes "usage: github-yaml <name> [flags]" and fl's flags
// to w.
func printFlagUsage(fl *flag.FlagSet, w io.Writer) {
	out := fl.Output()
	defer fl.SetOutput(out)
	fmt.Fprintf(w, "usage: github-yaml %s [flags]\n", fl.Name())
	fl.SetOutput(w)
	fl.PrintDefaults()
}

func cmdValidate(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("validate", stderr)
	ciScope := fl.String("ci-scope", "", "the calling workflow's scope (private, public or all); fails when github-yaml.yaml repos.visibility differs")
	ciKind := fl.String("ci-kind", "", "the calling workflow's kind (user or org); fails when github-yaml.yaml kind differs")
	ciUnsafe := fl.String("ci-unsafe", "", "the calling workflow's unsafe mode (hold or auto); fails when github-yaml.yaml ci.unsafe (default hold) differs")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	switch *ciKind {
	case "", "user", "org":
	default:
		fmt.Fprintf(stderr, "validate: --ci-kind must be user or org, got %q\n", *ciKind)
		return exitError
	}
	switch *ciUnsafe {
	case "", config.UnsafeHold, config.UnsafeAuto:
	default:
		fmt.Fprintf(stderr, "validate: --ci-unsafe must be %s or %s, got %q\n", config.UnsafeHold, config.UnsafeAuto, *ciUnsafe)
		return exitError
	}
	switch *ciScope {
	case "", config.ScopePrivate, config.ScopePublic, config.ScopeAll:
	default:
		fmt.Fprintf(stderr, "validate: --ci-scope must be %s, %s or %s, got %q\n", config.ScopePrivate, config.ScopePublic, config.ScopeAll, *ciScope)
		return exitError
	}
	// The scope comes from github-yaml.yaml when it loads; when it does not,
	// the schema check reports why and the scope rule waits for a fix.
	opts := validate.Options{RunningVersion: validateVersion()}
	if cfg, err := config.Load(*dir); err == nil {
		opts.Scope = cfg.Scope()
	}
	probs, err := validate.TreeOptions(*dir, githubyaml.FS, opts)
	if err != nil {
		fmt.Fprintln(stderr, "validate:", err)
		return exitError
	}
	code := 0
	cfg, loadErr := config.Load(*dir)
	if loadErr != nil && !hasError(probs, config.FileName) {
		// The schema passed a config Load refuses (Load checks more, such as
		// repository names in ci.watch): report Load's reason, so validate
		// never passes a config every other command refuses.
		probs = append(probs, validate.Problem{File: config.FileName,
			Message: strings.TrimPrefix(loadErr.Error(), "config: "+config.FileName+": ")})
	}
	if loadErr == nil {
		if *ciScope != "" && *ciScope != cfg.Scope() {
			probs = append(probs, validate.Problem{File: config.FileName, Path: "/repos/visibility",
				Message: fmt.Sprintf("workflow scope %s differs from repos.visibility %s", *ciScope, cfg.Scope())})
		}
		if *ciKind != "" && *ciKind != cfg.Kind {
			probs = append(probs, validate.Problem{File: config.FileName, Path: "/kind",
				Message: fmt.Sprintf("workflow kind %s differs from kind %s", *ciKind, cfg.Kind)})
		}
		if *ciUnsafe != "" && *ciUnsafe != cfg.Unsafe() {
			probs = append(probs, validate.Problem{File: config.FileName, Path: "/ci/unsafe",
				Message: fmt.Sprintf("workflow unsafe %s differs from ci.unsafe %s; run `go tool github-yaml upgrade` to render the caller from github-yaml.yaml", *ciUnsafe, cfg.Unsafe())})
		}
		probs = append(probs, validate.CIProblems(cfg)...)
		probs = append(probs, scaffold.EngineUpdateProblems(*dir, cfg)...)
		probs = append(probs, validate.SelectedActionsProblems(*dir, configRepos(cfg), engineWorkflowsPattern())...)
	}
	for _, p := range probs {
		if p.Warning {
			fmt.Fprintf(stdout, "%s:%s: warning: %s\n", p.File, p.Path, p.Message)
			continue
		}
		fmt.Fprintln(stdout, p.String())
		code = exitFindings
	}
	return code
}

// hasError reports whether probs holds a non-warning problem in file.
func hasError(probs []validate.Problem, file string) bool {
	return slices.ContainsFunc(probs, func(p validate.Problem) bool { return !p.Warning && p.File == file })
}

// engineWorkflowsPattern is the actions allow-list entry that lets a
// config repo call the engine's reusable workflows.
func engineWorkflowsPattern() string {
	return strings.TrimPrefix(scaffold.InitOptions{}.EnginePath(), "github.com/") + "/.github/workflows/*@*"
}

// configRepos names the owner's config and state repositories that have
// repo files here: repos.self plus this config repo itself, when its
// owner/name (GITHUB_REPOSITORY or the origin remote) is under cfg.Owner.
func configRepos(cfg config.Config) []string {
	repos := slices.Clone(cfg.Repos.Self)
	if owner, name, ok := strings.Cut(statestore.SelfRepo(context.Background(), cfg.Dir, nil), "/"); ok && strings.EqualFold(owner, cfg.Owner) {
		repos = append(repos, name)
	}
	return repos
}

func cmdChanged(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("changed", stderr)
	base := fl.String("base", "", "git ref to diff against (required)")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if *base == "" {
		fmt.Fprintln(stderr, "changed: --base REF is required")
		return exitError
	}
	cfg, err := config.Load(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "changed:", err)
		return exitError
	}
	repos, err := repoNames(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "changed:", err)
		return exitError
	}
	cmd := exec.Command("git", "diff", "--name-status", *base+"...HEAD")
	cmd.Dir = *dir
	var errb strings.Builder
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		fmt.Fprintf(stderr, "changed: git diff: %v\n%s", err, errb.String())
		return exitError
	}
	// Rename markers are read as committed at HEAD, the diff's new side.
	atHead := func(p string) ([]byte, error) {
		show := exec.Command("git", "show", "HEAD:"+p)
		show.Dir = *dir
		var serr strings.Builder
		show.Stderr = &serr
		b, err := show.Output()
		if err != nil {
			return nil, fmt.Errorf("git show HEAD:%s: %v %s", p, err, strings.TrimSpace(serr.String()))
		}
		return b, nil
	}
	stacks, err := changes.Affected(strings.Split(strings.TrimSpace(string(out)), "\n"), repos, cfg.Kind, atHead)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFindings
	}
	enc := json.NewEncoder(stdout)
	if err := enc.Encode(stacks); err != nil {
		fmt.Fprintln(stderr, "changed:", err)
		return exitError
	}
	return 0
}

// repoInfo is the part of a GitHub repository listing that listRepos reads.
type repoInfo struct {
	Name  string `json:"name"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
	Visibility string `json:"visibility"`
	Private    *bool  `json:"private"`
	Size       *int64 `json:"size"` // KB: 0 for an empty repository (and a tiny one)
}

// listRepos returns the names of the owner's repositories in the config's
// scope (repos.visibility):
//
//   - all: every repository, private included. An org is listed with
//     /orgs/{o}/repos?type=all. For a user, /users/{u}/repos would show
//     public repositories only, so it lists /user/repos?affiliation=owner
//     (the authenticated user's own repositories, private ones too) and
//     keeps those whose owner is cfg.Owner; the token must therefore belong
//     to that user, and GET /user is checked first (another account's
//     token is an error, not an empty listing).
//   - private: the same listings, without what GitHub reports as public.
//   - public: /users/{u}/repos?type=owner for a user ("Lists public
//     repositories for the specified user", GitHub REST docs) or
//     /orgs/{o}/repos?type=public for an org, so a private name is never
//     fetched; only what GitHub reports as public is kept.
//
// A repository's visibility is its visibility field, else the private flag
// (validate.LiveVisibility); one reporting neither is unknown ("").
func listRepos(ctx context.Context, c *ghapi.Client, cfg config.Config) ([]string, error) {
	repos, err := listRepoInfo(ctx, c, cfg)
	var names []string
	for _, r := range repos {
		names = append(names, r.Name)
	}
	return names, err
}

// listRepoInfo is listRepos with each repository's listing entry.
func listRepoInfo(ctx context.Context, c *ghapi.Client, cfg config.Config) ([]repoInfo, error) {
	scope := cfg.Scope()
	path := "/orgs/" + cfg.Owner + "/repos?type=all&per_page=100"
	switch {
	case scope == config.ScopePublic && cfg.Kind == "user":
		path = "/users/" + cfg.Owner + "/repos?type=owner&per_page=100"
	case scope == config.ScopePublic:
		path = "/orgs/" + cfg.Owner + "/repos?type=public&per_page=100"
	case cfg.Kind == "user":
		path = "/user/repos?affiliation=owner&per_page=100"
		// /user/repos lists the token holder's repositories: another
		// account's token would list none of the owner's and read as clean.
		var me struct {
			Login string `json:"login"`
		}
		if err := c.Get(ctx, "/user", &me); err != nil {
			return nil, err
		}
		if !strings.EqualFold(me.Login, cfg.Owner) {
			return nil, fmt.Errorf("the token belongs to %s, not %s: a user's repositories (private ones too) are listed through /user/repos, so the token must be %s's", me.Login, cfg.Owner, cfg.Owner)
		}
	}
	repos, err := ghapi.GetAll[repoInfo](ctx, c, path)
	if err != nil {
		return nil, err
	}
	var kept []repoInfo
	for _, r := range repos {
		if cfg.Kind == "user" && !strings.EqualFold(r.Owner.Login, cfg.Owner) {
			continue
		}
		if scope != config.ScopeAll && !validate.InScope(scope, validate.LiveVisibility(r.Visibility, r.Private)) {
			continue
		}
		kept = append(kept, r)
	}
	return kept, nil
}

func cmdUnmanaged(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("unmanaged", stderr)
	logMode := logFlag(fl)
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	logArg, err := logMode()
	if err != nil {
		fmt.Fprintln(stderr, "unmanaged:", err)
		return exitError
	}
	cfg, err := config.Load(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "unmanaged:", err)
		return exitError
	}
	inConfig, err := repoNames(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "unmanaged:", err)
		return exitError
	}
	client, err := ghapi.NewFromEnv()
	if err != nil {
		fmt.Fprintln(stderr, "unmanaged:", err)
		return exitError
	}
	listed, err := listRepoInfo(context.Background(), client, cfg)
	if err != nil {
		fmt.Fprintln(stderr, "unmanaged:", err)
		return exitError
	}
	var onGitHub []string
	size := map[string]*int64{}
	for _, r := range listed {
		onGitHub = append(onGitHub, r.Name)
		size[r.Name] = r.Size
	}
	all, mismatch := unmanaged.Diff(onGitHub, inConfig)
	// An empty repository cannot be adopted until its first commit (export
	// skips it): it is listed apart and does not fail. The listing's size is
	// 0 for one; only those are probed (export.Empty).
	var missing, empty []string
	for _, m := range all {
		if s := size[m]; s != nil && *s == 0 {
			isEmpty, err := export.Empty(client, cfg.Owner, m)
			if err != nil {
				fmt.Fprintf(stderr, "unmanaged: %s: %v\n", m, scrubIdentity(cfg, err))
				return exitError
			}
			if isEmpty {
				empty = append(empty, m)
				continue
			}
		}
		missing = append(missing, m)
	}
	if runner.LogMode(cfg, logArg) == runner.LogSummary {
		// Counts only: the listing may hold repositories this config repo
		// must never name (a private one in a public config repo's CI log).
		if len(missing)+len(mismatch)+len(empty) > 0 {
			line := fmt.Sprintf("unmanaged: missing=%d case-mismatch=%d", len(missing), len(mismatch))
			if len(empty) > 0 {
				line += fmt.Sprintf(" empty=%d", len(empty))
			}
			fmt.Fprintln(stdout, line)
		}
		if len(missing)+len(mismatch) > 0 {
			return exitFindings
		}
		return 0
	}
	for _, m := range missing {
		fmt.Fprintf(stdout, "missing: %s has no repos/%s.yaml\n", m, m)
	}
	for _, m := range empty {
		fmt.Fprintf(stdout, "empty (not adoptable yet): %s\n", m)
	}
	for _, m := range mismatch {
		fmt.Fprintf(stdout, "case mismatch: GitHub has %s but the file is repos/%s.yaml\n", m[0], m[1])
	}
	if len(missing)+len(mismatch) > 0 {
		return exitFindings
	}
	return 0
}

// caseVariant returns the name of a repos/ file (without .yaml) that equals
// repo ignoring case but not exactly. GitHub names are case-insensitive, so
// that file already names repo; on a case-insensitive filesystem it is also
// the file a repos/<repo>.yaml write would replace.
func caseVariant(dir, repo string) (string, bool, error) {
	names, err := repoNames(dir)
	if err != nil {
		return "", false, err
	}
	for _, n := range names {
		if n != repo && strings.EqualFold(n, repo) {
			return n, true, nil
		}
	}
	return "", false, nil
}

// repoNames lists the repository names the config repo describes, from
// repos/*.yaml, sorted.
func repoNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "repos"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names, nil
}

// engineVersion is the running engine version export, init and upgrade use.
var engineVersion = version

// resolveEngineSHA resolves the commit an engine release tag points to,
// which init and upgrade pin in the callers; tests swap it so they never ask
// the Go proxy or GitHub.
var resolveEngineSHA = scaffold.ResolveEngineSHA

// initExec runs init's go commands (scaffold.InitOptions.Exec); nil runs
// them for real. The CLI tests replace it so init runs offline.
var initExec scaffold.CommandRunner

// reportRunErr prints a runner error and returns its exit code. An exit-75
// error goes through runner.Logf (runner.Stderr, `github-yaml: ` prefix,
// the log mutex) with no command prefix, so its `stopped mid-way` or `state
// locked by another run` line reads the same from every command. In summary
// mode (logMode runner.LogSummary) any other error prints one line per
// joined part (plan-all joins every stack's), each its runner.SummaryLine,
// so an error that did not go through the runner's stack wrapping still
// prints no OpenTofu output or quoted value. A temporary part (a held lock,
// an interrupted apply) keeps its engine-built text; a validate failure
// prints its problem count and each problem's file:path.
func reportRunErr(stderr io.Writer, prefix string, err error, logMode string) int {
	code := exitCodeFor(err)
	if code == exitTempFail {
		runner.Logf("%s", err)
		return code
	}
	if prefix != "" {
		prefix += ": "
	}
	if logMode != runner.LogSummary {
		fmt.Fprintln(stderr, prefix+err.Error())
		return code
	}
	parts := []error{err}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		parts = j.Unwrap()
	}
	for _, p := range parts {
		if onlyTemp(p) { // engine-built text, its runbook pointer kept
			fmt.Fprintln(stderr, prefix+p.Error())
			continue
		}
		var ve *runner.ValidateError
		if errors.As(p, &ve) { // count and file:path, no message
			fmt.Fprintln(stderr, prefix+ve.Summary())
			continue
		}
		fmt.Fprintln(stderr, prefix+runner.SummaryLine(p.Error()))
	}
	return code
}

// plansUsage is the usage of `plans`.
const plansUsage = "usage: github-yaml plans pack|unpack\n" +
	"  plans pack --out FILE [--dir D] [--secrets op|env]\n" +
	"  plans unpack --in FILE --digest HEX [--dir D] [--secrets op|env]"

// cmdPlans is `plans pack` and `plans unpack`: seal the plan job's .plans/
// into one file with the state key (runner.PackPlans), and restore it in
// the apply job after checking the plan digest (runner.UnpackPlans). A
// refusal (no or a wrong state key, a damaged bundle, another digest) exits
// 1; a usage error 2.
func cmdPlans(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && isHelpArg(args[0]) {
		fmt.Fprintln(stdout, plansUsage)
		return 0
	}
	if len(args) == 0 || (args[0] != "pack" && args[0] != "unpack") {
		fmt.Fprintln(stderr, plansUsage)
		return exitError
	}
	sub := args[0]
	name := "plans " + sub
	fl, dir := newFlags(name, stderr)
	secrets := secretsFlag(fl)
	var out, in, digest *string
	if sub == "pack" {
		out = fl.String("out", "", "the bundle file to write")
	} else {
		in = fl.String("in", "", "the bundle file to read")
		digest = fl.String("digest", "", "the approved plan digest, 64 hex (the summary's # digest: trailer)")
	}
	if code, stop := parseFlags(fl, args[1:], stdout); stop {
		return code
	}
	switch {
	case fl.NArg() > 0:
		fmt.Fprintln(stderr, plansUsage)
		return exitError
	case sub == "pack" && *out == "":
		fmt.Fprintln(stderr, name+": --out FILE is required")
		return exitError
	case sub == "unpack" && *in == "":
		fmt.Fprintln(stderr, name+": --in FILE is required")
		return exitError
	case sub == "unpack" && *digest == "":
		fmt.Fprintln(stderr, name+": --digest HEX is required")
		return exitError
	}
	cfg, done, code := inOp(name, *dir, *secrets, stderr)
	if done {
		return code
	}
	key, err := runner.ParseStateKey(os.Getenv(runner.EnvStateKey))
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", name, runner.EnvStateKey, err)
		return exitFindings
	}
	if sub == "pack" {
		err = packPlansTo(cfg.Dir, key, *out)
	} else {
		err = unpackPlansFrom(cfg.Dir, key, *in, *digest)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFindings
	}
	return 0
}

// packPlansTo writes the bundle to path; it removes path when packing fails.
func packPlansTo(dir string, key runner.StateKey, path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("plans pack: %w", err)
	}
	err = runner.PackPlans(dir, key, f)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("plans pack: %w", cerr)
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

// unpackPlansFrom unpacks the bundle at path into dir/.plans.
func unpackPlansFrom(dir string, key runner.StateKey, path, digest string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("plans unpack: %w", err)
	}
	defer f.Close()
	return runner.UnpackPlans(dir, key, f, digest)
}
