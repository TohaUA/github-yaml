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
	// A bare `backend:` (null) is a present backend key, as `backend: {}` is.
	for _, body := range []string{"backend:\n  bucket: state\n", "backend: {}\n", "backend:\n", "backend: ~\n"} {
		_, err := Load(write(t, gitOK+body))
		if err == nil || !strings.Contains(err.Error(), "config: backend is only for state.mode s3") {
			t.Errorf("%q: err = %v", body, err)
		}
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

// repos.visibility public needs state.mode git: a public config repo keeps
// its state (and unsupported.txt) in a separate private repository. v0.2.x
// only warned in validate; v0.3.0 refuses it at load.
func TestLoad_PublicNeedsGitState(t *testing.T) {
	for name, body := range map[string]string{
		"s3 by default": ok + "repos:\n  visibility: public\n",
		"s3 explicit":   ok + "state:\n  mode: s3\nrepos:\n  visibility: public\n",
	} {
		_, err := Load(write(t, body))
		if err == nil || !strings.Contains(err.Error(), "repos.visibility public needs state.mode git (state.mode is s3)") {
			t.Errorf("%s: err %v", name, err)
		}
	}
	// Git state loads, and S3 state loads in the other scopes.
	if c, err := Load(write(t, userGitOK+"repos:\n  visibility: public\n")); err != nil || c.Scope() != ScopePublic {
		t.Errorf("public with git state: scope %q err %v", c.Scope(), err)
	}
	for _, v := range []string{ScopePrivate, ScopeAll} {
		if _, err := Load(write(t, ok+"repos:\n  visibility: "+v+"\n")); err != nil {
			t.Errorf("%s with s3 state: %v", v, err)
		}
	}
}

const userGitOK = `owner: example-user
kind: user
state:
  mode: git
`

// ci.unsafe is hold (the default) or auto; auto is refused in scope public,
// where an unsafe plan keeps its apply-review reviewer.
func TestLoad_CIUnsafe(t *testing.T) {
	for body, want := range map[string]string{
		userGitOK:                          UnsafeHold,
		userGitOK + "ci: {}\n":             UnsafeHold,
		userGitOK + "ci:\n":                UnsafeHold,
		userGitOK + "ci: {unsafe: hold}\n": UnsafeHold,
		userGitOK + "ci: {unsafe: auto}\n": UnsafeAuto,
		userGitOK + "repos: {visibility: all}\nci: {unsafe: auto}\n":     UnsafeAuto,
		userGitOK + "repos: {visibility: private}\nci: {unsafe: auto}\n": UnsafeAuto,
		userGitOK + "repos: {visibility: public}\nci: {unsafe: hold}\n":  UnsafeHold,
		gitOK + "ci: {runner: example-runner-set, unsafe: auto}\n":       UnsafeAuto,
	} {
		c, err := Load(write(t, body))
		if err != nil || c.Unsafe() != want {
			t.Errorf("%q: unsafe %q err %v, want %q", body, c.Unsafe(), err, want)
		}
	}
	if UnsafeHold != "hold" || UnsafeAuto != "auto" {
		t.Errorf("UnsafeHold %q UnsafeAuto %q, want hold and auto", UnsafeHold, UnsafeAuto)
	}
	for name, tc := range map[string]struct{ body, want string }{
		"unknown value":  {userGitOK + "ci: {unsafe: always}\n", `ci.unsafe must be "hold" or "auto", got "always"`},
		"empty string":   {userGitOK + "ci: {unsafe: \"\"}\n", `ci.unsafe must be "hold" or "auto", got ""`},
		"capitalised":    {userGitOK + "ci: {unsafe: Auto}\n", `ci.unsafe must be "hold" or "auto", got "Auto"`},
		"auto in public": {userGitOK + "repos: {visibility: public}\nci: {unsafe: auto}\n", "ci.unsafe auto is refused in repos.visibility public"},
		"auto with s3":   {ok + "ci: {unsafe: auto}\n", "only for kind user or org with state.mode git"},
	} {
		if _, err := Load(write(t, tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: accepted or wrong error (want %q): %v", name, tc.want, err)
		}
	}
}

func TestLoad_CIBlock(t *testing.T) {
	c, err := Load(write(t, userGitOK+"ci: {runner: example-runner-set, watch: [some-repo/github-as-code.yml]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Runner() != "example-runner-set" || !slices.Equal(c.CI.Watch, []string{"some-repo/github-as-code.yml"}) {
		t.Fatalf("ci = %+v, runner %q", c.CI, c.Runner())
	}
	c, err = Load(write(t, userGitOK))
	if err != nil || c.Runner() != DefaultRunner || DefaultRunner != "ubuntu-latest" {
		t.Fatalf("absent ci: runner %q err %v", c.Runner(), err)
	}
	// Where ci is allowed, a null ci loads as an empty block does.
	for _, body := range []string{"ci:\n", "ci: {}\n"} {
		if c, err := Load(write(t, userGitOK+body)); err != nil || c.Runner() != DefaultRunner || len(c.CI.Watch) != 0 {
			t.Fatalf("%q in user git: ci %+v err %v", body, c.CI, err)
		}
	}
	c, err = Load(write(t, gitOK+"ci: {runner: example-runner-set, watch: [some-repo/github-as-code.yml]}\n"))
	if err != nil || c.CI.Runner != "example-runner-set" {
		t.Fatalf("org git ci: ci %+v err %v", c.CI, err)
	}
	// Each case names the substring its refusal must carry, so a case
	// refused by another rule fails.
	const only = "only for kind user or org with state.mode git"
	userS3 := strings.Replace(ok, "kind: org", "kind: user", 1)
	refused := map[string]struct{ body, want string }{
		"runner self-hosted":   {userGitOK + "ci: {runner: self-hosted}\n", "ci.runner"},
		"runner Self-Hosted":   {userGitOK + "ci: {runner: Self-Hosted}\n", "ci.runner"},
		"runner with space":    {userGitOK + "ci: {runner: \"a b\"}\n", "ci.runner"},
		"runner expression":    {userGitOK + "ci: {runner: \"${{ x }}\"}\n", "ci.runner"},
		"runner too long":      {userGitOK + "ci: {runner: " + strings.Repeat("r", 101) + "}\n", "ci.runner"},
		"org runner self-host": {gitOK + "ci: {runner: self-hosted}\n", "ci.runner"},
		"watch other owner":    {userGitOK + "ci: {watch: [other/repo/x.yml]}\n", "ci.watch entry"},
		"watch not yaml":       {userGitOK + "ci: {watch: [repo/x.txt]}\n", "ci.watch entry"},
		"watch dot-dot repo":   {userGitOK + "ci: {watch: [../x.yml]}\n", "ci.watch entry"},
		"watch duplicate":      {userGitOK + "ci: {watch: [repo/x.yml, repo/x.yml]}\n", "ci.watch lists"},
		"unknown key under ci": {userGitOK + "ci: {runners: x}\n", "field runners not found"},
		// State s3 has no CI, for either kind: an org in s3 runs locally.
		"ci on org s3":   {ok + "ci: {runner: example-runner-set}\n", only},
		"ci with s3":     {userS3 + "ci: {runner: example-runner-set}\n", only},
		"null ci org s3": {ok + "ci:\n", only},
		"null ci s3":     {userS3 + "ci:\n", only},
		"empty ci s3":    {userS3 + "ci: {}\n", only},
		// Kind org with state git has CI only when ci.runner names a runner.
		// A bare `ci:` (null) is a present ci key, refused where ci: {} is.
		"org git empty ci":   {gitOK + "ci: {}\n", "ci.runner is required for kind org"},
		"org git null ci":    {gitOK + "ci:\n", "ci.runner is required for kind org"},
		"org git tilde ci":   {gitOK + "ci: ~\n", "ci.runner is required for kind org"},
		"org git watch only": {gitOK + "ci: {watch: [r/x.yml]}\n", "ci.runner is required for kind org"},
		// Org CI keeps the state on the config repo's own state branch; scope
		// public would need a separate state repository.
		"org git public ci": {gitOK + "repos: {visibility: public}\nci: {runner: example-runner-set}\n", "ci for kind org is only for repos.visibility private or all"},
	}
	for name, tc := range refused {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("accepted or wrong error (want %q): %v", tc.want, err)
			}
		})
	}
}

