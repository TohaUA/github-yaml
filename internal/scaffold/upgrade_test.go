package scaffold

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/migrate"
)

// upgradeVersion is the engine release the upgrade tests move a config to.
const upgradeVersion = "v0.3.0"

// seedV026 copies the v0.2.6 init render of scope (testdata/v0.2.6, made by
// the v0.2.6 binary) into a temp config repo and returns its directory.
func seedV026(t *testing.T, scope string) string {
	t.Helper()
	src := filepath.Join("testdata", "v0.2.6", scope)
	dir := filepath.Join(t.TempDir(), "github-config")
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		return os.WriteFile(full, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func loadCfg(t *testing.T, dir string) config.Config {
	t.Helper()
	c, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func upgradeOpts() UpgradeOptions {
	return UpgradeOptions{Version: upgradeVersion, ResolveSHA: fakeResolveSHA}
}

func runUpgrade(t *testing.T, dir string) UpgradeReport {
	t.Helper()
	r, err := Upgrade(dir, loadCfg(t, dir), upgradeOpts())
	if err != nil {
		t.Fatalf("Upgrade: %v", err)
	}
	return r
}

// freshRender is what Init writes for scope and runner at upgradeVersion.
func freshRender(t *testing.T, scope, runner string) map[string][]byte {
	t.Helper()
	o := gitOpts(scope)
	o.EngineVersion = upgradeVersion
	o.Runner = runner
	return scaffoldedWith(t, o)
}

func readFile(t *testing.T, dir, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, dir, rel string, b []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// editFile replaces old with new in dir/rel, n times (-1: all), and fails
// the test when old is not there.
func editFile(t *testing.T, dir, rel, old, new string, n int) {
	t.Helper()
	b := string(readFile(t, dir, rel))
	if !strings.Contains(b, old) {
		t.Fatalf("%s has no %q", rel, old)
	}
	writeFile(t, dir, rel, []byte(strings.Replace(b, old, new, n)))
}

// newFiles lists every *.new file under dir.
func newFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".new") {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	return out
}

// assertManagedMatch checks that every managed file in dir equals the fresh
// Init render, and that a managed file Init does not write is absent.
func assertManagedMatch(t *testing.T, dir string, fresh map[string][]byte) {
	t.Helper()
	for _, p := range managedFiles {
		want, ok := fresh[p]
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		switch {
		case !ok && err == nil:
			t.Errorf("%s written, but Init does not write it for this scope", p)
		case ok && err != nil:
			t.Errorf("%s: %v", p, err)
		case ok && string(got) != string(want):
			t.Errorf("%s differs from a fresh Init render:\n--- got\n%s\n--- want\n%s", p, got, want)
		}
	}
}

// A v0.2.6 public config repo (byte-identical to the v0.2.6 render) becomes
// the v0.3.0 callers with no conflict, and the runner it ran on stays.
func TestUpgrade_V026Public(t *testing.T) {
	dir := seedV026(t, "public")
	r := runUpgrade(t, dir)
	if len(r.Conflicts) != 0 {
		t.Fatalf("conflicts %v", r.Conflicts)
	}
	if r.Runner != "ubuntu-latest" {
		t.Errorf("Runner = %q, want ubuntu-latest", r.Runner)
	}
	assertManagedMatch(t, dir, freshRender(t, "public", ""))
	for _, p := range []string{ciWorkflow, rotateWorkflow, ".github/dependabot.yml"} {
		if !slices.Contains(r.Written, p) {
			t.Errorf("Written %v lacks %s", r.Written, p)
		}
	}
	if n := newFiles(t, dir); len(n) != 0 {
		t.Errorf(".new files %v", n)
	}
}

// The private repo's v0.2.6 workflows run on a scale set (every runs-on
// edited to one value): upgrade moves that value into ci.runner, renders the
// callers with it and adds adopt.yml.
func TestUpgrade_V026PrivateEditedRunsOn(t *testing.T) {
	dir := seedV026(t, "private")
	for _, f := range []string{ciWorkflow, rotateWorkflow} {
		editFile(t, dir, f, "runs-on: ubuntu-latest", "runs-on: example-runner-set", -1)
	}
	r := runUpgrade(t, dir)
	if len(r.Conflicts) != 0 {
		t.Fatalf("conflicts %v", r.Conflicts)
	}
	if r.Runner != "example-runner-set" {
		t.Errorf("Runner = %q, want example-runner-set", r.Runner)
	}
	if !slices.Contains(r.Written, adoptWorkflow) || !slices.Contains(r.Written, config.FileName) {
		t.Errorf("Written %v lacks adopt.yml or github-yaml.yaml", r.Written)
	}
	if got := loadCfg(t, dir).CI.Runner; got != "example-runner-set" {
		t.Errorf("ci.runner = %q, want example-runner-set", got)
	}
	// The edit keeps the file's comments: the $schema header stays line 1.
	if y := string(readFile(t, dir, config.FileName)); !strings.HasPrefix(y, "# yaml-language-server: $schema=") {
		t.Errorf("github-yaml.yaml lost its $schema header:\n%s", y)
	}
	fresh := freshRender(t, "private", "example-runner-set")
	assertManagedMatch(t, dir, fresh)
	if !strings.Contains(string(readFile(t, dir, ciWorkflow)), "runner: example-runner-set\n") {
		t.Errorf("caller does not carry the runner:\n%s", readFile(t, dir, ciWorkflow))
	}
}

// A step pin bumped by Dependabot's github-actions entry before the
// migration (another SHA, another tag comment) is tolerated: the callers
// drop every step.
func TestUpgrade_V026BumpedStepPinTolerated(t *testing.T) {
	dir := seedV026(t, "private")
	checkout := Actions["checkout"]
	bumped := "actions/checkout@89abcdef0123456789abcdef0123456789abcdef # v9.9.9"
	editFile(t, dir, ciWorkflow, checkout, bumped, 1)
	editFile(t, dir, rotateWorkflow, checkout, bumped, -1)
	r := runUpgrade(t, dir)
	if len(r.Conflicts) != 0 {
		t.Fatalf("conflicts %v", r.Conflicts)
	}
	assertManagedMatch(t, dir, freshRender(t, "private", ""))
}

// Any other difference from the v0.2.6 render is a hand edit: upgrade
// writes <file>.new with the new render and leaves the file alone.
func TestUpgrade_OtherEditConflicts(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(t *testing.T, dir string)
		files []string
	}{
		{"cron", func(t *testing.T, dir string) {
			editFile(t, dir, ciWorkflow, `cron: "23 5 * * *"`, `cron: "0 1 * * *"`, 1)
		}, []string{ciWorkflow}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := seedV026(t, "private")
			c.edit(t, dir)
			before := map[string][]byte{}
			for _, f := range c.files {
				before[f] = readFile(t, dir, f)
			}
			r := runUpgrade(t, dir)
			slices.Sort(c.files)
			if got := slices.Sorted(slices.Values(r.Conflicts)); !slices.Equal(got, c.files) {
				t.Fatalf("Conflicts = %v, want %v", got, c.files)
			}
			fresh := freshRender(t, "private", "")
			for _, f := range c.files {
				if got := readFile(t, dir, f); string(got) != string(before[f]) {
					t.Errorf("%s was overwritten", f)
				}
				if got := readFile(t, dir, f+".new"); string(got) != string(fresh[f]) {
					t.Errorf("%s.new is not the new render:\n%s", f, got)
				}
				if slices.Contains(r.Written, f) {
					t.Errorf("Written %v lists the conflicting %s", r.Written, f)
				}
			}
		})
	}
}

// A managed file whose body no longer matches its render hash was edited by
// hand: .new, never an overwrite.
func TestUpgrade_ManagedHandEditConflicts(t *testing.T) {
	dir := seedV026(t, "private")
	runUpgrade(t, dir)
	stamped := readFile(t, dir, rotateWorkflow)
	edited := strings.Replace(string(stamped), "name: rotate-state-key", "name: rotate-state-keY", 1)
	if edited == string(stamped) {
		t.Fatal("edit did not apply")
	}
	writeFile(t, dir, rotateWorkflow, []byte(edited))
	r := runUpgrade(t, dir)
	if !slices.Equal(r.Conflicts, []string{rotateWorkflow}) {
		t.Fatalf("Conflicts = %v, want [%s]", r.Conflicts, rotateWorkflow)
	}
	if got := readFile(t, dir, rotateWorkflow); string(got) != edited {
		t.Error("the hand-edited file was overwritten")
	}
	if got := readFile(t, dir, rotateWorkflow+".new"); string(got) != string(stamped) {
		t.Errorf(".new is not the render:\n%s", got)
	}
}

// Review Focus 4: a second upgrade writes nothing, reports no conflict and
// leaves no .new file; so does an upgrade of a fresh Init at the same
// version.
func TestUpgrade_Idempotent(t *testing.T) {
	for _, scope := range []string{"public", "private"} {
		t.Run("v0.2.6 "+scope, func(t *testing.T) {
			dir := seedV026(t, scope)
			runUpgrade(t, dir)
			r := runUpgrade(t, dir)
			if len(r.Written) != 0 || len(r.Conflicts) != 0 || r.ReadmePatch != nil {
				t.Errorf("second run: Written %v Conflicts %v ReadmePatch %d bytes", r.Written, r.Conflicts, len(r.ReadmePatch))
			}
			if n := newFiles(t, dir); len(n) != 0 {
				t.Errorf(".new files %v", n)
			}
		})
	}
	t.Run("fresh init", func(t *testing.T) {
		useFakeGo(t)
		dir := filepath.Join(t.TempDir(), "github-config")
		o := gitOpts("private")
		o.EngineVersion = upgradeVersion
		if err := Init(dir, o); err != nil {
			t.Fatal(err)
		}
		before := tree(t, dir)
		r := runUpgrade(t, dir)
		if len(r.Written) != 0 || len(r.Conflicts) != 0 || r.ReadmePatch != nil {
			t.Errorf("Written %v Conflicts %v ReadmePatch %d bytes", r.Written, r.Conflicts, len(r.ReadmePatch))
		}
		after := tree(t, dir)
		if len(after) != len(before) {
			t.Errorf("files %d -> %d", len(before), len(after))
		}
		for p, b := range before {
			if string(after[p]) != string(b) {
				t.Errorf("%s changed", p)
			}
		}
	})
}

// dependabot.yml is recognised only as the exact v0.2.6 render.
func TestUpgrade_DependabotRecognised(t *testing.T) {
	const f = ".github/dependabot.yml"
	dir := seedV026(t, "private")
	r := runUpgrade(t, dir)
	if !slices.Contains(r.Written, f) || len(r.Conflicts) != 0 {
		t.Fatalf("exact v0.2.6 dependabot.yml: Written %v Conflicts %v", r.Written, r.Conflicts)
	}
	fresh := freshRender(t, "private", "")
	if got := readFile(t, dir, f); string(got) != string(fresh[f]) {
		t.Errorf("dependabot.yml is not the new render:\n%s", got)
	}

	dir = seedV026(t, "private")
	edited := string(readFile(t, dir, f)) + "# local note\n"
	writeFile(t, dir, f, []byte(edited))
	r = runUpgrade(t, dir)
	if !slices.Equal(r.Conflicts, []string{f}) {
		t.Fatalf("edited dependabot.yml: Conflicts %v", r.Conflicts)
	}
	if got := readFile(t, dir, f); string(got) != edited {
		t.Error("edited dependabot.yml was overwritten")
	}
	if got := readFile(t, dir, f+".new"); string(got) != string(fresh[f]) {
		t.Errorf("dependabot.yml.new is not the new render:\n%s", got)
	}
}

// gitApply runs git apply --check, then git apply, of patch in dir.
func gitApply(t *testing.T, dir string, patch []byte) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "README.md.patch")
	if err := os.WriteFile(f, patch, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"apply", "--check", f}, {"apply", f}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s\n%s", args, err, out, patch)
		}
	}
}

