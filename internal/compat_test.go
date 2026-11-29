package internal

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/migrate"
	"github.com/TohaUA/github-yaml/internal/validate"
)

// The compatibility suite (docs/upgrading.md "Proof before release"): every
// compat/<v>/ directory is a synthetic config repo as engine <v> wrote it.
// The current engine must validate it, migrate it from <v> to the latest
// release, validate it again, and plan the same resource values for every
// stack (mock provider, create path) as compat/<v>/expected.json records.

var updateCompat = flag.Bool("update", false, "rewrite compat/<v>/expected.json")

const compatOwner = "example-org"

var compatVersionRe = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// semver parses vMAJOR.MINOR.PATCH; ok is false for anything else.
func semver(v string) ([3]int, bool) {
	var out [3]int
	if !compatVersionRe.MatchString(v) {
		return out, false
	}
	for i, p := range strings.Split(strings.TrimPrefix(v, "v"), ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func semverLess(a, b string) bool {
	pa, _ := semver(a)
	pb, _ := semver(b)
	return slices.Compare(pa[:], pb[:]) < 0
}

// compatVersions lists the compat/<v>/ fixtures, sorted by version. Any
// other entry under compat/ is an error, so a fixture is never skipped.
func compatVersions(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("compat fixtures: %v", err)
	}
	var vs []string
	for _, e := range entries {
		if !e.IsDir() {
			t.Fatalf("compat/%s: only compat/<vX.Y.Z>/ directories belong here", e.Name())
		}
		if _, ok := semver(e.Name()); !ok {
			t.Fatalf("compat/%s: directory name is not vMAJOR.MINOR.PATCH", e.Name())
		}
		vs = append(vs, e.Name())
	}
	if len(vs) == 0 {
		t.Fatal("no compat/<v>/ fixture found")
	}
	slices.SortFunc(vs, func(a, b string) int {
		switch {
		case semverLess(a, b):
			return -1
		case semverLess(b, a):
			return 1
		}
		return 0
	})
	return vs
}

// latestVersion is the semver maximum over every migration target and every
// fixture: the release the current engine stands for. runner.EngineVersion
// is "(devel)" under go test, which migrate refuses.
func latestVersion(t *testing.T, fixtures []string) string {
	t.Helper()
	latest := ""
	consider := func(v, from string) {
		if _, ok := semver(v); !ok {
			t.Fatalf("%s %q is not vMAJOR.MINOR.PATCH", from, v)
		}
		if latest == "" || semverLess(latest, v) {
			latest = v
		}
	}
	for _, m := range migrate.Registry {
		consider(m.To, "migration target")
	}
	for _, v := range fixtures {
		consider(v, "fixture")
	}
	return latest
}

// snapshotTree returns every file under dir with its bytes, by slash path.
func snapshotTree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// copyEmbedded writes the embedded terraform/ and schema/ trees (the ones
// the CLI ships) under dst, without .terraform dirs and the roots' own tests.
func copyEmbedded(t *testing.T, dst string) {
	t.Helper()
	err := fs.WalkDir(githubyaml.FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".terraform" || d.Name() == "tests") {
			return fs.SkipDir
		}
		out := filepath.Join(dst, filepath.FromSlash(p))
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, err := fs.ReadFile(githubyaml.FS, p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func mustValidate(t *testing.T, dir, version, when string) {
	t.Helper()
	mustValidateScope(t, dir, version, "", when)
}

// mustValidateScope is mustValidate with repos.visibility scope.
func mustValidateScope(t *testing.T, dir, version, scope, when string) {
	t.Helper()
	probs, err := validate.TreeOptions(dir, githubyaml.FS, validate.Options{RunningVersion: version, Scope: scope})
	if err != nil {
		t.Fatalf("validate %s: %v", when, err)
	}
	var bad []string
	for _, p := range probs {
		if !p.Warning {
			bad = append(bad, p.String())
		}
	}
	if len(bad) > 0 {
		t.Fatalf("validate %s:\n%s", when, strings.Join(bad, "\n"))
	}
}

var runNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// compatRepoRuns returns one `run` block per repos/<r>.yaml of cfg.
func compatRepoRuns(t *testing.T, cfg, importsFile string) (names []string, body string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(cfg, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	var runs []string
	for _, e := range entries {
		repo, ok := strings.CutSuffix(e.Name(), ".yaml")
		if e.IsDir() || !ok {
			continue
		}
		if !runNameRe.MatchString(repo) || repo == "org" {
			t.Fatalf("repos/%s: the name cannot be a run name in the compat suite; rename the fixture", e.Name())
		}
		names = append(names, repo)
		runs = append(runs, fmt.Sprintf(`run %q {
  command = plan

  variables {
    config_dir   = %q
    owner        = %q
    owner_kind   = "org"
    repo         = %q
    imports_file = %q
  }
}
`, repo, cfg, compatOwner, repo, importsFile))
	}
	if len(runs) == 0 {
		t.Fatal("compat fixture has no repos/*.yaml")
	}
	return names, "mock_provider \"github\" {}\n\n" + strings.Join(runs, "\n")
}

func compatOrgRun(cfg, importsFile string) string {
	return fmt.Sprintf(`mock_provider "github" {}

run "org" {
  command = plan

  variables {
    config_dir    = %q
    org           = %q
    billing_email = "billing@example.test"
    imports_file  = %q
  }
}
`, cfg, compatOwner, importsFile)
}

// planValues runs `terraform test -verbose -json` in dir (a root copy with
// tests/compat.tftest.hcl) and returns "<run>/<address>" -> change.after
// for every planned resource. Every run in want must produce a plan.
func planValues(t *testing.T, tf, dir string, want []string) map[string]json.RawMessage {
	t.Helper()
	env := append(os.Environ(), "TF_DATA_DIR="+t.TempDir(), "TF_IN_AUTOMATION=1",
		"GITHUB_APP_ID=1", "GITHUB_APP_INSTALLATION_ID=1", "GITHUB_APP_PEM_FILE=dummy")
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(tf, append([]string{"-chdir=" + dir}, args...)...)
		cmd.Env = env
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			t.Fatalf("tofu %v: %v\n%s\n%s", args, err, out.String(), errb.String())
		}
		return out.Bytes()
	}
	run("init", "-backend=false", "-input=false", "-lockfile=readonly")
	out := run("test", "-verbose", "-json")

	values := map[string]json.RawMessage{}
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var line struct {
			Type     string `json:"type"`
			Run      string `json:"@testrun"`
			TestPlan *struct {
				ResourceChanges []struct {
					Address string `json:"address"`
					Change  struct {
						After json.RawMessage `json:"after"`
					} `json:"change"`
				} `json:"resource_changes"`
			} `json:"test_plan"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatalf("terraform test output line is not JSON: %v\n%s", err, sc.Text())
		}
		if line.Type != "test_plan" || line.TestPlan == nil {
			continue
		}
		if line.Run == "" {
			t.Fatalf("test_plan line without @testrun: %s", sc.Text())
		}
		if seen[line.Run] {
			t.Fatalf("run %q produced two test_plan lines", line.Run)
		}
		seen[line.Run] = true
		for _, rc := range line.TestPlan.ResourceChanges {
			values[line.Run+"/"+rc.Address] = canonical(t, rc.Change.After)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, r := range want {
		if !seen[r] {
			t.Fatalf("run %q produced no test_plan line", r)
		}
	}
	return values
}

// canonical re-encodes a JSON value with sorted object keys.
func canonical(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// encodeExpected renders the values as expected.json: one sorted object,
// indented, with a trailing newline.
func encodeExpected(t *testing.T, values map[string]json.RawMessage) []byte {
	t.Helper()
	m := map[string]any{}
	for k, v := range values {
		var x any
		if err := json.Unmarshal(v, &x); err != nil {
			t.Fatal(err)
		}
		m[k] = x
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// diffValues names every address whose value differs, is missing or is new.
func diffValues(t *testing.T, want, got map[string]json.RawMessage) []string {
	t.Helper()
	keys := map[string]bool{}
	for k := range want {
		keys[k] = true
	}
	for k := range got {
		keys[k] = true
	}
	var diffs []string
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range keys {
			if !yield(k) {
				return
			}
		}
	}) {
		w, inW := want[k]
		g, inG := got[k]
		switch {
		case !inG:
			diffs = append(diffs, fmt.Sprintf("%s: in expected.json, not planned", k))
		case !inW:
			diffs = append(diffs, fmt.Sprintf("%s: planned, not in expected.json: %s", k, g))
		case !bytes.Equal(w, g):
			diffs = append(diffs, fmt.Sprintf("%s:\n  expected %s\n  planned  %s", k, w, g))
		}
	}
	return diffs
}

func TestCompat(t *testing.T) {
	tf, err := exec.LookPath("tofu")
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	root := repoRoot(t)
	compatDir := filepath.Join(root, "compat")
	versions := compatVersions(t, compatDir)
	latest := latestVersion(t, versions)
	t.Logf("fixtures %v, latest %s", versions, latest)

	for _, v := range versions {
		t.Run(v, func(t *testing.T) {
			fixture := filepath.Join(compatDir, v)
			before := snapshotTree(t, fixture)
			expectedPath := filepath.Join(fixture, "expected.json")
			t.Cleanup(func() {
				after := snapshotTree(t, fixture)
				for _, k := range slices.Sorted(func(yield func(string) bool) {
					for k := range before {
						if !yield(k) {
							return
						}
					}
					for k := range after {
						if _, ok := before[k]; !ok && !yield(k) {
							return
						}
					}
				}) {
					if *updateCompat && k == "expected.json" {
						continue
					}
					if !bytes.Equal(before[k], after[k]) {
						t.Errorf("compat/%s/%s changed during the test", v, k)
					}
				}
			})

			work := t.TempDir()
			cfg := filepath.Join(work, "config")
			copyTree(t, fixture, cfg)
			if err := os.Remove(filepath.Join(cfg, "expected.json")); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if exists(filepath.Join(cfg, "imports")) {
				t.Fatalf("compat/%s holds imports/; import IDs are resolved at plan time and are not part of the config", v)
			}

			mustValidate(t, cfg, latest, "before migrate")
			if _, err := migrate.Run(cfg, v, latest); err != nil {
				t.Fatalf("migrate %s -> %s: %v", v, latest, err)
			}
			mustValidate(t, cfg, latest, "after migrate")

			importsFile := filepath.Join(work, "imports.json")
			if err := os.WriteFile(importsFile, []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			engine := filepath.Join(work, "engine")
			copyEmbedded(t, engine)

			got := map[string]json.RawMessage{}
			repoNames, repoBody := compatRepoRuns(t, cfg, importsFile)
			for _, stack := range []struct {
				root, body string
				runs       []string
			}{
				{"repo", repoBody, repoNames},
				{"org", compatOrgRun(cfg, importsFile), []string{"org"}},
			} {
				dir := filepath.Join(engine, "terraform", "root", stack.root)
				if err := os.MkdirAll(filepath.Join(dir, "tests"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "tests", "compat.tftest.hcl"), []byte(stack.body), 0o644); err != nil {
					t.Fatal(err)
				}
				for k, val := range planValues(t, tf, dir, stack.runs) {
					got[k] = val
				}
			}
			if len(got) == 0 {
				t.Fatal("no resource changes planned")
			}

			if *updateCompat {
				if err := os.WriteFile(expectedPath, encodeExpected(t, got), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Logf("wrote compat/%s/expected.json (%d resources)", v, len(got))
				return
			}
			b, err := os.ReadFile(expectedPath)
			if err != nil {
				t.Fatalf("compat/%s/expected.json: %v (generate it with -update)", v, err)
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(b, &raw); err != nil {
				t.Fatalf("compat/%s/expected.json: %v", v, err)
			}
			want := map[string]json.RawMessage{}
			for k, val := range raw {
				want[k] = canonical(t, val)
			}
			if diffs := diffValues(t, want, got); len(diffs) > 0 {
				t.Fatalf("compat/%s: planned values differ from expected.json:\n%s", v, strings.Join(diffs, "\n"))
			}
		})
	}
}
