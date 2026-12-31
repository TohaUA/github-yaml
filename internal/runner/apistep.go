package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/apistep"
	"github.com/TohaUA/github-yaml/internal/dependabot"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/repofile"
)

// The API step (internal/apistep): a repo stack's `community` settings,
// which provider 6.13.0 has no resource for, and the clearing of custom
// property values the YAML does not set (repoPropertyClears) are planned
// next to the stack's .tfplan into APIFile and applied after the OpenTofu
// apply (docs/reference/config/repo.md#community,
// docs/reference/config/repo.md#custom_properties).
// Every repo stack's plan writes the file, empty when nothing differs, and
// apply refuses a repo stack without it, like the .tfplan.
//
// The org stack has the step too, for org.yaml oidc.custom_properties (the
// Actions OIDC custom property inclusion list): its plan writes the file
// only while org.yaml sets that key, so an org that has not opted in makes
// the same calls and writes the same files as before; while the key is set,
// apply refuses the org stack without the file
// (docs/reference/config/org.md#oidc).

// APIFile is where plan saves a stack's API diff, relative to the config
// dir.
func APIFile(s Stack) string {
	if s.Kind == "org" {
		return filepath.Join(".plans", "api", "org.json")
	}
	return filepath.Join(".plans", "api", "repos", s.Repo+".json")
}

func (e *engine) apiFile(s Stack) string { return filepath.Join(e.dir, APIFile(s)) }

// removePlanFiles removes everything a stack's plan saved for apply: the
// .tfplan, the API diff, the UnmanageFile record and, for a repo stack, a
// v0.4 .unmanage-labels one. Missing files are fine.
func removePlanFiles(dir string, s Stack) {
	_ = os.Remove(filepath.Join(dir, PlanFile(s)))
	_ = os.Remove(filepath.Join(dir, NoChangesFile(s)))
	_ = os.Remove(filepath.Join(dir, APIFile(s)))
	_ = os.Remove(filepath.Join(dir, UnmanageFile(s)))
	if s.Kind == "repo" {
		_ = os.Remove(filepath.Join(dir, legacyUnmanageLabelsFile(s)))
	}
}

// planAPI plans the stack's API step after its .tfplan (pf) is written and
// shown: the effective community settings (repofile.Community) against
// live GitHub on the invocation's client, or every managed key as a change
// when the plan creates the repository. It saves the diff with pf's hash,
// sets res.APIChanges (`community.<key>` or `custom_properties.<name>`,
// never a value) and appends ` api-changes=<n>` to the summary when n > 0
// and one line per change to the plan text (which --log summary never
// prints). clears are the custom property values to clear
// (repoPropertyClears; none for a repository the plan creates). It returns
// the diff it saved.
func (e *engine) planAPI(s Stack, res *Result, pf string, clears []apistep.PropertyClear) (apistep.Diff, error) {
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
		if d, err = apistep.Plan(e.stackCtx(s), e.gh, e.cfg.Owner, s.Repo, want); err != nil {
			return d, err
		}
	}
	if !res.CreatesRepo {
		d.ClearProperties = clears
	}
	desired, err := repofile.Dependabot(e.dir, s.Repo)
	if err != nil {
		return d, err
	}
	if desired.Content != "" {
		if e.gh == nil && !res.CreatesRepo {
			return d, errors.New("no GitHub client to plan Dependabot changes")
		}
		_, labelsManaged, _, err := repofile.Labels(e.dir, s.Repo)
		if err != nil {
			return d, err
		}
		d.Dependabot, err = dependabot.Inspect(e.stackCtx(s), e.dependabotClient(e.gh), e.cfg.Owner, s.Repo, desired, labelsManaged, res.CreatesRepo)
		if err != nil {
			return d, err
		}
	}
	if d.PlanSHA256, err = apistep.FileSHA256(pf); err != nil {
		return d, err
	}
	if err := apistep.Save(e.apiFile(s), d); err != nil {
		return d, err
	}
	if !d.HasChanges() {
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
	for _, cl := range d.ClearProperties {
		res.APIChanges = append(res.APIChanges, "custom_properties."+cl.Name)
		live := strings.Join(cl.Live, ", ")
		if len(cl.Live) != 1 {
			live = "[" + live + "]"
		}
		fmt.Fprintf(&text, "  - custom_properties.%s: %s -> (cleared)\n", cl.Name, live)
	}
	if d.Dependabot != nil {
		if d.Dependabot.Content != "" {
			res.APIChanges = append(res.APIChanges, "dependabot.file")
			fmt.Fprintf(&text, "  ~ propose %s by pull request\n", d.Dependabot.Path)
		}
		for _, name := range sortedLabelNames(d.Dependabot.Labels) {
			res.APIChanges = append(res.APIChanges, "dependabot.labels."+name)
			fmt.Fprintf(&text, "  + label %s\n", name)
		}
	}
	res.Text += text.String()
	res.Summary += fmt.Sprintf(" api-changes=%d", len(res.APIChanges))
	res.AdoptClean = false
	return d, nil
}