// README.md is not managed: upgrade hands back a patch from the v0.2.6
// README to the v0.3.0 one, which git apply takes cleanly; none when the
// two renders are equal, and none on a second run.
func TestUpgrade_ReadmePatch(t *testing.T) {
	for _, scope := range []string{"public", "private"} {
		t.Run(scope, func(t *testing.T) {
			dir := seedV026(t, scope)
			old := readFile(t, dir, "README.md")
			fresh := freshRender(t, scope, "")["README.md"]
			r := runUpgrade(t, dir)
			if string(old) == string(fresh) {
				// The README template has not changed since v0.2.6.
				if r.ReadmePatch != nil {
					t.Errorf("README unchanged since v0.2.6, but a patch was made:\n%s", r.ReadmePatch)
				}
			} else {
				if len(r.ReadmePatch) == 0 {
					t.Fatal("no README patch")
				}
				gitApply(t, dir, r.ReadmePatch)
				if got := readFile(t, dir, "README.md"); string(got) != string(fresh) {
					t.Errorf("patched README differs from the v0.3.0 Init README:\n%s", got)
				}
			}
			if r := runUpgrade(t, dir); r.ReadmePatch != nil {
				t.Errorf("second run patched README again:\n%s", r.ReadmePatch)
			}

			// The patch itself, whatever the templates hold today: from the
			// v0.2.6 render to a README that differs from it.
			dir = seedV026(t, scope)
			o := gitOpts(scope)
			want := append(slices.Clone(fresh), "\nA line the v0.3.0 README adds.\n"...)
			want = []byte(strings.Replace(string(want), "# ", "# Changed: ", 1))
			patch, err := readmePatch(dir, o, want)
			if err != nil || len(patch) == 0 {
				t.Fatalf("readmePatch = %d bytes, %v", len(patch), err)
			}
			gitApply(t, dir, patch)
			if got := readFile(t, dir, "README.md"); string(got) != string(want) {
				t.Errorf("patched README is not the new one:\n%s", got)
			}
			if patch, err := readmePatch(dir, o, want); patch != nil || err != nil {
				t.Errorf("README already new: readmePatch = %q, %v", patch, err)
			}
		})
	}
}

