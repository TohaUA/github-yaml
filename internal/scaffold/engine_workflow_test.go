package scaffold

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/TohaUA/github-yaml/internal/export"
)

// The engine's reusable workflows (.github/workflows/ghyaml-*.yml), called
// from the thin callers init and upgrade render into a config repo. Every
// test here loops over the files present, so a new ghyaml-*.yml
// is covered as soon as it exists; a table keyed by file name fails for a
// file it does not list, so a new file has to be entered there too.

const (
	planApplyFile = "ghyaml-plan-apply.yml"
	rotateFile    = "ghyaml-rotate.yml"
	adoptFile     = "ghyaml-adopt.yml"
	updatecliFile = "ghyaml-updatecli.yml"
	testOwner     = "example-user"
	testRunner    = "example-runner-set"
)

// Two different well-formed plan digests.
var (
	digestA = strings.Repeat("ab", 32)
	digestB = strings.Repeat("cd", 32)
)

type engineFile struct {
	name string
	raw  []byte
	w    workflow
}

// engineWorkflows reads every ghyaml-*.yml of the engine repository.
func engineWorkflows(t *testing.T) []engineFile {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "ghyaml-*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no .github/workflows/ghyaml-*.yml in the engine repository")
	}
	sort.Strings(paths)
	var out []engineFile
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, engineFile{name: filepath.Base(p), raw: b, w: parseWorkflow(t, b)})
	}
	return out
}

// engineWorkflow is the engine workflow named name.
func engineWorkflow(t *testing.T, name string) engineFile {
	t.Helper()
	for _, f := range engineWorkflows(t) {
		if f.name == name {
			return f
		}
	}
	t.Fatalf("no engine workflow %s", name)
	return engineFile{}
}

// stepByName is the step named name in job.
func stepByName(t *testing.T, w workflow, job, name string) wfStep {
	t.Helper()
	j, ok := w.Jobs[job]
	if !ok {
		t.Fatalf("no job %s", job)
	}
	for _, s := range j.Steps {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("job %s has no step %q", job, name)
	return wfStep{}
}

// stepIndex is the position of the step named name in job, or -1.
func stepIndex(j wfJob, name string) int {
	return slices.IndexFunc(j.Steps, func(s wfStep) bool { return s.Name == name })
}

// runStepScript runs step s's run: script as GitHub's bash shell does (bash
// -e -o pipefail), in dir (a temp dir when ""), with env and a PATH of a
// fresh temp dir holding fakes (name → sh script body), then /usr/bin:/bin.
// It returns the combined output and the exit code.
func runStepScript(t *testing.T, s wfStep, dir string, env map[string]string, fakes map[string]string) (string, int) {
	t.Helper()
	if s.Run == "" {
		t.Fatalf("step %q has no run: script", s.Name)
	}
	bin := t.TempDir()
	for name, body := range fakes {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if dir == "" {
		dir = t.TempDir()
	}
	cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", s.Run)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + dir}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("step %q: %v", s.Name, err)
		}
		return string(out), ee.ExitCode()
	}
	return string(out), 0
}

// callCtx is the expression context of a called run: github.* is the
// caller's (event, ref, actor, live visibility), inputs are the caller's
// with: values, and needs.preflight.outputs.validate_only is filled from
// the preflight job's output expression, as a string, the way GitHub passes
// job outputs. Status functions: always() true, cancelled() false.
func callCtx(t *testing.T, w workflow, event, ref, actor, visibility string, inputs, plan map[string]any) map[string]any {
	t.Helper()
	ctx := runCtx(event, visibility, ref, inputs, plan)
	gh := ctx["github"].(map[string]any)
	gh["actor"] = actor
	gh["triggering_actor"] = actor
	gh["repository_owner"] = testOwner
	gh["workflow"] = "github-as-code"
	ev := gh["event"].(map[string]any)
	if event == "pull_request" {
		ev["pull_request"] = map[string]any{"head": map[string]any{"repo": map[string]any{"full_name": "example-user/github-config"}}}
	}
	ctx["()"] = map[string]any{"always": true, "cancelled": false}
	ctx["secrets"] = map[string]any{
		"GHYAML_READ_TOKEN": "read", "GHYAML_WRITE_TOKEN": "write", "GHYAML_STATE_KEY": "k:p",
		"GHYAML_STATE_KEY_NEXT": "k2:p", "GHYAML_STATE_REPO": "",
		"GHYAML_READ_APP_CLIENT_ID": "read-client-id", "GHYAML_READ_APP_KEY": "read-app-key",
		"GHYAML_WRITE_APP_CLIENT_ID": "write-client-id", "GHYAML_WRITE_APP_KEY": "write-app-key",
		"GHYAML_BILLING_EMAIL": "billing",
		// The Dependabot read App only: its write App's secrets belong to
		// the apply environments, and a job outside them that sees one fails.
		"GHYAML_DEPENDABOT_READ_APP_CLIENT_ID": "dep-read-client-id", "GHYAML_DEPENDABOT_READ_APP_KEY": "dep-read-app-key",
		// The v0.4.0 names, which a caller not yet upgraded still passes:
		// declared, never read (TestEngine_AppClientIDNotAppID).
		"GHYAML_READ_APP_ID": "read-app-id", "GHYAML_WRITE_APP_ID": "write-app-id",
	}
	// The App token steps' outputs (create-github-app-token), and the apply
	// job's org owner check, which passed. The read tokens of adopt's
	// export-plan job and rotate's purge token share the outputs of their
	// kind (orgSpecs).
	ctx["steps"] = map[string]any{
		"read_app":        map[string]any{"outputs": map[string]any{"token": "rtok", "installation-id": "41"}},
		"read_app_export": map[string]any{"outputs": map[string]any{"token": "rtok", "installation-id": "41"}},
		"read_app_plan":   map[string]any{"outputs": map[string]any{"token": "rtok", "installation-id": "41"}},
		"read_app_org":    map[string]any{"outputs": map[string]any{"token": "rtok", "installation-id": "41"}},
		"write_app":       map[string]any{"outputs": map[string]any{"token": "wtok", "installation-id": "42"}},
		"write_app_push":  map[string]any{"outputs": map[string]any{"token": "wptok", "installation-id": "42"}},
		"write_app_purge": map[string]any{"outputs": map[string]any{"token": "wptok", "installation-id": "42"}},
		"org_owner":       map[string]any{"outcome": "success"},
	}
	needs := ctx["needs"].(map[string]any)
	if pre, ok := w.Jobs["preflight"]; ok && pre.Outputs["validate_only"] != "" {
		v, err := evalExpr(pre.Outputs["validate_only"], ctx)
		if err != nil {
			t.Fatalf("preflight validate_only: %v", err)
		}
		needs["preflight"] = map[string]any{"outputs": map[string]any{"validate_only": fmt.Sprint(v)}}
	}
	return ctx
}

func callInputs(scope, digest string) map[string]any {
	return callInputsKind("user", scope, digest)
}

// callInputsKind is callInputs with the kind input (user or org).
func callInputsKind(kind, scope, digest string) map[string]any {
	return map[string]any{"runner": testRunner, "scope": scope, "approve_digest": digest, "kind": kind}
}

// withDependabotApps is in with the dependabot_apps input on
// (ci.dependabot_apps).
func withDependabotApps(in map[string]any) map[string]any {
	in["dependabot_apps"] = true
	return in
}

// callInputsUnsafe is callInputsKind with the unsafe input; an empty unsafe
// leaves it out, as a caller that does not pass it.
func callInputsUnsafe(kind, scope, digest, unsafe string) map[string]any {
	in := callInputsKind(kind, scope, digest)
	if unsafe != "" {
		in["unsafe"] = unsafe
	}
	return in
}

// runsIn reports whether an if: (a job's or a step's) is true in ctx; an
// empty if: is GitHub's implicit success(), true here.
func runsIn(t *testing.T, cond string, ctx map[string]any) bool {
	t.Helper()
	if strings.TrimSpace(cond) == "" {
		return true
	}
	v, err := evalExpr(cond, ctx)
	if err != nil {
		t.Fatalf("if %q: %v", cond, err)
	}
	return truthy(v)
}

// envIn is step s's env with every ${{ }} value evaluated in ctx. A value
// with text around its ${{ }} (OUT: ${{ runner.temp }}/adopt) gets each
// ${{ }} replaced by its value, as GitHub interpolates it.
func envIn(t *testing.T, s wfStep, ctx map[string]any) map[string]string {
	t.Helper()
	out := map[string]string{}
	for k, v := range s.Env {
		out[k] = exprSegment.ReplaceAllStringFunc(v, func(m string) string {
			r, err := evalExpr(m, ctx)
			if err != nil {
				t.Fatalf("step %q env %s: %v", s.Name, k, err)
			}
			if r == nil {
				return ""
			}
			return fmt.Sprint(r)
		})
	}
	return out
}

// exprSegment is one ${{ }} inside a value.
var exprSegment = regexp.MustCompile(`\$\{\{.*?\}\}`)

var secretRef = regexp.MustCompile(`secrets\.([A-Za-z0-9_]+)`)

// presenceOnly is a whole value that only tests secrets for non-empty: one
// ${{ }} of terms that compare secrets.X with the empty string (!=), joined
// by ||. It evaluates to true or false; no secret value reaches the step.
var presenceOnly = regexp.MustCompile(`^\$\{\{ secrets\.[A-Za-z0-9_]+ != '' (\|\| secrets\.[A-Za-z0-9_]+ != '' )*\}\}$`)

// stepSecrets are the secret names whose values step s's env and with: (a
// token step's inputs) reference; a presenceOnly value references none.
func stepSecrets(s wfStep) []string {
	var out []string
	vals := make([]string, 0, len(s.Env)+len(s.With))
	for _, v := range s.Env {
		vals = append(vals, v)
	}
	for _, v := range s.With {
		if str, ok := v.(string); ok {
			vals = append(vals, str)
		}
	}
	for _, v := range vals {
		if presenceOnly.MatchString(v) {
			continue
		}
		for _, m := range secretRef.FindAllStringSubmatch(v, -1) {
			out = append(out, m[1])
		}
	}
	return out
}

// readOutputs parses a $GITHUB_OUTPUT file (name=value and name<<DELIM
// blocks).
func readOutputs(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	lines := strings.Split(string(b), "\n")
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if k, d, ok := strings.Cut(l, "<<"); ok && !strings.Contains(k, "=") {
			var v []string
			for i++; i < len(lines) && lines[i] != d; i++ {
				v = append(v, lines[i])
			}
			if i == len(lines) {
				t.Fatalf("output %s: no closing delimiter %q", k, d)
			}
			out[k] = strings.Join(v, "\n")
			continue
		}
		if k, v, ok := strings.Cut(l, "="); ok {
			out[k] = v
		}
	}
	return out
}

func TestEngine_OnlyWorkflowCall(t *testing.T) {
	for _, f := range engineWorkflows(t) {
		if len(f.w.On) != 1 || f.w.On["workflow_call"] == nil {
			t.Errorf("%s: on = %v, want workflow_call only", f.name, f.w.On)
		}
	}
}

// Every step uses: line is a full commit SHA with a # vX.Y.Z comment
// (pinnedUses), and is one of the scaffold Actions pins.
func TestEngine_StepPinsAreScaffoldActions(t *testing.T) {
	pins := map[string]bool{}
	for _, v := range Actions {
		pins[v] = true
	}
	for _, f := range engineWorkflows(t) {
		n := 0
		for _, line := range strings.Split(string(f.raw), "\n") {
			l := strings.TrimPrefix(strings.TrimSpace(line), "- ")
			if !strings.HasPrefix(l, "uses:") {
				continue
			}
			n++
			if !pinnedUses.MatchString(l) {
				t.Errorf("%s: %q is not pinned by commit SHA with a # vX.Y.Z comment", f.name, l)
			}
			if !pins[strings.TrimPrefix(l, "uses: ")] {
				t.Errorf("%s: %q is not a scaffold.Actions pin", f.name, l)
			}
		}
		if n == 0 {
			t.Errorf("%s uses no action", f.name)
		}
	}
}

// The engine prefers GH_TOKEN; the workflows export only GITHUB_TOKEN.
func TestEngine_NoGHToken(t *testing.T) {
	for _, f := range engineWorkflows(t) {
		if _, ok := f.w.Env["GH_TOKEN"]; ok {
			t.Errorf("%s sets GH_TOKEN for every job", f.name)
		}
		for jn, j := range f.w.Jobs {
			if _, ok := j.Env["GH_TOKEN"]; ok {
				t.Errorf("%s job %s sets GH_TOKEN", f.name, jn)
			}
			for _, s := range j.Steps {
				if _, ok := s.Env["GH_TOKEN"]; ok || strings.Contains(s.Run, "GH_TOKEN") {
					t.Errorf("%s job %s step %q sets GH_TOKEN", f.name, jn, s.Name)
				}
			}
		}
	}
}

// No secrets: inherit, and no expression inside a run: script: inputs.*,
// github.event.* and every other value reach a script only through env.
func TestEngine_NoInheritNoInputsInRun(t *testing.T) {
	for _, f := range engineWorkflows(t) {
		for _, l := range bytes.Split(f.raw, []byte("\n")) {
			if l = bytes.TrimSpace(l); !bytes.HasPrefix(l, []byte("#")) && bytes.Contains(l, []byte("inherit")) {
				t.Errorf("%s: %q (secrets: inherit is never used)", f.name, l)
			}
		}
		for jn, j := range f.w.Jobs {
			if s, ok := j.Secrets.(string); ok {
				t.Errorf("%s job %s secrets: %s", f.name, jn, s)
			}
			for _, s := range j.Steps {
				for _, bad := range []string{"inputs.", "github.event.", "${{"} {
					if strings.Contains(s.Run, bad) {
						t.Errorf("%s job %s step %q: run: contains %q", f.name, jn, s.Name, bad)
					}
				}
			}
		}
	}
}

// The state secrets reach only the steps that run the engine on state (and
// the step that checks them non-empty), never a job's env, which every step
// of the job (checkout, setup-go, setup-opentofu, upload-artifact) would see.
func TestEngine_StateSecretsOnlyInStepEnv(t *testing.T) {
	want := map[string]map[string][]string{
		updatecliFile: {},
		planApplyFile: {
			"plan":  {"Secrets present", "Plan", "Pack plans"},
			"apply": {"Secrets present", "Plan again", "Unpack plans", "Apply", "Push state"},
		},
		rotateFile: {
			"rekey": {"Secrets present", "Rekey"},
		},
		adoptFile: {
			"export-plan": {"Secrets present", "Plan", "Plan the organization", "Push the baseline"},
		},
	}
	// repoOnly are the steps that get GHYAML_STATE_REPO and no other state
	// secret: adopt's Export opens the state clone of a public-scope
	// adoption to commit the baseline, which is not encrypted, so it never
	// holds the state key.
	repoOnly := map[string]map[string][]string{
		adoptFile: {"export-plan": {"Export"}},
	}
	for _, f := range engineWorkflows(t) {
		for jn, names := range repoOnly[f.name] {
			for _, n := range names {
				got := stepSecrets(stepByName(t, f.w, jn, n))
				var state []string
				for _, s := range got {
					if strings.HasPrefix(s, "GHYAML_STATE_") {
						state = append(state, s)
					}
				}
				if !slices.Equal(state, []string{"GHYAML_STATE_REPO"}) {
					t.Errorf("%s job %s step %q state secrets = %v, want only GHYAML_STATE_REPO", f.name, jn, n, state)
				}
			}
		}
	}
	for _, f := range engineWorkflows(t) {
		jobs, ok := want[f.name]
		if !ok {
			t.Errorf("%s: no state-secret step list in this test", f.name)
			continue
		}
		for jn, j := range f.w.Jobs {
			for k, v := range j.Env {
				if strings.Contains(v, "secrets.") {
					t.Errorf("%s job %s puts %s in job env", f.name, jn, k)
				}
			}
			for _, s := range j.Steps {
				var key bool
				for _, n := range stepSecrets(s) {
					if !strings.HasPrefix(n, "GHYAML_STATE_") {
						continue
					}
					key = key || n == "GHYAML_STATE_KEY"
					if n == "GHYAML_STATE_REPO" && slices.Contains(repoOnly[f.name][jn], s.Name) {
						continue
					}
					if !slices.Contains(jobs[jn], s.Name) {
						t.Errorf("%s job %s step %q gets state secret %s", f.name, jn, s.Name, n)
					}
				}
				if slices.Contains(jobs[jn], s.Name) && !key {
					t.Errorf("%s job %s step %q lacks the state key", f.name, jn, s.Name)
				}
			}
		}
	}
}

// Every job has a timeout below GitHub's 6 h default; the engine jobs stay
// above the CLI's 2h retry budget for each engine command they run.
func TestEngine_EveryJobHasATimeout(t *testing.T) {
	engine := map[string]bool{"plan": true, "apply": true, "rekey": true, "export-plan": true}
	for _, f := range engineWorkflows(t) {
		for jn, j := range f.w.Jobs {
			m := j.TimeoutMinutes
			switch {
			case m <= 0 || m >= 360:
				t.Errorf("%s job %s timeout-minutes = %d, want 1..359", f.name, jn, m)
			case engine[jn] && m <= 120:
				t.Errorf("%s job %s timeout-minutes = %d, want more than the 2h retry budget", f.name, jn, m)
			case jn == "apply" && m <= 240:
				t.Errorf("%s job apply timeout-minutes = %d, want more than two 2h retry budgets", f.name, m)
			}
		}
	}
}

func TestEngine_RunsOnInputRunner(t *testing.T) {
	for _, f := range engineWorkflows(t) {
		for jn, j := range f.w.Jobs {
			if j.RunsOn != "${{ inputs.runner }}" {
				t.Errorf("%s job %s runs-on = %v, want ${{ inputs.runner }}", f.name, jn, j.RunsOn)
			}
		}
	}
}

// A called job without permissions: would inherit the calling job's grant
// (write, for adopt), so every job declares its own.
func TestEngine_JobPermissionsExplicit(t *testing.T) {
	for _, f := range engineWorkflows(t) {
		for jn, j := range f.w.Jobs {
			want := map[string]any{"contents": "read"}
			if f.name == adoptFile && jn == "open-pr" {
				want = map[string]any{"contents": "write", "pull-requests": "write"}
			}
			got, _ := j.Permissions.(map[string]any)
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%s job %s permissions = %v, want %v", f.name, jn, j.Permissions, want)
			}
		}
	}
}

// github.workflow in a called file is the caller's name, so a called file
// sets no workflow-level concurrency; the state group stays on the jobs
// that write state (apply, rekey) and never cancels the job holding it.
func TestEngine_NoWorkflowConcurrency(t *testing.T) {
	stateJob := map[string]string{planApplyFile: "apply", rotateFile: "rekey", adoptFile: "", updatecliFile: ""}
	for _, f := range engineWorkflows(t) {
		var top map[string]any
		if err := yaml.Unmarshal(f.raw, &top); err != nil {
			t.Fatal(err)
		}
		if _, ok := top["concurrency"]; ok {
			t.Errorf("%s sets workflow-level concurrency", f.name)
		}
		sj, ok := stateJob[f.name]
		if !ok {
			t.Errorf("%s: no state job entry in this test", f.name)
		}
		for jn, j := range f.w.Jobs {
			c := j.Concurrency
			if jn == sj {
				if c.Group != "state" || c.CancelInProgress {
					t.Errorf("%s job %s concurrency = %+v, want group state, no cancel", f.name, jn, c)
				}
			} else if c.Group != "" {
				t.Errorf("%s job %s is in concurrency group %q", f.name, jn, c.Group)
			}
		}
	}
}

// The workflow_call contract the callers fit (plan Tasks 10a–10c table).
func TestEngine_WorkflowCallContract(t *testing.T) {
	type contract struct {
		inputs, required, secrets, reqSecrets, outputs []string
	}
	want := map[string]contract{
		updatecliFile: {
			inputs: []string{"runner"}, required: []string{"runner"},
			secrets:    []string{"GHYAML_UPDATE_APP_CLIENT_ID", "GHYAML_UPDATE_APP_KEY"},
			reqSecrets: []string{"GHYAML_UPDATE_APP_CLIENT_ID", "GHYAML_UPDATE_APP_KEY"},
		},
		planApplyFile: {
			inputs:   []string{"approve_digest", "dependabot_apps", "kind", "runner", "scope", "unsafe"},
			required: []string{"runner", "scope"},
			secrets: []string{"GHYAML_BILLING_EMAIL", "GHYAML_DEPENDABOT_READ_APP_CLIENT_ID", "GHYAML_DEPENDABOT_READ_APP_KEY",
				"GHYAML_DEPENDABOT_WRITE_APP_CLIENT_ID", "GHYAML_DEPENDABOT_WRITE_APP_KEY", "GHYAML_READ_APP_CLIENT_ID", "GHYAML_READ_APP_ID", "GHYAML_READ_APP_KEY", "GHYAML_READ_TOKEN",
				"GHYAML_STATE_KEY", "GHYAML_STATE_REPO", "GHYAML_WRITE_APP_CLIENT_ID", "GHYAML_WRITE_APP_ID", "GHYAML_WRITE_APP_KEY", "GHYAML_WRITE_TOKEN"},
			reqSecrets: []string{"GHYAML_STATE_KEY"},
			outputs:    []string{"changes", "class", "plan_digest"},
		},
		// v0.5.0: kind org relaxes the two PATs to optional; each job's
		// Secrets present still requires them for kind user.
		rotateFile: {
			inputs:   []string{"kind", "purge_history", "runner", "scope"},
			required: []string{"runner", "scope"},
			secrets: []string{"GHYAML_READ_APP_CLIENT_ID", "GHYAML_READ_APP_KEY", "GHYAML_READ_TOKEN", "GHYAML_STATE_KEY", "GHYAML_STATE_KEY_NEXT",
				"GHYAML_STATE_REPO", "GHYAML_WRITE_APP_CLIENT_ID", "GHYAML_WRITE_APP_KEY", "GHYAML_WRITE_TOKEN"},
			reqSecrets: []string{"GHYAML_STATE_KEY", "GHYAML_STATE_KEY_NEXT"},
		},
		// v0.5.0: kind org relaxes the read PAT to optional; each job's
		// Secrets present still requires it for kind user. No write secret.
		// GHYAML_STATE_REPO (optional) names the state repository of a
		// public-scope adoption.
		adoptFile: {
			inputs:   []string{"kind", "repos", "runner", "scope"},
			required: []string{"repos", "runner", "scope"},
			secrets: []string{"GHYAML_BILLING_EMAIL", "GHYAML_READ_APP_CLIENT_ID", "GHYAML_READ_APP_KEY", "GHYAML_READ_TOKEN", "GHYAML_STATE_KEY",
				"GHYAML_STATE_REPO"},
			reqSecrets: []string{"GHYAML_STATE_KEY"},
		},
	}
	keys := func(m map[string]any, onlyRequired bool) []string {
		var out []string
		for k, v := range m {
			r, _ := v.(map[string]any)
			if !onlyRequired || r["required"] == true {
				out = append(out, k)
			}
		}
		sort.Strings(out)
		return out
	}
	for _, f := range engineWorkflows(t) {
		c, ok := want[f.name]
		if !ok {
			t.Errorf("%s: no contract in this test", f.name)
			continue
		}
		wc, _ := f.w.On["workflow_call"].(map[string]any)
		in, _ := wc["inputs"].(map[string]any)
		sec, _ := wc["secrets"].(map[string]any)
		out, _ := wc["outputs"].(map[string]any)
		for name, pair := range map[string][2][]string{
			"inputs":           {keys(in, false), c.inputs},
			"required inputs":  {keys(in, true), c.required},
			"secrets":          {keys(sec, false), c.secrets},
			"required secrets": {keys(sec, true), c.reqSecrets},
			"outputs":          {keys(out, false), c.outputs},
		} {
			if !slices.Equal(pair[0], pair[1]) {
				t.Errorf("%s %s = %v, want %v", f.name, name, pair[0], pair[1])
			}
		}
		if f.name == rotateFile {
			ph, _ := in["purge_history"].(map[string]any)
			if ph["type"] != "boolean" || ph["default"] != false {
				t.Errorf("purge_history input = %v, want boolean default false", ph)
			}
			// A caller without kind (every caller before v0.5.0) is kind
			// user; the declaration is plan-apply's, word for word.
			k, _ := in["kind"].(map[string]any)
			if k["type"] != "string" || k["default"] != "user" || k["required"] != false {
				t.Errorf("rotate kind input = %v, want optional string default \"user\"", k)
			}
			pwc, _ := engineWorkflow(t, planApplyFile).w.On["workflow_call"].(map[string]any)
			pin, _ := pwc["inputs"].(map[string]any)
			if fmt.Sprint(k) != fmt.Sprint(pin["kind"]) {
				t.Errorf("rotate kind input = %v, want plan-apply's %v", k, pin["kind"])
			}
		}
		if f.name == adoptFile {
			r, _ := in["repos"].(map[string]any)
			if r["type"] != "string" {
				t.Errorf("repos input = %v, want a string", r)
			}
			// A caller without kind is kind user; plan-apply's declaration,
			// word for word.
			k, _ := in["kind"].(map[string]any)
			if k["type"] != "string" || k["default"] != "user" || k["required"] != false {
				t.Errorf("adopt kind input = %v, want optional string default \"user\"", k)
			}
			pwc, _ := engineWorkflow(t, planApplyFile).w.On["workflow_call"].(map[string]any)
			pin, _ := pwc["inputs"].(map[string]any)
			if fmt.Sprint(k) != fmt.Sprint(pin["kind"]) {
				t.Errorf("adopt kind input = %v, want plan-apply's %v", k, pin["kind"])
			}
		}
		if f.name == planApplyFile {
			ad, _ := in["approve_digest"].(map[string]any)
			if ad["type"] != "string" || ad["default"] != "" {
				t.Errorf("approve_digest input = %v, want string default \"\"", ad)
			}
			// A caller without kind (every v0.3.x caller) is kind user.
			k, _ := in["kind"].(map[string]any)
			if k["type"] != "string" || k["default"] != "user" {
				t.Errorf("kind input = %v, want string default \"user\"", k)
			}
			// A caller without unsafe (every caller of a config without
			// ci.unsafe auto) holds unsafe plans, as before.
			u, _ := in["unsafe"].(map[string]any)
			if u["type"] != "string" || u["default"] != "hold" {
				t.Errorf("unsafe input = %v, want string default \"hold\"", u)
			}
			for _, o := range c.outputs {
				v, _ := out[o].(map[string]any)
				if v["value"] != "${{ jobs.plan.outputs."+o+" }}" {
					t.Errorf("output %s value = %v, want the plan job's output", o, v["value"])
				}
			}
		}
	}
}

// One ENGINE_VERSION for all engine workflows, a release version without a
// prerelease suffix (scripts/check-release.sh holds it equal to the
// release tag); every job runs Engine version,
// with no if: and no secret, before Secrets present.
func TestEngine_VersionAgrees(t *testing.T) {
	re := regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
	versions := map[string]bool{}
	var skew, secrets string
	for _, f := range engineWorkflows(t) {
		v := f.w.Env["ENGINE_VERSION"]
		if !re.MatchString(v) {
			t.Errorf("%s ENGINE_VERSION = %q, want vX.Y.Z", f.name, v)
		}
		versions[v] = true
		for jn, j := range f.w.Jobs {
			ev := stepIndex(j, "Engine version")
			if ev < 0 {
				t.Errorf("%s job %s has no Engine version step", f.name, jn)
				continue
			}
			s := j.Steps[ev]
			if s.If != "" || len(stepSecrets(s)) > 0 {
				t.Errorf("%s job %s Engine version has if %q or a secret", f.name, jn, s.If)
			}
			if sp := stepIndex(j, "Secrets present"); sp >= 0 && sp < ev {
				t.Errorf("%s job %s runs Secrets present before Engine version", f.name, jn)
			}
			for i, prior := range j.Steps[:ev] {
				if len(stepSecrets(prior)) > 0 {
					t.Errorf("%s job %s step %d %q uses a secret before Engine version", f.name, jn, i, prior.Name)
				}
			}
			if skew == "" {
				skew = s.Run
			} else if s.Run != skew {
				t.Errorf("%s job %s Engine version script differs from the others", f.name, jn)
			}
			if sp := stepIndex(j, "Secrets present"); sp >= 0 {
				if secrets == "" {
					secrets = j.Steps[sp].Run
				} else if j.Steps[sp].Run != secrets {
					t.Errorf("%s job %s Secrets present script differs from the others", f.name, jn)
				}
			}
		}
	}
	if len(versions) != 1 {
		t.Errorf("engine workflows carry %d ENGINE_VERSIONs: %v", len(versions), versions)
	}
}

// The skew check: the go.mod version, minus any prerelease suffix, must
// equal ENGINE_VERSION. A fake go (not testdata/bin/go, which fakes go mod
// init) answers go list -m.
func TestEngine_SkewScript(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	s := stepByName(t, f.w, "plan", "Engine version")
	fake := map[string]string{"go": `if [ "$1 $2" = "list -m" ]; then echo "$FAKE_VERSION"; exit 0; fi; exit 2`}
	for v, want := range map[string]int{"v0.3.0": 0, "v0.3.0-rc.1": 0, "v0.3.1": 1, "v0.2.6": 1} {
		out, code := runStepScript(t, s, "", map[string]string{"ENGINE_VERSION": "v0.3.0", "FAKE_VERSION": v}, fake)
		if code != want {
			t.Errorf("go.mod %s: exit %d, want %d\n%s", v, code, want, out)
		}
		if want == 1 {
			msg := "engine workflow v0.3.0 ≠ go.mod " + v + "; run `go tool github-yaml upgrade`"
			if !strings.Contains(out, msg) {
				t.Errorf("go.mod %s: output lacks %q:\n%s", v, msg, out)
			}
		}
	}
	if out, code := runStepScript(t, s, "", map[string]string{"ENGINE_VERSION": "v0.3.0"}, map[string]string{"go": "exit 1"}); code == 0 {
		t.Errorf("a failing go list passed:\n%s", out)
	}
}

// Secrets present: one script for every job, which checks each name in
// NEED; GHYAML_STATE_REPO only when SCOPE is public. In each job it comes
// before the first step that holds a secret and names every secret the job
// uses, and in each gating context it runs whenever such a step runs.
func TestEngine_SecretsCheckedBeforeUse(t *testing.T) {
	for _, f := range engineWorkflows(t) {
		if f.name == updatecliFile {
			continue // Dedicated PR updater has no state credentials or apply jobs.
		}
		for jn, j := range f.w.Jobs {
			used := map[string]bool{}
			first := -1
			for i, s := range j.Steps {
				for _, n := range stepSecrets(s) {
					if s.Name != "Secrets present" {
						used[n] = true
						if first < 0 {
							first = i
						}
					}
				}
			}
			if first < 0 {
				continue
			}
			sp := stepIndex(j, "Secrets present")
			if sp < 0 || sp > first {
				t.Errorf("%s job %s: Secrets present at %d, first secret-bearing step at %d", f.name, jn, sp, first)
				continue
			}
			s := j.Steps[sp]
			need := strings.Fields(s.Env["NEED"])
			var named []string
			for k, v := range s.Env {
				if strings.HasPrefix(k, "GHYAML_") {
					named = append(named, k)
					if v != "${{ secrets."+k+" }}" {
						t.Errorf("%s job %s Secrets present %s = %q", f.name, jn, k, v)
					}
				}
			}
			sort.Strings(named)
			if !slices.Equal(slices.Sorted(slices.Values(need)), named) {
				t.Errorf("%s job %s Secrets present NEED %v, env %v", f.name, jn, need, named)
			}
			for n := range used {
				if !slices.Contains(need, n) {
					t.Errorf("%s job %s uses %s; Secrets present does not check it", f.name, jn, n)
				}
			}
			if s.Env["SCOPE"] != "${{ inputs.scope }}" {
				t.Errorf("%s job %s Secrets present SCOPE = %q", f.name, jn, s.Env["SCOPE"])
			}
			// The jobs of a file with an orgSpecs row pass the kind; the
			// other files have none, and the script reads a missing KIND as
			// user.
			kinds := []string{""}
			if _, ok := orgSpecs[f.name]; ok {
				if s.Env["KIND"] != "${{ inputs.kind }}" {
					t.Errorf("%s job %s Secrets present KIND = %q, want ${{ inputs.kind }}", f.name, jn, s.Env["KIND"])
				}
				kinds = []string{"user", "org"}
			}
			// The script: every name of the kind non-empty; STATE_REPO only
			// in public.
			for _, kind := range kinds {
				full := map[string]string{"NEED": s.Env["NEED"], "SCOPE": "private"}
				if kind != "" {
					full["KIND"] = kind
				}
				// The Dependabot App secrets are checked only when the
				// caller opted in (inputs.dependabot_apps).
				optIn := slices.ContainsFunc(need, dependabotSecret)
				if optIn {
					if s.Env["DEPENDABOT_APPS"] != "${{ inputs.dependabot_apps }}" {
						t.Errorf("%s job %s Secrets present DEPENDABOT_APPS = %q, want ${{ inputs.dependabot_apps }}", f.name, jn, s.Env["DEPENDABOT_APPS"])
					}
					full["DEPENDABOT_APPS"] = "true"
				}
				for _, n := range need {
					full[n] = "x"
				}
				if optIn {
					off := map[string]string{"DEPENDABOT_APPS": "false"}
					for k, v := range full {
						if !dependabotSecret(k) && k != "DEPENDABOT_APPS" {
							off[k] = v
						}
					}
					if out, code := runStepScript(t, s, "", off, nil); code != 0 {
						t.Errorf("%s job %s kind %q: no Dependabot App secret without the opt-in, exit %d\n%s", f.name, jn, kind, code, out)
					}
				}
				if out, code := runStepScript(t, s, "", full, nil); code != 0 {
					t.Errorf("%s job %s kind %q: all secrets set, exit %d\n%s", f.name, jn, kind, code, out)
				}
				for _, n := range need {
					for _, scope := range []string{"private", "public"} {
						env := map[string]string{}
						for k, v := range full {
							env[k] = v
						}
						env[n], env["SCOPE"] = "", scope
						out, code := runStepScript(t, s, "", env, nil)
						want := 1
						switch {
						case kind == "org" && userOnlySecret[n], kind != "org" && orgOnlySecret[n]:
							want = 0
						case n == "GHYAML_STATE_REPO" && scope != "public":
							want = 0
						}
						if code != want {
							t.Errorf("%s job %s kind %q: %s empty in scope %s: exit %d, want %d\n%s", f.name, jn, kind, n, scope, code, want, out)
						}
						if want == 1 && !strings.Contains(out, "::error::"+n+" is empty") {
							t.Errorf("%s job %s kind %q: %s empty: output lacks the ::error:: line:\n%s", f.name, jn, kind, n, out)
						}
					}
				}
			}
		}
		// Gating contexts (docs/ci.md#gating).
		plan := map[string]any{"changes": "true", "class": "unsafe", "plan_digest": digestA}
		gating := map[string]map[string]any{}
		for _, kind := range []string{"user", "org"} {
			gating[kind+" dependabot PR"] = callCtx(t, f.w, "pull_request", "refs/pull/1/merge", "dependabot[bot]", "private", callInputsKind(kind, "private", ""), plan)
			gating[kind+" owner PR"] = callCtx(t, f.w, "pull_request", "refs/pull/1/merge", testOwner, "private", callInputsKind(kind, "private", ""), plan)
			gating[kind+" push"] = callCtx(t, f.w, "push", "refs/heads/main", testOwner, "private", callInputsKind(kind, "private", ""), plan)
			gating[kind+" schedule"] = callCtx(t, f.w, "schedule", "refs/heads/main", testOwner, "private", callInputsKind(kind, "private", ""), plan)
			gating[kind+" dispatch"] = callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", testOwner, "private", callInputsKind(kind, "private", digestA), plan)
			// The same runs with the Dependabot Apps on, so their token
			// steps are in play.
			gating[kind+" dependabot PR, apps"] = callCtx(t, f.w, "pull_request", "refs/pull/1/merge", "dependabot[bot]", "private", withDependabotApps(callInputsKind(kind, "private", "")), plan)
			gating[kind+" owner PR, apps"] = callCtx(t, f.w, "pull_request", "refs/pull/1/merge", testOwner, "private", withDependabotApps(callInputsKind(kind, "private", "")), plan)
			gating[kind+" push, apps"] = callCtx(t, f.w, "push", "refs/heads/main", testOwner, "private", withDependabotApps(callInputsKind(kind, "private", "")), plan)
			gating[kind+" push, apps, public"] = callCtx(t, f.w, "push", "refs/heads/main", testOwner, "public", withDependabotApps(callInputsKind(kind, "public", "")), plan)
		}
		for name, ctx := range gating {
			for jn, j := range f.w.Jobs {
				sp := stepIndex(j, "Secrets present")
				for _, s := range j.Steps {
					if s.Name == "Secrets present" || len(stepSecrets(s)) == 0 || !runsIn(t, s.If, ctx) {
						continue
					}
					if sp < 0 || !runsIn(t, j.Steps[sp].If, ctx) {
						t.Errorf("%s %s: job %s step %q runs with a secret, Secrets present does not", f.name, name, jn, s.Name)
					}
				}
			}
		}
	}
}