// planOrgAPI is planAPI for the org stack: while org.yaml sets
// oidc.custom_properties, it reads the live inclusion list (on the
// invocation's client) after the .tfplan (pf) is written, saves the diff
// with pf's hash, sets res.APIChanges (`oidc.custom_properties.<name>`, the
// adds and then the deletes) and appends ` api-changes=<n>` to the summary
// and one line per change to the plan text. Without the key it reads and
// writes nothing and returns an empty diff.
func (e *engine) planOrgAPI(res *Result, pf string) (apistep.Diff, error) {
	d := apistep.Diff{Changes: []apistep.Change{}}
	o, err := repofile.OrgOIDC(e.dir)
	if err != nil || !o.CustomPropertiesSet {
		return d, err
	}
	if e.gh == nil {
		return d, errors.New("runner: no GitHub client to plan the API step with")
	}
	if d, err = apistep.PlanOrg(e.stackCtx(OrgStack()), e.gh, e.cfg.Owner, o.CustomProperties); err != nil {
		return d, err
	}
	if d.PlanSHA256, err = apistep.FileSHA256(pf); err != nil {
		return d, err
	}
	if err := apistep.Save(e.apiFile(OrgStack()), d); err != nil {
		return d, err
	}
	if !d.HasChanges() {
		return d, nil
	}
	var text strings.Builder
	text.WriteString("\nAPI step (applied after OpenTofu):\n")
	for _, n := range d.OIDCCustomProperties.Add {
		res.APIChanges = append(res.APIChanges, "oidc.custom_properties."+n)
		fmt.Fprintf(&text, "  + oidc.custom_properties.%s\n", n)
	}
	for _, n := range d.OIDCCustomProperties.Delete {
		res.APIChanges = append(res.APIChanges, "oidc.custom_properties."+n)
		fmt.Fprintf(&text, "  - oidc.custom_properties.%s\n", n)
	}
	res.Text += text.String()
	res.Summary += fmt.Sprintf(" api-changes=%d", len(res.APIChanges))
	res.AdoptClean = false
	return d, nil
}

// stackAPIDiff is the saved API diff apply takes for s, and whether there
// is one: a repo stack's always (loadAPIDiff); the org stack's only while
// org.yaml sets oidc.custom_properties or a diff was saved. An org diff is
// refused, telling to plan again, when the YAML has moved past it: a name
// it adds is no longer listed, a name it deletes is listed again, or the
// key is gone while it holds changes (names compared case-insensitively,
// as GitHub compares them).
func (e *engine) stackAPIDiff(s Stack) (apistep.Diff, bool, error) {
	if s.Kind != "org" {
		d, err := e.loadAPIDiff(s)
		return d, err == nil, err
	}
	o, err := repofile.OrgOIDC(e.dir)
	if err != nil {
		return apistep.Diff{}, false, stackErr(s, err)
	}
	d, err := apistep.Load(e.apiFile(s))
	switch {
	case errors.Is(err, fs.ErrNotExist) && !o.CustomPropertiesSet:
		return apistep.Diff{}, false, nil
	case errors.Is(err, fs.ErrNotExist):
		return d, false, fmt.Errorf("%s: no saved API diff at %s; run plan first", StackName(s), APIFile(s))
	case err != nil:
		return d, false, stackErr(s, err)
	}
	if oc := d.OIDCCustomProperties; oc != nil && d.HasChanges() {
		fold := func(n string) bool {
			return slices.ContainsFunc(o.CustomProperties, func(y string) bool { return strings.EqualFold(y, n) })
		}
		stale := !o.CustomPropertiesSet || slices.ContainsFunc(oc.Delete, fold) ||
			slices.ContainsFunc(oc.Add, func(n string) bool { return !fold(n) })
		if stale {
			return d, false, fmt.Errorf("%s: oidc.custom_properties changed since plan; run plan again", StackName(s))
		}
	}
	return d, true, nil
}