// Org and S3 config repos have no callers: Upgrade leaves them alone.
func TestUpgrade_NoCallersNoop(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{Owner: "acme-org", Kind: "org", State: config.State{Mode: config.StateGit}}
	r, err := Upgrade(dir, cfg, UpgradeOptions{Version: upgradeVersion, ResolveSHA: func(string) (string, error) {
		t.Error("resolver called for a config without callers")
		return placeholderSHA, nil
	}})
	if err != nil || len(r.Written) != 0 || len(r.Conflicts) != 0 || r.ReadmePatch != nil {
		t.Errorf("Upgrade = %+v, %v", r, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("wrote %v", entries)
	}
}

// A public config repo runs CI on GitHub-hosted runners only: v0.2.6
// workflows edited to a scale set cannot move into ci.runner, and upgrade
// refuses before it writes anything.
func TestUpgrade_PublicScaleSetRefused(t *testing.T) {
	dir := seedV026(t, "public")
	for _, f := range []string{ciWorkflow, rotateWorkflow} {
		editFile(t, dir, f, "runs-on: ubuntu-latest", "runs-on: example-runner-set", -1)
	}
	before := tree(t, dir)
	_, err := Upgrade(dir, loadCfg(t, dir), upgradeOpts())
	if err == nil || !strings.Contains(err.Error(), "GitHub-hosted") {
		t.Fatalf("Upgrade error = %v, want the GitHub-hosted rule", err)
	}
	after := tree(t, dir)
	if len(after) != len(before) {
		t.Errorf("files %d -> %d", len(before), len(after))
	}
	for p, b := range before {
		if string(after[p]) != string(b) {
			t.Errorf("%s changed", p)
		}
	}
}

// sameTree fails the test for every file under dir that differs from before
// (a tree(t, dir) taken earlier), was added or is gone.
func sameTree(t *testing.T, dir string, before map[string][]byte) {
	t.Helper()
	after := tree(t, dir)
	for p := range after {
		if _, ok := before[p]; !ok {
			t.Errorf("%s was written", p)
		}
	}
	for p, b := range before {
		if got, ok := after[p]; !ok || string(got) != string(b) {
			t.Errorf("%s changed", p)
		}
	}
}

// runsOnEdits are v0.2.6 workflows whose runs-on values do not name one
// runner: edited in one job, in one workflow, to two values, or to a form
// that is not one label. want are the lines the refusal must name;
// conflicts are the workflows that differ from v0.2.6 in more than the
// value of a runs-on line, so an upgrade that goes on leaves them alone.
var runsOnEdits = []struct {
	name      string
	edit      func(t *testing.T, dir string)
	want      []string
	conflicts []string
}{
	{"one job of one workflow", func(t *testing.T, dir string) {
		editFile(t, dir, ciWorkflow, "runs-on: ubuntu-latest", "runs-on: example-runner-set", 1)
	}, []string{ciWorkflow + ":43: runs-on: example-runner-set", ciWorkflow + ":76: runs-on: ubuntu-latest", rotateWorkflow + ":36: runs-on: ubuntu-latest"}, nil},
	{"one workflow of two", func(t *testing.T, dir string) {
		editFile(t, dir, ciWorkflow, "runs-on: ubuntu-latest", "runs-on: example-runner-set", -1)
	}, []string{ciWorkflow + ":165: runs-on: example-runner-set", rotateWorkflow + ":58: runs-on: ubuntu-latest"}, nil},
	{"another value in each workflow", func(t *testing.T, dir string) {
		editFile(t, dir, ciWorkflow, "runs-on: ubuntu-latest", "runs-on: example-runner-set", -1)
		editFile(t, dir, rotateWorkflow, "runs-on: ubuntu-latest", "runs-on: example-runner-two", -1)
	}, []string{ciWorkflow + ":43: runs-on: example-runner-set", rotateWorkflow + ":36: runs-on: example-runner-two"}, nil},
	{"a list", func(t *testing.T, dir string) {
		for _, f := range []string{ciWorkflow, rotateWorkflow} {
			editFile(t, dir, f, "runs-on: ubuntu-latest", "runs-on: [self-hosted, linux]", -1)
		}
	}, []string{ciWorkflow + ":43: runs-on: [self-hosted, linux] (not one runner label)", rotateWorkflow + ":58: runs-on: [self-hosted, linux] (not one runner label)"}, nil},
	{"an expression", func(t *testing.T, dir string) {
		for _, f := range []string{ciWorkflow, rotateWorkflow} {
			editFile(t, dir, f, "runs-on: ubuntu-latest", "runs-on: ${{ vars.RUNNER }}", -1)
		}
	}, []string{ciWorkflow + ":43: runs-on: ${{ vars.RUNNER }} (not one runner label)"}, nil},
	{"the generic self-hosted label", func(t *testing.T, dir string) {
		for _, f := range []string{ciWorkflow, rotateWorkflow} {
			editFile(t, dir, f, "runs-on: ubuntu-latest", "runs-on: self-hosted", -1)
		}
	}, []string{ciWorkflow + ":43: runs-on: self-hosted (not one runner label)"}, nil},
	{"a block in one job", func(t *testing.T, dir string) {
		editFile(t, dir, rotateWorkflow, "    runs-on: ubuntu-latest\n", "    runs-on:\n      - self-hosted\n      - linux\n", 1)
	}, []string{rotateWorkflow + ":36: runs-on: (not one runner label)", rotateWorkflow + ":60: runs-on: ubuntu-latest"}, []string{rotateWorkflow}},
	{"another hand edit, and a runner in that workflow only", func(t *testing.T, dir string) {
		editFile(t, dir, ciWorkflow, `cron: "23 5 * * *"`, `cron: "0 1 * * *"`, 1)
		editFile(t, dir, ciWorkflow, "runs-on: ubuntu-latest", "runs-on: example-runner-set", -1)
	}, []string{ciWorkflow + ":43: runs-on: example-runner-set", rotateWorkflow + ":36: runs-on: ubuntu-latest"}, []string{ciWorkflow}},
}

// v0.2.6 workflows that do not run on one runner give upgrade no ci.runner
// to take: without an explicit one it refuses before it writes anything
// (no <file>.new rendered with a runner the owner never chose), names every
// runs-on line and both ways out.
func TestUpgrade_DisagreeingRunsOnRefused(t *testing.T) {
	for _, c := range runsOnEdits {
		t.Run(c.name, func(t *testing.T) {
			dir := seedV026(t, "private")
			c.edit(t, dir)
			before := tree(t, dir)
			cfg := loadCfg(t, dir)
			for name, err := range map[string]error{
				"CheckUpgrade": CheckUpgrade(dir, cfg, upgradeOpts()),
				"Upgrade":      func() error { _, err := Upgrade(dir, cfg, upgradeOpts()); return err }(),
			} {
				if err == nil {
					t.Fatalf("%s accepted workflows that do not run on one runner", name)
				}
				for _, want := range append([]string{"nothing was written", "the same", "set ci.runner in " + config.FileName, "run upgrade again"}, c.want...) {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("%s error lacks %q:\n%v", name, want, err)
					}
				}
			}
			sameTree(t, dir, before)
		})
	}
}

