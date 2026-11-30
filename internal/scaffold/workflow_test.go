package scaffold

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

const (
	ciWorkflow     = ".github/workflows/github-as-code.yml"
	rotateWorkflow = ".github/workflows/rotate-state-key.yml"
)

// gitOpts is a user config repo in git state mode with scope vis.
func gitOpts(vis string) InitOptions {
	return InitOptions{Owner: "example-user", Kind: "user", State: "git", Visibility: vis, EngineVersion: "v0.1.0"}
}

func scaffoldedWith(t *testing.T, o InitOptions) map[string][]byte {
	t.Helper()
	useFakeGo(t)
	dir := filepath.Join(t.TempDir(), "github-config")
	if err := Init(dir, o); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return tree(t, dir)
}

// workflow is the part of a workflow file the tests read: a config repo's
// workflow (a caller) or one of the engine's reusable workflows (a callee).
type workflow struct {
	On          map[string]any    `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Env         map[string]string `yaml:"env"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Jobs map[string]wfJob `yaml:"jobs"`
}

// wfJob is one job of a workflow.
type wfJob struct {
	If          string `yaml:"if"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	TimeoutMinutes int               `yaml:"timeout-minutes"`
	Needs          any               `yaml:"needs"`
	Environment    string            `yaml:"environment"`
	Env            map[string]string `yaml:"env"`
	RunsOn         any               `yaml:"runs-on"`
	Permissions    any               `yaml:"permissions"`
	Uses           string            `yaml:"uses"`
	With           map[string]any    `yaml:"with"`
	Secrets        any               `yaml:"secrets"`
	Outputs        map[string]string `yaml:"outputs"`
	Steps          []wfStep          `yaml:"steps"`
}

// wfStep is one step of a job.
type wfStep struct {
	Name string            `yaml:"name"`
	ID   string            `yaml:"id"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	Env  map[string]string `yaml:"env"`
	With map[string]any    `yaml:"with"`
}

func parseWorkflow(t *testing.T, b []byte) workflow {
	t.Helper()
	var w workflow
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatalf("workflow: %v\n%s", err, b)
	}
	return w
}

// realOpRef is an op:// reference other than the placeholder
// op://<vault>/<item>/<field> (design "Decisions during implementation" 3);
// prose that names the scheme (`op://` references) is not one.
var realOpRef = regexp.MustCompile("op://[^<\\s`'\"]")

// A public config repo names nothing private: no state repository name
// (neither a configured one nor the one the owner uses, literally) and no
// real op:// reference. Placeholders and file names such as
// rotate-state-key.yml are fine. The owner's vault and endpoint names are
// kept out of every template by scripts/check-no-owner-data.sh, which scans
// this repository (templates included) and forbids naming them here too.
func TestInit_PublicScopeWorkflowHasNoStateRepoName(t *testing.T) {
	const configured = "example-user/private-state-store"
	t.Setenv("GITHUB_YAML_STATE_REPO", configured)
	got := scaffoldedWith(t, gitOpts("public"))
	if _, ok := got[ciWorkflow]; !ok {
		t.Fatalf("no %s in a user git-state config repo", ciWorkflow)
	}
	for p, b := range got {
		s := string(b)
		for _, bad := range []string{configured, "private-state-store", "github-as-code-public-state"} {
			if strings.Contains(strings.ToLower(s), strings.ToLower(bad)) {
				t.Errorf("%s contains %q", p, bad)
			}
		}
		if m := realOpRef.FindString(s); m != "" {
			t.Errorf("%s contains a real op:// reference %q", p, m)
		}
	}
	// The state repository reaches the workflow only as a secret.
	w := parseWorkflow(t, got[ciWorkflow])
	for name, job := range w.Jobs {
		for k, v := range job.Env {
			if k == "GITHUB_YAML_STATE_REPO" && v != "${{ secrets.GHYAML_STATE_REPO }}" {
				t.Errorf("job %s: GITHUB_YAML_STATE_REPO = %q, want the GHYAML_STATE_REPO secret", name, v)
			}
		}
	}
	if !strings.Contains(string(got[ciWorkflow]), "GITHUB_YAML_STATE_REPO: ${{ secrets.GHYAML_STATE_REPO }}") {
		t.Error("public-scope workflow does not map GHYAML_STATE_REPO")
	}
	// A private config repo keeps its state on its own branch: no state repo.
	priv := scaffoldedWith(t, gitOpts("private"))
	if strings.Contains(string(priv[ciWorkflow]), "STATE_REPO") {
		t.Error("private-scope workflow names a state repository")
	}
}

var pinnedUses = regexp.MustCompile(`^uses: [^@\s]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$`)

func TestInit_WorkflowsPinActionsBySHA(t *testing.T) {
	got := scaffoldedWith(t, gitOpts("public"))
	for _, p := range []string{ciWorkflow, rotateWorkflow} {
		n := 0
		for _, line := range strings.Split(string(got[p]), "\n") {
			l := strings.TrimPrefix(strings.TrimSpace(line), "- ")
			if !strings.HasPrefix(l, "uses:") {
				continue
			}
			n++
			if !pinnedUses.MatchString(l) {
				t.Errorf("%s: %q is not pinned by commit SHA with a # vX.Y.Z comment", p, l)
			}
		}
		if n == 0 {
			t.Errorf("%s uses no action", p)
		}
	}
}

func TestInit_WorkflowNeverPullRequestTarget(t *testing.T) {
	for _, vis := range []string{"public", "private", "all"} {
		got := scaffoldedWith(t, gitOpts(vis))
		for _, p := range []string{ciWorkflow, rotateWorkflow} {
			w := parseWorkflow(t, got[p])
			if _, ok := w.On["pull_request_target"]; ok {
				t.Errorf("%s (%s) triggers on pull_request_target", p, vis)
			}
		}
	}
}

