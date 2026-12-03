package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/runner"
)

// secretsFlag adds --secrets op|env to a command that runs under op.
func secretsFlag(fl *flag.FlagSet) *string {
	return fl.String("secrets", "", "where credentials come from: "+runner.SecretsOp+" (op run --env-file) or "+
		runner.SecretsEnv+" (the environment); default "+runner.SecretsEnv+" when CI=true and the env file is absent, else "+runner.SecretsOp)
}

// inOp loads the config and makes sure this process runs inside the single
// `op run`, or, when credentials come from the environment (secrets, see
// runner.SecretsFromEnv), that they are there. done is true when this
// process only re-executed itself (code is then the child's exit code) or
// failed. name is also the command whose credentials the environment must
// hold (runner.EnsureInOpFor).
func inOp(name, dir, secrets string, stderr io.Writer) (cfg config.Config, done bool, code int) {
	cfg, err := config.Load(dir)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return cfg, true, exitError
	}
	runner.EngineVersion = version()
	fromEnv, err := runner.SecretsFromEnv(cfg, secrets)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return cfg, true, exitError
	}
	re, err := runner.EnsureInOpFor(cfg, fromEnv, name)
	if re {
		return cfg, true, opExit(name, err, stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return cfg, true, exitError
	}
	return cfg, false, 0
}

// opExit is the exit code after a re-execution under op (runner.ExitCode).
// The child prints its own errors; an *runner.OpRunError (op did not start,
// or failed before the child ran) has no one else to print it.
func opExit(name string, err error, stderr io.Writer) int {
	var oe *runner.OpRunError
	if errors.As(err, &oe) {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
	}
	return runner.ExitCode(err)
}

// Seams: the CLI tests replace them to drive the real command functions.
var (
	runApply             = runner.Apply
	runApplyAll          = runner.ApplyAll
	runRefresh           = runner.Refresh
	runPlanAll           = runner.PlanAll
	runPlan              = runner.Plan
	runStatePush         = runner.StatePush
	runRekey             = runner.Rekey
	runStatePushBaseline = runner.StatePushBaseline
	runUntaint           = runner.Untaint
)

// retryFlags adds --retry-budget, --max-attempts and --lock-timeout and
// returns a parser that refuses negative values.
func retryFlags(fl *flag.FlagSet) func() (runner.Options, error) {
	d := runner.DefaultOptions()
	budget := fl.Duration("retry-budget", d.RetryBudget, "wall-clock time one run may spend waiting out limits (0 = fail fast)")
	attempts := fl.Int("max-attempts", d.MaxAttempts, "attempts per tofu call on transient errors")
	lockTimeout := fl.Duration("lock-timeout", d.LockTimeout, "tofu -lock-timeout (S3 state only; effective with backend.lock: true)")
	return func() (runner.Options, error) {
		switch {
		case *budget < 0:
			return d, errors.New("--retry-budget must not be negative")
		case *attempts < 0:
			return d, errors.New("--max-attempts must not be negative")
		case *lockTimeout < 0:
			return d, errors.New("--lock-timeout must not be negative")
		}
		d.RetryBudget, d.MaxAttempts, d.LockTimeout = *budget, *attempts, *lockTimeout
		return d, nil
	}
}

// stackFlags adds --repo R / --org and returns a parser for them.
func stackFlags(fl *flag.FlagSet) func() (runner.Stack, error) {
	repo := fl.String("repo", "", "repository stack")
	org := fl.Bool("org", false, "organization stack")
	return func() (runner.Stack, error) {
		switch {
		case *repo != "" && *org:
			return runner.Stack{}, errors.New("pass --repo R or --org, not both")
		case *repo != "":
			if err := config.ValidRepoName(*repo); err != nil {
				return runner.Stack{}, err
			}
			return runner.RepoStack(*repo), nil
		case *org:
			return runner.OrgStack(), nil
		}
		return runner.Stack{}, errors.New("pass --repo R or --org")
	}
}

// logFlag adds --log full|summary and returns a parser that refuses any
// other value. The mode of the run is runner.LogMode of the loaded config
// and this value (summary is forced in a public-scope config repo in CI).
func logFlag(fl *flag.FlagSet) func() (string, error) {
	l := fl.String("log", "", "output: "+runner.LogFull+" (default) or "+runner.LogSummary+
		" (stack names, counts and gate results only; forced in a public-scope config repo when CI=true)")
	return func() (string, error) { return *l, runner.CheckLogFlag(*l) }
}

