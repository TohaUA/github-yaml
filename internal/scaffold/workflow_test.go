package scaffold

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

const (
	ciWorkflow     = ".github/workflows/github-as-code.yml"
	rotateWorkflow = ".github/workflows/rotate-state-key.yml"
	adoptWorkflow  = ".github/workflows/adopt.yml"
	// placeholderSHA stands in for the engine commit a caller pins: the
	// tests never ask the Go proxy or GitHub.
	placeholderSHA = "0123456789abcdef0123456789abcdef01234567"
)

// fakeResolveSHA resolves every version to placeholderSHA, offline.
func fakeResolveSHA(string) (string, error) { return placeholderSHA, nil }

// gitOpts is a user config repo in git state mode with scope vis.
func gitOpts(vis string) InitOptions {
	return InitOptions{Owner: "example-user", Kind: "user", State: "git", Visibility: vis, EngineVersion: "v0.1.0", ResolveSHA: fakeResolveSHA}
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
	// The state repository reaches the called workflow only as a secret.
	for _, p := range []string{ciWorkflow, rotateWorkflow, adoptWorkflow} {
		if _, ok := got[p]; !ok {
			t.Fatalf("no %s in a public-scope user git-state config repo", p)
		}
		w := parseWorkflow(t, got[p])
		if len(w.Jobs) == 0 {
			t.Errorf("%s has no job", p)
		}
		for name, job := range w.Jobs {
			sec, _ := job.Secrets.(map[string]any)
			if v := sec["GHYAML_STATE_REPO"]; v != "${{ secrets.GHYAML_STATE_REPO }}" {
				t.Errorf("%s job %s: GHYAML_STATE_REPO = %v, want the GHYAML_STATE_REPO secret", p, name, v)
			}
		}
	}
	// A private config repo keeps its state on its own branch: no state repo.
	priv := scaffoldedWith(t, gitOpts("private"))
	for _, p := range callerFiles {
		if strings.Contains(string(priv[p]), "STATE_REPO") {
			t.Errorf("private-scope %s names a state repository", p)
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

// The caller shape (docs/ci.md#architecture): triggers, a token with no
// permissions at the workflow level, a per-ref workflow concurrency group
// that never cancels, and nothing that runs in the caller itself. The jobs,
// their permissions and the state group live in the engine's workflows
// (engine_workflow_test.go).
func TestInit_WorkflowTriggersAndConcurrency(t *testing.T) {
	got := scaffoldedWith(t, gitOpts("private"))
	w := parseWorkflow(t, got[ciWorkflow])
	if len(w.On) != 4 {
		t.Errorf("github-as-code.yml triggers = %v, want pull_request, push, workflow_dispatch, schedule", w.On)
	}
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
	if len(in) != 1 {
		t.Errorf("github-as-code.yml dispatch inputs = %v, want approve_digest only", in)
	}
	ad, _ := in["approve_digest"].(map[string]any)
	if ad["type"] != "string" || ad["default"] != "" {
		t.Errorf("approve_digest input = %v, want string default \"\"", ad)
	}
	if got := w.Jobs["run"].With["approve_digest"]; got != "${{ inputs.approve_digest || '' }}" {
		t.Errorf("approve_digest passed as %v", got)
	}
	r := parseWorkflow(t, got[rotateWorkflow])
	if len(r.On) != 1 {
		t.Errorf("rotate-state-key.yml triggers = %v, want workflow_dispatch only", r.On)
	}
	rd, _ := r.On["workflow_dispatch"].(map[string]any)
	rin, _ := rd["inputs"].(map[string]any)
	ph, _ := rin["purge_history"].(map[string]any)
	if len(rin) != 1 || ph["type"] != "boolean" || ph["default"] != false {
		t.Errorf("rotate-state-key.yml dispatch inputs = %v, want purge_history boolean default false", rin)
	}
	if got := r.Jobs["rotate"].With["purge_history"]; got != "${{ inputs.purge_history }}" {
		t.Errorf("purge_history passed as %v", got)
	}
	a := parseWorkflow(t, got[adoptWorkflow])
	if len(a.On) != 1 {
		t.Errorf("adopt.yml triggers = %v, want workflow_dispatch only", a.On)
	}
	ar, _ := a.On["workflow_dispatch"].(map[string]any)
	ain, _ := ar["inputs"].(map[string]any)
	repos, _ := ain["repos"].(map[string]any)
	if len(ain) != 1 || repos["type"] != "string" || repos["required"] != true || repos["description"] != "space-separated names, or `missing`" {
		t.Errorf("adopt.yml dispatch inputs = %v, want repos, a required string", ain)
	}
	if got := a.Jobs["adopt"].With["repos"]; got != "${{ inputs.repos }}" {
		t.Errorf("repos passed as %v", got)
	}
	for _, p := range callerFiles {
		wf := parseWorkflow(t, got[p])
		if _, ok := wf.On["pull_request_target"]; ok {
			t.Errorf("%s triggers on pull_request_target", p)
		}
		// A run waits only for an earlier run of the same workflow on the
		// same ref; the state group is taken inside the called workflow.
		if wf.Concurrency.Group != "${{ github.workflow }}-${{ github.ref }}" || wf.Concurrency.CancelInProgress {
			t.Errorf("%s concurrency = %+v, want a per-ref group, no cancel", p, wf.Concurrency)
		}
		var raw map[string]any
		if err := yaml.Unmarshal(got[p], &raw); err != nil {
			t.Fatal(err)
		}
		if perm, ok := raw["permissions"].(map[string]any); !ok || len(perm) != 0 {
			t.Errorf("%s permissions = %v, want {}", p, raw["permissions"])
		}
	}
}

// pinnedUses is a step uses: pinned by commit SHA with its release tag.
var pinnedUses = regexp.MustCompile(`^uses: [^@\s]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$`)

// callerFiles are the caller workflows of a user config repo in state git
// (every scope since v0.5.0) and of an org config repo with callers.
var callerFiles = []string{ciWorkflow, rotateWorkflow, adoptWorkflow}

// callee maps each caller to the engine workflow it calls.
var callee = map[string]string{ciWorkflow: planApplyFile, rotateWorkflow: rotateFile, adoptWorkflow: adoptFile}

// callerPin is a caller's uses: an engine workflow at a full commit SHA with
// its release tag (docs/ci.md#architecture). The tag may be a release
// candidate: the canary pins one.
var callerPin = regexp.MustCompile(`^[^@\s]+/\.github/workflows/ghyaml-[a-z-]+\.yml@[0-9a-f]{40} # v\d+\.\d+\.\d+(-rc\.\d+)?$`)

// scopeCallers renders a config repo of scope vis with runner and returns
// its caller workflows, parsed and raw, keyed by path.
func scopeCallers(t *testing.T, vis, runner string) (map[string]workflow, map[string][]byte) {
	t.Helper()
	o := gitOpts(vis)
	o.Runner = runner
	got := scaffoldedWith(t, o)
	ws := map[string]workflow{}
	raw := map[string][]byte{}
	for p, b := range got {
		if strings.HasPrefix(p, ".github/workflows/") {
			ws[p] = parseWorkflow(t, b)
			raw[p] = b
		}
	}
	return ws, raw
}

// Each caller passes only inputs and secrets its engine workflow declares
// (an undeclared one fails the call) and every one that workflow requires
// (docs/reference/ci-workflows.md lists both).
func TestCallers_ContractSubset(t *testing.T) {
	sets := map[string]map[string]workflow{}
	for _, vis := range []string{"public", "private", "all"} {
		sets[vis], _ = scopeCallers(t, vis, "")
	}
	sets["org"], _ = orgCallers(t)
	for vis, ws := range sets {
		// Every caller is checked: the org adopt and rotate callers and the
		// public adopt caller included (v0.5.0).
		if got := keysOf(ws); !slices.Equal(got, slices.Sorted(slices.Values(callerFiles))) {
			t.Errorf("%s: callers %v, want %v", vis, got, callerFiles)
		}
		for p, w := range ws {
			if len(w.Jobs) != 1 {
				t.Errorf("%s (%s): %d jobs, want one calling job", p, vis, len(w.Jobs))
			}
			for jn, job := range w.Jobs {
				name, ok := callee[p]
				if !ok {
					t.Errorf("%s (%s): no engine workflow known for this caller", p, vis)
					continue
				}
				if !strings.Contains(job.Uses, "/.github/workflows/"+name+"@") {
					t.Errorf("%s (%s) job %s uses %q, want %s", p, vis, jn, job.Uses, name)
				}
				wc, _ := engineWorkflow(t, name).w.On["workflow_call"].(map[string]any)
				sec, _ := job.Secrets.(map[string]any)
				for kind, passed := range map[string]map[string]any{"inputs": job.With, "secrets": sec} {
					declared, _ := wc[kind].(map[string]any)
					for k := range passed {
						if _, ok := declared[k]; !ok {
							t.Errorf("%s (%s) passes %s %s, which %s does not declare", p, vis, kind, k, name)
						}
					}
					for k, v := range declared {
						spec, _ := v.(map[string]any)
						if _, ok := passed[k]; spec["required"] == true && !ok {
							t.Errorf("%s (%s) does not pass %s %s, which %s requires", p, vis, kind, k, name)
						}
					}
				}
				for k, v := range sec {
					if v != "${{ secrets."+k+" }}" {
						t.Errorf("%s (%s) passes secret %s as %v, want the repository secret of that name", p, vis, k, v)
					}
				}
			}
		}
	}
}

// Every caller pins its engine workflow by the tagged commit, built from
// the engine's module path (never a typed owner name,
// CONTRIBUTING.md#no-owner-specific-data).
func TestCallers_UsesPinnedTaggedSHA(t *testing.T) {
	for _, vis := range []string{"public", "private"} {
		ws, raw := scopeCallers(t, vis, "")
		for p, w := range ws {
			for jn := range w.Jobs {
				// The parsed uses: drops the # comment; the raw line keeps it.
				line := ""
				for _, l := range strings.Split(string(raw[p]), "\n") {
					if s, ok := strings.CutPrefix(strings.TrimSpace(l), "uses: "); ok {
						line = s
					}
				}
				if !callerPin.MatchString(line) {
					t.Errorf("%s (%s) job %s: uses %q is not <engine>/.github/workflows/ghyaml-*.yml@<sha> # <tag>", p, vis, jn, line)
				}
				want := InitOptions{EngineVersion: "v0.1.0", EngineSHA: placeholderSHA}.WorkflowRef(callee[p])
				if line != want {
					t.Errorf("%s (%s) uses %q, want %q", p, vis, line, want)
				}
			}
		}
	}
	if got, want := (InitOptions{EngineVersion: "v0.3.0-rc.1", EngineSHA: placeholderSHA}).WorkflowRef("ghyaml-rotate.yml"),
		"TohaUA/github-yaml/.github/workflows/ghyaml-rotate.yml@"+placeholderSHA+" # v0.3.0-rc.1"; got != want {
		t.Errorf("WorkflowRef = %q, want %q", got, want)
	}
	for _, tmpl := range []string{"workflow-github-as-code.yml.tmpl", "workflow-rotate-state-key.yml.tmpl", "workflow-adopt.yml.tmpl"} {
		b, err := templates.ReadFile("templates/" + tmpl)
		if err != nil {
			t.Fatal(err)
		}
		addr := strings.TrimPrefix(InitOptions{}.EnginePath(), "github.com/")
		owner, _, _ := strings.Cut(addr, "/")
		if strings.Contains(string(b), owner) || strings.Contains(string(b), "github-yaml/.github") {
			t.Errorf("templates/%s types the engine address; build it with WorkflowRef", tmpl)
		}
	}
}

// The callers hold no job logic (docs/ci.md#architecture): one calling job
// each with its own permissions, the runner and scope as inputs, the cron
// only in github-as-code.yml, adopt.yml in every scope (scope public since
// v0.5.0), and the state repository secret, by name, only in scope public.
func TestCallers_Shape(t *testing.T) {
	for _, vis := range []string{"public", "private", "all"} {
		for _, runner := range []string{"", testRunner} {
			if vis == "public" && runner != "" {
				continue // refused: TestInit_RefusesSelfHostedRunnerInPublicScope
			}
			ws, raw := scopeCallers(t, vis, runner)
			want := runner
			if want == "" {
				want = "ubuntu-latest"
			}
			if _, ok := ws[adoptWorkflow]; !ok {
				t.Errorf("%s: adopt.yml not written", vis)
			}
			if len(ws) != 3 {
				t.Errorf("%s: workflows %v", vis, keysOf(ws))
			}
			for p, w := range ws {
				_, sched := w.On["schedule"]
				if sched != (p == ciWorkflow) {
					t.Errorf("%s (%s) has a schedule = %v", p, vis, sched)
				}
				if p == ciWorkflow {
					s, _ := w.On["schedule"].([]any)
					c, _ := s[0].(map[string]any)
					if len(s) != 1 || c["cron"] != "23 5 * * *" {
						t.Errorf("%s (%s) schedule = %v", p, vis, w.On["schedule"])
					}
				}
				for jn, job := range w.Jobs {
					if job.Environment != "" || job.RunsOn != nil || len(job.Steps) > 0 || job.TimeoutMinutes != 0 || job.Concurrency.Group != "" || job.If != "" || len(job.Env) > 0 {
						t.Errorf("%s (%s) job %s runs something itself: %+v", p, vis, jn, job)
					}
					if job.With["runner"] != want || job.With["scope"] != vis {
						t.Errorf("%s (%s) job %s with = %v, want runner %s, scope %s", p, vis, jn, job.With, want, vis)
					}
					perm, _ := job.Permissions.(map[string]any)
					wantPerm := map[string]any{"contents": "read"}
					if p == adoptWorkflow {
						wantPerm = map[string]any{"contents": "write", "pull-requests": "write"}
					}
					if fmt.Sprint(perm) != fmt.Sprint(wantPerm) {
						t.Errorf("%s (%s) job %s permissions = %v, want %v", p, vis, jn, job.Permissions, wantPerm)
					}
					sec, _ := job.Secrets.(map[string]any)
					if _, ok := sec["GHYAML_STATE_REPO"]; ok != (vis == "public") {
						t.Errorf("%s (%s) passes GHYAML_STATE_REPO = %v", p, vis, ok)
					}
					if v, ok := sec["GHYAML_STATE_REPO"]; ok && v != "${{ secrets.GHYAML_STATE_REPO }}" {
						t.Errorf("%s (%s) passes GHYAML_STATE_REPO as %v, want the secret by name", p, vis, v)
					}
				}
				if strings.Contains(string(raw[p]), "GHYAML_STATE_REPO") != (vis == "public") {
					t.Errorf("%s (%s) names GHYAML_STATE_REPO = %v", p, vis, !(vis == "public"))
				}
				if first, _, _ := strings.Cut(string(raw[p]), "\n"); !strings.HasPrefix(first, headerPrefix+"v0.1.0 (render sha256:") {
					t.Errorf("%s (%s) line 1 = %q, want the managed header", p, vis, first)
				}
				if m, ok := checkHeader(raw[p]); !m || !ok {
					t.Errorf("%s (%s): checkHeader = (%v, %v)", p, vis, m, ok)
				}
			}
		}
	}
}

func keysOf[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Dependabot keeps the gomod entry (the engine bump is the security signal)
// and has no github-actions entry: moving a caller's engine pin alone would
// always fail the skew check (docs/ci.md#architecture). In a config repo with
// callers it is a managed file.
func TestDependabot_NoGithubActions(t *testing.T) {
	for name, o := range map[string]InitOptions{"user git": gitOpts("private"), "user s3": opts("user"), "org s3": opts("org")} {
		b := scaffoldedWith(t, o)[".github/dependabot.yml"]
		var d struct {
			Updates []struct {
				Ecosystem string `yaml:"package-ecosystem"`
			} `yaml:"updates"`
		}
		if err := yaml.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		if len(d.Updates) != 1 || d.Updates[0].Ecosystem != "gomod" {
			t.Errorf("%s: dependabot updates = %+v, want gomod only:\n%s", name, d.Updates, b)
		}
		if strings.Contains(string(b), "github-actions") {
			t.Errorf("%s: dependabot.yml mentions github-actions:\n%s", name, b)
		}
		m, ok := checkHeader(b)
		if want := o.Workflows(); m != want || ok != want {
			t.Errorf("%s: dependabot.yml checkHeader = (%v, %v), want managed = %v", name, m, ok, want)
		}
	}
}

// A public-scope config repo runs its CI on GitHub-hosted runners only:
// init refuses another runner
// before it writes or resolves anything; a runner is refused outside user
// git and org git (org: not in scope public), and one that is not a plain
// label is refused everywhere.
func TestInit_RefusesSelfHostedRunnerInPublicScope(t *testing.T) {
	useFakeGo(t)
	for name, tc := range map[string]struct {
		o    InitOptions
		want string
	}{
		"public scale set":    {func() InitOptions { o := gitOpts("public"); o.Runner = testRunner; return o }(), "GitHub-hosted"},
		"self-hosted":         {func() InitOptions { o := gitOpts("private"); o.Runner = "Self-Hosted"; return o }(), "self-hosted"},
		"not a label":         {func() InitOptions { o := gitOpts("private"); o.Runner = "a: b"; return o }(), "runner"},
		"org s3":              {func() InitOptions { o := opts("org"); o.Runner = "ubuntu-latest"; return o }(), "--runner"},
		"user s3":             {func() InitOptions { o := opts("user"); o.Runner = "ubuntu-latest"; return o }(), "--runner"},
		"org git public":      {func() InitOptions { o := orgGitOpts("ubuntu-latest"); o.Visibility = "public"; return o }(), "--runner"},
		"org git self-hosted": {orgGitOpts("self-hosted"), "self-hosted"},
	} {
		resolved := false
		tc.o.ResolveSHA = func(string) (string, error) { resolved = true; return placeholderSHA, nil }
		dir := filepath.Join(t.TempDir(), "c")
		err := Init(dir, tc.o)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one naming %q", name, err, tc.want)
		}
		if resolved {
			t.Errorf("%s: the engine SHA was resolved before the refusal", name)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s: refused init created %s", name, dir)
		}
	}
}

// Init resolves the engine commit only when it renders callers, with the
// version it pins, and before it runs or writes anything: a failed
// resolution leaves no directory behind.
func TestInit_ResolvesEngineSHAOnlyForCallers(t *testing.T) {
	useFakeGo(t)
	for name, tc := range map[string]struct {
		o    InitOptions
		want bool
	}{
		"user git": {gitOpts("public"), true},
		"user s3":  {opts("user"), false},
		"org s3":   {opts("org"), false},
		"org git":  {InitOptions{Owner: "acme-org", Kind: "org", State: "git", EngineVersion: "v0.1.0"}, false},
	} {
		var got []string
		tc.o.ResolveSHA = func(v string) (string, error) { got = append(got, v); return placeholderSHA, nil }
		if err := Init(filepath.Join(t.TempDir(), "c"), tc.o); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if (len(got) == 1 && got[0] == "v0.1.0") != tc.want || len(got) > 1 {
			t.Errorf("%s: resolved %v, want a call for v0.1.0 = %v", name, got, tc.want)
		}
	}
	o := gitOpts("private")
	o.ResolveSHA = func(string) (string, error) { return "", errors.New("refusing to guess") }
	log := useFakeGo(t)
	dir := filepath.Join(t.TempDir(), "c")
	if err := Init(dir, o); err == nil || !strings.Contains(err.Error(), "refusing to guess") {
		t.Errorf("failed resolution: err = %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("failed resolution created %s", dir)
	}
	if b, _ := os.ReadFile(log); len(b) > 0 {
		t.Errorf("failed resolution ran go:\n%s", b)
	}
}

// The private-scope user config repo in git mode, with a runner scale set,
// as a golden tree (go test -update rewrites it).
func TestInitScaffold_UserGitPrivate(t *testing.T) {
	o := gitOpts("private")
	o.Runner = testRunner
	got := scaffoldedWith(t, o)
	compareTree(t, got, filepath.Join("testdata", "init_user_git_private"))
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

func testCollaboratorPreflight(t *testing.T, w workflow) {
	script, env := stepRun(t, w, "preflight", "No collaborators besides the owner")
	if strings.Contains(script, "${{") {
		t.Fatalf("preflight script interpolates an expression; it must read env only:\n%s", script)
	}
	// The workflow's own token: "List repository collaborators" needs only
	// Metadata read for an installation access token, which GITHUB_TOKEN is,
	// so the read PAT need not select the config repo for this check.
	if env["GITHUB_TOKEN"] != "${{ github.token }}" {
		t.Errorf("preflight token = %q, want github.token", env["GITHUB_TOKEN"])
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

// orgGitOpts is an org config repo in state git, scope all, with runner as
// --runner ("" for none).
func orgGitOpts(runner string) InitOptions {
	return InitOptions{Owner: "acme-org", Kind: "org", State: "git", EngineVersion: "v0.1.0", Runner: runner, ResolveSHA: fakeResolveSHA}
}

// Workflows are written for kind user with state git (all three callers in
// every scope since v0.5.0), and for kind org with state git when --runner
// names a runner (all three callers since v0.5.0). An org in state git
// without a runner is told how to add the callers; an org in state s3 that
// it runs locally only.
func TestInit_WorkflowsWhere(t *testing.T) {
	orgPublic := orgGitOpts("")
	orgPublic.Visibility = "public"
	orgPrivate := orgGitOpts(testRunner)
	orgPrivate.Visibility = "private"
	for name, tc := range map[string]struct {
		o                 InitOptions
		ci, rotate, adopt bool
		wantNote          string
	}{
		"user git":               {o: gitOpts("all"), ci: true, rotate: true, adopt: true},
		"user git public":        {o: gitOpts("public"), ci: true, rotate: true, adopt: true},
		"user s3":                {o: opts("user")},
		"org s3":                 {o: opts("org"), wantNote: "runs locally only"},
		"org git":                {o: orgGitOpts(""), wantNote: "set ci.runner"},
		"org git runner":         {o: orgGitOpts(testRunner), ci: true, rotate: true, adopt: true},
		"org git runner private": {o: orgPrivate, ci: true, rotate: true, adopt: true},
		"org git public":         {o: orgPublic, wantNote: "private or all"},
	} {
		got := scaffoldedWith(t, tc.o)
		for p, want := range map[string]bool{ciWorkflow: tc.ci, rotateWorkflow: tc.rotate, adoptWorkflow: tc.adopt} {
			if _, ok := got[p]; ok != want {
				t.Errorf("%s: %s written = %v, want %v", name, p, ok, want)
			}
		}
		notes := strings.Join(Notes(tc.o), "\n")
		for _, n := range []string{"runs locally only", "set ci.runner", "private or all", "not built yet"} {
			if strings.Contains(notes, n) != (n == tc.wantNote) {
				t.Errorf("%s: notes %q (want %q)", name, notes, tc.wantNote)
			}
		}
	}
	want := "note: no --runner, so no CI workflows were written; to add them, set ci.runner in github-yaml.yaml and run go tool github-yaml upgrade (README \"CI\")"
	if n := Notes(orgGitOpts("")); len(n) != 1 || n[0] != want {
		t.Errorf("org git notes = %q, want %q", n, want)
	}
	want = "note: CI workflows for an organization need --state git; this config repo runs locally only (README \"CI\")"
	if n := Notes(opts("org")); len(n) != 1 || n[0] != want {
		t.Errorf("org s3 notes = %q, want %q", n, want)
	}
}

// --runner only where callers are rendered.
func TestInit_RunnerRefusedWithoutCI(t *testing.T) {
	useFakeGo(t)
	userS3 := opts("user")
	userS3.Runner = testRunner
	orgS3 := opts("org")
	orgS3.Runner = testRunner
	orgPublic := orgGitOpts(testRunner)
	orgPublic.Visibility = "public"
	for name, o := range map[string]InitOptions{"user s3": userS3, "org s3": orgS3, "org git public": orgPublic} {
		err := Init(filepath.Join(t.TempDir(), "x"), o)
		if err == nil || !strings.Contains(err.Error(), "--kind org with --state git outside --visibility public") {
			t.Errorf("%s: err = %v, want the --runner refusal", name, err)
		}
	}
}

// orgCallers renders an org config repo in state git with a runner and
// returns its caller workflows, parsed and raw, keyed by path.
func orgCallers(t *testing.T) (map[string]workflow, map[string][]byte) {
	t.Helper()
	got := scaffoldedWith(t, orgGitOpts(testRunner))
	ws := map[string]workflow{}
	raw := map[string][]byte{}
	for p, b := range got {
		if strings.HasPrefix(p, ".github/workflows/") {
			ws[p] = parseWorkflow(t, b)
			raw[p] = b
		}
	}
	return ws, raw
}

// The org callers (v0.5.0: all three): kind org, the org secrets and the
// state keys each callee needs, none of the user tokens and no state
// repository.
func TestCallers_OrgShape(t *testing.T) {
	ws, raw := orgCallers(t)
	if got := keysOf(ws); !slices.Equal(got, []string{adoptWorkflow, ciWorkflow, rotateWorkflow}) {
		t.Fatalf("org workflows %v, want %s, %s and %s", got, ciWorkflow, adoptWorkflow, rotateWorkflow)
	}
	for _, tc := range []struct {
		path    string
		with    map[string]any
		secrets []string
		perm    map[string]any
	}{
		{
			path: ciWorkflow,
			with: map[string]any{"runner": testRunner, "scope": "all", "kind": "org", "approve_digest": "${{ inputs.approve_digest || '' }}"},
			secrets: []string{"GHYAML_BILLING_EMAIL", "GHYAML_READ_APP_CLIENT_ID", "GHYAML_READ_APP_KEY",
				"GHYAML_STATE_KEY", "GHYAML_WRITE_APP_CLIENT_ID", "GHYAML_WRITE_APP_KEY"},
			perm: map[string]any{"contents": "read"},
		},
		{
			path:    adoptWorkflow,
			with:    map[string]any{"runner": testRunner, "scope": "all", "repos": "${{ inputs.repos }}", "kind": "org"},
			secrets: []string{"GHYAML_BILLING_EMAIL", "GHYAML_READ_APP_CLIENT_ID", "GHYAML_READ_APP_KEY", "GHYAML_STATE_KEY"},
			perm:    map[string]any{"contents": "write", "pull-requests": "write"},
		},
		{
			path: rotateWorkflow,
			with: map[string]any{"runner": testRunner, "scope": "all", "purge_history": "${{ inputs.purge_history }}", "kind": "org"},
			secrets: []string{"GHYAML_READ_APP_CLIENT_ID", "GHYAML_READ_APP_KEY", "GHYAML_STATE_KEY", "GHYAML_STATE_KEY_NEXT",
				"GHYAML_WRITE_APP_CLIENT_ID", "GHYAML_WRITE_APP_KEY"},
			perm: map[string]any{"contents": "read"},
		},
	} {
		w := ws[tc.path]
		if len(w.Jobs) != 1 {
			t.Errorf("org %s: %d jobs, want one", tc.path, len(w.Jobs))
		}
		for jn, job := range w.Jobs {
			if fmt.Sprint(job.With) != fmt.Sprint(tc.with) {
				t.Errorf("org %s job %s with = %v, want %v", tc.path, jn, job.With, tc.with)
			}
			sec, _ := job.Secrets.(map[string]any)
			if got := slices.Sorted(maps.Keys(sec)); !slices.Equal(got, tc.secrets) {
				t.Errorf("org %s job %s secrets = %v, want %v", tc.path, jn, got, tc.secrets)
			}
			for k, v := range sec {
				if v != "${{ secrets."+k+" }}" {
					t.Errorf("org %s job %s passes %s as %v, want the repository secret of that name", tc.path, jn, k, v)
				}
			}
			perm, _ := job.Permissions.(map[string]any)
			if fmt.Sprint(perm) != fmt.Sprint(tc.perm) {
				t.Errorf("org %s job %s permissions = %v, want %v", tc.path, jn, job.Permissions, tc.perm)
			}
		}
		// No user token, no state repository, no S3, and not the v0.4.0
		// App ID names (nor in the comments): the engine reads the App's
		// client ID.
		for _, n := range []string{"GHYAML_READ_TOKEN", "GHYAML_WRITE_TOKEN", "GHYAML_STATE_REPO", "GHYAML_S3_", "AWS_", "_APP_ID"} {
			if strings.Contains(string(raw[tc.path]), n) {
				t.Errorf("org %s names %s", tc.path, n)
			}
		}
		if first, _, _ := strings.Cut(string(raw[tc.path]), "\n"); !strings.HasPrefix(first, headerPrefix+"v0.1.0 (render sha256:") {
			t.Errorf("org %s line 1 = %q, want the managed header", tc.path, first)
		}
		if m, ok := checkHeader(raw[tc.path]); !m || !ok {
			t.Errorf("org %s: checkHeader = (%v, %v)", tc.path, m, ok)
		}
	}
}

// The org README's CI section names what the owner sets up; without a
// runner, it says how to turn CI on; in state s3, that CI needs state git.
func TestReadme_OrgCISection(t *testing.T) {
	ci, ok := section(string(scaffoldedWith(t, orgGitOpts(testRunner))["README.md"]), "CI")
	if !ok {
		t.Fatal("org CI README: no ### CI")
	}
	ci = strings.Join(strings.Fields(ci), " ")
	for _, w := range []string{
		"GHYAML_READ_APP_CLIENT_ID", "GHYAML_READ_APP_KEY", "GHYAML_WRITE_APP_CLIENT_ID", "GHYAML_WRITE_APP_KEY",
		"GHYAML_STATE_KEY", "GHYAML_BILLING_EMAIL", "Client ID",
		"environment `apply`", "organization owners", "1 hour", "`tfstate`", "Contents: read and write",
		"https://github.com/TohaUA/github-yaml/blob/v0.1.0/docs/ci.md",
	} {
		if !strings.Contains(ci, w) {
			t.Errorf("org CI section lacks %q:\n%s", w, ci)
		}
	}
	for _, w := range []string{"GHYAML_S3_", "AWS_", "S3", "not built yet", "GHYAML_READ_APP_ID", "GHYAML_WRITE_APP_ID",
		"no rotation or adoption workflow", "There is no rotation"} {
		if strings.Contains(ci, w) {
			t.Errorf("org CI section names %q:\n%s", w, ci)
		}
	}
	// v0.5.0: the adopt and rotate callers, and how an organization owner
	// starts the CI of the pull request adopt opens as github-actions[bot].
	for _, w := range []string{"`adopt.yml`", "`rotate-state-key.yml`", "Approve workflows to run", "`github-actions[bot]`"} {
		if !strings.Contains(ci, w) {
			t.Errorf("org CI section lacks %q:\n%s", w, ci)
		}
	}
	plain, ok := section(string(scaffoldedWith(t, orgGitOpts(""))["README.md"]), "CI")
	if !ok {
		t.Fatal("org README: no ### CI")
	}
	plain = strings.Join(strings.Fields(plain), " ")
	for _, w := range []string{"ci.runner", "upgrade"} {
		if !strings.Contains(plain, w) {
			t.Errorf("org (no runner) CI section lacks %q:\n%s", w, plain)
		}
	}
	if strings.Contains(plain, "not built yet") {
		t.Errorf("org (no runner) CI section says not built yet:\n%s", plain)
	}
	s3, ok := section(string(scaffoldedWith(t, opts("org"))["README.md"]), "CI")
	if !ok {
		t.Fatal("org s3 README: no ### CI")
	}
	s3 = strings.Join(strings.Fields(s3), " ")
	if !strings.Contains(s3, "runs locally") || !strings.Contains(s3, "`state.mode: git`") || strings.Contains(s3, "not built yet") {
		t.Errorf("org s3 CI section:\n%s", s3)
	}
}

// v0.5.0: a public-scope user config repo adopts in CI too. Its README
// names adopt.yml in the file table and the CI section, says the unsupported
// baseline stays in the state repository GHYAML_STATE_REPO names, and that
// the read PAT pushes it there, so its selection needs the state repository
// with Contents read and write.
func TestReadme_PublicCIAdoption(t *testing.T) {
	readme := string(scaffoldedWith(t, gitOpts("public"))["README.md"])
	flat := strings.Join(strings.Fields(readme), " ")
	if !strings.Contains(flat, "`github-as-code.yml` (plan and apply), `rotate-state-key.yml` and `adopt.yml`: callers") {
		t.Errorf("public README file table does not list adopt.yml:\n%s", readme)
	}
	ci, ok := section(readme, "CI")
	if !ok {
		t.Fatal("public README: no ### CI")
	}
	ci = strings.Join(strings.Fields(ci), " ")
	for _, w := range []string{
		"- **Adopt**: `adopt.yml`",
		"`GHYAML_STATE_REPO`",
		"`unsupported.txt` in the state repository",
		"`state push --baseline-only`",
		"Contents read and write on the state repository",
		"Approve workflows to run",
		"Allow GitHub Actions to create and approve pull requests",
	} {
		if !strings.Contains(ci, w) {
			t.Errorf("public CI section lacks %q:\n%s", w, ci)
		}
	}
	// The private README keeps its own adopt text, with no state repository.
	priv, _ := section(string(scaffoldedWith(t, gitOpts("private"))["README.md"]), "CI")
	priv = strings.Join(strings.Fields(priv), " ")
	for _, w := range []string{"state push --baseline-only", "GHYAML_STATE_REPO", "on the state repository"} {
		if strings.Contains(priv, w) {
			t.Errorf("private CI section names %q:\n%s", w, priv)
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

// An org's op.env in state git names the App, the billing email and the
// state key, and no S3 key: the state branch is cloned and pushed with the
// operator's gh token, which the Taskfile passes, so op.env holds no
// GITHUB_TOKEN.
func TestInit_OpEnvOrgGit(t *testing.T) {
	for _, runner := range []string{"", testRunner} {
		env := string(scaffoldedWith(t, orgGitOpts(runner))["op.env"])
		for _, w := range []string{
			"\n# GITHUB_APP_ID=op://<vault>/<item>/<field>\n", "\n# GITHUB_APP_INSTALLATION_ID=op://<vault>/<item>/<field>\n",
			"\n# GITHUB_APP_PEM_FILE=op://<vault>/<item>/<field>\n", "\n# TF_VAR_billing_email=op://<vault>/<item>/<field>\n",
			"\n# GITHUB_YAML_STATE_KEY=op://<vault>/<item>/<field>\n",
			"gh token",
		} {
			if !strings.Contains(env, w) {
				t.Errorf("runner %q: org git op.env lacks %q:\n%s", runner, w, env)
			}
		}
		for _, w := range []string{"AWS_", "GITHUB_TOKEN=", "S3"} {
			if strings.Contains(env, w) {
				t.Errorf("runner %q: org git op.env has %q:\n%s", runner, w, env)
			}
		}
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
	// Org CI exists in state git: without a runner, the section says how to
	// turn it on.
	ci, ok := section(org, "CI")
	if !ok || !strings.Contains(ci, "set\n`ci.runner`") || !strings.Contains(ci, "go tool github-yaml upgrade") || strings.Contains(ci, "not built yet") {
		t.Errorf("org git README CI section does not say how to add the callers:\n%s", ci)
	}
}

// The public-scope user config repo in git mode, the shape a public config
// repo starts from, as a golden tree (go test -update rewrites it).
func TestInitScaffold_UserGitPublic(t *testing.T) {
	got := scaffoldedWith(t, gitOpts("public"))
	// v0.5.0: CI adoption in scope public.
	for _, p := range callerFiles {
		if _, ok := got[p]; !ok {
			t.Errorf("public user git repo lacks %s", p)
		}
	}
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

// An org config repo in state git: op.env holds only the App, so every
// command that opens the state branch (plan, plan-all, refresh, forget,
// untaint, apply, apply-all, rekey, state push, rename; export too in scope public,
// inside op run without the state keys) gets the operator's gh token as
// GITHUB_TOKEN, the token git clones and pushes with, and no GH_TOKEN; the
// other GitHub readers keep it as GH_TOKEN. No line falls back to a token
// from the shell. The lines are run, with fake gh, op and go. A line whose
// subcommand the test does not classify fails it: only validate and upgrade
// are exempt, since neither opens state (validate reads the YAML files only;
// upgrade rewrites scaffolded files from the engine's templates), and so are
// the non-CLI lines of task upgrade (go get, go mod tidy).
func TestInit_OrgGitTaskfileTokens(t *testing.T) {
	bin := t.TempDir()
	for name, body := range map[string]string{
		"gh": "#!/bin/sh\n[ \"$*\" = 'auth token' ] && [ -z \"$GITHUB_TOKEN\" ] && echo gh-token\n",
		"op": "#!/bin/sh\n[ \"$1\" = run ] || exit 9\nf=${2#--env-file=}\n[ \"$3\" = -- ] || exit 9\nshift 3\n" +
			"while IFS='=' read -r k v; do case $k in ''|'#'*) ;; *) export \"$k=resolved:$v\" ;; esac; done < \"$f\"\nexec \"$@\"\n",
		"go":     "#!/bin/sh\necho \"GH_TOKEN=[$GH_TOKEN]\"\necho \"GITHUB_TOKEN=[$GITHUB_TOKEN]\"\necho \"GITHUB_YAML_STATE_KEY=${GITHUB_YAML_STATE_KEY-unset}\"\n",
		"afplay": "#!/bin/sh\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, vis := range []string{"all", "public"} {
		o := orgGitOpts("")
		o.Visibility = vis
		files := scaffoldedWith(t, o)
		tf := parseTaskfile(t, files["Taskfile.yml"])
		dir := t.TempDir()
		opEnv := "GITHUB_APP_ID=op://v/app/id\nGITHUB_YAML_STATE_KEY=op://v/key/current\nGITHUB_YAML_STATE_REPO=op://v/state/repo\n"
		if err := os.WriteFile(filepath.Join(dir, "op.env"), []byte(opEnv), 0o600); err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for name, task := range tf.Tasks {
			for _, line := range task.Cmds {
				sub := subcommandOf(line)
				var want string
				switch sub {
				case "plan", "plan-all", "refresh", "forget", "untaint", "apply", "apply-all", "rekey", "state", "rename":
					want = "GH_TOKEN=[]\nGITHUB_TOKEN=[gh-token]\n"
				case "export":
					want = "GH_TOKEN=[gh-token]\nGITHUB_TOKEN=[]\n"
					if vis == "public" {
						want = "GH_TOKEN=[]\nGITHUB_TOKEN=[gh-token]\nGITHUB_YAML_STATE_KEY=unset\n"
					}
				case "unmanaged", "new", "label-rename":
					want = "GH_TOKEN=[gh-token]\nGITHUB_TOKEN=[]\n"
				case "validate", "upgrade":
					continue
				case "":
					if strings.Contains(line, "github-yaml ") && !strings.HasPrefix(line, "go get -tool ") {
						t.Errorf("%s task %s: %q runs the CLI in a form the test cannot classify", vis, name, line)
					}
					continue
				default:
					t.Errorf("%s task %s: %q runs %s, which this test does not classify; add it to the state-opening case or justify an exemption", vis, name, line, sub)
					continue
				}
				seen[sub] = true
				cmd := exec.Command("bash", "-c", strings.ReplaceAll(line, args, "--repo r"))
				cmd.Dir = dir
				cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "GITHUB_TOKEN=shell-token", "GH_TOKEN=shell-gh", "GITHUB_YAML_SOUND=0"}
				out, err := cmd.CombinedOutput()
				if err != nil || !strings.HasPrefix(string(out), want) {
					t.Errorf("%s task %s: %q: err %v, output:\n%s\nwant prefix:\n%s", vis, name, line, err, out, want)
				}
			}
		}
		for _, sub := range []string{"plan", "plan-all", "refresh", "forget", "untaint", "apply", "apply-all", "rekey", "state", "rename", "export"} {
			if !seen[sub] {
				t.Errorf("%s: no Taskfile line runs %s", vis, sub)
			}
		}
		readme := strings.Join(strings.Fields(string(files["README.md"])), " ")
		for _, w := range []string{
			"`plan`, `plan-all`, `refresh`, `forget`, `untaint`, `apply`, `apply-all`, `rekey`, `state push` and `rename` get the `gh` token as `GITHUB_TOKEN`",
			"git clones and pushes the state branch with it",
		} {
			if !strings.Contains(readme, w) {
				t.Errorf("%s: README lacks %q", vis, w)
			}
		}
		if strings.Contains(readme, "not built yet") {
			t.Errorf("%s: README says not built yet", vis)
		}
		tfText := string(files["Taskfile.yml"])
		if !strings.Contains(tfText, "# plan, plan-all, refresh, forget, untaint, apply, apply-all, rekey,\n# state-push and rename get the gh token as GITHUB_TOKEN") || !strings.Contains(tfText, "# validate and upgrade never take it.") || strings.Contains(tfText, "not built yet") {
			t.Errorf("%s: Taskfile comment does not say the gh token is GITHUB_TOKEN for the state commands:\n%s", vis, tfText)
		}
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

// The v0.3.0 README (git user config repos): the CI section points at the
// engine's docs/ci.md at the pinned release and at ci.runner; PAT rotation
// says CI adopt runs export with the read PAT; apply-review keeps Prevent
// self-review off (an owner-only repository would deadlock otherwise).
func TestReadme_CIReusableWorkflows(t *testing.T) {
	for _, vis := range []string{"private", "public"} {
		readme := string(scaffoldedWith(t, gitOpts(vis))["README.md"])
		ci, ok := section(readme, "CI")
		if !ok {
			t.Fatalf("%s: no ### CI", vis)
		}
		ci = strings.Join(strings.Fields(ci), " ")
		for _, w := range []string{
			"https://github.com/TohaUA/github-yaml/blob/v0.1.0/docs/ci.md",
			"on the runner in `ci.runner`",
			"approve_digest",
		} {
			if !strings.Contains(ci, w) {
				t.Errorf("%s CI section lacks %q", vis, w)
			}
		}
		if strings.Contains(ci, "apply_unsafe") {
			t.Errorf("%s CI section still names apply_unsafe", vis)
		}
		pat, _ := section(readme, "PAT rotation")
		if strings.Contains(pat, "no CI job runs `export`") {
			t.Errorf("%s PAT rotation keeps the pre-v0.3.0 export sentence", vis)
		}
		if want := "Neither PAT needs Secrets or Webhooks: the CI adopt job runs `export` with the READ PAT, and what that token cannot read is recorded as `unreadable`, never as a change."; vis == "private" && !strings.Contains(strings.Join(strings.Fields(pat), " "), want) {
			t.Errorf("%s PAT rotation lacks %q", vis, want)
		}
		if flat := strings.Join(strings.Fields(readme), " "); !strings.Contains(flat, "Prevent self-review") || !strings.Contains(flat, "leave it off") {
			t.Errorf("%s README does not say to leave Prevent self-review off", vis)
		}
	}
}

// yamlLikeRunners are labels ValidRunner accepts that a plain YAML scalar
// would not carry as that string: numbers, booleans, null, the YAML 1.1
// words, a timestamp.
var yamlLikeRunners = []string{"123", "-1", "1e3", "1.5", ".5", "0x1F", "017", "1_000", "true", "True", "null", "NULL", "on", "Off", "yEs", "n", "2026-11-30", "-", "_"}

// checkRunnerReadBack fails unless the config repo at dir (written for
// engine version) carries runner as that very string everywhere it is
// written: ci.runner as config.Load and validate read it, and with.runner
// of every caller job.
func checkRunnerReadBack(t *testing.T, dir, version, runner string) {
	t.Helper()
	c, err := config.Load(dir)
	if err != nil {
		t.Fatalf("runner %q: %v", runner, err)
	}
	if c.CI.Runner != runner {
		t.Errorf("runner %q: ci.runner reads back as %q", runner, c.CI.Runner)
	}
	probs, err := validate.TreeOptions(dir, githubyaml.FS, validate.Options{RunningVersion: version, Scope: "private"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range probs {
		t.Errorf("runner %q: validate: %s", runner, p)
	}
	for _, p := range []string{ciWorkflow, rotateWorkflow, adoptWorkflow} {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		var w workflow
		if err := yaml.Unmarshal(b, &w); err != nil {
			t.Fatalf("runner %q: %s: %v", runner, p, err)
		}
		if len(w.Jobs) == 0 {
			t.Fatalf("%s has no job", p)
		}
		for jn, job := range w.Jobs {
			if got, ok := job.With["runner"].(string); !ok || got != runner {
				t.Errorf("runner %q: %s job %s with.runner reads back as %#v", runner, p, jn, job.With["runner"])
			}
		}
	}
}

// init --runner with a label YAML would read as a number, a boolean or null:
// github-yaml.yaml and the callers quote it, so every reader gets the label.
func TestInit_RunnerThatLooksLikeAnotherYAMLType(t *testing.T) {
	useFakeGo(t)
	for _, runner := range yamlLikeRunners {
		dir := filepath.Join(t.TempDir(), "github-config")
		o := gitOpts("private")
		o.Runner = runner
		if err := Init(dir, o); err != nil {
			t.Fatalf("runner %q: Init: %v", runner, err)
		}
		checkRunnerReadBack(t, dir, "v0.1.0", runner)
	}
}

// A plain label is written as it is, without quotes.
func TestInit_PlainRunnerStaysUnquoted(t *testing.T) {
	for _, runner := range []string{"ubuntu-latest", "ubuntu-24.04", testRunner, "Null-set", "e3"} {
		got := scaffoldedWith(t, func() InitOptions { o := gitOpts("private"); o.Runner = runner; return o }())
		if !strings.Contains(string(got[config.FileName]), "\n  runner: "+runner+"\n") {
			t.Errorf("runner %q: github-yaml.yaml:\n%s", runner, got[config.FileName])
		}
		for _, p := range []string{ciWorkflow, rotateWorkflow, adoptWorkflow} {
			if !strings.Contains(string(got[p]), "\n      runner: "+runner+"\n") {
				t.Errorf("runner %q: %s:\n%s", runner, p, got[p])
			}
		}
	}
}

// unsafeCaller renders o with Unsafe set and returns the plan-apply
// caller, parsed and raw, and the rendered github-yaml.yaml.
func unsafeCaller(t *testing.T, o InitOptions, unsafe string) (workflow, []byte, []byte) {
	t.Helper()
	o.Unsafe = unsafe
	got := scaffoldedWith(t, o)
	b, ok := got[ciWorkflow]
	if !ok {
		t.Fatalf("no %s", ciWorkflow)
	}
	return parseWorkflow(t, b), b, got[config.FileName]
}

// ci.unsafe auto is rendered into the plan-apply caller as with.unsafe:
// auto (an input ghyaml-plan-apply.yml declares) and into github-yaml.yaml,
// so validate --ci-unsafe passes. Hold, or no value, renders exactly the
// caller of a config without ci.unsafe: no unsafe input, the same bytes.
func TestCallers_UnsafeAuto(t *testing.T) {
	declared, _ := engineWorkflow(t, planApplyFile).w.On["workflow_call"].(map[string]any)["inputs"].(map[string]any)
	if _, ok := declared["unsafe"]; !ok {
		t.Fatal("ghyaml-plan-apply.yml declares no unsafe input")
	}
	userPrivate := gitOpts("private")
	userPrivate.Runner = testRunner
	for name, o := range map[string]InitOptions{
		"user private": userPrivate,
		"user all":     gitOpts("all"),
		"user public":  gitOpts("public"),
		"org":          orgGitOpts(testRunner),
	} {
		_, base, baseCfg := unsafeCaller(t, o, "")
		w, hold, holdCfg := unsafeCaller(t, o, config.UnsafeHold)
		if string(hold) != string(base) || string(holdCfg) != string(baseCfg) {
			t.Errorf("%s: Unsafe hold renders another caller or config than no Unsafe:\n%s", name, hold)
		}
		for jn, job := range w.Jobs {
			if _, ok := job.With["unsafe"]; ok {
				t.Errorf("%s: hold caller job %s passes unsafe: %v", name, jn, job.With)
			}
		}
		if strings.Contains(string(hold), "unsafe:") {
			t.Errorf("%s: hold caller names unsafe:\n%s", name, hold)
		}
		if o.Visibility == config.ScopePublic {
			continue // auto is refused there: TestInit_UnsafeAutoRefusedInPublic
		}
		w, auto, autoCfg := unsafeCaller(t, o, config.UnsafeAuto)
		for jn, job := range w.Jobs {
			if job.With["unsafe"] != "auto" {
				t.Errorf("%s: auto caller job %s with = %v, want unsafe auto", name, jn, job.With)
			}
		}
		for _, s := range []string{"held run", "empty applies safe changes only"} {
			if strings.Contains(string(auto), s) {
				t.Errorf("%s: auto caller still says %q:\n%s", name, s, auto)
			}
		}
		if !strings.Contains(string(auto), "applies on merge") {
			t.Errorf("%s: auto caller does not say an unsafe plan applies on merge:\n%s", name, auto)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, config.FileName), autoCfg, 0o644); err != nil {
			t.Fatal(err)
		}
		if c, err := config.Load(dir); err != nil || c.Unsafe() != config.UnsafeAuto {
			t.Errorf("%s: rendered github-yaml.yaml: unsafe %q err %v\n%s", name, c.Unsafe(), err, autoCfg)
		}
	}
}

// Init checks Unsafe as config.Load checks ci.unsafe: hold or auto, and
// auto never in scope public.
func TestInit_UnsafeAutoRefusedInPublic(t *testing.T) {
	useFakeGo(t)
	for name, tc := range map[string]struct {
		vis, unsafe, want string
	}{
		"auto public": {"public", "auto", "unsafe auto is refused in --visibility public"},
		"bogus":       {"private", "always", "unsafe must be hold or auto"},
	} {
		o := gitOpts(tc.vis)
		o.Unsafe = tc.unsafe
		if err := Init(filepath.Join(t.TempDir(), "x"), o); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

// github-yaml.yaml says where ci.unsafe goes and what auto does, in every
// scope that may set it; a public-scope config, which may not, says
// nothing about it.
func TestInit_ConfigCommentsCIUnsafe(t *testing.T) {
	for name, o := range map[string]InitOptions{
		"user private": gitOpts("private"), "user all": gitOpts("all"), "user public": gitOpts("public"),
		"org runner": orgGitOpts(testRunner), "org no runner": orgGitOpts(""), "user s3": opts("user"),
	} {
		cfg := string(scaffoldedWith(t, o)[config.FileName])
		want := o.Workflows() && o.Visibility != config.ScopePublic
		if got := strings.Contains(cfg, "unsafe"); got != want {
			t.Errorf("%s: github-yaml.yaml mentions unsafe = %v, want %v:\n%s", name, got, want, cfg)
		}
		if want {
			for _, s := range []string{"# unsafe: hold", "auto", "upgrade"} {
				if !strings.Contains(cfg, s) {
					t.Errorf("%s: github-yaml.yaml lacks %q:\n%s", name, s, cfg)
				}
			}
		}
	}
}