// The engine prefers GH_TOKEN; the workflows export only GITHUB_TOKEN.
func TestInit_WorkflowNeverSetsGHToken(t *testing.T) {
	for _, vis := range []string{"public", "private"} {
		got := scaffoldedWith(t, gitOpts(vis))
		for _, p := range []string{ciWorkflow, rotateWorkflow} {
			w := parseWorkflow(t, got[p])
			for jn, job := range w.Jobs {
				if _, ok := job.Env["GH_TOKEN"]; ok {
					t.Errorf("%s (%s) job %s sets GH_TOKEN", p, vis, jn)
				}
				for _, s := range job.Steps {
					if _, ok := s.Env["GH_TOKEN"]; ok || strings.Contains(s.Run, "GH_TOKEN") {
						t.Errorf("%s (%s) job %s step %q sets GH_TOKEN", p, vis, jn, s.Name)
					}
				}
			}
			var top struct {
				Env map[string]string `yaml:"env"`
			}
			if err := yaml.Unmarshal(got[p], &top); err != nil {
				t.Fatal(err)
			}
			if _, ok := top.Env["GH_TOKEN"]; ok {
				t.Errorf("%s (%s) sets GH_TOKEN for every job", p, vis)
			}
		}
	}
}

// The state secrets reach only the steps that run the engine on state, never
// a job's env, which every step of the job (checkout, setup-go,
// setup-opentofu, upload-artifact) would see.
func TestInit_StateSecretsOnlyInStepEnv(t *testing.T) {
	want := map[string]map[string][]string{
		ciWorkflow: {
			"plan":  {"Plan"},
			"apply": {"Plan again", "Apply", "Push state"},
		},
		rotateWorkflow: {"rekey": {"Rekey"}},
	}
	for _, vis := range []string{"public", "private"} {
		got := scaffoldedWith(t, gitOpts(vis))
		for p, jobs := range want {
			w := parseWorkflow(t, got[p])
			for jn, job := range w.Jobs {
				for k, v := range job.Env {
					if strings.Contains(v, "secrets.GHYAML_STATE_") {
						t.Errorf("%s (%s) job %s puts %s in job env", p, vis, jn, k)
					}
				}
				steps := map[string]bool{}
				for _, s := range jobs[jn] {
					steps[s] = true
				}
				for _, s := range job.Steps {
					var key, repo bool
					for k, v := range s.Env {
						if strings.Contains(v, "secrets.GHYAML_STATE_") {
							if !steps[s.Name] {
								t.Errorf("%s (%s) job %s step %q gets state secret %s", p, vis, jn, s.Name, k)
							}
							key = key || k == "GITHUB_YAML_STATE_KEY"
							repo = repo || k == "GITHUB_YAML_STATE_REPO"
						}
					}
					if steps[s.Name] && (!key || repo != (vis == "public")) {
						t.Errorf("%s (%s) job %s step %q: state key %v, state repo %v", p, vis, jn, s.Name, key, repo)
					}
				}
			}
		}
		r := parseWorkflow(t, got[rotateWorkflow])
		_, env := stepRun(t, r, "rekey", "Rekey")
		if env["GITHUB_YAML_STATE_KEY_NEXT"] != "${{ secrets.GHYAML_STATE_KEY_NEXT }}" {
			t.Errorf("rotate (%s) Rekey step lacks GITHUB_YAML_STATE_KEY_NEXT", vis)
		}
	}
}

// Every job has a timeout below GitHub's 6 h default, so a hung tofu or git
// call cannot hold the state group for hours; the engine jobs' timeout stays
// above the CLI's default retry budget (2h) for each engine command it runs,
// so the budget runs out first.
func TestInit_EveryJobHasATimeout(t *testing.T) {
	engine := map[string]bool{"plan": true, "apply": true, "rekey": true}
	got := scaffoldedWith(t, gitOpts("public"))
	for _, p := range []string{ciWorkflow, rotateWorkflow} {
		for jn, job := range parseWorkflow(t, got[p]).Jobs {
			m := job.TimeoutMinutes
			switch {
			case m <= 0 || m >= 360:
				t.Errorf("%s job %s timeout-minutes = %d, want 1..359", p, jn, m)
			case engine[jn] && m <= 120:
				t.Errorf("%s job %s timeout-minutes = %d, want more than the 2h retry budget", p, jn, m)
			case jn == "apply" && m <= 240:
				// plan-all and apply-all each get the budget.
				t.Errorf("%s job apply timeout-minutes = %d, want more than two 2h retry budgets", p, m)
			}
		}
	}
}

// pushCtx is the expression context of a run on main.
func runCtx(event, visibility, ref string, inputs map[string]any, plan map[string]any) map[string]any {
	return map[string]any{
		"github": map[string]any{
			"event_name": event,
			"ref":        ref,
			"repository": "example-user/github-config",
			"event":      map[string]any{"repository": map[string]any{"visibility": visibility}},
		},
		"inputs": inputs,
		"needs":  map[string]any{"plan": map[string]any{"outputs": plan}},
	}
}

