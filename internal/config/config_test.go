package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
	if !reflect.DeepEqual(c, want) {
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

const gitOK = `owner: acme-org
kind: org
state:
  mode: git
`

func TestLoad_GitModeNeedsNoBackend(t *testing.T) {
	c, err := Load(write(t, gitOK))
	if err != nil {
		t.Fatal(err)
	}
	if c.StateMode() != StateGit || c.Scope() != ScopeAll {
		t.Fatalf("mode %q scope %q", c.StateMode(), c.Scope())
	}
	c, err = Load(write(t, gitOK+"repos:\n  visibility: public\n"))
	if err != nil || c.Scope() != ScopePublic {
		t.Fatalf("scope %q err %v", c.Scope(), err)
	}
}

func TestLoad_GitModeRefusesBackend(t *testing.T) {
	_, err := Load(write(t, gitOK+"backend:\n  bucket: state\n"))
	if err == nil || !strings.Contains(err.Error(), "config: backend is only for state.mode s3") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoad_DefaultModeIsS3AndNeedsBackend(t *testing.T) {
	c, err := Load(write(t, ok))
	if err != nil || c.StateMode() != StateS3 || c.Scope() != ScopeAll {
		t.Fatalf("mode %q scope %q err %v", c.StateMode(), c.Scope(), err)
	}
	c, err = Load(write(t, ok+"state:\n  mode: s3\n"))
	if err != nil || c.StateMode() != StateS3 {
		t.Fatalf("explicit s3: mode %q err %v", c.StateMode(), err)
	}
	_, err = Load(write(t, "owner: acme-org\nkind: org\n"))
	if err == nil || !strings.Contains(err.Error(), "missing [backend.bucket backend.endpoint backend.key_prefix backend.region]") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoad_UnknownMode(t *testing.T) {
	_, err := Load(write(t, "owner: acme-org\nkind: org\nstate:\n  mode: gcs\n"))
	if err == nil || !strings.Contains(err.Error(), "state.mode") {
		t.Fatalf("err = %v", err)
	}
	if _, err := Load(write(t, gitOK+"  branch: x\n")); err == nil {
		t.Fatal("unknown key under state accepted")
	}
}

func TestLoad_UnknownScope(t *testing.T) {
	_, err := Load(write(t, gitOK+"repos:\n  visibility: internal\n"))
	if err == nil || !strings.Contains(err.Error(), "repos.visibility") {
		t.Fatalf("err = %v", err)
	}
	for _, v := range []string{ScopeAll, ScopePublic, ScopePrivate} {
		if c, err := Load(write(t, gitOK+"repos:\n  visibility: "+v+"\n")); err != nil || c.Scope() != v {
			t.Errorf("%s: scope %q err %v", v, c.Scope(), err)
		}
	}
	if _, err := Load(write(t, ok+"repos:\n  other: 1\n")); err == nil {
		t.Fatal("unknown key under repos accepted")
	}
}

// repos.self names more repositories of the owner that are config or state
// repositories (design section 6: any change to one is unsafe). A public
// config repo may not list them: its state repository name stays secret.
func TestLoad_ReposSelf(t *testing.T) {
	c, err := Load(write(t, gitOK+"repos:\n  visibility: private\n  self: [cfg-public, cfg-public-state]\n"))
	if err != nil || !slices.Equal(c.Repos.Self, []string{"cfg-public", "cfg-public-state"}) {
		t.Fatalf("self %q err %v", c.Repos.Self, err)
	}
	if _, err := Load(write(t, gitOK+"repos:\n  self: [a/b]\n")); err == nil || !strings.Contains(err.Error(), "repos.self") {
		t.Fatalf("owner/name accepted: %v", err)
	}
	_, err = Load(write(t, gitOK+"repos:\n  visibility: public\n  self: [x]\n"))
	if err == nil || !strings.Contains(err.Error(), "repos.self") || strings.Contains(err.Error(), "\"x\"") {
		t.Fatalf("public scope with self: %v", err)
	}
}

// A public-scope config repo keeps its state in git (the state repository
// stays private); repos.visibility public with S3 state, explicit or by
// default, is refused at load, before any run.
func TestLoad_PublicScopeNeedsGitState(t *testing.T) {
	for name, body := range map[string]string{
		"s3 by default": ok + "repos:\n  visibility: public\n",
		"s3 explicit":   ok + "state:\n  mode: s3\nrepos:\n  visibility: public\n",
	} {
		_, err := Load(write(t, body))
		if err == nil || !strings.Contains(err.Error(), "repos.visibility public needs state.mode git") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for _, v := range []string{ScopeAll, ScopePrivate} {
		if _, err := Load(write(t, ok+"repos:\n  visibility: "+v+"\n")); err != nil {
			t.Errorf("s3 %s: %v", v, err)
		}
	}
}