// dependabotSecret reports a secret of the two Dependabot Apps
// (ci.dependabot_apps).
func dependabotSecret(n string) bool { return strings.HasPrefix(n, "GHYAML_DEPENDABOT_") }

// ci.dependabot_apps: each plan-all and apply-all step takes the token of a
// Dependabot App minted next to it, as GITHUB_YAML_DEPENDABOT_TOKEN:
// the read App for Plan and Plan again, the write App for Apply alone. The
// token steps run only with the input, and where their step runs. The write
// App's secrets reach the apply job only, and Secrets present refuses one
// that a job outside the apply environments can see.
func TestEngine_DependabotApps(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	for _, tc := range []struct{ job, step, token, app, cond string }{
		{"plan", "Plan", "Dependabot read App token", "READ", "inputs.dependabot_apps && needs.preflight.outputs.validate_only != 'true' && steps.stacks.outputs.none != 'true'"},
		{"apply", "Plan again", "Dependabot read App token", "READ", "inputs.dependabot_apps && (inputs.scope == 'public' || github.event.repository.visibility == 'public' || needs.plan.outputs.plan_attempt != github.run_attempt)"},
		{"apply", "Apply", "Dependabot write App token", "WRITE", "inputs.dependabot_apps && (inputs.kind != 'org' || steps.org_owner.outcome == 'success')"},
	} {
		j := f.w.Jobs[tc.job]
		tok := stepByName(t, f.w, tc.job, tc.token)
		use := stepByName(t, f.w, tc.job, tc.step)
		// Next to its use: only the kind org token step sits between.
		if i := stepIndex(j, tc.step); stepIndex(j, tc.token) != i-2 || !strings.Contains(j.Steps[i-1].If, "inputs.kind == 'org'") {
			t.Errorf("%s: %q is not next to %q, before the kind org token step", tc.job, tc.token, tc.step)
		}
		if pin, _, _ := strings.Cut(Actions["create-github-app-token"], " #"); pin == "" || tok.Uses != pin {
			t.Errorf("%s %q uses %q, want the scaffold pin", tc.job, tc.token, tok.Uses)
		}
		if _, ok := tok.With["app-id"]; ok {
			t.Errorf("%s %q passes the deprecated app-id input", tc.job, tc.token)
		}
		if _, ok := tok.With["repositories"]; ok {
			t.Errorf("%s %q limits repositories", tc.job, tc.token)
		}
		if tok.If != tc.cond {
			t.Errorf("%s %q if = %q, want %q", tc.job, tc.token, tok.If, tc.cond)
		}
		pre := "${{ secrets.GHYAML_DEPENDABOT_" + tc.app + "_APP_"
		if !strings.HasPrefix(tok.Uses, "actions/create-github-app-token@") || tok.With["client-id"] != pre+"CLIENT_ID }}" ||
			tok.With["private-key"] != pre+"KEY }}" || tok.With["owner"] != "${{ github.repository_owner }}" {
			t.Errorf("%s %q uses %q with %v", tc.job, tc.token, tok.Uses, tok.With)
		}
		if want := "${{ steps." + tok.ID + ".outputs.token }}"; use.Env["GITHUB_YAML_DEPENDABOT_TOKEN"] != want {
			t.Errorf("%s %q GITHUB_YAML_DEPENDABOT_TOKEN = %q, want %q", tc.job, tc.step, use.Env["GITHUB_YAML_DEPENDABOT_TOKEN"], want)
		}
	}
	for jn, j := range f.w.Jobs {
		for _, s := range j.Steps {
			for _, n := range stepSecrets(s) {
				if strings.HasPrefix(n, "GHYAML_DEPENDABOT_WRITE_APP_") && jn != "apply" && s.Name != "Secrets present" {
					t.Errorf("job %s step %q takes %s; only the apply job may", jn, s.Name, n)
				}
			}
		}
	}
	sp := stepByName(t, f.w, "plan", "Secrets present")
	if want := "${{ secrets.GHYAML_DEPENDABOT_WRITE_APP_CLIENT_ID != '' || secrets.GHYAML_DEPENDABOT_WRITE_APP_KEY != '' }}"; sp.Env["DEPENDABOT_WRITE_SECRET_OUTSIDE_APPLY"] != want {
		t.Errorf("plan Secrets present DEPENDABOT_WRITE_SECRET_OUTSIDE_APPLY = %q, want %q", sp.Env["DEPENDABOT_WRITE_SECRET_OUTSIDE_APPLY"], want)
	}
	env := map[string]string{"NEED": "", "SCOPE": "private", "KIND": "user", "DEPENDABOT_WRITE_SECRET_OUTSIDE_APPLY": "true"}
	if out, code := runStepScript(t, sp, "", env, nil); code != 1 || !strings.Contains(out, "GHYAML_DEPENDABOT_WRITE_APP_*") {
		t.Errorf("a Dependabot write App secret outside the apply environments: exit %d, want 1 and its ::error:: line\n%s", code, out)
	}
}

// A Dependabot run gets no secrets: skew and validate only.
// Its rebase of a gomod PR the owner already fixed with upgrade goes green.
func TestEngine_DependabotValidateOnly(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	for _, kind := range []string{"user", "org"} {
		t.Run(kind, func(t *testing.T) { testDependabotValidateOnly(t, f, callInputsKind(kind, "private", "")) })
		t.Run(kind+" with the Dependabot Apps", func(t *testing.T) {
			testDependabotValidateOnly(t, f, withDependabotApps(callInputsKind(kind, "private", "")))
		})
	}
}

func testDependabotValidateOnly(t *testing.T, f engineFile, inputs map[string]any) {
	ctx := callCtx(t, f.w, "pull_request", "refs/pull/1/merge", "dependabot[bot]", "private", inputs, nil)
	for _, jn := range []string{"preflight", "plan"} {
		j := f.w.Jobs[jn]
		if !runsIn(t, j.If, ctx) {
			t.Errorf("job %s does not run for Dependabot", jn)
		}
		mustRun := []string{"Engine version"}
		if jn == "plan" {
			mustRun = append(mustRun, "Validate")
		}
		for _, n := range mustRun {
			if !runsIn(t, stepByName(t, f.w, jn, n).If, ctx) {
				t.Errorf("job %s: %s skipped for Dependabot", jn, n)
			}
		}
		for _, s := range j.Steps {
			if (s.Name == "Secrets present" || len(stepSecrets(s)) > 0 || strings.HasPrefix(s.Uses, "actions/create-github-app-token@")) && runsIn(t, s.If, ctx) {
				t.Errorf("job %s: step %q runs for Dependabot", jn, s.Name)
			}
		}
	}
	if v := stepByName(t, f.w, "plan", "Validate"); len(stepSecrets(v)) > 0 {
		t.Error("Validate holds a secret")
	}
}

// approveStep is the apply job's Approve step.
func approveStep(t *testing.T) wfStep {
	return stepByName(t, engineWorkflow(t, planApplyFile).w, "apply", "Approve")
}

func TestEngine_ApproveCheckScript(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	s := approveStep(t)
	apply := f.w.Jobs["apply"]
	ap, pa, al := stepIndex(apply, "Approve"), stepIndex(apply, "Plan again"), stepIndex(apply, "Apply")
	if ap < 0 || pa < 0 || al < 0 || ap > pa || pa > al {
		t.Errorf("apply steps: Approve %d, Plan again %d, Apply %d; want that order", ap, pa, al)
	}
	// The saved-plans path (scope and visibility not public): the plans are
	// downloaded and unpacked only after Approve, and before the owner check
	// that guards the write App token.
	order := []string{"Approve", "Download plans", "Unpack plans", "Started by an organization owner", "Write App token", "Apply"}
	for i := 1; i < len(order); i++ {
		a, b := stepIndex(apply, order[i-1]), stepIndex(apply, order[i])
		if a < 0 || b < 0 || a > b {
			t.Errorf("apply steps: %s %d, %s %d; want %v in that order", order[i-1], a, order[i], b, order)
		}
	}
	for i, prior := range apply.Steps[:ap] {
		if prior.Name != "Secrets present" && len(stepSecrets(prior)) > 0 {
			t.Errorf("apply step %d %q holds a secret before Approve", i, prior.Name)
		}
	}
	if s.Env["VIS"] != "${{ github.event.repository.visibility }}" {
		t.Errorf("Approve VIS = %q, want the live visibility", s.Env["VIS"])
	}
	for k, v := range s.Env {
		if strings.Contains(v, "inputs.scope") {
			t.Errorf("Approve env %s derives from inputs.scope: %q", k, v)
		}
	}
	for k, want := range map[string]string{
		"APPROVE":          "${{ inputs.approve_digest }}",
		"WANT":             "${{ needs.plan.outputs.plan_digest }}",
		"CLASS":            "${{ needs.plan.outputs.class }}",
		"UNSAFE":           "${{ inputs.unsafe }}",
		"KIND":             "${{ inputs.kind }}",
		"ACTOR":            "${{ github.actor }}",
		"OWNER":            "${{ github.repository_owner }}",
		"TRIGGERING_ACTOR": "${{ github.triggering_actor }}",
	} {
		if s.Env[k] != want {
			t.Errorf("Approve %s = %q, want %q", k, s.Env[k], want)
		}
	}
	const format = "approve_digest must be the 64 lowercase hex digits printed by the held run"
	const differs = "plan differs from the approved digest; nothing applied"
	d := digestA
	for _, tc := range []struct {
		approve, class, vis string
		code                int
		msg                 string
	}{
		{"", "safe", "private", 0, ""},
		{"", "unsafe", "private", 1, differs},
		{d, "unsafe", "private", 0, ""},
		{d, "safe", "private", 0, ""},
		{digestB, "safe", "private", 1, differs},
		{digestB, "unsafe", "public", 1, differs},
		{"", "unsafe", "public", 0, ""},
		{d, "unsafe", "public", 0, ""},
		{"sha256:" + d, "unsafe", "private", 1, format},
		{"sha256:" + d, "safe", "public", 1, format},
		{strings.ToUpper(d), "unsafe", "private", 1, format},
		{strings.ToUpper(d), "safe", "public", 1, format},
		{d[:63], "safe", "private", 1, format},
		{d + "\n" + d, "safe", "private", 1, format},
		{" " + d, "safe", "private", 1, format},
	} {
		// UNSAFE hold, or absent, is today's gate.
		for _, unsafe := range []string{"", "hold"} {
			out, code := runStepScript(t, s, "", map[string]string{"APPROVE": tc.approve, "WANT": d, "CLASS": tc.class, "VIS": tc.vis, "UNSAFE": unsafe}, nil)
			if code != tc.code {
				t.Errorf("(%q, %s, %s, unsafe %q): exit %d, want %d\n%s", tc.approve, tc.class, tc.vis, unsafe, code, tc.code, out)
			}
		}
		out, code := runStepScript(t, s, "", map[string]string{"APPROVE": tc.approve, "WANT": d, "CLASS": tc.class, "VIS": tc.vis}, nil)
		if code != tc.code {
			t.Errorf("(%q, %s, %s): exit %d, want %d\n%s", tc.approve, tc.class, tc.vis, code, tc.code, out)
		}
		if tc.msg != "" && !strings.Contains(out, tc.msg) {
			t.Errorf("(%q, %s, %s): output lacks %q:\n%s", tc.approve, tc.class, tc.vis, tc.msg, out)
		}
		if tc.msg == differs && strings.Contains(out, format) {
			t.Errorf("(%q, %s, %s): a well-formed digest got the format message:\n%s", tc.approve, tc.class, tc.vis, out)
		}
	}
	// UNSAFE auto: an unsafe plan needs no approve_digest, but a given one
	// must still be well formed and equal the plan job's. Only the exact
	// value auto lifts the hold.
	for _, tc := range []struct {
		approve, class, vis, unsafe string
		code                        int
		msg                         string
	}{
		{"", "unsafe", "private", "auto", 0, ""},
		{"", "safe", "private", "auto", 0, ""},
		{d, "unsafe", "private", "auto", 0, ""},
		{digestB, "unsafe", "private", "auto", 1, differs},
		{digestB, "safe", "private", "auto", 1, differs},
		{"sha256:" + d, "unsafe", "private", "auto", 1, format},
		{"", "unsafe", "public", "auto", 0, ""},
		{"", "unsafe", "private", "Auto", 1, differs},
		{"", "unsafe", "private", "auto ", 1, differs},
		{"", "unsafe", "private", "always", 1, differs},
	} {
		out, code := runStepScript(t, s, "", map[string]string{"APPROVE": tc.approve, "WANT": d, "CLASS": tc.class, "VIS": tc.vis, "UNSAFE": tc.unsafe,
			"KIND": "user", "ACTOR": testOwner, "TRIGGERING_ACTOR": testOwner, "OWNER": testOwner}, nil)
		if code != tc.code {
			t.Errorf("(%q, %s, %s, unsafe %q): exit %d, want %d\n%s", tc.approve, tc.class, tc.vis, tc.unsafe, code, tc.code, out)
		}
		if tc.msg != "" && !strings.Contains(out, tc.msg) {
			t.Errorf("(%q, %s, %s, unsafe %q): output lacks %q:\n%s", tc.approve, tc.class, tc.vis, tc.unsafe, tc.msg, out)
		}
	}
}

// The gating table (docs/ci.md#gating), on the live visibility: apply and
// apply-skipped never both run, and the Approve check agrees with them.
func TestEngine_Gating(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	apply, ok := f.w.Jobs["apply"]
	if !ok {
		t.Fatal("no apply job")
	}
	skipped, ok := f.w.Jobs["apply-skipped"]
	if !ok {
		t.Fatal("no apply-skipped job")
	}
	for name, cond := range map[string]string{"apply if": apply.If, "apply environment": apply.Environment, "apply-skipped if": skipped.If} {
		if !strings.Contains(cond, "github.event.repository.visibility") || strings.Contains(cond, "inputs.scope") {
			t.Errorf("%s = %q, want the live github.event.repository.visibility and no inputs.scope", name, cond)
		}
	}
	approve := approveStep(t)
	main := "refs/heads/main"
	safe := map[string]any{"changes": "true", "class": "safe", "plan_digest": digestA}
	unsafe := map[string]any{"changes": "true", "class": "unsafe", "plan_digest": digestA}
	none := map[string]any{"changes": "false", "class": "safe", "plan_digest": digestA}
	for _, tc := range []struct {
		name            string
		event, ref, vis string
		scope, digest   string
		plan            map[string]any
		runs            bool
		env             string
		skipped         bool
		approveExit     int
	}{
		{"private push safe", "push", main, "private", "private", "", safe, true, "apply", false, 0},
		{"private push unsafe", "push", main, "private", "private", "", unsafe, false, "", true, 0},
		{"private dispatch empty safe", "workflow_dispatch", main, "private", "private", "", safe, true, "apply", false, 0},
		{"private dispatch empty unsafe", "workflow_dispatch", main, "private", "private", "", unsafe, false, "", true, 0},
		{"private dispatch digest unsafe", "workflow_dispatch", main, "private", "private", digestA, unsafe, true, "apply", false, 0},
		{"private dispatch wrong digest unsafe", "workflow_dispatch", main, "private", "private", digestB, unsafe, true, "apply", false, 1},
		{"private dispatch wrong digest safe", "workflow_dispatch", main, "private", "private", digestB, safe, true, "apply", false, 1},
		{"all scope private push unsafe", "push", main, "private", "all", "", unsafe, false, "", true, 0},
		{"public push safe", "push", main, "public", "public", "", safe, true, "apply", false, 0},
		{"public push unsafe", "push", main, "public", "public", "", unsafe, true, "apply-review", false, 0},
		{"public dispatch empty unsafe", "workflow_dispatch", main, "public", "public", "", unsafe, true, "apply-review", false, 0},
		{"public dispatch digest unsafe", "workflow_dispatch", main, "public", "public", digestA, unsafe, true, "apply-review", false, 0},
		{"public dispatch wrong digest", "workflow_dispatch", main, "public", "public", digestB, unsafe, true, "apply-review", false, 1},
		// One signal: the live visibility, whatever the scope input says.
		{"scope all, live public, push unsafe", "push", main, "public", "all", "", unsafe, true, "apply-review", false, 0},
		{"scope public, live private, push unsafe", "push", main, "private", "public", "", unsafe, false, "", true, 0},
		{"no changes", "push", main, "private", "private", "", none, false, "", false, 0},
		{"pull request", "pull_request", "refs/pull/1/merge", "public", "public", "", safe, false, "", false, 0},
		{"schedule", "schedule", main, "private", "private", "", unsafe, false, "", false, 0},
		// Review Focus 2: a dispatch off main never applies, digest or not.
		{"dispatch off main with the right digest", "workflow_dispatch", "refs/heads/feature", "private", "private", digestA, unsafe, false, "", false, 0},
		{"public dispatch off main", "workflow_dispatch", "refs/heads/feature", "public", "public", digestA, unsafe, false, "", false, 0},
	} {
		// The unsafe input absent (a caller of a config without ci.unsafe)
		// or hold: today's gating table, unchanged.
		for _, ku := range [][2]string{{"user", ""}, {"org", ""}, {"user", "hold"}, {"org", "hold"}} {
			kind := ku[0]
			name := kind + " unsafe=" + ku[1] + ": " + tc.name
			ctx := callCtx(t, f.w, tc.event, tc.ref, testOwner, tc.vis, callInputsUnsafe(kind, tc.scope, tc.digest, ku[1]), tc.plan)
			runs := runsIn(t, apply.If, ctx)
			if runs != tc.runs {
				t.Errorf("%s: apply runs = %v, want %v", name, runs, tc.runs)
			}
			if got := runsIn(t, skipped.If, ctx); got != tc.skipped {
				t.Errorf("%s: apply-skipped runs = %v, want %v", name, got, tc.skipped)
			}
			if !tc.runs {
				continue
			}
			env, err := evalExpr(apply.Environment, ctx)
			if err != nil {
				t.Fatalf("apply environment: %v", err)
			}
			if env != tc.env {
				t.Errorf("%s: environment %v, want %s", name, env, tc.env)
			}
			out, code := runStepScript(t, approve, "", envIn(t, approve, ctx), nil)
			if code != tc.approveExit {
				t.Errorf("%s: Approve exit %d, want %d\n%s", name, code, tc.approveExit, out)
			}
		}
	}
	// A pull request from another repository is refused in preflight.
	fork := stepByName(t, f.w, "preflight", "Pull request from this repository")
	for head, want := range map[string]int{"example-user/github-config": 0, "someone/github-config": 1} {
		out, code := runStepScript(t, fork, "", map[string]string{"HEAD_REPO": head, "REPO": "example-user/github-config"}, nil)
		if code != want {
			t.Errorf("pull request from %s: exit %d, want %d\n%s", head, code, want, out)
		}
	}
	// The drift run (schedule) also checks the watched workflows.
	watch := stepByName(t, f.w, "plan", "Watch workflows")
	for ev, want := range map[string]bool{"schedule": true, "push": false, "pull_request": false, "workflow_dispatch": false} {
		ctx := callCtx(t, f.w, ev, main, testOwner, "private", callInputs("private", ""), nil)
		if got := runsIn(t, watch.If, ctx); got != want {
			t.Errorf("Watch workflows on %s runs = %v, want %v", ev, got, want)
		}
	}
	if !strings.Contains(watch.Run, "go tool github-yaml watch-workflows --secrets env") || watch.Env["GITHUB_TOKEN"] != readTokenExpr {
		t.Errorf("Watch workflows does not run watch-workflows with the read token:\n%s %v", watch.Run, watch.Env)
	}
	// The write token is used only inside the apply job (an environment).
	for jn, j := range f.w.Jobs {
		for _, s := range j.Steps {
			if slices.Contains(stepSecrets(s), "GHYAML_WRITE_TOKEN") && jn != "apply" {
				t.Errorf("job %s step %q uses the write token", jn, s.Name)
			}
		}
	}
}

// ci.unsafe auto (the unsafe input auto): an unsafe plan on a push to main,
// or a dispatch from main, applies like a safe one, in environment apply,
// and apply-skipped never runs; a live public repository still takes it to
// apply-review. Pull requests, the schedule and other refs never apply.
func TestEngine_GatingUnsafeAuto(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	apply, skipped := f.w.Jobs["apply"], f.w.Jobs["apply-skipped"]
	approve := approveStep(t)
	main := "refs/heads/main"
	safe := map[string]any{"changes": "true", "class": "safe", "plan_digest": digestA}
	unsafe := map[string]any{"changes": "true", "class": "unsafe", "plan_digest": digestA}
	none := map[string]any{"changes": "false", "class": "safe", "plan_digest": digestA}
	for _, tc := range []struct {
		name            string
		event, ref, vis string
		scope, digest   string
		plan            map[string]any
		runs            bool
		env             string
		approveExit     int
	}{
		{"private push safe", "push", main, "private", "private", "", safe, true, "apply", 0},
		{"private push unsafe", "push", main, "private", "private", "", unsafe, true, "apply", 0},
		{"all scope private push unsafe", "push", main, "private", "all", "", unsafe, true, "apply", 0},
		{"private dispatch empty unsafe", "workflow_dispatch", main, "private", "private", "", unsafe, true, "apply", 0},
		{"private dispatch digest unsafe", "workflow_dispatch", main, "private", "private", digestA, unsafe, true, "apply", 0},
		{"private dispatch wrong digest unsafe", "workflow_dispatch", main, "private", "private", digestB, unsafe, true, "apply", 1},
		{"private dispatch wrong digest safe", "workflow_dispatch", main, "private", "private", digestB, safe, true, "apply", 1},
		// A live public repository keeps its reviewer, whatever the input.
		{"scope all, live public, push unsafe", "push", main, "public", "all", "", unsafe, true, "apply-review", 0},
		{"no changes", "push", main, "private", "private", "", none, false, "", 0},
		{"pull request unsafe", "pull_request", "refs/pull/1/merge", "private", "private", "", unsafe, false, "", 0},
		{"pull request safe", "pull_request", "refs/pull/1/merge", "private", "private", "", safe, false, "", 0},
		{"pull request with digest", "pull_request", "refs/pull/1/merge", "private", "private", digestA, unsafe, false, "", 0},
		{"schedule unsafe", "schedule", main, "private", "private", "", unsafe, false, "", 0},
		{"push off main", "push", "refs/heads/feature", "private", "private", "", unsafe, false, "", 0},
		{"dispatch off main", "workflow_dispatch", "refs/heads/feature", "private", "private", "", unsafe, false, "", 0},
	} {
		for _, kind := range []string{"user", "org"} {
			name := kind + ": " + tc.name
			ctx := callCtx(t, f.w, tc.event, tc.ref, testOwner, tc.vis, callInputsUnsafe(kind, tc.scope, tc.digest, "auto"), tc.plan)
			if got := runsIn(t, apply.If, ctx); got != tc.runs {
				t.Errorf("%s: apply runs = %v, want %v", name, got, tc.runs)
			}
			if runsIn(t, skipped.If, ctx) {
				t.Errorf("%s: apply-skipped runs with unsafe auto", name)
			}
			if !tc.runs {
				continue
			}
			env, err := evalExpr(apply.Environment, ctx)
			if err != nil {
				t.Fatalf("apply environment: %v", err)
			}
			if env != tc.env {
				t.Errorf("%s: environment %v, want %s", name, env, tc.env)
			}
			out, code := runStepScript(t, approve, "", envIn(t, approve, ctx), nil)
			if code != tc.approveExit {
				t.Errorf("%s: Approve exit %d, want %d\n%s", name, code, tc.approveExit, out)
			}
		}
	}
	// Kind user: auto applies only a run the owner started and re-ran. A
	// push by anyone else (an App's bot merging a pull request, a deploy
	// key, another user) falls back to hold: apply-skipped prints the
	// digest and the Approve check refuses too. Kind org is gated by the
	// preflight's organization owner check instead. GitHub compares
	// strings ignoring case, so the owner in another case is the owner.
	for _, tc := range []struct {
		name, kind, event, actor, triggering, vis string
		plan                                      map[string]any
		runs                                      bool
	}{
		{"owner push unsafe", "user", "push", testOwner, testOwner, "private", unsafe, true},
		{"owner other case", "user", "push", strings.ToUpper(testOwner), testOwner, "private", unsafe, true},
		{"bot push unsafe", "user", "push", "renovate[bot]", "renovate[bot]", "private", unsafe, false},
		{"other user push unsafe", "user", "push", "someone", "someone", "private", unsafe, false},
		{"re-run by another user", "user", "push", testOwner, "someone", "private", unsafe, false},
		{"bot push safe", "user", "push", "renovate[bot]", "renovate[bot]", "private", safe, true},
		{"bot push unsafe, live public", "user", "push", "renovate[bot]", "renovate[bot]", "public", unsafe, true},
		{"org bot push unsafe", "org", "push", "renovate[bot]", "renovate[bot]", "private", unsafe, true},
	} {
		ctx := callCtx(t, f.w, tc.event, main, tc.actor, tc.vis, callInputsUnsafe(tc.kind, "private", "", "auto"), tc.plan)
		ctx["github"].(map[string]any)["triggering_actor"] = tc.triggering
		a, s := runsIn(t, apply.If, ctx), runsIn(t, skipped.If, ctx)
		wantSkipped := !tc.runs && tc.plan["class"] != "safe" && tc.vis != "public"
		if a != tc.runs || s != wantSkipped {
			t.Errorf("%s: apply runs %v, apply-skipped runs %v; want %v, %v", tc.name, a, s, tc.runs, wantSkipped)
		}
		out, code := runStepScript(t, approve, "", envIn(t, approve, ctx), nil)
		if want := map[bool]int{true: 0, false: 1}[tc.runs]; code != want {
			t.Errorf("%s: Approve exit %d, want %d\n%s", tc.name, code, want, out)
		}
	}
	// Any other unsafe input never applies an unsafe plan (preflight
	// refuses it before that). GitHub compares strings ignoring case, so
	// Auto passes the job if: the Approve script, which compares exactly,
	// then fails before anything is planned again or applied.
	for _, u := range []string{"Auto", "AUTO", "always", "true"} {
		ctx := callCtx(t, f.w, "push", main, testOwner, "private", callInputsUnsafe("user", "private", "", u), unsafe)
		a, s := runsIn(t, apply.If, ctx), runsIn(t, skipped.If, ctx)
		if a == s {
			t.Errorf("unsafe %q: apply runs %v, apply-skipped runs %v; want exactly one", u, a, s)
		}
		if !a {
			continue
		}
		if out, code := runStepScript(t, approve, "", envIn(t, approve, ctx), nil); code == 0 {
			t.Errorf("unsafe %q: Approve passed an unsafe plan without a digest:\n%s", u, out)
		}
	}
}

// The unsafe input is hold or auto, nothing else, and auto is refused in
// scope public (a public config repo keeps its apply-review reviewer),
// before anything else runs.
func TestEngine_UnsafeInputChecked(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	s := stepByName(t, f.w, "preflight", "Unsafe input")
	if s.If != "" || s.Env["UNSAFE"] != "${{ inputs.unsafe }}" || s.Env["SCOPE"] != "${{ inputs.scope }}" {
		t.Errorf("Unsafe input if %q env %v, want no if, UNSAFE ${{ inputs.unsafe }} and SCOPE ${{ inputs.scope }}", s.If, s.Env)
	}
	pre := f.w.Jobs["preflight"]
	if stepIndex(pre, "Unsafe input") > stepIndex(pre, "Secrets present") {
		t.Error("Unsafe input runs after Secrets present")
	}
	for _, tc := range []struct {
		unsafe, scope string
		want          int
	}{
		{"hold", "private", 0}, {"hold", "all", 0}, {"hold", "public", 0},
		{"auto", "private", 0}, {"auto", "all", 0},
		{"auto", "public", 1},
		{"", "private", 1}, {"Auto", "private", 1}, {"always", "private", 1}, {"auto ", "private", 1},
	} {
		out, code := runStepScript(t, s, "", map[string]string{"UNSAFE": tc.unsafe, "SCOPE": tc.scope}, nil)
		if code != tc.want {
			t.Errorf("unsafe %q scope %s: exit %d, want %d\n%s", tc.unsafe, tc.scope, code, tc.want, out)
		}
		if tc.want == 1 && !strings.Contains(out, "::error::") {
			t.Errorf("unsafe %q scope %s: no ::error:: line:\n%s", tc.unsafe, tc.scope, out)
		}
	}
}

// The plan job binds the unsafe input to github-yaml.yaml ci.unsafe before
// any plan.
func TestEngine_PlanValidatesUnsafe(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	s := stepByName(t, f.w, "plan", "Validate")
	if s.Env["UNSAFE"] != "${{ inputs.unsafe }}" || !strings.Contains(s.Run, `--ci-unsafe "$UNSAFE"`) {
		t.Errorf("Validate env %v run %q, want UNSAFE and --ci-unsafe \"$UNSAFE\"", s.Env, s.Run)
	}
}

// The plan-apply preflight refuses a dispatch unless both actor and
// triggering_actor (a re-run keeps the first run's actor) are the
// repository owner, ignoring case.
func TestEngine_DispatchActorCheck(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	s := stepByName(t, f.w, "preflight", "Dispatched by the owner")
	if sp := stepIndex(f.w.Jobs["preflight"], "Secrets present"); sp >= 0 && stepIndex(f.w.Jobs["preflight"], s.Name) > sp {
		t.Error("the dispatch check runs after Secrets present")
	}
	for ev, want := range map[string]bool{"workflow_dispatch": true, "push": false, "pull_request": false, "schedule": false} {
		if got := runsIn(t, s.If, callCtx(t, f.w, ev, "refs/heads/main", testOwner, "private", nil, nil)); got != want {
			t.Errorf("dispatch check on %s runs = %v, want %v", ev, got, want)
		}
	}
	for _, tc := range []struct {
		actor, triggering string
		code              int
	}{
		{testOwner, testOwner, 0},
		{"Example-User", "EXAMPLE-USER", 0},
		{"friend-user", testOwner, 1},
		{testOwner, "friend-user", 1},
		{"friend-user", "friend-user", 1},
		{"", "", 1},
	} {
		ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", tc.actor, "private", nil, nil)
		ctx["github"].(map[string]any)["triggering_actor"] = tc.triggering
		out, code := runStepScript(t, s, "", envIn(t, s, ctx), nil)
		if code != tc.code {
			t.Errorf("actor %q, triggering %q: exit %d, want %d\n%s", tc.actor, tc.triggering, code, tc.code, out)
		}
	}
}

// Kind user: a pull request run gets a plan, and so secrets, only when the
// owner started it and re-ran it. A run started by anything else that can
// push a branch (the update App, any other App or bot) stops in preflight,
// before the first step that holds a secret. Dependabot's validate-only
// run and the approved adopt pull request pass as before; kind org has its
// own check.
func TestEngine_PullRequestStartedByTheOwner(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	const name = "Pull request started by the owner"
	s := stepByName(t, f.w, "preflight", name)
	pre := f.w.Jobs["preflight"]
	for i, st := range pre.Steps {
		if len(stepSecrets(st)) > 0 || strings.Contains(st.Uses, "actions/checkout@") {
			if i < stepIndex(pre, name) {
				t.Errorf("preflight step %q comes before %q", st.Name, name)
			}
			break
		}
	}
	for _, tc := range []struct {
		event, kind, actor string
		runs               bool
	}{
		{"pull_request", "user", testOwner, true},
		{"pull_request", "user", "example-updater[bot]", true},
		{"pull_request", "user", "dependabot[bot]", false},
		{"pull_request", "org", "example-updater[bot]", false},
		{"push", "user", testOwner, false},
		{"schedule", "user", testOwner, false},
		{"workflow_dispatch", "user", testOwner, false},
	} {
		ctx := callCtx(t, f.w, tc.event, "refs/heads/main", tc.actor, "private", callInputsKind(tc.kind, "private", ""), nil)
		if got := runsIn(t, s.If, ctx); got != tc.runs {
			t.Errorf("%s kind %s by %s: the check runs = %v, want %v", tc.event, tc.kind, tc.actor, got, tc.runs)
		}
	}
	const repo = "example-user/github-config"
	for _, tc := range []struct {
		actor, triggering, headRepo, headRef string
		code                                 int
	}{
		{testOwner, testOwner, repo, "feature", 0},
		{"Example-User", "EXAMPLE-USER", repo, "feature", 0},
		// The update App's pull request, and its re-run by the owner: the
		// first run's actor stays.
		{"example-updater[bot]", "example-updater[bot]", repo, "engine-update/v9.9.9", 1},
		{"example-updater[bot]", testOwner, repo, "engine-update/v9.9.9", 1},
		// Reopened by the owner: a run of the owner's own.
		{testOwner, testOwner, repo, "engine-update/v9.9.9", 0},
		{testOwner, "example-updater[bot]", repo, "feature", 1},
		{"friend-user", "friend-user", repo, "feature", 1},
		// github-actions[bot] passes only from adopt/ of this repository.
		{"github-actions[bot]", testOwner, repo, "adopt/1-1", 0},
		{"github-actions[bot]", "github-actions[bot]", repo, "adopt/1-1", 0},
		{"github-actions[bot]", testOwner, repo, "adopt/", 1},
		{"github-actions[bot]", testOwner, repo, "engine-update/v9.9.9", 1},
		{"github-actions[bot]", testOwner, "other/github-config", "adopt/1-1", 1},
		{"example-updater[bot]", testOwner, repo, "adopt/1-1", 1},
		{"", "", repo, "feature", 1},
	} {
		out, code := runStepScript(t, s, "", map[string]string{"ACTOR": tc.actor, "TRIGGERING_ACTOR": tc.triggering, "OWNER": testOwner,
			"REPO": repo, "HEAD_REPO": tc.headRepo, "HEAD_REF": tc.headRef}, nil)
		if code != tc.code {
			t.Errorf("actor %q, triggering %q, head %s:%s: exit %d, want %d\n%s", tc.actor, tc.triggering, tc.headRepo, tc.headRef, code, tc.code, out)
		}
	}
	for k, want := range map[string]string{
		"ACTOR": "${{ github.actor }}", "TRIGGERING_ACTOR": "${{ github.triggering_actor }}", "OWNER": "${{ github.repository_owner }}",
		"REPO": "${{ github.repository }}", "HEAD_REPO": "${{ github.event.pull_request.head.repo.full_name }}", "HEAD_REF": "${{ github.event.pull_request.head.ref }}",
	} {
		if s.Env[k] != want {
			t.Errorf("%s env %s = %q, want %q", name, k, s.Env[k], want)
		}
	}
}

func TestEngine_CollaboratorPreflightAllowsOwnerOnly(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not on PATH (GitHub-hosted runners have it)")
	}
	for _, f := range engineWorkflows(t) {
		if f.name == updatecliFile {
			continue // Dedicated PR updater has no state credentials or apply jobs.
		}
		t.Run(f.name, func(t *testing.T) { testCollaboratorPreflight(t, f.w) })
	}
}

// Every job that holds the write token runs after the collaborator
// preflight.
func TestEngine_WriteTokenJobsNeedPreflight(t *testing.T) {
	for _, f := range engineWorkflows(t) {
		if f.name == updatecliFile {
			continue // Dedicated PR updater has no state credentials or apply jobs.
		}
		if _, ok := f.w.Jobs["preflight"]; !ok {
			t.Errorf("%s has no preflight job", f.name)
			continue
		}
		stepByName(t, f.w, "preflight", "No collaborators besides the owner")
		if f.name == planApplyFile {
			stepByName(t, f.w, "preflight", "Only organization owners can write")
		}
		wc, _ := f.w.On["workflow_call"].(map[string]any)
		sec, _ := wc["secrets"].(map[string]any)
		_, declares := sec["GHYAML_WRITE_TOKEN"]
		holders := 0
		for jn, j := range f.w.Jobs {
			holds := false
			for _, s := range j.Steps {
				sec := stepSecrets(s)
				holds = holds || slices.Contains(sec, "GHYAML_WRITE_TOKEN") || slices.Contains(sec, "GHYAML_WRITE_APP_KEY")
			}
			if !holds {
				continue
			}
			holders++
			if !dependsOn(f.w, jn, "preflight") {
				t.Errorf("%s job %s holds the write token without needing preflight", f.name, jn)
			}
		}
		if declares && holders == 0 {
			t.Errorf("%s declares GHYAML_WRITE_TOKEN but no job holds it", f.name)
		}
	}
}