// The apply job's `if` and `environment` decide who may apply what. An
// unsafe plan never applies on its own in a private repository (required
// reviewers work only in public repositories on Free/Pro/Team): only a
// workflow_dispatch with apply_unsafe does, in environment apply; in a
// public repository it goes to apply-review. A safe plan applies in apply.
func TestInit_UnsafeApplyNeedsDispatchWhileRepoPrivate(t *testing.T) {
	w := parseWorkflow(t, scaffoldedWith(t, gitOpts("public"))[ciWorkflow])
	apply, ok := w.Jobs["apply"]
	if !ok {
		t.Fatal("no apply job")
	}
	notice, ok := w.Jobs["apply-skipped"]
	if !ok {
		t.Fatal("no apply-skipped job (the ::notice:: for a skipped unsafe apply)")
	}
	if !strings.Contains(strings.Join(func() []string {
		var r []string
		for _, s := range notice.Steps {
			r = append(r, s.Run)
		}
		return r
	}(), "\n"), "::notice::") {
		t.Error("apply-skipped prints no ::notice::")
	}
	main := "refs/heads/main"
	safe := map[string]any{"changes": "true", "class": "safe", "plan_digest": "d"}
	unsafe := map[string]any{"changes": "true", "class": "unsafe", "plan_digest": "d"}
	none := map[string]any{"changes": "false", "class": "safe", "plan_digest": "d"}
	dispatch := map[string]any{"apply_unsafe": true}
	noDispatch := map[string]any{"apply_unsafe": false}
	for name, tc := range map[string]struct {
		ctx    map[string]any
		runs   bool
		env    string
		notice bool
	}{
		"private push safe":                {runCtx("push", "private", main, nil, safe), true, "apply", false},
		"private push unsafe":              {runCtx("push", "private", main, nil, unsafe), false, "", true},
		"private dispatch unsafe no input": {runCtx("workflow_dispatch", "private", main, noDispatch, unsafe), false, "", true},
		"private dispatch unsafe input":    {runCtx("workflow_dispatch", "private", main, dispatch, unsafe), true, "apply", false},
		"public push unsafe":               {runCtx("push", "public", main, nil, unsafe), true, "apply-review", false},
		"public push safe":                 {runCtx("push", "public", main, nil, safe), true, "apply", false},
		"public dispatch unsafe input":     {runCtx("workflow_dispatch", "public", main, dispatch, unsafe), true, "apply-review", false},
		"no changes":                       {runCtx("push", "private", main, nil, none), false, "", false},
		"pull request":                     {runCtx("pull_request", "public", "refs/pull/1/merge", nil, safe), false, "", false},
		"schedule":                         {runCtx("schedule", "private", main, nil, safe), false, "", false},
		"dispatch off main":                {runCtx("workflow_dispatch", "private", "refs/heads/x", dispatch, unsafe), false, "", false},
	} {
		v, err := evalExpr(apply.If, tc.ctx)
		if err != nil {
			t.Fatalf("apply if: %v", err)
		}
		if truthy(v) != tc.runs {
			t.Errorf("%s: apply runs = %v, want %v", name, truthy(v), tc.runs)
		}
		if tc.runs {
			env, err := evalExpr(apply.Environment, tc.ctx)
			if err != nil {
				t.Fatalf("apply environment: %v", err)
			}
			if env != tc.env {
				t.Errorf("%s: environment %v, want %s", name, env, tc.env)
			}
		}
		n, err := evalExpr(notice.If, tc.ctx)
		if err != nil {
			t.Fatalf("apply-skipped if: %v", err)
		}
		if truthy(n) != tc.notice {
			t.Errorf("%s: apply-skipped runs = %v, want %v", name, truthy(n), tc.notice)
		}
	}
	// The write token is used only inside the apply job (an environment).
	for jn, job := range w.Jobs {
		for _, s := range job.Steps {
			for _, v := range s.Env {
				if strings.Contains(v, "GHYAML_WRITE_TOKEN") && jn != "apply" {
					t.Errorf("job %s step %q uses the write token", jn, s.Name)
				}
			}
		}
		for _, v := range job.Env {
			if strings.Contains(v, "GHYAML_WRITE_TOKEN") {
				t.Errorf("job %s puts the write token in job env", jn)
			}
		}
	}
}

// The CI shape: triggers, read-only default token, a per-ref workflow
// concurrency group, and one state group, for the jobs that write state
// only, that never cancels a running job. Design sections 6 and 8 put every
// run in one workflow-level group `state`; commit 07878cf deviated from that
// on purpose, since a pending plan run could cancel a pending apply or
// rotation there.
func TestInit_WorkflowTriggersAndConcurrency(t *testing.T) {
	got := scaffoldedWith(t, gitOpts("private"))
	w := parseWorkflow(t, got[ciWorkflow])
	for _, ev := range []string{"pull_request", "push", "workflow_dispatch", "schedule"} {
		if _, ok := w.On[ev]; !ok {
			t.Errorf("github-as-code.yml does not trigger on %s", ev)
		}
	}
	push, _ := w.On["push"].(map[string]any)
	if br, _ := push["branches"].([]any); len(br) != 1 || br[0] != "main" {
		t.Errorf("push branches = %v, want [main]", push["branches"])
	}
	wd, _ := w.On["workflow_dispatch"].(map[string]any)
	in, _ := wd["inputs"].(map[string]any)
	au, _ := in["apply_unsafe"].(map[string]any)
	if au["type"] != "boolean" || au["default"] != false {
		t.Errorf("apply_unsafe input = %v, want boolean default false", au)
	}
	r := parseWorkflow(t, got[rotateWorkflow])
	if len(r.On) != 1 {
		t.Errorf("rotate-state-key.yml triggers = %v, want workflow_dispatch only", r.On)
	}
	rd, _ := r.On["workflow_dispatch"].(map[string]any)
	rin, _ := rd["inputs"].(map[string]any)
	ph, _ := rin["purge_history"].(map[string]any)
	if ph["type"] != "boolean" || ph["default"] != false {
		t.Errorf("purge_history input = %v, want boolean default false", ph)
	}
	for name, wf := range map[string]workflow{"github-as-code.yml": w, "rotate-state-key.yml": r} {
		if len(wf.Permissions) != 1 || wf.Permissions["contents"] != "read" {
			t.Errorf("%s permissions = %v, want contents: read", name, wf.Permissions)
		}
		// A run waits only for an earlier run of the same workflow on the
		// same ref: pull request plans never queue in (or cancel a pending
		// run of) the state group.
		if wf.Concurrency.Group != "${{ github.workflow }}-${{ github.ref }}" || wf.Concurrency.CancelInProgress {
			t.Errorf("%s concurrency = %+v, want a per-ref group, no cancel", name, wf.Concurrency)
		}
	}
	// Only the jobs that write state share the state group, across both
	// workflows; it never cancels the job that holds it.
	for name, c := range map[string]struct {
		w     workflow
		state string
	}{"github-as-code.yml": {w, "apply"}, "rotate-state-key.yml": {r, "rekey"}} {
		for jn, job := range c.w.Jobs {
			got := job.Concurrency
			if jn == c.state {
				if got.Group != "state" || got.CancelInProgress {
					t.Errorf("%s job %s concurrency = %+v, want group state, no cancel", name, jn, got)
				}
			} else if got.Group != "" {
				t.Errorf("%s job %s is in concurrency group %q; only %s writes state", name, jn, got.Group, c.state)
			}
		}
	}
	// The purge is the one force push, named so, and runs only on request.
	var purge bool
	for _, s := range r.Jobs["rekey"].Steps {
		if strings.Contains(s.Run, "--force") {
			purge = true
			if !strings.Contains(s.Name, "FORCE PUSH tfstate") || s.If != "inputs.purge_history" {
				t.Errorf("force-push step %q (if %q) is not the named, opt-in purge", s.Name, s.If)
			}
		}
	}
	if !purge {
		t.Error("rotate-state-key.yml has no purge step")
	}
	// The purge replaces the branch the rekey step just pushed: the one the
	// .state/ clone has checked out, read before the orphan checkout. It
	// never names a branch itself, so a GITHUB_YAML_STATE_BRANCH set only on
	// the Rekey step cannot send the purge to another branch.
	purgeRun, _ := stepRun(t, r, "rekey", "FORCE PUSH tfstate (purge the state branch history)")
	read := strings.Index(purgeRun, "b=$(git symbolic-ref --short HEAD)\n")
	orphan := strings.Index(purgeRun, "git checkout --quiet --orphan")
	if read < 0 || orphan < 0 || read > orphan {
		t.Errorf("purge does not read the clone's branch before the orphan checkout:\n%s", purgeRun)
	}
	if !strings.Contains(purgeRun, `push --quiet --force-with-lease="refs/heads/$b:$tip" origin "HEAD:refs/heads/$b"; then`+"\n") || strings.Contains(purgeRun, "GITHUB_YAML_STATE_BRANCH") || strings.Contains(purgeRun, "refs/heads/tfstate") {
		t.Errorf("purge does not push to the clone's branch alone:\n%s", purgeRun)
	}
	for _, vis := range []struct{ v, env string }{{"public", "apply-review"}, {"private", "apply"}} {
		env, err := evalExpr(r.Jobs["rekey"].Environment, runCtx("workflow_dispatch", vis.v, "refs/heads/main", nil, nil))
		if err != nil || env != vis.env {
			t.Errorf("rotate in a %s repo: environment %v (%v), want %s", vis.v, env, err, vis.env)
		}
	}
}

