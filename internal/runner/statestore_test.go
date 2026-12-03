package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi/ghapitest"
	"github.com/TohaUA/github-yaml/internal/statestore"
)

// stateRemote is the bare repository a git-mode test config keeps its state
// in, reached through file:// (statestore.GitHubURL).
type stateRemote struct {
	bare, branch string
}

// gitMode switches cfg (a tree from tree or userTree; owner jdoe for a user,
// acme-org for an org) to state.mode git with its state on the tfstate
// branch of <owner>/cfg itself, the config repo (GITHUB_REPOSITORY), whose
// live visibility the fake GitHub reports as private. Git runs without the
// machine's global or system config. The state key is testStateKey.
func gitMode(t *testing.T, e *env, cfg *config.Config) stateRemote {
	t.Helper()
	o := cfg.Owner
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GITHUB_REPOSITORY", o+"/cfg")
	t.Setenv("GITHUB_SHA", "0123abc")
	t.Setenv(EnvStateKey, testStateKey)
	for _, k := range []string{statestore.EnvStateRepo, statestore.EnvStateBranch, statestore.EnvStatePath} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	base := filepath.Join(e.tmp, "remote")
	old := statestore.GitHubURL
	statestore.GitHubURL = "file://" + base
	t.Cleanup(func() { statestore.GitHubURL = old })
	bare := filepath.Join(base, o, "cfg.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	gitQ(t, bare, "init", "--quiet", "--bare", "--initial-branch=main")
	e.gh.routes["/repos/"+o+"/cfg"] = `{"full_name":"` + o + `/cfg","visibility":"private","private":true}`
	cfg.State.Mode = config.StateGit
	cfg.Backend = config.Backend{}
	return stateRemote{bare: bare, branch: "tfstate"}
}

func gitQ(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.invalid"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// push commits files onto the state branch from a scratch clone, as another
// run would.
func (r stateRemote) push(t *testing.T, files map[string]string) {
	t.Helper()
	w := t.TempDir()
	gitQ(t, w, "init", "--quiet", "--initial-branch="+r.branch)
	if gitQ(t, r.bare, "for-each-ref", "refs/heads/"+r.branch) != "" {
		gitQ(t, w, "fetch", "--quiet", r.bare, r.branch)
		gitQ(t, w, "reset", "--quiet", "--hard", "FETCH_HEAD")
	}
	for p, body := range files {
		full := filepath.Join(w, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		gitQ(t, w, "add", "--", p)
	}
	gitQ(t, w, "commit", "--quiet", "-m", "elsewhere")
	gitQ(t, w, "push", "--quiet", r.bare, "HEAD:refs/heads/"+r.branch)
}

// show is the remote's copy of p, "" when the branch lacks it.
func (r stateRemote) show(t *testing.T, p string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", r.bare, "show", r.branch+":"+p).CombinedOutput()
	if err != nil {
		return ""
	}
	return string(out)
}

// A public config repo's state location must be a separate repository that
// is not public; every refusal comes before any clone, and no error names
// the repository.
func TestOpenStore_PublicScopeRefusesSelfOrPublic(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "acme-org/cfg")
	t.Setenv(statestore.EnvStateBranch, "")
	t.Setenv(statestore.EnvStatePath, "")
	routes := map[string]json.RawMessage{
		"/repos/acme-org/open-state":    json.RawMessage(`{"full_name":"acme-org/open-state","visibility":"public","private":false}`),
		"/repos/acme-org/gone-state":    json.RawMessage(`{"$status":404}`),
		"/repos/acme-org/private-state": json.RawMessage(`{"full_name":"acme-org/private-state","visibility":"private","private":true}`),
		"/repos/acme-org/cfg":           json.RawMessage(`{"full_name":"acme-org/cfg","visibility":"public","private":false}`),
	}
	f, c := ghapitest.New(t, routes)
	cfg := config.Config{Owner: "acme-org", Kind: "org", State: config.State{Mode: config.StateGit},
		Repos: config.Repos{Visibility: config.ScopePublic}}
	for _, tc := range []struct{ repo, want string }{
		{"", "GITHUB_YAML_STATE_REPO is required for a public config repo"},
		{"ACME-ORG/Cfg", "the state repository is public or is this repository"},
		{"acme-org/open-state", "the state repository is public or is this repository"},
		{"acme-org/gone-state", "the state repository is not readable"},
	} {
		t.Run(tc.repo, func(t *testing.T) {
			t.Setenv(statestore.EnvStateRepo, tc.repo)
			cfg.Dir = t.TempDir()
			_, err := openStore(context.Background(), cfg, cfg.Dir, c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			for _, name := range []string{"open-state", "gone-state", "acme-org/cfg", "ACME-ORG/Cfg"} {
				if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(name)) {
					t.Errorf("error names %q: %v", name, err)
				}
			}
			if _, err := os.Stat(filepath.Join(cfg.Dir, statestore.Dir)); !os.IsNotExist(err) {
				t.Errorf("%s/ created before the refusal: %v", statestore.Dir, err)
			}
		})
	}
	if got := f.Requested("/repos/acme-org/cfg"); len(got) != 0 {
		t.Errorf("the self check asked GitHub: %q", got)
	}
	// Without GITHUB_REPOSITORY and an origin remote the config repository is
	// unknown, so the self check cannot pass: the run refuses (and still names
	// no repository) instead of accepting the config repo as its own state.
	t.Run("self unknown", func(t *testing.T) {
		t.Setenv("GITHUB_REPOSITORY", "")
		t.Setenv(statestore.EnvStateRepo, "acme-org/private-state")
		cfg.Dir = t.TempDir()
		_, err := openStore(context.Background(), cfg, cfg.Dir, c)
		if err == nil || !strings.Contains(err.Error(), "cannot tell which repository this config repo is") {
			t.Fatalf("err = %v", err)
		}
		if strings.Contains(err.Error(), "private-state") {
			t.Errorf("error names the state repository: %v", err)
		}
		if _, err := os.Stat(filepath.Join(cfg.Dir, statestore.Dir)); !os.IsNotExist(err) {
			t.Errorf("%s/ created before the refusal: %v", statestore.Dir, err)
		}
	})
	loc := statestore.Location{Repo: "acme-org/private-state", Branch: "tfstate", Path: "."}
	if err := checkStateRepo(c, cfg, loc, "acme-org/cfg"); err != nil {
		t.Fatalf("private state repo refused: %v", err)
	}
	// Outside scope public the config repo itself is the default, and still
	// must not be public.
	cfg.Repos.Visibility = config.ScopeAll
	if err := checkStateRepo(c, cfg, statestore.Location{Repo: "acme-org/cfg"}, "acme-org/cfg"); err == nil {
		t.Fatal("a public state repository was accepted in scope all")
	}
}

func TestApply_RefusesWhenStateBlobChanged(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{"repos/a.tfstate": stateEmptied})
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	var blobs map[string]string
	if err := json.Unmarshal(mustRead(t, filepath.Join(cfg.Dir, StateBlobsFile)), &blobs); err != nil {
		t.Fatal(err)
	}
	if len(blobs["repos/a"]) < 40 {
		t.Fatalf("state-blobs.json = %v, want a blob for repos/a", blobs)
	}
	// A second run changed the stack's state between plan and apply.
	r.push(t, map[string]string{"repos/a.tfstate": stateWithRepo})
	err := Apply(cfg, RepoStack("a"), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "state moved since plan: repos/a") {
		t.Fatalf("err = %v", err)
	}
	if n := countSub(t, e, "apply"); n != 0 {
		t.Errorf("apply calls %d, want 0", n)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, PlanFile(RepoStack("a")))); err != nil {
		t.Errorf("the refused plan was removed: %v", err)
	}
}