// classifyFlag adds --classify: each stack's summary ends in
// class=safe or class=unsafe(<reasons>) (runner.ClassifyStack). Plans are
// never removed for being unsafe.
func classifyFlag(fl *flag.FlagSet) *bool {
	return fl.Bool("classify", false, "end each stack's summary in class=safe or class=unsafe(<reasons>); keeps every plan")
}

// requireFlag adds --require and returns a parser that accepts only allowed.
func requireFlag(fl *flag.FlagSet, allowed ...string) func() (string, error) {
	req := fl.String("require", "", "gate the plan: "+strings.Join(allowed, "|"))
	return func() (string, error) {
		if *req == "" || slices.Contains(allowed, *req) {
			return *req, nil
		}
		return "", fmt.Errorf("--require must be %s, got %q", strings.Join(allowed, " or "), *req)
	}
}

func cmdPlan(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("plan", stderr)
	secrets := secretsFlag(fl)
	stack := stackFlags(fl)
	retry := retryFlags(fl)
	require := requireFlag(fl, runner.RequireAdoptClean, runner.RequireNoChanges, runner.RequireCreatesRepo)
	logMode := logFlag(fl)
	classify := classifyFlag(fl)
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	s, err := stack()
	if err != nil {
		fmt.Fprintln(stderr, "plan:", err)
		return exitError
	}
	logArg, err := logMode()
	if err != nil {
		fmt.Fprintln(stderr, "plan:", err)
		return exitError
	}
	opt, err := retry()
	if err != nil {
		fmt.Fprintln(stderr, "plan:", err)
		return exitError
	}
	if opt.Require, err = require(); err != nil {
		fmt.Fprintln(stderr, "plan:", err)
		return exitError
	}
	opt.Classify = *classify
	cfg, done, code := inOp("plan", *dir, *secrets, stderr)
	if done {
		return code
	}
	opt.Log = runner.LogMode(cfg, logArg)
	runner.Stderr = stderr
	res, err := runPlan(cfg, s, opt)
	if printWarnings(stderr, "", res, opt.Log) {
		printVisibilityToken(stderr, 1)
	}
	var ge *runner.GateError
	if err != nil && !errors.As(err, &ge) {
		return reportRunErr(stderr, "", err, opt.Log)
	}
	// A failed gate still shows what was planned (its plan file is gone).
	if opt.Log != runner.LogSummary {
		fmt.Fprint(stdout, res.Text)
	}
	printResult(stdout, runner.StackName(s), res, opt.Log)
	if err != nil {
		return reportRunErr(stderr, "", err, opt.Log)
	}
	return 0
}

// cmdRefresh plans a refresh-only run of one stack into its plan file (the
// recovery for an object re-created on GitHub); the normal owner-go apply
// applies it. It runs under the one op run, like plan.
func cmdRefresh(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("refresh", stderr)
	secrets := secretsFlag(fl)
	stack := stackFlags(fl)
	retry := retryFlags(fl)
	logMode := logFlag(fl)
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	s, err := stack()
	if err != nil {
		fmt.Fprintln(stderr, "refresh:", err)
		return exitError
	}
	logArg, err := logMode()
	if err != nil {
		fmt.Fprintln(stderr, "refresh:", err)
		return exitError
	}
	opt, err := retry()
	if err != nil {
		fmt.Fprintln(stderr, "refresh:", err)
		return exitError
	}
	cfg, done, code := inOp("refresh", *dir, *secrets, stderr)
	if done {
		return code
	}
	opt.Log = runner.LogMode(cfg, logArg)
	runner.Stderr = stderr
	res, err := runRefresh(cfg, s, opt)
	for _, w := range res.Warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	if err != nil {
		return reportRunErr(stderr, "", err, opt.Log)
	}
	if opt.Log != runner.LogSummary {
		fmt.Fprint(stdout, res.Text)
	}
	fmt.Fprintf(stdout, "%s: %s\n", runner.StackName(s), res.Summary)
	return 0
}

