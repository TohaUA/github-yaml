package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/TohaUA/github-yaml/internal/apistep"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/repofile"
)

// The API step (internal/apistep, design §3): a repo stack's `community`
// settings, which provider 6.13.0 has no resource for, are planned next to
// the stack's .tfplan into APIFile and applied after the OpenTofu apply.
// Every repo stack's plan writes the file, empty when nothing differs, and
// apply refuses a repo stack without it, like the .tfplan.

// APIFile is where plan saves a repo stack's API diff, relative to the config
// dir.
func APIFile(s Stack) string { return filepath.Join(".plans", "api", "repos", s.Repo+".json") }

func (e *engine) apiFile(s Stack) string { return filepath.Join(e.dir, APIFile(s)) }

// removePlanFiles removes everything a stack's plan saved for apply: the
// .tfplan, the UnmanageFile record (and a v0.4 .unmanage-labels one) and,
// for a repo stack, the API diff. Missing files are fine.
func removePlanFiles(dir string, s Stack) {
	_ = os.Remove(filepath.Join(dir, PlanFile(s)))
	_ = os.Remove(filepath.Join(dir, NoChangesFile(s)))
	if s.Kind == "repo" {
		_ = os.Remove(filepath.Join(dir, UnmanageFile(s)))
		_ = os.Remove(filepath.Join(dir, legacyUnmanageLabelsFile(s)))
		_ = os.Remove(filepath.Join(dir, APIFile(s)))
	}
}

// planAPI plans the stack's API step after its .tfplan (pf) is written and
// shown: the effective community settings (repofile.Community) against
// live GitHub on the invocation's client, or every managed key as a change
// when the plan creates the repository. It saves the diff with pf's hash,
// sets res.APIChanges (`community.<key>`, never a value) and appends
// ` api-changes=<n>` to the summary when n > 0 and one line per change to
// the plan text (which --log summary never prints). It returns the diff it
// saved.
func (e *engine) planAPI(s Stack, res *Result, pf string) (apistep.Diff, error) {
	want, managed, err := repofile.Community(e.dir, s.Repo)
	if err != nil {
		return apistep.Diff{}, err
	}
	d := apistep.Diff{Repo: s.Repo, Changes: []apistep.Change{}}
	switch {
	case !managed:
	case res.CreatesRepo:
		if d, err = apistep.PlanCreate(e.cfg.Owner, s.Repo, want); err != nil {
			return d, err
		}
	default:
		if e.gh == nil {
			return d, errors.New("runner: no GitHub client to plan the API step with")
		}
		if d, err = apistep.Plan(e.opt.ctx(), e.gh, e.cfg.Owner, s.Repo, want); err != nil {
			return d, err
		}
	}
	if d.PlanSHA256, err = apistep.FileSHA256(pf); err != nil {
		return d, err
	}
	if err := apistep.Save(e.apiFile(s), d); err != nil {
		return d, err
	}
	if len(d.Changes) == 0 {
		return d, nil
	}
	var text strings.Builder
	text.WriteString("\nAPI step (applied after OpenTofu):\n")
	for _, ch := range d.Changes {
		res.APIChanges = append(res.APIChanges, "community."+ch.Key)
		live := fmt.Sprint(ch.Live)
		if ch.Live == nil {
			live = "(new repository)"
		}
		fmt.Fprintf(&text, "  ~ community.%s: %s -> %v\n", ch.Key, live, ch.Want)
	}
	res.Text += text.String()
	res.Summary += fmt.Sprintf(" api-changes=%d", len(d.Changes))
	res.AdoptClean = false
	return d, nil
}

// loadAPIDiff reads a repo stack's saved API diff; a missing one is the
// same refusal as a missing .tfplan.
func (e *engine) loadAPIDiff(s Stack) (apistep.Diff, error) {
	d, err := apistep.Load(e.apiFile(s))
	if errors.Is(err, fs.ErrNotExist) {
		return d, fmt.Errorf("%s: no saved API diff at %s; run plan first", StackName(s), APIFile(s))
	}
	if err != nil {
		return d, stackErr(s, err)
	}
	if d.Repo != s.Repo {
		return d, fmt.Errorf("%s: %s belongs to repos/%s; run plan again", StackName(s), APIFile(s), d.Repo)
	}
	return d, nil
}

// apiClient is the GitHub client the API step writes with, built once from
// the environment (GH_TOKEN, else GITHUB_TOKEN) on the invocation's budget.
// For a user owner it waits on the OpenTofu gate: the provider and the CLI
// share one PAT. An org's writes need a token as well (the provider's
// GitHub App is OpenTofu's only).
func (e *engine) apiClient() (*ghapi.Client, error) {
	if e.apiGH != nil {
		return e.apiGH, nil
	}
	if e.gh != nil {
		e.apiGH = e.gh
		return e.apiGH, nil
	}
	gate := e.tfGate
	if e.cfg.Kind != "user" {
		gate = ghapi.NewGate(e.budget, clockNow, clockSleep, logf)
	}
	c, err := newClient(ghapi.WithClock(clockNow, clockSleep), ghapi.WithGate(gate), ghapi.WithLogger(logf))
	if err != nil {
		return nil, fmt.Errorf("API step: %w (a token that can write the repositories' settings is needed for community changes)", err)
	}
	e.apiGH = c
	return c, nil
}

// applyAPI applies a repo stack's saved API diff after its OpenTofu apply
// (pf still on disk, for the hash check). A failure after a write is an
// *ApplyInterruptedError (exit 75); in full log mode the step's own error is
// logged first. Any other failure is a stack error telling to plan again.
func (e *engine) applyAPI(s Stack, d apistep.Diff, pf string) error {
	if len(d.Changes) == 0 {
		return nil
	}
	c, err := e.apiClient()
	if err != nil {
		return stackErr(s, err)
	}
	err = apistep.Apply(e.opt.ctx(), c, e.cfg.Owner, d, pf)
	if err == nil {
		logf("stack %s: API step applied %d change(s)", StackName(s), len(d.Changes))
		return nil
	}
	if errors.Is(err, apistep.ErrPartial) {
		if !e.opt.summary() {
			logf("stack %s: API step: %v", StackName(s), err)
		}
		return &ApplyInterruptedError{Stack: s, Marker: "the API step"}
	}
	return fmt.Errorf("%s: the OpenTofu apply finished, but the API step failed before writing: %w; run plan again, then apply", StackName(s), err)
}
