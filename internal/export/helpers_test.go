package export

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/ghapi/ghapitest"
	"github.com/TohaUA/github-yaml/internal/validate"
)

var update = flag.Bool("update", false, "rewrite golden files")

// newFake serves routes through the shared ghapitest fake.
func newFake(t *testing.T, routes map[string]json.RawMessage) (*ghapitest.Fake, *ghapi.Client) {
	t.Helper()
	return ghapitest.New(t, routes)
}

// loadRoutes reads testdata/<base>.json, then overlays each
// testdata/<case>/api.json (a null value removes a base route).
func loadRoutes(t *testing.T, base string, cases ...string) map[string]json.RawMessage {
	t.Helper()
	dirs := make([]string, len(cases))
	for i, c := range cases {
		dirs[i] = filepath.Join("testdata", c)
	}
	return ghapitest.LoadRoutes(t, filepath.Join("testdata", base), dirs...)
}

// golden compares got with testdata/<case>/<name>, or rewrites it with -update.
func golden(t *testing.T, tc, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", tc, filepath.FromSlash(name))
	if *update {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("golden %s: %v (run with -update)", p, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from golden\n--- got ---\n%s\n--- want ---\n%s", p, got, want)
	}
}

func unsupportedText(u []string) []byte {
	if len(u) == 0 {
		return []byte{}
	}
	return []byte(strings.Join(u, "\n") + "\n")
}

const testConfig = `# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/v0.1.0/schema/config.schema.json
owner: %s
kind: %s
backend: {bucket: state, endpoint: "https://s3.example.test", region: main, key_prefix: github/%s}
`

// mustValidate writes files into a fresh config tree and runs validate.Tree.
func mustValidate(t *testing.T, owner, kind string, files map[string][]byte) {
	t.Helper()
	dir := t.TempDir()
	files["github-yaml.yaml"] = []byte(strings.ReplaceAll(strings.Replace(strings.Replace(testConfig, "%s", owner, 1), "%s", kind, 1), "%s", owner))
	for p, b := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	probs, err := validate.TreeOptions(dir, githubyaml.FS, validate.Options{RunningVersion: "v0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range probs {
		t.Errorf("validate: %s (warning=%v)", p, p.Warning)
	}
}

func TestMain(m *testing.M) {
	flag.Parse()
	EngineVersion = "v0.1.0"
	os.Exit(m.Run())
}