// printWarnings prints a stack's warnings to w as `warning: <prefix><text>`,
// then its visibility changes the same way. A visibility change names the
// repository, so in summary mode (logMode runner.LogSummary) it is not
// printed: printWarnings reports whether it held one back, and the caller
// prints printVisibilityToken with the number of such stacks instead.
func printWarnings(w io.Writer, prefix string, res runner.Result, logMode string) (heldBack bool) {
	for _, s := range res.Warnings {
		fmt.Fprintf(w, "warning: %s%s\n", prefix, s)
	}
	if logMode == runner.LogSummary {
		return len(res.VisibilityChanges) > 0
	}
	for _, s := range res.VisibilityChanges {
		fmt.Fprintf(w, "warning: %s%s\n", prefix, s)
	}
	return false
}

// printVisibilityToken prints summary mode's `warning: visibility-change
// (<n> stack(s))` when n stacks plan a visibility change, nothing for 0.
func printVisibilityToken(w io.Writer, n int) {
	if n > 0 {
		fmt.Fprintf(w, "warning: visibility-change (%d stack(s))\n", n)
	}
}

// printResult prints `<name>: <summary>` (with its CREATES REPOSITORY and
// live-not-in-yaml suffixes), adopt-clean or the offending attributes, then
// one `  live, not in YAML: <entry>` line per unmanaged object (stdout only;
// summary.txt keeps one line per stack). In summary mode (logMode
// runner.LogSummary) the per-object lines are replaced by their counts,
// `  not state-only: <n>` and `  live, not in YAML: <n>`, each only when n > 0.
func printResult(w io.Writer, name string, res runner.Result, logMode string) {
	fmt.Fprintf(w, "%s: %s\n", name, res.Summary)
	if res.AdoptClean {
		fmt.Fprintln(w, "adopt-clean")
	}
	if logMode == runner.LogSummary {
		if n := len(res.Offending); n > 0 {
			fmt.Fprintln(w, "  not state-only:", n)
		}
		if n := len(res.Unmanaged); n > 0 {
			fmt.Fprintln(w, "  live, not in YAML:", n)
		}
		return
	}
	for _, o := range res.Offending {
		fmt.Fprintln(w, "  not state-only:", o)
	}
	for _, u := range res.Unmanaged {
		fmt.Fprintln(w, "  live, not in YAML:", u)
	}
}

func cmdApply(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("apply", stderr)
	secrets := secretsFlag(fl)
	stack := stackFlags(fl)
	retry := retryFlags(fl)
	logMode := logFlag(fl)
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	s, err := stack()
	if err != nil {
		fmt.Fprintln(stderr, "apply:", err)
		return exitError
	}
	logArg, err := logMode()
	if err != nil {
		fmt.Fprintln(stderr, "apply:", err)
		return exitError
	}
	opt, err := retry()
	if err != nil {
		fmt.Fprintln(stderr, "apply:", err)
		return exitError
	}
	cfg, done, code := inOp("apply", *dir, *secrets, stderr)
	if done {
		return code
	}
	opt.Log = runner.LogMode(cfg, logArg)
	runner.Stdout, runner.Stderr = stdout, stderr
	if err := runApply(cfg, s, opt); err != nil {
		return reportRunErr(stderr, "apply", err, opt.Log)
	}
	return 0
}

// parseOnly splits plan-all's --only value into stack names: each is org or
// repos/<r> with a valid repository name. given is whether the flag was on
// the command line: absent it is no filter, while an empty value is an
// error, so a caller whose list came out empty does not plan every stack.
func parseOnly(v string, given bool) ([]string, error) {
	if !given {
		return nil, nil
	}
	if v == "" {
		return nil, errors.New("--only is empty; name at least one stack (repos/<repo> or org), or leave the flag out to plan every stack")
	}
	var out []string
	for _, n := range strings.Split(v, ",") {
		if n != "org" {
			r, ok := strings.CutPrefix(n, "repos/")
			if !ok || config.ValidRepoName(r) != nil {
				return nil, fmt.Errorf("--only: %q is not a stack name (repos/<repo> or org)", n)
			}
		}
		out = append(out, n)
	}
	return out, nil
}

