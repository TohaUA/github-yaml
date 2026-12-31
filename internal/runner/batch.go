package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// SummaryFile is plan-all's summary, relative to the config dir.
var SummaryFile = filepath.Join(".plans", "summary.txt")

// Stacks lists every stack of the config: repo stacks sorted by name, then
// the org stack for an organization.
func Stacks(cfg config.Config) ([]Stack, error) {
	entries, err := os.ReadDir(filepath.Join(cfg.Dir, "repos"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var out []Stack
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() {
			out = append(out, RepoStack(n))
		}
	}
	slices.SortFunc(out, func(a, b Stack) int { return strings.Compare(a.Repo, b.Repo) })
	if cfg.Kind == "org" {
		out = append(out, OrgStack())
	}
	return out, nil
}

// onlyStacks keeps the stacks of all whose StackName is in only, in all's
// order; an empty only keeps all. A name with no stack is an error.
func onlyStacks(cfg config.Config, all []Stack, only []string) ([]Stack, error) {
	if len(only) == 0 {
		return all, nil
	}
	known := map[string]bool{}
	for _, s := range all {
		known[StackName(s)] = true
	}
	for _, n := range only {
		if known[n] {
			continue
		}
		if n == "org" {
			return nil, fmt.Errorf("--only: org has no stack in a %s config", cfg.Kind)
		}
		return nil, fmt.Errorf("--only: %s has no %s.yaml", n, n)
	}
	var out []Stack
	for _, s := range all {
		if slices.Contains(only, StackName(s)) {
			out = append(out, s)
		}
	}
	return out, nil
}

// PlanAll plans every repo stack, at most jobs at a time, then the org
// stack, and writes .plans/summary.txt (`<stack>: <summary line>` or
// `<stack>: error: …`). Validation and preflight run once, for all stacks,
// before any Terraform call. Per-stack errors are joined; the other stacks
// are still planned. It first removes the plans and the summary of any
// earlier run, so a plan-all that fails leaves nothing for apply-all.
//
// The first repo stack is planned alone, so the provider is installed into
// the plugin cache once; then the pool plans the rest. One budget, client and
// gate pair serve every job. Below the stack lines the summary carries
// `# retries: <n>, waited: <d>` (also printed to Stdout as `retries: <n>,
// waited: <d>`, below the run's phase times and API budget use: phases.go)
// and ends with the trailer `# digest: sha256:<64hex>`:
// PlanDigest of the summary, of .plans/changes.txt (every planned stack's
// ChangeLines, sorted; written first) and, in git mode, of the state blobs.
//
// With opt.Only, only the named stacks are planned, preflighted and listed
// in the summary and changes.txt; validateTree still checks the whole tree,
// and a name with no stack fails before any request (onlyStacks).
//
// With opt.Require (adopt-clean or no-changes), every planned stack is then
// gated (CheckRequire): a stack that fails has its plan removed, its summary
// line is `<stack>: error: gate <req> failed: <reason>` (so apply-all refuses
// the batch) and the same text goes to Stderr; the passing stacks keep their
// plans. Under no-changes a token expiring within 14 days fails the run too
// (Failed holds "token"), with no summary line or plan touched. When the only
// failures are gates, the error is *GateError; otherwise the stack errors,
// joined with the *GateError when a gate failed too.
// A token expiring within 30 days adds `# warning: …` above `# retries:`.
//
// In state mode git, an orphaned repo state (checkOrphans: resources in
// repos/<name>.tfstate, no repos/<name>.yaml) fails the run after prepare,
// before any stack is planned and whatever opt.Only names.
func PlanAll(cfg config.Config, jobs int, opt Options) (map[Stack]Result, error) {
	if err := checkRequireValue(opt.Require, false); err != nil {
		return nil, err
	}
	if err := removeStalePlans(cfg.Dir); err != nil {
		return nil, err
	}
	if jobs < 1 {
		jobs = 1
	}
	stacks, err := Stacks(cfg)
	if err != nil {
		return nil, err
	}
	if stacks, err = onlyStacks(cfg, stacks, opt.Only); err != nil {
		return nil, err
	}
	if err := validateTree(cfg); err != nil {
		return nil, err
	}
	gh, budget, err := invocationClient(opt)
	if err != nil {
		return nil, err
	}
	spent := startBudgetUse(cfg, gh, opt)
	pre := &meter{current: phasePreflight, since: now()}
	warns, err := preflight(ghapi.WithUsage(context.Background(), &pre.api), gh, cfg, stacks)
	pre.enter(phaseOther)
	if err != nil {
		return nil, err
	}
	e, err := prepare(cfg, opt, gh, budget)
	if err != nil {
		return nil, err
	}
	// Whatever --only names: an orphaned state is the whole tree's problem.
	if err := e.checkOrphans(""); err != nil {
		return nil, err
	}
	for _, w := range warns {
		fmt.Fprintln(Stderr, "warning:", w)
	}

	results := map[Stack]Result{}
	errs := map[Stack]error{}
	blobs := map[string]string{}
	var mu sync.Mutex
	run := func(s Stack) {
		var log bytes.Buffer
		res, err := e.planStack(s, &log)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs[s] = wrapStackErr(s, err, &log, opt.summary())
			return
		}
		results[s] = res
		blobs[StackName(s)] = res.stateBlob
	}

	var repos []Stack
	for _, s := range stacks {
		if s.Kind == "repo" {
			repos = append(repos, s)
		}
	}
	if len(repos) > 0 {
		run(repos[0])
		repos = repos[1:]
	}
	sem := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	for _, s := range repos {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			run(s)
		}()
	}
	wg.Wait()
	for _, s := range stacks {
		if s.Kind == "org" {
			run(s)
		}
	}

	var sum strings.Builder
	var all []error
	var failed []string
	for _, s := range stacks {
		err := errs[s]
		entry := summaryEntry(s, results[s], err)
		if err != nil {
			all = append(all, err)
		} else if ok, reason := CheckRequire(opt.Require, results[s]); !ok {
			ge := &stackGateError{require: opt.Require, reason: reason}
			logStackGate(s, ge)
			removePlanFiles(e.dir, s)
			entry = StackName(s) + ": error: " + ge.Error()
			failed = append(failed, StackName(s))
		}
		sum.WriteString(entry + "\n")
	}
	exp, known := gh.TokenExpiry()
	if date, bad := expiryGate(opt.Require, exp, known); bad {
		logExpiryGate(date)
		failed = append(failed, "token")
	}
	if known && exp.Sub(now()) < tokenWarnWithin {
		sum.WriteString(fmt.Sprintf("# warning: the GitHub token expires on %s (within 30 days)\n", exp.UTC().Format("2006-01-02")))
	}
	retries, waited := budget.Stats()
	stats := fmt.Sprintf("retries: %d, waited: %s", retries, waited.Round(time.Second))
	sum.WriteString("# " + stats + "\n")
	if err := os.MkdirAll(filepath.Join(e.dir, ".plans"), 0o755); err != nil {
		return results, err
	}
	var lines []string
	for _, res := range results {
		lines = append(lines, res.ChangeLines...)
	}
	sort.Strings(lines)
	var changes strings.Builder
	for _, l := range lines {
		changes.WriteString(l + "\n")
	}
	if err := os.WriteFile(filepath.Join(e.dir, ChangesFile), []byte(changes.String()), 0o644); err != nil {
		return results, err
	}
	// The digest binds the state blobs only where plan-all records them
	// (git mode, StateBlobsFile).
	var digestBlobs map[string]string
	if e.store != nil {
		digestBlobs = blobs
	}
	digest := "sha256:" + PlanDigest([]byte(sum.String()), []byte(changes.String()), digestBlobs)
	sum.WriteString(digestTrailerPrefix + digest + "\n")
	if err := os.WriteFile(filepath.Join(e.dir, SummaryFile), []byte(sum.String()), 0o644); err != nil {
		return results, err
	}
	if e.store != nil {
		if err := writeStateBlobs(e.dir, blobs); err != nil {
			return results, err
		}
	}
	fmt.Fprintln(stdWriter{}, e.phaseTotals(pre, stacks, jobs))
	fmt.Fprintln(stdWriter{}, spent.line())
	fmt.Fprintln(stdWriter{}, stats)
	// The same digest as the summary.txt trailer, for comparing with a
	// workflow's approve_digest without opening the file.
	fmt.Fprintln(stdWriter{}, "digest: "+digest)
	// A failed gate is joined with the stacks' errors, never dropped: the
	// CLI exits 1 on it even when every stack error is temporary.
	if len(failed) > 0 {
		if len(all) == 0 {
			return results, &GateError{Require: opt.Require, Failed: failed}
		}
		all = append(all, &GateError{Require: opt.Require, Failed: failed})
	}
	return results, errors.Join(all...)
}