// loadAPIDiff reads a repo stack's saved API diff; a missing one is the
// same refusal as a missing .tfplan. A diff the YAML has moved past since
// plan (its Dependabot policy changed, or a custom property it clears is
// now set) is refused, telling to plan again.
func (e *engine) loadAPIDiff(s Stack) (apistep.Diff, error) {
	d, err := apistep.Load(e.apiFile(s))
	if errors.Is(err, fs.ErrNotExist) {
		return d, fmt.Errorf("%s: no saved API diff at %s; run plan first", StackName(s), APIFile(s))
	}
	if err != nil {
		return d, stackErr(s, err)
	}
	if p := d.Dependabot; p != nil {
		desired, err := repofile.Dependabot(e.dir, s.Repo)
		if err != nil {
			return d, err
		}
		if desired.Content == "" || (p.Content != "" && p.Content != desired.Content) {
			return d, fmt.Errorf("%s: Dependabot policy changed; run plan again", StackName(s))
		}
		for name, label := range p.Labels {
			if def, ok := desired.Labels[name]; !ok || def != label {
				return d, fmt.Errorf("%s: Dependabot label policy changed; run plan again", StackName(s))
			}
		}
	}
	if len(d.ClearProperties) > 0 {
		// A clear of a property the effective YAML now sets would undo
		// the value OpenTofu is about to set (names matched
		// case-insensitively, as GitHub matches them).
		keys, err := repofile.KeyedKeys(e.dir, s.Repo)
		if err != nil {
			return d, err
		}
		for _, cl := range d.ClearProperties {
			for _, k := range keys["custom_properties"] {
				if strings.EqualFold(k, cl.Name) {
					return d, fmt.Errorf("%s: custom_properties.%s is now set in the YAML, and the saved API diff clears it; run plan again", StackName(s), cl.Name)
				}
			}
		}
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
	c, err := newClient(e.opt.clientOpts(ghapi.WithGate(gate))...)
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
	if !d.HasChanges() {
		return nil
	}
	c, err := e.apiClient()
	if err != nil {
		return stackErr(s, err)
	}
	if s.Kind == "org" {
		err = apistep.ApplyOrg(e.opt.ctx(), c, e.cfg.Owner, d, pf)
	} else {
		err = apistep.Apply(e.opt.ctx(), c, e.cfg.Owner, d, pf)
	}
	if err == nil && d.Dependabot != nil {
		if err = dependabot.Apply(e.opt.ctx(), e.dependabotClient(c), e.cfg.Owner, s.Repo, *d.Dependabot); err != nil {
			if len(d.Changes) > 0 || len(d.ClearProperties) > 0 || errors.Is(err, dependabot.ErrPartial) {
				if !e.opt.summary() {
					logf("stack %s: Dependabot reconciliation: %v", StackName(s), err)
				}
				return &ApplyInterruptedError{Stack: s, Marker: "the Dependabot API step"}
			}
			return fmt.Errorf("%s: reconciling Dependabot after OpenTofu: %w; run plan again", StackName(s), err)
		}
	}
	if err == nil {
		logf("stack %s: API step applied", StackName(s))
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

// Authoritative label maps include every policy label. An existing declaration
// wins, including its GitHub spelling. Without an authoritative map the API
// step only creates missing labels.
func (e *engine) withDependabotLabels(s Stack, args []string) ([]string, error) {
	if s.Kind != "repo" {
		return args, nil
	}
	desired, err := repofile.Dependabot(e.dir, s.Repo)
	if err != nil || len(desired.Labels) == 0 {
		return args, err
	}
	names, managed, _, err := repofile.Labels(e.dir, s.Repo)
	if err != nil || !managed {
		return args, err
	}
	for _, name := range names {
		for key := range desired.Labels {
			if strings.EqualFold(name, key) {
				delete(desired.Labels, key)
			}
		}
	}
	raw, err := json.Marshal(desired.Labels)
	if err != nil {
		return nil, err
	}
	return append(args, "-var", "dependabot_labels_json="+string(raw)), nil
}
func sortedLabelNames(labels map[string]dependabot.Label) []string {
	names := make([]string, 0, len(labels))
	for name := range labels {
		names = append(names, name)
	}
	return sorted(names)
}