func cmdPlanAll(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("plan-all", stderr)
	secrets := secretsFlag(fl)
	jobs := fl.Int("jobs", 4, "repo stacks planned at once")
	retry := retryFlags(fl)
	require := requireFlag(fl, runner.RequireAdoptClean, runner.RequireNoChanges)
	logMode := logFlag(fl)
	classify := classifyFlag(fl)
	only := fl.String("only", "", "plan only these stacks: comma-separated repos/<r> or org")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	logArg, err := logMode()
	if err != nil {
		fmt.Fprintln(stderr, "plan-all:", err)
		return exitError
	}
	onlyGiven := false
	fl.Visit(func(f *flag.Flag) { onlyGiven = onlyGiven || f.Name == "only" })
	onlyStacks, err := parseOnly(*only, onlyGiven)
	if err != nil {
		fmt.Fprintln(stderr, "plan-all:", err)
		return exitError
	}
	if *jobs < 1 {
		fmt.Fprintln(stderr, "plan-all: --jobs must be at least 1")
		return exitError
	}
	opt, err := retry()
	if err != nil {
		fmt.Fprintln(stderr, "plan-all:", err)
		return exitError
	}
	if opt.Require, err = require(); err != nil {
		fmt.Fprintln(stderr, "plan-all:", err)
		return exitError
	}
	opt.Classify = *classify
	opt.Only = onlyStacks
	cfg, done, code := inOp("plan-all", *dir, *secrets, stderr)
	if done {
		return code
	}
	opt.Log = runner.LogMode(cfg, logArg)
	runner.Stdout, runner.Stderr = stdout, stderr
	results, err := runPlanAll(cfg, *jobs, opt)
	visibility := 0 // stacks with a visibility change held back in summary mode
	if stacks, serr := runner.Stacks(cfg); serr == nil {
		for _, s := range stacks {
			if res, ok := results[s]; ok {
				if printWarnings(stderr, runner.StackName(s)+": ", res, opt.Log) {
					visibility++
				}
				printResult(stdout, runner.StackName(s), res, opt.Log)
			}
		}
	}
	printVisibilityToken(stderr, visibility)
	if err != nil {
		return reportRunErr(stderr, "", err, opt.Log)
	}
	return 0
}

func cmdApplyAll(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("apply-all", stderr)
	secrets := secretsFlag(fl)
	retry := retryFlags(fl)
	logMode := logFlag(fl)
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	opt, err := retry()
	if err != nil {
		fmt.Fprintln(stderr, "apply-all:", err)
		return exitError
	}
	logArg, err := logMode()
	if err != nil {
		fmt.Fprintln(stderr, "apply-all:", err)
		return exitError
	}
	cfg, done, code := inOp("apply-all", *dir, *secrets, stderr)
	if done {
		return code
	}
	opt.Log = runner.LogMode(cfg, logArg)
	runner.Stdout, runner.Stderr = stdout, stderr
	if err := runApplyAll(cfg, opt); err != nil {
		return reportRunErr(stderr, "", err, opt.Log)
	}
	return 0
}

func cmdRename(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("rename", stderr)
	secrets := secretsFlag(fl)
	from := fl.String("from", "", "current repository name")
	to := fl.String("to", "", "new repository name")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if *from == "" || *to == "" {
		fmt.Fprintln(stderr, "rename: --from A and --to B are required")
		return exitError
	}
	for _, n := range []string{*from, *to} {
		if err := config.ValidRepoName(n); err != nil {
			fmt.Fprintln(stderr, "rename:", err)
			return exitError
		}
	}
	cfg, done, code := inOp("rename", *dir, *secrets, stderr)
	if done {
		return code
	}
	runner.Stdout, runner.Stderr = stdout, stderr
	if err := runner.Rename(cfg, *from, *to); err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	return 0
}