// The purge step runs as written, with real git against a local bare
// remote, in a .state/ clone of the branch the rekey step pushed. A state
// commit another run pushed after the rekey must survive: the force push is
// leased on the commit the clone pushed, and a rejected lease fails the step.
// Without that commit the branch becomes one commit of the current files.
func TestInit_PurgeLeasesTheRekeyedTip(t *testing.T) {
	r := parseWorkflow(t, scaffoldedWith(t, gitOpts("private"))[rotateWorkflow])
	script, _ := stepRun(t, r, "rekey", "FORCE PUSH tfstate (purge the state branch history)")
	for name, concurrent := range map[string]bool{"concurrent push": true, "quiet remote": false} {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "GIT_CONFIG_GLOBAL=" + os.DevNull,
				"GIT_CONFIG_NOSYSTEM=1", "GITHUB_TOKEN=x"}
			git := func(dir string, args ...string) string {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
				cmd.Dir, cmd.Env = dir, env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			commitPush := func(file string) {
				w := t.TempDir()
				git(w, "clone", "--quiet", "--branch", "tfstate", "file://"+filepath.Join(tmp, "remote.git"), ".")
				if err := os.WriteFile(filepath.Join(w, file), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
				git(w, "add", "--", file)
				git(w, "commit", "--quiet", "-m", "state: "+file)
				git(w, "push", "--quiet", "origin", "HEAD:refs/heads/tfstate")
			}
			bare := filepath.Join(tmp, "remote.git")
			git(tmp, "init", "--quiet", "--bare", "--initial-branch=tfstate", bare)
			seed := t.TempDir()
			git(seed, "init", "--quiet", "--initial-branch=tfstate")
			if err := os.WriteFile(filepath.Join(seed, "a.tfstate"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
			git(seed, "add", "--", "a.tfstate")
			git(seed, "commit", "--quiet", "-m", "state: rekey")
			git(seed, "push", "--quiet", "file://"+bare, "HEAD:refs/heads/tfstate")
			cfg := filepath.Join(tmp, "cfg")
			git(tmp, "clone", "--quiet", "--branch", "tfstate", "file://"+bare, cfg+"/.state")
			if concurrent {
				commitPush("b.tfstate")
			}
			before := git(bare, "rev-parse", "refs/heads/tfstate")
			cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", script)
			cmd.Dir, cmd.Env = cfg, env
			out, err := cmd.CombinedOutput()
			if concurrent {
				if err == nil {
					t.Fatalf("purge passed over a state commit pushed after the rekey:\n%s", out)
				}
				if got := git(bare, "rev-parse", "refs/heads/tfstate"); got != before {
					t.Errorf("remote tip %s, want the concurrent commit %s kept", got, before)
				}
				if !strings.Contains(string(out), "::error::") {
					t.Errorf("rejected purge has no ::error:: line:\n%s", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("purge: %v\n%s", err, out)
			}
			if got := git(bare, "rev-list", "--count", "refs/heads/tfstate"); got != "1" {
				t.Errorf("%s commits on the purged branch, want 1", got)
			}
			if got := git(bare, "ls-tree", "--name-only", "refs/heads/tfstate"); got != "a.tfstate" {
				t.Errorf("purged tree %q, want a.tfstate", got)
			}
		})
	}
}

// A rekey that reports failed>0 exits non-zero; no later step of the rekey
// job may then run (GitHub's implicit success() holds unless a step's if
// says always(), failure() or cancelled()), so the purge never runs on a
// partly rekeyed branch.
func TestInit_NothingRunsAfterAFailedRekey(t *testing.T) {
	for _, vis := range []string{"public", "private"} {
		r := parseWorkflow(t, scaffoldedWith(t, gitOpts(vis))[rotateWorkflow])
		after := false
		for _, s := range r.Jobs["rekey"].Steps {
			if after && (strings.Contains(s.If, "always()") || strings.Contains(s.If, "failure()") || strings.Contains(s.If, "cancelled()")) {
				t.Errorf("%s: step %q runs after a failed rekey (if: %s)", vis, s.Name, s.If)
			}
			if s.Name == "Rekey" {
				after = true
			}
		}
		if !after {
			t.Fatalf("%s: no Rekey step", vis)
		}
	}
}

// needsOf is a job's needs, as a list (a bare string is one job).
func needsOf(v any) []string {
	switch n := v.(type) {
	case string:
		return []string{n}
	case []any:
		var out []string
		for _, s := range n {
			if str, ok := s.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}

// dependsOn reports whether job reaches want through needs, directly or not.
func dependsOn(w workflow, job, want string) bool {
	seen := map[string]bool{}
	var walk func(string) bool
	walk = func(j string) bool {
		for _, n := range needsOf(w.Jobs[j].Needs) {
			if n == want {
				return true
			}
			if !seen[n] {
				seen[n] = true
				if walk(n) {
					return true
				}
			}
		}
		return false
	}
	return walk(job)
}

// Every job that holds the write token runs after the collaborator
// preflight (design section 6: every CI run starts with it), in both
// workflows; the rotation's purge is the one force push.
func TestInit_WriteTokenJobsNeedPreflight(t *testing.T) {
	for _, vis := range []string{"public", "private", "all"} {
		got := scaffoldedWith(t, gitOpts(vis))
		for _, p := range []string{ciWorkflow, rotateWorkflow} {
			w := parseWorkflow(t, got[p])
			if _, ok := w.Jobs["preflight"]; !ok {
				t.Errorf("%s (%s) has no preflight job", p, vis)
				continue
			}
			var collab bool
			for _, s := range w.Jobs["preflight"].Steps {
				if s.Name == "No collaborators besides the owner" {
					collab = true
				}
			}
			if !collab {
				t.Errorf("%s (%s) preflight has no collaborator check", p, vis)
			}
			holders := 0
			for jn, job := range w.Jobs {
				holds := false
				for _, v := range job.Env {
					holds = holds || strings.Contains(v, "GHYAML_WRITE_TOKEN")
				}
				for _, s := range job.Steps {
					for _, v := range s.Env {
						holds = holds || strings.Contains(v, "GHYAML_WRITE_TOKEN")
					}
				}
				if !holds {
					continue
				}
				holders++
				if !dependsOn(w, jn, "preflight") {
					t.Errorf("%s (%s) job %s holds the write token without needing preflight", p, vis, jn)
				}
			}
			if holders == 0 {
				t.Errorf("%s (%s): no job holds the write token", p, vis)
			}
		}
	}
}

// A public config repository's artifacts are public: in scope public the
// apply job never uploads the encrypted state; it points to the runbook
// instead. Private and all keep the encrypted-state artifact.
func TestInit_PublicScopeUploadsNoState(t *testing.T) {
	for _, vis := range []string{"public", "private", "all"} {
		w := parseWorkflow(t, scaffoldedWith(t, gitOpts(vis))[ciWorkflow])
		var uploads, pointer bool
		for _, s := range w.Jobs["apply"].Steps {
			if strings.Contains(s.Uses, "upload-artifact") || strings.Contains(fmt.Sprint(s.With["path"]), ".state") {
				uploads = true
			}
			if s.Name == "Keep the unpushed state" && strings.Contains(s.Run, "After exit 75") {
				pointer = true
			}
		}
		if uploads != (vis != "public") {
			t.Errorf("%s: apply job uploads the state = %v", vis, uploads)
		}
		if pointer != (vis == "public") {
			t.Errorf("%s: apply job points to \"After exit 75\" = %v", vis, pointer)
		}
	}
}

// stepRun returns the run script of the step named name in job.
func stepRun(t *testing.T, w workflow, job, name string) (string, map[string]string) {
	t.Helper()
	for _, s := range w.Jobs[job].Steps {
		if s.Name == name {
			return s.Run, s.Env
		}
	}
	t.Fatalf("job %s has no step %q", job, name)
	return "", nil
}

// The collaborator preflight runs as written, with a fake gh that serves
// pages of collaborators: the repository owner alone passes (GitHub lists
// the owner of a personal repository as a direct collaborator); anyone else,
// or a failing API call, fails.
func TestInit_CollaboratorPreflightAllowsOwnerOnly(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not on PATH (GitHub-hosted runners have it)")
	}
	got := scaffoldedWith(t, gitOpts("public"))
	for _, p := range []string{ciWorkflow, rotateWorkflow} {
		t.Run(filepath.Base(p), func(t *testing.T) {
			testCollaboratorPreflight(t, parseWorkflow(t, got[p]))
		})
	}
}

func testCollaboratorPreflight(t *testing.T, w workflow) {
	script, env := stepRun(t, w, "preflight", "No collaborators besides the owner")
	if strings.Contains(script, "${{") {
		t.Fatalf("preflight script interpolates an expression; it must read env only:\n%s", script)
	}
	if env["GITHUB_TOKEN"] != "${{ secrets.GHYAML_READ_TOKEN }}" {
		t.Errorf("preflight token = %q, want the read token", env["GITHUB_TOKEN"])
	}
	bin := t.TempDir()
	jq, _ := exec.LookPath("jq")
	if err := os.Symlink(jq, filepath.Join(bin, "jq")); err != nil {
		t.Fatal(err)
	}
	run := func(ghBody string) error {
		if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\n"+ghBody+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", script)
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "REPO=example-user/github-config", "OWNER=example-user", "GITHUB_TOKEN=x"}
		out, err := cmd.CombinedOutput()
		if strings.Contains(string(out), "friend-user") {
			t.Errorf("preflight printed a collaborator login:\n%s", out)
		}
		return err
	}
	if err := run(`echo '[{"login":"example-user"}]'`); err != nil {
		t.Errorf("owner only: %v", err)
	}
	if err := run(`echo '[{"login":"Example-User"}]'; echo '[]'`); err != nil {
		t.Errorf("owner only, other case, two pages: %v", err)
	}
	if err := run(`echo '[{"login":"example-user"}]'; echo '[{"login":"friend-user"}]'`); err == nil {
		t.Error("a second collaborator on page 2 passed")
	}
	if err := run(`exit 1`); err == nil {
		t.Error("a failing API call passed")
	}
}

// The plan job's Plan step and the apply job's Plan again step run as
// written, under bash -e -o pipefail like GitHub's run shell, with a fake
// `go` that writes .plans/summary.txt. A config repo that manages no stack
// yet (a fresh init) writes only the "# retries" comment line; both steps
// must pass on it, and Plan again must accept the digest the Plan step
// produced for the same summary and refuse another one.
func TestInit_PlanStepsRunOnEmptySummary(t *testing.T) {
	sha, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("sha256sum not on PATH (GitHub-hosted runners have it)")
	}
	w := parseWorkflow(t, scaffoldedWith(t, gitOpts("public"))[ciWorkflow])
	plan, _ := stepRun(t, w, "plan", "Plan")
	again, _ := stepRun(t, w, "apply", "Plan again")
	bin := t.TempDir()
	if err := os.Symlink(sha, filepath.Join(bin, "sha256sum")); err != nil {
		t.Fatal(err)
	}
	// The summary comes from a file: a large one does not fit in one
	// environment variable on every platform.
	fakeGo := "#!/bin/sh\nmkdir -p .plans\ncat \"$SUMMARY_FILE\" > .plans/summary.txt\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(script, summary string, env ...string) (string, error) {
		dir := t.TempDir()
		out := filepath.Join(dir, "github_output")
		cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", script)
		cmd.Dir = dir
		sf := filepath.Join(dir, "summary")
		if err := os.WriteFile(sf, []byte(summary), 0o600); err != nil {
			return "", err
		}
		cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "SUMMARY_FILE=" + sf, "GITHUB_OUTPUT=" + out, "EVENT=push"}, env...)
		if b, err := cmd.CombinedOutput(); err != nil {
			return "", &exec.ExitError{ProcessState: cmd.ProcessState, Stderr: b}
		}
		b, _ := os.ReadFile(out)
		return string(b), nil
	}
	digestOf := func(t *testing.T, outputs string) string {
		t.Helper()
		for _, l := range strings.Split(outputs, "\n") {
			if d, ok := strings.CutPrefix(l, "plan_digest="); ok && len(d) == 64 {
				return d
			}
		}
		t.Fatalf("no plan_digest in outputs:\n%s", outputs)
		return ""
	}
	for name, summary := range map[string]string{
		"no stacks":  "# retries: 0, waited: 0s\n",
		"one stack":  "repos/a: No changes. class=safe\n# retries: 0, waited: 0s\n",
		"one change": "repos/a: 1 to change. class=safe\n# retries: 0, waited: 0s\n",
	} {
		t.Run(name, func(t *testing.T) {
			outputs, err := run(plan, summary)
			if err != nil {
				t.Fatalf("Plan step failed: %v\n%s", err, err.(*exec.ExitError).Stderr)
			}
			want := "changes=false"
			if name == "one change" {
				want = "changes=true"
			}
			if !strings.Contains(outputs, want+"\n") {
				t.Errorf("outputs lack %s:\n%s", want, outputs)
			}
			d := digestOf(t, outputs)
			if _, err := run(again, summary, "WANT="+d); err != nil {
				t.Errorf("Plan again refused the same summary: %v\n%s", err, err.(*exec.ExitError).Stderr)
			}
			if _, err := run(again, "repos/b: 1 to add. class=safe\n", "WANT="+d); err == nil {
				t.Error("Plan again accepted a different summary")
			}
		})
	}
	// A summary larger than a pipe buffer: a reader that exits at its first
	// match must not turn the writer's SIGPIPE into "no match" under
	// pipefail.
	var unsafeFirst, manyChanges strings.Builder
	unsafeFirst.WriteString("repos/a: 1 to destroy. class=unsafe reasons=delete\n")
	for i := range 3000 {
		fmt.Fprintf(&unsafeFirst, "repos/s%04d: No changes. class=safe\n", i)
	}
	for i := range 2000 {
		fmt.Fprintf(&manyChanges, "repos/c%04d: 1 to change. class=safe\n", i)
	}
	for name, tc := range map[string]struct{ summary, want string }{
		"large unsafe first": {unsafeFirst.String(), "class=unsafe"},
		"large changes":      {manyChanges.String(), "changes=true"},
	} {
		t.Run(name, func(t *testing.T) {
			outputs, err := run(plan, tc.summary)
			if err != nil {
				t.Fatalf("Plan step failed: %v\n%s", err, err.(*exec.ExitError).Stderr)
			}
			if !strings.Contains(outputs, tc.want+"\n") {
				t.Errorf("outputs lack %s:\n%s", tc.want, outputs)
			}
		})
	}
}

