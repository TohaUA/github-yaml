package scaffold

import (
	"bytes"
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/validate"
	"gopkg.in/yaml.v3"
)

var update = flag.Bool("update", false, "rewrite golden trees")

// useFakeGo puts testdata/bin first on PATH and returns the argv log path.
func useFakeGo(t *testing.T) string {
	t.Helper()
	bin, err := filepath.Abs("testdata/bin")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	log := filepath.Join(t.TempDir(), "go.log")
	t.Setenv("FAKE_GO_LOG", log)
	return log
}

func opts(kind string) InitOptions {
	owner := "acme-org"
	if kind == "user" {
		owner = "jdoe"
	}
	return InitOptions{
		Owner:         owner,
		Kind:          kind,
		State:         "s3",
		Bucket:        "state",
		Endpoint:      "https://s3.example.test",
		Region:        "main",
		KeyPrefix:     "github/" + owner,
		EngineVersion: "v0.1.0",
		ResolveSHA:    fakeResolveSHA,
	}
}

// tree reads every file under dir except go.sum, keyed by slash path.
func tree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if rel == "go.sum" {
			return nil
		}
		b, err := os.ReadFile(p)
		out[rel] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func compareTree(t *testing.T, got map[string][]byte, goldenDir string) {
	t.Helper()
	if *update {
		_ = os.RemoveAll(goldenDir)
		for p, b := range got {
			full := filepath.Join(goldenDir, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	want := tree(t, goldenDir)
	for p, b := range want {
		g, ok := got[p]
		if !ok {
			t.Errorf("missing file %s", p)
			continue
		}
		if !bytes.Equal(g, b) {
			t.Errorf("%s differs\n--- got ---\n%s\n--- want ---\n%s", p, g, b)
		}
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("unexpected file %s", p)
		}
	}
}

func checkInit(t *testing.T, kind string) map[string][]byte {
	t.Helper()
	return checkInitWith(t, opts(kind), "init_"+kind)
}

// checkInitWith runs Init with o and compares the tree with
// testdata/<golden>.
func checkInitWith(t *testing.T, o InitOptions, golden string) map[string][]byte {
	t.Helper()
	log := useFakeGo(t)
	dir := filepath.Join(t.TempDir(), "github-config")
	if err := Init(dir, o); err != nil {
		t.Fatalf("Init: %v", err)
	}
	got := tree(t, dir)
	compareTree(t, got, filepath.Join("testdata", golden))
	// Import IDs are resolved at plan time into the git-ignored .plans/;
	// a config repo never holds imports/.
	if _, err := os.Stat(filepath.Join(dir, "imports")); !os.IsNotExist(err) {
		t.Errorf("init created imports/: %v", err)
	}

	calls, _ := os.ReadFile(log)
	wantCalls := "mod init github.com/" + o.Owner + "/github-config\n" +
		"get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@v0.1.0\n"
	if string(calls) != wantCalls {
		t.Errorf("go calls:\n%s\nwant:\n%s", calls, wantCalls)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.sum")); err != nil {
		t.Errorf("go.sum not produced by go get: %v", err)
	}
	if !strings.Contains(string(got["go.mod"]), "\ntool github.com/TohaUA/github-yaml/cmd/github-yaml\n") {
		t.Errorf("go.mod lacks the tool line:\n%s", got["go.mod"])
	}
	for i, line := range strings.Split(strings.TrimRight(string(got["op.env"]), "\n"), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			t.Errorf("op.env line %d is not a comment: %q", i+1, line)
		}
		if strings.Contains(line, "op://") && !strings.Contains(line, "op://<vault>/<item>/<field>") {
			t.Errorf("op.env line %d is not a placeholder: %q", i+1, line)
		}
	}
	if !strings.Contains(string(got[".github/dependabot.yml"]), "dependency-type: all") {
		t.Errorf("dependabot.yml lacks dependency-type: all:\n%s", got[".github/dependabot.yml"])
	}
	probs, err := validate.TreeOptions(dir, githubyaml.FS, validate.Options{RunningVersion: "v0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range probs {
		t.Errorf("validate: %s", p)
	}
	return got
}

func TestInitScaffold_User(t *testing.T) {
	got := checkInit(t, "user")
	env := string(got["op.env"])
	if !strings.Contains(env, "# GITHUB_TOKEN=op://<vault>/<item>/<field>") || strings.Contains(env, "GITHUB_APP_ID") {
		t.Errorf("user op.env:\n%s", env)
	}
	if _, ok := got["org/.gitkeep"]; ok {
		t.Error("user config repo has org/")
	}
}

func TestInitScaffold_Org(t *testing.T) {
	got := checkInit(t, "org")
	env := string(got["op.env"])
	for _, v := range []string{"GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE", "TF_VAR_billing_email", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		if !strings.Contains(env, "# "+v+"=op://<vault>/<item>/<field>") {
			t.Errorf("org op.env lacks %s:\n%s", v, env)
		}
	}
	if strings.Contains(env, "GITHUB_TOKEN") {
		t.Errorf("org op.env has GITHUB_TOKEN:\n%s", env)
	}
	if _, ok := got["org/.gitkeep"]; !ok {
		t.Error("org config repo lacks org/")
	}
}

// Kind org with state git and a runner: all three callers (adopt and rotate
// since v0.5.0), each with the managed header, a managed dependabot.yml, and
// ci.runner in github-yaml.yaml.
func TestInitScaffold_OrgCI(t *testing.T) {
	got := checkInitWith(t, orgGitOpts(testRunner), "init_org_git_ci")
	for _, p := range []string{ciWorkflow, rotateWorkflow, adoptWorkflow} {
		if _, ok := got[p]; !ok {
			t.Errorf("org CI repo lacks %s", p)
		} else if m, ok := checkHeader(got[p]); !m || !ok {
			t.Errorf("%s: checkHeader = (%v, %v), want managed and intact", p, m, ok)
		}
	}
	if m, ok := checkHeader(got[".github/dependabot.yml"]); !m || !ok {
		t.Errorf("dependabot.yml: checkHeader = (%v, %v), want managed and intact", m, ok)
	}
	if cfg := string(got["github-yaml.yaml"]); !strings.Contains(cfg, "\nci:\n  runner: example-runner-set\n  watch: []\n") {
		t.Errorf("github-yaml.yaml lacks the ci block:\n%s", cfg)
	}
}

func TestInitRefusesDevelVersion(t *testing.T) {
	useFakeGo(t)
	for _, v := range []string{"", "(devel)", "(unknown)", "main"} {
		o := opts("org")
		o.EngineVersion = v
		err := Init(filepath.Join(t.TempDir(), "x"), o)
		if err == nil || !strings.Contains(err.Error(), "--engine-version") {
			t.Errorf("version %q: err = %v, want a hint about --engine-version", v, err)
		}
	}
}

func TestInitRefusesExistingConfig(t *testing.T) {
	useFakeGo(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte("owner: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Init(dir, opts("org")); err == nil {
		t.Fatal("Init overwrote an existing config repo")
	}
}

func TestInitUsesInjectedRunner(t *testing.T) {
	var calls []string
	o := opts("user")
	o.Exec = func(dir, name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if args[0] == "mod" {
			return os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n"), 0o644)
		}
		return nil
	}
	if err := Init(filepath.Join(t.TempDir(), "c"), o); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "go mod init ") || !strings.HasPrefix(calls[1], "go get -tool ") {
		t.Errorf("calls = %q", calls)
	}
}

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(m.Run())
}

// The scaffolded Taskfile, as go-task reads it.
type taskfile struct {
	Env   map[string]string `yaml:"env"`
	Tasks map[string]struct {
		Cmds          []string `yaml:"cmds"`
		Preconditions []struct {
			Sh  string `yaml:"sh"`
			Msg string `yaml:"msg"`
		} `yaml:"preconditions"`
	} `yaml:"tasks"`
}

func parseTaskfile(t *testing.T, b []byte) taskfile {
	t.Helper()
	var tf taskfile
	if err := yaml.Unmarshal(b, &tf); err != nil {
		t.Fatalf("Taskfile.yml: %v\n%s", err, b)
	}
	return tf
}

func scaffolded(t *testing.T, kind string) map[string][]byte {
	t.Helper()
	useFakeGo(t)
	dir := filepath.Join(t.TempDir(), "github-config")
	if err := Init(dir, opts(kind)); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return tree(t, dir)
}

const (
	ghP  = "t=$(env -u GITHUB_TOKEN gh auth token) && GH_TOKEN=$t env -u GITHUB_TOKEN"
	noGH = "env -u GH_TOKEN"
	cli  = "go tool github-yaml"
	args = "{{.CLI_ARGS}}"
)

// wantTasks is the plan's Task 7 table with the token rule applied: P on
// every export, unmanaged and new line in both kinds, on plan, plan-all,
// refresh and forget lines in org kind only, never elsewhere. In user kind
// those four lines drop GH_TOKEN instead, so the CLI reads with the PAT.
func wantTasks(kind string) map[string][]string {
	p := ghP + " "
	o := noGH + " "
	if kind == "org" {
		o = p
	}
	w := map[string][]string{
		"validate":     {cli + " validate"},
		"plan":         {o + cli + " plan " + args},
		"apply":        {cli + " apply " + args},
		"plan-all":     {o + cli + " plan-all " + args},
		"apply-all":    {cli + " apply-all " + args},
		"forget":       {o + cli + " forget " + args},
		"untaint":      {o + cli + " untaint " + args},
		"export":       {p + cli + " export " + args},
		"unmanaged":    {p + cli + " unmanaged"},
		"refresh":      {o + cli + " refresh " + args},
		"rename":       {cli + " rename " + args},
		"label-rename": {p + cli + " label-rename " + args},
		"rekey":        {cli + " rekey " + args},
		"state-push":   {cli + " state push " + args},
		"upgrade": {
			"go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@" + args,
			"go mod tidy",
			cli + " upgrade",
			cli + " validate",
		},
		"adopt": {
			cli + " validate",
			p + cli + " export --missing",
			o + cli + " plan-all --require adopt-clean " + args,
		},
		"adopt-repo": {
			p + cli + " export --repo " + args,
			o + cli + " plan --repo " + args + " --require adopt-clean",
		},
		"new-repo": {
			p + cli + " new --repo " + args,
			o + cli + " plan --repo " + args + " --require creates-repo",
		},
		"verify": {
			p + cli + " unmanaged",
			o + cli + " plan-all --require no-changes " + args,
			p + cli + " export --check-unsupported",
		},
		"adopt-roundtrip": {p + cli + " export --check"},
		"accept": {
			p + cli + " export --repo " + args,
			o + cli + " plan --repo " + args + " --require adopt-clean",
		},
	}
	if kind == "org" {
		w["adopt-repo"] = append(w["adopt-repo"], p+cli+" plan --org --require no-changes")
		w["accept-org"] = []string{
			p + cli + " export --org",
			p + cli + " plan --org --require adopt-clean",
		}
	}
	return w
}

// Every task's command lines, in order, are the table's, and the set of
// tasks is exactly the table's for that kind.
func TestTaskfileComposition(t *testing.T) {
	for _, kind := range []string{"user", "org"} {
		tf := parseTaskfile(t, scaffolded(t, kind)["Taskfile.yml"])
		want := wantTasks(kind)
		for name, lines := range want {
			task, ok := tf.Tasks[name]
			if !ok {
				t.Errorf("%s: task %s missing", kind, name)
				continue
			}
			if strings.Join(task.Cmds, "\n") != strings.Join(lines, "\n") {
				t.Errorf("%s task %s cmds:\n%s\nwant:\n%s", kind, name, strings.Join(task.Cmds, "\n"), strings.Join(lines, "\n"))
			}
		}
		for name := range tf.Tasks {
			if _, ok := want[name]; !ok {
				t.Errorf("%s: unexpected task %s", kind, name)
			}
		}
		if tf.Env["GITHUB_YAML_SOUND"] != "1" {
			t.Errorf("%s: env GITHUB_YAML_SOUND = %q, want 1", kind, tf.Env["GITHUB_YAML_SOUND"])
		}
	}
}

// The README's task table has a row for untaint in each kind and state
// mode, and in state mode git a row for every task the Taskfile defines (in
// s3 mode it leaves out the git-only rekey and state-push).
func TestReadmeTaskTableListsEveryTask(t *testing.T) {
	for name, o := range map[string]InitOptions{"user": opts("user"), "org": opts("org"), "user git": gitOpts("private"), "org git": orgGitOpts("")} {
		files := scaffoldedWith(t, o)
		tf := parseTaskfile(t, files["Taskfile.yml"])
		readme := string(files["README.md"])
		for task := range tf.Tasks {
			if o.State != "git" {
				continue
			}
			if !strings.Contains(readme, "\n| `task "+task+"`") && !strings.Contains(readme, "\n| `task "+task+" ") {
				t.Errorf("%s: README task table has no row for task %s", name, task)
			}
		}
		if !strings.Contains(readme, "\n| `task untaint -- --repo R` | `untaint` | 1 |\n") {
			t.Errorf("%s: README lacks the untaint row", name)
		}
	}
}

// An org's op.env has only the GitHub App, so the GitHub reads the CLI makes
// itself (preflight, import resolution, forget's checks, export, unmanaged,
// new) need the operator's gh token. A user's plan keeps the PAT from op.env,
// so preflight and import resolution use the token Terraform uses. The rule
// is checked per command line, derived from the subcommand, independently of
// the table in wantTasks.
func TestTaskfileTokens(t *testing.T) {
	for _, kind := range []string{"user", "org"} {
		tf := parseTaskfile(t, scaffolded(t, kind)["Taskfile.yml"])
		for name, task := range tf.Tasks {
			for _, line := range task.Cmds {
				rest, has := strings.CutPrefix(line, ghP+" ")
				rest, hasNo := strings.CutPrefix(rest, noGH+" ")
				var want, wantNo bool
				if sub, ok := strings.CutPrefix(rest, cli+" "); ok {
					switch strings.Fields(sub)[0] {
					case "export", "unmanaged", "new", "label-rename":
						want = true
					case "plan", "plan-all", "refresh", "forget", "untaint":
						want = kind == "org"
						wantNo = kind == "user"
					case "validate", "apply", "apply-all", "rename", "upgrade", "rekey", "state":
						want = false
					default:
						t.Errorf("%s task %s: unclassified line %q", kind, name, line)
						continue
					}
				} else if !strings.HasPrefix(rest, "go ") {
					t.Errorf("%s task %s: line %q is neither a go nor a github-yaml command", kind, name, line)
					continue
				}
				if has != want {
					t.Errorf("%s task %s: line %q: gh token prefix = %v, want %v", kind, name, line, has, want)
				}
				if hasNo != wantNo {
					t.Errorf("%s task %s: line %q: GH_TOKEN removal = %v, want %v", kind, name, line, hasNo, wantNo)
				}
				if strings.Contains(rest, "GH_TOKEN") {
					t.Errorf("%s task %s: line %q has a stray GH_TOKEN", kind, name, line)
				}
			}
		}
	}
	// The plan's examples, spelled out.
	user := parseTaskfile(t, scaffolded(t, "user")["Taskfile.yml"])
	org := parseTaskfile(t, scaffolded(t, "org")["Taskfile.yml"])
	if c := user.Tasks["adopt"].Cmds; len(c) != 3 || !strings.HasPrefix(c[1], ghP) || !strings.HasPrefix(c[2], noGH+" "+cli) {
		t.Errorf("user adopt: %q", c)
	}
	if c := org.Tasks["adopt"].Cmds; len(c) != 3 || !strings.HasPrefix(c[1], ghP) || !strings.HasPrefix(c[2], ghP) {
		t.Errorf("org adopt: %q", c)
	}
	for _, tf := range []taskfile{user, org} {
		for _, name := range []string{"apply-all", "rename", "upgrade"} {
			for _, line := range tf.Tasks[name].Cmds {
				if strings.Contains(line, "GH_TOKEN") {
					t.Errorf("task %s: %q has the gh token", name, line)
				}
			}
		}
	}
}

// CLI_ARGS reaches the commands that take operator flags, and in the
// single-repo composites it is only ever the --repo value.
func TestTaskfileCLIArgs(t *testing.T) {
	for _, kind := range []string{"user", "org"} {
		tf := parseTaskfile(t, scaffolded(t, kind)["Taskfile.yml"])
		for name, task := range tf.Tasks {
			for _, line := range task.Cmds {
				sub := line[strings.Index(line, "go "):]
				for _, c := range []string{" plan-all", " apply-all", " apply"} {
					if strings.HasPrefix(sub, cli+c+" ") || sub == cli+c {
						if !strings.HasSuffix(line, " "+args) {
							t.Errorf("%s task %s: %q does not end with %s", kind, name, line, args)
						}
					}
				}
			}
		}
		if c := tf.Tasks["plan"].Cmds; len(c) != 1 || !strings.HasSuffix(c[0], " plan "+args) {
			t.Errorf("%s plan: %q", kind, c)
		}
		adopt := tf.Tasks["adopt"].Cmds
		if len(adopt) != 3 {
			t.Fatalf("%s adopt: %q", kind, adopt)
		}
		for _, line := range adopt[:2] {
			if strings.Contains(line, "CLI_ARGS") {
				t.Errorf("%s adopt: %q carries CLI_ARGS", kind, line)
			}
		}
		for _, name := range []string{"adopt-repo", "new-repo", "accept"} {
			cmds := tf.Tasks[name].Cmds
			if len(cmds) == 0 {
				t.Errorf("%s task %s has no cmds", kind, name)
			}
			seen := false
			for _, line := range cmds {
				n := strings.Count(line, "CLI_ARGS")
				if n == 0 {
					continue
				}
				seen = true
				if n != 1 || !strings.Contains(line, " --repo "+args) {
					t.Errorf("%s task %s: %q uses CLI_ARGS other than as the --repo value", kind, name, line)
				}
			}
			if !seen {
				t.Errorf("%s task %s never passes CLI_ARGS", kind, name)
			}
		}
	}
}

func TestTaskfileKindOnlyTasks(t *testing.T) {
	user := parseTaskfile(t, scaffolded(t, "user")["Taskfile.yml"])
	org := parseTaskfile(t, scaffolded(t, "org")["Taskfile.yml"])
	if _, ok := org.Tasks["accept-org"]; !ok {
		t.Error("org Taskfile lacks accept-org")
	}
	if _, ok := user.Tasks["accept-org"]; ok {
		t.Error("user Taskfile has accept-org")
	}
	hasOrgPlan := func(tf taskfile) bool {
		for _, line := range tf.Tasks["adopt-repo"].Cmds {
			if strings.Contains(line, " plan --org") {
				return true
			}
		}
		return false
	}
	if !hasOrgPlan(org) {
		t.Error("org adopt-repo lacks the plan --org line")
	}
	if hasOrgPlan(user) {
		t.Error("user adopt-repo has a plan --org line")
	}
}

func TestTaskfilePreconditions(t *testing.T) {
	want := map[string]string{
		"adopt-repo": "usage: task adopt-repo -- R",
		"new-repo":   "usage: task new-repo -- R",
		"accept":     "usage: task accept -- R",
		"upgrade":    "usage: task upgrade -- vX.Y.Z",
	}
	for _, kind := range []string{"user", "org"} {
		tf := parseTaskfile(t, scaffolded(t, kind)["Taskfile.yml"])
		for name, msg := range want {
			pre := tf.Tasks[name].Preconditions
			if len(pre) == 0 || pre[0].Sh != `test -n "`+args+`"` || pre[0].Msg != msg {
				t.Errorf("%s task %s: preconditions %+v, want test -n with %q first", kind, name, pre, msg)
			}
			wantN := 1
			if name == "adopt-repo" {
				wantN = 2
			}
			if len(pre) != wantN {
				t.Errorf("%s task %s: %d preconditions, want %d", kind, name, len(pre), wantN)
			}
		}
		pre := tf.Tasks["adopt-repo"].Preconditions
		if len(pre) == 2 && (pre[1].Sh != `test ! -e "repos/`+args+`.yaml"` ||
			pre[1].Msg != "repos/"+args+".yaml exists; use task plan -- --repo "+args) {
			t.Errorf("%s adopt-repo second precondition: %+v", kind, pre[1])
		}
		for name, task := range tf.Tasks {
			if _, ok := want[name]; !ok && len(task.Preconditions) > 0 {
				t.Errorf("%s task %s: unexpected preconditions %+v", kind, name, task.Preconditions)
			}
		}
	}
}

// section returns the text of the ### heading h up to the next heading.
func section(readme, h string) (string, bool) {
	i := strings.Index(readme, "\n### "+h+"\n")
	if i < 0 {
		return "", false
	}
	rest := readme[i+len("\n### "+h+"\n"):]
	// The next ## or ### heading ends it; "# owner go" in a code block does not.
	if j := strings.Index(rest, "\n##"); j >= 0 {
		rest = rest[:j]
	}
	return rest, true
}

func TestReadmeRunbookHeadings(t *testing.T) {
	both := []string{
		"Add a repository",
		"Change a setting",
		"Archive a repository",
		"Rename a repository",
		"Retire a repository",
		"Upgrade the engine",
		"Adopt a repository created in the UI",
		"First adoption",
		"PAT rotation",
		"Drift: revert",
		"Drift: accept live state",
		"Keep or remove an object added in the UI",
		"After exit 75",
		"An object was recreated in the UI",
		"Unsupported baseline changed",
		"Round trip after adoption",
	}
	for _, kind := range []string{"user", "org"} {
		readme := string(scaffolded(t, kind)["README.md"])
		for _, h := range both {
			if _, ok := section(readme, h); !ok {
				t.Errorf("%s README lacks ### %s", kind, h)
			}
		}
		for _, h := range []string{"Org check", "Add a member, team or runner group", "Remove a member, team or runner group"} {
			if _, ok := section(readme, h); ok != (kind == "org") {
				t.Errorf("%s README: %s present = %v", kind, h, ok)
			}
		}
		if strings.Contains(readme, "Procedure P") {
			t.Errorf("%s README names the undefined Procedure P", kind)
		}
		if strings.Contains(readme, "accept-org") != (kind == "org") {
			t.Errorf("%s README: mentions accept-org = %v", kind, strings.Contains(readme, "accept-org"))
		}
		// The engine runs OpenTofu: no runbook section may tell the owner to
		// run a terraform command.
		for _, w := range []string{"terraform force-unlock", "terraform -chdir"} {
			if strings.Contains(readme, w) {
				t.Errorf("%s README names %q; the runbook uses tofu", kind, w)
			}
		}
		s75, _ := section(readme, "After exit 75")
		for _, w := range []string{"stopped mid-way", "state locked by another run", "task -x", "201", "tofu force-unlock <ID>", "TF_DATA_DIR=", "owner's judgment"} {
			if !strings.Contains(s75, w) {
				t.Errorf("%s README After exit 75 lacks %q:\n%s", kind, w, s75)
			}
		}
		// The adopt-clean plan after the refresh imports the live object under
		// its new ID; verify fails until that import is applied.
		rec, _ := section(readme, "An object was recreated in the UI")
		if want := "task plan -- --repo web --require adopt-clean\n# owner go\ntask -x apply -- --repo web\ntask verify\n```"; !strings.Contains(rec, want) {
			t.Errorf("%s README An object was recreated in the UI does not end with %q:\n%s", kind, want, rec)
		}
	}
}

// The gh token prefix fails closed: when `gh auth token` fails, the command
// does not run, so it can never fall back to a GITHUB_TOKEN from the
// environment; when it succeeds, the command sees only GH_TOKEN.
func TestTokenPrefixFailsClosed(t *testing.T) {
	bin := t.TempDir()
	gh := filepath.Join(bin, "gh")
	run := func(ghBody string) (string, error) {
		if err := os.WriteFile(gh, []byte("#!/bin/sh\n"+ghBody+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", ghP+` sh -c 'echo "GH_TOKEN=[$GH_TOKEN] GITHUB_TOKEN=[$GITHUB_TOKEN]"'`)
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "GITHUB_TOKEN=from-env")
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := run("exit 1"); err == nil || out != "" {
		t.Errorf("failing gh: out %q, err %v; want no output and an error", out, err)
	}
	if out, err := run("echo gho_operator"); err != nil || out != "GH_TOKEN=[gho_operator] GITHUB_TOKEN=[]" {
		t.Errorf("working gh: out %q, err %v", out, err)
	}
}

// git state is the default and needs no S3 settings; the scaffolded
// github-yaml.yaml names the mode and the scope and has no backend block.
func TestInit_GitStateNeedsNoBucket(t *testing.T) {
	useFakeGo(t)
	for _, vis := range []string{"", "public"} {
		dir := filepath.Join(t.TempDir(), "github-config")
		o := InitOptions{Owner: "example-user", Kind: "user", Visibility: vis, EngineVersion: "v0.1.0", ResolveSHA: fakeResolveSHA}
		if err := Init(dir, o); err != nil {
			t.Fatalf("Init: %v", err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "github-yaml.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		got := string(b)
		want := vis
		if want == "" {
			want = "all"
		}
		if !strings.Contains(got, "\nstate:\n  mode: git\n") || !strings.Contains(got, "\nrepos:\n  visibility: "+want+"\n") || strings.Contains(got, "backend:") {
			t.Errorf("visibility %q: github-yaml.yaml:\n%s", vis, got)
		}
		probs, err := validate.TreeOptions(dir, githubyaml.FS, validate.Options{RunningVersion: "v0.1.0"})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range probs {
			t.Errorf("visibility %q: validate: %s", vis, p)
		}
	}
}

func TestInit_StateAndVisibilityChecked(t *testing.T) {
	useFakeGo(t)
	for name, tc := range map[string]struct {
		o    func(*InitOptions)
		want string
	}{
		"unknown state":      {func(o *InitOptions) { o.State = "gcs" }, "state must be git or s3"},
		"unknown visibility": {func(o *InitOptions) { o.Visibility = "internal" }, "visibility must be public, private or all"},
		"s3 needs bucket":    {func(o *InitOptions) { o.Bucket = "" }, "--bucket"},
		"git refuses bucket": {func(o *InitOptions) { o.State = "git" }, "only for --state s3"},
		"s3 refuses public":  {func(o *InitOptions) { o.Visibility = "public" }, "--visibility public needs --state git"},
	} {
		o := opts("org")
		tc.o(&o)
		err := Init(filepath.Join(t.TempDir(), "x"), o)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