// Without a change between plan and apply, the stack applies and its state
// is pushed in one commit.
func TestApply_GitModePushesState(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	r := gitMode(t, e, &cfg)
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if err := Apply(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := r.show(t, "repos/a.tfstate"); !strings.Contains(got, "fake-apply") {
		t.Fatalf("remote repos/a.tfstate = %q", got)
	}
	if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: repos/a (jdoe/cfg@0123abc)" {
		t.Errorf("commit message %q", got)
	}
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "init" && !slices.Contains(c.args, "-backend-config=path="+filepath.Join(mustAbs(t, cfg.Dir), ".state", "repos", "a.tfstate")) {
			t.Errorf("init argv %q", c.args)
		}
	}
}

func TestApplyAll_PushesInDeferOnFailure(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a", "b")
	r := gitMode(t, e, &cfg)
	shows := filepath.Join(e.tmp, "shows")
	if err := os.MkdirAll(shows, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(shows, n+".txt"), []byte("Plan: 0 to add, 1 to change, 0 to destroy.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKE_TF_DIR", shows)
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	script(t, e, "apply", 2, "", "Error: boom", 1)
	err := ApplyAll(cfg, DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "repos/b: tofu apply") {
		t.Fatalf("err = %v, want the second stack's failure", err)
	}
	if got := r.show(t, "repos/a.tfstate"); !strings.Contains(got, "fake-apply") {
		t.Fatalf("the first stack's state was not pushed: %q", got)
	}
	if got := r.show(t, "repos/b.tfstate"); got != "" {
		t.Errorf("repos/b.tfstate pushed: %q", got)
	}
	if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: repos/a, repos/b (jdoe/cfg@0123abc)" {
		t.Errorf("commit message %q", got)
	}
}