// The same workflows with an explicit ci.runner: upgrade goes on with it.
// A workflow that differs from v0.2.6 in runs-on only is replaced, the
// callers carry ci.runner, and a note names what was not carried over.
func TestUpgrade_DisagreeingRunsOnWithExplicitRunner(t *testing.T) {
	for _, c := range runsOnEdits {
		t.Run(c.name, func(t *testing.T) {
			dir := seedV026(t, "private")
			c.edit(t, dir)
			writeFile(t, dir, config.FileName, append(readFile(t, dir, config.FileName), "ci:\n  runner: example-runner-three\n"...))
			cfg := loadCfg(t, dir)
			if err := CheckUpgrade(dir, cfg, upgradeOpts()); err != nil {
				t.Fatalf("CheckUpgrade: %v", err)
			}
			r, err := Upgrade(dir, cfg, upgradeOpts())
			if err != nil {
				t.Fatalf("Upgrade: %v", err)
			}
			if r.Runner != "example-runner-three" || loadCfg(t, dir).CI.Runner != "example-runner-three" {
				t.Errorf("Runner = %q, ci.runner = %q, want example-runner-three", r.Runner, loadCfg(t, dir).CI.Runner)
			}
			fresh := freshRender(t, "private", "example-runner-three")
			wantConflicts := c.conflicts
			if !slices.Equal(r.Conflicts, wantConflicts) {
				t.Fatalf("Conflicts = %v, want %v", r.Conflicts, wantConflicts)
			}
			for _, f := range []string{ciWorkflow, rotateWorkflow} {
				got := f
				if slices.Contains(wantConflicts, f) {
					got += ".new"
				}
				if string(readFile(t, dir, got)) != string(fresh[f]) {
					t.Errorf("%s is not the render with ci.runner:\n%s", got, readFile(t, dir, got))
				}
			}
			notes := strings.Join(r.Notes, "\n")
			if !strings.Contains(notes, "ci.runner example-runner-three") {
				t.Errorf("Notes %q do not say that ci.runner won", r.Notes)
			}
			// Each value the workflows ran on is named.
			for _, w := range c.want {
				_, v, _ := strings.Cut(w, ": runs-on:")
				v = strings.TrimSpace(strings.TrimSuffix(v, " (not one runner label)"))
				if v != "" && !strings.Contains(notes, v) {
					t.Errorf("Notes %q do not name %q", r.Notes, v)
				}
			}
		})
	}
}

// A quoted runs-on and one with a trailing comment are still one label: it
// moves into ci.runner as the plain label.
func TestUpgrade_RunsOnQuotedOrCommented(t *testing.T) {
	dir := seedV026(t, "private")
	editFile(t, dir, ciWorkflow, "runs-on: ubuntu-latest", `runs-on: "example-runner-set"`, -1)
	editFile(t, dir, rotateWorkflow, "runs-on: ubuntu-latest", "runs-on: example-runner-set # the scale set", -1)
	r := runUpgrade(t, dir)
	if len(r.Conflicts) != 0 || r.Runner != "example-runner-set" {
		t.Fatalf("Conflicts %v Runner %q, want none and example-runner-set", r.Conflicts, r.Runner)
	}
	if got := loadCfg(t, dir).CI.Runner; got != "example-runner-set" {
		t.Errorf("ci.runner = %q, want example-runner-set", got)
	}
	assertManagedMatch(t, dir, freshRender(t, "private", "example-runner-set"))
}

// toPublic upgrades a v0.2.6 private config repo (which gains a managed
// adopt.yml) and then narrows it to scope public, where adopt.yml is
// rendered too since v0.5.0 (with GHYAML_STATE_REPO).
func toPublic(t *testing.T) string {
	t.Helper()
	dir := seedV026(t, "private")
	runUpgrade(t, dir)
	if managed, intact := checkHeader(readFile(t, dir, adoptWorkflow)); !managed || !intact {
		t.Fatal("the private upgrade did not leave a managed adopt.yml")
	}
	editFile(t, dir, config.FileName, "visibility: private", "visibility: public", 1)
	return dir
}

// publicAdopt is the adopt.yml a fresh scope public Init writes at
// upgradeVersion; it passes GHYAML_STATE_REPO.
func publicAdopt(t *testing.T) []byte {
	t.Helper()
	want := freshRender(t, "public", "")[adoptWorkflow]
	if !strings.Contains(string(want), "GHYAML_STATE_REPO: ${{ secrets.GHYAML_STATE_REPO }}") {
		t.Fatalf("the public adopt render does not pass GHYAML_STATE_REPO:\n%s", want)
	}
	return want
}

// A public config repo as v0.4.2 left it (its callers current, no
// adopt.yml, since v0.4.2 rendered none in scope public) gets the public
// adopt caller, and nothing else; a second run writes nothing.
func TestUpgrade_PublicAddsAdopt(t *testing.T) {
	useFakeGo(t)
	dir := filepath.Join(t.TempDir(), "github-config")
	o := gitOpts("public")
	o.EngineVersion = upgradeVersion
	if err := Init(dir, o); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(adoptWorkflow))); err != nil {
		t.Fatal(err)
	}
	r := runUpgrade(t, dir)
	if !slices.Equal(r.Written, []string{adoptWorkflow}) || len(r.Conflicts) != 0 || len(r.Stale) != 0 || len(r.Removed) != 0 || r.ReadmePatch != nil {
		t.Fatalf("report = %+v, want adopt.yml written and nothing else", r)
	}
	if got := readFile(t, dir, adoptWorkflow); string(got) != string(publicAdopt(t)) {
		t.Errorf("adopt.yml differs from the public render:\n%s", got)
	}
	assertManagedMatch(t, dir, freshRender(t, "public", ""))
	if n := newFiles(t, dir); len(n) != 0 {
		t.Errorf(".new files %v", n)
	}
	before := tree(t, dir)
	if r := runUpgrade(t, dir); len(r.Written) != 0 || len(r.Removed) != 0 || len(r.Conflicts) != 0 || len(r.Stale) != 0 {
		t.Errorf("second run: %+v", r)
	}
	sameTree(t, dir, before)
}

// repos.visibility moved from private to public: the managed adopt.yml is
// rewritten into the public caller, not removed.
func TestUpgrade_ScopeChangeRewritesManagedAdopt(t *testing.T) {
	dir := toPublic(t)
	r := runUpgrade(t, dir)
	if len(r.Removed) != 0 || len(r.Conflicts) != 0 || len(r.Stale) != 0 || !slices.Contains(r.Written, adoptWorkflow) {
		t.Fatalf("Removed %v Conflicts %v Stale %v Written %v, want adopt.yml written and nothing removed", r.Removed, r.Conflicts, r.Stale, r.Written)
	}
	if got := readFile(t, dir, adoptWorkflow); string(got) != string(publicAdopt(t)) {
		t.Errorf("adopt.yml differs from the public render:\n%s", got)
	}
	assertManagedMatch(t, dir, freshRender(t, "public", ""))
	if n := newFiles(t, dir); len(n) != 0 {
		t.Errorf(".new files %v", n)
	}
	if r := runUpgrade(t, dir); len(r.Removed) != 0 || len(r.Written) != 0 || len(r.Stale) != 0 || len(r.Conflicts) != 0 {
		t.Errorf("second run: Removed %v Written %v Stale %v Conflicts %v", r.Removed, r.Written, r.Stale, r.Conflicts)
	}
}