// uploadGate is the condition plan-apply's state upload carries: the scope
// input and the live visibility both not public.
const uploadGate = "inputs.scope != 'public' && github.event.repository.visibility != 'public'"

// adoptUploadGate is the adopt upload's whole if: (v0.5.0, Q4): a name left
// to adopt, and scope public (whose artifact carries only public
// repositories' YAML and the summary) or a config repository that is not
// public.
const adoptUploadGate = "steps.export.outputs.names != '' && (inputs.scope == 'public' || github.event.repository.visibility != 'public')"

// An upload of state (or of adopted YAML) is gated on the scope input and
// the live visibility; in plan-apply, a failed state push in a public run
// points to README "After exit 75" instead.
func TestEngine_UploadGatedOnScopeAndLiveVisibility(t *testing.T) {
	type combo struct {
		scope, vis string
		upload     bool
	}
	combos := []combo{
		{"private", "private", true},
		{"all", "private", true},
		{"public", "private", false},
		{"private", "public", false},
		{"all", "public", false},
		{"public", "public", false},
	}
	// v0.5.0 (Q4): the adopt artifact of scope public holds only public
	// repositories' YAML and the summary, so it is uploaded whatever the
	// live visibility; outside scope public, never from a public config
	// repository.
	adoptCombos := []combo{
		{"private", "private", true},
		{"all", "private", true},
		{"public", "private", true},
		{"private", "public", false},
		{"all", "public", false},
		{"public", "public", true},
	}
	for _, f := range engineWorkflows(t) {
		uploads := 0
		for jn, j := range f.w.Jobs {
			for _, s := range j.Steps {
				if !strings.Contains(s.Uses, "upload-artifact") {
					continue
				}
				uploads++
				cs := combos
				if f.name == updatecliFile {
					// The updater's patch holds go.mod, go.sum, the managed
					// files and lines of config files this same repository
					// already holds at main: it publishes nothing a public
					// config repository has not published itself, so it is
					// uploaded in every combination (TestUpdater_TrustBoundary
					// covers what the job may hold).
					if s.If != "" {
						t.Errorf("%s job %s step %q if %q, want none", f.name, jn, s.Name, s.If)
					}
					continue
				}
				if f.name == adoptFile {
					cs = adoptCombos
					if s.If != adoptUploadGate {
						t.Errorf("%s job %s step %q if %q, want %q", f.name, jn, s.Name, s.If, adoptUploadGate)
					}
				} else if !strings.Contains(s.If, uploadGate) {
					t.Errorf("%s job %s step %q if %q lacks %q", f.name, jn, s.Name, s.If, uploadGate)
				}
				for _, c := range cs {
					ctx := callCtx(t, f.w, "push", "refs/heads/main", testOwner, c.vis, callInputs(c.scope, ""), nil)
					ctx["steps"] = map[string]any{
						"push":   map[string]any{"outcome": "failure"},
						"export": map[string]any{"outputs": map[string]any{"names": "web"}},
						"plan":   map[string]any{"outputs": map[string]any{"changes": "true"}},
					}
					if got := runsIn(t, s.If, ctx); got != c.upload {
						t.Errorf("%s job %s step %q scope %s live %s: uploads = %v, want %v", f.name, jn, s.Name, c.scope, c.vis, got, c.upload)
					}
				}
			}
		}
		if uploads == 0 && (f.name == planApplyFile || f.name == adoptFile) {
			t.Errorf("%s uploads nothing", f.name)
		}
	}
	// The adopt upload: the adopted files of this run only, for one day,
	// and only when a name is left to adopt.
	a := engineWorkflow(t, adoptFile)
	var au wfStep
	for _, s := range a.w.Jobs["export-plan"].Steps {
		if strings.Contains(s.Uses, "upload-artifact") {
			au = s
		}
	}
	// overwrite: a full re-run uploads under the same name again; re-running
	// open-pr alone downloads what the earlier attempt uploaded, so the name
	// carries no attempt.
	for k, want := range map[string]string{"name": "adopt-${{ github.run_id }}", "retention-days": "1", "overwrite": "true"} {
		if fmt.Sprint(au.With[k]) != want {
			t.Errorf("adopt upload %s = %v, want %s", k, au.With[k], want)
		}
	}
	ctx := callCtx(t, a.w, "workflow_dispatch", "refs/heads/main", testOwner, "private", callInputs("private", ""), nil)
	ctx["steps"] = map[string]any{"export": map[string]any{"outputs": map[string]any{"names": ""}}}
	if runsIn(t, au.If, ctx) {
		t.Errorf("adopt upload runs with no name left (if %q)", au.If)
	}
	f := engineWorkflow(t, planApplyFile)
	var pointer *wfStep
	for _, s := range f.w.Jobs["apply"].Steps {
		if s.Uses == "" && strings.Contains(s.Run, "After exit 75") {
			pointer = &s
		}
	}
	if pointer == nil {
		t.Fatal("apply job has no step pointing to README \"After exit 75\"")
	}
	for _, c := range combos {
		for outcome, failed := range map[string]bool{"failure": true, "success": false} {
			ctx := callCtx(t, f.w, "push", "refs/heads/main", testOwner, c.vis, callInputs(c.scope, ""), nil)
			ctx["steps"] = map[string]any{"push": map[string]any{"outcome": outcome}}
			if got, want := runsIn(t, pointer.If, ctx), failed && !c.upload; got != want {
				t.Errorf("pointer step, scope %s live %s push %s: runs = %v, want %v", c.scope, c.vis, outcome, got, want)
			}
		}
	}
	var up wfStep
	for _, s := range f.w.Jobs["apply"].Steps {
		if strings.Contains(s.Uses, "upload-artifact") {
			up = s
		}
	}
	if fmt.Sprint(up.With["path"]) != ".state/**/*.tfstate" {
		t.Errorf("state upload path = %v, want encrypted state files only", up.With["path"])
	}
}

// uploadPaths is, per engine workflow and upload-artifact step name, the
// exact path lines of the step: named files and file patterns, never a
// directory. hidden marks the steps whose files may have dot-names (a
// dot-prefixed repository, the .state clone), which need
// include-hidden-files; the plans bundle is one named file in runner.temp.
var uploadPaths = map[string]map[string]struct {
	paths  []string
	hidden bool
}{
	adoptFile: {
		"Upload the adopted files": {paths: []string{
			"${{ runner.temp }}/adopt/repos/*.yaml",
			"${{ runner.temp }}/adopt/unsupported.txt",
			"${{ runner.temp }}/adopt/summary.txt",
		}, hidden: true},
	},
	updatecliFile: {
		"Upload the upgrade": {paths: []string{"${{ runner.temp }}/engine-update/upgrade.patch"}},
	},
	planApplyFile: {
		"Keep the unpushed state": {paths: []string{".state/**/*.tfstate"}, hidden: true},
		"Upload plans":            {paths: []string{"${{ runner.temp }}/plans.bin"}},
	},
}

// uploadSteps are the upload-artifact steps of f.
func uploadSteps(f engineFile) []wfStep {
	var out []wfStep
	for _, j := range f.w.Jobs {
		for _, s := range j.Steps {
			if strings.Contains(s.Uses, "upload-artifact") {
				out = append(out, s)
			}
		}
	}
	return out
}

