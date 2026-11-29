package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
)

// stackEngine is an engine on a real extraction of the embedded tree, with
// dir as the config dir; enough for stackRoot.
func stackEngine(t *testing.T) *engine {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	root, err := Extract("v1.2.3", config.StateGit)
	if err != nil {
		t.Fatal(err)
	}
	return &engine{dir: t.TempDir(), root: root}
}

// regularFiles maps the names of the regular files directly in dir to
// their contents.
func regularFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, en := range entries {
		if en.Type().IsRegular() {
			out[en.Name()] = string(mustRead(t, filepath.Join(dir, en.Name())))
		}
	}
	return out
}

// Leaving label management (S2 variant b): the stack root is a copy of the
// extracted repo root and its module, at the same relative layout so the
// module source ../../modules/repository and the schema path resolve to the
// copy unchanged. The copy's module has no labels.tf, its import blocks have
// no labels import, and the root gains removed.tf in the form the spike
// proved. Without unmanageLabels it is the shared root.
func TestStackRoot_UnmanageLabelsAddsRemoved(t *testing.T) {
	e := stackEngine(t)
	s := RepoStack("a")
	shared, err := e.stackRoot(s, false)
	if err != nil || shared != e.rootDir(s) {
		t.Fatalf("stackRoot(false) = %q, %v; want the shared root %q", shared, err, e.rootDir(s))
	}
	got, err := e.stackRoot(s, true)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(e.dir, ".terraform-data", "stacks", "a")
	if want := filepath.Join(base, "terraform", "root", "repo"); got != want {
		t.Fatalf("stack root %q, want %q", got, want)
	}

	const removed = `removed {
  from = module.repository.github_issue_labels.this
  lifecycle {
    destroy = false
  }
}
`
	if r := string(mustRead(t, filepath.Join(got, "removed.tf"))); !strings.HasSuffix(r, removed) || strings.Count(r, "removed {") != 1 {
		t.Errorf("removed.tf\n%s\nwant it to end in\n%s", r, removed)
	}

	// Root: every extracted file, the same, except the import blocks.
	src, dst := regularFiles(t, e.rootDir(s)), regularFiles(t, got)
	for name, body := range src {
		if name == importBlocksFile {
			continue
		}
		if dst[name] != body {
			t.Errorf("root file %s differs from the extracted root", name)
		}
	}
	if !strings.Contains(dst["main.tf"], `source = "../../modules/repository"`) {
		t.Errorf("main.tf module source changed:\n%s", dst["main.tf"])
	}
	blocks := dst[importBlocksFile]
	if strings.Contains(blocks, "github_issue_labels") || !strings.Contains(src[importBlocksFile], "github_issue_labels") {
		t.Errorf("labels import block not removed from the copy:\n%s", blocks)
	}
	if blocks != strings.Replace(src[importBlocksFile], labelsImportBlock, "", 1) {
		t.Errorf("import blocks of the copy differ in more than the labels block")
	}
	if strings.Count(blocks, "import {") != strings.Count(src[importBlocksFile], "import {")-1 {
		t.Errorf("copy has %d import blocks, extracted %d", strings.Count(blocks, "import {"), strings.Count(src[importBlocksFile], "import {"))
	}

	// Module: what the root's source resolves to, without labels.tf.
	mod := filepath.Join(got, "..", "..", "modules", "repository")
	if filepath.Clean(mod) != filepath.Join(base, "terraform", "modules", "repository") {
		t.Fatalf("module resolves to %s", mod)
	}
	msrc, mdst := regularFiles(t, filepath.Join(e.root, "terraform", "modules", "repository")), regularFiles(t, mod)
	if _, ok := msrc["labels.tf"]; !ok {
		t.Fatal("extracted module has no labels.tf")
	}
	if _, ok := mdst["labels.tf"]; ok {
		t.Error("copied module still has labels.tf")
	}
	for name, body := range msrc {
		if name != "labels.tf" && mdst[name] != body {
			t.Errorf("module file %s differs from the extracted module", name)
		}
	}
	for name := range mdst {
		if strings.Contains(mdst[name], `resource "github_issue_labels"`) {
			t.Errorf("module file %s declares github_issue_labels", name)
		}
	}
	// The schema the root's checks.tf reads (../../../schema).
	if _, err := os.Stat(filepath.Join(got, "..", "..", "..", "schema", "repo.schema.json")); err != nil {
		t.Errorf("schema not copied: %v", err)
	}

	// A second call rebuilds the copy: nothing stale survives.
	stale := filepath.Join(got, "stale.tf")
	if err := os.WriteFile(stale, []byte("# stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.stackRoot(s, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale file survived a rebuild: %v", err)
	}
}

