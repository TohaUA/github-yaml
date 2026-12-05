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
	shared, err := e.stackRoot(s, nil)
	if err != nil || shared != e.rootDir(s) {
		t.Fatalf("stackRoot(nil) = %q, %v; want the shared root %q", shared, err, e.rootDir(s))
	}
	got, err := e.stackRoot(s, []string{"labels"})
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
	if _, err := e.stackRoot(s, []string{"labels"}); err != nil {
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
	plugins := t.TempDir()
	for _, parts := range [][]string{{"labels"}, {"pages"}, {"vulnerability_alerts"}, {"dependabot_security_updates"}, {"vulnerability_alerts", "dependabot_security_updates"},
		{"custom_property:legacy"}, {"labels", "custom_property:legacy", "custom_property:old$1"}} {
		t.Run(strings.Join(parts, "+"), func(t *testing.T) {
			e := stackEngine(t)
			root, err := e.stackRoot(RepoStack("a"), parts)
			if err != nil {
				t.Fatal(err)
			}
			// The generated backend.tf (local) needs no settings for validate.
			env := append(os.Environ(), "TF_DATA_DIR="+t.TempDir(), "TF_PLUGIN_CACHE_DIR="+plugins, "TF_IN_AUTOMATION=1",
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
		})
	}
}

// removedBlock is the removed block stackRoot writes for a part.
func removedBlock(from string) string {
	return "removed {\n  from = " + from + "\n  lifecycle {\n    destroy = false\n  }\n}\n"
}

// partSpec is what a test expects stackRoot to drop for one part: the
// module file, a string only that part's import block holds, and the
// removed block's address.
var partSpec = []struct{ name, moduleFile, importTarget, from string }{
	{"labels", "labels.tf", "module.repository.github_issue_labels.this[0]", "module.repository.github_issue_labels.this"},
	{"pages", "pages.tf", "module.repository.github_repository_pages.this[0]", "module.repository.github_repository_pages.this"},
	{"vulnerability_alerts", "vulnerability_alerts.tf", "module.repository.github_repository_vulnerability_alerts.this[0]", "module.repository.github_repository_vulnerability_alerts.this"},
	{"dependabot_security_updates", "security.tf", "module.repository.github_repository_dependabot_security_updates.this[0]", "module.repository.github_repository_dependabot_security_updates.this"},
}

// checkStackRoot builds the stack root for parts and checks that exactly
// the listed parts lost their module file and import block, that every
// other file is the extracted one, and that removed.tf holds one removed
// block per listed part, in table order, and nothing else.
func checkStackRoot(t *testing.T, parts ...string) {
	t.Helper()
	e := stackEngine(t)
	s := RepoStack("a")
	got, err := e.stackRoot(s, parts)
	if err != nil {
		t.Fatal(err)
	}
	src, dst := regularFiles(t, e.rootDir(s)), regularFiles(t, got)
	msrc := regularFiles(t, filepath.Join(e.root, "terraform", "modules", "repository"))
	mdst := regularFiles(t, filepath.Join(got, "..", "..", "modules", "repository"))
	removed := dst["removed.tf"]
	var want string
	drops := 0
	for _, p := range partSpec {
		listed := slices.Contains(parts, p.name)
		if _, ok := msrc[p.moduleFile]; !ok {
			t.Fatalf("extracted module has no %s", p.moduleFile)
		}
		if !strings.Contains(src[importBlocksFile], p.importTarget) {
			t.Fatalf("extracted import blocks lack %s", p.importTarget)
		}
		if _, ok := mdst[p.moduleFile]; ok == listed {
			t.Errorf("%s: copied module has %s = %v, want %v", p.name, p.moduleFile, ok, !listed)
		}
		if has := strings.Contains(dst[importBlocksFile], p.importTarget); has == listed {
			t.Errorf("%s: copy's import blocks hold %s = %v, want %v", p.name, p.importTarget, has, !listed)
		}
		if listed {
			want += removedBlock(p.from)
			drops++
		} else if strings.Contains(removed, p.from) {
			t.Errorf("removed.tf names unlisted part %s:\n%s", p.name, removed)
		}
	}
	if !strings.HasPrefix(removed, "# Generated by github-yaml") || !strings.HasSuffix(removed, want) || strings.Count(removed, "removed {") != len(parts) {
		t.Errorf("removed.tf\n%s\nwant the header and then exactly\n%s", removed, want)
	}
	if n, m := strings.Count(dst[importBlocksFile], "import {"), strings.Count(src[importBlocksFile], "import {"); n != m-drops {
		t.Errorf("copy has %d import blocks, extracted %d, dropped %d", n, m, drops)
	}
	for name, body := range src {
		if name != importBlocksFile && dst[name] != body {
			t.Errorf("root file %s differs from the extracted root", name)
		}
	}
	for name, body := range msrc {
		// security.tf loses exactly the alerts ordering line when alerts
		// leave; every other copied module file is unchanged.
		if name == "security.tf" && slices.Contains(parts, "vulnerability_alerts") {
			body = strings.Replace(body, alertsDependsOn, "", 1)
		}
		if _, ok := mdst[name]; ok && mdst[name] != body {
			t.Errorf("module file %s differs from the extracted module", name)
		}
	}
	if len(mdst) != len(msrc)-drops {
		t.Errorf("copied module has %d files, extracted %d, dropped %d", len(mdst), len(msrc), drops)
	}
}

// Archiving a repository forgets its Dependabot alerts resource: the plan
// never disables alerts (provider 6.13.0 Delete turns them off).
func TestStackRoot_UnmanageAlertsOnArchive(t *testing.T) {
	checkStackRoot(t, "vulnerability_alerts")
}

// pages: null on a managed site forgets github_repository_pages: the plan
// never deletes the site (D1).
func TestStackRoot_UnmanagePagesOnNull(t *testing.T) {
	checkStackRoot(t, "pages")
}

// Archiving a repository forgets its Dependabot security updates resource:
// GitHub turns security updates off on archive, and the read-only repository
// refuses the change a managed resource would plan (issue #41). The copy has
// no security.tf, so it also has no dependabot_security_updates_managed
// output, which lives in that file.
func TestStackRoot_UnmanageSecurityUpdatesOnArchive(t *testing.T) {
	checkStackRoot(t, "dependabot_security_updates")
}

// Alerts and security updates leave together on archive: the alerts
// ordering line is not cut from security.tf, which the copy does not have.
func TestStackRoot_UnmanageAlertsAndSecurityUpdates(t *testing.T) {
	checkStackRoot(t, "vulnerability_alerts", "dependabot_security_updates")
}

// All four parts at once: four removed blocks in table order.
func TestStackRoot_UnmanageAllParts(t *testing.T) {
	checkStackRoot(t, "labels", "pages", "vulnerability_alerts", "dependabot_security_updates")
}

// An unknown part is refused, never silently planned in the shared root.
func TestStackRoot_UnknownPartRefused(t *testing.T) {
	e := stackEngine(t)
	if _, err := e.stackRoot(RepoStack("a"), []string{"wiki"}); err == nil || !strings.Contains(err.Error(), `unknown part "wiki"`) {
		t.Fatalf("err = %v, want unknown part", err)
	}
}

// partsState is a repo stack state that holds labels, Pages, alerts and
// security updates.
const partsState = `{"version":4,"terraform_version":"1.13.9","serial":5,"lineage":"lin-r","outputs":{},"resources":[` +
	`{"mode":"managed","type":"github_repository","name":"this","module":"module.repository","instances":[{"attributes":{"name":"a","repo_id":4242}}]},` +
	`{"mode":"managed","type":"github_issue_labels","name":"this","module":"module.repository","instances":[{"index_key":0,"attributes":{"id":"a","repository":"a"}}]},` +
	`{"mode":"managed","type":"github_repository_pages","name":"this","module":"module.repository","instances":[{"index_key":0,"attributes":{"id":"a","repository":"a"}}]},` +
	`{"mode":"managed","type":"github_repository_vulnerability_alerts","name":"this","module":"module.repository","instances":[{"index_key":0,"attributes":{"id":"a","repository":"a"}}]},` +
	`{"mode":"managed","type":"github_repository_dependabot_security_updates","name":"this","module":"module.repository","instances":[{"index_key":0,"attributes":{"id":"a","repository":"a","enabled":true}}]}]}`

// unmanagedParts lists, in table order, the parts the state holds and the
// effective config no longer manages.
func TestUnmanagedParts(t *testing.T) {
	const labels = "labels: {bug: {color: d73a4a}}\n"
	const pages = "pages: {build_type: workflow}\n"
	empty := `{"version":4,"terraform_version":"1.13.9","serial":1,"lineage":"lin-r","outputs":{},"resources":[]}`
	for _, tc := range []struct {
		name, state, defaults, file string
		want                        []string
	}{
		{"archived", partsState, "", "archived: true\n", []string{"labels", "pages", "vulnerability_alerts", "dependabot_security_updates"}},
		{"archived keeps pages", partsState, "", "archived: true\n" + pages, []string{"labels", "vulnerability_alerts", "dependabot_security_updates"}},
		{"archived ignores defaults pages", partsState, pages, "archived: true\n", []string{"labels", "pages", "vulnerability_alerts", "dependabot_security_updates"}},
		{"archived with security updates on", partsState, "", "archived: true\nsecurity: {dependabot_security_updates: true}\n", []string{"labels", "pages", "vulnerability_alerts", "dependabot_security_updates"}},
		{"pages null", partsState, "", labels + "pages: null\n", []string{"pages"}},
		{"pages null over defaults", partsState, pages, labels + "pages: null\n", []string{"pages"}},
		{"pages from defaults", partsState, pages, labels, nil},
		{"all managed", partsState, "", labels + pages, nil},
		{"empty state", empty, "", "archived: true\n", nil},
		{"labels only in state", labelsState, "", "archived: true\n", []string{"labels"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &engine{dir: t.TempDir()}
			if err := os.MkdirAll(filepath.Join(e.dir, "repos"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(e.dir, "repos", "a.yaml"), []byte(tc.file), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.defaults != "" {
				if err := os.WriteFile(filepath.Join(e.dir, "defaults.yaml"), []byte(tc.defaults), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			st, err := parseState([]byte(tc.state))
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.unmanagedParts(RepoStack("a"), st)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("unmanagedParts = %q, want %q", got, tc.want)
			}
		})
	}
	// No state at all, and a non-repo stack, never leave a part.
	e := &engine{dir: t.TempDir()}
	if got, err := e.unmanagedParts(RepoStack("a"), nil); err != nil || len(got) != 0 {
		t.Errorf("nil state: %q, %v", got, err)
	}
	st, _ := parseState([]byte(partsState))
	if got, err := e.unmanagedParts(OrgStack(), st); err != nil || len(got) != 0 {
		t.Errorf("org stack: %q, %v", got, err)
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
	marker := filepath.Join(cfg.Dir, UnmanageFile(s))
	if b, err := os.ReadFile(marker); err != nil || string(b) != "labels\n" {
		t.Fatalf("unmanage record %q, %v; want %q", b, err, "labels\n")
	}
	if want := "stack repos/a: labels no longer managed; planned in a stack root that forgets them"; !strings.Contains(stderrText(), want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderrText())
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
	if _, err := os.Stat(filepath.Join(cfg.Dir, UnmanageFile(RepoStack("a")))); !os.IsNotExist(err) {
		t.Errorf("record written: %v", err)
	}
}

// Archiving a repository whose state holds its Dependabot alerts plans in
// the stack root that forgets them: the plan never disables alerts.
func TestPlan_ArchivePlansInStackRootThatForgetsAlerts(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	e.seed(t, "github/jdoe/repos/a.tfstate", stateWith("github_repository_vulnerability_alerts", "0", `{"id":"a","repository":"a"}`))
	cfg := tree(t, "user", "", map[string]string{"repos/a.yaml": "@repo archived: true\n"})
	s := RepoStack("a")
	if _, err := Plan(cfg, s, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	copyRoot := filepath.Join(cfg.Dir, ".terraform-data", "stacks", "a", "terraform", "root", "repo")
	if got := chdirs(t, e, "plan"); !slices.Equal(got, []string{copyRoot}) {
		t.Fatalf("plan chdir %q, want the stack root %q", got, copyRoot)
	}
	if b, err := os.ReadFile(filepath.Join(cfg.Dir, UnmanageFile(s))); err != nil || string(b) != "vulnerability_alerts\n" {
		t.Fatalf("unmanage record %q, %v; want %q", b, err, "vulnerability_alerts\n")
	}
	if r := string(mustRead(t, filepath.Join(copyRoot, "removed.tf"))); !strings.HasSuffix(r, removedBlock("module.repository.github_repository_vulnerability_alerts.this")) || strings.Count(r, "removed {") != 1 {
		t.Errorf("removed.tf:\n%s", r)
	}
	if _, err := os.Stat(filepath.Join(copyRoot, "..", "..", "modules", "repository", "vulnerability_alerts.tf")); !os.IsNotExist(err) {
		t.Errorf("stack root module keeps vulnerability_alerts.tf: %v", err)
	}
	if want := "stack repos/a: vulnerability_alerts no longer managed; planned in a stack root that forgets them"; !strings.Contains(stderrText(), want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderrText())
	}
}

// removeStalePlans removes the unmanage record and a v0.4 .unmanage-labels
// record, and keeps .plans/imports/.
func TestRemoveStalePlans_RemovesUnmanageRecords(t *testing.T) {
	dir := t.TempDir()
	files := []string{
		filepath.Join(".plans", "repos", "a.unmanage"),
		filepath.Join(".plans", "repos", "b.unmanage-labels"),
		filepath.Join(".plans", "imports", "repos", "a.json"),
	}
	for _, p := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("labels\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeStalePlans(dir); err != nil {
		t.Fatal(err)
	}
	for i, p := range files {
		if got, want := exists(filepath.Join(dir, p)), i == 2; got != want {
			t.Errorf("%s exists = %v, want %v", p, got, want)
		}
	}
}

// planRoot refuses a record that names a part outside the table.
func TestPlanRoot_UnknownPartRefused(t *testing.T) {
	e := stackEngine(t)
	s := RepoStack("a")
	p := filepath.Join(e.dir, UnmanageFile(s))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("labels\n\nwiki\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.planRoot(s); err == nil || !strings.Contains(err.Error(), `unknown part "wiki"`) {
		t.Fatalf("err = %v, want unknown part", err)
	}
}

// The repository module orders security updates after the alerts resource;
// a stack root that leaves alerts unmanaged cuts that reference with
// vulnerability_alerts.tf, and only that one.
func TestStackRoot_AlertsOrderingCut(t *testing.T) {
	e := stackEngine(t)
	src, err := os.ReadFile(filepath.Join(e.root, "terraform", "modules", "repository", "security.tf"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(src), alertsDependsOn) != 1 {
		t.Fatalf("security.tf must order security updates after alerts once (%q)", alertsDependsOn)
	}
	for _, tc := range []struct {
		part    string
		wantCut bool
	}{{"vulnerability_alerts", true}, {"pages", false}, {"labels", false}} {
		root, err := e.stackRoot(RepoStack("a"), []string{tc.part})
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(root, "..", "..", "modules", "repository", "security.tf"))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), alertsDependsOn); got == tc.wantCut {
			t.Errorf("%s: depends_on present = %v, want %v", tc.part, got, !tc.wantCut)
		}
	}
}

// A repository archived on GitHub while its state still holds the Dependabot
// alerts resource cannot be planned: the provider's Read of that resource
// fails on an archived repository, before any removed block forgets it.
// Plan refuses before tofu plan runs, with the recovery, whether or not the
// YAML already says archived.
func TestPlan_ArchivedOnGitHubWithAlertsInStateRefuses(t *testing.T) {
	for _, yaml := range []string{"@repo description: d\n", "@repo archived: true\n"} {
		t.Run(strings.TrimSpace(strings.TrimPrefix(yaml, "@repo ")), func(t *testing.T) {
			e := setup(t)
			liveRepo(e, "jdoe", "a")
			e.gh.routes["/repos/jdoe/a"] = `{"name":"a","full_name":"jdoe/a","owner":{"login":"jdoe"},"archived":true}`
			e.seed(t, "github/jdoe/repos/a.tfstate", stateWith("github_repository_vulnerability_alerts", "0", `{"id":"a","repository":"a"}`))
			cfg := tree(t, "user", "", map[string]string{"repos/a.yaml": yaml})
			_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
			want := "repos/a: jdoe/a is archived on GitHub, but the state still holds its Dependabot alerts resource, which the provider cannot read on an archived repository; unarchive it on GitHub, set archived: true in repos/a.yaml, then plan and apply: the apply archives it and forgets the alerts resource; nothing was planned"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v\nwant it to contain %q", err, want)
			}
			if got := chdirs(t, e, "plan"); len(got) != 0 {
				t.Fatalf("tofu plan ran in %q", got)
			}
		})
	}
}

// Archived on GitHub with no alerts resource in state (archived before
// v0.5.0, or already forgotten): nothing to refuse.
func TestPlan_ArchivedOnGitHubWithoutAlertsInStatePlans(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	e.gh.routes["/repos/jdoe/a"] = `{"name":"a","full_name":"jdoe/a","owner":{"login":"jdoe"},"archived":true}`
	e.seed(t, "github/jdoe/repos/a.tfstate", stateWith("github_repository_deploy_key", "bot", `{"id":"a:5","title":"bot"}`))
	cfg := tree(t, "user", "", map[string]string{"repos/a.yaml": "@repo archived: true\n"})
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
}

// A custom property value whose property org/custom-properties.yaml no
// longer defines leaves state without being destroyed (destroying it would
// clear the value on GitHub): the stack root moves each such instance to
// github_repository_custom_property.forgotten and one removed block forgets
// that address. A removed block cannot name one instance, and the module
// keeps the resource for the defined properties, so nothing is cut from the
// module or the import blocks. The form was planned locally on OpenTofu
// 1.13.11 (moved and removed in the root, addresses in module.repository:
// "1 to forget").
func TestStackRoot_ForgetsUndefinedCustomProperty(t *testing.T) {
	e := stackEngine(t)
	s := RepoStack("a")
	got, err := e.stackRoot(s, []string{"custom_property:legacy", "custom_property:old$1"})
	if err != nil {
		t.Fatal(err)
	}
	removed := string(mustRead(t, filepath.Join(got, "removed.tf")))
	for _, want := range []string{
		"moved {\n  from = module.repository.github_repository_custom_property.this[\"legacy\"]\n  to   = module.repository.github_repository_custom_property.forgotten[\"legacy\"]\n}\n",
		"moved {\n  from = module.repository.github_repository_custom_property.this[\"old$1\"]\n  to   = module.repository.github_repository_custom_property.forgotten[\"old$1\"]\n}\n",
		removedBlock("module.repository.github_repository_custom_property.forgotten"),
	} {
		if strings.Count(removed, want) != 1 {
			t.Errorf("removed.tf lacks, once,\n%s\nin\n%s", want, removed)
		}
	}
	if strings.Count(removed, "removed {") != 1 || strings.Count(removed, "\nmoved {") != 2 { // "removed {" holds "moved {"
		t.Errorf("removed.tf: want 2 moved and 1 removed block:\n%s", removed)
	}
	src, dst := regularFiles(t, e.rootDir(s)), regularFiles(t, got)
	for name, body := range src {
		if dst[name] != body {
			t.Errorf("root file %s differs from the extracted root", name)
		}
	}
	msrc, mdst := regularFiles(t, filepath.Join(e.root, "terraform", "modules", "repository")), regularFiles(t, filepath.Join(got, "..", "..", "modules", "repository"))
	if len(msrc) != len(mdst) {
		t.Errorf("copied module has %d files, extracted %d", len(mdst), len(msrc))
	}
	for name, body := range msrc {
		if mdst[name] != body {
			t.Errorf("module file %s differs from the extracted module", name)
		}
	}

	// With a table part, both forget.
	got, err = e.stackRoot(s, []string{"labels", "custom_property:legacy"})
	if err != nil {
		t.Fatal(err)
	}
	removed = string(mustRead(t, filepath.Join(got, "removed.tf")))
	if strings.Count(removed, "removed {") != 2 || !strings.Contains(removed, removedBlock("module.repository.github_issue_labels.this")) || strings.Count(removed, "\nmoved {") != 1 {
		t.Errorf("labels + custom property removed.tf:\n%s", removed)
	}

	for _, bad := range []string{"custom_property:", "custom_property:a\"b"} {
		if _, err := e.stackRoot(s, []string{bad}); err == nil {
			t.Errorf("stackRoot(%q): want an error", bad)
		}
	}
}

// cpState is a repo stack state that holds custom property values tier and
// legacy.
const cpState = `{"version":4,"terraform_version":"1.13.9","serial":5,"lineage":"lin-r","outputs":{},"resources":[` +
	`{"mode":"managed","type":"github_repository","name":"this","module":"module.repository","instances":[{"attributes":{"name":"a","repo_id":4242}}]},` +
	`{"mode":"managed","type":"github_repository_custom_property","name":"this","module":"module.repository","instances":[` +
	`{"index_key":"tier","attributes":{"id":"acme-org:a:tier"}},{"index_key":"legacy","attributes":{"id":"acme-org:a:legacy"}}]}]}`

// unmanagedParts lists custom_property:<name> for each state key whose
// property org/custom-properties.yaml does not define (an absent file
// defines none), after the table parts.
func TestUnmanagedParts_CustomProperties(t *testing.T) {
	for _, tc := range []struct {
		name, orgFile, file string
		want                []string
	}{
		{"legacy undefined", "tier: {value_type: string}\n", "custom_properties: {tier: a}\n", []string{"custom_property:legacy"}},
		{"all defined", "tier: {value_type: string}\nlegacy: {value_type: string}\n", "custom_properties: {tier: a, legacy: b}\n", nil},
		{"empty org file", "{}\n", "description: a\n", []string{"custom_property:legacy", "custom_property:tier"}},
		{"no org file", "", "description: a\n", []string{"custom_property:legacy", "custom_property:tier"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &engine{dir: t.TempDir()}
			files := map[string]string{"repos/a.yaml": tc.file}
			if tc.orgFile != "" {
				files["org/custom-properties.yaml"] = tc.orgFile
			}
			for p, c := range files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(e.dir, p)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(e.dir, p), []byte(c), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			st, err := parseState([]byte(cpState))
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.unmanagedParts(RepoStack("a"), st)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("unmanagedParts = %q, want %q", got, tc.want)
			}
		})
	}
}

// oidcSubjectAddr is the org module's OIDC subject template resource.
const oidcSubjectAddr = "module.organization.github_actions_organization_oidc_subject_claim_customization_template.this"

// orgSubjectState is an org stack state that holds the OIDC subject
// template.
const orgSubjectState = `{"version":4,"terraform_version":"1.13.9","serial":5,"lineage":"lin-o","outputs":{},"resources":[` +
	`{"mode":"managed","type":"github_actions_organization_oidc_subject_claim_customization_template","name":"this","module":"module.organization","instances":[{"index_key":0,"attributes":{"id":"acme-org","include_claim_keys":["repo","context"]}}]}]}`

// Removing oidc.subject_claims leaves the template on GitHub: the org stack
// plans in a stack root whose module has no oidc.tf (and so no
// oidc_subject_claims output, the one other reference to the resource),
// whose import blocks lack the template's import, and whose root adds a
// removed block with destroy = false. Every other file is the extracted
// one. The copy lives under .terraform-data/org-root (a repository may be
// named org, so not under .terraform-data/stacks).
func TestStackRoot_OrgForgetsOIDCSubject(t *testing.T) {
	e := stackEngine(t)
	s := OrgStack()
	got, err := e.stackRoot(s, []string{"oidc_subject_claims"})
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(e.dir, ".terraform-data", "org-root")
	if want := filepath.Join(base, "terraform", "root", "org"); got != want {
		t.Fatalf("stack root %q, want %q", got, want)
	}
	removed := string(mustRead(t, filepath.Join(got, "removed.tf")))
	if !strings.HasPrefix(removed, "# Generated by github-yaml") || !strings.HasSuffix(removed, removedBlock(oidcSubjectAddr)) || strings.Count(removed, "removed {") != 1 {
		t.Errorf("removed.tf\n%s", removed)
	}
	src, dst := regularFiles(t, e.rootDir(s)), regularFiles(t, got)
	if !strings.Contains(src[importBlocksFile], oidcSubjectAddr+"[0]") {
		t.Fatal("extracted org import blocks lack the template import")
	}
	if strings.Contains(dst[importBlocksFile], "oidc_subject") {
		t.Errorf("template import kept in the copy:\n%s", dst[importBlocksFile])
	}
	if n, m := strings.Count(dst[importBlocksFile], "import {"), strings.Count(src[importBlocksFile], "import {"); n != m-1 {
		t.Errorf("copy has %d import blocks, extracted %d", n, m)
	}
	for name, body := range src {
		if name != importBlocksFile && dst[name] != body {
			t.Errorf("root file %s differs from the extracted root", name)
		}
	}
	if _, ok := dst["removed.tf"]; !ok || len(dst) != len(src)+1 {
		t.Errorf("copy root files %d, extracted %d (+removed.tf)", len(dst), len(src))
	}
	mod := filepath.Join(got, "..", "..", "modules", "organization")
	msrc, mdst := regularFiles(t, filepath.Join(e.root, "terraform", "modules", "organization")), regularFiles(t, mod)
	if _, ok := msrc["oidc.tf"]; !ok {
		t.Fatal("extracted module has no oidc.tf")
	}
	if _, ok := mdst["oidc.tf"]; ok {
		t.Error("copied module keeps oidc.tf")
	}
	for name, body := range msrc {
		if name == "oidc.tf" {
			continue
		}
		if name == "outputs.tf" {
			if !strings.Contains(body, `output "oidc_subject_claims"`) || strings.Contains(mdst[name], "oidc") ||
				mdst[name] != strings.Replace(body, oidcSubjectOutput, "", 1) {
				t.Errorf("outputs.tf of the copy:\n%s", mdst[name])
			}
			continue
		}
		if mdst[name] != body {
			t.Errorf("module file %s differs from the extracted module", name)
		}
	}
	for name, body := range mdst {
		if strings.HasSuffix(name, ".tf") && strings.Contains(body, "github_actions_organization_oidc_subject_claim_customization_template") {
			t.Errorf("copied module file %s still refers to the template", name)
		}
	}
	if _, err := os.Stat(filepath.Join(got, "..", "..", "..", "schema", "org.schema.json")); err != nil {
		t.Errorf("schema not copied: %v", err)
	}
	// The org table's parts are the org's only: a repo part or a custom
	// property part is refused for the org stack, and the org part for a
	// repo stack.
	for _, bad := range []string{"labels", "custom_property:tier"} {
		if _, err := e.stackRoot(s, []string{bad}); err == nil {
			t.Errorf("org stack root accepted %q", bad)
		}
	}
	if _, err := e.stackRoot(RepoStack("a"), []string{"oidc_subject_claims"}); err == nil {
		t.Error("repo stack root accepted oidc_subject_claims")
	}
}

// The org stack root initialises and validates (see TestStackRoot_Validates).
func TestStackRoot_OrgValidates(t *testing.T) {
	tofu, err := exec.LookPath(tofuBin)
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	e := stackEngine(t)
	root, err := e.stackRoot(OrgStack(), []string{"oidc_subject_claims"})
	if err != nil {
		t.Fatal(err)
	}
	plugins := os.Getenv("TF_PLUGIN_CACHE_DIR")
	if plugins == "" {
		plugins = t.TempDir()
	}
	env := append(os.Environ(), "TF_DATA_DIR="+t.TempDir(), "TF_PLUGIN_CACHE_DIR="+plugins, "TF_IN_AUTOMATION=1",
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

// unmanagedParts of the org stack: the state holds the OIDC subject
// template and org.yaml has no oidc.subject_claims.
func TestUnmanagedParts_OrgOIDCSubject(t *testing.T) {
	empty := `{"version":4,"terraform_version":"1.13.9","serial":1,"lineage":"lin-o","outputs":{},"resources":[]}`
	for _, tc := range []struct {
		name, state, org string
		want             []string
	}{
		{"key removed", orgSubjectState, "protected_admins: [admin1]\n", []string{"oidc_subject_claims"}},
		{"only custom_properties", orgSubjectState, "oidc:\n  custom_properties: []\n", []string{"oidc_subject_claims"}},
		{"key set", orgSubjectState, "oidc:\n  subject_claims: [repo]\n", nil},
		{"not in state", empty, "protected_admins: [admin1]\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &engine{dir: t.TempDir()}
			if err := os.MkdirAll(filepath.Join(e.dir, "org"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(e.dir, "org", "org.yaml"), tc.org)
			st, err := parseState([]byte(tc.state))
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.unmanagedParts(OrgStack(), st)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("unmanagedParts = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// Removing oidc.subject_claims from org.yaml forgets the template: the org
// plan pulls the state, plans in the org stack root (never the provider's
// Delete, which would PUT ["repo","context"]), records the part next to
// org.tfplan, and apply rebuilds that root and applies there; GitHub's OIDC
// settings are neither read nor written.
func TestPlan_OrgOIDCSubjectRemovedForgets(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	e.seed(t, "github/acme-org/org.tfstate", orgSubjectState)
	cfg := tree(t, "org", "", orgFiles(nil))
	s := OrgStack()
	if _, err := Plan(cfg, s, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	copyRoot := filepath.Join(cfg.Dir, ".terraform-data", "org-root", "terraform", "root", "org")
	if got := chdirs(t, e, "plan"); !slices.Equal(got, []string{copyRoot}) {
		t.Fatalf("plan chdir %q, want the org stack root %q", got, copyRoot)
	}
	marker := filepath.Join(cfg.Dir, UnmanageFile(s))
	if marker != filepath.Join(cfg.Dir, ".plans", "org.unmanage") {
		t.Fatalf("org unmanage record at %s", marker)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "oidc_subject_claims\n" {
		t.Fatalf("unmanage record %q, %v", b, err)
	}
	if r := string(mustRead(t, filepath.Join(copyRoot, "removed.tf"))); !strings.HasSuffix(r, removedBlock(oidcSubjectAddr)) {
		t.Errorf("removed.tf:\n%s", r)
	}
	if want := "stack org: oidc_subject_claims no longer managed; planned in a stack root that forgets them"; !strings.Contains(stderrText(), want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderrText())
	}
	if err := os.RemoveAll(filepath.Join(cfg.Dir, ".terraform-data", "org-root")); err != nil {
		t.Fatal(err)
	}
	if err := Apply(cfg, s, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := chdirs(t, e, "apply"); !slices.Equal(got, []string{copyRoot}) {
		t.Fatalf("apply chdir %q, want the org stack root", got)
	}
	if exists(marker) {
		t.Error("record left after apply")
	}
	for _, h := range e.gh.hitsCopy() {
		if strings.Contains(h, "/oidc/") {
			t.Errorf("OIDC endpoint called: %s", h)
		}
	}

	// Without the template in state the org stack plans in the shared root
	// and leaves no record.
	e.seed(t, "github/acme-org/org.tfstate", `{"version":4,"terraform_version":"1.13.9","serial":6,"lineage":"lin-o","outputs":{},"resources":[]}`)
	if _, err := Plan(cfg, s, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(e.tmp, "cache", "github-yaml", "(devel)-s3", "terraform", "root", "org")
	if got := chdirs(t, e, "plan"); got[len(got)-1] != shared {
		t.Fatalf("plan chdir %q, want the shared root", got[len(got)-1])
	}
	if exists(marker) {
		t.Error("record written without the template in state")
	}
}