// removeStalePlans deletes .plans/summary.txt, .plans/changes.txt,
// .plans/state-blobs.json, every *.tfplan under .plans/ and its
// NoChangesFile record, every UnmanageFile record (and a v0.4
// .unmanage-labels one) and every saved API diff (.plans/api/), and
// nothing else: .plans/imports/ must
// survive, because a saved plan re-reads its imports file at apply. A missing
// .plans/ is not an error.
func removeStalePlans(dir string) error {
	plans := filepath.Join(dir, ".plans")
	summary := filepath.Join(dir, SummaryFile)
	changes := filepath.Join(dir, ChangesFile)
	blobs := filepath.Join(dir, StateBlobsFile)
	api := filepath.Join(plans, "api") + string(filepath.Separator)
	err := filepath.WalkDir(plans, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || (p != summary && p != changes && p != blobs && !strings.HasSuffix(p, ".tfplan") && !strings.HasSuffix(p, ".tfplan.nochanges") && !strings.HasSuffix(p, ".unmanage") && !strings.HasSuffix(p, ".unmanage-labels") && !strings.HasPrefix(p, api)) {
			return nil
		}
		return os.Remove(p)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// summaryEntry is a stack's line in summary.txt: `<stack>: <summary line>`
// or `<stack>: error: <first line of err>`.
func summaryEntry(s Stack, res Result, err error) string {
	if err != nil {
		first, _, _ := strings.Cut(err.Error(), "\n")
		return fmt.Sprintf("%s: error: %s", StackName(s), first)
	}
	return fmt.Sprintf("%s: %s", StackName(s), res.Summary)
}

// updateSummary replaces s's line in the config dir's summary.txt with
// entry, or adds it after the stack lines when plan-all did not list s. The
// `#` comment lines stay at the end, except the `# digest:` trailer, which
// it drops: after a single-stack plan, changes.txt and state-blobs.json no
// longer describe the whole tree, so no digest would be honest (run plan-all
// again for one). Without a summary (no plan-all yet) it does nothing.
func updateSummary(dir string, s Stack, entry string) error {
	path := filepath.Join(dir, SummaryFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	prefix := StackName(s) + ": "
	var lines, comments []string
	found := false
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		switch {
		case l == "", strings.HasPrefix(l, digestTrailerPrefix):
		case strings.HasPrefix(l, "#"):
			comments = append(comments, l)
		case strings.HasPrefix(l, prefix):
			lines, found = append(lines, entry), true
		default:
			lines = append(lines, l)
		}
	}
	if !found {
		lines = append(lines, entry)
	}
	var out strings.Builder
	for _, l := range append(lines, comments...) {
		out.WriteString(l + "\n")
	}
	return os.WriteFile(path, []byte(out.String()), 0o644)
}

// ApplyAll applies, one at a time, every stack plan-all attempted whose saved
// plan has changes: the org stack first, then the repo stacks. Repo stacks
// reference the teams, settings and Actions policy the org stack manages; a
// team the org deletes in the same run is safe, because
// the repo's collaborators update reconciles against the live team list
// (provider v6.13.0 updateTeamCollaborators). The summary only
// says which stacks were attempted and whether one failed; whether a stack
// has changes is read from its plan file (`terraform show` under the stack's
// own environment), so a later single-stack plan is never missed. It refuses
// when the summary is missing or records an error, or when an attempted
// stack has no saved plan. Lines that start with `#` or whitespace are not
// stacks. An apply interrupted after writes began returns
// *ApplyInterruptedError with Batch set.
//
// In git mode it first refuses the batch when any stack's state file differs
// from the one plan-all read (`state moved since plan`), and it commits and
// pushes the state files of every stack it started applying once, in a
// defer, on success and on failure.
func ApplyAll(cfg config.Config, opt Options) (err error) {
	b, err := os.ReadFile(filepath.Join(cfg.Dir, SummaryFile))
	if err != nil {
		return fmt.Errorf("apply-all: %w; run plan-all first", err)
	}
	var repos, org []Stack
	// Split, not bufio.Scanner: a line over the scanner's 64 KiB limit (a
	// long error) would end the scan early and hide the lines after it.
	for _, t := range strings.Split(string(b), "\n") {
		t = strings.TrimSuffix(t, "\r")
		if t == "" || strings.HasPrefix(t, "#") || strings.TrimLeft(t, " \t") != t {
			continue
		}
		name, line, ok := strings.Cut(t, ": ")
		if !ok {
			continue
		}
		if strings.HasPrefix(line, "error:") {
			return fmt.Errorf("apply-all: the last plan of %s failed; fix it and plan it again", name)
		}
		if r, ok := strings.CutPrefix(name, "repos/"); ok {
			repos = append(repos, RepoStack(r))
		} else if name == "org" {
			org = append(org, OrgStack())
		} else {
			return fmt.Errorf("apply-all: unknown stack %q in %s", name, SummaryFile)
		}
	}
	attempted := append(org, repos...)
	if len(attempted) == 0 {
		return nil
	}
	for _, s := range attempted {
		if err := checkStack(cfg, s); err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(cfg.Dir, PlanFile(s))); err != nil {
			return fmt.Errorf("apply-all: %s: no saved plan at %s; run plan-all again", StackName(s), PlanFile(s))
		}
		if s.Kind == "repo" {
			if _, err := os.Stat(filepath.Join(cfg.Dir, APIFile(s))); err != nil {
				return fmt.Errorf("apply-all: %s: no saved API diff at %s; run plan-all again", StackName(s), APIFile(s))
			}
		}
	}
	e, err := prepare(cfg, opt, nil, ghapi.NewBudget(opt.RetryBudget))
	if err != nil {
		return err
	}
	var started []Stack
	defer func() { e.commitState(&err, started) }()
	// Decide every stack before applying any; the API step's writer is
	// built before the first apply when any diff has changes.
	var todo []Stack
	api := false
	for _, s := range attempted {
		changed, apiChanged, err := e.planHasChanges(s)
		if err != nil {
			return fmt.Errorf("apply-all: %w", err)
		}
		if changed {
			todo = append(todo, s)
		}
		api = api || apiChanged
	}
	if api {
		if _, err := e.apiClient(); err != nil {
			return fmt.Errorf("apply-all: %w", err)
		}
	}
	if e.store != nil {
		blobs, err := readStateBlobs(e.dir)
		if err != nil {
			return fmt.Errorf("apply-all: %w", err)
		}
		for _, s := range todo {
			if err := e.checkStateBlob(s, blobs); err != nil {
				return err
			}
		}
	}
	for _, s := range todo {
		fmt.Fprintf(stdWriter{}, "== apply %s\n", StackName(s))
		started = append(started, s)
		if err := e.apply(s); err != nil {
			var ai *ApplyInterruptedError
			if errors.As(err, &ai) {
				ai.Batch = true
			}
			return err
		}
	}
	return nil
}

// planHasChanges reports whether the stack has anything to apply: a stack
// whose saved API diff holds a change (api true: a repo stack's, or the org
// stack's OIDC inclusion list) has, also when its OpenTofu plan says "No
// changes.", without asking
// OpenTofu; a stack whose NoChangesFile records its plan file's hash has
// not, also without asking OpenTofu (an init and a show per stack made a
// one-stack apply of a large config take minutes); otherwise it inits the
// stack and reads its saved plan with `tofu show`: false only for "No
// changes.", so an outputs-only plan is applied.
func (e *engine) planHasChanges(s Stack) (changed, api bool, err error) {
	d, _, err := e.stackAPIDiff(s)
	if err != nil {
		return false, false, err
	}
	if d.HasChanges() {
		return true, true, nil
	}
	dd, pf := e.dataDir(s), e.planFile(s)
	if recordedNoChanges(e.noChangesFile(s), pf) {
		return false, false, nil
	}
	var log bytes.Buffer
	chdir, err := e.planRoot(s)
	if err != nil {
		return false, false, wrapStackErr(s, err, &log, e.opt.summary())
	}
	if err := e.retryStack(s, "init", func() (string, error) {
		return e.tfCall(StackName(s), chdir, dd, &log, &log, e.initArgs(e.key(s))...)
	}); err != nil {
		return false, false, wrapStackErr(s, err, &log, e.opt.summary())
	}
	text, err := e.tfOut(chdir, dd, &log, "show", "-no-color", pf)
	if err != nil {
		return false, false, wrapStackErr(s, err, &log, e.opt.summary())
	}
	return summaryLine(string(text)) != "No changes.", false, nil
}
