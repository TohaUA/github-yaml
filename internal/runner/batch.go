package runner

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/TohaUA/github-yaml/internal/config"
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

// PlanAll plans every repo stack, at most jobs at a time, then the org
// stack, and writes .plans/summary.txt (`<stack>: <summary line>` or
// `<stack>: error: …`). Validation and preflight run once, for all stacks,
// before any Terraform call. Per-stack errors are joined; the other stacks
// are still planned.
func PlanAll(cfg config.Config, jobs int) (map[Stack]Result, error) {
	if jobs < 1 {
		jobs = 1
	}
	stacks, err := Stacks(cfg)
	if err != nil {
		return nil, err
	}
	if err := validateTree(cfg); err != nil {
		return nil, err
	}
	warns, err := preflightEnv(cfg, stacks)
	if err != nil {
		return nil, err
	}
	e, err := prepare(cfg)
	if err != nil {
		return nil, err
	}
	for _, w := range warns {
		fmt.Fprintln(Stderr, "warning:", w)
	}

	results := map[Stack]Result{}
	errs := map[Stack]error{}
	var mu sync.Mutex
	run := func(s Stack) {
		var log bytes.Buffer
		res, err := e.planStack(s, &log)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs[s] = wrapStackErr(s, err, &log)
			return
		}
		results[s] = res
	}

	sem := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	for _, s := range stacks {
		if s.Kind != "repo" {
			continue
		}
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
	for _, s := range stacks {
		if err, ok := errs[s]; ok {
			first, _, _ := strings.Cut(err.Error(), "\n")
			fmt.Fprintf(&sum, "%s: error: %s\n", StackName(s), first)
			all = append(all, err)
			continue
		}
		fmt.Fprintf(&sum, "%s: %s\n", StackName(s), results[s].Summary)
	}
	if err := os.MkdirAll(filepath.Join(e.dir, ".plans"), 0o755); err != nil {
		return results, err
	}
	if err := os.WriteFile(filepath.Join(e.dir, SummaryFile), []byte(sum.String()), 0o644); err != nil {
		return results, err
	}
	return results, errors.Join(all...)
}

// ApplyAll applies, one at a time, every saved plan that plan-all's summary
// does not mark `No changes.`: repo stacks first, the org stack last. It
// refuses when the summary is missing or records an error.
func ApplyAll(cfg config.Config) error {
	b, err := os.ReadFile(filepath.Join(cfg.Dir, SummaryFile))
	if err != nil {
		return fmt.Errorf("apply-all: %w; run plan-all first", err)
	}
	var repos, org []Stack
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		name, line, ok := strings.Cut(sc.Text(), ": ")
		if !ok {
			continue
		}
		if strings.HasPrefix(line, "error:") {
			return fmt.Errorf("apply-all: plan-all failed for %s; fix it and run plan-all again", name)
		}
		if line == "No changes." {
			continue
		}
		if r, ok := strings.CutPrefix(name, "repos/"); ok {
			repos = append(repos, RepoStack(r))
		} else if name == "org" {
			org = append(org, OrgStack())
		} else {
			return fmt.Errorf("apply-all: unknown stack %q in %s", name, SummaryFile)
		}
	}
	todo := append(repos, org...)
	if len(todo) == 0 {
		return nil
	}
	for _, s := range todo {
		if err := checkStack(cfg, s); err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(cfg.Dir, PlanFile(s))); err != nil {
			return fmt.Errorf("apply-all: %s: no saved plan at %s; run plan-all again", StackName(s), PlanFile(s))
		}
	}
	e, err := prepare(cfg)
	if err != nil {
		return err
	}
	for _, s := range todo {
		fmt.Fprintf(Stdout, "== apply %s\n", StackName(s))
		if err := e.apply(s); err != nil {
			return err
		}
	}
	return nil
}