// The stack root initialises and validates: its module source resolves to
// the copied module (init), and the removed block and the remaining import
// blocks are valid configuration. validate does not evaluate the removed
// block against the module (it accepts the copy with labels.tf put back),
// so the plan behaviour itself rests on the spike (docs/opentofu-spike.md
// S2) and on TestStackRoot_UnmanageLabelsAddsRemoved. Skipped without tofu.
func TestStackRoot_Validates(t *testing.T) {
	tofu, err := exec.LookPath(tofuBin)
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	e := stackEngine(t)
	root, err := e.stackRoot(RepoStack("a"), true)
	if err != nil {
		t.Fatal(err)
	}
	// The generated backend.tf (local) needs no settings for validate.
	env := append(os.Environ(), "TF_DATA_DIR="+t.TempDir(), "TF_PLUGIN_CACHE_DIR="+t.TempDir(), "TF_IN_AUTOMATION=1",
		"GITHUB_APP_ID=1", "GITHUB_APP_INSTALLATION_ID=1", "GITHUB_APP_PEM_FILE=dummy")
	for _, args := range [][]string{
		{"init", "-backend=false", "-input=false", "-lockfile=readonly", "-no-color"},
		{"validate", "-no-color"},
	} {
		cmd := exec.Command(tofu, append([]string{"-chdir=" + root}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tofu %s: %v\n%s", args[0], err, out)
		}
	}
}

// labelsState is a repo stack state that holds github_issue_labels.
const labelsState = `{"version":4,"terraform_version":"1.13.9","serial":5,"lineage":"lin-r","outputs":{},"resources":[` +
	`{"mode":"managed","type":"github_repository","name":"this","module":"module.repository","instances":[{"attributes":{"name":"a","repo_id":4242}}]},` +
	`{"mode":"managed","type":"github_issue_labels","name":"this","module":"module.repository","instances":[{"index_key":0,"attributes":{"id":"a","repository":"a"}}]}]}`

// chdirs lists the -chdir of every call of sub, in order.
func chdirs(t *testing.T, e *env, sub string) []string {
	t.Helper()
	var out []string
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == sub {
			out = append(out, strings.TrimPrefix(c.args[0], "-chdir="))
		}
	}
	return out
}

// planStack decides unmanageLabels: state holds github_issue_labels and the
// effective config does not manage labels. Then it plans in the stack root
// (after a second init there) and records the decision next to the plan, so
// apply runs the saved plan in the same root. A config that manages labels,
// or a state without them, plans in the shared root and leaves no record.
func TestPlan_UnmanageLabelsPlansInStackRoot(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	e.seed(t, "github/jdoe/repos/a.tfstate", labelsState)
	cfg := userTree(t, "a") // repos/a.yaml has no labels
	s := RepoStack("a")
	if _, err := Plan(cfg, s, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	extract := filepath.Join(e.tmp, "cache", "github-yaml", "(devel)-s3")
	shared := filepath.Join(extract, "terraform", "root", "repo")
	copyRoot := filepath.Join(cfg.Dir, ".terraform-data", "stacks", "a", "terraform", "root", "repo")
	if got := chdirs(t, e, "plan"); !slices.Equal(got, []string{copyRoot}) {
		t.Fatalf("plan chdir %q, want the stack root %q", got, copyRoot)
	}
	if got := chdirs(t, e, "init"); !slices.Equal(got, []string{shared, copyRoot}) {
		t.Fatalf("init chdirs %q, want the shared root then the stack root", got)
	}
	marker := filepath.Join(cfg.Dir, UnmanageLabelsFile(s))
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("no unmanage-labels record: %v", err)
	}
	if _, err := os.Stat(filepath.Join(copyRoot, "removed.tf")); err != nil {
		t.Fatal(err)
	}

	// apply rebuilds the stack root from the record and applies there.
	if err := os.RemoveAll(filepath.Join(cfg.Dir, ".terraform-data", "stacks")); err != nil {
		t.Fatal(err)
	}
	if err := Apply(cfg, s, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := chdirs(t, e, "apply"); !slices.Equal(got, []string{copyRoot}) {
		t.Fatalf("apply chdir %q, want the stack root", got)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("record left after apply: %v", err)
	}

	// The config manages labels again: shared root, no record.
	if err := os.WriteFile(filepath.Join(cfg.Dir, "repos", "a.yaml"), []byte(strings.Replace(string(mustRead(t, filepath.Join(cfg.Dir, "repos", "a.yaml"))), "description: a\n", "labels: {bug: {color: d73a4a}}\n", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil { // a stale record
		t.Fatal(err)
	}
	if _, err := Plan(cfg, s, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := chdirs(t, e, "plan"); got[len(got)-1] != shared {
		t.Fatalf("plan chdir %q, want the shared root", got[len(got)-1])
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("stale record kept: %v", err)
	}
}

// Without github_issue_labels in state, a config without labels plans in
// the shared root.
func TestPlan_NoLabelsInStateUsesSharedRoot(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	e.seed(t, "github/jdoe/repos/a.tfstate", stateWith("github_repository_deploy_key", "bot", `{"id":"a:5","title":"bot"}`))
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(e.tmp, "cache", "github-yaml", "(devel)-s3", "terraform", "root", "repo")
	if got := chdirs(t, e, "plan"); !slices.Equal(got, []string{shared}) {
		t.Fatalf("plan chdir %q, want the shared root", got)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, UnmanageLabelsFile(RepoStack("a")))); !os.IsNotExist(err) {
		t.Errorf("record written: %v", err)
	}
}