func cmdForget(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("forget", stderr)
	secrets := secretsFlag(fl)
	repo := fl.String("repo", "", "repository that left this owner or this config repo's visibility scope")
	reason := fl.String("reason", "", "transferred | other | moved (visibility flipped out of repos.visibility)")
	loc := fl.String("new-location", "", "owner/repo it moved to")
	taintedNoID := fl.Bool("tainted-no-id", false, "accept a state whose repository is tainted with no repository ID (GitHub created it, but the apply failed before its ID was recorded): only the name's 404 is checked, and a token that cannot see a private repository also gets 404; not for --reason moved")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if *repo == "" || !slices.Contains(runner.ForgetReasons, *reason) {
		fmt.Fprintln(stderr, "forget: --repo R and --reason "+strings.Join(runner.ForgetReasons, "|")+" are required")
		return exitError
	}
	if err := config.ValidRepoName(*repo); err != nil {
		fmt.Fprintln(stderr, "forget:", err)
		return exitError
	}
	cfg, done, code := inOp("forget", *dir, *secrets, stderr)
	if done {
		return code
	}
	runner.Stdout, runner.Stderr = stdout, stderr
	if err := runner.Forget(cfg, *repo, *reason, *loc, *taintedNoID); err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	return 0
}

// cmdUntaint is `untaint --repo R`: clear the taint a create that failed
// part-way left on github_repository.this (runner.Untaint). A refusal is
// reported like forget's: the error on stderr, exit 2 (exitError).
func cmdUntaint(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("untaint", stderr)
	secrets := secretsFlag(fl)
	repo := fl.String("repo", "", "repository whose github_repository.this is tainted after a create that failed part-way; GitHub must show it under this owner")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if *repo == "" {
		fmt.Fprintln(stderr, "untaint: --repo R is required")
		return exitError
	}
	if err := config.ValidRepoName(*repo); err != nil {
		fmt.Fprintln(stderr, "untaint:", err)
		return exitError
	}
	cfg, done, code := inOp("untaint", *dir, *secrets, stderr)
	if done {
		return code
	}
	runner.Stdout, runner.Stderr = stdout, stderr
	id, err := runUntaint(cfg, *repo)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	fmt.Fprintf(stdout, "untaint: %s: github_repository.this is no longer tainted (GitHub repository %d); run plan --repo %s next\n",
		runner.StackName(runner.RepoStack(*repo)), id, *repo)
	return 0
}

// cmdState is `state push`: commit and push what a failed run left in the
// git state clone (.state/), without planning or applying. With
// --baseline-only it pushes only the unsupported baseline commits a public
// config repo's run left (runner.StatePushBaseline).
func cmdState(args []string, stdout, stderr io.Writer) int {
	const stateUsage = "usage: github-yaml state push [--baseline-only] [--dir D] [--secrets op|env]"
	if len(args) == 1 && isHelpArg(args[0]) {
		fmt.Fprintln(stdout, stateUsage)
		return 0
	}
	if len(args) == 0 || args[0] != "push" {
		fmt.Fprintln(stderr, stateUsage)
		return exitError
	}
	fl, dir := newFlags("state push", stderr)
	secrets := secretsFlag(fl)
	baselineOnly := fl.Bool("baseline-only", false, "push only the unsupported baseline (repos.visibility public); refuse when the state clone holds anything else")
	if code, stop := parseFlags(fl, args[1:], stdout); stop {
		return code
	}
	cfg, done, code := inOp("state push", *dir, *secrets, stderr)
	if done {
		return code
	}
	runner.Stdout, runner.Stderr = stdout, stderr
	push := runStatePush
	if *baselineOnly {
		push = runStatePushBaseline
	}
	if err := push(cfg); err != nil {
		fmt.Fprintln(stderr, "state push:", err)
		return exitError
	}
	return 0
}

// cmdRekey is `rekey`: rewrite every state file with
// GITHUB_YAML_STATE_KEY_NEXT (runner.Rekey). It prints only
// `rekeyed=<n> failed=<n>`, never a stack name, and exits 1 when any file
// failed.
func cmdRekey(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("rekey", stderr)
	secrets := secretsFlag(fl)
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if fl.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: github-yaml rekey [--dir D] [--secrets op|env]")
		return exitError
	}
	cfg, done, code := inOp("rekey", *dir, *secrets, stderr)
	if done {
		return code
	}
	runner.Stdout, runner.Stderr = stdout, stderr
	res, err := runRekey(cfg)
	fmt.Fprintf(stdout, "rekeyed=%d failed=%d\n", res.Rekeyed, res.Failed)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	if res.Failed > 0 {
		return exitFindings
	}
	return 0
}