func TestLoad_CIEngineUpdates(t *testing.T) {
	for _, value := range []string{EngineUpdatesDependabot, EngineUpdatesUpdatecli} {
		c, err := Load(write(t, userGitOK+"ci: {engine_updates: "+value+"}\n"))
		if err != nil || c.CI.EngineUpdates != value {
			t.Errorf("engine_updates %q: got %q, err %v", value, c.CI.EngineUpdates, err)
		}
	}
	for _, body := range []string{
		userGitOK + "repos: {visibility: public}\nci: {engine_updates: updatecli}\n",
		userGitOK + "repos: {visibility: private}\nci: {engine_updates: updatecli}\n",
		gitOK + "ci: {runner: example-runner-set, engine_updates: updatecli}\n",
	} {
		c, err := Load(write(t, body))
		if err != nil || c.CI.EngineUpdates != EngineUpdatesUpdatecli {
			t.Errorf("%q: got engine_updates %q, err %v", body, c.CI.EngineUpdates, err)
		}
	}
	for name, tc := range map[string]struct{ body, want string }{
		"org without runner": {gitOK + "ci: {engine_updates: updatecli}\n", "ci.runner is required for kind org"},
		"s3 without CI":      {ok + "ci: {engine_updates: updatecli}\n", "only for kind user or org with state.mode git"},
	} {
		if _, err := Load(write(t, tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: accepted or wrong error (want %q): %v", name, tc.want, err)
		}
	}
	for _, value := range []string{"invalid", "\"\""} {
		_, err := Load(write(t, userGitOK+"ci: {engine_updates: "+value+"}\n"))
		if err == nil || !strings.Contains(err.Error(), "ci.engine_updates must be") {
			t.Errorf("engine_updates %q: want invalid-value error, got %v", value, err)
		}
	}
}