// A hand-edited adopt.yml is a conflict like any managed file the scope
// renders: upgrade leaves it, writes adopt.yml.new (the public render) and
// reports it, on every run; nothing is removed or stale.
func TestUpgrade_ScopeChangeHandEditedAdoptConflicts(t *testing.T) {
	dir := toPublic(t)
	edited := strings.Replace(string(readFile(t, dir, adoptWorkflow)), "name: adopt", "name: adopT", 1)
	writeFile(t, dir, adoptWorkflow, []byte(edited))
	if managed, intact := checkHeader([]byte(edited)); !managed || intact {
		t.Fatal("the edit did not break the render hash")
	}
	want := publicAdopt(t)
	for i := range 2 {
		r := runUpgrade(t, dir)
		if !slices.Equal(r.Conflicts, []string{adoptWorkflow}) || len(r.Removed) != 0 || len(r.Stale) != 0 {
			t.Fatalf("run %d: Conflicts %v Removed %v Stale %v, want adopt.yml a conflict only", i+1, r.Conflicts, r.Removed, r.Stale)
		}
		if got := readFile(t, dir, adoptWorkflow); string(got) != edited {
			t.Errorf("run %d: the hand-edited adopt.yml was changed", i+1)
		}
		if n := newFiles(t, dir); !slices.Equal(n, []string{adoptWorkflow + ".new"}) {
			t.Errorf("run %d: .new files %v, want adopt.yml.new only", i+1, n)
		}
		if got := readFile(t, dir, adoptWorkflow+".new"); string(got) != string(want) {
			t.Errorf("run %d: adopt.yml.new differs from the public render:\n%s", i+1, got)
		}
	}
}

// A file at that path that upgrade never wrote (no managed header) is the
// owner's: in scope public, which now renders adopt.yml, it is a conflict.
// It is never changed; the render goes to adopt.yml.new.
func TestUpgrade_ScopePublicOwnAdoptFileConflicts(t *testing.T) {
	dir := seedV026(t, "public")
	own := []byte("name: adopt\non: workflow_dispatch\njobs: {}\n")
	writeFile(t, dir, adoptWorkflow, own)
	want := publicAdopt(t)
	for i := range 2 {
		r := runUpgrade(t, dir)
		if !slices.Equal(r.Conflicts, []string{adoptWorkflow}) || len(r.Removed) != 0 || len(r.Stale) != 0 {
			t.Fatalf("run %d: Conflicts %v Removed %v Stale %v, want adopt.yml a conflict only", i+1, r.Conflicts, r.Removed, r.Stale)
		}
		if got := readFile(t, dir, adoptWorkflow); string(got) != string(own) {
			t.Errorf("run %d: the owner's own adopt.yml was changed", i+1)
		}
		if n := newFiles(t, dir); !slices.Equal(n, []string{adoptWorkflow + ".new"}) {
			t.Errorf("run %d: .new files %v, want adopt.yml.new only", i+1, n)
		}
		if got := readFile(t, dir, adoptWorkflow+".new"); string(got) != string(want) {
			t.Errorf("run %d: adopt.yml.new differs from the public render:\n%s", i+1, got)
		}
	}
}

// scopedWorkflow is a test-only managed workflow that scope public does not
// render (ruling R6): no shipped file is scope-gated since v0.5.0, but
// upgrade keeps its removal path, and these tests keep it honest.
const scopedWorkflow = ".github/workflows/scoped.yml"

// withScopedWorkflow adds scopedWorkflow to files and managedFiles for the
// test and restores both after it.
func withScopedWorkflow(t *testing.T) {
	t.Helper()
	savedFiles, savedManaged := files, managedFiles
	files = append(slices.Clip(files), file{tmpl: "workflow-adopt.yml.tmpl", path: scopedWorkflow, kind: "user", notPublic: true})
	managedFiles = append(slices.Clip(managedFiles), scopedWorkflow)
	t.Cleanup(func() { files, managedFiles = savedFiles, savedManaged })
}

// toPublicScoped is toPublic with scopedWorkflow: the private upgrade
// leaves it managed, and the scope then narrows to public.
func toPublicScoped(t *testing.T) string {
	t.Helper()
	withScopedWorkflow(t)
	dir := toPublic(t)
	if managed, intact := checkHeader(readFile(t, dir, scopedWorkflow)); !managed || !intact {
		t.Fatal("the private upgrade did not leave a managed scoped.yml")
	}
	return dir
}

// A managed file the new scope does not render is removed and reported.
func TestUpgrade_RemovesManagedFileTheScopeNoLongerRenders(t *testing.T) {
	dir := toPublicScoped(t)
	r := runUpgrade(t, dir)
	if !slices.Equal(r.Removed, []string{scopedWorkflow}) || len(r.Conflicts) != 0 || len(r.Stale) != 0 {
		t.Fatalf("Removed %v Conflicts %v Stale %v, want scoped.yml removed and no conflict", r.Removed, r.Conflicts, r.Stale)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(scopedWorkflow))); !os.IsNotExist(err) {
		t.Errorf("scoped.yml is still there (stat: %v)", err)
	}
	assertManagedMatch(t, dir, freshRender(t, "public", ""))
	if n := newFiles(t, dir); len(n) != 0 {
		t.Errorf(".new files %v", n)
	}
	if r := runUpgrade(t, dir); len(r.Removed) != 0 || len(r.Written) != 0 || len(r.Stale) != 0 {
		t.Errorf("second run: Removed %v Written %v Stale %v", r.Removed, r.Written, r.Stale)
	}
}

// A hand-edited file the new scope does not render is the owner's work:
// upgrade leaves it, writes no .new (there is no render to merge) and
// reports it as stale, on every run.
func TestUpgrade_KeepsHandEditedFileTheScopeNoLongerRenders(t *testing.T) {
	dir := toPublicScoped(t)
	edited := strings.Replace(string(readFile(t, dir, scopedWorkflow)), "name: adopt", "name: adopT", 1)
	writeFile(t, dir, scopedWorkflow, []byte(edited))
	if managed, intact := checkHeader([]byte(edited)); !managed || intact {
		t.Fatal("the edit did not break the render hash")
	}
	for i := range 2 {
		r := runUpgrade(t, dir)
		if !slices.Equal(r.Stale, []string{scopedWorkflow}) || len(r.Removed) != 0 || len(r.Conflicts) != 0 {
			t.Fatalf("run %d: Stale %v Removed %v Conflicts %v, want scoped.yml stale only", i+1, r.Stale, r.Removed, r.Conflicts)
		}
		if got := readFile(t, dir, scopedWorkflow); string(got) != edited {
			t.Errorf("run %d: the hand-edited scoped.yml was changed", i+1)
		}
		if n := newFiles(t, dir); len(n) != 0 {
			t.Errorf("run %d: .new files %v", i+1, n)
		}
	}
}

// migrateAndUpgrade does what the upgrade command does to dir: migrate, then
// Upgrade, told whether the config had a ci.runner before.
func migrateAndUpgrade(t *testing.T, dir string) UpgradeReport {
	t.Helper()
	o := upgradeOpts()
	o.RunnerDefaulted = loadCfg(t, dir).CI.Runner == ""
	if _, err := migrate.Run(dir, "v0.2.6", upgradeVersion); err != nil {
		t.Fatal(err)
	}
	r, err := Upgrade(dir, loadCfg(t, dir), o)
	if err != nil {
		t.Fatalf("Upgrade: %v", err)
	}
	return r
}