func TestInit_GitignoreHasStateDirAndPublicUnsupported(t *testing.T) {
	for _, vis := range []string{"public", "private", "all"} {
		gi := string(scaffoldedWith(t, gitOpts(vis))[".gitignore"])
		lines := map[string]bool{}
		for _, l := range strings.Split(gi, "\n") {
			lines[strings.TrimSpace(l)] = true
		}
		if !lines[".state/"] {
			t.Errorf("%s: .gitignore lacks .state/:\n%s", vis, gi)
		}
		for _, f := range []string{"op.env", "unsupported.txt"} {
			if lines[f] != (vis == "public") {
				t.Errorf("%s: .gitignore has %s = %v:\n%s", vis, f, lines[f], gi)
			}
		}
	}
}

// Workflows are written for kind user with state git only (design
// "Decisions during implementation" 4); org CI is not built yet, and init
// says so.
func TestInit_WorkflowsOnlyForUserGitState(t *testing.T) {
	for name, tc := range map[string]struct {
		o    InitOptions
		want bool
	}{
		"user git": {gitOpts("all"), true},
		"user s3":  {opts("user"), false},
		"org s3":   {opts("org"), false},
		"org git":  {InitOptions{Owner: "acme-org", Kind: "org", State: "git", EngineVersion: "v0.1.0"}, false},
	} {
		got := scaffoldedWith(t, tc.o)
		for _, p := range []string{ciWorkflow, rotateWorkflow} {
			if _, ok := got[p]; ok != tc.want {
				t.Errorf("%s: %s written = %v, want %v", name, p, ok, tc.want)
			}
		}
		notes := strings.Join(Notes(tc.o), "\n")
		wantNote := tc.o.Kind == "org" && tc.o.State == "git"
		if strings.Contains(notes, "not built yet") != wantNote {
			t.Errorf("%s: notes %q", name, notes)
		}
	}
}

