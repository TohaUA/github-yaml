package validate

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
)

// Semantic's module rules agree with OpenTofu: every repo file of every
// moduleRuleCases fixture is planned by the repo root (mock provider), and
// the plan fails exactly for the files the case expects problems in, with
// the module's error_message.
func TestModuleRulesAgreeWithOpenTofu(t *testing.T) {
	tf, err := exec.LookPath("tofu")
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	root := t.TempDir()
	err = fs.WalkDir(githubyaml.FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".terraform" || d.Name() == "tests") {
			return fs.SkipDir
		}
		out := filepath.Join(root, filepath.FromSlash(p))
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
	repoRoot := filepath.Join(root, "terraform", "root", "repo")
	imports := filepath.Join(root, "imports.json")
	if err := os.MkdirAll(filepath.Join(repoRoot, "tests"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imports, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// One test file per repo file: a failed run skips the later runs of its
	// file. run name -> the problem message expected, or "" for a pass.
	want := map[string]string{}
	nonWord := regexp.MustCompile(`[^a-z0-9]+`)
	for ci, tc := range moduleRuleCases {
		dir := writeDir(t, tc.files)
		kind := "org"
		if strings.Contains(tc.files["github-yaml.yaml"], "kind: user") {
			kind = "user"
		}
		for p := range tc.files {
			repo, ok := strings.CutPrefix(p, "repos/")
			if !ok {
				continue
			}
			repo = strings.TrimSuffix(repo, ".yaml")
			run := fmt.Sprintf("c%d_%s", ci, nonWord.ReplaceAllString(repo, "_"))
			want[run] = ""
			for _, w := range tc.want {
				if f, msg, ok := strings.Cut(w, ": "); ok && strings.HasPrefix(f, p+":") {
					want[run] = msg
				}
			}
			body := fmt.Sprintf("mock_provider \"github\" {}\n\nrun %q {\n  command = plan\n\n  variables {\n    config_dir   = %q\n    owner        = \"acme\"\n    owner_kind   = %q\n    repo         = %q\n    imports_file = %q\n  }\n}\n", run, dir, kind, repo, imports)
			if err := os.WriteFile(filepath.Join(repoRoot, "tests", run+".tftest.hcl"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	env := append(os.Environ(), "TF_DATA_DIR="+t.TempDir(), "TF_IN_AUTOMATION=1",
		"GITHUB_APP_ID=1", "GITHUB_APP_INSTALLATION_ID=1", "GITHUB_APP_PEM_FILE=dummy")
	tofu := func(args ...string) (string, error) {
		cmd := exec.Command(tf, append([]string{"-chdir=" + repoRoot}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := tofu("init", "-backend=false", "-input=false", "-lockfile=readonly"); err != nil {
		t.Fatalf("tofu init: %v\n%s", err, out)
	}
	out, _ := tofu("test", "-no-color")
	// Output per file: "tests/<run>.tftest.hcl... pass|fail", then its
	// diagnostics until the next file line.
	fileRe := regexp.MustCompile(`(?m)^tests/(\w+)\.tftest\.hcl\.\.\. (\w+)$`)
	locs := fileRe.FindAllStringSubmatchIndex(out, -1)
	seen := map[string]bool{}
	for i, l := range locs {
		run, status := out[l[2]:l[3]], out[l[4]:l[5]]
		end := len(out)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		diag := strings.Join(strings.Fields(out[l[1]:end]), " ")
		seen[run] = true
		msg, ok := want[run]
		switch {
		case !ok:
			t.Errorf("unexpected run %s", run)
		case msg == "" && status != "pass":
			t.Errorf("%s: validate accepts it but OpenTofu fails: %s", run, diag)
		case msg != "" && (status != "fail" || !strings.Contains(diag, msg)):
			t.Errorf("%s: validate reports %q but OpenTofu %s: %s", run, msg, status, diag)
		}
	}
	for run := range want {
		if !seen[run] {
			t.Errorf("run %s missing from tofu test output:\n%s", run, out)
		}
	}
}