// ApplyAll checks every stack's state blob before it applies any.
func TestApplyAll_RefusesWhenStateBlobChanged(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a", "b")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{"repos/b.tfstate": stateEmptied})
	shows := filepath.Join(e.tmp, "shows")
	if err := os.MkdirAll(shows, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(shows, n+".txt"), []byte("Plan: 0 to add, 1 to change, 0 to destroy.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKE_TF_DIR", shows)
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	r.push(t, map[string]string{"repos/b.tfstate": stateWithRepo})
	err := ApplyAll(cfg, DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "state moved since plan: repos/b") {
		t.Fatalf("err = %v", err)
	}
	if n := countSub(t, e, "apply"); n != 0 {
		t.Errorf("apply calls %d, want 0", n)
	}
}

// state push commits and pushes whatever state a failed run left in .state/.
func TestStatePush_PushesLeftState(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	r := gitMode(t, e, &cfg)
	loc := statestore.Location{Repo: "jdoe/cfg", Branch: "tfstate", Path: "."}
	st, err := statestore.Open(context.Background(), loc, cfg.Dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(st.File("repos/a.tfstate")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.File("repos/a.tfstate"), []byte("left"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := StatePush(cfg); err != nil {
		t.Fatal(err)
	}
	if got := r.show(t, "repos/a.tfstate"); got != "left" {
		t.Fatalf("remote repos/a.tfstate = %q", got)
	}
	if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: push (jdoe/cfg@0123abc)" {
		t.Errorf("commit message %q", got)
	}
}

// state push checks the state repository like every other push: one that
// became public since the clone was made gets nothing.
func TestStatePush_RefusesPublicStateRepo(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	r := gitMode(t, e, &cfg)
	r.push(t, map[string]string{"repos/a.tfstate": "before"})
	loc := statestore.Location{Repo: "jdoe/cfg", Branch: "tfstate", Path: "."}
	st, err := statestore.Open(context.Background(), loc, cfg.Dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.File("repos/a.tfstate"), []byte("left"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.gh.routes["/repos/jdoe/cfg"] = `{"full_name":"jdoe/cfg","visibility":"public","private":false}`
	err = StatePush(cfg)
	if !errors.Is(err, errStateRepo) {
		t.Fatalf("err = %v, want errStateRepo", err)
	}
	if got := r.show(t, "repos/a.tfstate"); got != "before" {
		t.Fatalf("remote repos/a.tfstate = %q, want it untouched", got)
	}
}

// baselineTree is a git-mode user tree (owner jdoe) in scope, with
// repos/a.tfstate on the state branch and a clone of it in .state/. In
// scope public the state lives in the private jdoe/state, as a public
// config repo requires; otherwise on the config repo itself (gitMode).
func baselineTree(t *testing.T, e *env, scope string) (config.Config, stateRemote, *statestore.Store) {
	t.Helper()
	return baselineTreeOn(t, e, scope, true)
}

// baselineTreeOn is baselineTree; with seeded false the remote has no state
// branch yet and Open bootstraps one in the clone.
func baselineTreeOn(t *testing.T, e *env, scope string, seeded bool) (config.Config, stateRemote, *statestore.Store) {
	t.Helper()
	cfg := userTree(t, "a")
	r := gitMode(t, e, &cfg)
	cfg.Repos.Visibility = scope
	loc := statestore.Location{Repo: "jdoe/cfg", Branch: "tfstate", Path: "."}
	if scope == config.ScopePublic {
		t.Setenv(statestore.EnvStateRepo, "jdoe/state")
		e.gh.routes["/repos/jdoe/state"] = `{"full_name":"jdoe/state","visibility":"private","private":true}`
		r.bare = filepath.Join(e.tmp, "remote", "jdoe", "state.git")
		if err := os.MkdirAll(r.bare, 0o755); err != nil {
			t.Fatal(err)
		}
		gitQ(t, r.bare, "init", "--quiet", "--bare", "--initial-branch=main")
		loc.Repo = "jdoe/state"
	}
	if seeded {
		r.push(t, map[string]string{"repos/a.tfstate": "before"})
	}
	st, err := statestore.Open(context.Background(), loc, cfg.Dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, r, st
}

// writeBaseline writes body as the unsupported baseline in st.
func writeBaseline(t *testing.T, st *statestore.Store, body string) {
	t.Helper()
	if err := os.WriteFile(st.File(UnsupportedFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// head is the state branch's commit on the remote.
func (r stateRemote) head(t *testing.T) string {
	t.Helper()
	return gitQ(t, r.bare, "rev-parse", r.branch)
}

// CommitBaseline commits the public baseline in the clone and leaves the
// push to a later state push --baseline-only.
func TestCommitBaseline_CommitsWithoutPush(t *testing.T) {
	e := setup(t)
	cfg, r, st := baselineTree(t, e, config.ScopePublic)
	before := r.head(t)
	writeBaseline(t, st, "repos/a: x\n")
	if err := CommitBaseline(cfg, st); err != nil {
		t.Fatal(err)
	}
	if r.head(t) != before {
		t.Error("CommitBaseline pushed")
	}
	if ahead, err := st.Unpushed(context.Background()); err != nil || !ahead {
		t.Errorf("Unpushed = %v, %v; want true", ahead, err)
	}
	if got := gitQ(t, filepath.Join(cfg.Dir, statestore.Dir), "log", "-1", "--format=%s"); got != "state: unsupported (jdoe/cfg@0123abc)" {
		t.Errorf("commit message %q", got)
	}
}

// Outside scope public the baseline lives in the config repo, which its
// owner commits: CommitBaseline does nothing.
func TestCommitBaseline_NoopOutsidePublic(t *testing.T) {
	e := setup(t)
	cfg, _, st := baselineTree(t, e, config.ScopePrivate)
	clone := filepath.Join(cfg.Dir, statestore.Dir)
	before := gitQ(t, clone, "rev-parse", "HEAD")
	writeBaseline(t, st, "repos/a: x\n")
	if err := CommitBaseline(cfg, st); err != nil {
		t.Fatal(err)
	}
	if got := gitQ(t, clone, "rev-parse", "HEAD"); got != before {
		t.Error("CommitBaseline committed outside scope public")
	}
	if err := CommitBaseline(cfg, nil); err != nil {
		t.Errorf("nil store: %v", err)
	}
}

// state push --baseline-only pushes the baseline commits CommitBaseline
// left, and nothing else.
func TestStatePushBaseline_PushesOnlyBaseline(t *testing.T) {
	e := setup(t)
	cfg, r, st := baselineTree(t, e, config.ScopePublic)
	treeBefore := gitQ(t, r.bare, "ls-tree", "-r", "--name-only", r.branch)
	before := r.head(t)
	for _, body := range []string{"repos/a: x\n", "repos/a: x\nrepos/a: y\n"} {
		writeBaseline(t, st, body)
		if err := CommitBaseline(cfg, st); err != nil {
			t.Fatal(err)
		}
	}
	if err := StatePushBaseline(cfg); err != nil {
		t.Fatal(err)
	}
	if got := r.show(t, UnsupportedFile); got != "repos/a: x\nrepos/a: y\n" {
		t.Errorf("remote baseline = %q", got)
	}
	if got := r.show(t, "repos/a.tfstate"); got != "before" {
		t.Errorf("remote repos/a.tfstate = %q", got)
	}
	if got, want := gitQ(t, r.bare, "ls-tree", "-r", "--name-only", r.branch), treeBefore+"\n"+UnsupportedFile; got != want {
		t.Errorf("remote tree %q, want %q", got, want)
	}
	if got := gitQ(t, r.bare, "rev-list", "--count", before+".."+r.branch); got != "2" {
		t.Errorf("remote gained %s commits, want 2", got)
	}
	if got := gitQ(t, r.bare, "log", "--format=%s", "-2", r.branch); got != "state: unsupported (jdoe/cfg@0123abc)\nstate: unsupported (jdoe/cfg@0123abc)" {
		t.Errorf("remote's last two commits %q", got)
	}
}

// Any other change in the clone, committed or not, stops state push
// --baseline-only before it pushes anything, and the error names no stack.
func TestStatePushBaseline_RefusesOtherChanges(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, st *statestore.Store){
		"committed": func(t *testing.T, st *statestore.Store) {
			if err := os.WriteFile(st.File("repos/a.tfstate"), []byte("after"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := st.Commit(context.Background(), "state: repos/a", []string{"repos/a.tfstate"}); err != nil {
				t.Fatal(err)
			}
		},
		"uncommitted": func(t *testing.T, st *statestore.Store) {
			if err := os.WriteFile(st.File("repos/a.tfstate"), []byte("after"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			cfg, r, st := baselineTree(t, e, config.ScopePublic)
			writeBaseline(t, st, "repos/a: x\n")
			if err := CommitBaseline(cfg, st); err != nil {
				t.Fatal(err)
			}
			change(t, st)
			before := r.head(t)
			err := StatePushBaseline(cfg)
			if err == nil || err.Error() != "state push --baseline-only: the state clone holds changes other than the unsupported baseline; nothing pushed" {
				t.Fatalf("err = %v", err)
			}
			if strings.Contains(err.Error(), "repos/a") {
				t.Errorf("err names a stack: %v", err)
			}
			if r.head(t) != before {
				t.Error("the remote moved")
			}
		})
	}
}

// The first state push --baseline-only of a new public config repo: the
// remote has no state branch, so the bootstrap commit goes with the
// baseline; a state file committed in that never-pushed clone stops it.
func TestStatePushBaseline_FreshStateBranch(t *testing.T) {
	t.Run("pushes bootstrap and baseline", func(t *testing.T) {
		e := setup(t)
		cfg, r, st := baselineTreeOn(t, e, config.ScopePublic, false)
		writeBaseline(t, st, "repos/a: x\n")
		if err := CommitBaseline(cfg, st); err != nil {
			t.Fatal(err)
		}
		if err := StatePushBaseline(cfg); err != nil {
			t.Fatal(err)
		}
		if got, want := gitQ(t, r.bare, "ls-tree", "-r", "--name-only", r.branch), ".gitignore\nREADME.md\n"+UnsupportedFile; got != want {
			t.Errorf("remote tree %q, want %q", got, want)
		}
		if got := r.show(t, UnsupportedFile); got != "repos/a: x\n" {
			t.Errorf("remote baseline = %q", got)
		}
	})
	t.Run("refuses a committed state file", func(t *testing.T) {
		e := setup(t)
		cfg, r, st := baselineTreeOn(t, e, config.ScopePublic, false)
		writeBaseline(t, st, "repos/a: x\n")
		if err := CommitBaseline(cfg, st); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(st.File("repos/a.tfstate")), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(st.File("repos/a.tfstate"), []byte("after"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := st.Commit(context.Background(), "state: repos/a", []string{"repos/a.tfstate"}); err != nil {
			t.Fatal(err)
		}
		err := StatePushBaseline(cfg)
		if err == nil || err.Error() != "state push --baseline-only: the state clone holds changes other than the unsupported baseline; nothing pushed" {
			t.Fatalf("err = %v", err)
		}
		if got := gitQ(t, r.bare, "for-each-ref", "refs/heads/"+r.branch); got != "" {
			t.Errorf("the remote gained the state branch: %q", got)
		}
	})
}

func TestStatePushBaseline_RefusesOutsidePublic(t *testing.T) {
	e := setup(t)
	cfg, r, st := baselineTree(t, e, config.ScopePrivate)
	before := r.head(t)
	writeBaseline(t, st, "repos/a: x\n")
	err := StatePushBaseline(cfg)
	if err == nil || err.Error() != "state push --baseline-only: only for repos.visibility public" {
		t.Fatalf("err = %v", err)
	}
	if r.head(t) != before {
		t.Error("the remote moved")
	}
}

// state push --baseline-only checks the state repository like every other
// push: one that became public since the clone was made gets nothing.
func TestStatePushBaseline_RefusesPublicStateRepo(t *testing.T) {
	e := setup(t)
	cfg, r, st := baselineTree(t, e, config.ScopePublic)
	writeBaseline(t, st, "repos/a: x\n")
	if err := CommitBaseline(cfg, st); err != nil {
		t.Fatal(err)
	}
	before := r.head(t)
	e.gh.routes["/repos/jdoe/state"] = `{"full_name":"jdoe/state","visibility":"public","private":false}`
	err := StatePushBaseline(cfg)
	if !errors.Is(err, errStateRepo) {
		t.Fatalf("err = %v, want errStateRepo", err)
	}
	if r.head(t) != before {
		t.Error("the remote moved")
	}
}

// removeStalePlans also removes the plan-time state blobs.
func TestRemoveStalePlans_RemovesStateBlobs(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, StateBlobsFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := removeStalePlans(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("%s survived: %v", StateBlobsFile, err)
	}
}

// No git child, the state store's or the runner's own (git mv, git add,
// rev-parse), inherits the state keys or TF_ENCRYPTION: a wrapper git on
// PATH records any it sees.
func TestGitChildrenGetNoStateKey(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "old")
	r := gitMode(t, e, &cfg)
	t.Setenv("GITHUB_SHA", "") // stateCommitMsg asks git for the short HEAD
	git(t, cfg.Dir, "init", "-q")
	git(t, cfg.Dir, "add", "-A")
	git(t, cfg.Dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "init")
	r.push(t, map[string]string{"repos/old.tfstate": stateWithRepo})

	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrap := t.TempDir()
	log := filepath.Join(wrap, "log")
	body := "#!/bin/sh\necho call >>" + log + "\n" +
		"env | grep -E '^(GITHUB_YAML_STATE_KEY|GITHUB_YAML_STATE_KEY_NEXT|TF_ENCRYPTION)=' | cut -d= -f1 >>" + log + "\n" +
		"exec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(wrap, "git"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrap+":"+os.Getenv("PATH"))
	t.Setenv(EnvStateKeyNext, testStateKeyNext)
	t.Setenv("TF_ENCRYPTION", "{}")
	if err := Rename(cfg, "old", "new"); err != nil {
		t.Fatal(err)
	}
	b := string(mustRead(t, log))
	if !strings.Contains(b, "call") {
		t.Fatal("the wrapper git never ran")
	}
	for _, l := range strings.Split(strings.TrimSpace(b), "\n") {
		if l != "call" {
			t.Errorf("git child got %s", l)
		}
	}
}

// An organization in state mode git runs like a user does: the org and repo
// stacks plan and apply against the state files on the config repository's
// tfstate branch, encrypted with the state key, and apply pushes them. The
// OpenTofu children still authenticate only as the org's App: GITHUB_TOKEN,
// which git uses for the state branch, never reaches them.
func TestOrgGitMode_PlansAndAppliesOnTheStateBranch(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	cfg := tree(t, "org", "", orgFiles(map[string]string{"repos/demo.yaml": "@repo description: d\n"}))
	r := gitMode(t, e, &cfg)
	for _, s := range []Stack{RepoStack("demo"), OrgStack()} {
		if _, err := Plan(cfg, s, DefaultOptions()); err != nil {
			t.Fatalf("plan %s: %v", StackName(s), err)
		}
		if err := Apply(cfg, s, DefaultOptions()); err != nil {
			t.Fatalf("apply %s: %v", StackName(s), err)
		}
	}
	for _, p := range []string{"repos/demo.tfstate", "org.tfstate"} {
		if got := r.show(t, p); !strings.Contains(got, "fake-apply") {
			t.Errorf("remote %s = %q", p, got)
		}
	}
	if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: org (acme-org/cfg@0123abc)" {
		t.Errorf("commit message %q", got)
	}
	dir := mustAbs(t, cfg.Dir)
	sawOrgInit := false
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "version" {
			continue
		}
		if c.sub() == "init" && slices.Contains(c.args, "-backend-config=path="+filepath.Join(dir, ".state", "org.tfstate")) {
			sawOrgInit = true
		}
		if c.sub() == "init" && slices.ContainsFunc(c.args, func(a string) bool { return strings.HasPrefix(a, "-backend-config=bucket=") }) {
			t.Errorf("init argv %q has an S3 backend flag", c.args)
		}
		if c.env["TF_ENCRYPTION"] == "" {
			t.Errorf("%s: no TF_ENCRYPTION", c.sub())
		}
		for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", EnvStateKey} {
			if v, ok := c.env[k]; ok {
				t.Errorf("%s: %s=%q reaches an org stack", c.sub(), k, v)
			}
		}
		if c.env["GITHUB_APP_ID"] != "1" {
			t.Errorf("%s: GITHUB_APP_ID %q, want the App", c.sub(), c.env["GITHUB_APP_ID"])
		}
	}
	if !sawOrgInit {
		t.Error("no init of the org stack on .state/org.tfstate")
	}
}