// op.env in git mode has no S3 lines; it names the state key, and in scope
// public the state repository, as commented placeholders.
func TestInit_OpEnvGitMode(t *testing.T) {
	for _, vis := range []string{"public", "private"} {
		env := string(scaffoldedWith(t, gitOpts(vis))["op.env"])
		if strings.Contains(env, "AWS_") {
			t.Errorf("%s: git-mode op.env has AWS lines:\n%s", vis, env)
		}
		if !strings.Contains(env, "\n# GITHUB_YAML_STATE_KEY=op://<vault>/<item>/<field>\n") {
			t.Errorf("%s: op.env lacks the state key placeholder:\n%s", vis, env)
		}
		if strings.Contains(env, "# GITHUB_YAML_STATE_REPO=op://<vault>/<item>/<field>") != (vis == "public") {
			t.Errorf("%s: op.env state repo line:\n%s", vis, env)
		}
	}
	if env := string(scaffolded(t, "user")["op.env"]); !strings.Contains(env, "AWS_ACCESS_KEY_ID") {
		t.Errorf("s3 op.env lost the AWS lines:\n%s", env)
	}
}

// Every scaffolded variant validates in its own scope.
func TestInit_GitVariantsValidate(t *testing.T) {
	for _, vis := range []string{"public", "private", "all"} {
		useFakeGo(t)
		dir := filepath.Join(t.TempDir(), "github-config")
		if err := Init(dir, gitOpts(vis)); err != nil {
			t.Fatal(err)
		}
		probs, err := validate.TreeOptions(dir, githubyaml.FS, validate.Options{RunningVersion: "v0.1.0", Scope: vis})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range probs {
			t.Errorf("%s: validate: %s", vis, p)
		}
	}
}