// upgrade writes such a runner quoted too: taken from a v0.2.6 workflow
// (where it has to be quoted to be a label) and from an explicit ci.runner.
func TestUpgrade_RunnerThatLooksLikeAnotherYAMLType(t *testing.T) {
	for _, runner := range yamlLikeRunners {
		t.Run("from runs-on "+runner, func(t *testing.T) {
			dir := seedV026(t, "private")
			for _, f := range []string{ciWorkflow, rotateWorkflow} {
				editFile(t, dir, f, "runs-on: ubuntu-latest", `runs-on: "`+runner+`"`, -1)
			}
			if r := migrateAndUpgrade(t, dir); len(r.Conflicts) != 0 || r.Runner != runner {
				t.Fatalf("Conflicts %v Runner %q", r.Conflicts, r.Runner)
			}
			checkRunnerReadBack(t, dir, upgradeVersion, runner)
		})
		t.Run("explicit "+runner, func(t *testing.T) {
			dir := seedV026(t, "private")
			writeFile(t, dir, config.FileName, append(readFile(t, dir, config.FileName), "ci:\n  runner: \""+runner+"\"\n"...))
			if r := migrateAndUpgrade(t, dir); len(r.Conflicts) != 0 || r.Runner != runner {
				t.Fatalf("Conflicts %v Runner %q", r.Conflicts, r.Runner)
			}
			checkRunnerReadBack(t, dir, upgradeVersion, runner)
		})
	}
}

// setCIRunner fills a bare `ci:` (null), which config.Load reads as an
// empty ci block, instead of refusing it as "not a mapping".
func TestSetCIRunner_NullCI(t *testing.T) {
	for _, null := range []string{"ci:\n", "ci: ~\n", "ci: # where CI runs\n"} {
		dir := t.TempDir()
		head := "# a header\nowner: example-user\nkind: user\nstate:\n  mode: git\n"
		if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(head+null), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := setCIRunner(dir, "example-runner-set"); err != nil {
			t.Fatalf("%q: %v", null, err)
		}
		got := string(readFile(t, dir, config.FileName))
		cfg, err := config.Load(dir)
		if err != nil || cfg.CI.Runner != "example-runner-set" {
			t.Errorf("%q: ci.runner %q, err %v:\n%s", null, cfg.CI.Runner, err, got)
		}
		if !strings.HasPrefix(got, head) || strings.Contains(null, "#") != strings.Contains(got, "# where CI runs") {
			t.Errorf("%q: the rest of the file changed:\n%s", null, got)
		}
	}
}

// initOrgGit is an org config repo in state git as init writes it without a
// runner: no callers, a dependabot.yml without the managed header.
func initOrgGit(t *testing.T) string {
	t.Helper()
	useFakeGo(t)
	dir := filepath.Join(t.TempDir(), "github-config")
	if err := Init(dir, orgGitOpts("")); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return dir
}

// An org config repo that sets ci.runner gets the three callers (adopt and
// rotate since v0.5.0) and a managed dependabot.yml from upgrade: the
// headerless dependabot.yml init wrote is taken over, with no .new file and
// no README patch.
func TestUpgrade_OrgAddsCallers(t *testing.T) {
	dir := initOrgGit(t)
	if err := setCIRunner(dir, testRunner); err != nil {
		t.Fatal(err)
	}
	rep, err := Upgrade(dir, loadCfg(t, dir), upgradeOpts())
	if err != nil {
		t.Fatalf("Upgrade: %v", err)
	}
	for _, p := range []string{ciWorkflow, rotateWorkflow, adoptWorkflow, ".github/dependabot.yml"} {
		if !slices.Contains(rep.Written, p) {
			t.Errorf("Written = %v, want %s", rep.Written, p)
		}
	}
	if len(rep.Conflicts) != 0 || len(rep.Stale) != 0 || rep.ReadmePatch != nil {
		t.Errorf("report = %+v, want no conflicts, stale files or README patch", rep)
	}
	if n := newFiles(t, dir); len(n) != 0 {
		t.Errorf(".new files %v", n)
	}
	o := orgGitOpts(testRunner)
	o.EngineVersion = upgradeVersion
	fresh := scaffoldedWith(t, o)
	assertManagedMatch(t, dir, fresh)
	if !strings.Contains(strings.Join(rep.Notes, "\n"), "README.md is not managed") {
		t.Errorf("notes %q lack the README note", rep.Notes)
	}
}

// An org caller rendered by v0.4.0 (testdata/v0.4.0/org, made by the v0.4.0
// template at upgradeVersion: same version, same pin) passes the App ID
// secrets GHYAML_*_APP_ID. upgrade rewrites it, as an intact managed file,
// into the caller that passes GHYAML_*_APP_CLIENT_ID, with no conflict.
func TestUpgrade_OrgV040CallerGetsClientIDs(t *testing.T) {
	dir := initOrgGit(t)
	if err := setCIRunner(dir, testRunner); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join("testdata", "v0.4.0", "org", "github-as-code.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(old), "GHYAML_READ_APP_ID: ${{ secrets.GHYAML_READ_APP_ID }}") {
		t.Fatalf("fixture is not the v0.4.0 org caller:\n%s", old)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, ciWorkflow, old)
	rep := runUpgrade(t, dir)
	if !slices.Contains(rep.Written, ciWorkflow) || len(rep.Conflicts) != 0 {
		t.Fatalf("Written %v Conflicts %v, want the caller written with no conflict", rep.Written, rep.Conflicts)
	}
	o := orgGitOpts(testRunner)
	o.EngineVersion = upgradeVersion
	fresh := scaffoldedWith(t, o)
	got := readFile(t, dir, ciWorkflow)
	if string(got) != string(fresh[ciWorkflow]) {
		t.Errorf("caller differs from a fresh render:\n%s", got)
	}
	w := parseWorkflow(t, got)
	for jn, job := range w.Jobs {
		sec, _ := job.Secrets.(map[string]any)
		for _, n := range []string{"GHYAML_READ_APP_CLIENT_ID", "GHYAML_WRITE_APP_CLIENT_ID"} {
			if sec[n] != "${{ secrets."+n+" }}" {
				t.Errorf("job %s secret %s = %v", jn, n, sec[n])
			}
		}
		for _, n := range []string{"GHYAML_READ_APP_ID", "GHYAML_WRITE_APP_ID"} {
			if _, ok := sec[n]; ok {
				t.Errorf("job %s still passes %s", jn, n)
			}
		}
	}
}

// A second upgrade of the org repo writes nothing.
func TestUpgrade_OrgIdempotent(t *testing.T) {
	dir := initOrgGit(t)
	if err := setCIRunner(dir, testRunner); err != nil {
		t.Fatal(err)
	}
	if _, err := Upgrade(dir, loadCfg(t, dir), upgradeOpts()); err != nil {
		t.Fatal(err)
	}
	before := tree(t, dir)
	rep, err := Upgrade(dir, loadCfg(t, dir), upgradeOpts())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Written) != 0 || len(rep.Conflicts) != 0 || len(rep.Notes) != 0 {
		t.Errorf("second upgrade: %+v", rep)
	}
	sameTree(t, dir, before)
}

// An org repo without ci.runner has no callers: upgrade leaves it alone.
func TestUpgrade_OrgWithoutRunnerNoop(t *testing.T) {
	dir := initOrgGit(t)
	before := tree(t, dir)
	rep, err := Upgrade(dir, loadCfg(t, dir), UpgradeOptions{Version: upgradeVersion, ResolveSHA: func(string) (string, error) {
		t.Error("resolver called for a config without callers")
		return placeholderSHA, nil
	}})
	if err != nil || len(rep.Written) != 0 || len(rep.Conflicts) != 0 || len(rep.Notes) != 0 || rep.ReadmePatch != nil {
		t.Errorf("Upgrade = %+v, %v", rep, err)
	}
	if err := CheckUpgrade(dir, loadCfg(t, dir), upgradeOpts()); err != nil {
		t.Errorf("CheckUpgrade: %v", err)
	}
	sameTree(t, dir, before)
}

