package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const ok = `# comment
owner: acme-org
kind: org
backend:
  bucket: state
  endpoint: https://s3.example.test
  region: main
  key_prefix: github/acme-org
`

func TestLoad(t *testing.T) {
	dir := write(t, ok)
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := Config{Owner: "acme-org", Kind: "org", EnvFile: "op.env", Dir: dir,
		Backend: Backend{Bucket: "state", Endpoint: "https://s3.example.test", Region: "main", KeyPrefix: "github/acme-org"}}
	if c != want {
		t.Fatalf("got %+v, want %+v", c, want)
	}
}

func TestLoadEnvFile(t *testing.T) {
	c, err := Load(write(t, ok+"env_file: secrets.env\n"))
	if err != nil || c.EnvFile != "secrets.env" {
		t.Fatalf("got %+v %v", c, err)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := map[string]string{
		"missing owner":  strings.Replace(ok, "owner: acme-org\n", "", 1),
		"bad kind":       strings.Replace(ok, "kind: org", "kind: team", 1),
		"missing bucket": strings.Replace(ok, "  bucket: state\n", "", 1),
		"unknown key":    ok + "extra: 1\n",
		"not yaml":       "owner: [\n",
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, body)); err == nil {
				t.Fatal("want error")
			}
		})
	}
	if _, err := Load(t.TempDir()); err == nil {
		t.Fatal("want error for missing file")
	}
}

func TestValidRepoName(t *testing.T) {
	for _, n := range []string{"demo", "a", "My.Repo_1-x", ".github", "a..b", strings.Repeat("x", 100)} {
		if err := ValidRepoName(n); err != nil {
			t.Errorf("%q rejected: %v", n, err)
		}
	}
	for _, n := range []string{"", ".", "..", "a/b", "../x", "x/..", `a\b`, "a b", "ä", "a\x00", strings.Repeat("x", 101)} {
		if err := ValidRepoName(n); err == nil {
			t.Errorf("%q accepted", n)
		}
	}
}

// backend.lock is opt-in: absent means false.
func TestLoadBackendLock(t *testing.T) {
	c, err := Load(write(t, ok))
	if err != nil || c.Backend.Lock {
		t.Fatalf("default: lock %v err %v", c.Backend.Lock, err)
	}
	c, err = Load(write(t, ok+"  lock: true\n"))
	if err != nil || !c.Backend.Lock {
		t.Fatalf("lock: true: lock %v err %v", c.Backend.Lock, err)
	}
}