// The runbook in a config repo names OpenTofu, never terraform, for the
// commands an operator types.
func TestReadme_RunbookSaysTofu(t *testing.T) {
	for name, o := range map[string]InitOptions{"user s3": opts("user"), "org s3": opts("org"), "user git": gitOpts("public"), "org git": {Owner: "acme-org", Kind: "org", State: "git", EngineVersion: "v0.1.0"}} {
		readme := string(scaffoldedWith(t, o)["README.md"])
		for _, bad := range []string{"terraform force-unlock", "terraform -chdir", "Terraform plans"} {
			if strings.Contains(readme, bad) {
				t.Errorf("%s README contains %q", name, bad)
			}
		}
	}
}

func TestReadme_GitStateSections(t *testing.T) {
	readme := string(scaffoldedWith(t, gitOpts("public"))["README.md"])
	for _, h := range []string{"CI", "State in git", "Rotate the state key", "After a suspected key leak", "Flip a repository's visibility", "Repositories excluded from adoption"} {
		if _, ok := section(readme, h); !ok {
			t.Errorf("git README lacks ### %s", h)
		}
	}
	s75, _ := section(readme, "After exit 75")
	for _, w := range []string{"state not pushed", "task -x state-push", "201"} {
		if !strings.Contains(s75, w) {
			t.Errorf("git README After exit 75 lacks %q:\n%s", w, s75)
		}
	}
	pat, _ := section(readme, "PAT rotation")
	for _, w := range []string{"GHYAML_READ_TOKEN", "GHYAML_WRITE_TOKEN"} {
		if !strings.Contains(pat, w) {
			t.Errorf("git README PAT rotation lacks %q:\n%s", w, pat)
		}
	}
	org := string(scaffoldedWith(t, InitOptions{Owner: "acme-org", Kind: "org", State: "git", EngineVersion: "v0.1.0"})["README.md"])
	// A partly failed rekey has pushed the files that did rekey: the keys
	// stay as they are until a rerun reports failed=0.
	for name, r := range map[string]string{"user": readme, "org": org} {
		rot, _ := section(r, "Rotate the state key")
		for _, w := range []string{"failed=0", "do not swap", "run the rekey again"} {
			if !strings.Contains(rot, w) {
				t.Errorf("%s git README Rotate the state key lacks %q:\n%s", name, w, rot)
			}
		}
	}
	// The post-purge check works in a clone without an upstream (a
	// bootstrapped one): it names the remote-tracking ref, not @{u}.
	leak, _ := section(readme, "After a suspected key leak")
	if strings.Contains(leak, "@{u}") || !strings.Contains(leak, "refs/remotes/origin/") {
		t.Errorf("git README post-purge check needs an upstream:\n%s", leak)
	}
	ci, ok := section(org, "CI")
	if !ok || !strings.Contains(ci, "not built yet") {
		t.Errorf("org git README CI section does not say org CI is not built yet:\n%s", ci)
	}
}

// The public-scope user config repo in git mode, the shape a public config
// repo starts from, as a golden tree (go test -update rewrites it).
func TestInitScaffold_UserGitPublic(t *testing.T) {
	got := scaffoldedWith(t, gitOpts("public"))
	compareTree(t, got, filepath.Join("testdata", "init_user_git_public"))
}

// subcommandOf is the github-yaml subcommand a Taskfile line runs, or "".
func subcommandOf(line string) string {
	_, rest, ok := strings.Cut(line, cli+" ")
	if !ok {
		return ""
	}
	return strings.Fields(rest)[0]
}

