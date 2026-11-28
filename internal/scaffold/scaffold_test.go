package scaffold

import (
	"bytes"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/validate"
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
		Bucket:        "state",
		Endpoint:      "https://s3.example.test",
		Region:        "main",
		KeyPrefix:     "github/" + owner,
		EngineVersion: "v0.1.0",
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
	log := useFakeGo(t)
	dir := filepath.Join(t.TempDir(), "github-config")
	o := opts(kind)
	if err := Init(dir, o); err != nil {
		t.Fatalf("Init: %v", err)
	}
	got := tree(t, dir)
	compareTree(t, got, filepath.Join("testdata", "init_"+kind))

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