// pathLines are the non-empty lines of step s's with.path.
func pathLines(s wfStep) []string {
	var out []string
	for _, l := range strings.Split(fmt.Sprint(s.With["path"]), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// artifactFiles models which files under root the pinned upload-artifact
// puts in the artifact for step s (its dist/upload/index.js at the pinned
// commit, read 2026-11-30): each path line is a glob in which * and ** match
// dot-names too, a matched directory brings everything below it, and with
// include-hidden-files not true (the action's default is 'false') every file
// or directory whose name starts with a dot is left out, below the pattern's
// literal prefix. Relative lines are read in root (the workspace) and
// ${{ runner.temp }} is replaced by temp. Paths are returned relative to
// root, or to temp for a file there, sorted.
func artifactFiles(t *testing.T, s wfStep, root, temp string) []string {
	t.Helper()
	hidden := fmt.Sprint(s.With["include-hidden-files"]) == "true"
	var all []string
	for _, d := range []string{root, temp} {
		if err := filepath.Walk(d, func(p string, fi os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if !fi.IsDir() {
				all = append(all, p)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for _, line := range pathLines(s) {
		pat := strings.ReplaceAll(line, "${{ runner.temp }}", temp)
		if strings.Contains(pat, "${{") {
			t.Fatalf("step %q path %q: an expression the model does not know", s.Name, line)
		}
		if !filepath.IsAbs(pat) {
			pat = filepath.Join(root, pat)
		}
		// The literal prefix is where the action starts walking; the
		// hidden-name filter applies to what it walks.
		lit := pat
		if i := strings.IndexAny(pat, "*?["); i >= 0 {
			lit = filepath.Dir(pat[:i] + "x")
		}
		var re strings.Builder
		re.WriteString("^")
		for i := 0; i < len(pat); i++ {
			switch {
			case strings.HasPrefix(pat[i:], "**/"):
				re.WriteString("(?:.*/)?")
				i += 2
			case pat[i] == '*':
				re.WriteString("[^/]*")
			default:
				re.WriteString(regexp.QuoteMeta(string(pat[i])))
			}
		}
		re.WriteString("(?:/.*)?$")
		m := regexp.MustCompile(re.String())
		for _, p := range all {
			if !m.MatchString(p) {
				continue
			}
			if !hidden {
				rel, err := filepath.Rel(lit, p)
				if err != nil {
					t.Fatal(err)
				}
				if p == lit {
					rel = filepath.Base(p)
				}
				if slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), func(c string) bool { return strings.HasPrefix(c, ".") }) {
					continue
				}
			}
			seen[p] = true
		}
	}
	var out []string
	for p := range seen {
		base := root
		if strings.HasPrefix(p, temp+string(filepath.Separator)) {
			base = temp
		}
		r, err := filepath.Rel(base, p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// plant writes files (path relative to dir → body).
func plant(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		fp := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Every upload names its files: explicit path lines (uploadPaths), with
// include-hidden-files where a dot-prefixed repository (.github) or the
// .state clone's files must travel, and nothing else that is hidden or
// secret can: no directory is uploaded whole.
func TestEngine_UploadsNameTheirFiles(t *testing.T) {
	for _, f := range engineWorkflows(t) {
		ups := uploadSteps(f)
		want := uploadPaths[f.name]
		if len(ups) != len(want) {
			t.Errorf("%s has %d upload steps, uploadPaths lists %d", f.name, len(ups), len(want))
		}
		for _, s := range ups {
			w, ok := want[s.Name]
			if !ok {
				t.Errorf("%s step %q: an upload uploadPaths does not list", f.name, s.Name)
				continue
			}
			if got := pathLines(s); !slices.Equal(got, w.paths) {
				t.Errorf("%s step %q path = %q, want %q", f.name, s.Name, got, w.paths)
			}
			v, set := s.With["include-hidden-files"].(bool)
			if w.hidden && (!set || !v) {
				t.Errorf("%s step %q include-hidden-files = %v, want true: the action's default drops dot-names", f.name, s.Name, s.With["include-hidden-files"])
			}
			if !w.hidden && v {
				t.Errorf("%s step %q include-hidden-files = true; its one named file has no dot-name", f.name, s.Name)
			}
		}
	}
}

// The adopt artifact, from the Plan step's staging to the open-pr
// allowlist, for a batch with a dot-prefixed repository: the Plan step
// stages it, the upload carries exactly the staged files (nothing else in
// the staging directory, hidden or not), and the allowlist accepts what
// arrives.
func TestEngine_AdoptArtifactCarriesDotPrefixedRepos(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	planStep := stepByName(t, f.w, "export-plan", "Plan")
	allow := stepByName(t, f.w, "open-pr", "Allowed files only")
	ups := uploadSteps(f)
	if len(ups) != 1 {
		t.Fatalf("%d upload steps in %s", len(ups), adoptFile)
	}
	const names = ".github web"
	work, temp := t.TempDir(), t.TempDir()
	plant(t, work, map[string]string{"repos/.github.yaml": "name: .github\n", "repos/web.yaml": "name: web\n", "repos/old.yaml": "name: old\n", "unsupported.txt": "repos/web: x\n"})
	gsum := filepath.Join(work, ".sum")
	plant(t, work, map[string]string{".sum": ""})
	stage := filepath.Join(temp, "adopt")
	if out, code := runStepScript(t, planStep, work, map[string]string{"NAMES": names, "OUT": stage, "GITHUB_STEP_SUMMARY": gsum,
		"ARGS_LOG": filepath.Join(work, ".args"), "SCOPE": "private"}, map[string]string{"go": fakeAdoptGo}); code != 0 {
		t.Fatalf("Plan failed (%d):\n%s", code, out)
	}
	staged := []string{"adopt/repos/.github.yaml", "adopt/repos/web.yaml", "adopt/summary.txt", "adopt/unsupported.txt"}
	if got := artifactFiles(t, ups[0], work, temp); !slices.Equal(got, staged) {
		t.Errorf("artifact holds %q, want the staged files %q", got, staged)
	}
	// Whatever else is in the staging directory stays out.
	plant(t, stage, map[string]string{".state/repos/web.tfstate": "x", ".git/config": "x", "op.env": "x", ".terraform/x": "x",
		".env": "x", "repos/.hidden/x.yaml": "x", "repos/notes.txt": "x"})
	if got := artifactFiles(t, ups[0], work, temp); !slices.Equal(got, staged) {
		t.Errorf("with stray files staged, artifact holds %q, want only %q", got, staged)
	}
	// What the artifact carries passes the allowlist.
	dl := t.TempDir()
	for _, p := range staged {
		b, err := os.ReadFile(filepath.Join(temp, p))
		if err != nil {
			t.Fatal(err)
		}
		plant(t, dl, map[string]string{strings.TrimPrefix(p, "adopt/"): string(b)})
	}
	if out, code := runStepScript(t, allow, "", map[string]string{"NAMES": names, "DIR": dl, "SCOPE": "private"}, nil); code != 0 {
		t.Errorf("allowlist refused a dot-prefixed repository (%d):\n%s", code, out)
	}
}

// In scope public the baseline stays in the state repository: a Plan run
// whose config directory holds an unsupported.txt (a stale one, committed
// before) stages none, so the artifact, which a public config repository
// publishes, never carries one.
func TestEngine_AdoptArtifactNeverHoldsBaselineInPublic(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	planStep := stepByName(t, f.w, "export-plan", "Plan")
	ups := uploadSteps(f)
	if len(ups) != 1 {
		t.Fatalf("%d upload steps in %s", len(ups), adoptFile)
	}
	for scope, want := range map[string][]string{
		"public":  {"adopt/repos/web.yaml", "adopt/summary.txt"},
		"private": {"adopt/repos/web.yaml", "adopt/summary.txt", "adopt/unsupported.txt"},
	} {
		work, temp := t.TempDir(), t.TempDir()
		plant(t, work, map[string]string{"repos/web.yaml": "name: web\n", "unsupported.txt": "repos/web: x\n", ".sum": ""})
		if out, code := runStepScript(t, planStep, work, map[string]string{"NAMES": "web", "OUT": filepath.Join(temp, "adopt"),
			"GITHUB_STEP_SUMMARY": filepath.Join(work, ".sum"), "ARGS_LOG": filepath.Join(work, ".args"), "SCOPE": scope},
			map[string]string{"go": fakeAdoptGo}); code != 0 {
			t.Fatalf("scope %s: Plan failed (%d):\n%s", scope, code, out)
		}
		if got := artifactFiles(t, ups[0], work, temp); !slices.Equal(got, want) {
			t.Errorf("scope %s: artifact holds %q, want %q", scope, got, want)
		}
	}
}

// The state upload after a failed push: the encrypted state files of the
// .state clone only, never its .git, the plans, op.env or a .terraform
// directory.
func TestEngine_StateUploadCarriesOnlyStateFiles(t *testing.T) {
	ups := []wfStep{stepByName(t, engineWorkflow(t, planApplyFile).w, "apply", "Keep the unpushed state")}
	work := t.TempDir()
	plant(t, work, map[string]string{
		".state/org.tfstate": "x", ".state/repos/web.tfstate": "x", ".state/repos/.github.tfstate": "x",
		".state/.git/config": "x", ".state/unsupported.txt": "x", ".state/README.md": "x",
		".plans/summary.txt": "x", ".plans/changes.txt": "x", "op.env": "x", ".terraform/x": "x",
		"stacks/repos/web/.terraform/terraform.tfstate": "x", "repos/web.yaml": "x",
	})
	want := []string{".state/org.tfstate", ".state/repos/.github.tfstate", ".state/repos/web.tfstate"}
	if got := artifactFiles(t, ups[0], work, t.TempDir()); !slices.Equal(got, want) {
		t.Errorf("state artifact holds %q, want %q", got, want)
	}
}

// fakePlanGo is a go that, for `go tool github-yaml plan-all …`, writes
// .plans/summary.txt and .plans/changes.txt from SUMMARY_FILE and
// CHANGES_FILE and logs its arguments to ARGS_LOG.
const fakePlanGo = `mkdir -p .plans
cat "$SUMMARY_FILE" > .plans/summary.txt
if [ -n "$CHANGES_FILE" ]; then cat "$CHANGES_FILE" > .plans/changes.txt; fi
echo "$*" >> "$ARGS_LOG"`

// planRun runs step s with the fake plan-all, in a fresh dir; it returns
// the outputs, the step summary, the logged go arguments and the exit code.
func planRun(t *testing.T, s wfStep, event, summary, changes string, env map[string]string) (map[string]string, string, string, int, string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	e := map[string]string{
		"SUMMARY_FILE":        write("summary.in", summary),
		"CHANGES_FILE":        write("changes.in", changes),
		"ARGS_LOG":            filepath.Join(dir, "args.log"),
		"GITHUB_OUTPUT":       write("github_output", ""),
		"GITHUB_STEP_SUMMARY": write("step_summary", ""),
		"EVENT":               event,
	}
	for k, v := range env {
		e[k] = v
	}
	out, code := runStepScript(t, s, dir, e, map[string]string{"go": fakePlanGo})
	sum, _ := os.ReadFile(e["GITHUB_STEP_SUMMARY"])
	args, _ := os.ReadFile(e["ARGS_LOG"])
	return readOutputs(t, e["GITHUB_OUTPUT"]), string(sum), string(args), code, out
}

// The plan job's Plan step runs as written with a fake plan-all:
// plan_digest is the bare hex of the summary's # digest: trailer (no
// hashing in bash), changes and class come from the stack lines, and a
// config repo that manages no stack yet passes. The apply job checks the
// digest in Unpack plans (TestEngine_UnpackPlansStep), or in Plan again on
// the public path (TestEngine_PlanAgainChecksTheDigest).
func TestEngine_PlanStepsReadTheDigestTrailer(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	plan := stepByName(t, f.w, "plan", "Plan")
	if plan.ID != "plan" {
		t.Errorf("Plan step id = %q, want plan", plan.ID)
	}
	for _, o := range []string{"changes", "class", "plan_digest"} {
		if f.w.Jobs["plan"].Outputs[o] != "${{ steps.plan.outputs."+o+" }}" {
			t.Errorf("plan job output %s = %q", o, f.w.Jobs["plan"].Outputs[o])
		}
	}
	trailer := "# digest: sha256:" + digestA + "\n"
	const change = "repos/a github_repository.this update after=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"
	for name, tc := range map[string]struct {
		summary, changes, class string
	}{
		"no stacks":  {"# retries: 0, waited: 0s\n" + trailer, "", "false safe"},
		"one stack":  {"repos/a: No changes. class=safe\n# retries: 0, waited: 0s\n" + trailer, "", "false safe"},
		"one change": {"repos/a: 1 to change. class=safe\n# retries: 0, waited: 0s\n" + trailer, change, "true safe"},
		"unsafe":     {"repos/a: 1 to destroy. class=unsafe(delete)\n# retries: 0, waited: 0s\n" + trailer, change, "true unsafe"},
	} {
		t.Run(name, func(t *testing.T) {
			outs, sum, args, code, out := planRun(t, plan, "push", tc.summary, tc.changes, nil)
			if code != 0 {
				t.Fatalf("Plan step failed (%d):\n%s", code, out)
			}
			if got := outs["changes"] + " " + outs["class"]; got != tc.class {
				t.Errorf("changes class = %q, want %q", got, tc.class)
			}
			if outs["plan_digest"] != digestA {
				t.Errorf("plan_digest = %q, want the trailer's bare hex", outs["plan_digest"])
			}
			if strings.Contains(args, "--require") {
				t.Errorf("push run passed --require: %s", args)
			}
			for _, a := range []string{"tool github-yaml plan-all", "--secrets env", "--log summary", "--classify"} {
				if !strings.Contains(args, a) {
					t.Errorf("plan-all args %q lack %q", args, a)
				}
			}
			// The step summary holds the digest and the stack counts, never
			// changes.txt (that is the gated Held changes step).
			if !strings.Contains(sum, digestA) || strings.Contains(sum, "github_repository.this") {
				t.Errorf("Plan step summary:\n%s", sum)
			}
		})
	}
	// No trailer, or a malformed one: the step fails.
	for name, summary := range malformedTrailers {
		if _, _, _, code, out := planRun(t, plan, "push", summary, "", nil); code == 0 {
			t.Errorf("%s: Plan step passed:\n%s", name, out)
		}
	}
	// The daily run is the drift check.
	if _, _, args, code, out := planRun(t, plan, "schedule", trailer, "", nil); code != 0 || !strings.Contains(args, "--require no-changes") {
		t.Errorf("schedule: exit %d, args %q\n%s", code, args, out)
	}
	// A summary larger than a pipe buffer: a reader that exits at its first
	// match must not turn the writer's SIGPIPE into "no match".
	var unsafeFirst, manyChanges strings.Builder
	unsafeFirst.WriteString("repos/a: 1 to destroy. class=unsafe(delete)\n")
	for i := range 3000 {
		fmt.Fprintf(&unsafeFirst, "repos/s%04d: No changes. class=safe\n", i)
	}
	for i := range 2000 {
		fmt.Fprintf(&manyChanges, "repos/c%04d: 1 to change. class=safe\n", i)
	}
	for name, tc := range map[string]struct{ summary, want string }{
		"large unsafe first": {unsafeFirst.String() + trailer, "unsafe"},
		"large changes":      {manyChanges.String() + trailer, "safe"},
	} {
		outs, _, _, code, out := planRun(t, plan, "push", tc.summary, "", nil)
		if code != 0 || outs["changes"] != "true" || outs["class"] != tc.want {
			t.Errorf("%s: exit %d, outputs %v\n%s", name, code, outs, out)
		}
	}
}

// malformedTrailers are summaries with no # digest: trailer, or a malformed
// one.
var malformedTrailers = map[string]string{
	"no trailer": "repos/a: 1 to change. class=safe\n",
	"upper hex":  "repos/a: 1 to change. class=safe\n# digest: sha256:" + strings.ToUpper(digestA) + "\n",
	"short hex":  "repos/a: 1 to change. class=safe\n# digest: sha256:" + digestA[:60] + "\n",
	"no prefix":  "repos/a: 1 to change. class=safe\n# digest: " + digestA + "\n",
}

// Plan again (the public path, decision 0) plans with a fake plan-all and
// accepts only the plan job's digest.
func TestEngine_PlanAgainChecksTheDigest(t *testing.T) {
	again := stepByName(t, engineWorkflow(t, planApplyFile).w, "apply", "Plan again")
	if again.Env["WANT"] != "${{ needs.plan.outputs.plan_digest }}" {
		t.Errorf("Plan again WANT = %q", again.Env["WANT"])
	}
	const summary = "repos/a: 1 to change. class=safe\n# retries: 0, waited: 0s\n# digest: sha256:"
	if _, _, _, code, out := planRun(t, again, "push", summary+digestA+"\n", "", map[string]string{"WANT": digestA}); code != 0 {
		t.Errorf("Plan again refused the same plan (%d):\n%s", code, out)
	}
	if _, _, _, code, out := planRun(t, again, "push", summary+digestB+"\n", "", map[string]string{"WANT": digestA}); code == 0 || !strings.Contains(out, "::error::") {
		t.Errorf("Plan again accepted a different digest (%d):\n%s", code, out)
	}
	for name, s := range malformedTrailers {
		if _, _, _, code, out := planRun(t, again, "push", s, "", map[string]string{"WANT": digestA}); code == 0 {
			t.Errorf("%s: Plan again passed:\n%s", name, out)
		}
	}
}

// savedPlansGate is the condition of the saved-plans steps (decision 0): a
// saved plan embeds the prior state, encrypted, and state is never put where
// artifacts are public.
const savedPlansGate = "inputs.scope != 'public' && github.event.repository.visibility != 'public'"

// planUploadIf is the whole if of Pack plans and Upload plans: a plan with
// changes, on a run that may apply it, outside the public path.
const planUploadIf = "needs.preflight.outputs.validate_only != 'true' && steps.plan.outputs.changes == 'true' && " +
	"(github.event_name == 'push' || github.event_name == 'workflow_dispatch') && github.ref == 'refs/heads/main' && " +
	savedPlansGate

// pinOf is Actions[name] as a parsed uses: value (YAML drops the # vX.Y.Z
// comment).
func pinOf(t *testing.T, name string) string {
	t.Helper()
	pin, _, _ := strings.Cut(Actions[name], " #")
	if pin == "" {
		t.Fatalf("no scaffold.Actions pin %s", name)
	}
	return pin
}

// The saved-plans path runs only where scope and live visibility are both
// not public, and in the apply job only in the run attempt that made the
// plans: an apply-only re-run ("Re-run this job", "Re-run failed jobs")
// keeps the plan job's outputs of the earlier attempt, and after exit 75
// (GitHub written, state branch unchanged) the saved plans would apply
// again against the stale state, which the state check cannot see. Plan
// again runs exactly where the saved-plans path does not, so every applying
// run takes one path.
func TestEngine_SavedPlansNonPublicOnly(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	saved := map[string][]string{"plan": {"Pack plans", "Upload plans"}, "apply": {"Download plans", "Unpack plans"}}
	for jn, names := range saved {
		for _, n := range names {
			if s := stepByName(t, f.w, jn, n); !strings.Contains(s.If, savedPlansGate) {
				t.Errorf("%s step %q if %q lacks %q", jn, n, s.If, savedPlansGate)
			}
		}
	}
	const sameAttempt = savedPlansGate + " && needs.plan.outputs.plan_attempt == github.run_attempt"
	for _, n := range saved["apply"] {
		if s := stepByName(t, f.w, "apply", n); strings.TrimSpace(s.If) != sameAttempt {
			t.Errorf("apply step %q if %q, want %q", n, s.If, sameAttempt)
		}
	}
	if got := f.w.Jobs["plan"].Outputs["plan_attempt"]; got != "${{ github.run_attempt }}" {
		t.Errorf("plan job output plan_attempt = %q, want ${{ github.run_attempt }}", got)
	}
	again := stepByName(t, f.w, "apply", "Plan again")
	const againIf = "inputs.scope == 'public' || github.event.repository.visibility == 'public' || needs.plan.outputs.plan_attempt != github.run_attempt"
	if strings.TrimSpace(again.If) != againIf {
		t.Errorf("Plan again if %q, want %q", again.If, againIf)
	}
	for _, scope := range []string{"private", "all", "public"} {
		for _, vis := range []string{"private", "internal", "public"} {
			for _, attempt := range []string{"1", "2"} {
				// The plan job ran in attempt 1; attempt 2 is an apply-only re-run.
				plan := map[string]any{"changes": "true", "class": "safe", "plan_digest": digestA, "plan_attempt": "1"}
				ctx := callCtx(t, f.w, "push", "refs/heads/main", testOwner, vis, callInputs(scope, ""), plan)
				ctx["github"].(map[string]any)["run_attempt"] = attempt
				ctx["steps"].(map[string]any)["plan"] = map[string]any{"outputs": map[string]any{"changes": "true"}}
				public := scope == "public" || vis == "public"
				wantAgain := public || attempt != "1"
				if got := runsIn(t, again.If, ctx); got != wantAgain {
					t.Errorf("scope %s live %s attempt %s: Plan again runs = %v, want %v", scope, vis, attempt, got, wantAgain)
				}
				for _, n := range saved["apply"] {
					if got := runsIn(t, stepByName(t, f.w, "apply", n).If, ctx); got == wantAgain {
						t.Errorf("scope %s live %s attempt %s: apply step %q runs = %v, want %v", scope, vis, attempt, n, got, !wantAgain)
					}
				}
				// The plan job's own steps run in its own attempt.
				for _, n := range saved["plan"] {
					if got := runsIn(t, stepByName(t, f.w, "plan", n).If, ctx); got == public {
						t.Errorf("scope %s live %s: plan step %q runs = %v, want %v", scope, vis, n, got, !public)
					}
				}
			}
		}
	}
}

// The plan job seals .plans with the state key and uploads the bundle, on a
// run that may apply it, for one day; the artifact's ID is the job output
// plans_artifact.
func TestEngine_PlanJobUploadsPlansOnMain(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	j := f.w.Jobs["plan"]
	pack := stepByName(t, f.w, "plan", "Pack plans")
	up := stepByName(t, f.w, "plan", "Upload plans")
	if p, k, u := stepIndex(j, "Plan"), stepIndex(j, "Pack plans"), stepIndex(j, "Upload plans"); p < 0 || k != p+1 || u != k+1 {
		t.Errorf("plan steps: Plan %d, Pack plans %d, Upload plans %d; want them in a row", p, k, u)
	}
	if pack.ID != "pack_plans" || up.ID != "upload_plans" {
		t.Errorf("ids %q, %q; want pack_plans, upload_plans", pack.ID, up.ID)
	}
	for _, s := range []wfStep{pack, up} {
		if strings.TrimSpace(s.If) != planUploadIf {
			t.Errorf("%s if %q, want %q", s.Name, s.If, planUploadIf)
		}
	}
	if want := map[string]string{"GITHUB_YAML_STATE_KEY": "${{ secrets.GHYAML_STATE_KEY }}", "OUT": "${{ runner.temp }}/plans.bin"}; !maps.Equal(pack.Env, want) {
		t.Errorf("Pack plans env = %v, want %v", pack.Env, want)
	}
	if up.Uses != pinOf(t, "upload-artifact") {
		t.Errorf("Upload plans uses %q", up.Uses)
	}
	with := map[string]string{}
	for k, v := range up.With {
		with[k] = fmt.Sprint(v)
	}
	if want := map[string]string{
		"name": "plans-${{ github.run_attempt }}", "path": "${{ runner.temp }}/plans.bin",
		"retention-days": "1", "if-no-files-found": "error",
	}; !maps.Equal(with, want) {
		t.Errorf("Upload plans with = %v, want %v", with, want)
	}
	if got := j.Outputs["plans_artifact"]; got != "${{ steps.upload_plans.outputs.artifact-id }}" {
		t.Errorf("plan job output plans_artifact = %q", got)
	}
	// The script packs to OUT with the state key only.
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	out, code := runStepScript(t, pack, dir, map[string]string{"OUT": "/tmp/x/plans.bin", "ARGS_LOG": log}, map[string]string{"go": `echo "$*" >> "$ARGS_LOG"`})
	args, _ := os.ReadFile(log)
	if code != 0 || string(args) != "tool github-yaml plans pack --secrets env --out /tmp/x/plans.bin\n" {
		t.Errorf("Pack plans: exit %d, go %q\n%s", code, args, out)
	}
	// Where it runs: a push or dispatch on main whose plan has changes.
	changes := func(ctx map[string]any, c string) map[string]any {
		ctx["steps"].(map[string]any)["plan"] = map[string]any{"outputs": map[string]any{"changes": c}}
		return ctx
	}
	plan := map[string]any{"changes": "true", "class": "safe", "plan_digest": digestA}
	for _, tc := range []struct {
		name, event, ref, changes string
		want                      bool
	}{
		{"push", "push", "refs/heads/main", "true", true},
		{"dispatch", "workflow_dispatch", "refs/heads/main", "true", true},
		{"no changes", "push", "refs/heads/main", "false", false},
		{"pull request", "pull_request", "refs/pull/1/merge", "true", false},
		{"schedule", "schedule", "refs/heads/main", "true", false},
		{"other branch", "push", "refs/heads/dev", "true", false},
	} {
		ctx := changes(callCtx(t, f.w, tc.event, tc.ref, testOwner, "private", callInputs("private", ""), plan), tc.changes)
		if got := runsIn(t, pack.If, ctx); got != tc.want {
			t.Errorf("%s: Pack plans runs = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The apply job downloads the plan job's artifact of this run by its ID:
// no name, no token and no run ID, so no other run's artifact.
func TestEngine_ApplyDownloadsPlansByArtifactID(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	dl := stepByName(t, f.w, "apply", "Download plans")
	if dl.Uses != pinOf(t, "download-artifact") {
		t.Errorf("Download plans uses %q", dl.Uses)
	}
	if got := fmt.Sprint(dl.With["artifact-ids"]); got != "${{ needs.plan.outputs.plans_artifact }}" {
		t.Errorf("Download plans artifact-ids = %q", got)
	}
	if got := fmt.Sprint(dl.With["path"]); got != "${{ runner.temp }}/plans" {
		t.Errorf("Download plans path = %q", got)
	}
	for _, k := range []string{"name", "github-token", "run-id", "repository", "pattern"} {
		if _, ok := dl.With[k]; ok {
			t.Errorf("Download plans with %s = %v; want only this run's artifact by ID", k, dl.With[k])
		}
	}
	if len(stepSecrets(dl)) > 0 {
		t.Errorf("Download plans holds secrets %v", stepSecrets(dl))
	}
}

// Unpack plans finds the one plans.bin the download wrote and unpacks it
// with the plan job's digest; the engine refuses another digest.
func TestEngine_UnpackPlansStep(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	s := stepByName(t, f.w, "apply", "Unpack plans")
	if want := map[string]string{
		"GITHUB_YAML_STATE_KEY": "${{ secrets.GHYAML_STATE_KEY }}",
		"WANT":                  "${{ needs.plan.outputs.plan_digest }}",
		"DIR":                   "${{ runner.temp }}/plans",
	}; !maps.Equal(s.Env, want) {
		t.Errorf("Unpack plans env = %v, want %v", s.Env, want)
	}
	const logGo = `echo "$*" >> "$ARGS_LOG"; exit "${FAKE_RC:-0}"`
	for _, tc := range []struct {
		name  string
		files []string
		rc    string
		ok    bool
		out   string
	}{
		{name: "one bundle", files: []string{"sub/plans.bin"}, ok: true},
		{name: "none", out: "holds 0 plans.bin"},
		{name: "two", files: []string{"plans.bin", "sub/plans.bin"}, out: "holds 2 plans.bin"},
		{name: "unpack refuses", files: []string{"plans.bin"}, rc: "1"},
	} {
		dir := filepath.Join(t.TempDir(), "plans")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, p := range tc.files {
			files[p] = "sealed"
		}
		plant(t, dir, files)
		log := filepath.Join(t.TempDir(), "args")
		out, code := runStepScript(t, s, "", map[string]string{"DIR": dir, "WANT": digestA, "ARGS_LOG": log, "FAKE_RC": tc.rc}, map[string]string{"go": logGo})
		args, _ := os.ReadFile(log)
		switch {
		case tc.ok:
			want := "tool github-yaml plans unpack --secrets env --in " + filepath.Join(dir, tc.files[0]) + " --digest " + digestA + "\n"
			if code != 0 || string(args) != want {
				t.Errorf("%s: exit %d, go %q, want %q\n%s", tc.name, code, args, want, out)
			}
		case tc.out != "":
			if code != 1 || !strings.Contains(out, "::error::the plans artifact "+tc.out+" files, want 1") || len(args) > 0 {
				t.Errorf("%s: exit %d, go %q\n%s", tc.name, code, args, out)
			}
		default:
			if code == 0 {
				t.Errorf("%s: a refused unpack passed\n%s", tc.name, out)
			}
		}
	}
}

// apply-skipped runs on a fresh runner, so the plan job passes changes.txt
// as the job output changes_txt (private and all scope only, gated on the
// live visibility too), capped at 96 KiB: apply-skipped reads it as one
// environment variable, and Linux refuses to start a process with a single
// variable of 128 KiB (MAX_ARG_STRLEN, 131072 bytes with the name, the =
// and the terminating NUL). apply-skipped prints it, the digest and the
// dispatch command, reading every value through env.
func TestEngine_ApplySkippedPrintsChanges(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	planJob := f.w.Jobs["plan"]
	ref := regexp.MustCompile(`^\$\{\{ steps\.([a-z_-]+)\.outputs\.changes_txt \}\}$`).FindStringSubmatch(planJob.Outputs["changes_txt"])
	if ref == nil {
		t.Fatalf("plan job output changes_txt = %q, want a step output", planJob.Outputs["changes_txt"])
	}
	var held wfStep
	for _, s := range planJob.Steps {
		if s.ID == ref[1] {
			held = s
		}
	}
	if held.Run == "" {
		t.Fatalf("no plan step with id %s", ref[1])
	}
	if !strings.Contains(held.If, uploadGate) {
		t.Errorf("step %q if %q lacks %q", held.Name, held.If, uploadGate)
	}
	for _, c := range []struct {
		scope, vis, actor string
		runs              bool
	}{
		{"private", "private", testOwner, true},
		{"all", "private", testOwner, true},
		{"public", "public", testOwner, false},
		{"all", "public", testOwner, false},
		{"public", "private", testOwner, false},
		{"private", "private", "dependabot[bot]", false},
	} {
		ctx := callCtx(t, f.w, "push", "refs/heads/main", c.actor, c.vis, callInputs(c.scope, ""), nil)
		if got := runsIn(t, held.If, ctx); got != c.runs {
			t.Errorf("%s: scope %s live %s by %s: runs = %v, want %v", held.Name, c.scope, c.vis, c.actor, got, c.runs)
		}
	}
	small := "repos/a github_repository.this update after=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\nrepos/b api:merge update\n"
	// sized is a changes.txt of exactly n bytes.
	sized := func(n int) string {
		var b strings.Builder
		for b.Len() < n {
			fmt.Fprintf(&b, "repos/r%06d github_repository.this update after=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n", b.Len())
		}
		return b.String()[:n-1] + "\n"
	}
	const (
		tooLarge     = "changes.txt is larger than 96 KiB, the most apply-skipped can print; see the plan job summary"
		maxCap       = 96 * 1024
		maxArgStrlen = 131072
	)
	atCap := sized(maxCap)
	for name, tc := range map[string]struct{ changes, want string }{
		"small":             {small, strings.TrimSuffix(small, "\n")},
		"empty":             {"", ""},
		"at the cap":        {atCap, strings.TrimSuffix(atCap, "\n")},
		"one over the cap":  {sized(maxCap + 1), tooLarge},
		"just under 128K":   {sized(maxArgStrlen - 64), tooLarge},
		"128 KiB":           {sized(maxArgStrlen), tooLarge},
		"200 KiB":           {sized(200 * 1024), tooLarge},
		"over 512 KiB":      {sized(512*1024 + 1), tooLarge},
		"over a job output": {sized(1024*1024 + 1), tooLarge},
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".plans"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".plans", "changes.txt"), []byte(tc.changes), 0o600); err != nil {
			t.Fatal(err)
		}
		gout, gsum := filepath.Join(dir, "out"), filepath.Join(dir, "sum")
		for _, p := range []string{gout, gsum} {
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, code := runStepScript(t, held, dir, map[string]string{"GITHUB_OUTPUT": gout, "GITHUB_STEP_SUMMARY": gsum}, nil)
		if code != 0 {
			t.Fatalf("%s: %s failed (%d):\n%s", name, held.Name, code, out)
		}
		outs := readOutputs(t, gout)
		if v, ok := outs["changes_txt"]; !ok || v != tc.want {
			t.Errorf("%s: changes_txt = %.200q (%d bytes, set %v), want %.200q (%d bytes)", name, v, len(v), ok, tc.want, len(tc.want))
		}
		// Whatever is passed fits one environment variable, with room.
		if n := len("CHANGES=") + len(outs["changes_txt"]) + 1; n > maxArgStrlen-16*1024 {
			t.Errorf("%s: CHANGES=<changes_txt> is %d bytes; a process with one variable of %d bytes does not start on Linux", name, n, maxArgStrlen)
		}
		sum, _ := os.ReadFile(gsum)
		if name == "small" && !strings.Contains(string(sum), "repos/b api:merge update") {
			t.Errorf("job summary lacks changes.txt:\n%s", sum)
		}
	}
	// apply-skipped prints through env only.
	j := f.w.Jobs["apply-skipped"]
	var print *wfStep
	for _, s := range j.Steps {
		if s.Env["CHANGES"] != "" {
			print = &s
		}
	}
	if print == nil {
		t.Fatal("apply-skipped has no step with CHANGES in env")
	}
	if print.Env["CHANGES"] != "${{ needs.plan.outputs.changes_txt }}" || print.Env["DIGEST"] != "${{ needs.plan.outputs.plan_digest }}" {
		t.Errorf("apply-skipped env = %v", print.Env)
	}
	sum := filepath.Join(t.TempDir(), "sum")
	out, code := runStepScript(t, *print, "", map[string]string{"CHANGES": strings.TrimSuffix(small, "\n"), "DIGEST": digestA, "GITHUB_STEP_SUMMARY": sum}, nil)
	if code != 0 {
		t.Fatalf("apply-skipped print failed (%d):\n%s", code, out)
	}
	for _, w := range []string{"::notice::", "repos/a github_repository.this update", "repos/b api:merge update",
		"gh workflow run github-as-code.yml --ref main -f approve_digest=" + digestA} {
		if !strings.Contains(out, w) {
			t.Errorf("apply-skipped output lacks %q:\n%s", w, out)
		}
	}
	// The largest changes_txt the plan job passes: the step starts and
	// prints all of it.
	largest := strings.TrimSuffix(atCap, "\n")
	out, code = runStepScript(t, *print, "", map[string]string{"CHANGES": largest, "DIGEST": digestA, "GITHUB_STEP_SUMMARY": sum}, nil)
	if code != 0 || !strings.Contains(out, largest) || !strings.Contains(out, "approve_digest="+digestA) {
		t.Errorf("apply-skipped with the largest changes_txt (%d bytes): exit %d, output %d bytes:\n%.300s", len(largest), code, len(out), out)
	}
	// Too large to pass: the note, the digest and the command print.
	out, code = runStepScript(t, *print, "", map[string]string{"CHANGES": tooLarge, "DIGEST": digestA, "GITHUB_STEP_SUMMARY": sum}, nil)
	for _, w := range []string{tooLarge, "digest: " + digestA, "gh workflow run github-as-code.yml --ref main -f approve_digest=" + digestA} {
		if code != 0 || !strings.Contains(out, w) {
			t.Errorf("apply-skipped with a too-large changes.txt (exit %d) lacks %q:\n%s", code, w, out)
		}
	}
	// Public scope: no changes_txt, the command still prints.
	out, code = runStepScript(t, *print, "", map[string]string{"CHANGES": "", "DIGEST": digestA, "GITHUB_STEP_SUMMARY": sum}, nil)
	if code != 0 || !strings.Contains(out, "approve_digest="+digestA) {
		t.Errorf("apply-skipped with no changes_txt (%d):\n%s", code, out)
	}
}

// The schedule notice names a newer engine release, and never fails.
func TestEngine_UpdateNotice(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	s := stepByName(t, f.w, "plan", "Engine update notice")
	for ev, want := range map[string]bool{"schedule": true, "push": false} {
		if got := runsIn(t, s.If, callCtx(t, f.w, ev, "refs/heads/main", testOwner, "private", nil, nil)); got != want {
			t.Errorf("notice on %s runs = %v, want %v", ev, got, want)
		}
	}
	fake := func(versions string) map[string]string {
		return map[string]string{"go": `case "$*" in
  *-versions*) echo "github.com/TohaUA/github-yaml ` + versions + `" ;;
  "list -m -f"*) echo "$CUR" ;;
  *) exit 2 ;;
esac`}
	}
	for _, tc := range []struct {
		cur, versions, want string
	}{
		{"v0.3.0", "v0.2.6 v0.3.0 v0.3.1-rc.1 v0.3.1 v0.4.0", "::notice::github-yaml v0.4.0 available"},
		{"v0.3.0", "v0.2.6 v0.3.0 v0.3.1-rc.1", ""},
		{"v0.3.0-rc.1", "v0.2.6 v0.3.0-rc.1", ""},
		{"v0.3.0", "v0.2.6 v0.3.0", ""},
	} {
		out, code := runStepScript(t, s, "", map[string]string{"CUR": tc.cur}, fake(tc.versions))
		if code != 0 {
			t.Errorf("%s / %s: exit %d\n%s", tc.cur, tc.versions, code, out)
		}
		if tc.want == "" && strings.Contains(out, "::notice::") || tc.want != "" && !strings.Contains(out, tc.want) {
			t.Errorf("%s / %s: output %q, want %q", tc.cur, tc.versions, out, tc.want)
		}
	}
	if out, code := runStepScript(t, s, "", nil, map[string]string{"go": "exit 1"}); code != 0 {
		t.Errorf("a failing go list failed the notice (%d):\n%s", code, out)
	}
}

// purgeStep is the name of the rotate rekey job's force-push step.
const purgeStep = "FORCE PUSH tfstate (purge the state branch history)"

// reviewerStep is the preflight step of plan-apply and rotate that checks
// the environment apply-review of a public config repository.
const reviewerStep = "apply-review has a required reviewer"

// reviewerJobs is, per engine workflow that runs a job in apply-review, that
// job.
var reviewerJobs = map[string]string{planApplyFile: "apply", rotateFile: "rekey"}

// A public config repository runs an unsafe plan (plan-apply's apply) and
// the rekey (rotate) in environment apply-review, whose required reviewer is
// the only review they get. The preflight reads that environment with the
// read PAT (GitHub lists "Get an environment" under the Actions repository
// permission, read, which the read PAT has) and fails when it does not
// exist, has no required reviewer, or cannot be read. It runs whenever the
// job's environment would be apply-review (kind user; kind org refuses a
// public repository earlier) and never in a repository that is not public,
// so a private config repository makes no new call.
func TestEngine_ApplyReviewReviewerChecked(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not on PATH (GitHub-hosted runners have it)")
	}
	for _, f := range engineWorkflows(t) {
		jn, ok := reviewerJobs[f.name]
		if !ok {
			if strings.Contains(string(f.raw), "apply-review") {
				t.Errorf("%s names apply-review but is not in reviewerJobs", f.name)
			}
			continue
		}
		t.Run(f.name, func(t *testing.T) {
			pre := f.w.Jobs["preflight"]
			s := stepByName(t, f.w, "preflight", reviewerStep)
			if i, sp := stepIndex(pre, reviewerStep), stepIndex(pre, "Secrets present"); sp < 0 || i < sp {
				t.Errorf("%s is step %d, Secrets present %d: the read PAT is checked first", reviewerStep, i, sp)
			}
			if !dependsOn(f.w, jn, "preflight") {
				t.Errorf("job %s does not need preflight", jn)
			}
			if strings.Contains(s.Run, "${{") {
				t.Errorf("the script interpolates an expression; it must read env only:\n%s", s.Run)
			}
			// The token is empty for kind org in both files
			// (TestEngine_OrgTokenNeverFallsBackToPAT).
			const wantToken = "${{ inputs.kind != 'org' && secrets.GHYAML_READ_TOKEN || '' }}"
			if s.Env["GITHUB_TOKEN"] != wantToken || s.Env["REPO"] != "${{ github.repository }}" {
				t.Errorf("env %v, want GITHUB_TOKEN %s and REPO github.repository", s.Env, wantToken)
			}

			// When it runs: exactly where the job would use apply-review.
			j := f.w.Jobs[jn]
			plan := map[string]any{"changes": "true", "class": "unsafe", "plan_digest": digestA}
			for _, ev := range []string{"push", "workflow_dispatch", "pull_request", "schedule"} {
				for _, vis := range []string{"public", "private", "internal"} {
					for _, kind := range []string{"user", "org"} {
						if f.name == rotateFile && ev != "workflow_dispatch" {
							continue
						}
						in := callInputsKind(kind, "public", "")
						if f.name == rotateFile {
							in = map[string]any{"runner": testRunner, "scope": "public", "purge_history": false, "kind": kind}
						}
						ctx := callCtx(t, f.w, ev, "refs/heads/main", testOwner, vis, in, plan)
						runs := runsIn(t, s.If, ctx)
						env, err := evalExpr(j.Environment, ctx)
						if err != nil {
							t.Fatalf("environment %q: %v", j.Environment, err)
						}
						if env == "apply-review" && kind == "user" && !runs {
							t.Errorf("%s %s kind %s: %s uses apply-review, the check does not run", ev, vis, kind, jn)
						}
						if vis != "public" && runs {
							t.Errorf("%s %s kind %s: the check runs in a repository that is not public", ev, vis, kind)
						}
						if kind == "org" && runs {
							t.Errorf("%s %s kind org: the check runs; kind org has no read PAT", ev, vis)
						}
					}
				}
			}
			if f.name == planApplyFile {
				ctx := callCtx(t, f.w, "pull_request", "refs/pull/1/merge", "dependabot[bot]", "public", callInputs("public", ""), plan)
				if runsIn(t, s.If, ctx) {
					t.Error("the check runs for Dependabot, which gets no secrets")
				}
			}

			// The script, against a fake gh.
			reviewer := `{"name":"apply-review","protection_rules":[{"id":1,"node_id":"n","type":"required_reviewers","prevent_self_review":false,"reviewers":[{"type":"User","reviewer":{"login":"example-user","id":1}}]}]}`
			for _, tc := range []struct {
				name, gh string
				code     int
				msg      string
			}{
				{"a required reviewer", "echo '" + reviewer + "'", 0, ""},
				{"a team reviewer and a wait timer", `echo '{"protection_rules":[{"type":"wait_timer","wait_timer":5},{"type":"required_reviewers","reviewers":[{"type":"Team","reviewer":{"slug":"t"}}]}]}'`, 0, ""},
				{"no protection rules", `echo '{"name":"apply-review","protection_rules":[]}'`, 1, "has no required reviewer"},
				{"no protection_rules key", `echo '{"name":"apply-review"}'`, 1, "has no required reviewer"},
				{"a wait timer only", `echo '{"protection_rules":[{"type":"wait_timer","wait_timer":5}]}'`, 1, "has no required reviewer"},
				{"a reviewers rule with no reviewer", `echo '{"protection_rules":[{"type":"required_reviewers","reviewers":[]}]}'`, 1, "has no required reviewer"},
				{"not JSON", `echo 'oops'`, 1, "has no required reviewer"},
				// gh api's own error lines (gh 2.x, a 404 from this endpoint).
				{"no environment", `echo '{"message":"Not Found","documentation_url":"https://docs.github.com/rest/deployments/environments#get-an-environment","status":"404"}'; echo 'gh: Not Found (HTTP 404)' >&2; exit 1`, 1, "has no environment apply-review"},
				{"forbidden", `echo 'gh: Resource not accessible by personal access token (HTTP 403)' >&2; exit 1`, 1, "cannot read the environment apply-review"},
				{"gh fails", `exit 1`, 1, "cannot read the environment apply-review"},
			} {
				dir := t.TempDir()
				out, code := runStepScript(t, s, dir, map[string]string{"GITHUB_TOKEN": "read", "REPO": "example-user/github-config"}, map[string]string{
					"gh": `printf '%s\n' "$*" > "$HOME/gh-args"` + "\n" + tc.gh,
					"jq": `exec "` + jq + `" "$@"`,
				})
				if code != tc.code {
					t.Errorf("%s: exit %d, want %d\n%s", tc.name, code, tc.code, out)
				}
				if tc.msg != "" && !strings.Contains(out, "::error::") {
					t.Errorf("%s: no ::error:: line:\n%s", tc.name, out)
				}
				if !strings.Contains(out, tc.msg) {
					t.Errorf("%s: output lacks %q:\n%s", tc.name, tc.msg, out)
				}
				if strings.Contains(out, "example-user") {
					t.Errorf("%s: the step printed a login or the repository:\n%s", tc.name, out)
				}
				args, err := os.ReadFile(filepath.Join(dir, "gh-args"))
				if err != nil {
					t.Fatalf("%s: gh not called: %v", tc.name, err)
				}
				if got := strings.TrimSpace(string(args)); got != "api repos/example-user/github-config/environments/apply-review" {
					t.Errorf("%s: gh %s", tc.name, got)
				}
			}
		})
	}
	// One script, so the two files cannot drift apart.
	a := stepByName(t, engineWorkflow(t, planApplyFile).w, "preflight", reviewerStep)
	b := stepByName(t, engineWorkflow(t, rotateFile).w, "preflight", reviewerStep)
	if a.Run != b.Run {
		t.Error("the rotate reviewer check script differs from the plan-apply one")
	}
}

// rekey writes state: it runs in environment apply, or apply-review where
// the live visibility is public (as v0.2.6), and only after the
// collaborator preflight. Its state group is pinned by
// TestEngine_NoWorkflowConcurrency.
func TestEngine_RotateRekeyEnvironment(t *testing.T) {
	f := engineWorkflow(t, rotateFile)
	j, ok := f.w.Jobs["rekey"]
	if !ok {
		t.Fatal("no rekey job")
	}
	if !slices.Equal(needsOf(j.Needs), []string{"preflight"}) {
		t.Errorf("rekey needs %v, want [preflight]", j.Needs)
	}
	if strings.Contains(j.Environment, "inputs.") {
		t.Errorf("rekey environment %q reads an input; it keys on the live visibility", j.Environment)
	}
	for _, scope := range []string{"private", "public", "all"} {
		for vis, want := range map[string]string{"public": "apply-review", "private": "apply"} {
			ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", testOwner, vis, map[string]any{"runner": testRunner, "scope": scope, "purge_history": false}, nil)
			got, err := evalExpr(j.Environment, ctx)
			if err != nil {
				t.Fatalf("environment %q: %v", j.Environment, err)
			}
			if got != want {
				t.Errorf("scope %s live %s: environment %v, want %s", scope, vis, got, want)
			}
		}
	}
}

// The purge step runs only when purge_history is set, and as written, with
// real git against a local bare remote, in a .state/ clone of the branch
// the rekey step pushed. A state commit another run pushed after the rekey
// must survive: the force push is leased on the commit the clone pushed,
// and a rejected lease fails the step. Without that commit the branch
// becomes one commit of the current files.
func TestEngine_RotatePurgeLeasesTheRekeyedTip(t *testing.T) {
	f := engineWorkflow(t, rotateFile)
	s := stepByName(t, f.w, "rekey", purgeStep)
	for purge, want := range map[bool]bool{true: true, false: false} {
		ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", testOwner, "private", map[string]any{"runner": testRunner, "scope": "private", "purge_history": purge}, nil)
		if got := runsIn(t, s.If, ctx); got != want {
			t.Errorf("purge_history %v: purge runs = %v, want %v", purge, got, want)
		}
	}
	// Kind user (and a caller without kind) purges with the write PAT;
	// kind org with its own write App token (TestEngine_RotateOrgStepEnv).
	if s.Env["GITHUB_TOKEN"] != purgeTokenExpr {
		t.Errorf("purge token = %q, want %q", s.Env["GITHUB_TOKEN"], purgeTokenExpr)
	}
	for _, in := range []map[string]any{
		{"runner": testRunner, "scope": "private", "purge_history": true},
		{"runner": testRunner, "scope": "private", "purge_history": true, "kind": "user"},
	} {
		ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", testOwner, "private", in, nil)
		if got := envIn(t, s, ctx)["GITHUB_TOKEN"]; got != "write" {
			t.Errorf("inputs %v: purge token = %q, want the write token", in, got)
		}
	}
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
				w := t.TempDir()
				git(w, "clone", "--quiet", "--branch", "tfstate", "file://"+bare, ".")
				if err := os.WriteFile(filepath.Join(w, "b.tfstate"), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
				git(w, "add", "--", "b.tfstate")
				git(w, "commit", "--quiet", "-m", "state: b.tfstate")
				git(w, "push", "--quiet", "origin", "HEAD:refs/heads/tfstate")
			}
			before := git(bare, "rev-parse", "refs/heads/tfstate")
			cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", s.Run)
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
func TestEngine_RotateNothingRunsAfterAFailedRekey(t *testing.T) {
	f := engineWorkflow(t, rotateFile)
	j := f.w.Jobs["rekey"]
	rk, pg := stepIndex(j, "Rekey"), stepIndex(j, purgeStep)
	if rk < 0 || pg < rk {
		t.Fatalf("rekey job: Rekey at %d, purge at %d; want the purge after Rekey", rk, pg)
	}
	for _, s := range j.Steps[rk+1:] {
		for _, fn := range []string{"always()", "failure()", "cancelled()"} {
			if strings.Contains(s.If, fn) {
				t.Errorf("step %q runs after a failed rekey (if: %s)", s.Name, s.If)
			}
		}
	}
}

// The rotate preflight refuses unless both actor and triggering_actor (a
// re-run keeps the first run's actor) are the repository owner, ignoring
// case. The caller is dispatch-only, so for kind user (and a caller without
// kind) the check runs right after the input and ref checks, before
// checkout, with the plan-apply dispatch check's script. Kind org checks
// its actors against the organization's owners instead
// (TestEngine_RotateOrgPreflight).
func TestEngine_RotatePreflightActorCheck(t *testing.T) {
	f := engineWorkflow(t, rotateFile)
	pre := f.w.Jobs["preflight"]
	s := stepByName(t, f.w, "preflight", "Dispatched by the owner")
	if i := stepIndex(pre, s.Name); i != 2 || stepIndex(pre, "Kind input") != 0 || stepIndex(pre, "Dispatched on main") != 1 {
		t.Errorf("the actor check is step %d of preflight, want 2, after Kind input and Dispatched on main", i)
	}
	if s.If != "inputs.kind != 'org'" {
		t.Errorf("the actor check has if %q, want inputs.kind != 'org'", s.If)
	}
	for _, in := range []map[string]any{nil, {"kind": "user"}, {"kind": "org"}} {
		ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", testOwner, "private", in, nil)
		if got, want := runsIn(t, s.If, ctx), in["kind"] != "org"; got != want {
			t.Errorf("inputs %v: the actor check runs = %v, want %v", in, got, want)
		}
	}
	if want := stepByName(t, engineWorkflow(t, planApplyFile).w, "preflight", "Dispatched by the owner").Run; s.Run != want {
		t.Error("the rotate actor check script differs from the plan-apply one")
	}
	for _, tc := range []struct {
		actor, triggering string
		code              int
	}{
		{testOwner, testOwner, 0},
		{"Example-User", "EXAMPLE-USER", 0},
		{"friend-user", testOwner, 1},
		{testOwner, "friend-user", 1},
		{"friend-user", "friend-user", 1},
		{"", "", 1},
	} {
		ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", tc.actor, "private", nil, nil)
		ctx["github"].(map[string]any)["triggering_actor"] = tc.triggering
		out, code := runStepScript(t, s, "", envIn(t, s, ctx), nil)
		if code != tc.code {
			t.Errorf("actor %q, triggering %q: exit %d, want %d\n%s", tc.actor, tc.triggering, code, tc.code, out)
		}
		if code != 0 && !strings.Contains(out, "::error::only the repository owner may dispatch this workflow") {
			t.Errorf("actor %q, triggering %q: no ::error:: line:\n%s", tc.actor, tc.triggering, out)
		}
	}
}

// base64 -w0 is GNU-only; self-hosted runners may not be GNU. The purge
// builds its basic auth header portably, and the header decodes to
// x-access-token:<token> on one line.
var base64Wrap = regexp.MustCompile(`base64\s+(-w|--wrap)`)

func TestEngine_RotateBase64NoWrap(t *testing.T) {
	for _, f := range engineWorkflows(t) {
		for jn, j := range f.w.Jobs {
			for _, s := range j.Steps {
				for _, l := range strings.Split(s.Run, "\n") {
					if !strings.HasPrefix(strings.TrimSpace(l), "#") && base64Wrap.MatchString(l) {
						t.Errorf("%s job %s step %q runs base64 with -w (GNU only): %s", f.name, jn, s.Name, l)
					}
				}
			}
		}
	}
	s := stepByName(t, engineWorkflow(t, rotateFile).w, "rekey", purgeStep)
	var line string
	for _, l := range strings.Split(s.Run, "\n") {
		if strings.Contains(l, "base64") && !strings.HasPrefix(strings.TrimSpace(l), "#") {
			line = strings.TrimSpace(l)
		}
	}
	if !strings.Contains(line, `base64 | tr -d '\n'`) {
		t.Fatalf("purge base64 line %q, want base64 | tr -d '\\n'", line)
	}
	// A token long enough that a wrapping base64 (76 columns) would split it.
	token := "ghp_" + strings.Repeat("a1", 40)
	l := strings.TrimPrefix(line, "auth=")
	out, err := exec.Command("bash", "-c", "GITHUB_TOKEN="+token+"; echo "+l).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", l, err, out)
	}
	got := strings.TrimSuffix(string(out), "\n")
	if strings.Contains(got, "\n") {
		t.Fatalf("auth header wraps:\n%s", got)
	}
	dec, err := exec.Command("bash", "-c", "printf '%s' '"+got+"' | base64 -d").Output()
	if err != nil {
		t.Fatalf("decode %q: %v", got, err)
	}
	if string(dec) != "x-access-token:"+token {
		t.Errorf("auth header decodes to %q", dec)
	}
}

// purgeTokenExpr is the purge step's GITHUB_TOKEN: its own write App token
// for kind org (never a PAT), the write PAT for kind user.
const purgeTokenExpr = "${{ inputs.kind == 'org' && steps.write_app_purge.outputs.token || inputs.kind != 'org' && secrets.GHYAML_WRITE_TOKEN || '' }}"

// rotateInputs are a rotate caller's with: values for kind (user or org).
func rotateInputs(kind string, purge bool) map[string]any {
	return map[string]any{"runner": testRunner, "scope": "private", "purge_history": purge, "kind": kind}
}

// rotateCtx is a dispatch of rotate on main by the owner of a private
// config repo of kind kind.
func rotateCtx(t *testing.T, w workflow, kind string, purge bool) map[string]any {
	t.Helper()
	return callCtx(t, w, "workflow_dispatch", "refs/heads/main", testOwner, "private", rotateInputs(kind, purge), nil)
}

// Rekey runs the dispatched ref's go.mod with the write credential and both
// state keys, so rotate runs only from a workflow_dispatch on main, for
// both kinds. The check has no if: and runs before checkout, so a refused
// ref never builds or reaches a secret.
func TestEngine_RotateDispatchedOnMain(t *testing.T) {
	f := engineWorkflow(t, rotateFile)
	pre := f.w.Jobs["preflight"]
	s := stepByName(t, f.w, "preflight", "Dispatched on main")
	if s.If != "" {
		t.Errorf("Dispatched on main has if %q, want none", s.If)
	}
	i := stepIndex(pre, s.Name)
	co := slices.IndexFunc(pre.Steps, func(s wfStep) bool { return strings.HasPrefix(s.Uses, "actions/checkout@") })
	if co < 0 || i > co {
		t.Errorf("Dispatched on main is step %d, checkout %d; want it before checkout", i, co)
	}
	for _, prior := range pre.Steps[:i] {
		if len(stepSecrets(prior)) > 0 || prior.Uses != "" {
			t.Errorf("preflight step %q runs before Dispatched on main", prior.Name)
		}
	}
	if !dependsOn(f.w, "rekey", "preflight") {
		t.Error("rekey does not need preflight")
	}
	if s.Env["EVENT"] != "${{ github.event_name }}" || s.Env["REF"] != "${{ github.ref }}" {
		t.Errorf("Dispatched on main env %v, want EVENT github.event_name and REF github.ref", s.Env)
	}
	if strings.Contains(s.Run, "${{") {
		t.Errorf("the script interpolates an expression; it must read env only:\n%s", s.Run)
	}
	for _, kind := range []string{"user", "org"} {
		for _, tc := range []struct {
			event, ref string
			code       int
		}{
			{"workflow_dispatch", "refs/heads/main", 0},
			{"workflow_dispatch", "refs/heads/feature", 1},
			{"workflow_dispatch", "refs/heads/main-old", 1},
			{"workflow_dispatch", "refs/heads/x/refs/heads/main", 1},
			{"workflow_dispatch", "refs/tags/main", 1},
			{"workflow_dispatch", "main", 1},
			{"workflow_dispatch", "", 1},
			{"push", "refs/heads/main", 1},
			{"schedule", "refs/heads/main", 1},
			{"", "refs/heads/main", 1},
		} {
			ctx := callCtx(t, f.w, tc.event, tc.ref, testOwner, "private", rotateInputs(kind, false), nil)
			if !runsIn(t, s.If, ctx) {
				t.Errorf("kind %s %s on %s: the check does not run", kind, tc.event, tc.ref)
			}
			out, code := runStepScript(t, s, "", envIn(t, s, ctx), nil)
			if code != tc.code {
				t.Errorf("kind %s %s on %q: exit %d, want %d\n%s", kind, tc.event, tc.ref, code, tc.code, out)
			}
			if msg := "::error::rotate runs only from a workflow_dispatch on main (got " + tc.event + " on " + tc.ref + ")"; tc.code != 0 && !strings.Contains(out, msg) {
				t.Errorf("kind %s %s on %q: output lacks %q:\n%s", kind, tc.event, tc.ref, msg, out)
			}
		}
	}
}

// Kind org: preflight mints a read App token for the organization, checks
// that both actors are active organization owners and that only
// organization owners can write, with plan-apply's scripts; the kind user
// checks (the owner's dispatch, no other collaborator, the apply-review
// reviewer) do not run. Kind user is the reverse.
func TestEngine_RotateOrgPreflight(t *testing.T) {
	f := engineWorkflow(t, rotateFile)
	pa := engineWorkflow(t, planApplyFile)
	pre := f.w.Jobs["preflight"]
	ifs := map[string]string{
		"Read App token":                     "inputs.kind == 'org'",
		orgOwnerStep:                         "inputs.kind == 'org'",
		"Only organization owners can write": "inputs.kind == 'org'",
		"Dispatched by the owner":            "inputs.kind != 'org'",
		"No collaborators besides the owner": "inputs.kind != 'org'",
		reviewerStep:                         "github.event.repository.visibility == 'public' && inputs.kind != 'org'",
	}
	for n, want := range ifs {
		if got := stepByName(t, f.w, "preflight", n).If; got != want {
			t.Errorf("preflight %q if %q, want %q", n, got, want)
		}
	}
	org := map[string]bool{"Read App token": true, orgOwnerStep: true, "Only organization owners can write": true}
	for _, vis := range []string{"private", "public"} {
		for _, kind := range []string{"user", "org"} {
			ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", testOwner, vis, rotateInputs(kind, false), nil)
			for n := range ifs {
				want := org[n] == (kind == "org")
				if n == reviewerStep {
					want = kind == "user" && vis == "public"
				}
				if got := runsIn(t, stepByName(t, f.w, "preflight", n).If, ctx); got != want {
					t.Errorf("kind %s live %s: %q runs = %v, want %v", kind, vis, n, got, want)
				}
			}
		}
	}
	// The org checks come after Secrets present (which checks the read App
	// pair), the read token first.
	sp, r := stepIndex(pre, "Secrets present"), stepIndex(pre, "Read App token")
	if sp < 0 || r < sp || stepIndex(pre, "Only organization owners can write") < r {
		t.Errorf("preflight: Secrets present %d, Read App token %d, Only organization owners can write %d", sp, r, stepIndex(pre, "Only organization owners can write"))
	}
	// plan-apply's checks, word for word.
	for _, n := range []string{orgOwnerStep, "Only organization owners can write"} {
		got, want := stepByName(t, f.w, "preflight", n), stepByName(t, pa.w, "preflight", n)
		if got.Run != want.Run || fmt.Sprint(got.Env) != fmt.Sprint(want.Env) {
			t.Errorf("preflight %q differs from plan-apply's (run or env)", n)
		}
	}
	got, want := stepByName(t, f.w, "preflight", "Read App token"), stepByName(t, pa.w, "preflight", "Read App token")
	if got.Uses != want.Uses || got.ID != want.ID || fmt.Sprint(got.With) != fmt.Sprint(want.With) {
		t.Errorf("preflight Read App token = %v %v %v, want plan-apply's %v %v %v", got.ID, got.Uses, got.With, want.ID, want.Uses, want.With)
	}
}

// A re-run of rekey alone keeps the preflight's result, so rekey checks the
// actors again with the read App token before it mints the write App
// token; the purge token and the purge run for kind org only once that
// check passed. Kind user purges with its PAT and mints nothing.
func TestEngine_RotateRekeyRechecksOrgOwner(t *testing.T) {
	f := engineWorkflow(t, rotateFile)
	j := f.w.Jobs["rekey"]
	r, c, w := stepIndex(j, "Read App token"), stepIndex(j, orgOwnerStep), stepIndex(j, "Write App token")
	rk, wp, fp := stepIndex(j, "Rekey"), stepIndex(j, "Write App token for purge"), stepIndex(j, purgeStep)
	if r < 0 || r >= c || c >= w || w+1 != rk || rk >= wp || wp+1 != fp {
		t.Errorf("rekey: Read App token %d, %s %d, Write App token %d, Rekey %d, Write App token for purge %d, purge %d", r, orgOwnerStep, c, w, rk, wp, fp)
	}
	for n, want := range map[string]string{
		"Read App token":            "inputs.kind == 'org'",
		orgOwnerStep:                "inputs.kind == 'org'",
		"Write App token":           "inputs.kind == 'org'",
		"Rekey":                     "",
		"Write App token for purge": "inputs.purge_history && inputs.kind == 'org' && steps.org_owner.outcome == 'success'",
		purgeStep:                   "inputs.purge_history && (inputs.kind != 'org' || steps.org_owner.outcome == 'success')",
	} {
		if got := strings.TrimSpace(stepByName(t, f.w, "rekey", n).If); got != want {
			t.Errorf("rekey %q if %q, want %q", n, got, want)
		}
	}
	s := stepByName(t, f.w, "rekey", orgOwnerStep)
	if s.ID != "org_owner" {
		t.Errorf("rekey %q id %q, want org_owner", orgOwnerStep, s.ID)
	}
	pre := stepByName(t, f.w, "preflight", orgOwnerStep)
	if s.Run != pre.Run || fmt.Sprint(s.Env) != fmt.Sprint(pre.Env) {
		t.Errorf("rekey %q differs from the preflight's (run or env)", orgOwnerStep)
	}
	// Only Secrets present names a write secret before the check.
	write := func(n string) bool {
		return n == "GHYAML_WRITE_TOKEN" || strings.HasPrefix(n, "GHYAML_WRITE_APP_")
	}
	for i, prior := range j.Steps[:c] {
		if prior.Name != "Secrets present" && slices.ContainsFunc(stepSecrets(prior), write) {
			t.Errorf("rekey step %d %q holds a write secret before %s", i, prior.Name, orgOwnerStep)
		}
	}
	tokens := []string{"Read App token", "Write App token", "Write App token for purge"}
	for _, tc := range []struct {
		kind, owner      string
		purge            bool
		purgeToken, runs bool
	}{
		{"org", "success", true, true, true},
		{"org", "failure", true, false, false},
		{"org", "skipped", true, false, false},
		{"org", "success", false, false, false},
		{"user", "skipped", true, false, true},
		{"user", "skipped", false, false, false},
	} {
		ctx := rotateCtx(t, f.w, tc.kind, tc.purge)
		ctx["steps"].(map[string]any)["org_owner"] = map[string]any{"outcome": tc.owner}
		if got := runsIn(t, stepByName(t, f.w, "rekey", "Write App token for purge").If, ctx); got != tc.purgeToken {
			t.Errorf("kind %s owner check %s purge %v: purge token minted = %v, want %v", tc.kind, tc.owner, tc.purge, got, tc.purgeToken)
		}
		if got := runsIn(t, stepByName(t, f.w, "rekey", purgeStep).If, ctx); got != tc.runs {
			t.Errorf("kind %s owner check %s purge %v: purge runs = %v, want %v", tc.kind, tc.owner, tc.purge, got, tc.runs)
		}
		if tc.kind == "user" {
			for _, n := range append(tokens, orgOwnerStep) {
				if runsIn(t, stepByName(t, f.w, "rekey", n).If, ctx) {
					t.Errorf("kind user purge %v: %q runs", tc.purge, n)
				}
			}
		}
	}
	// A re-run of rekey by someone who is not an owner fails, with the read
	// App token.
	const gh = `for a in "$@"; do
  case $a in
    orgs/acme-org/memberships/boss) echo "active admin"; exit 0 ;;
    orgs/acme-org/memberships/member) echo "active member"; exit 0 ;;
    orgs/*) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;;
  esac
done
exit 2`
	for _, tc := range []struct {
		triggering string
		code       int
	}{{"boss", 0}, {"member", 1}, {"ghyaml-read[bot]", 1}, {"", 1}} {
		ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", "boss", "private", rotateInputs("org", true), nil)
		ghc := ctx["github"].(map[string]any)
		ghc["triggering_actor"], ghc["repository_owner"] = tc.triggering, "acme-org"
		env := envIn(t, s, ctx)
		if env["GITHUB_TOKEN"] != "rtok" {
			t.Errorf("rekey %s GITHUB_TOKEN = %q, want the read App token", orgOwnerStep, env["GITHUB_TOKEN"])
		}
		out, code := runStepScript(t, s, "", env, map[string]string{"gh": gh})
		if code != tc.code {
			t.Errorf("re-run by %q: exit %d, want %d\n%s", tc.triggering, code, tc.code, out)
		}
		if tc.code != 0 && !strings.Contains(out, orgOwnerError) {
			t.Errorf("re-run by %q: output lacks %q:\n%s", tc.triggering, orgOwnerError, out)
		}
	}
}

// Rekey and the purge write the state branch with the write App's tokens
// for kind org (rekey never starts the GitHub provider, so no GITHUB_APP_*)
// and keep the state on this repository even when GHYAML_STATE_REPO is
// set; kind user keeps the write PAT and the state repository secret. The
// state keys are the callCtx secrets.
func TestEngine_RotateOrgStepEnv(t *testing.T) {
	f := engineWorkflow(t, rotateFile)
	rekey, purge := stepByName(t, f.w, "rekey", "Rekey"), stepByName(t, f.w, "rekey", purgeStep)
	if rekey.Env["GITHUB_TOKEN"] != writeTokenExpr || purge.Env["GITHUB_TOKEN"] != purgeTokenExpr {
		t.Errorf("Rekey GITHUB_TOKEN %q, purge %q; want %q and %q", rekey.Env["GITHUB_TOKEN"], purge.Env["GITHUB_TOKEN"], writeTokenExpr, purgeTokenExpr)
	}
	for k := range rekey.Env {
		if strings.HasPrefix(k, "GITHUB_APP_") {
			t.Errorf("Rekey env sets %s; rekey never starts the GitHub provider", k)
		}
	}
	for _, tc := range []struct{ kind, token, stateRepo, purgeToken string }{
		{"org", "wtok", "", "wptok"},
		{"user", "write", "other/state", "write"},
	} {
		ctx := rotateCtx(t, f.w, tc.kind, true)
		sec := ctx["secrets"].(map[string]any)
		sec["GHYAML_STATE_REPO"] = "other/state"
		want := map[string]string{
			"GITHUB_TOKEN": tc.token, "GITHUB_YAML_STATE_REPO": tc.stateRepo,
			"GITHUB_YAML_STATE_KEY": fmt.Sprint(sec["GHYAML_STATE_KEY"]), "GITHUB_YAML_STATE_KEY_NEXT": fmt.Sprint(sec["GHYAML_STATE_KEY_NEXT"]),
		}
		env := envIn(t, rekey, ctx)
		if len(env) != len(want) {
			t.Errorf("kind %s Rekey env %d keys, want exactly %v", tc.kind, len(env), slices.Sorted(maps.Keys(want)))
		}
		for k, v := range want {
			if got, ok := env[k]; !ok || got != v {
				t.Errorf("kind %s Rekey %s = %q (set %v), want %q", tc.kind, k, got, ok, v)
			}
		}
		if got := envIn(t, purge, ctx)["GITHUB_TOKEN"]; got != tc.purgeToken {
			t.Errorf("kind %s purge GITHUB_TOKEN = %q, want %q", tc.kind, got, tc.purgeToken)
		}
	}
}

// Rekey never initialises terraform/root/org, the one root that declares
// billing_email, so no rotate step and no workflow_call secret takes
// GHYAML_BILLING_EMAIL.
func TestEngine_RotateNeverTakesBillingEmail(t *testing.T) {
	f := engineWorkflow(t, rotateFile)
	wc, _ := f.w.On["workflow_call"].(map[string]any)
	sec, _ := wc["secrets"].(map[string]any)
	if _, ok := sec["GHYAML_BILLING_EMAIL"]; ok {
		t.Error("rotate declares the secret GHYAML_BILLING_EMAIL")
	}
	for jn, j := range f.w.Jobs {
		for _, s := range j.Steps {
			if slices.Contains(stepSecrets(s), "GHYAML_BILLING_EMAIL") || strings.Contains(s.Env["NEED"], "GHYAML_BILLING_EMAIL") {
				t.Errorf("job %s step %q takes GHYAML_BILLING_EMAIL", jn, s.Name)
			}
			for k, v := range s.Env {
				if strings.Contains(strings.ToUpper(k+" "+v), "BILLING") {
					t.Errorf("job %s step %q env %s=%q", jn, s.Name, k, v)
				}
			}
		}
	}
}

// Kind org binds the kind input to github-yaml.yaml in rekey before any App
// token is minted. Kind user does not validate: a config error elsewhere
// must not block an emergency rotation.
func TestEngine_RotateValidatesKind(t *testing.T) {
	f := engineWorkflow(t, rotateFile)
	j := f.w.Jobs["rekey"]
	s := stepByName(t, f.w, "rekey", "Validate")
	if s.If != "inputs.kind == 'org'" {
		t.Errorf("Validate if %q, want inputs.kind == 'org'", s.If)
	}
	if s.Env["KIND"] != "${{ inputs.kind }}" || !strings.Contains(s.Run, `--ci-kind "$KIND"`) || strings.Contains(s.Run, "${{") {
		t.Errorf("Validate env %v run %q, want KIND and --ci-kind \"$KIND\"", s.Env, s.Run)
	}
	if len(stepSecrets(s)) > 0 {
		t.Error("Validate holds a secret")
	}
	if v, r := stepIndex(j, "Validate"), stepIndex(j, "Read App token"); v < 0 || v > r {
		t.Errorf("rekey: Validate %d, Read App token %d; want Validate first", v, r)
	}
	for kind, want := range map[string]bool{"org": true, "user": false} {
		if got := runsIn(t, s.If, rotateCtx(t, f.w, kind, false)); got != want {
			t.Errorf("kind %s: Validate runs = %v, want %v", kind, got, want)
		}
	}
}

// adoptPublicConfigRefusal refuses CI adoption outside scope public in a
// public config repository: its logs and artifact are public, and the
// adopted repositories need not be.
const adoptPublicConfigRefusal = "::error::this config repository is public; CI adoption outside scope public would publish non-public repositories. Use `task adopt-repo`"

// adoptOrgPublicRefusal refuses kind org with scope public: organization CI
// keeps its state on this repository's state branch.
const adoptOrgPublicRefusal = "::error::organization CI adoption is private or all scope only"

// withInputDefaults is inputs with each workflow_call input that has a
// default and is missing from inputs set to that default, as GitHub does
// for a caller that does not pass it.
func withInputDefaults(t *testing.T, w workflow, inputs map[string]any) map[string]any {
	t.Helper()
	wc, _ := w.On["workflow_call"].(map[string]any)
	decl, _ := wc["inputs"].(map[string]any)
	out := map[string]any{}
	for k, v := range decl {
		spec, _ := v.(map[string]any)
		if d, ok := spec["default"]; ok {
			out[k] = d
		}
	}
	for k, v := range inputs {
		out[k] = v
	}
	return out
}

// adoptChecks are the adopt preflight's check steps: every step before its
// first uses: step (checkout).
func adoptChecks(t *testing.T, w workflow) []wfStep {
	t.Helper()
	pre, ok := w.Jobs["preflight"]
	if !ok {
		t.Fatal("adopt has no preflight job")
	}
	var out []wfStep
	for _, s := range pre.Steps {
		if s.Uses != "" {
			break
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		t.Fatal("adopt preflight has no check step before checkout")
	}
	return out
}

// The adopt preflight (docs/ci.md#adopt): only a workflow_dispatch on
// main by the owner (actor and triggering_actor, ignoring case) passes; the
// job condition is false or a check script exits 1 otherwise. export-plan
// needs preflight and open-pr needs export-plan.
func TestEngine_AdoptPreflight(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	checks := adoptChecks(t, f.w)
	pre := f.w.Jobs["preflight"]
	if !slices.Equal(needsOf(f.w.Jobs["export-plan"].Needs), []string{"preflight"}) {
		t.Errorf("export-plan needs %v, want [preflight]", f.w.Jobs["export-plan"].Needs)
	}
	if !slices.Equal(needsOf(f.w.Jobs["open-pr"].Needs), []string{"export-plan"}) || !dependsOn(f.w, "open-pr", "preflight") {
		t.Errorf("open-pr needs %v, want [export-plan]", f.w.Jobs["open-pr"].Needs)
	}
	if want := stepByName(t, engineWorkflow(t, planApplyFile).w, "preflight", "Dispatched by the owner").Run; stepByName(t, f.w, "preflight", "Dispatched by the owner").Run != want {
		t.Error("the adopt actor check script differs from the plan-apply one")
	}
	main := "refs/heads/main"
	// kind "" is a caller that does not pass kind (GitHub fills the default
	// user); the checks before checkout hold no secret, so the org rows show
	// that an org dispatch is refused only by the ref here, its owners being
	// checked after the Read App token (TestEngine_AdoptOrgPreflight).
	for _, tc := range []struct {
		name, event, ref, actor, triggering, kind string
		pass                                      bool
	}{
		{"org dispatch on main", "workflow_dispatch", main, "boss", "boss", "org", true},
		{"org dispatch on a feature branch", "workflow_dispatch", "refs/heads/feature", "boss", "boss", "org", false},
		{"org push to main", "push", main, "boss", "boss", "org", false},
		{"owner dispatch on main", "workflow_dispatch", main, testOwner, testOwner, "", true},
		{"owner dispatch on main, other case", "workflow_dispatch", main, "Example-User", "EXAMPLE-USER", "", true},
		{"owner dispatch on a feature branch", "workflow_dispatch", "refs/heads/feature", testOwner, testOwner, "", false},
		{"push to main", "push", main, testOwner, testOwner, "", false},
		{"schedule on main", "schedule", main, testOwner, testOwner, "", false},
		{"pull request", "pull_request", "refs/pull/1/merge", testOwner, testOwner, "", false},
		{"dispatch by another actor", "workflow_dispatch", main, "friend-user", "friend-user", "", false},
		{"re-run by another actor", "workflow_dispatch", main, testOwner, "friend-user", "", false},
		{"dispatch by another actor, re-run by the owner", "workflow_dispatch", main, "friend-user", testOwner, "", false},
	} {
		in := map[string]any{"runner": testRunner, "scope": "private", "repos": "web"}
		if tc.kind != "" {
			in["kind"] = tc.kind
		}
		ctx := callCtx(t, f.w, tc.event, tc.ref, tc.actor, "private", withInputDefaults(t, f.w, in), nil)
		ctx["github"].(map[string]any)["triggering_actor"] = tc.triggering
		pass := runsIn(t, pre.If, ctx)
		var outs []string
		for _, s := range checks {
			if !pass || !runsIn(t, s.If, ctx) {
				continue
			}
			out, code := runStepScript(t, s, "", envIn(t, s, ctx), nil)
			if code != 0 {
				pass = false
				outs = append(outs, out)
				if !strings.Contains(out, "::error::") {
					t.Errorf("%s: step %q refused without an ::error:: line:\n%s", tc.name, s.Name, out)
				}
			}
		}
		if pass != tc.pass {
			t.Errorf("%s: passes = %v, want %v\n%s", tc.name, pass, tc.pass, strings.Join(outs, "\n"))
		}
	}
}

// The CI adoption scope matrix (v0.5.0): kind user adopts in scope public
// from a config repository of any visibility, and in scope private or all
// only from one that is not public; kind org adopts in scope private or all
// only, from one that is not public ("Only organization owners can write"
// checks the visibility again). The first step, with no if:, refuses the
// rest with an ::error:: line. Kind "" leaves KIND unset: a caller from
// before v0.5.0, kind user.
func TestEngine_AdoptScopeMatrix(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	first := f.w.Jobs["preflight"].Steps[0]
	if first.Name != "CI adoption scope" || first.If != "" {
		t.Errorf("the first adopt step is %q with if %q, want CI adoption scope with none", first.Name, first.If)
	}
	if first.Env["SCOPE"] != "${{ inputs.scope }}" || first.Env["VIS"] != "${{ github.event.repository.visibility }}" || first.Env["KIND"] != "${{ inputs.kind }}" {
		t.Errorf("the first adopt step env = %v", first.Env)
	}
	for _, kind := range []string{"", "user", "org"} {
		for _, scope := range []string{"private", "all", "public"} {
			for _, vis := range []string{"private", "internal", "public"} {
				var msg string
				switch {
				case kind == "org" && scope == "public":
					msg = adoptOrgPublicRefusal
				case vis == "public" && scope != "public":
					msg = adoptPublicConfigRefusal
				}
				env := map[string]string{"SCOPE": scope, "VIS": vis}
				if kind != "" {
					env["KIND"] = kind
				}
				out, code := runStepScript(t, first, "", env, nil)
				if want := map[bool]int{true: 1, false: 0}[msg != ""]; code != want {
					t.Errorf("kind %q scope %s live %s: exit %d, want %d\n%s", kind, scope, vis, code, want, out)
				}
				if msg != "" && !strings.Contains(out, msg) {
					t.Errorf("kind %q scope %s live %s: output lacks %q:\n%s", kind, scope, vis, msg, out)
				}
				if msg == "" && strings.Contains(out, "::error::") {
					t.Errorf("kind %q scope %s live %s: passes with an ::error:: line:\n%s", kind, scope, vis, out)
				}
			}
		}
	}
}

// The CLI's token in adopt's export-plan: for kind org the read App token
// minted right before that step (never the PAT, an empty string when
// there is none); the read PAT for kind user.
const (
	adoptExportTokenExpr  = "${{ inputs.kind == 'org' && steps.read_app_export.outputs.token || inputs.kind != 'org' && secrets.GHYAML_READ_TOKEN || '' }}"
	adoptPlanTokenExpr    = "${{ inputs.kind == 'org' && steps.read_app_plan.outputs.token || inputs.kind != 'org' && secrets.GHYAML_READ_TOKEN || '' }}"
	adoptOrgPlanTokenExpr = "${{ inputs.kind == 'org' && steps.read_app_org.outputs.token || inputs.kind != 'org' && secrets.GHYAML_READ_TOKEN || '' }}"
	adoptOrgPlanStep      = "Plan the organization"
	adoptOrgPlanIf        = "inputs.kind == 'org' && steps.export.outputs.names != ''"
)

// adoptInputs are an adopt caller's with: values for kind (user or org).
func adoptInputs(kind string) map[string]any {
	return map[string]any{"runner": testRunner, "scope": "private", "repos": "web", "kind": kind}
}

// adoptCtx is a dispatch of adopt on main by the owner of a private config
// repo of kind kind, whose Export left the name web.
func adoptCtx(t *testing.T, w workflow, kind string) map[string]any {
	t.Helper()
	ctx := callCtx(t, w, "workflow_dispatch", "refs/heads/main", testOwner, "private", adoptInputs(kind), nil)
	ctx["steps"].(map[string]any)["export"] = map[string]any{"outputs": map[string]any{"names": "web"}}
	return ctx
}

// stagedTree is every file under dir with its content, by relative path.
func stagedTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			r, _ := filepath.Rel(dir, p)
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				t.Fatal(rerr)
			}
			out[r] = string(b)
		}
		return nil
	})
	return out
}

// For kind org the adopt preflight mints a read App token and runs the
// organization owner checks of ghyaml-plan-apply.yml, word for word; the
// kind user checks (the owner's dispatch, no other collaborator) do not
// run. Kind user, and a caller without kind, is the reverse.
func TestEngine_AdoptOrgPreflight(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	pa := engineWorkflow(t, planApplyFile)
	pre := f.w.Jobs["preflight"]
	ifs := map[string]string{
		"Read App token":                     "inputs.kind == 'org'",
		orgOwnerStep:                         "inputs.kind == 'org'",
		"Only organization owners can write": "inputs.kind == 'org'",
		"Dispatched by the owner":            "inputs.kind != 'org'",
		"No collaborators besides the owner": "inputs.kind != 'org'",
	}
	for n, want := range ifs {
		if got := stepByName(t, f.w, "preflight", n).If; got != want {
			t.Errorf("preflight %q if %q, want %q", n, got, want)
		}
	}
	org := map[string]bool{"Read App token": true, orgOwnerStep: true, "Only organization owners can write": true}
	for _, kind := range []string{"", "user", "org"} {
		in := adoptInputs(kind)
		if kind == "" {
			delete(in, "kind")
		}
		ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", testOwner, "private", withInputDefaults(t, f.w, in), nil)
		for n := range ifs {
			if got, want := runsIn(t, stepByName(t, f.w, "preflight", n).If, ctx), org[n] == (kind == "org"); got != want {
				t.Errorf("kind %q: %q runs = %v, want %v", kind, n, got, want)
			}
		}
	}
	// CI adoption scope stays step 0, Kind input is step 1.
	if len(pre.Steps) < 2 || pre.Steps[0].Name != "CI adoption scope" || pre.Steps[1].Name != "Kind input" {
		t.Fatalf("preflight steps 0 and 1 are not CI adoption scope, Kind input")
	}
	// The org checks come after Secrets present (which checks the read App
	// pair), the read token first, and no engine code runs among them.
	sp, r := stepIndex(pre, "Secrets present"), stepIndex(pre, "Read App token")
	c, w := stepIndex(pre, orgOwnerStep), stepIndex(pre, "Only organization owners can write")
	if sp < 0 || r < sp || c < r || w < r {
		t.Fatalf("preflight: Secrets present %d, Read App token %d, %s %d, Only organization owners can write %d", sp, r, orgOwnerStep, c, w)
	}
	for _, s := range pre.Steps[r+1 : max(c, w)+1] {
		if s.Uses != "" || strings.Contains(s.Run, "go ") {
			t.Errorf("preflight step %q runs code between the Read App token and the org checks", s.Name)
		}
	}
	// plan-apply's checks, word for word.
	for _, n := range []string{"Kind input", orgOwnerStep, "Only organization owners can write"} {
		got, want := stepByName(t, f.w, "preflight", n), stepByName(t, pa.w, "preflight", n)
		if got.Run != want.Run || fmt.Sprint(got.Env) != fmt.Sprint(want.Env) {
			t.Errorf("preflight %q differs from plan-apply's (run or env)", n)
		}
	}
	got, want := stepByName(t, f.w, "preflight", "Read App token"), stepByName(t, pa.w, "preflight", "Read App token")
	if got.Uses != want.Uses || got.ID != want.ID || fmt.Sprint(got.With) != fmt.Sprint(want.With) {
		t.Errorf("preflight Read App token = %v %v %v, want plan-apply's %v %v %v", got.ID, got.Uses, got.With, want.ID, want.Uses, want.With)
	}
}

// "Re-run this job" reruns export-plan alone and keeps the preflight's
// result, so export-plan checks the actors again with a read App token
// before the first token that reaches engine code. The token steps after
// it carry no status function, so a failed check (implicit success())
// stops them.
func TestEngine_AdoptExportPlanRechecksOrgOwner(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	pa := engineWorkflow(t, planApplyFile)
	j := f.w.Jobs["export-plan"]
	i := stepIndex(j, "Read App token")
	c := stepIndex(j, orgOwnerStep)
	if i < 0 || c != i+1 || stepIndex(j, "Read App token for Export") != i+2 || stepIndex(j, "Export") != i+3 {
		t.Fatalf("export-plan: Read App token %d, %s %d, Read App token for Export %d, Export %d; want consecutive",
			i, orgOwnerStep, c, stepIndex(j, "Read App token for Export"), stepIndex(j, "Export"))
	}
	ifs := map[string]string{
		"Read App token":                           "inputs.kind == 'org'",
		orgOwnerStep:                               "inputs.kind == 'org'",
		"Read App token for Export":                "inputs.kind == 'org'",
		"Read App token for Plan":                  adoptOrgPlanIf,
		"Read App token for the organization plan": adoptOrgPlanIf,
		adoptOrgPlanStep:                           adoptOrgPlanIf,
		"Export":                                   "",
		"Plan":                                     "steps.export.outputs.names != ''",
	}
	for n, want := range ifs {
		if got := strings.TrimSpace(stepByName(t, f.w, "export-plan", n).If); got != want {
			t.Errorf("export-plan %q if %q, want %q", n, got, want)
		}
	}
	for _, s := range j.Steps[c+1:] {
		for _, fn := range []string{"always()", "failure()", "cancelled()", "success()"} {
			if strings.Contains(s.If, fn) {
				t.Errorf("export-plan step %q if %q runs past a failed %s", s.Name, s.If, orgOwnerStep)
			}
		}
	}
	// Before the check no step gets a secret but Secrets present and the
	// Read App token itself.
	for _, s := range j.Steps[:c] {
		if s.Name == "Secrets present" || s.Name == "Read App token" {
			continue
		}
		if len(stepSecrets(s)) > 0 {
			t.Errorf("export-plan step %q gets %v before %s", s.Name, stepSecrets(s), orgOwnerStep)
		}
	}
	s := stepByName(t, f.w, "export-plan", orgOwnerStep)
	want := stepByName(t, pa.w, "preflight", orgOwnerStep)
	if s.Run != want.Run || fmt.Sprint(s.Env) != fmt.Sprint(want.Env) {
		t.Errorf("export-plan %q differs from plan-apply's preflight (run or env)", orgOwnerStep)
	}
	for _, tc := range []struct {
		kind, names string
		runs        bool
	}{{"org", "web", true}, {"org", "", false}, {"user", "web", false}, {"user", "", false}} {
		ctx := adoptCtx(t, f.w, tc.kind)
		ctx["steps"].(map[string]any)["export"] = map[string]any{"outputs": map[string]any{"names": tc.names}}
		for _, n := range []string{"Read App token for Plan", "Read App token for the organization plan", adoptOrgPlanStep} {
			if got := runsIn(t, stepByName(t, f.w, "export-plan", n).If, ctx); got != tc.runs {
				t.Errorf("kind %s names %q: %q runs = %v, want %v", tc.kind, tc.names, n, got, tc.runs)
			}
		}
		for _, n := range []string{"Read App token", orgOwnerStep, "Read App token for Export"} {
			if got := runsIn(t, stepByName(t, f.w, "export-plan", n).If, ctx); got != (tc.kind == "org") {
				t.Errorf("kind %s: %q runs = %v", tc.kind, n, got)
			}
		}
	}
	// A re-run of export-plan by someone who is not an owner fails, with the
	// read App token.
	const gh = `for a in "$@"; do
  case $a in
    orgs/acme-org/memberships/boss) echo "active admin"; exit 0 ;;
    orgs/acme-org/memberships/member) echo "active member"; exit 0 ;;
    orgs/*) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;;
  esac
done
exit 2`
	for _, tc := range []struct {
		triggering string
		code       int
	}{{"boss", 0}, {"member", 1}, {"ghyaml-read[bot]", 1}, {"", 1}} {
		ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", "boss", "private", adoptInputs("org"), nil)
		ghc := ctx["github"].(map[string]any)
		ghc["triggering_actor"], ghc["repository_owner"] = tc.triggering, "acme-org"
		env := envIn(t, s, ctx)
		if env["GITHUB_TOKEN"] != "rtok" {
			t.Errorf("export-plan %s GITHUB_TOKEN = %q, want the read App token", orgOwnerStep, env["GITHUB_TOKEN"])
		}
		out, code := runStepScript(t, s, "", env, map[string]string{"gh": gh})
		if code != tc.code {
			t.Errorf("re-run by %q: exit %d, want %d\n%s", tc.triggering, code, tc.code, out)
		}
		if tc.code != 0 && !strings.Contains(out, orgOwnerError) {
			t.Errorf("re-run by %q: output lacks %q:\n%s", tc.triggering, orgOwnerError, out)
		}
	}
}

// The engine variables of adopt's engine steps, per kind: each read App
// token is that step's own, and the plans get the read App key for the
// provider, as plan-apply's Plan.
func TestEngine_AdoptOrgStepEnv(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	plan, orgPlan := stepByName(t, f.w, "export-plan", "Plan"), stepByName(t, f.w, "export-plan", adoptOrgPlanStep)
	for _, tc := range []struct {
		s    wfStep
		want map[string]string
	}{
		{plan, map[string]string{"GITHUB_TOKEN": adoptPlanTokenExpr, "GITHUB_APP_INSTALLATION_ID": "${{ steps.read_app_plan.outputs.installation-id }}"}},
		{orgPlan, map[string]string{"GITHUB_TOKEN": adoptOrgPlanTokenExpr, "GITHUB_APP_INSTALLATION_ID": "${{ steps.read_app_org.outputs.installation-id }}"}},
	} {
		for k, v := range map[string]string{
			"GITHUB_YAML_STATE_KEY": "${{ secrets.GHYAML_STATE_KEY }}", "GITHUB_APP_ID": "${{ secrets.GHYAML_READ_APP_CLIENT_ID }}",
			"GITHUB_APP_PEM_FILE": "${{ secrets.GHYAML_READ_APP_KEY }}", "TF_VAR_billing_email": "${{ secrets.GHYAML_BILLING_EMAIL }}",
			"OUT": "${{ runner.temp }}/adopt",
		} {
			tc.want[k] = v
		}
		for k, v := range tc.want {
			if tc.s.Env[k] != v {
				t.Errorf("%s env %s = %q, want %q", tc.s.Name, k, tc.s.Env[k], v)
			}
		}
	}
	org := adoptCtx(t, f.w, "org")
	if got := envIn(t, stepByName(t, f.w, "export-plan", "Export"), org)["GITHUB_TOKEN"]; got != "rtok" {
		t.Errorf("org Export GITHUB_TOKEN = %q, want rtok", got)
	}
	for _, s := range []wfStep{plan, orgPlan} {
		env := envIn(t, s, org)
		for k, want := range map[string]string{
			"GITHUB_TOKEN": "rtok", "GITHUB_APP_ID": "read-client-id", "GITHUB_APP_INSTALLATION_ID": "41",
			"GITHUB_APP_PEM_FILE": "read-app-key", "TF_VAR_billing_email": "billing", "GITHUB_YAML_STATE_KEY": "k:p",
		} {
			if env[k] != want {
				t.Errorf("org %s %s = %q, want %q", s.Name, k, env[k], want)
			}
		}
	}
	user := adoptCtx(t, f.w, "user")
	for _, n := range []string{"Export", "Plan", adoptOrgPlanStep} {
		if got := envIn(t, stepByName(t, f.w, "export-plan", n), user)["GITHUB_TOKEN"]; got != "read" {
			t.Errorf("user %s GITHUB_TOKEN = %q, want read", n, got)
		}
	}
}

// fakeOrgPlanGo is a go for Plan the organization: it logs its arguments
// to ARGS_LOG, writes FAKE_SUMMARY (printf %b) to .plans/summary.txt when
// set, and exits FAKE_RC.
const fakeOrgPlanGo = `echo "$*" >> "$ARGS_LOG"
if [ -n "$FAKE_SUMMARY" ]; then mkdir -p .plans && printf '%b' "$FAKE_SUMMARY" > .plans/summary.txt; fi
exit "${FAKE_RC:-0}"`

// A single plan rewrites .plans/summary.txt (the org: line, no digest
// trailer), so Plan the organization runs after Plan has staged
// summary.txt, never touches $OUT, and only its org: line reaches the
// step summary. The artifact keeps plan-all's summary.
func TestEngine_AdoptOrgPlanAfterArtifactCopy(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	j := f.w.Jobs["export-plan"]
	p, o := stepIndex(j, "Plan"), stepIndex(j, adoptOrgPlanStep)
	u := slices.IndexFunc(j.Steps, func(s wfStep) bool { return strings.Contains(s.Uses, "upload-artifact") })
	if p < 0 || o <= p || u <= o {
		t.Fatalf("export-plan: Plan %d, %s %d, upload %d; want that order", p, adoptOrgPlanStep, o, u)
	}
	dir, stage := t.TempDir(), filepath.Join(t.TempDir(), "adopt")
	plant(t, dir, map[string]string{"repos/web.yaml": "name: web\n", ".sum": "", ".sum2": ""})
	first := "repos/web: 1 to import.\n# digest: sha256:" + digestA + "\n"
	planGo := `mkdir -p .plans && printf 'repos/web: 1 to import.\n# digest: sha256:%s\n' "` + digestA + `" > .plans/summary.txt`
	if out, code := runStepScript(t, stepByName(t, f.w, "export-plan", "Plan"), dir, map[string]string{"NAMES": "web", "OUT": stage,
		"GITHUB_STEP_SUMMARY": filepath.Join(dir, ".sum"), "SCOPE": "private"}, map[string]string{"go": planGo}); code != 0 {
		t.Fatalf("Plan failed (%d):\n%s", code, out)
	}
	before := stagedTree(t, stage)
	if before["summary.txt"] != first {
		t.Fatalf("Plan staged summary.txt %q, want %q", before["summary.txt"], first)
	}
	gsum := filepath.Join(dir, ".sum2")
	out, code := runStepScript(t, stepByName(t, f.w, "export-plan", adoptOrgPlanStep), dir, map[string]string{"OUT": stage,
		"GITHUB_STEP_SUMMARY": gsum, "ARGS_LOG": filepath.Join(dir, ".args"), "FAKE_SUMMARY": `repos/web: 1 to import.\norg: no changes\n`},
		map[string]string{"go": fakeOrgPlanGo})
	if code != 0 {
		t.Fatalf("%s failed (%d):\n%s", adoptOrgPlanStep, code, out)
	}
	if after := stagedTree(t, stage); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("%s changed $OUT: %v, was %v", adoptOrgPlanStep, after, before)
	}
	sum, _ := os.ReadFile(gsum)
	if !strings.Contains(string(sum), "### Organization plan") || !strings.Contains(string(sum), "org: no changes") {
		t.Errorf("step summary lacks the organization plan:\n%s", sum)
	}
	if strings.Contains(string(sum), "repos/web") {
		t.Errorf("step summary carries more than the org: line:\n%s", sum)
	}
}

// An organization plan with changes (or a failed one) fails the job before
// the upload, with the task adopt-repo fallback, and leaves $OUT as Plan
// staged it.
func TestEngine_AdoptOrgPlanRefusal(t *testing.T) {
	s := stepByName(t, engineWorkflow(t, adoptFile).w, "export-plan", adoptOrgPlanStep)
	for _, tc := range []struct {
		name, summary, rc string
		code              int
	}{
		{"no changes", `org: No changes.\n`, "0", 0},
		{"changes", `org: 1 to change.\n`, "1", 1},
		{"failed before a summary", "", "2", 1},
	} {
		dir, stage := t.TempDir(), filepath.Join(t.TempDir(), "adopt")
		plant(t, stage, map[string]string{"repos/web.yaml": "name: web\n", "summary.txt": "repos/web: 1 to import.\n"})
		plant(t, dir, map[string]string{".sum": ""})
		before := stagedTree(t, stage)
		gsum := filepath.Join(dir, ".sum")
		out, code := runStepScript(t, s, dir, map[string]string{"OUT": stage, "GITHUB_STEP_SUMMARY": gsum,
			"ARGS_LOG": filepath.Join(dir, ".args"), "FAKE_SUMMARY": tc.summary, "FAKE_RC": tc.rc}, map[string]string{"go": fakeOrgPlanGo})
		if code != tc.code {
			t.Errorf("%s: exit %d, want %d\n%s", tc.name, code, tc.code, out)
		}
		sum, _ := os.ReadFile(gsum)
		if tc.code != 0 {
			if want := "::error::the organization plan is not no-changes (exit " + tc.rc + "); no pull request"; !strings.Contains(out, want) {
				t.Errorf("%s: output lacks %q:\n%s", tc.name, want, out)
			}
			if !strings.Contains(string(sum), "This adoption changes the organization stack") || !strings.Contains(string(sum), "task adopt-repo") {
				t.Errorf("%s: step summary lacks the fallback:\n%s", tc.name, sum)
			}
		} else if strings.Contains(string(sum), "task adopt-repo") {
			t.Errorf("%s: step summary offers the fallback:\n%s", tc.name, sum)
		}
		if after := stagedTree(t, stage); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("%s: $OUT changed: %v, was %v", tc.name, after, before)
		}
	}
}

// Plan the organization plans the org stack alone, gated no-changes, with
// the summary log of CI.
func TestEngine_AdoptOrgPlanCommand(t *testing.T) {
	s := stepByName(t, engineWorkflow(t, adoptFile).w, "export-plan", adoptOrgPlanStep)
	dir := t.TempDir()
	plant(t, dir, map[string]string{".sum": ""})
	args := filepath.Join(dir, ".args")
	if out, code := runStepScript(t, s, dir, map[string]string{"OUT": filepath.Join(dir, "out"), "GITHUB_STEP_SUMMARY": filepath.Join(dir, ".sum"),
		"ARGS_LOG": args, "FAKE_SUMMARY": `org: No changes.\n`}, map[string]string{"go": fakeOrgPlanGo}); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if log, _ := os.ReadFile(args); string(log) != "tool github-yaml plan --org --require no-changes --secrets env --log summary\n" {
		t.Errorf("go called as %q", log)
	}
}

// Adopt holds no write credential of either kind: the contract declares no
// GHYAML_WRITE_* secret, no step references one (not even as a presence
// boolean) and none carries WRITE_SECRET_OUTSIDE_APPLY.
func TestEngine_AdoptHoldsNoWriteSecret(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	wc, _ := f.w.On["workflow_call"].(map[string]any)
	sec, _ := wc["secrets"].(map[string]any)
	for n := range sec {
		if strings.HasPrefix(n, "GHYAML_WRITE_") {
			t.Errorf("adopt declares the secret %s", n)
		}
	}
	for jn, j := range f.w.Jobs {
		for _, s := range j.Steps {
			vals := []string{s.If, s.Run}
			for k, v := range s.Env {
				if k == "WRITE_SECRET_OUTSIDE_APPLY" {
					t.Errorf("job %s step %q carries WRITE_SECRET_OUTSIDE_APPLY", jn, s.Name)
				}
				vals = append(vals, v)
			}
			for _, v := range s.With {
				vals = append(vals, fmt.Sprint(v))
			}
			for _, v := range vals {
				if strings.Contains(v, "secrets.GHYAML_WRITE_") {
					t.Errorf("job %s step %q references a write secret: %q", jn, s.Name, v)
				}
			}
			if strings.Contains(s.Env["NEED"], "GHYAML_WRITE_") {
				t.Errorf("job %s step %q NEED names a write secret", jn, s.Name)
			}
		}
	}
	if strings.Contains(string(f.raw), "secrets.GHYAML_WRITE_") {
		t.Error("ghyaml-adopt.yml names a write secret")
	}
}

// Validate binds the kind input to github-yaml.yaml, before any token.
func TestEngine_AdoptValidatesKind(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	j := f.w.Jobs["export-plan"]
	s := stepByName(t, f.w, "export-plan", "Validate")
	if s.Env["KIND"] != "${{ inputs.kind }}" || s.Env["SCOPE"] != "${{ inputs.scope }}" || !strings.Contains(s.Run, `--ci-scope "$SCOPE" --ci-kind "$KIND"`) {
		t.Errorf("Validate env %v run %q, want --ci-scope \"$SCOPE\" --ci-kind \"$KIND\"", s.Env, s.Run)
	}
	if s.If != "" || len(stepSecrets(s)) > 0 {
		t.Errorf("Validate if %q secrets %v, want neither", s.If, stepSecrets(s))
	}
	if v, r := stepIndex(j, "Validate"), stepIndex(j, "Read App token"); v < 0 || v > r {
		t.Errorf("export-plan: Validate %d, Read App token %d; want Validate first", v, r)
	}
}

// open-pr holds the write GITHUB_TOKEN and no PAT (docs/ci.md#adopt).
func TestEngine_OpenPRHasNoPAT(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	j, ok := f.w.Jobs["open-pr"]
	if !ok {
		t.Fatal("no open-pr job")
	}
	if j.If != "needs.export-plan.outputs.names != ''" {
		t.Errorf("open-pr if = %q, want it to run only with a name left", j.If)
	}
	b, err := yaml.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secrets.") {
		t.Errorf("open-pr references a secret:\n%s", b)
	}
	co := j.Steps[0]
	if !strings.Contains(co.Uses, "actions/checkout@") || fmt.Sprint(co.With["persist-credentials"]) != "false" {
		t.Errorf("open-pr first step %q with %v, want checkout without persisted credentials", co.Uses, co.With)
	}
	allow := stepIndex(j, "Allowed files only")
	push := stepIndex(j, "Push the adopt branch")
	pr := stepIndex(j, "Open the pull request")
	dl := slices.IndexFunc(j.Steps, func(s wfStep) bool { return strings.Contains(s.Uses, "download-artifact") })
	if dl < 0 || allow < dl || push < allow || pr < push {
		t.Errorf("open-pr steps: download %d, allowlist %d, push %d, PR %d; want that order", dl, allow, push, pr)
	}
	if dl >= 0 && fmt.Sprint(j.Steps[dl].With["name"]) != "adopt-${{ github.run_id }}" {
		t.Errorf("download name = %v", j.Steps[dl].With["name"])
	}
	for _, i := range []int{push, pr} {
		if i >= 0 && j.Steps[i].Env["GITHUB_TOKEN"] != "${{ github.token }}" {
			t.Errorf("step %q GITHUB_TOKEN = %q, want github.token", j.Steps[i].Name, j.Steps[i].Env["GITHUB_TOKEN"])
		}
	}
}

// The allowlist: only repos/<requested>.yaml, unsupported.txt and
// summary.txt, each a regular file, and every requested file present.
func TestEngine_OpenPRFileAllowlist(t *testing.T) {
	s := stepByName(t, engineWorkflow(t, adoptFile).w, "open-pr", "Allowed files only")
	if s.Env["NAMES"] != "${{ needs.export-plan.outputs.names }}" || s.Env["SCOPE"] != "${{ inputs.scope }}" {
		t.Errorf("allowlist NAMES = %q SCOPE = %q", s.Env["NAMES"], s.Env["SCOPE"])
	}
	good := map[string]string{"repos/web.yaml": "name: web\n", "repos/api.yaml": "name: api\n", "unsupported.txt": "", "summary.txt": "repos/web: 1 to import.\n"}
	with := func(extra map[string]string, drop ...string) map[string]string {
		m := map[string]string{}
		for k, v := range good {
			if !slices.Contains(drop, k) {
				m[k] = v
			}
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	for _, tc := range []struct {
		name    string
		scope   string // "" is private
		names   string
		files   map[string]string
		symlink [2]string
		code    int
		msg     string
	}{
		{name: "requested files", names: "web api", files: good},
		{name: "no unsupported.txt", names: "web api", files: with(nil, "unsupported.txt")},
		{name: "another repo", names: "web api", files: with(map[string]string{"repos/other.yaml": "x"}), code: 1},
		{name: "a workflow", names: "web api", files: with(map[string]string{".github/x": "x"}), code: 1},
		{name: "a file at the root", names: "web api", files: with(map[string]string{"x": "x"}), code: 1},
		{name: "a dotdot name", names: "web ../x", files: good, code: 1},
		{name: "a name with a slash", names: "web a/b", files: good, code: 1},
		{name: "a name with a slash, its file present", names: "web sub/x", files: with(map[string]string{"repos/sub/x.yaml": "x"}, "repos/api.yaml"), code: 1},
		{name: "a requested file missing", names: "web api", files: with(nil, "repos/api.yaml"), code: 1},
		{name: "a symlink out of the artifact", names: "web api", files: with(nil, "repos/api.yaml"), symlink: [2]string{"repos/api.yaml", "../../x"}, code: 1},
		{name: "a name crafted to span entries", names: "web api", files: with(map[string]string{"summary.txt unsupported.txt": "x"}), code: 1},
		{name: "no names", names: "", files: good, code: 1},
		// Scope public: the baseline stays in the state repository, so an
		// unsupported.txt in the artifact is refused, by name.
		{name: "public: requested files", scope: "public", names: "web", files: map[string]string{"repos/web.yaml": "name: web\n", "summary.txt": "x\n"}},
		{name: "public: unsupported.txt", scope: "public", names: "web", files: map[string]string{"repos/web.yaml": "name: web\n", "summary.txt": "x\n", "unsupported.txt": ""},
			code: 1, msg: "::error::the artifact holds unsupported.txt, which a public-scope adoption never commits"},
		{name: "public: unsupported.txt a symlink", scope: "public", names: "web", files: map[string]string{"repos/web.yaml": "name: web\n", "summary.txt": "x\n"},
			symlink: [2]string{"unsupported.txt", "summary.txt"}, code: 1, msg: "::error::the artifact holds unsupported.txt"},
		{name: "public: no names", scope: "public", names: "", files: map[string]string{"summary.txt": "x\n"}, code: 1},
		{name: "public: blank names", scope: "public", names: "  ", files: map[string]string{"summary.txt": "x\n"}, code: 1, msg: "::error::no repository names to adopt"},
		{name: "public: another repo", scope: "public", names: "web", files: map[string]string{"repos/web.yaml": "x", "summary.txt": "x\n", "repos/other.yaml": "x"}, code: 1},
	} {
		dir := t.TempDir()
		for p, body := range tc.files {
			fp := filepath.Join(dir, p)
			if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(fp, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if tc.symlink[0] != "" {
			if err := os.Symlink(tc.symlink[1], filepath.Join(dir, tc.symlink[0])); err != nil {
				t.Fatal(err)
			}
		}
		scope := tc.scope
		if scope == "" {
			scope = "private"
		}
		out, code := runStepScript(t, s, "", map[string]string{"NAMES": tc.names, "DIR": dir, "SCOPE": scope}, nil)
		if code != tc.code {
			t.Errorf("%s: exit %d, want %d\n%s", tc.name, code, tc.code, out)
		}
		if code != 0 && !strings.Contains(out, "::error::") {
			t.Errorf("%s: refused without an ::error:: line:\n%s", tc.name, out)
		}
		if tc.msg != "" && !strings.Contains(out, tc.msg) {
			t.Errorf("%s: output lacks %q:\n%s", tc.name, tc.msg, out)
		}
	}
}

// fakeAdoptGo is a go for the export-plan steps: adopt-check prints
// FAKE_NAMES (or exits FAKE_CHECK_RC); export --repo n exits 1 with
// EMPTY_MSG for a name in FAKE_EMPTY, 1 with another error for one in
// FAKE_ONE, 2 (with the EMPTY_MSG text too) for one in FAKE_FAIL, else writes repos/n.yaml; plan-all
// writes .plans/summary.txt and exits FAKE_PLAN_RC. Every call is logged to
// ARGS_LOG.
const fakeAdoptGo = `echo "$*" >> "$ARGS_LOG"
case "$1 $2 $3" in
  "tool github-yaml adopt-check")
    if [ -n "$FAKE_CHECK_RC" ]; then echo "adopt-check: refused" >&2; exit "$FAKE_CHECK_RC"; fi
    for n in $FAKE_NAMES; do echo "$n"; done ;;
  "tool github-yaml export")
    n=$5
    case " $FAKE_EMPTY " in *" $n "*) echo "export: $n: $EMPTY_MSG" >&2; exit 1 ;; esac
    case " $FAKE_ONE " in *" $n "*) echo "export: $n: something else" >&2; exit 1 ;; esac
    case " $FAKE_FAIL " in *" $n "*) echo "export: $n: boom after $EMPTY_MSG" >&2; exit 2 ;; esac
    mkdir -p repos && echo "name: $n" > "repos/$n.yaml"
    echo "repos/$n: unreadable" >> unsupported.txt ;;
  "tool github-yaml plan-all")
    mkdir -p .plans
    echo "planned $*" > .plans/summary.txt
    exit "${FAKE_PLAN_RC:-0}" ;;
  *) exit 3 ;;
esac`

// The Export step: names come from adopt-check through env (REPOS), each is
// exported with export --repo; an empty repository (exit 1 with the
// export.EmptyRepository text) is skipped, any other failure fails the job.
func TestEngine_AdoptExportStep(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	s := stepByName(t, f.w, "export-plan", "Export")
	if s.ID != "export" || s.Env["REPOS"] != "${{ inputs.repos }}" || s.Env["GITHUB_TOKEN"] != adoptExportTokenExpr {
		t.Errorf("Export step id %q env %v", s.ID, s.Env)
	}
	for kind, want := range map[string]string{"user": "read", "org": "rtok"} {
		if got := envIn(t, s, adoptCtx(t, f.w, kind))["GITHUB_TOKEN"]; got != want {
			t.Errorf("kind %s: Export GITHUB_TOKEN = %q, want %q", kind, got, want)
		}
	}
	if slices.Contains(stepSecrets(s), "GHYAML_STATE_KEY") {
		t.Error("Export holds the state key")
	}
	j := f.w.Jobs["export-plan"]
	for k, want := range map[string]string{"names": "${{ steps.export.outputs.names }}", "skipped": "${{ steps.export.outputs.skipped }}"} {
		if j.Outputs[k] != want {
			t.Errorf("export-plan output %s = %q, want %q", k, j.Outputs[k], want)
		}
	}
	for _, tc := range []struct {
		name                     string
		env                      map[string]string
		code                     int
		names, skipped, exported string
	}{
		{name: "all exported", env: map[string]string{"FAKE_NAMES": "web api"}, names: "web api", exported: "web api"},
		{name: "one empty", env: map[string]string{"FAKE_NAMES": "web empty api", "FAKE_EMPTY": "empty"}, names: "web api", skipped: "empty", exported: "web api"},
		{name: "all empty", env: map[string]string{"FAKE_NAMES": "empty", "FAKE_EMPTY": "empty"}, skipped: "empty"},
		{name: "nothing missing", env: map[string]string{"FAKE_NAMES": ""}},
		{name: "exit 1 for another reason", env: map[string]string{"FAKE_NAMES": "web bad", "FAKE_ONE": "bad"}, code: 1},
		{name: "exit 2", env: map[string]string{"FAKE_NAMES": "web bad", "FAKE_FAIL": "bad"}, code: 1},
		{name: "adopt-check refuses", env: map[string]string{"FAKE_NAMES": "web", "FAKE_CHECK_RC": "1"}, code: 1},
	} {
		dir := t.TempDir()
		gout, gsum, args := filepath.Join(dir, ".out"), filepath.Join(dir, ".sum"), filepath.Join(dir, ".args")
		env := map[string]string{"REPOS": "whatever the owner typed", "GITHUB_OUTPUT": gout, "GITHUB_STEP_SUMMARY": gsum,
			"ARGS_LOG": args, "EMPTY_MSG": export.EmptyRepository, "GITHUB_TOKEN": "read"}
		for k, v := range tc.env {
			env[k] = v
		}
		for _, p := range []string{gout, gsum} {
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, code := runStepScript(t, s, dir, env, map[string]string{"go": fakeAdoptGo})
		if (code == 0) != (tc.code == 0) {
			t.Errorf("%s: exit %d, want %d\n%s", tc.name, code, tc.code, out)
			continue
		}
		log, _ := os.ReadFile(args)
		if !strings.Contains(string(log), "tool github-yaml adopt-check --repos whatever the owner typed") {
			t.Errorf("%s: adopt-check not called with REPOS:\n%s", tc.name, log)
		}
		if tc.code != 0 {
			if !strings.Contains(out, "::error::") {
				t.Errorf("%s: failed without an ::error:: line:\n%s", tc.name, out)
			}
			continue
		}
		outs := readOutputs(t, gout)
		if v, ok := outs["names"]; !ok || v != tc.names {
			t.Errorf("%s: names = %q (set %v), want %q", tc.name, v, ok, tc.names)
		}
		if outs["skipped"] != tc.skipped {
			t.Errorf("%s: skipped = %q, want %q", tc.name, outs["skipped"], tc.skipped)
		}
		for _, n := range strings.Fields(tc.exported) {
			if !strings.Contains(string(log), "tool github-yaml export --repo "+n+" --no-push\n") {
				t.Errorf("%s: %s not exported with export --repo %s --no-push:\n%s", tc.name, n, n, log)
			}
		}
		if tc.skipped != "" {
			if sum, _ := os.ReadFile(gsum); !strings.Contains(string(sum), tc.skipped) {
				t.Errorf("%s: job summary does not list the skipped repositories:\n%s", tc.name, sum)
			}
		}
	}
}

// The Plan step plans only the exported stacks, adopt-clean and
// classified; on success it stages exactly the files the artifact carries,
// on failure it writes the summary to the job summary and stages nothing.
func TestEngine_AdoptPlanStep(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	s := stepByName(t, f.w, "export-plan", "Plan")
	if s.If != "steps.export.outputs.names != ''" {
		t.Errorf("Plan if = %q, want it to run only with a name left", s.If)
	}
	for k, want := range map[string]string{
		"NAMES": "${{ steps.export.outputs.names }}", "OUT": "${{ runner.temp }}/adopt",
		"GITHUB_TOKEN": adoptPlanTokenExpr, "GITHUB_YAML_STATE_KEY": "${{ secrets.GHYAML_STATE_KEY }}",
	} {
		if s.Env[k] != want {
			t.Errorf("Plan env %s = %q, want %q", k, s.Env[k], want)
		}
	}
	for kind, want := range map[string]string{"user": "read", "org": "rtok"} {
		if got := envIn(t, s, adoptCtx(t, f.w, kind))["GITHUB_TOKEN"]; got != want {
			t.Errorf("kind %s: Plan GITHUB_TOKEN = %q, want %q", kind, got, want)
		}
	}
	if s.Env["SCOPE"] != "${{ inputs.scope }}" {
		t.Errorf("Plan env SCOPE = %q, want ${{ inputs.scope }}", s.Env["SCOPE"])
	}
	// Scope public keeps the baseline in the state repository: a config
	// directory's unsupported.txt is never staged there.
	for _, tc := range []struct{ rc, scope string }{{"0", "private"}, {"1", "private"}, {"0", "public"}} {
		rc := tc.rc
		dir := t.TempDir()
		for _, n := range []string{"web", "api", "old"} {
			if err := os.MkdirAll(filepath.Join(dir, "repos"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "repos", n+".yaml"), []byte("name: "+n+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "unsupported.txt"), []byte("repos/web: x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gsum, args, stage := filepath.Join(dir, ".sum"), filepath.Join(dir, ".args"), filepath.Join(t.TempDir(), "adopt")
		if err := os.WriteFile(gsum, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		out, code := runStepScript(t, s, dir, map[string]string{"NAMES": "web api", "OUT": stage, "GITHUB_STEP_SUMMARY": gsum,
			"ARGS_LOG": args, "FAKE_PLAN_RC": rc, "SCOPE": tc.scope}, map[string]string{"go": fakeAdoptGo})
		log, _ := os.ReadFile(args)
		if want := "tool github-yaml plan-all --only repos/web,repos/api --require adopt-clean --classify --secrets env --log summary\n"; string(log) != want {
			t.Errorf("rc %s: go called as %q, want %q", rc, log, want)
		}
		sum, _ := os.ReadFile(gsum)
		if !strings.Contains(string(sum), "planned tool github-yaml plan-all") {
			t.Errorf("rc %s: job summary lacks summary.txt:\n%s", rc, sum)
		}
		var staged []string
		_ = filepath.Walk(stage, func(p string, fi os.FileInfo, err error) error {
			if err == nil && !fi.IsDir() {
				r, _ := filepath.Rel(stage, p)
				staged = append(staged, r)
			}
			return nil
		})
		sort.Strings(staged)
		if rc != "0" {
			if code != 1 || !strings.Contains(out, "::error::") || !strings.Contains(string(sum), "task adopt-repo") {
				t.Errorf("not adopt-clean: exit %d, want 1 with ::error:: and the task adopt-repo fallback\n%s\n%s", code, out, sum)
			}
			if len(staged) > 0 {
				t.Errorf("not adopt-clean: staged %v, want nothing", staged)
			}
			continue
		}
		if code != 0 {
			t.Fatalf("Plan failed (%d):\n%s", code, out)
		}
		want := []string{"repos/api.yaml", "repos/web.yaml", "summary.txt", "unsupported.txt"}
		if tc.scope == "public" {
			want = []string{"repos/api.yaml", "repos/web.yaml", "summary.txt"}
		}
		if !slices.Equal(staged, want) {
			t.Errorf("scope %s: staged %v, want %v", tc.scope, staged, want)
		}
	}
}

// The state repository and the read PAT of a public-scope adoption: kind
// user only, the kind expression of plan-apply (TestEngine_OrgNeverTakesStateRepoSecret
// checks kind org for every step).
const (
	adoptStateRepoExpr     = "${{ inputs.kind != 'org' && secrets.GHYAML_STATE_REPO || '' }}"
	adoptBaselineTokenExpr = "${{ inputs.kind != 'org' && secrets.GHYAML_READ_TOKEN || '' }}"
	adoptBaselineStep      = "Push the baseline"
	adoptBaselineIf        = "steps.export.outputs.names != '' && inputs.scope == 'public' && inputs.kind != 'org'"
)

// adoptPublicCtx is adoptCtx for scope public, with GHYAML_STATE_REPO set.
func adoptPublicCtx(t *testing.T, w workflow, kind string) map[string]any {
	t.Helper()
	ctx := adoptCtx(t, w, kind)
	ctx["inputs"].(map[string]any)["scope"] = "public"
	ctx["secrets"].(map[string]any)["GHYAML_STATE_REPO"] = "other/state"
	return ctx
}

// In scope public, unsupported.txt lives in the state repository that
// GHYAML_STATE_REPO names: Export and Plan get it (kind user only), and
// Export commits the baseline there without pushing it (--no-push), so
// nothing reaches the state repository before the plan is adopt-clean.
func TestEngine_AdoptPublicExportUsesStateRepo(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	for _, n := range []string{"Export", "Plan"} {
		s := stepByName(t, f.w, "export-plan", n)
		if s.Env["GITHUB_YAML_STATE_REPO"] != adoptStateRepoExpr {
			t.Errorf("%s GITHUB_YAML_STATE_REPO = %q, want %q", n, s.Env["GITHUB_YAML_STATE_REPO"], adoptStateRepoExpr)
		}
		for kind, want := range map[string]string{"user": "other/state", "org": ""} {
			if got := envIn(t, s, adoptPublicCtx(t, f.w, kind))["GITHUB_YAML_STATE_REPO"]; got != want {
				t.Errorf("kind %s: %s GITHUB_YAML_STATE_REPO = %q, want %q", kind, n, got, want)
			}
		}
	}
	s := stepByName(t, f.w, "export-plan", "Export")
	dir := t.TempDir()
	plant(t, dir, map[string]string{".out": "", ".sum": ""})
	env := envIn(t, s, adoptPublicCtx(t, f.w, "user"))
	for k, v := range map[string]string{"GITHUB_OUTPUT": filepath.Join(dir, ".out"), "GITHUB_STEP_SUMMARY": filepath.Join(dir, ".sum"),
		"ARGS_LOG": filepath.Join(dir, ".args"), "EMPTY_MSG": export.EmptyRepository, "FAKE_NAMES": "web"} {
		env[k] = v
	}
	if out, code := runStepScript(t, s, dir, env, map[string]string{"go": fakeAdoptGo}); code != 0 {
		t.Fatalf("Export failed (%d):\n%s", code, out)
	}
	if log, _ := os.ReadFile(filepath.Join(dir, ".args")); !strings.Contains(string(log), "tool github-yaml export --repo web --no-push\n") {
		t.Errorf("Export did not run export --repo web --no-push:\n%s", log)
	}
}

// Push the baseline pushes the baseline Export committed to the state
// repository, with state push --baseline-only, only after the adopt plan
// passed (and the organization plan, which never runs with it), and before
// the upload; kind user in scope public only. A failed push fails the job,
// so nothing is uploaded and no pull request is opened.
func TestEngine_AdoptBaselinePushAfterGates(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	j := f.w.Jobs["export-plan"]
	p, o, b := stepIndex(j, "Plan"), stepIndex(j, adoptOrgPlanStep), stepIndex(j, adoptBaselineStep)
	u := slices.IndexFunc(j.Steps, func(s wfStep) bool { return strings.Contains(s.Uses, "upload-artifact") })
	if p < 0 || o <= p || b <= o || u <= b {
		t.Fatalf("export-plan: Plan %d, %s %d, %s %d, upload %d; want that order", p, adoptOrgPlanStep, o, adoptBaselineStep, b, u)
	}
	s := j.Steps[b]
	if s.If != adoptBaselineIf {
		t.Errorf("%s if = %q, want %q", s.Name, s.If, adoptBaselineIf)
	}
	for _, tc := range []struct {
		name, kind, scope, names string
		runs                     bool
	}{
		{"user public", "user", "public", "web", true},
		{"no kind public", "", "public", "web", true},
		{"user public, nothing left", "user", "public", "", false},
		{"user private", "user", "private", "web", false},
		{"user all", "user", "all", "web", false},
		{"org public", "org", "public", "web", false},
		{"org private", "org", "private", "web", false},
	} {
		in := map[string]any{"runner": testRunner, "scope": tc.scope, "repos": "web"}
		if tc.kind != "" {
			in["kind"] = tc.kind
		}
		ctx := callCtx(t, f.w, "workflow_dispatch", "refs/heads/main", testOwner, "public", withInputDefaults(t, f.w, in), nil)
		ctx["steps"].(map[string]any)["export"] = map[string]any{"outputs": map[string]any{"names": tc.names}}
		if got := runsIn(t, s.If, ctx); got != tc.runs {
			t.Errorf("%s: runs = %v, want %v", tc.name, got, tc.runs)
		}
	}
	want := map[string]string{
		"GITHUB_TOKEN":           adoptBaselineTokenExpr,
		"GITHUB_YAML_STATE_KEY":  "${{ secrets.GHYAML_STATE_KEY }}",
		"GITHUB_YAML_STATE_REPO": adoptStateRepoExpr,
	}
	if fmt.Sprint(s.Env) != fmt.Sprint(want) {
		t.Errorf("%s env = %v, want %v", s.Name, s.Env, want)
	}
	env := envIn(t, s, adoptPublicCtx(t, f.w, "user"))
	for k, v := range map[string]string{"GITHUB_TOKEN": "read", "GITHUB_YAML_STATE_KEY": "k:p", "GITHUB_YAML_STATE_REPO": "other/state"} {
		if env[k] != v {
			t.Errorf("user %s %s = %q, want %q", s.Name, k, env[k], v)
		}
	}
	const fakeGo = `echo "$*" >> "$ARGS_LOG"; exit "${FAKE_RC:-0}"`
	for _, rc := range []string{"0", "1", "2"} {
		dir := t.TempDir()
		env := map[string]string{"ARGS_LOG": filepath.Join(dir, ".args"), "FAKE_RC": rc}
		out, code := runStepScript(t, s, dir, env, map[string]string{"go": fakeGo})
		log, _ := os.ReadFile(filepath.Join(dir, ".args"))
		if want := "tool github-yaml state push --baseline-only --secrets env\n"; string(log) != want {
			t.Errorf("rc %s: go called as %q, want %q", rc, log, want)
		}
		if rc == "0" {
			if code != 0 {
				t.Errorf("rc 0: exit %d\n%s", code, out)
			}
			continue
		}
		if code != 1 || !strings.Contains(out, "::error::the unsupported baseline was not pushed to the state repository; nothing adopted. Re-run this job") {
			t.Errorf("rc %s: exit %d, want 1 with the ::error:: line\n%s", rc, code, out)
		}
	}
}

// Push the adopt branch and Open the pull request, run as written against a
// local bare remote: the branch adopt/<run id>-<run attempt> holds one
// commit by github-yaml with the adopted files; a refused gh pr create
// leaves a compare link in the job summary and succeeds. A re-run (the same
// run id, the next attempt) pushes its own branch.
func TestEngine_OpenPRPushesAndFallsBack(t *testing.T) {
	f := engineWorkflow(t, adoptFile)
	push := stepByName(t, f.w, "open-pr", "Push the adopt branch")
	pr := stepByName(t, f.w, "open-pr", "Open the pull request")
	for _, s := range []wfStep{push, pr} {
		if s.Env["RUN_ID"] != "${{ github.run_id }}" || s.Env["RUN_ATTEMPT"] != "${{ github.run_attempt }}" {
			t.Errorf("step %q RUN_ID %q RUN_ATTEMPT %q, want github.run_id and github.run_attempt", s.Name, s.Env["RUN_ID"], s.Env["RUN_ATTEMPT"])
		}
	}
	if push.Env["SCOPE"] != "${{ inputs.scope }}" {
		t.Errorf("step %q SCOPE = %q, want ${{ inputs.scope }}", push.Name, push.Env["SCOPE"])
	}
	// Scope public: an unsupported.txt in the artifact (as if planted past
	// the allowlist) is never committed to the adopt branch.
	for _, tc := range []struct {
		scope string
		ghRC  int
	}{{"private", 0}, {"private", 1}, {"public", 0}} {
		ghRC := tc.ghRC
		tmp := t.TempDir()
		genv := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
		git := func(dir string, args ...string) string {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
			cmd.Dir, cmd.Env = dir, genv
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		bare := filepath.Join(tmp, "remote.git")
		git(tmp, "init", "--quiet", "--bare", "--initial-branch=main", bare)
		work := filepath.Join(tmp, "work")
		git(tmp, "init", "--quiet", "--initial-branch=main", work)
		if err := os.MkdirAll(filepath.Join(work, "repos"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "repos", "old.yaml"), []byte("name: old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(work, "add", "--", "repos/old.yaml")
		git(work, "commit", "--quiet", "-m", "seed")
		git(work, "remote", "add", "origin", "file://"+bare)
		git(work, "push", "--quiet", "origin", "HEAD:refs/heads/main")
		git(work, "checkout", "--quiet", "--detach")
		art := filepath.Join(tmp, "artifact")
		for p, body := range map[string]string{"repos/web.yaml": "name: web\n", "unsupported.txt": "repos/web: x\n", "summary.txt": "repos/web: 1 to import. class=safe\n"} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(art, p)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(art, p), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		gsum, ghlog := filepath.Join(tmp, "sum"), filepath.Join(tmp, "gh.log")
		if err := os.WriteFile(gsum, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		env := map[string]string{"NAMES": "web", "SKIPPED": "empty", "DIR": art, "GITHUB_TOKEN": "tok", "REPO": "example-user/github-config",
			"RUN_ID": "123", "RUN_ATTEMPT": "1", "GITHUB_STEP_SUMMARY": gsum, "GH_LOG": ghlog, "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
			"SCOPE": tc.scope}
		if out, code := runStepScript(t, push, work, env, nil); code != 0 {
			t.Fatalf("push failed (%d):\n%s", code, out)
		}
		if got := git(bare, "log", "-1", "--format=%an <%ae>", "refs/heads/adopt/123-1"); got != "github-yaml <41898282+github-actions[bot]@users.noreply.github.com>" {
			t.Errorf("adopt commit author %q", got)
		}
		wantChanged := "repos/web.yaml\nunsupported.txt"
		if tc.scope == "public" {
			wantChanged = "repos/web.yaml"
		}
		if got := git(bare, "diff", "--name-only", "main", "adopt/123-1"); got != wantChanged {
			t.Errorf("scope %s: adopt commit changes %q, want %q", tc.scope, got, wantChanged)
		}
		fake := map[string]string{"gh": fmt.Sprintf(`echo "$*" >> "$GH_LOG"; for a; do case $prev in --body-file) cat "$a" >> "$GH_LOG" ;; esac; prev=$a; done; exit %d`, ghRC)}
		out, code := runStepScript(t, pr, work, env, fake)
		if code != 0 {
			t.Errorf("gh exit %d: PR step exit %d\n%s", ghRC, code, out)
		}
		log, _ := os.ReadFile(ghlog)
		for _, w := range []string{"pr create", "--base main", "--head adopt/123-1", "repos/web: 1 to import.", "empty", "authoritative",
			// docs/ci.md#adopt: the body tells the owner which diff to approve.
			"Approve it only if its diff touches nothing but repos/*.yaml (and, outside scope public, unsupported.txt)."} {
			if !strings.Contains(string(log), w) {
				t.Errorf("gh exit %d: gh call lacks %q:\n%s", ghRC, w, log)
			}
		}
		sum, _ := os.ReadFile(gsum)
		link := "https://github.com/example-user/github-config/compare/main...adopt/123-1?expand=1"
		if (ghRC != 0) != strings.Contains(string(sum), link) {
			t.Errorf("gh exit %d: job summary %q, compare link expected only when gh fails", ghRC, sum)
		}
		if ghRC != 0 {
			continue
		}
		// The run is run again: a fresh checkout of main, a new export.
		first := git(bare, "rev-parse", "refs/heads/adopt/123-1")
		git(work, "checkout", "--quiet", "--detach", "main")
		git(work, "branch", "--quiet", "-D", "adopt/123-1")
		if err := os.WriteFile(filepath.Join(art, "repos", "web.yaml"), []byte("name: web\ndescription: changed since\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env["RUN_ATTEMPT"] = "2"
		if out, code := runStepScript(t, push, work, env, nil); code != 0 {
			t.Fatalf("push of attempt 2 failed (%d):\n%s", code, out)
		}
		if got := git(bare, "rev-parse", "refs/heads/adopt/123-1"); got != first {
			t.Errorf("attempt 2 moved the branch of attempt 1: %s, was %s", got, first)
		}
		if got := git(bare, "show", "refs/heads/adopt/123-2:repos/web.yaml"); !strings.Contains(got, "changed since") {
			t.Errorf("adopt/123-2 holds %q, want the files of attempt 2", got)
		}
		if out, code := runStepScript(t, pr, work, env, fake); code != 0 {
			t.Errorf("PR step of attempt 2 exit %d\n%s", code, out)
		}
		if log, _ := os.ReadFile(ghlog); !strings.Contains(string(log), "--head adopt/123-2") {
			t.Errorf("attempt 2: gh call lacks --head adopt/123-2:\n%s", log)
		}
	}
}

// notPermitted is what gh pr create prints when the repository does not let
// GitHub Actions create pull requests (the text as reported for gh; not
// read from a live run here).
const notPermitted = "pull request create failed: GraphQL: GitHub Actions is not permitted to create or approve pull requests (createPullRequest)"

// openPRRun runs the Open the pull request step with a gh that logs its
// --title and --body-file and exits rc after printing stderr; it returns
// the title, the body, the step output, the job summary and the exit code.
func openPRRun(t *testing.T, names string, rc int, stderr string) (title, body, out, sum string, code int) {
	t.Helper()
	pr := stepByName(t, engineWorkflow(t, adoptFile).w, "open-pr", "Open the pull request")
	tmp := t.TempDir()
	plant(t, tmp, map[string]string{"art/summary.txt": "repos/web: 1 to import. class=safe\n", "sum": "", "title": "", "body": ""})
	env := map[string]string{"NAMES": names, "SKIPPED": "", "DIR": filepath.Join(tmp, "art"), "GITHUB_TOKEN": "tok",
		"REPO": "example-user/github-config", "RUN_ID": "123", "RUN_ATTEMPT": "1", "GITHUB_STEP_SUMMARY": filepath.Join(tmp, "sum"),
		"TITLE_OUT": filepath.Join(tmp, "title"), "BODY_OUT": filepath.Join(tmp, "body"), "GH_STDERR": stderr}
	fake := map[string]string{"gh": fmt.Sprintf(`for a; do case $prev in --title) printf '%%s' "$a" > "$TITLE_OUT" ;; --body-file) cat "$a" > "$BODY_OUT" ;; esac; prev=$a; done
if [ -n "$GH_STDERR" ]; then printf '%%s\n' "$GH_STDERR" >&2; fi
exit %d`, rc)}
	out, code = runStepScript(t, pr, tmp, env, fake)
	read := func(n string) string {
		b, err := os.ReadFile(filepath.Join(tmp, n))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	return read("title"), read("body"), out, read("sum"), code
}

// The pull request title stays well under GitHub's title limit whatever the
// batch (20 names of up to 100 characters each): the first names, then
// "and N more". The body lists every name.
func TestEngine_OpenPRTitleIsBounded(t *testing.T) {
	const limit = 120
	var short, long []string
	for i := range 20 {
		short = append(short, fmt.Sprintf("repo-%02d", i))
		long = append(long, fmt.Sprintf("%02d%s", i, strings.Repeat("x", 98)))
	}
	more := regexp.MustCompile(`^adopt: (.+) and ([0-9]+) more$`)
	for name, names := range map[string][]string{
		"one":           {"web"},
		"a few":         {"web", "api", ".github"},
		"twenty short":  short,
		"twenty long":   long,
		"one long":      long[:1],
		"two long":      long[:2],
		"just over":     append([]string{strings.Repeat("y", 100)}, short[:2]...),
		"long then few": append([]string{strings.Repeat("y", 60)}, short...),
	} {
		all := strings.Join(names, " ")
		title, body, out, _, code := openPRRun(t, all, 0, "")
		if code != 0 {
			t.Errorf("%s: PR step exit %d\n%s", name, code, out)
			continue
		}
		if len(title) > limit {
			t.Errorf("%s: title is %d characters, want at most %d: %.160q", name, len(title), limit, title)
		}
		if !strings.Contains(body, "Adopts: "+all+"\n") {
			t.Errorf("%s: body does not list every name:\n%s", name, body)
		}
		if full := "adopt: " + all; len(full) <= limit {
			if title != full {
				t.Errorf("%s: title = %q, want %q", name, title, full)
			}
			continue
		}
		m := more.FindStringSubmatch(title)
		if m == nil {
			t.Errorf("%s: title = %.160q, want adopt: <first names> and N more", name, title)
			continue
		}
		shown := strings.Fields(m[1])
		if len(shown) == 0 || !slices.Equal(shown, names[:len(shown)]) {
			t.Errorf("%s: title names %q, want the first of %q", name, shown, names)
		}
		if want := fmt.Sprint(len(names) - len(shown)); m[2] != want || want == "0" {
			t.Errorf("%s: title says %s more after %d of %d names", name, m[2], len(shown), len(names))
		}
		// As many names as fit: the next one would pass the limit.
		if next := fmt.Sprintf("adopt: %s and %d more", strings.Join(names[:len(shown)+1], " "), len(names)-len(shown)-1); len(next) <= limit {
			t.Errorf("%s: title %q leaves out a name that fits (%q)", name, title, next)
		}
	}
}

// A failed gh pr create never fails the job: the branch is pushed, and the
// warning and the job summary carry the compare link and gh's own error.
// Only the error that says so is blamed on the Actions setting.
func TestEngine_OpenPRFallbackSaysWhy(t *testing.T) {
	const link = "https://github.com/example-user/github-config/compare/main...adopt/123-1?expand=1"
	const setting = "Allow GitHub Actions to create and approve pull requests"
	for name, tc := range map[string]struct {
		stderr  string
		setting bool
	}{
		"not permitted": {notPermitted, true},
		"another error": {"pull request create failed: GraphQL: something else (createPullRequest)", false},
		"no error text": {"", false},
	} {
		_, _, out, sum, code := openPRRun(t, "web", 1, tc.stderr)
		if code != 0 {
			t.Errorf("%s: PR step exit %d\n%s", name, code, out)
		}
		var warn string
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "::warning::") {
				warn += l + "\n"
			}
		}
		for where, text := range map[string]string{"warning": warn, "job summary": sum} {
			if !strings.Contains(text, link) {
				t.Errorf("%s: %s lacks the compare link:\n%s", name, where, text)
			}
			if tc.stderr != "" && !strings.Contains(text, tc.stderr) {
				t.Errorf("%s: %s lacks gh's error:\n%s", name, where, text)
			}
			if got := strings.Contains(text, setting); got != tc.setting {
				t.Errorf("%s: %s names the Actions setting = %v, want %v:\n%s", name, where, got, tc.setting, text)
			}
		}
	}
	// gh succeeded: no warning, no link.
	if _, _, out, sum, code := openPRRun(t, "web", 0, "Creating pull request"); code != 0 || strings.Contains(out, "::warning::") || sum != "" {
		t.Errorf("gh exit 0: exit %d, output %q, job summary %q", code, out, sum)
	}
}

// Push state runs whatever happened before it (if: always()), and pushes
// whenever the job has a .state directory: Plan again (public path) or
// Apply opened the state clone, even if it failed. Without one nothing
// opened it, no state was read or written (a refused Unpack plans writes
// nothing), and the step passes without calling the engine, so the
// steps for a failed push (Keep the unpushed state, State not uploaded) do
// not report state that was never touched.
func TestEngine_PushStateOnlyWithAStateClone(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	j := f.w.Jobs["apply"]
	push := stepByName(t, f.w, "apply", "Push state")
	if push.ID != "push" || strings.TrimSpace(push.If) != pushStateIf {
		t.Errorf("Push state id %q if %q, want id push and if %s", push.ID, push.If, pushStateIf)
	}
	if a, p := stepIndex(j, "Apply"), stepIndex(j, "Push state"); a < 0 || p < a {
		t.Errorf("Apply at %d, Push state at %d; want Push state after Apply", a, p)
	}
	// The steps after it act on its outcome only.
	for _, s := range j.Steps[stepIndex(j, "Push state")+1:] {
		if !strings.Contains(s.If, "always() && steps.push.outcome == 'failure'") {
			t.Errorf("step %q if %q, want it to run only after a failed push", s.Name, s.If)
		}
	}
	const fakeGo = `echo "$*" >> "$ARGS_LOG"; exit "${FAKE_RC:-0}"`
	for _, tc := range []struct {
		name  string
		files map[string]string
		rc    string
		code  int
		calls string
	}{
		{name: "no .state: nothing opened the state clone", files: map[string]string{"repos/web.yaml": "x"}, rc: "1"},
		{name: "a clone", files: map[string]string{".state/.git/HEAD": "x", ".state/repos/web.tfstate": "x"}, calls: "tool github-yaml state push --secrets env\n"},
		{name: "a clone, push fails", files: map[string]string{".state/.git/HEAD": "x"}, rc: "75", code: 75, calls: "tool github-yaml state push --secrets env\n"},
		{name: ".state without a clone: the engine decides", files: map[string]string{".state/repos/web.tfstate": "x"}, rc: "1", code: 1, calls: "tool github-yaml state push --secrets env\n"},
	} {
		dir := t.TempDir()
		plant(t, dir, tc.files)
		log := filepath.Join(t.TempDir(), "args")
		out, code := runStepScript(t, push, dir, map[string]string{"ARGS_LOG": log, "FAKE_RC": tc.rc}, map[string]string{"go": fakeGo})
		if code != tc.code {
			t.Errorf("%s: exit %d, want %d\n%s", tc.name, code, tc.code, out)
		}
		calls, _ := os.ReadFile(log)
		if string(calls) != tc.calls {
			t.Errorf("%s: go called as %q, want %q", tc.name, calls, tc.calls)
		}
		if tc.calls == "" && (!strings.Contains(out, "nothing opened the state clone: no state to push") || strings.Contains(out, "::error::") || strings.Contains(out, "::warning::")) {
			t.Errorf("%s: want a plain line saying there is no state to push:\n%s", tc.name, out)
		}
	}
}

// Secret names of one kind only: an org caller passes none of the user ones
// and a user caller none of the org ones.
var (
	userOnlySecret = map[string]bool{"GHYAML_READ_TOKEN": true, "GHYAML_WRITE_TOKEN": true, "GHYAML_STATE_REPO": true}
	orgOnlySecret  = map[string]bool{
		"GHYAML_READ_APP_CLIENT_ID": true, "GHYAML_READ_APP_KEY": true,
		"GHYAML_WRITE_APP_CLIENT_ID": true, "GHYAML_WRITE_APP_KEY": true,
		"GHYAML_READ_APP_ID": true, "GHYAML_WRITE_APP_ID": true,
		"GHYAML_BILLING_EMAIL": true,
	}
)

// The CLI's token (its GitHub reads, and git on the state branch): the
// minted App token for kind org, or an empty string when there is none
// (never the PAT); the PAT for kind user.
const (
	readTokenExpr  = "${{ inputs.kind == 'org' && steps.read_app.outputs.token || inputs.kind != 'org' && secrets.GHYAML_READ_TOKEN || '' }}"
	writeTokenExpr = "${{ inputs.kind == 'org' && steps.write_app.outputs.token || inputs.kind != 'org' && secrets.GHYAML_WRITE_TOKEN || '' }}"
	pushTokenExpr  = "${{ inputs.kind == 'org' && steps.write_app_push.outputs.token || inputs.kind != 'org' && secrets.GHYAML_WRITE_TOKEN || '' }}"
)

// pushStateIf runs Push state always for kind user, and for kind org only
// once the apply job's org owner check passed: a run that failed it applied
// nothing and pushes nothing.
const pushStateIf = "always() && (inputs.kind != 'org' || steps.org_owner.outcome == 'success')"

// orgCtx is a push to main by the owner of a private org config repo with a
// safe plan.
func orgCtx(t *testing.T, w workflow, kind string) map[string]any {
	t.Helper()
	plan := map[string]any{"changes": "true", "class": "safe", "plan_digest": digestA}
	return callCtx(t, w, "push", "refs/heads/main", testOwner, "private", callInputsKind(kind, "private", ""), plan)
}

// jqFake is a fake jq that runs the real one, for runStepScript's PATH.
func jqFake(t *testing.T) string {
	t.Helper()
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not on PATH (GitHub-hosted runners have it)")
	}
	return `exec "` + jq + `" "$@"`
}

// orgSpec is what each engine workflow with a kind input promises its org
// path. The org tests below read their literals from it, one row per file.
type orgSpec struct {
	tokenIDs     map[string]string // token step name -> id
	writeMintJob string            // the only job that may mint a WRITE token ("" = none)
	mints        int               // create-github-app-token steps in the file
	// nextUse is, per job and in step order, each token step and the step
	// right after it that uses the token. A token step also comes after
	// the previous pair's use.
	nextUse     map[string][][2]string
	credAllowed map[string]map[string][]string // secret prefix -> job -> step names
	// writeOutsideJob is the job whose Secrets present carries
	// WRITE_SECRET_OUTSIDE_APPLY ("" = none), writeOutside its exact
	// expression, and writeSecrets the write secrets that expression must
	// test, each one refused when set outside the environment apply.
	writeOutsideJob string
	writeOutside    string
	writeSecrets    []string
	secretsJobs     int // jobs with Secrets present
}

var orgSpecs = map[string]orgSpec{
	planApplyFile: {
		tokenIDs:     map[string]string{"Read App token": "read_app", "Write App token": "write_app", "Write App token for Push state": "write_app_push"},
		writeMintJob: "apply",
		mints:        5,
		nextUse: map[string][][2]string{
			"preflight": {{"Read App token", "Started by an organization owner"}},
			"plan":      {{"Read App token", "Plan"}},
			"apply": {
				{"Read App token", "Plan again"},
				{"Write App token", "Apply"},
				{"Write App token for Push state", "Push state"},
			},
		},
		credAllowed: map[string]map[string][]string{
			"GHYAML_READ_APP_": {
				"preflight": {"Secrets present", "Read App token"},
				"plan":      {"Secrets present", "Read App token", "Plan"},
				"apply":     {"Secrets present", "Read App token", "Plan again"},
			},
			"GHYAML_WRITE_APP_": {"apply": {"Secrets present", "Write App token", "Apply", "Write App token for Push state", "Push state"}},
			"GHYAML_BILLING_EMAIL": {
				"plan":  {"Secrets present", "Plan"},
				"apply": {"Secrets present", "Plan again", "Apply"},
			},
		},
		writeOutsideJob: "plan",
		writeOutside:    writeOutsideApply,
		writeSecrets:    []string{"GHYAML_WRITE_APP_CLIENT_ID", "GHYAML_WRITE_APP_ID", "GHYAML_WRITE_APP_KEY"},
		secretsJobs:     3,
	},
	rotateFile: {
		tokenIDs:     map[string]string{"Read App token": "read_app", "Write App token": "write_app", "Write App token for purge": "write_app_purge"},
		writeMintJob: "rekey",
		mints:        4,
		nextUse: map[string][][2]string{
			"preflight": {{"Read App token", orgOwnerStep}},
			"rekey": {
				{"Read App token", orgOwnerStep},
				{"Write App token", "Rekey"},
				{"Write App token for purge", purgeStep},
			},
		},
		credAllowed: map[string]map[string][]string{
			"GHYAML_READ_APP_": {
				"preflight": {"Secrets present", "Read App token"},
				"rekey":     {"Secrets present", "Read App token"},
			},
			"GHYAML_WRITE_APP_": {"rekey": {"Secrets present", "Write App token", "Write App token for purge"}},
		},
		// Preflight has no environment: a write App secret it sees is a
		// repository or organization secret.
		writeOutsideJob: "preflight",
		writeOutside:    "${{ secrets.GHYAML_WRITE_APP_CLIENT_ID != '' || secrets.GHYAML_WRITE_APP_KEY != '' }}",
		writeSecrets:    []string{"GHYAML_WRITE_APP_CLIENT_ID", "GHYAML_WRITE_APP_KEY"},
		secretsJobs:     2,
	},
	// Adopt holds no write credential (TestEngine_AdoptHoldsNoWriteSecret):
	// no write mint and no WRITE_SECRET_OUTSIDE_APPLY.
	adoptFile: {
		tokenIDs: map[string]string{
			"Read App token": "read_app", "Read App token for Export": "read_app_export",
			"Read App token for Plan": "read_app_plan", "Read App token for the organization plan": "read_app_org",
		},
		writeMintJob: "",
		mints:        5,
		nextUse: map[string][][2]string{
			"preflight": {{"Read App token", orgOwnerStep}},
			"export-plan": {
				{"Read App token", orgOwnerStep},
				{"Read App token for Export", "Export"},
				{"Read App token for Plan", "Plan"},
				{"Read App token for the organization plan", "Plan the organization"},
			},
		},
		credAllowed: map[string]map[string][]string{
			"GHYAML_READ_APP_": {
				"preflight": {"Secrets present", "Read App token"},
				"export-plan": {"Secrets present", "Read App token", "Read App token for Export", "Read App token for Plan", "Plan",
					"Read App token for the organization plan", "Plan the organization"},
			},
			"GHYAML_BILLING_EMAIL": {"export-plan": {"Secrets present", "Plan", "Plan the organization"}},
		},
		writeOutsideJob: "",
		secretsJobs:     2,
	},
}

// orgFiles is the engine workflows with an orgSpecs row; it fails when a
// row names no engine workflow, so no row is skipped unseen.
func orgFiles(t *testing.T) []engineFile {
	t.Helper()
	var out []engineFile
	for _, f := range engineWorkflows(t) {
		if _, ok := orgSpecs[f.name]; ok {
			out = append(out, f)
		}
	}
	if len(out) != len(orgSpecs) || len(out) == 0 {
		t.Fatalf("%d engine workflows match the %d orgSpecs rows", len(out), len(orgSpecs))
	}
	return out
}

// The kind input is user or org, nothing else, before anything else runs.
func TestEngine_KindInputChecked(t *testing.T) {
	for _, f := range orgFiles(t) {
		s := stepByName(t, f.w, "preflight", "Kind input")
		if s.If != "" || s.Env["KIND"] != "${{ inputs.kind }}" {
			t.Errorf("%s: Kind input if %q KIND %q, want no if and ${{ inputs.kind }}", f.name, s.If, s.Env["KIND"])
		}
		if stepIndex(f.w.Jobs["preflight"], "Kind input") > stepIndex(f.w.Jobs["preflight"], "Secrets present") {
			t.Errorf("%s: Kind input runs after Secrets present", f.name)
		}
		for kind, want := range map[string]int{"user": 0, "org": 0, "": 1, "Org": 1, "enterprise": 1} {
			out, code := runStepScript(t, s, "", map[string]string{"KIND": kind}, nil)
			if code != want {
				t.Errorf("%s: kind %q: exit %d, want %d\n%s", f.name, kind, code, want, out)
			}
			if want == 1 && !strings.Contains(out, "::error::") {
				t.Errorf("%s: kind %q: no ::error:: line:\n%s", f.name, kind, out)
			}
		}
	}
}

// Each org secret reaches only the steps that need it (spec credentials
// table; orgSpec.credAllowed): in plan-apply the read App never reaches
// Apply or Push state, the write App only its two token steps and Apply.
func TestEngine_OrgCredentialsOnlyWhereNeeded(t *testing.T) {
	for _, f := range orgFiles(t) {
		allowed := orgSpecs[f.name].credAllowed
		group := func(n string) string {
			for g := range allowed {
				if strings.HasPrefix(n, g) {
					return g
				}
			}
			return ""
		}
		seen := map[string]bool{}
		for jn, j := range f.w.Jobs {
			for _, s := range j.Steps {
				for _, n := range stepSecrets(s) {
					g := group(n)
					if g == "" {
						continue
					}
					if !slices.Contains(allowed[g][jn], s.Name) {
						t.Errorf("%s: job %s step %q gets %s", f.name, jn, s.Name, n)
					}
					seen[g+"|"+jn+"|"+s.Name] = true
				}
			}
		}
		for g, jobs := range allowed {
			for jn, steps := range jobs {
				for _, sn := range steps {
					if !seen[g+"|"+jn+"|"+sn] {
						t.Errorf("%s: job %s step %q does not get %s*", f.name, jn, sn, g)
					}
				}
			}
		}
	}
}

// No credential that can write reaches a run a pull request (or the drift
// schedule) can start: the jobs that hold one are environment jobs that do
// not run on those events, for either kind.
func TestEngine_WriteCredentialsNeverInPullRequestRuns(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	write := func(n string) bool {
		return n == "GHYAML_WRITE_TOKEN" || strings.HasPrefix(n, "GHYAML_WRITE_APP_")
	}
	plan := map[string]any{"changes": "true", "class": "safe", "plan_digest": digestA}
	holders := 0
	held := map[string]bool{}
	for jn, j := range f.w.Jobs {
		holds := false
		for _, s := range j.Steps {
			holds = holds || slices.ContainsFunc(stepSecrets(s), write)
			for _, n := range stepSecrets(s) {
				held[n] = held[n] || write(n)
			}
		}
		if !holds {
			continue
		}
		holders++
		if strings.TrimSpace(j.Environment) == "" {
			t.Errorf("job %s holds a write credential outside an environment", jn)
		}
		for _, ev := range []string{"pull_request", "schedule"} {
			for _, kind := range []string{"user", "org"} {
				ctx := callCtx(t, f.w, ev, "refs/heads/main", testOwner, "private", callInputsKind(kind, "private", ""), plan)
				if runsIn(t, j.If, ctx) {
					t.Errorf("job %s (write credential) runs on %s for kind %s", jn, ev, kind)
				}
			}
		}
	}
	if holders == 0 {
		t.Error("no job holds a write credential")
	}
	// Each write credential of either kind is held, so the checks above
	// cover it: the write App's client ID and key, and the write PAT.
	for _, n := range []string{"GHYAML_WRITE_APP_CLIENT_ID", "GHYAML_WRITE_APP_KEY", "GHYAML_WRITE_TOKEN"} {
		if !held[n] {
			t.Errorf("no job holds %s", n)
		}
	}
}

// The engine variables of the tofu-running steps, per kind.
func TestEngine_OrgStepEnv(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	org := orgCtx(t, f.w, "org")
	// GITHUB_TOKEN is also the token git clones the state branch with; the
	// state stays on this repository (no GHYAML_STATE_REPO for kind org).
	read := map[string]string{
		"GITHUB_TOKEN": "rtok", "GITHUB_APP_ID": "read-client-id", "GITHUB_APP_INSTALLATION_ID": "41",
		"GITHUB_APP_PEM_FILE": "read-app-key", "TF_VAR_billing_email": "billing", "GITHUB_YAML_STATE_KEY": "k:p",
		"GITHUB_YAML_STATE_REPO": "",
	}
	for job, step := range map[string]string{"plan": "Plan", "apply": "Plan again"} {
		env := envIn(t, stepByName(t, f.w, job, step), org)
		for k, want := range read {
			if env[k] != want {
				t.Errorf("org %s %s=%q, want %q", step, k, env[k], want)
			}
		}
	}
	env := envIn(t, stepByName(t, f.w, "apply", "Apply"), org)
	for k, want := range map[string]string{
		"GITHUB_TOKEN": "wtok", "GITHUB_APP_ID": "write-client-id", "GITHUB_APP_INSTALLATION_ID": "42",
		"GITHUB_APP_PEM_FILE": "write-app-key", "TF_VAR_billing_email": "billing", "GITHUB_YAML_STATE_KEY": "k:p",
		"GITHUB_YAML_STATE_REPO": "",
	} {
		if env[k] != want {
			t.Errorf("org Apply %s=%q, want %q", k, env[k], want)
		}
	}
	// Push state pushes the state branch with a write App token of its own,
	// minted after Apply (Apply's may be past its hour); the App variables
	// are what --secrets env demands of kind org.
	for k, want := range map[string]string{
		"GITHUB_TOKEN": "wptok", "GITHUB_YAML_STATE_KEY": "k:p", "GITHUB_YAML_STATE_REPO": "",
		"GITHUB_APP_ID": "write-client-id", "GITHUB_APP_INSTALLATION_ID": "42", "GITHUB_APP_PEM_FILE": "write-app-key",
	} {
		if got := envIn(t, stepByName(t, f.w, "apply", "Push state"), org)[k]; got != want {
			t.Errorf("org Push state %s=%q, want %q", k, got, want)
		}
	}
	// State mode git only: no state store credential reaches any step.
	for jn, j := range f.w.Jobs {
		for _, st := range j.Steps {
			for k, v := range st.Env {
				if strings.HasPrefix(k, "AWS_") || strings.Contains(v, "GHYAML_S3_") {
					t.Errorf("job %s step %q env %s=%q: a state store credential", jn, st.Name, k, v)
				}
			}
		}
	}
	user := orgCtx(t, f.w, "user")
	for _, tc := range []struct{ job, step, want string }{
		{"plan", "Plan", "read"}, {"apply", "Plan again", "read"}, {"plan", "Watch workflows", "read"}, {"apply", "Apply", "write"},
		{"apply", "Push state", "write"},
	} {
		if got := envIn(t, stepByName(t, f.w, tc.job, tc.step), user)["GITHUB_TOKEN"]; got != tc.want {
			t.Errorf("user %s GITHUB_TOKEN=%q, want %q", tc.step, got, tc.want)
		}
	}
	if got := envIn(t, stepByName(t, f.w, "plan", "Watch workflows"), org)["GITHUB_TOKEN"]; got != "rtok" {
		t.Errorf("org Watch workflows GITHUB_TOKEN=%q, want rtok", got)
	}
	for _, tc := range []struct{ job, step, want string }{
		{"plan", "Plan", readTokenExpr}, {"apply", "Plan again", readTokenExpr}, {"apply", "Apply", writeTokenExpr},
		{"apply", "Push state", pushTokenExpr},
	} {
		if got := stepByName(t, f.w, tc.job, tc.step).Env["GITHUB_TOKEN"]; got != tc.want {
			t.Errorf("%s GITHUB_TOKEN = %q, want %q", tc.step, got, tc.want)
		}
	}
}

// An installation token lasts one hour, so each is minted right before the
// step that uses it, with the pinned action, for the whole organization.
func TestEngine_TokensMintedNextToUse(t *testing.T) {
	for _, f := range orgFiles(t) {
		spec := orgSpecs[f.name]
		pairs := 0
		for jn, uses := range spec.nextUse {
			j, ok := f.w.Jobs[jn]
			if !ok {
				t.Errorf("%s: no job %s", f.name, jn)
				continue
			}
			prev, prevName := -1, ""
			for _, u := range uses {
				pairs++
				tok, use := stepIndex(j, u[0]), stepIndex(j, u[1])
				if tok < 0 || tok+1 != use {
					t.Errorf("%s %s: %s at %d, %s at %d; want it right before %s", f.name, jn, u[0], tok, u[1], use, u[1])
				}
				if tok < prev {
					t.Errorf("%s %s: %s %d, %s %d; want %s after %s", f.name, jn, prevName, prev, u[0], tok, u[0], prevName)
				}
				prev, prevName = use, u[1]
			}
		}
		// One pair per token step.
		if pairs != spec.mints {
			t.Errorf("%s: %d next-use pairs for %d token steps", f.name, pairs, spec.mints)
		}
		n := 0
		for jn, j := range f.w.Jobs {
			for _, s := range j.Steps {
				// The Dependabot Apps, for either kind, have their own test
				// (TestEngine_DependabotApps).
				if !strings.HasPrefix(s.Uses, "actions/create-github-app-token@") || strings.HasPrefix(s.Name, "Dependabot ") {
					continue
				}
				n++
				// YAML drops the # vX.Y.Z comment; StepPinsAreScaffoldActions
				// checks the raw line.
				if pin, _, _ := strings.Cut(Actions["create-github-app-token"], " #"); pin == "" || s.Uses != pin {
					t.Errorf("%s: job %s step %q uses %q, want the scaffold pin", f.name, jn, s.Name, s.Uses)
				}
				if spec.tokenIDs[s.Name] == "" || s.ID != spec.tokenIDs[s.Name] {
					t.Errorf("%s: job %s step %q id %q", f.name, jn, s.Name, s.ID)
				}
				// The App is in the step's name: Read App token…, Write App
				// token….
				p := ""
				switch {
				case strings.HasPrefix(s.Name, "Read App token"):
					p = "READ"
				case strings.HasPrefix(s.Name, "Write App token"):
					p = "WRITE"
				default:
					t.Errorf("%s: job %s step %q names neither App", f.name, jn, s.Name)
				}
				if p == "WRITE" && jn != spec.writeMintJob {
					t.Errorf("%s: job %s mints the write App token", f.name, jn)
				}
				if s.With["owner"] != "${{ github.repository_owner }}" {
					t.Errorf("%s: job %s step %q owner = %v", f.name, jn, s.Name, s.With["owner"])
				}
				if _, ok := s.With["repositories"]; ok {
					t.Errorf("%s: job %s step %q limits repositories", f.name, jn, s.Name)
				}
				// client-id, not the deprecated app-id (the action's v3 warns on
				// app-id: "Use 'client-id' instead.").
				if s.With["client-id"] != "${{ secrets.GHYAML_"+p+"_APP_CLIENT_ID }}" || s.With["private-key"] != "${{ secrets.GHYAML_"+p+"_APP_KEY }}" {
					t.Errorf("%s: job %s step %q with = %v", f.name, jn, s.Name, s.With)
				}
				if _, ok := s.With["app-id"]; ok {
					t.Errorf("%s: job %s step %q passes the deprecated app-id input", f.name, jn, s.Name)
				}
				if !strings.Contains(s.If, "inputs.kind == 'org'") {
					t.Errorf("%s: job %s step %q if %q, want it only for kind org", f.name, jn, s.Name, s.If)
				}
				// No user run ever mints a token.
				if runsIn(t, s.If, orgCtx(t, f.w, "user")) {
					t.Errorf("%s: job %s step %q runs for kind user", f.name, jn, s.Name)
				}
			}
		}
		if n != spec.mints {
			t.Errorf("%s: %d create-github-app-token steps, want %d", f.name, n, spec.mints)
		}
	}
	// The push token is minted, even after a failed Apply, only once the
	// apply job's org owner check passed.
	push := stepByName(t, engineWorkflow(t, planApplyFile).w, "apply", "Write App token for Push state")
	if strings.TrimSpace(push.If) != "always() && inputs.kind == 'org' && steps.org_owner.outcome == 'success'" {
		t.Errorf("Write App token for Push state if %q", push.If)
	}
}

// Every user with write on an org config repo is an organization owner,
// and the repository is private (or internal). The visibility is read from
// the API with the read App token, not from github.event, which a schedule
// run lacks (finding 3); anything but private or internal fails, an API
// error too. The log never names a login.
func TestEngine_OrgOwnersOnlyPreflight(t *testing.T) {
	jq := jqFake(t)
	f := engineWorkflow(t, planApplyFile)
	s := stepByName(t, f.w, "preflight", "Only organization owners can write")
	for k, want := range map[string]string{
		"GITHUB_TOKEN": "${{ steps.read_app.outputs.token }}",
		"REPO":         "${{ github.repository }}",
		"OWNER":        "${{ github.repository_owner }}",
	} {
		if s.Env[k] != want {
			t.Errorf("env %s = %q, want %q", k, s.Env[k], want)
		}
	}
	for k, v := range s.Env {
		if strings.Contains(v, "github.event") {
			t.Errorf("env %s = %q reads github.event; the visibility comes from the API", k, v)
		}
	}
	pre := f.w.Jobs["preflight"]
	if stepIndex(pre, "Read App token") > stepIndex(pre, s.Name) {
		t.Error("the org owner check runs before the read App token exists")
	}
	for kind, want := range map[string]bool{"org": true, "user": false} {
		if got := runsIn(t, s.If, orgCtx(t, f.w, kind)); got != want {
			t.Errorf("kind %s: org owner check runs = %v, want %v", kind, got, want)
		}
		if got := runsIn(t, stepByName(t, f.w, "preflight", "No collaborators besides the owner").If, orgCtx(t, f.w, kind)); got == want {
			t.Errorf("kind %s: user collaborator check runs = %v", kind, got)
		}
	}
	const gh = `for a in "$@"; do
  case $a in
    orgs/*) [ -z "$FAIL_ORGS" ] || exit 1; printf '%s\n' "$ADMINS"; exit 0 ;;
    repos/*/collaborators*) [ -z "$FAIL_REPOS" ] || exit 1; printf '%s\n' "$COLLABS"; exit 0 ;;
    "repos/$REPO") [ -z "$FAIL_VIS" ] || exit 1; printf '%s\n' "$VIS"; exit 0 ;;
  esac
done
exit 2`
	const owner = `{"login":"owner-a","permissions":{"push":true}}`
	const reader = `{"login":"reader","permissions":{"push":false}}`
	const member = `{"login":"team-dev","permissions":{"push":true}}`
	for _, tc := range []struct {
		name, admins, collabs, vis, failOrgs, failRepos, failVis string
		ok                                                       bool
	}{
		// Finding 4: an entry without permissions counts as a writer, and
		// an empty list (owners always appear) is an error, not a pass.
		{name: "non-owner without permissions", admins: `[{"login":"owner-a"}]`, collabs: "[" + owner + `,{"login":"team-dev"}]`, vis: "private"},
		{name: "non-owner with null push", admins: `[{"login":"owner-a"}]`, collabs: "[" + owner + `,{"login":"team-dev","permissions":{}}]`, vis: "private"},
		{name: "owner without permissions", admins: `[{"login":"owner-a"}]`, collabs: `[{"login":"owner-a"}]`, vis: "private", ok: true},
		{name: "no collaborators", admins: `[{"login":"owner-a"}]`, collabs: "[]", vis: "private"},
		{name: "no collaborators, no pages", admins: `[{"login":"owner-a"}]`, collabs: "", vis: "private"},
		{name: "visibility empty", admins: `[{"login":"owner-a"}]`, collabs: "[" + owner + "]", vis: ""},
		{name: "visibility unknown", admins: `[{"login":"owner-a"}]`, collabs: "[" + owner + "]", vis: "secret"},
		{name: "visibility call fails", admins: `[{"login":"owner-a"}]`, collabs: "[" + owner + "]", vis: "private", failVis: "1"},
		{name: "owners only", admins: `[{"login":"Owner-A"}]`, collabs: "[" + owner + "," + reader + "]", vis: "private", ok: true},
		{name: "owner on the admins' second page", admins: `[{"login":"someone"}]` + "\n" + `[{"login":"owner-a"}]`, collabs: "[" + owner + "]", vis: "internal", ok: true},
		{name: "team member with write", admins: `[{"login":"owner-a"}]`, collabs: "[" + owner + "," + member + "]", vis: "private"},
		{name: "non-owner on the second page", admins: `[{"login":"owner-a"}]`, collabs: "[" + owner + "]\n[" + member + "]", vis: "private"},
		{name: "public repository", admins: `[{"login":"owner-a"}]`, collabs: "[" + owner + "]", vis: "public"},
		{name: "collaborators call fails", admins: `[{"login":"owner-a"}]`, collabs: "[" + owner + "]", vis: "private", failRepos: "1"},
		{name: "members call fails", admins: `[{"login":"owner-a"}]`, collabs: "[" + owner + "]", vis: "private", failOrgs: "1"},
	} {
		env := map[string]string{"GITHUB_TOKEN": "x", "REPO": "acme-org/github-config", "OWNER": "acme-org", "VIS": tc.vis,
			"ADMINS": tc.admins, "COLLABS": tc.collabs, "FAIL_ORGS": tc.failOrgs, "FAIL_REPOS": tc.failRepos, "FAIL_VIS": tc.failVis}
		out, code := runStepScript(t, s, "", env, map[string]string{"gh": gh, "jq": jq})
		if (code == 0) != tc.ok {
			t.Errorf("%s: exit %d, want ok=%v\n%s", tc.name, code, tc.ok, out)
		}
		for _, login := range []string{"team-dev", "owner-a", "reader"} {
			if strings.Contains(out, login) {
				t.Errorf("%s: output names %s:\n%s", tc.name, login, out)
			}
		}
	}
	out, _ := runStepScript(t, s, "", map[string]string{"GITHUB_TOKEN": "x", "REPO": "acme-org/github-config", "OWNER": "acme-org", "VIS": "private",
		"ADMINS": `[{"login":"owner-a"}]`, "COLLABS": "[" + owner + "," + member + "]"}, map[string]string{"gh": gh, "jq": jq})
	if !strings.Contains(out, "::error::this repository has 1 user(s) with write access who are not organization owners") {
		t.Errorf("team member: output lacks the ::error:: line:\n%s", out)
	}
	out, _ = runStepScript(t, s, "", map[string]string{"GITHUB_TOKEN": "x", "REPO": "acme-org/github-config", "OWNER": "acme-org", "VIS": "private",
		"ADMINS": `[{"login":"owner-a"}]`, "COLLABS": "[]"}, map[string]string{"gh": gh, "jq": jq})
	if !strings.Contains(out, "::error::the collaborator list of this repository is empty") {
		t.Errorf("no collaborators: output lacks the ::error:: line:\n%s", out)
	}
	out, _ = runStepScript(t, s, "", map[string]string{"GITHUB_TOKEN": "x", "REPO": "acme-org/github-config", "OWNER": "acme-org", "VIS": "public",
		"ADMINS": `[{"login":"owner-a"}]`, "COLLABS": "[" + owner + "]"}, map[string]string{"gh": gh, "jq": jq})
	if !strings.Contains(out, "::error::an organization config repository must be private") {
		t.Errorf("public: output lacks the ::error:: line:\n%s", out)
	}
}

// orgOwnerStep is the org owner check of a run that can apply, or that
// plans a pull request with the read App.
const orgOwnerStep = "Started by an organization owner"

// orgOwnerError is its ::error:: line.
const orgOwnerError = "::error::a push, dispatch or pull request run must be started, and re-run, by an organization owner"

// Every org run that can apply (a
// push or a dispatch) needs both actors to be active organization owners.
// The read App has Contents write and can push to main; a push by an App or
// a bot must never apply. A pull request is checked too: its plan runs code
// the branch chose (go.mod can replace the engine) while it holds the read
// App key, and a writer that is not a user (an installed App with Contents
// write, a deploy key) is not in the collaborator list "Only organization
// owners can write" checks. Dependabot's pull requests are exempt: they are
// validate only and get no secret (TestEngine_DependabotValidateOnly). The
// drift schedule runs main's code and is not checked.
func TestEngine_OrgApplyingRunsStartedByOrgOwner(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	s := stepByName(t, f.w, "preflight", orgOwnerStep)
	user := stepByName(t, f.w, "preflight", "Dispatched by the owner")
	for k, want := range map[string]string{
		"GITHUB_TOKEN":     "${{ steps.read_app.outputs.token }}",
		"ACTOR":            "${{ github.actor }}",
		"TRIGGERING_ACTOR": "${{ github.triggering_actor }}",
		"OWNER":            "${{ github.repository_owner }}",
	} {
		if s.Env[k] != want {
			t.Errorf("env %s = %q, want %q", k, s.Env[k], want)
		}
	}
	for _, tc := range []struct {
		event, kind string
		org, usr    bool
	}{
		{"workflow_dispatch", "org", true, false},
		{"workflow_dispatch", "user", false, true},
		{"push", "org", true, false},
		{"push", "user", false, false},
		{"pull_request", "org", true, false},
		{"pull_request", "user", false, false},
		{"schedule", "org", false, false},
	} {
		ctx := callCtx(t, f.w, tc.event, "refs/heads/main", testOwner, "private", callInputsKind(tc.kind, "private", ""), nil)
		if got := runsIn(t, s.If, ctx); got != tc.org {
			t.Errorf("%s %s: org dispatch check runs = %v, want %v", tc.event, tc.kind, got, tc.org)
		}
		if got := runsIn(t, user.If, ctx); got != tc.usr {
			t.Errorf("%s %s: owner dispatch check runs = %v, want %v", tc.event, tc.kind, got, tc.usr)
		}
	}
	// A Dependabot pull request is validate only: the check, which needs the
	// read App token Dependabot never gets, does not run for it.
	dep := callCtx(t, f.w, "pull_request", "refs/pull/1/merge", "dependabot[bot]", "private", callInputsKind("org", "private", ""), nil)
	if runsIn(t, s.If, dep) {
		t.Error("org dependabot pull request: org owner check runs")
	}
	const gh = `for a in "$@"; do
  case $a in
    orgs/acme-org/memberships/boss) echo "active admin"; exit 0 ;;
    orgs/acme-org/memberships/member) echo "active member"; exit 0 ;;
    orgs/acme-org/memberships/pending) echo "pending admin"; exit 0 ;;
    orgs/*) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;;
  esac
done
exit 2`
	for _, tc := range []struct {
		actor, triggering string
		code              int
	}{
		{"boss", "boss", 0},
		// A push by the read App's installation token.
		{"ghyaml-read[bot]", "ghyaml-read[bot]", 1},
		{"boss", "ghyaml-read[bot]", 1},
		{"member", "member", 1},
		{"pending", "pending", 1},
		{"boss", "member", 1},
		{"member", "boss", 1},
		{"stranger", "stranger", 1},
		{"", "", 1},
		// A pull request opened, or pushed to, by an installed App.
		{"other-app[bot]", "other-app[bot]", 1},
		{"boss", "other-app[bot]", 1},
	} {
		// Each pair as a pull request run, with the env the workflow binds.
		ctx := callCtx(t, f.w, "pull_request", "refs/pull/1/merge", tc.actor, "private", callInputsKind("org", "private", ""), nil)
		ghc := ctx["github"].(map[string]any)
		ghc["triggering_actor"], ghc["repository_owner"] = tc.triggering, "acme-org"
		if !runsIn(t, s.If, ctx) {
			t.Errorf("pull request by %q, %q: org owner check does not run", tc.actor, tc.triggering)
			continue
		}
		env := envIn(t, s, ctx)
		if env["GITHUB_TOKEN"] != "rtok" || env["ACTOR"] != tc.actor || env["TRIGGERING_ACTOR"] != tc.triggering || env["OWNER"] != "acme-org" {
			t.Errorf("pull request by %q, %q: env %v", tc.actor, tc.triggering, env)
		}
		out, code := runStepScript(t, s, "", env, map[string]string{"gh": gh})
		if code != tc.code {
			t.Errorf("actor %q, triggering %q: exit %d, want %d\n%s", tc.actor, tc.triggering, code, tc.code, out)
		}
		if tc.code != 0 && !strings.Contains(out, orgOwnerError) {
			t.Errorf("actor %q, triggering %q: output lacks the ::error:: line:\n%s", tc.actor, tc.triggering, out)
		}
	}
}

// The plan job binds the kind input to github-yaml.yaml before any plan.
func TestEngine_PlanValidatesKind(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	s := stepByName(t, f.w, "plan", "Validate")
	if s.Env["KIND"] != "${{ inputs.kind }}" || !strings.Contains(s.Run, `--ci-kind "$KIND"`) {
		t.Errorf("Validate env %v run %q, want KIND and --ci-kind \"$KIND\"", s.Env, s.Run)
	}
	if v, p := stepIndex(f.w.Jobs["plan"], "Validate"), stepIndex(f.w.Jobs["plan"], "Plan"); v > p {
		t.Error("Validate runs after Plan")
	}
}

// Kind org keeps its state on the state branch too: the git-state steps
// run for it as for kind user, with the same artifact rules. Push state runs
// for kind org only once the apply job's org owner check passed; a run that
// failed (or never reached) the check applied nothing and pushes nothing.
func TestEngine_OrgStateGitSteps(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	for _, vis := range []string{"private", "public"} {
		for _, kind := range []string{"user", "org"} {
			for _, owner := range []string{"success", "failure", "skipped"} {
				ctx := callCtx(t, f.w, "push", "refs/heads/main", testOwner, vis, callInputsKind(kind, vis, ""), map[string]any{"changes": "true", "class": "safe", "plan_digest": digestA})
				st := ctx["steps"].(map[string]any)
				st["org_owner"] = map[string]any{"outcome": owner}
				if kind == "user" {
					st["org_owner"] = map[string]any{"outcome": "skipped"}
				}
				want := kind == "user" || owner == "success"
				if got := runsIn(t, stepByName(t, f.w, "apply", "Push state").If, ctx); got != want {
					t.Errorf("%s %s owner check %s: Push state runs = %v, want %v", kind, vis, owner, got, want)
				}
				st["push"] = map[string]any{"outcome": "failure"}
				for n, want := range map[string]bool{"Keep the unpushed state": vis == "private", "State not uploaded": vis == "public"} {
					if got := runsIn(t, stepByName(t, f.w, "apply", n).If, ctx); got != want {
						t.Errorf("%s %s owner check %s, push failed: %s runs = %v, want %v", kind, vis, owner, n, got, want)
					}
				}
			}
		}
	}
}

// writeOutsideApply is the plan job's presence-only test of the org write
// secrets: a boolean, never a value.
const writeOutsideApply = "${{ secrets.GHYAML_WRITE_APP_CLIENT_ID != '' || secrets.GHYAML_WRITE_APP_ID != '' || secrets.GHYAML_WRITE_APP_KEY != '' }}"

// The final review's finding 2: an org write secret stored as a repository
// or organization secret (not in the environment apply) reaches every job,
// pull request runs included. The plan job, which has no environment, sees
// only those, so any of them non-empty there fails the run.
func TestEngine_OrgWriteSecretsOutsideApplyRefused(t *testing.T) {
	const msg = "::error::a write secret of kind org (GHYAML_WRITE_APP_*) is a repository or organization secret; move it to the environment apply"
	secretName := regexp.MustCompile(`secrets\.(GHYAML_\w+)`)
	for _, f := range orgFiles(t) {
		spec := orgSpecs[f.name]
		// Only that job's Secrets present carries the test; the job that
		// runs in the environment, where the write secrets are expected,
		// must not.
		for jn, j := range f.w.Jobs {
			for _, st := range j.Steps {
				if _, ok := st.Env["WRITE_SECRET_OUTSIDE_APPLY"]; ok && (jn != spec.writeOutsideJob || st.Name != "Secrets present") {
					t.Errorf("%s: job %s step %q carries WRITE_SECRET_OUTSIDE_APPLY", f.name, jn, st.Name)
				}
			}
		}
		if spec.writeOutsideJob == "" {
			continue
		}
		s := stepByName(t, f.w, spec.writeOutsideJob, "Secrets present")
		if got := s.Env["WRITE_SECRET_OUTSIDE_APPLY"]; got != spec.writeOutside {
			t.Errorf("%s: %s Secrets present WRITE_SECRET_OUTSIDE_APPLY = %q, want %q", f.name, spec.writeOutsideJob, got, spec.writeOutside)
			continue
		}
		// The expression names exactly the row's write secrets; each is then
		// leaked alone. The list comes from the row, not from the
		// expression, so an expression that drops one is caught.
		write := spec.writeSecrets
		if len(write) == 0 {
			t.Errorf("%s: orgSpecs row lists no writeSecrets", f.name)
		}
		var named []string
		for _, m := range secretName.FindAllStringSubmatch(spec.writeOutside, -1) {
			named = append(named, m[1])
		}
		if !slices.Equal(named, write) {
			t.Errorf("%s: WRITE_SECRET_OUTSIDE_APPLY names %v, want %v", f.name, named, write)
		}
		for _, kind := range []string{"org", "user"} {
			for _, leaked := range append([]string{""}, write...) {
				for _, ev := range []string{"pull_request", "push", "schedule", "workflow_dispatch"} {
					ctx := callCtx(t, f.w, ev, "refs/heads/main", testOwner, "private", callInputsKind(kind, "private", ""), nil)
					sec := ctx["secrets"].(map[string]any)
					for _, n := range write {
						sec[n] = ""
					}
					if leaked != "" {
						sec[leaked] = "leaked-value"
					}
					env := envIn(t, s, ctx)
					out, code := runStepScript(t, s, "", env, nil)
					want := 0
					if kind == "org" && leaked != "" {
						want = 1
					}
					if code != want {
						t.Errorf("%s: kind %s %s, %q set outside apply: exit %d, want %d\n%s", f.name, kind, ev, leaked, code, want, out)
					}
					if want == 1 && !strings.Contains(out, msg) {
						t.Errorf("%s: kind %s %s, %s set: output lacks %q:\n%s", f.name, kind, ev, leaked, msg, out)
					}
					if strings.Contains(out, "leaked-value") {
						t.Errorf("%s: kind %s %s: output prints the secret value:\n%s", f.name, kind, ev, out)
					}
				}
			}
		}
	}
}

// stepSecrets counts a secret whose value reaches a step; the one
// presence-only form, a whole ${{ }} of `secrets.X != ”` joined by ||, is
// a boolean and not a value. Anything else that names a secret counts.
func TestEngine_StepSecretsPresenceOnlyForm(t *testing.T) {
	for v, want := range map[string][]string{
		"${{ secrets.GHYAML_WRITE_APP_KEY }}":       {"GHYAML_WRITE_APP_KEY"},
		writeOutsideApply:                           nil,
		"${{ secrets.GHYAML_WRITE_APP_KEY != '' }}": nil,
		"${{ secrets.GHYAML_WRITE_APP_KEY != '' && secrets.GHYAML_WRITE_APP_KEY || '' }}": {"GHYAML_WRITE_APP_KEY", "GHYAML_WRITE_APP_KEY"},
		"${{ secrets.GHYAML_WRITE_APP_KEY != '' || secrets.GHYAML_WRITE_APP_ID }}":        {"GHYAML_WRITE_APP_KEY", "GHYAML_WRITE_APP_ID"},
		"${{ secrets.GHYAML_WRITE_APP_KEY != 'x' }}":                                      {"GHYAML_WRITE_APP_KEY"},
		"${{ format('{0}', secrets.GHYAML_WRITE_APP_KEY != '') }}":                        {"GHYAML_WRITE_APP_KEY"},
		"x ${{ secrets.GHYAML_WRITE_APP_KEY != '' }}":                                     {"GHYAML_WRITE_APP_KEY"},
		"${{ secrets.GHYAML_WRITE_APP_KEY != '' }}${{ secrets.GHYAML_WRITE_APP_ID }}":     {"GHYAML_WRITE_APP_KEY", "GHYAML_WRITE_APP_ID"},
	} {
		for _, where := range []string{"env", "with"} {
			s := wfStep{Name: "x"}
			if where == "env" {
				s.Env = map[string]string{"V": v}
			} else {
				s.With = map[string]any{"v": v}
			}
			if got := stepSecrets(s); !slices.Equal(got, want) {
				t.Errorf("%s %q: stepSecrets = %v, want %v", where, v, got, want)
			}
		}
	}
}

// The final review's finding 5: "Re-run this job" on apply reruns apply
// alone and reuses the preflight's result, so the apply job checks again,
// with the preflight's script, that both actors (triggering_actor is who
// re-ran) are active organization owners, before the write App token is
// minted. The only earlier step that names a write secret is Secrets
// present, which tests it non-empty.
func TestEngine_OrgApplyRerunByOrgOwner(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	apply := f.w.Jobs["apply"]
	pre := stepByName(t, f.w, "preflight", orgOwnerStep)
	s := stepByName(t, f.w, "apply", orgOwnerStep)
	if s.Run != pre.Run {
		t.Errorf("apply %q script differs from the preflight's", orgOwnerStep)
	}
	for k, want := range pre.Env {
		if s.Env[k] != want {
			t.Errorf("apply %q env %s = %q, want %q", orgOwnerStep, k, s.Env[k], want)
		}
	}
	// The push token and Push state read its outcome.
	if s.ID != "org_owner" {
		t.Errorf("apply %q id %q, want org_owner", orgOwnerStep, s.ID)
	}
	c, r, w, a := stepIndex(apply, orgOwnerStep), stepIndex(apply, "Read App token"), stepIndex(apply, "Write App token"), stepIndex(apply, "Apply")
	if c < r || c > w || c > a || c > stepIndex(apply, "Write App token for Push state") {
		t.Errorf("apply: Read App token %d, %s %d, Write App token %d, Apply %d; want the check after the read token, before the write tokens", r, orgOwnerStep, c, w, a)
	}
	write := func(n string) bool {
		return n == "GHYAML_WRITE_TOKEN" || strings.HasPrefix(n, "GHYAML_WRITE_APP_")
	}
	for i, prior := range apply.Steps[:c] {
		if prior.Name != "Secrets present" && slices.ContainsFunc(stepSecrets(prior), write) {
			t.Errorf("apply step %d %q holds a write secret before %s", i, prior.Name, orgOwnerStep)
		}
	}
	plan := map[string]any{"changes": "true", "class": "safe", "plan_digest": digestA}
	for _, tc := range []struct {
		event, kind string
		want        bool
	}{
		{"push", "org", true}, {"workflow_dispatch", "org", true}, {"push", "user", false}, {"workflow_dispatch", "user", false},
	} {
		ctx := callCtx(t, f.w, tc.event, "refs/heads/main", testOwner, "private", callInputsKind(tc.kind, "private", digestA), plan)
		if !runsIn(t, apply.If, ctx) {
			t.Fatalf("%s %s: apply does not run", tc.event, tc.kind)
		}
		if got := runsIn(t, s.If, ctx); got != tc.want {
			t.Errorf("%s %s: apply %s runs = %v, want %v", tc.event, tc.kind, orgOwnerStep, got, tc.want)
		}
	}
	// A re-run of apply by someone who is not an owner fails; the token is
	// the read App's, as in the preflight.
	const gh = `for a in "$@"; do
  case $a in
    orgs/acme-org/memberships/boss) echo "active admin"; exit 0 ;;
    orgs/acme-org/memberships/member) echo "active member"; exit 0 ;;
    orgs/*) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;;
  esac
done
exit 2`
	for _, tc := range []struct {
		triggering string
		code       int
	}{{"boss", 0}, {"member", 1}, {"ghyaml-read[bot]", 1}, {"", 1}} {
		ctx := callCtx(t, f.w, "push", "refs/heads/main", "boss", "private", callInputsKind("org", "private", ""), plan)
		ghc := ctx["github"].(map[string]any)
		ghc["triggering_actor"], ghc["repository_owner"] = tc.triggering, "acme-org"
		env := envIn(t, s, ctx)
		if env["GITHUB_TOKEN"] != "rtok" {
			t.Errorf("apply %s GITHUB_TOKEN = %q, want the read App token", orgOwnerStep, env["GITHUB_TOKEN"])
		}
		out, code := runStepScript(t, s, "", env, map[string]string{"gh": gh})
		if code != tc.code {
			t.Errorf("re-run by %q: exit %d, want %d\n%s", tc.triggering, code, tc.code, out)
		}
		if tc.code != 0 && !strings.Contains(out, orgOwnerError) {
			t.Errorf("re-run by %q: output lacks %q:\n%s", tc.triggering, orgOwnerError, out)
		}
	}
}

// orgOwnerCopies is every step named orgOwnerStep in f, by job name, in job
// name order.
func orgOwnerCopies(t *testing.T, f engineFile) ([]string, []wfStep) {
	t.Helper()
	var names []string
	for jn := range f.w.Jobs {
		names = append(names, jn)
	}
	sort.Strings(names)
	var jobs []string
	var steps []wfStep
	for _, jn := range names {
		for _, s := range f.w.Jobs[jn].Steps {
			if s.Name == orgOwnerStep {
				jobs, steps = append(jobs, jn), append(steps, s)
			}
		}
	}
	return jobs, steps
}

// Spec Q1: an organization's adopt pull request is opened by
// github-actions[bot] from adopt/<run id>-<run attempt> of this repository,
// and its run starts only once an organization owner approves it. For that
// run alone (pull_request, actor exactly github-actions[bot], head repo this
// repository, head ref adopt/ and more) only the triggering actor is checked,
// and it must still be an active organization owner. Every other run keeps
// the rule that both actors are. Run against every copy of the step in
// every engine workflow (two per file, six in all).
func TestEngine_OrgOwnerCheckAcceptsApprovedAdoptPR(t *testing.T) {
	wantJobs := map[string][]string{
		planApplyFile: {"apply", "preflight"},
		adoptFile:     {"export-plan", "preflight"},
		rotateFile:    {"preflight", "rekey"},
	}
	var jobs []string
	var steps []wfStep
	for _, f := range engineWorkflows(t) {
		if f.name == updatecliFile {
			continue // Dedicated PR updater has no state credentials or apply jobs.
		}
		want, ok := wantJobs[f.name]
		if !ok {
			t.Fatalf("%s: no expected %q jobs listed for this engine workflow", f.name, orgOwnerStep)
		}
		fj, fs := orgOwnerCopies(t, f)
		if !slices.Equal(fj, want) {
			t.Fatalf("%s: %q in jobs %v, want %v", f.name, orgOwnerStep, fj, want)
		}
		for _, j := range fj {
			jobs = append(jobs, f.name+" "+j)
		}
		steps = append(steps, fs...)
	}
	if len(steps) != 6 {
		t.Fatalf("%d copies of %q, want 6", len(steps), orgOwnerStep)
	}
	const this = "example-user/github-config"
	const bot = "github-actions[bot]"
	rows := []struct {
		event, actor, triggering, headRepo, headRef string
		code                                        int
	}{
		{"pull_request", bot, "boss", this, "adopt/123-1", 0},
		{"pull_request", bot, "member", this, "adopt/123-1", 1},
		{"pull_request", bot, "pending", this, "adopt/123-1", 1},
		{"pull_request", bot, bot, this, "adopt/123-1", 1},
		{"pull_request", bot, "", this, "adopt/123-1", 1},
		{"pull_request", bot, "boss", "other/github-config", "adopt/123-1", 1},
		{"pull_request", bot, "boss", "", "adopt/123-1", 1},
		{"pull_request", bot, "boss", this, "feature/x", 1},
		{"pull_request", bot, "boss", this, "Adopt/123-1", 1},
		{"pull_request", bot, "boss", this, "adopt/", 1},
		{"pull_request", bot, "boss", this, "xadopt/1", 1},
		{"pull_request", bot, "boss", this, "", 1},
		{"pull_request", "GitHub-Actions[bot]", "boss", this, "adopt/123-1", 1},
		{"pull_request", "github-actions", "boss", this, "adopt/123-1", 1},
		{"pull_request", "other-app[bot]", "boss", this, "adopt/123-1", 1},
		{"pull_request_target", bot, "boss", this, "adopt/123-1", 1},
		{"push", bot, "boss", this, "adopt/123-1", 1},
		{"workflow_dispatch", bot, "boss", this, "adopt/123-1", 1},
		{"pull_request", "boss", "boss", this, "adopt/123-1", 0},
		{"pull_request", "boss", "member", this, "adopt/123-1", 1},
		{"pull_request", "member", "boss", this, "adopt/123-1", 1},
		// REPO empty: the head repository cannot be compared.
		{"pull_request", bot, "boss", this, "adopt/123-1", 1},
		// Beyond the spec's 22: REPO and HEAD_REPO both empty are equal, and
		// only the non-empty test on REPO refuses.
		{"pull_request", bot, "boss", "", "adopt/123-1", 1},
	}
	for i, s := range steps {
		for n, tc := range rows {
			row := n + 1
			calls := filepath.Join(t.TempDir(), "calls")
			gh := `printf '%s\n' "$*" >> '` + calls + `'
for a in "$@"; do
  case $a in
    orgs/acme-org/memberships/boss) echo "active admin"; exit 0 ;;
    orgs/acme-org/memberships/member) echo "active member"; exit 0 ;;
    orgs/acme-org/memberships/pending) echo "pending admin"; exit 0 ;;
    orgs/*) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;;
  esac
done
exit 2`
			repo := this
			if row >= 22 {
				repo = ""
			}
			env := map[string]string{
				"EVENT": tc.event, "ACTOR": tc.actor, "TRIGGERING_ACTOR": tc.triggering,
				"HEAD_REPO": tc.headRepo, "HEAD_REF": tc.headRef, "REPO": repo,
				"OWNER": "acme-org", "GITHUB_TOKEN": "rtok",
			}
			out, code := runStepScript(t, s, "", env, map[string]string{"gh": gh})
			if code != tc.code {
				t.Errorf("%s row %d %+v: exit %d, want %d\n%s", jobs[i], row, tc, code, tc.code, out)
			}
			if tc.code != 0 && !strings.Contains(out, orgOwnerError) {
				t.Errorf("%s row %d: output lacks the ::error:: line:\n%s", jobs[i], row, out)
			}
			for _, login := range []string{"boss", "member", "pending", "github-actions", "GitHub-Actions", "other-app", tc.actor, tc.triggering} {
				if login != "" && strings.Contains(out, login) {
					t.Errorf("%s row %d: output names %q:\n%s", jobs[i], row, login, out)
				}
			}
			if row == 1 {
				b, err := os.ReadFile(calls)
				if err != nil {
					t.Fatalf("%s row 1: gh was not called: %v", jobs[i], err)
				}
				got := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
				if len(got) != 1 || !strings.Contains(got[0], "orgs/acme-org/memberships/boss") {
					t.Errorf("%s row 1: gh calls %q, want one, about boss", jobs[i], got)
				}
			}
		}
	}
}

// The owner check's new env reaches the script from the event: in a pull
// request run the event name, this repository, the head repository and the
// head ref; in a push run the head values are empty.
func TestEngine_OrgOwnerCheckEnvBinding(t *testing.T) {
	f := engineWorkflow(t, planApplyFile)
	jobs, steps := orgOwnerCopies(t, f)
	if len(steps) != 2 {
		t.Fatalf("%s: %q in jobs %v, want two copies", planApplyFile, orgOwnerStep, jobs)
	}
	for i, s := range steps {
		for k, want := range map[string]string{
			"EVENT":     "${{ github.event_name }}",
			"REPO":      "${{ github.repository }}",
			"HEAD_REPO": "${{ github.event.pull_request.head.repo.full_name }}",
			"HEAD_REF":  "${{ github.event.pull_request.head.ref }}",
		} {
			if s.Env[k] != want {
				t.Errorf("%s env %s = %q, want %q", jobs[i], k, s.Env[k], want)
			}
		}
		pr := callCtx(t, f.w, "pull_request", "refs/pull/7/merge", "github-actions[bot]", "private", callInputsKind("org", "private", ""), nil)
		head := pr["github"].(map[string]any)["event"].(map[string]any)["pull_request"].(map[string]any)["head"].(map[string]any)
		head["ref"] = "adopt/7-1"
		env := envIn(t, s, pr)
		for k, want := range map[string]string{
			"EVENT": "pull_request", "REPO": "example-user/github-config",
			"HEAD_REPO": "example-user/github-config", "HEAD_REF": "adopt/7-1",
		} {
			if env[k] != want {
				t.Errorf("%s pull request: %s = %q, want %q", jobs[i], k, env[k], want)
			}
		}
		push := callCtx(t, f.w, "push", "refs/heads/main", "boss", "private", callInputsKind("org", "private", ""), nil)
		env = envIn(t, s, push)
		for k, want := range map[string]string{
			"EVENT": "push", "REPO": "example-user/github-config", "HEAD_REPO": "", "HEAD_REF": "",
		} {
			if got, ok := env[k]; !ok || got != want {
				t.Errorf("%s push: %s = %q (set %v), want %q", jobs[i], k, got, ok, want)
			}
		}
	}
}

// Every engine workflow serves both kinds: it declares the kind input as
// plan-apply does (optional string, default user, so a caller that passes
// no kind is kind user) and has an orgSpecs row, which the cross-file org
// tests read.
func TestEngine_EveryWorkflowHasOrgSpec(t *testing.T) {
	pwc, _ := engineWorkflow(t, planApplyFile).w.On["workflow_call"].(map[string]any)
	pin, _ := pwc["inputs"].(map[string]any)
	pk, _ := pin["kind"].(map[string]any)
	if pk["type"] != "string" || pk["default"] != "user" || pk["required"] != false {
		t.Fatalf("%s kind input = %v, want optional string default \"user\"", planApplyFile, pk)
	}
	for _, f := range engineWorkflows(t) {
		if f.name == updatecliFile {
			continue // Dedicated PR updater has no state credentials or apply jobs.
		}
		wc, _ := f.w.On["workflow_call"].(map[string]any)
		in, _ := wc["inputs"].(map[string]any)
		k, ok := in["kind"].(map[string]any)
		if !ok {
			t.Errorf("%s: no kind input", f.name)
		} else if k["type"] != "string" || k["default"] != "user" || k["required"] != false || fmt.Sprint(k) != fmt.Sprint(pk) {
			t.Errorf("%s kind input = %v, want plan-apply's %v", f.name, k, pk)
		}
		if _, ok := orgSpecs[f.name]; !ok {
			t.Errorf("%s: no orgSpecs row", f.name)
		}
	}
	// And no row names a file that is not there.
	orgFiles(t)
}

// sharedSteps are the steps whose script is plan-apply preflight's in every
// engine workflow (Global Constraints: shared scripts are byte-identical).
var sharedSteps = []string{"Kind input", "Secrets present", "Dispatched by the owner", orgOwnerStep, "Only organization owners can write"}

// tokenRef is a GITHUB_TOKEN that names a token step's output.
var tokenRef = regexp.MustCompile(`^\$\{\{ steps\.([a-z_]+)\.outputs\.token \}\}$`)

// One owner check across all engine workflows: every copy of a shared step,
// in every job of every file, runs plan-apply preflight's script. The two
// organization owner steps also take plan-apply's env, key for key; only
// GITHUB_TOKEN may name another of the file's App token steps.
func TestEngine_OrgOwnerScriptsIdentical(t *testing.T) {
	canon := map[string]wfStep{}
	for _, n := range sharedSteps {
		s := stepByName(t, engineWorkflow(t, planApplyFile).w, "preflight", n)
		if strings.TrimSpace(s.Run) == "" {
			t.Fatalf("%s preflight %q has no script", planApplyFile, n)
		}
		canon[n] = s
	}
	owner := map[string]bool{orgOwnerStep: true, "Only organization owners can write": true}
	for _, f := range engineWorkflows(t) {
		if f.name == updatecliFile {
			continue // Dedicated PR updater has no state credentials or apply jobs.
		}
		var jobs []string
		for jn := range f.w.Jobs {
			jobs = append(jobs, jn)
		}
		sort.Strings(jobs)
		seen := map[string]int{}
		for _, jn := range jobs {
			for _, s := range f.w.Jobs[jn].Steps {
				c, ok := canon[s.Name]
				if !ok {
					continue
				}
				seen[s.Name]++
				if s.Run != c.Run {
					t.Errorf("%s %s %q: script differs from %s preflight's", f.name, jn, s.Name, planApplyFile)
				}
				if !owner[s.Name] {
					continue
				}
				if !slices.Equal(slices.Sorted(maps.Keys(s.Env)), slices.Sorted(maps.Keys(c.Env))) {
					t.Errorf("%s %s %q: env keys %v, want %v", f.name, jn, s.Name, slices.Sorted(maps.Keys(s.Env)), slices.Sorted(maps.Keys(c.Env)))
				}
				for k, want := range c.Env {
					got := s.Env[k]
					if k != "GITHUB_TOKEN" {
						if got != want {
							t.Errorf("%s %s %q: env %s = %q, want %q", f.name, jn, s.Name, k, got, want)
						}
						continue
					}
					m := tokenRef.FindStringSubmatch(got)
					if m == nil || !slices.Contains(slices.Collect(maps.Values(orgSpecs[f.name].tokenIDs)), m[1]) {
						t.Errorf("%s %s %q: GITHUB_TOKEN %q, want the output of one of the file's App token steps", f.name, jn, s.Name, got)
					}
				}
			}
		}
		for _, n := range sharedSteps {
			if seen[n] == 0 {
				t.Errorf("%s: no step %q", f.name, n)
			}
		}
	}
}

// For kind org no step's GITHUB_TOKEN can resolve to a user PAT secret
// (GHYAML_READ_TOKEN, GHYAML_WRITE_TOKEN), even when the App token step
// left its output empty: the expression yields an empty string (fails
// closed) instead of falling back. Kind user still gets its PAT.
func TestEngine_OrgTokenNeverFallsBackToPAT(t *testing.T) {
	for _, f := range orgFiles(t) {
		n := 0
		for _, event := range []string{"pull_request", "push", "workflow_dispatch", "schedule"} {
			for _, kind := range []string{"org", "user"} {
				ref := "refs/heads/main"
				if event == "pull_request" {
					ref = "refs/pull/1/merge"
				}
				ctx := callCtx(t, f.w, event, ref, testOwner, "private", callInputsKind(kind, "private", digestA), nil)
				for _, app := range orgSpecs[f.name].tokenIDs {
					ctx["steps"].(map[string]any)[app] = map[string]any{"outputs": map[string]any{"token": "", "installation-id": ""}}
				}
				for jn, j := range f.w.Jobs {
					for _, s := range j.Steps {
						v, ok := s.Env["GITHUB_TOKEN"]
						if !ok || !strings.Contains(v, "secrets.GHYAML_") {
							continue
						}
						n++
						got := envIn(t, s, ctx)["GITHUB_TOKEN"]
						switch {
						case kind == "org" && got != "":
							t.Errorf("%s %s org: job %s step %q GITHUB_TOKEN = %q with no App token, want ''", f.name, event, jn, s.Name, got)
						case kind == "user" && got != "read" && got != "write":
							t.Errorf("%s %s user: job %s step %q GITHUB_TOKEN = %q, want a PAT", f.name, event, jn, s.Name, got)
						}
					}
				}
			}
		}
		if n == 0 {
			t.Errorf("%s: no step maps a GHYAML_ secret onto GITHUB_TOKEN", f.name)
		}
	}
}

// Kind org keeps its state on this repository's state branch (org CI is
// scope private or all only), so no step passes GHYAML_STATE_REPO on as
// GITHUB_YAML_STATE_REPO, even when that secret is set. Kind user still
// passes it (scope public names the state repository with it).
func TestEngine_OrgNeverTakesStateRepoSecret(t *testing.T) {
	for _, f := range orgFiles(t) {
		n := 0
		for _, event := range []string{"pull_request", "push", "workflow_dispatch", "schedule"} {
			for _, kind := range []string{"org", "user"} {
				ref := "refs/heads/main"
				if event == "pull_request" {
					ref = "refs/pull/1/merge"
				}
				ctx := callCtx(t, f.w, event, ref, testOwner, "private", callInputsKind(kind, "private", digestA), nil)
				ctx["secrets"].(map[string]any)["GHYAML_STATE_REPO"] = "other/state"
				for jn, j := range f.w.Jobs {
					for _, s := range j.Steps {
						if _, ok := s.Env["GITHUB_YAML_STATE_REPO"]; !ok {
							continue
						}
						n++
						got := envIn(t, s, ctx)["GITHUB_YAML_STATE_REPO"]
						want := ""
						if kind == "user" {
							want = "other/state"
						}
						if got != want {
							t.Errorf("%s %s %s: job %s step %q GITHUB_YAML_STATE_REPO = %q, want %q", f.name, event, kind, jn, s.Name, got, want)
						}
					}
				}
			}
		}
		// A file that takes the GHYAML_STATE_REPO secret passes it on
		// somewhere, so the check above is not empty for it.
		wc, _ := f.w.On["workflow_call"].(map[string]any)
		sec, _ := wc["secrets"].(map[string]any)
		if _, takes := sec["GHYAML_STATE_REPO"]; takes && n == 0 {
			t.Errorf("%s: takes GHYAML_STATE_REPO, but no step sets GITHUB_YAML_STATE_REPO", f.name)
		}
	}
}

// The App token steps and OpenTofu take the App's client ID, never its
// numeric App ID: create-github-app-token v3 deprecates app-id ("Use
// 'client-id' instead."), and a JWT's iss may be either (GitHub's JWT docs
// recommend the client ID), so the provider's GITHUB_APP_ID gets the client
// ID too. The v0.4.0 names GHYAML_READ_APP_ID and GHYAML_WRITE_APP_ID stay
// declared and optional, so a caller not yet upgraded still validates, but
// no step reads them, and a caller that passes only them fails Secrets
// present with an error that names the secret to set.
func TestEngine_AppClientIDNotAppID(t *testing.T) {
	appIDInput := regexp.MustCompile(`(?m)^\s*app-id\s*:`)
	old := map[string]string{"GHYAML_READ_APP_ID": "READ", "GHYAML_WRITE_APP_ID": "WRITE"}
	appIDEnv := 0
	for _, f := range engineWorkflows(t) {
		if appIDInput.Match(f.raw) {
			t.Errorf("%s passes the deprecated app-id input", f.name)
		}
		for jn, j := range f.w.Jobs {
			for _, s := range j.Steps {
				for _, n := range stepSecrets(s) {
					if old[n] != "" {
						t.Errorf("%s job %s step %q reads %s; only GHYAML_%s_APP_CLIENT_ID is read", f.name, jn, s.Name, n, old[n])
					}
				}
				if v, ok := s.Env["GITHUB_APP_ID"]; ok {
					appIDEnv++
					if v != "${{ secrets.GHYAML_READ_APP_CLIENT_ID }}" && v != "${{ secrets.GHYAML_WRITE_APP_CLIENT_ID }}" {
						t.Errorf("%s job %s step %q GITHUB_APP_ID = %q, want a GHYAML_*_APP_CLIENT_ID secret", f.name, jn, s.Name, v)
					}
				}
			}
		}
	}
	if appIDEnv == 0 {
		t.Error("no step sets GITHUB_APP_ID")
	}
	// The v0.4.0 names were declared by plan-apply, the one file with
	// kind org in v0.4.0.
	pa := engineWorkflow(t, planApplyFile)
	wc, _ := pa.w.On["workflow_call"].(map[string]any)
	sec, _ := wc["secrets"].(map[string]any)
	for n := range old {
		spec, ok := sec[n].(map[string]any)
		if !ok || spec["required"] != false {
			t.Errorf("v0.4.0 secret %s = %v, want declared with required: false", n, sec[n])
		}
	}
	plan := map[string]any{"changes": "true", "class": "safe", "plan_digest": digestA}
	for _, f := range orgFiles(t) {
		spec := orgSpecs[f.name]
		n := 0
		for jn, j := range f.w.Jobs {
			if stepIndex(j, "Secrets present") < 0 {
				continue
			}
			s := stepByName(t, f.w, jn, "Secrets present")
			for _, upgraded := range []bool{false, true} {
				ctx := callCtx(t, f.w, "push", "refs/heads/main", testOwner, "private", callInputsKind("org", "private", ""), plan)
				secrets := ctx["secrets"].(map[string]any)
				// A job outside the environment apply (the write mint
				// job's) sees no write secret.
				if jn != spec.writeMintJob {
					for k := range secrets {
						if strings.HasPrefix(k, "GHYAML_WRITE_") {
							secrets[k] = ""
						}
					}
				}
				if !upgraded {
					secrets["GHYAML_READ_APP_CLIENT_ID"], secrets["GHYAML_WRITE_APP_CLIENT_ID"] = "", ""
				}
				out, code := runStepScript(t, s, "", envIn(t, s, ctx), nil)
				if upgraded {
					if code != 0 {
						t.Errorf("%s job %s: client IDs set, old names too: exit %d\n%s", f.name, jn, code, out)
					}
					continue
				}
				n++
				if code != 1 {
					t.Errorf("%s job %s: only the v0.4.0 App ID secrets: exit %d, want 1\n%s", f.name, jn, code, out)
				}
				for p, inNeed := range map[string]bool{"READ": true, "WRITE": jn == spec.writeMintJob} {
					name := "GHYAML_" + p + "_APP_CLIENT_ID"
					msg := "::error::" + name + " is empty: set " + name + " (the App's client ID, Iv23"
					if strings.Contains(out, msg) != inNeed {
						t.Errorf("%s job %s: output has %q = %v, want %v:\n%s", f.name, jn, msg, !inNeed, inNeed, out)
					}
				}
				for _, v := range []string{"read-app-id", "write-app-id"} {
					if strings.Contains(out, v) {
						t.Errorf("%s job %s: output prints a secret value:\n%s", f.name, jn, out)
					}
				}
			}
		}
		if n != spec.secretsJobs {
			t.Errorf("%s: %d jobs checked, want %d", f.name, n, spec.secretsJobs)
		}
	}
}

// A pull request plans only the stacks `changed --base HEAD^1` lists. The
// fake go prints CHANGED_JSON (or fails with CHANGED_EXIT and CHANGED_ERR)
// for `tool github-yaml changed`, and is the fake plan-all otherwise.
func TestEngine_PRPlanScope(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not on PATH (GitHub-hosted runners have it)")
	}
	f := engineWorkflow(t, planApplyFile)
	j := f.w.Jobs["plan"]

	const wantIf = "github.event_name == 'pull_request' && needs.preflight.outputs.validate_only != 'true'"
	stacks := stepByName(t, f.w, "plan", "Stacks")
	if stacks.ID != "stacks" || strings.TrimSpace(stacks.If) != wantIf {
		t.Errorf("Stacks id %q if %q, want stacks and %q", stacks.ID, stacks.If, wantIf)
	}
	if v, p := stepIndex(j, "Validate"), stepIndex(j, "Stacks"); p != v+1 {
		t.Errorf("Stacks at %d, want right after Validate (%d)", p, v)
	}
	co := j.Steps[0]
	if !strings.HasPrefix(co.Uses, "actions/checkout@") || co.With["fetch-depth"] != "${{ github.event_name == 'pull_request' && 2 || 1 }}" {
		t.Errorf("plan checkout fetch-depth = %v, want the pull_request ? 2 : 1 expression", co.With["fetch-depth"])
	}
	plan := stepByName(t, f.w, "plan", "Plan")
	held := stepByName(t, f.w, "plan", "Held changes")
	const none = "steps.stacks.outputs.none != 'true'"
	for _, s := range []wfStep{plan, held} {
		if !strings.Contains(s.If, none) {
			t.Errorf("%s if %q lacks %q", s.Name, s.If, none)
		}
	}
	if plan.Env["ONLY"] != "${{ steps.stacks.outputs.only }}" {
		t.Errorf("Plan env ONLY = %q", plan.Env["ONLY"])
	}

	changedGo := `if [ "$1 $2 $3 $4 $5" = "tool github-yaml changed --base HEAD^1" ]; then
  if [ -n "${CHANGED_EXIT:-}" ]; then echo "$CHANGED_ERR" >&2; exit "$CHANGED_EXIT"; fi
  printf '%s\n' "$CHANGED_JSON"; exit 0
fi
` + fakePlanGo
	fakes := func() map[string]string {
		return map[string]string{"go": changedGo, "jq": `exec "` + jq + `" "$@"`}
	}
	runStacks := func(t *testing.T, env map[string]string) (map[string]string, string, int) {
		t.Helper()
		dir := t.TempDir()
		out := filepath.Join(dir, "github_output")
		if err := os.WriteFile(out, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		e := map[string]string{"GITHUB_OUTPUT": out}
		for k, v := range env {
			e[k] = v
		}
		text, code := runStepScript(t, stacks, dir, e, fakes())
		return readOutputs(t, out), text, code
	}

	t.Run("two stacks", func(t *testing.T) {
		o, text, code := runStacks(t, map[string]string{"CHANGED_JSON": `[{"kind":"repo","repo":"web"},{"kind":"org"}]`})
		if code != 0 || o["only"] != "repos/web,org" || o["none"] != "" {
			t.Fatalf("code %d outputs %v\n%s", code, o, text)
		}
		outs, _, args, code, text := planRun(t, plan, "pull_request", "# digest: sha256:"+strings.Repeat("a", 64)+"\nrepos/web: No changes.\n", "", map[string]string{"ONLY": o["only"]})
		if code != 0 || !strings.Contains(args, "--only repos/web,org") {
			t.Fatalf("plan code %d outputs %v args %q\n%s", code, outs, args, text)
		}
	})
	t.Run("none", func(t *testing.T) {
		o, text, code := runStacks(t, map[string]string{"CHANGED_JSON": `[]`})
		if code != 0 || o["only"] != "" || o["none"] != "true" || !strings.Contains(text, "::notice::") {
			t.Fatalf("code %d outputs %v\n%s", code, o, text)
		}
	})
	t.Run("changed fails", func(t *testing.T) {
		_, text, code := runStacks(t, map[string]string{"CHANGED_EXIT": "1", "CHANGED_ERR": "repos/web.yaml deleted without a tombstone"})
		if code == 0 || !strings.Contains(text, "repos/web.yaml deleted without a tombstone") {
			t.Fatalf("code %d, want non-zero with the stderr text\n%s", code, text)
		}
	})
	t.Run("push", func(t *testing.T) {
		_, _, args, code, text := planRun(t, plan, "push", "# digest: sha256:"+strings.Repeat("a", 64)+"\nrepos/web: No changes.\n", "", map[string]string{"ONLY": ""})
		if code != 0 || args == "" || strings.Contains(args, "--only") {
			t.Fatalf("code %d args %q, want plan-all without --only\n%s", code, args, text)
		}
	})
}