// In a public git-state config repo, export opens the private state
// repository before it reads anything, so it needs GITHUB_YAML_STATE_REPO
// (only in op.env) and a GITHUB_TOKEN for git (the op.env PAT), while its
// API reads keep the gh token. It never decrypts state, so the state keys
// op.env also holds never reach it. Every export line runs, with a fake op that
// resolves op.env, a fake gh and a fake go that prints what it got. No other
// line differs from the private-scope Taskfile.
func TestTaskfilePublicExportGetsStateRepoAndToken(t *testing.T) {
	pub := parseTaskfile(t, scaffoldedWith(t, gitOpts("public"))["Taskfile.yml"])
	priv := parseTaskfile(t, scaffoldedWith(t, gitOpts("private"))["Taskfile.yml"])
	exports := map[string]bool{}
	var lines []string
	for name, task := range pub.Tasks {
		if len(task.Cmds) != len(priv.Tasks[name].Cmds) {
			t.Errorf("task %s: %d lines in public, %d in private", name, len(task.Cmds), len(priv.Tasks[name].Cmds))
			continue
		}
		for i, line := range task.Cmds {
			if subcommandOf(line) == "export" {
				exports[name] = true
				lines = append(lines, line)
			} else if line != priv.Tasks[name].Cmds[i] {
				t.Errorf("task %s line %q differs from the private-scope %q", name, line, priv.Tasks[name].Cmds[i])
			}
		}
	}
	for _, name := range []string{"export", "adopt", "adopt-repo", "verify", "adopt-roundtrip", "accept"} {
		if !exports[name] {
			t.Errorf("task %s runs no export", name)
		}
	}

	bin := t.TempDir()
	for name, body := range map[string]string{
		"gh": "#!/bin/sh\n[ \"$*\" = 'auth token' ] && [ -z \"$GITHUB_TOKEN\" ] && echo gh-token\n",
		// op run --env-file=F -- cmd...: every KEY=op://... line of F is
		// set to resolved:<reference>, then cmd runs.
		"op": "#!/bin/sh\n[ \"$1\" = run ] || exit 9\nf=${2#--env-file=}\n[ \"$3\" = -- ] || exit 9\nshift 3\n" +
			"while IFS='=' read -r k v; do case $k in ''|'#'*) ;; *) export \"$k=resolved:$v\" ;; esac; done < \"$f\"\nexec \"$@\"\n",
		"go": "#!/bin/sh\necho \"args=$*\"\necho \"GH_TOKEN=$GH_TOKEN\"\necho \"GITHUB_TOKEN=$GITHUB_TOKEN\"\necho \"GITHUB_YAML_STATE_REPO=$GITHUB_YAML_STATE_REPO\"\n" +
			"echo \"GITHUB_YAML_STATE_KEY=${GITHUB_YAML_STATE_KEY-unset}\"\necho \"GITHUB_YAML_STATE_KEY_NEXT=${GITHUB_YAML_STATE_KEY_NEXT-unset}\"\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, opEnv, token string
	}{
		{"op.env with the PAT", "# comment\nGITHUB_TOKEN=op://test-vault/pat/credential\nGITHUB_YAML_STATE_REPO=op://test-vault/state/repo\n" +
			"GITHUB_YAML_STATE_KEY=op://test-vault/key/current\nGITHUB_YAML_STATE_KEY_NEXT=op://test-vault/key/next\n", "resolved:op://test-vault/pat/credential"},
		// No fallback to a GITHUB_TOKEN from the operator's shell.
		{"op.env without a PAT", "GITHUB_YAML_STATE_REPO=op://test-vault/state/repo\n", ""},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "op.env"), []byte(tc.opEnv), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			cmd := exec.Command("bash", "-c", strings.ReplaceAll(line, args, "--repo r"))
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "GITHUB_TOKEN=shell-token", "GH_TOKEN=shell-gh", "GITHUB_YAML_SOUND=0"}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Errorf("%s: %q: %v\n%s", tc.name, line, err, out)
				continue
			}
			for _, w := range []string{
				"GH_TOKEN=gh-token\n",
				"GITHUB_TOKEN=" + tc.token + "\n",
				"GITHUB_YAML_STATE_REPO=resolved:op://test-vault/state/repo\n",
				"GITHUB_YAML_STATE_KEY=unset\n",
				"GITHUB_YAML_STATE_KEY_NEXT=unset\n",
			} {
				if !strings.Contains(string(out), w) {
					t.Errorf("%s: %q: output lacks %q:\n%s", tc.name, line, w, out)
				}
			}
			if !strings.Contains(string(out), "args=tool github-yaml export") {
				t.Errorf("%s: %q did not run export:\n%s", tc.name, line, out)
			}
		}
	}
}

// An org config repo in git mode with scope public: export runs inside op
// run (with the state keys removed) while plan, plan-all, refresh and forget
// keep the gh token outside it, and the README and Taskfile comment say so
// with the gh token named as the subject of the plan sentence.
func TestInit_OrgGitPublicExportAndTokens(t *testing.T) {
	files := scaffoldedWith(t, InitOptions{Owner: "acme-org", Kind: "org", State: "git", Visibility: "public", EngineVersion: "v0.1.0"})
	tf := parseTaskfile(t, files["Taskfile.yml"])
	seen := map[string]bool{}
	for name, task := range tf.Tasks {
		for _, line := range task.Cmds {
			seen[subcommandOf(line)] = true
			inOp := strings.Contains(line, "op run --env-file=op.env -- env -u GITHUB_YAML_STATE_KEY -u GITHUB_YAML_STATE_KEY_NEXT ")
			switch sub := subcommandOf(line); sub {
			case "export":
				if !inOp || !strings.Contains(line, "GH_TOKEN=$t ") {
					t.Errorf("task %s: export line %q is not op run with the gh token and without the state keys", name, line)
				}
			case "plan", "plan-all", "refresh", "forget":
				if inOp || strings.Contains(line, "op run") || !strings.Contains(line, "GH_TOKEN=$t ") {
					t.Errorf("task %s: %s line %q does not run with the gh token outside op run", name, sub, line)
				}
			}
		}
	}
	for _, sub := range []string{"export", "plan", "plan-all", "refresh", "forget"} {
		if !seen[sub] {
			t.Errorf("no Taskfile line runs %s", sub)
		}
	}
	readme := string(files["README.md"])
	exp := strings.Index(readme, "`export` also opens\nthe private state repository")
	plan := strings.Index(readme, "`plan`, `plan-all`, `refresh` and `forget` also use the `gh` token\nfor the CLI's own reads")
	if exp < 0 || plan < exp {
		t.Errorf("README: the export op-run sentence (%d) and the plan gh-token sentence (%d) are missing or out of order", exp, plan)
	}
	if strings.Contains(readme, "So do `plan`") {
		t.Error("README still says \"So do `plan`\" after the export sentence")
	}
	if !strings.Contains(string(files["Taskfile.yml"]), "# plan, plan-all, refresh and forget use the gh token too:") {
		t.Error("Taskfile comment does not name the gh token for plan, plan-all, refresh and forget")
	}
}

// The engine is a public Go module: no scaffolded file sets up private-module
// access to it (Go env patterns, a git insteadOf token, a Dependabot registry
// or its secret). Every scaffolded file comes from templates/, so the
// templates are checked as written, every conditional branch included.
func TestScaffold_NoPrivateEngineAssumptions(t *testing.T) {
	entries, err := os.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	banned := []string{"GOPRIVATE", "GONOSUMDB", "GONOPROXY", "ENGINE_READ_TOKEN", "Engine read access", "insteadOf", "private Go module", "while the engine is private", "while github-yaml is private"}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join("templates", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range banned {
			if strings.Contains(strings.ToLower(string(b)), strings.ToLower(s)) {
				t.Errorf("templates/%s contains %q", e.Name(), s)
			}
		}
	}
}