// A headerless dependabot.yml that is not the pre-CI render was edited by
// hand: it stays, with dependabot.yml.new beside it.
func TestUpgrade_OrgHandEditedDependabotConflicts(t *testing.T) {
	dir := initOrgGit(t)
	editFile(t, dir, ".github/dependabot.yml", "interval: weekly", "interval: daily", 1)
	edited := readFile(t, dir, ".github/dependabot.yml")
	if err := setCIRunner(dir, testRunner); err != nil {
		t.Fatal(err)
	}
	rep, err := Upgrade(dir, loadCfg(t, dir), upgradeOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.Conflicts, []string{".github/dependabot.yml"}) {
		t.Errorf("Conflicts = %v, want dependabot.yml", rep.Conflicts)
	}
	if string(readFile(t, dir, ".github/dependabot.yml")) != string(edited) {
		t.Error("the hand-edited dependabot.yml was overwritten")
	}
	if n := newFiles(t, dir); !slices.Equal(n, []string{".github/dependabot.yml.new"}) {
		t.Errorf(".new files %v", n)
	}
}

// setUnsafe sets ci.unsafe in dir's github-yaml.yaml by text, the way an
// owner edits it: added as the last key of the ci block, or replaced.
func setUnsafe(t *testing.T, dir, v string) {
	t.Helper()
	b := string(readFile(t, dir, config.FileName))
	if i := strings.Index(b, "  unsafe: "); i >= 0 {
		j := i + strings.Index(b[i:], "\n")
		b = b[:i] + "  unsafe: " + v + b[j:]
	} else {
		if !strings.Contains(b, "\nci:\n") {
			t.Fatalf("%s has no ci block:\n%s", config.FileName, b)
		}
		b = strings.TrimRight(b, "\n") + "\n  unsafe: " + v + "\n"
	}
	writeFile(t, dir, config.FileName, []byte(b))
}

// upgrade renders the caller from ci.unsafe: auto adds with.unsafe: auto,
// and going back to hold renders the caller of a config without the key
// again, byte for byte. github-yaml.yaml keeps the owner's value.
func TestUpgrade_CIUnsafe(t *testing.T) {
	for name, init := range map[string]func(t *testing.T) string{
		"user private": func(t *testing.T) string {
			useFakeGo(t)
			dir := filepath.Join(t.TempDir(), "github-config")
			o := gitOpts("private")
			o.EngineVersion = upgradeVersion
			if err := Init(dir, o); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"org": func(t *testing.T) string {
			dir := initOrgGit(t)
			if err := setCIRunner(dir, testRunner); err != nil {
				t.Fatal(err)
			}
			if _, err := Upgrade(dir, loadCfg(t, dir), upgradeOpts()); err != nil {
				t.Fatal(err)
			}
			return dir
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := init(t)
			holdCaller := readFile(t, dir, ciWorkflow)
			setUnsafe(t, dir, "auto")
			autoCfg := readFile(t, dir, config.FileName)
			r := runUpgrade(t, dir)
			if !slices.Contains(r.Written, ciWorkflow) || slices.Contains(r.Written, config.FileName) || len(r.Conflicts) != 0 {
				t.Errorf("auto: Written %v Conflicts %v, want the caller only", r.Written, r.Conflicts)
			}
			if got := readFile(t, dir, config.FileName); string(got) != string(autoCfg) {
				t.Errorf("auto: github-yaml.yaml changed:\n%s", got)
			}
			w := parseWorkflow(t, readFile(t, dir, ciWorkflow))
			for jn, job := range w.Jobs {
				if job.With["unsafe"] != "auto" {
					t.Errorf("auto: caller job %s with = %v, want unsafe auto", jn, job.With)
				}
			}
			if r := runUpgrade(t, dir); len(r.Written) != 0 || len(r.Conflicts) != 0 {
				t.Errorf("auto, second run: Written %v Conflicts %v", r.Written, r.Conflicts)
			}
			setUnsafe(t, dir, "hold")
			runUpgrade(t, dir)
			if got := readFile(t, dir, ciWorkflow); string(got) != string(holdCaller) {
				t.Errorf("hold: caller differs from the caller without ci.unsafe:\n%s", got)
			}
			if c := loadCfg(t, dir); c.CI.Unsafe != config.UnsafeHold {
				t.Errorf("hold: ci.unsafe = %q", c.CI.Unsafe)
			}
		})
	}
}

// When upgrade writes ci.runner (the runner taken from v0.2.6 workflows),
// it keeps an existing ci.unsafe and its comments.
func TestUpgrade_CIUnsafeKeptWhenRunnerWritten(t *testing.T) {
	dir := seedV026(t, "private")
	for _, f := range []string{ciWorkflow, rotateWorkflow} {
		editFile(t, dir, f, "runs-on: ubuntu-latest", "runs-on: example-runner-set", -1)
	}
	writeFile(t, dir, config.FileName, append(readFile(t, dir, config.FileName), "ci:\n  # apply unsafe plans on merge\n  unsafe: auto\n"...))
	r := migrateAndUpgrade(t, dir)
	if !slices.Contains(r.Written, config.FileName) || r.Runner != "example-runner-set" {
		t.Fatalf("Written %v Runner %q, want github-yaml.yaml written with the runner", r.Written, r.Runner)
	}
	cfg := string(readFile(t, dir, config.FileName))
	if c := loadCfg(t, dir); c.Unsafe() != config.UnsafeAuto || c.CI.Runner != "example-runner-set" {
		t.Errorf("ci = %+v, want runner example-runner-set and unsafe auto:\n%s", c.CI, cfg)
	}
	if !strings.Contains(cfg, "# apply unsafe plans on merge") {
		t.Errorf("the ci.unsafe comment is gone:\n%s", cfg)
	}
	w := parseWorkflow(t, readFile(t, dir, ciWorkflow))
	for jn, job := range w.Jobs {
		if job.With["unsafe"] != "auto" {
			t.Errorf("caller job %s with = %v, want unsafe auto", jn, job.With)
		}
	}
}

