package scaffold

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/migrate"
)

// Two well-formed go.sum hashes.
var (
	fakeSum      = "h1:" + strings.Repeat("A", 43) + "="
	fakeGoModSum = "h1:" + strings.Repeat("B", 43) + "="
)

func testRelease(version string) EngineRelease {
	return EngineRelease{Version: version, Commit: placeholderSHA, Sum: fakeSum, GoModSum: fakeGoModSum}
}

// gitIn runs git in dir with a fixed identity and returns its output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// updaterRepo is a committed user config repo of scope at v0.1.0 that opted
// in to the updater. Init runs with the fake go; afterwards PATH is the real
// one again, since update-check reads go.mod with the real go.
func updaterRepo(t *testing.T, scope string) string {
	t.Helper()
	path := os.Getenv("PATH")
	useFakeGo(t)
	dir := filepath.Join(t.TempDir(), "github-config")
	o := gitOpts(scope)
	o.EngineUpdates = config.EngineUpdatesUpdatecli
	if err := Init(dir, o); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", path)
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// engineUpgrade does to dir what the updater's generation does, with the
// real migrate and Upgrade: go.mod and go.sum move to version (the fake
// release's hashes), the config files migrate, the managed files are
// re-rendered, and everything is staged.
func engineUpgrade(t *testing.T, dir, from, version string) UpgradeReport {
	t.Helper()
	editFile(t, dir, "go.mod", enginePath()+" "+from, enginePath()+" "+version, 1)
	writeFile(t, dir, "go.sum", []byte(enginePath()+" "+version+" "+fakeSum+"\n"+enginePath()+" "+version+"/go.mod "+fakeGoModSum+"\n"))
	if _, err := migrate.Run(dir, from, version); err != nil {
		t.Fatal(err)
	}
	rep, err := Upgrade(dir, loadCfg(t, dir), UpgradeOptions{Version: version, ResolveSHA: fakeResolveSHA})
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	return rep
}

func verify(t *testing.T, dir string, rel EngineRelease) []string {
	t.Helper()
	finds, err := VerifyEngineUpdate(dir, rel)
	if err != nil {
		t.Fatal(err)
	}
	return finds
}

// wantFinding fails unless exactly one finding contains each of want.
func wantFindings(t *testing.T, finds []string, want ...string) {
	t.Helper()
	if len(finds) != len(want) {
		t.Errorf("findings:\n  %s\nwant %d: %q", strings.Join(finds, "\n  "), len(want), want)
		return
	}
	for _, w := range want {
		n := 0
		for _, f := range finds {
			if strings.Contains(f, w) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("findings:\n  %s\nwant one with %q", strings.Join(finds, "\n  "), w)
		}
	}
}

// A real upgrade of a real scaffold, in both scopes, is exactly what
// update-check accepts; a second upgrade writes nothing.
func TestVerifyEngineUpdate_RealUpgrade(t *testing.T) {
	for _, scope := range []string{"public", "private"} {
		t.Run(scope, func(t *testing.T) {
			dir := updaterRepo(t, scope)
			engineUpgrade(t, dir, "v0.1.0", upgradeVersion)
			if finds := verify(t, dir, testRelease(upgradeVersion)); len(finds) != 0 {
				t.Fatalf("a real upgrade was refused:\n%s", strings.Join(finds, "\n"))
			}
			staged := gitIn(t, dir, "diff", "--cached", "--name-only", "HEAD")
			for _, p := range []string{"go.mod", "go.sum", config.FileName, updaterCaller, dependabotFile, ciWorkflow} {
				if !strings.Contains("\n"+staged+"\n", "\n"+p+"\n") {
					t.Errorf("the upgrade did not change %s:\n%s", p, staged)
				}
			}
			before := gitIn(t, dir, "write-tree")
			if rep := engineUpgrade(t, dir, upgradeVersion, upgradeVersion); len(rep.Written) != 0 || len(rep.Conflicts) != 0 {
				t.Errorf("second upgrade: %+v", rep)
			}
			if after := gitIn(t, dir, "write-tree"); after != before {
				t.Error("the second upgrade changed the tree")
			}
		})
	}
}

// Nothing staged, or the release the run resolved is not the one staged:
// preview and publication can never be two releases.
func TestVerifyEngineUpdate_AnotherRelease(t *testing.T) {
	dir := updaterRepo(t, "private")
	finds := verify(t, dir, testRelease(upgradeVersion))
	all := strings.Join(finds, "\n")
	for _, w := range []string{"go.mod: not changed", "go.mod: requires the engine at [v0.1.0]", "go.sum: no line",
		"github-as-code.yml: no intact managed header of " + upgradeVersion, "dependabot.yml: no intact managed header of " + upgradeVersion} {
		if !strings.Contains(all, w) {
			t.Errorf("nothing staged: no finding %q in:\n%s", w, all)
		}
	}
	engineUpgrade(t, dir, "v0.1.0", upgradeVersion)

	rel := testRelease(upgradeVersion)
	rel.Commit = strings.Repeat("c", 40)
	finds = verify(t, dir, rel)
	if len(finds) != 4 {
		t.Errorf("another commit: %d findings, want one per caller:\n%s", len(finds), strings.Join(finds, "\n"))
	}
	for _, f := range finds {
		if !strings.Contains(f, "is not an engine workflow pinned to "+rel.Commit) {
			t.Errorf("another commit: %s", f)
		}
	}
	rel = testRelease(upgradeVersion)
	rel.Sum = "h1:" + strings.Repeat("C", 43) + "="
	wantFindings(t, verify(t, dir, rel), "go.sum: no line")
	if _, err := VerifyEngineUpdate(dir, EngineRelease{Version: "v0.3.0-rc.1", Commit: placeholderSHA, Sum: fakeSum, GoModSum: fakeGoModSum}); err == nil {
		t.Error("a prerelease was accepted")
	}
}

// Whatever else a generated checkout smuggles in is refused: files outside
// the upgrade, modes, hand-edited or half-upgraded managed files, a
// replaced engine, a dropped opt-in.
func TestVerifyEngineUpdate_Refuses(t *testing.T) {
	for name, tc := range map[string]struct {
		tamper func(t *testing.T, dir string)
		want   []string
	}{
		"another workflow": {func(t *testing.T, dir string) {
			writeFile(t, dir, ".github/workflows/extra.yml", []byte("on: push\njobs: {}\n"))
		}, []string{".github/workflows/extra.yml: an engine upgrade does not change this file"}},
		"a script": {func(t *testing.T, dir string) {
			writeFile(t, dir, "Taskfile.yml", []byte("version: '3'\n"))
		}, []string{"Taskfile.yml: an engine upgrade does not change this file"}},
		"a conflict's .new": {func(t *testing.T, dir string) {
			writeFile(t, dir, dependabotFile+".new", []byte("x\n"))
		}, []string{"dependabot.yml.new: an engine upgrade does not change this file"}},
		"an executable config file": {func(t *testing.T, dir string) {
			if err := os.Chmod(filepath.Join(dir, "defaults.yaml"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, []string{"defaults.yaml: mode 100755"}},
		"a symlink": {func(t *testing.T, dir string) {
			os.Remove(filepath.Join(dir, "defaults.yaml"))
			if err := os.Symlink("/etc/passwd", filepath.Join(dir, "defaults.yaml")); err != nil {
				t.Fatal(err)
			}
		}, []string{"defaults.yaml: mode 120000"}},
		"a hand-edited caller": {func(t *testing.T, dir string) {
			editFile(t, dir, ciWorkflow, "name: github-as-code", "name: mine", 1)
		}, []string{"github-as-code.yml: no intact managed header"}},
		"a caller pinned elsewhere, restamped": {func(t *testing.T, dir string) {
			b := readFile(t, dir, ciWorkflow)
			b = []byte(strings.Replace(string(b), "@"+placeholderSHA, "@"+strings.Repeat("d", 40), 1))
			writeFile(t, dir, ciWorkflow, stampHeader(b, upgradeVersion))
		}, []string{"is not an engine workflow pinned to " + placeholderSHA}},
		"a pin without its version comment, restamped": {func(t *testing.T, dir string) {
			b := strings.Replace(string(readFile(t, dir, ciWorkflow)), " # "+upgradeVersion+"\n", "\n", 1)
			writeFile(t, dir, ciWorkflow, stampHeader([]byte(b), upgradeVersion))
		}, []string{"is not an engine workflow pinned to " + placeholderSHA}},
		"a job with steps in a caller, restamped": {func(t *testing.T, dir string) {
			b := string(readFile(t, dir, ciWorkflow)) + "  extra:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: example/action@v1\n"
			writeFile(t, dir, ciWorkflow, stampHeader([]byte(b), upgradeVersion))
		}, []string{"job extra has runs-on", "job extra has steps", "job extra calls no engine workflow"}},
		"a quoted uses key, restamped": {func(t *testing.T, dir string) {
			b := string(readFile(t, dir, ciWorkflow)) + "  extra:\n    \"uses\": example/repo/.github/workflows/x.yml@main\n"
			writeFile(t, dir, ciWorkflow, stampHeader([]byte(b), upgradeVersion))
		}, []string{"job extra: uses: example/repo/.github/workflows/x.yml@main"}},
		"a caller on pull_request_target, restamped": {func(t *testing.T, dir string) {
			b := strings.Replace(string(readFile(t, dir, ciWorkflow)), "  pull_request:\n", "  pull_request_target:\n", 1)
			writeFile(t, dir, ciWorkflow, stampHeader([]byte(b), upgradeVersion))
		}, []string{"triggered by pull_request_target", "github-as-code.yml: on: differs from the default branch's"}},
		"an alias in a caller, restamped": {func(t *testing.T, dir string) {
			b := string(readFile(t, dir, ciWorkflow)) + "  a: &a\n    uses: x\n  b: *a\n"
			writeFile(t, dir, ciWorkflow, stampHeader([]byte(b), upgradeVersion))
		}, nil},
		"a replaced engine": {func(t *testing.T, dir string) {
			b := string(readFile(t, dir, "go.mod")) + "\nreplace " + enginePath() + " => example.invalid/fork v0.3.0\n"
			writeFile(t, dir, "go.mod", []byte(b))
		}, []string{"go.mod: replaces the engine module"}},
		"a replaced dependency": {func(t *testing.T, dir string) {
			b := string(readFile(t, dir, "go.mod")) + "\nreplace example.invalid/dep => example.invalid/fork v0.3.0\n"
			writeFile(t, dir, "go.mod", []byte(b))
		}, []string{"go.mod: a replace of example.invalid/dep that the default branch does not have"}},
		"a caller run for every push, restamped": {func(t *testing.T, dir string) {
			b := string(readFile(t, dir, ciWorkflow))
			i := strings.Index(b, "  push:\n")
			j := i + len("  push:\n")
			for strings.HasPrefix(b[j:], "    ") {
				j += strings.Index(b[j:], "\n") + 1
			}
			if i < 0 {
				t.Fatal("the caller has no push trigger")
			}
			writeFile(t, dir, ciWorkflow, stampHeader([]byte(b[:i]+"  push:\n"+b[j:]), upgradeVersion))
		}, []string{"github-as-code.yml: on: differs from the default branch's"}},
		"a deleted caller": {func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, ciWorkflow)); err != nil {
				t.Fatal(err)
			}
		}, []string{"github-as-code.yml: deleted"}},
		"a dropped opt-in": {func(t *testing.T, dir string) {
			editFile(t, dir, config.FileName, "engine_updates: updatecli", "engine_updates: dependabot", 1)
		}, []string{`ci.engine_updates is "dependabot" after the upgrade`}},
		"a config file left at the old header": {func(t *testing.T, dir string) {
			editFile(t, dir, "defaults.yaml", "/"+upgradeVersion+"/", "/v0.1.0/", 1)
			writeFile(t, dir, "defaults.yaml", append(readFile(t, dir, "defaults.yaml"), "# touched\n"...))
		}, []string{"defaults.yaml: line 1 is not the $schema header of " + upgradeVersion}},
		"an engine ignore narrowed to a version": {func(t *testing.T, dir string) {
			b := strings.Replace(string(readFile(t, dir, dependabotFile)), "dependency-name: "+enginePath(), "dependency-name: "+enginePath()+"\n        versions: [\"1.x\"]", 1)
			writeFile(t, dir, dependabotFile, stampHeader([]byte(b), upgradeVersion))
		}, []string{"dependabot.yml: the gomod update does not ignore"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := updaterRepo(t, "private")
			engineUpgrade(t, dir, "v0.1.0", upgradeVersion)
			tc.tamper(t, dir)
			gitIn(t, dir, "add", "-A")
			finds := verify(t, dir, testRelease(upgradeVersion))
			if tc.want == nil {
				if len(finds) == 0 {
					t.Error("accepted")
				}
				return
			}
			wantFindings(t, finds, tc.want...)
		})
	}
}

// An upgrade that deletes a config file (a migration moved it) and one that
// adds one (dependabot/<repo>.yaml) are upgrades.
func TestVerifyEngineUpdate_NewAndDeletedFiles(t *testing.T) {
	dir := updaterRepo(t, "private")
	writeFile(t, dir, "repos/old.yaml", readFile(t, dir, "defaults.yaml"))
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "a repo")
	engineUpgrade(t, dir, "v0.1.0", upgradeVersion)
	if err := os.Remove(filepath.Join(dir, "repos/old.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "dependabot"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "dependabot/web.yaml", readFile(t, dir, "defaults.yaml"))
	gitIn(t, dir, "add", "-A")
	if finds := verify(t, dir, testRelease(upgradeVersion)); len(finds) != 0 {
		t.Errorf("refused:\n%s", strings.Join(finds, "\n"))
	}
}

// The generated files follow ci.engine_updates, read as YAML: every valid
// spelling of the opt-in counts, and neither a leftover updater nor a
// leftover ignore survives an opt-out.
func TestEngineUpdateProblems(t *testing.T) {
	setOptIn := func(style string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			b := string(readFile(t, dir, config.FileName))
			i := strings.Index(b, "\nci:\n")
			if i < 0 {
				t.Fatalf("no ci block:\n%s", b)
			}
			writeFile(t, dir, config.FileName, []byte(b[:i]+"\n"+style+"\n"))
		}
	}
	for name, tc := range map[string]struct {
		edit func(t *testing.T, dir string)
		want []string
	}{
		"as rendered":            {func(*testing.T, string) {}, nil},
		"flow style":             {setOptIn("ci: {engine_updates: updatecli, runner: ubuntu-latest, watch: []}"), nil},
		"quoted, with a comment": {setOptIn("ci:\n  runner: ubuntu-latest\n  watch: []\n  \"engine_updates\": 'updatecli' # the engine opens its own upgrade PRs"), nil},
		"opted out, files left": {setOptIn("ci:\n  runner: ubuntu-latest\n  watch: []"),
			[]string{"the updater caller is still there", "nothing updates the engine"}},
		"opted out explicitly, files left": {setOptIn("ci: {engine_updates: dependabot, runner: ubuntu-latest, watch: []}"),
			[]string{"the updater caller is still there", "nothing updates the engine"}},
		"caller deleted": {func(t *testing.T, dir string) { os.Remove(filepath.Join(dir, updaterCaller)) },
			[]string{updaterCaller + " is missing"}},
		"caller edited": {func(t *testing.T, dir string) { editFile(t, dir, updaterCaller, "cron:", "cron :", 1) },
			[]string{"not the engine's intact render"}},
		"ignore removed": {func(t *testing.T, dir string) {
			editFile(t, dir, dependabotFile, "    ignore:\n      - dependency-name: "+enginePath()+"\n", "", 1)
		}, []string{"does not ignore " + enginePath()}},
		"another module ignored instead": {func(t *testing.T, dir string) {
			editFile(t, dir, dependabotFile, "dependency-name: "+enginePath(), "dependency-name: "+enginePath()+"/v2", 1)
		}, []string{"does not ignore " + enginePath()}},
		"ignore in flow style": {func(t *testing.T, dir string) {
			editFile(t, dir, dependabotFile, "    ignore:\n      - dependency-name: "+enginePath()+"\n", "    ignore: [{dependency-name: \""+enginePath()+"\"}]\n", 1)
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := updaterRepo(t, "private")
			tc.edit(t, dir)
			var got []string
			for _, p := range EngineUpdateProblems(dir, loadCfg(t, dir)) {
				if p.Warning {
					t.Errorf("%s is only a warning", p)
				}
				got = append(got, p.String())
			}
			wantFindings(t, got, tc.want...)
		})
	}
	// After an opt-out, upgrade removes the caller and the ignore, and the
	// check is quiet again.
	dir := updaterRepo(t, "private")
	setOptIn("ci:\n  runner: ubuntu-latest\n  watch: []")(t, dir)
	if _, err := Upgrade(dir, loadCfg(t, dir), UpgradeOptions{Version: "v0.1.0", ResolveSHA: fakeResolveSHA}); err != nil {
		t.Fatal(err)
	}
	if p := EngineUpdateProblems(dir, loadCfg(t, dir)); len(p) != 0 {
		t.Errorf("after the opt-out upgrade: %v", p)
	}
	// A config repo without callers manages neither file.
	if p := EngineUpdateProblems(initOrgGit(t), config.Config{Kind: "org", State: config.State{Mode: "git"}}); len(p) != 0 {
		t.Errorf("an org repo without CI: %v", p)
	}
}

// The release is resolved from one go mod download answer and the commit
// resolveSHA agrees on; anything short of a stable release with both hashes
// is refused.
func TestResolveRelease(t *testing.T) {
	answer := func(download string, derr error) func(string, ...string) ([]byte, error) {
		return func(name string, args ...string) ([]byte, error) {
			if name == "go" {
				return []byte(download), derr
			}
			return []byte(placeholderSHA + "\trefs/tags/v1.2.3\n"), nil
		}
	}
	ok := `{"Version":"v1.2.3","Sum":"` + fakeSum + `","GoModSum":"` + fakeGoModSum + `","Origin":{"Hash":"` + placeholderSHA + `"}}`
	rel, err := resolveRelease(answer(ok, nil), "v1.2.3")
	if err != nil || rel != (EngineRelease{Version: "v1.2.3", Commit: placeholderSHA, Sum: fakeSum, GoModSum: fakeGoModSum}) {
		t.Errorf("resolveRelease = %+v, %v", rel, err)
	}
	for name, tc := range map[string]struct {
		version, download string
		err               error
		want              string
	}{
		"prerelease":             {"v1.2.3-rc.1", ok, nil, "not a stable vX.Y.Z release"},
		"not a version":          {"latest", ok, nil, "not a stable vX.Y.Z release"},
		"unknown":                {"v1.2.3", `{"Error":"unknown revision v1.2.3"}`, errors.New("exit status 1"), "unknown revision"},
		"no hashes":              {"v1.2.3", `{"Version":"v1.2.3"}`, nil, "no module hashes"},
		"another answer":         {"v1.2.3", strings.Replace(ok, `"Version":"v1.2.3"`, `"Version":"v1.2.4"`, 1), nil, `answered "v1.2.4"`},
		"proxy and tag disagree": {"v1.2.3", strings.Replace(ok, placeholderSHA, strings.Repeat("e", 40), 1), nil, "refusing to guess"},
		"garbage":                {"v1.2.3", "<html>", nil, "unreadable answer"},
	} {
		if _, err := resolveRelease(answer(tc.download, tc.err), tc.version); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

// The files a user config repo with ci.engine_updates updatecli starts
// from, as a golden tree (go test -update rewrites it): the updater caller
// and the engine ignore among them, which actionlint then reads with the
// other goldens.
func TestInit_UserGitUpdatecliGolden(t *testing.T) {
	o := gitOpts("private")
	o.EngineUpdates = config.EngineUpdatesUpdatecli
	compareTree(t, scaffoldedWith(t, o), filepath.Join("testdata", "init_user_git_updatecli"))
}