// Opting in and out changes only the engine's Dependabot ownership. The
// stamped file remains intact, allowing subsequent upgrade runs.
func TestUpgrade_CIEngineUpdates(t *testing.T) {
	for _, scope := range []string{"public", "private"} {
		t.Run(scope, func(t *testing.T) {
			useFakeGo(t)
			dir := filepath.Join(t.TempDir(), "github-config")
			o := gitOpts(scope)
			o.EngineVersion = upgradeVersion
			if err := Init(dir, o); err != nil {
				t.Fatal(err)
			}
			const dep = ".github/dependabot.yml"
			const caller = ".github/workflows/updatecli-engine.yml"
			if _, err := os.Stat(filepath.Join(dir, caller)); !os.IsNotExist(err) {
				t.Fatalf("default caller present: %v", err)
			}
			before := readFile(t, dir, dep)
			if strings.Contains(string(before), "ignore:") {
				t.Fatal("default unexpectedly ignores a dependency")
			}
			original := readFile(t, dir, config.FileName)
			editFile(t, dir, config.FileName, "  watch: []", "  watch: []\n  engine_updates: updatecli", 1)
			r := runUpgrade(t, dir)
			if len(r.Conflicts) != 0 || !slices.Contains(r.Written, dep) || !slices.Contains(r.Written, caller) {
				t.Fatalf("upgrade wrote %v, conflicts %v", r.Written, r.Conflicts)
			}
			got := readFile(t, dir, dep)
			gotCaller := readFile(t, dir, caller)
			if managed, intact := checkHeader(gotCaller); !managed || !intact {
				t.Fatal("Updatecli caller not correctly stamped")
			}
			if !strings.Contains(string(gotCaller), ".github/workflows/ghyaml-updatecli.yml@") || !strings.Contains(string(gotCaller), "GHYAML_UPDATE_APP_KEY: ${{ secrets.GHYAML_UPDATE_APP_KEY }}") ||
				!strings.Contains(string(gotCaller), "      runner: "+loadCfg(t, dir).Runner()+"\n") {
				t.Errorf("Updatecli caller unexpectedly rendered:\n%s", gotCaller)
			}
			want := "    ignore:\n      - dependency-name: " + o.EnginePath() + "\n"
			if !strings.Contains(string(got), want) || !strings.Contains(string(got), "- dependency-type: all") {
				t.Errorf("unexpected Dependabot policy:\n%s", got)
			}
			if managed, intact := checkHeader(got); !managed || !intact {
				t.Fatal("generated file was not correctly stamped")
			}
			if r := runUpgrade(t, dir); len(r.Written) != 0 || len(r.Conflicts) != 0 {
				t.Errorf("second upgrade wrote %v, conflicts %v", r.Written, r.Conflicts)
			}
			writeFile(t, dir, config.FileName, original)
			r = runUpgrade(t, dir)
			if !slices.Contains(r.Removed, caller) {
				t.Errorf("opt-out did not remove caller: %v", r.Removed)
			}
			if _, err := os.Stat(filepath.Join(dir, caller)); !os.IsNotExist(err) {
				t.Fatalf("opt-out caller still present: %v", err)
			}
			if got := readFile(t, dir, dep); string(got) != string(before) {
				t.Errorf("default was not restored:\n%s", got)
			}
		})
	}
}

// An org config repo initialised without CI that turns on ci.runner and
// ci.engine_updates in one step still has the pre-CI dependabot.yml, which
// never had the engine ignore: upgrade takes it over like any other pre-CI
// file, with no conflict and no .new.
func TestUpgrade_OrgPreCIWithEngineUpdates(t *testing.T) {
	dir := initOrgGit(t)
	const dep = ".github/dependabot.yml"
	const caller = ".github/workflows/updatecli-engine.yml"
	if managed, _ := checkHeader(readFile(t, dir, dep)); managed {
		t.Fatal("the pre-CI dependabot.yml already carries the managed header")
	}
	if err := setCIRunner(dir, testRunner); err != nil {
		t.Fatal(err)
	}
	editFile(t, dir, config.FileName, "  watch: []", "  watch: []\n  engine_updates: updatecli", 1)
	rep, err := Upgrade(dir, loadCfg(t, dir), upgradeOpts())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Conflicts) != 0 {
		t.Errorf("Conflicts = %v, want none", rep.Conflicts)
	}
	if n := newFiles(t, dir); len(n) != 0 {
		t.Errorf(".new files %v, want none", n)
	}
	for _, p := range []string{dep, caller, ciWorkflow} {
		if !slices.Contains(rep.Written, p) {
			t.Errorf("Written = %v, want %s", rep.Written, p)
		}
	}
	got := readFile(t, dir, dep)
	if managed, intact := checkHeader(got); !managed || !intact {
		t.Error("dependabot.yml was not taken over with an intact header")
	}
	if !strings.Contains(string(got), "    ignore:\n      - dependency-name: "+InitOptions{}.EnginePath()+"\n") {
		t.Errorf("dependabot.yml does not ignore the engine:\n%s", got)
	}
	// A hand-edited pre-CI file is still a conflict in the same transition.
	dir = initOrgGit(t)
	editFile(t, dir, dep, "interval: weekly", "interval: daily", 1)
	if err := setCIRunner(dir, testRunner); err != nil {
		t.Fatal(err)
	}
	editFile(t, dir, config.FileName, "  watch: []", "  watch: []\n  engine_updates: updatecli", 1)
	if rep, err = Upgrade(dir, loadCfg(t, dir), upgradeOpts()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.Conflicts, []string{dep}) {
		t.Errorf("hand-edited: Conflicts = %v, want %s", rep.Conflicts, dep)
	}
}

// upgrade renders the caller from ci.dependabot_apps: true adds
// with.dependabot_apps and passes the four Dependabot App secrets; removing
// the key renders the caller of a config without it again. The public
// scope, which a user config with public repositories has, is included.
func TestUpgrade_CIDependabotApps(t *testing.T) {
	names := []string{"GHYAML_DEPENDABOT_READ_APP_CLIENT_ID", "GHYAML_DEPENDABOT_READ_APP_KEY",
		"GHYAML_DEPENDABOT_WRITE_APP_CLIENT_ID", "GHYAML_DEPENDABOT_WRITE_APP_KEY"}
	for _, scope := range []string{"private", "public"} {
		t.Run(scope, func(t *testing.T) {
			useFakeGo(t)
			dir := filepath.Join(t.TempDir(), "github-config")
			o := gitOpts(scope)
			o.EngineVersion = upgradeVersion
			if err := Init(dir, o); err != nil {
				t.Fatal(err)
			}
			plain := readFile(t, dir, ciWorkflow)
			if strings.Contains(string(plain), "DEPENDABOT") || strings.Contains(string(plain), "dependabot_apps") {
				t.Fatalf("the caller of a config without ci.dependabot_apps names the Dependabot Apps:\n%s", plain)
			}
			cfg := readFile(t, dir, config.FileName)
			if !strings.Contains(string(cfg), "\nci:\n") {
				t.Fatalf("%s has no ci block:\n%s", config.FileName, cfg)
			}
			writeFile(t, dir, config.FileName, []byte(strings.TrimRight(string(cfg), "\n")+"\n  dependabot_apps: true\n"))
			if !loadCfg(t, dir).CI.DependabotApps {
				t.Fatal("ci.dependabot_apps: true is not loaded")
			}
			r := runUpgrade(t, dir)
			if !slices.Contains(r.Written, ciWorkflow) || len(r.Conflicts) != 0 {
				t.Errorf("Written %v Conflicts %v, want the caller", r.Written, r.Conflicts)
			}
			w := parseWorkflow(t, readFile(t, dir, ciWorkflow))
			for jn, job := range w.Jobs {
				if job.With["dependabot_apps"] != true {
					t.Errorf("caller job %s with = %v, want dependabot_apps true", jn, job.With)
				}
				sec, _ := job.Secrets.(map[string]any)
				for _, n := range names {
					if sec[n] != "${{ secrets."+n+" }}" {
						t.Errorf("caller job %s secret %s = %v", jn, n, sec[n])
					}
				}
			}
			writeFile(t, dir, config.FileName, cfg)
			runUpgrade(t, dir)
			if got := readFile(t, dir, ciWorkflow); string(got) != string(plain) {
				t.Errorf("without the key the caller differs from the plain one:\n%s", got)
			}
		})
	}
}
