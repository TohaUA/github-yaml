package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/statestore"
)

// movedTree is a git-mode user tree (owner jdoe) managing demo in scope,
// with demo's state (repository ID 4242) on the state branch. In scope
// public the state lives in the private jdoe/state, as a public config repo
// requires; otherwise on the config repo itself (gitMode). live is GitHub's
// answer for /repos/jdoe/demo ("" leaves it unrouted: 404).
func movedTree(t *testing.T, e *env, scope, live string) (config.Config, stateRemote) {
	t.Helper()
	fixNow(t, "2026-11-28T10:00:00Z")
	body := "@repo description: demo\n"
	if scope == config.ScopePublic {
		body += "visibility: public\n"
	}
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": body})
	r := gitMode(t, e, &cfg)
	cfg.Repos.Visibility = scope
	if scope == config.ScopePublic {
		t.Setenv(statestore.EnvStateRepo, "jdoe/state")
		e.gh.routes["/repos/jdoe/state"] = `{"full_name":"jdoe/state","visibility":"private","private":true}`
		r.bare = filepath.Join(e.tmp, "remote", "jdoe", "state.git")
		if err := os.MkdirAll(r.bare, 0o755); err != nil {
			t.Fatal(err)
		}
		gitQ(t, r.bare, "init", "--quiet", "--bare", "--initial-branch=main")
	}
	if live != "" {
		e.gh.routes["/repos/jdoe/demo"] = live
	}
	r.push(t, map[string]string{"repos/demo.tfstate": stateWithRepo})
	return cfg, r
}

const (
	livePrivate = `{"id":4242,"name":"demo","full_name":"jdoe/demo","owner":{"login":"jdoe"},"visibility":"private","private":true}`
	livePublic  = `{"id":4242,"name":"demo","full_name":"jdoe/demo","owner":{"login":"jdoe"},"visibility":"public","private":false}`
)

// assertUntouched: a refused moved forget changed nothing, locally or on the
// state branch.
func assertUntouched(t *testing.T, e *env, cfg config.Config, r stateRemote) {
	t.Helper()
	if got := r.show(t, "repos/demo.tfstate"); got != stateWithRepo {
		t.Errorf("remote state changed: %q", got)
	}
	if got := gitQ(t, r.bare, "rev-list", "--count", r.branch); got != "1" {
		t.Errorf("%s commits on the state branch, want 1 (the seed)", got)
	}
	if countSub(t, e, "state") != 0 {
		t.Error("state read or written")
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", "demo.yaml")); err != nil {
		t.Errorf("repos/demo.yaml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "forgotten")); !os.IsNotExist(err) {
		t.Error("tombstone written")
	}
}

// Scope all manages every visibility, so nothing can have moved out of it;
// GitHub is not even asked.
func TestForgetMoved_RefusesInScopeAll(t *testing.T) {
	e := setup(t)
	cfg, r := movedTree(t, e, config.ScopeAll, livePublic)
	err := Forget(cfg, "demo", "moved", "", false)
	if err == nil || !strings.Contains(err.Error(), "repos.visibility") {
		t.Fatalf("err %v", err)
	}
	for _, h := range e.gh.hitsCopy() {
		if h == "/repos/jdoe/demo" {
			t.Error("GitHub asked in scope all")
		}
	}
	assertUntouched(t, e, cfg, r)
}

// The live visibility is still in scope, the repository is gone (404), or it
// now belongs to another owner: a moved forget refuses each.
func TestForgetMoved_RefusesWhenStillInScope(t *testing.T) {
	for name, c := range map[string]struct{ scope, live, want string }{
		"public still public":   {config.ScopePublic, livePublic, "is public on GitHub"},
		"private still private": {config.ScopePrivate, livePrivate, "is private on GitHub"},
		"internal in private":   {config.ScopePrivate, strings.ReplaceAll(livePrivate, `"visibility":"private"`, `"visibility":"internal"`), "is internal on GitHub"},
		"gone":                  {config.ScopePrivate, "", "not found"},
		"transferred": {config.ScopePrivate,
			`{"id":4242,"name":"demo","full_name":"other-org/demo","owner":{"login":"other-org"},"visibility":"public","private":false}`,
			"resolves to other-org/demo"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			cfg, r := movedTree(t, e, c.scope, c.live)
			err := Forget(cfg, "demo", "moved", "", false)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			assertUntouched(t, e, cfg, r)
		})
	}
}

// --tainted-no-id is not for reason moved: a moved repository is live, so
// its ID must be checked. GitHub is not even asked.
func TestForgetMoved_RefusesTaintedFlag(t *testing.T) {
	e := setup(t)
	cfg, r := movedTree(t, e, config.ScopePrivate, livePublic)
	err := Forget(cfg, "demo", "moved", "", true)
	if err == nil || !strings.Contains(err.Error(), "--tainted-no-id") || !strings.Contains(err.Error(), "moved") {
		t.Fatalf("err %v", err)
	}
	if hits := e.gh.hitsCopy(); len(hits) != 0 {
		t.Errorf("GitHub asked: %q", hits)
	}
	assertUntouched(t, e, cfg, r)
}

// The repository ID in state must be the live one: same name, another
// repository (deleted and recreated) is not a move. A state without an ID is
// refused too.
func TestForgetMoved_RefusesIDMismatch(t *testing.T) {
	for name, c := range map[string]struct{ state, live, want string }{
		"other id": {stateWithRepo, strings.Replace(livePublic, `"id":4242`, `"id":9999`, 1), "repository ID 4242 in state is not the live jdoe/demo (9999)"},
		"no id":    {stateNoRepoID, livePublic, "no repository ID"},
		"tainted":  {stateTaintedNoID, livePublic, "no repository ID"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			cfg, r := movedTree(t, e, config.ScopePrivate, c.live)
			if c.state != stateWithRepo {
				r.push(t, map[string]string{"repos/demo.tfstate": c.state})
			}
			err := Forget(cfg, "demo", "moved", "", false)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), "--tainted-no-id") {
				t.Errorf("err %q suggests a flag reason moved refuses", err)
			}
			if got := r.show(t, "repos/demo.tfstate"); got != c.state {
				t.Errorf("remote state changed: %q", got)
			}
			for _, k := range readCalls(t, e.tfLog) {
				if k.sub() == "state" && k.args[1] == "push" {
					t.Error("state pushed")
				}
			}
			if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", "demo.yaml")); err != nil {
				t.Errorf("repos/demo.yaml: %v", err)
			}
			if _, err := os.Stat(filepath.Join(cfg.Dir, "forgotten")); !os.IsNotExist(err) {
				t.Error("tombstone written")
			}
		})
	}
}

// A public config repo keeps no record of a repository that went private:
// no tombstone, no forgotten/ state copy; the state is emptied in one
// commit to the state repository and the repo file leaves.
func TestForgetMoved_PublicScopeWritesNoTombstone(t *testing.T) {
	e := setup(t)
	cfg, r := movedTree(t, e, config.ScopePublic, livePrivate)
	if err := Forget(cfg, "demo", "moved", "", false); err != nil {
		t.Fatal(err)
	}
	assertEmptied(t, []byte(r.show(t, "repos/demo.tfstate")))
	if got := gitQ(t, r.bare, "show", "--name-only", "--format=", r.branch); got != "repos/demo.tfstate" {
		t.Errorf("head commit files %q, want only the emptied state", got)
	}
	if got := gitQ(t, r.bare, "rev-list", "--count", r.branch); got != "2" {
		t.Errorf("%s commits on the state branch, want 2 (the seed and one state commit)", got)
	}
	if got := gitQ(t, r.bare, "ls-tree", "-r", "--name-only", r.branch); strings.Contains(got, "forgotten") {
		t.Errorf("forgotten state copy on the state branch:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "forgotten")); !os.IsNotExist(err) {
		t.Errorf("forgotten/ written into the public config repo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", "demo.yaml")); !os.IsNotExist(err) {
		t.Errorf("repos/demo.yaml still there: %v", err)
	}
	if !strings.Contains(strings.Join(e.gh.hitsCopy(), " "), "/repos/jdoe/demo") {
		t.Fatal("live visibility not checked")
	}
}

// A private config repo records the move like any forget: the forgotten/
// state copy and a tombstone with reason moved.
func TestForgetMoved_PrivateScopeWritesTombstone(t *testing.T) {
	e := setup(t)
	cfg, r := movedTree(t, e, config.ScopePrivate, livePublic)
	if err := Forget(cfg, "demo", "moved", "", false); err != nil {
		t.Fatal(err)
	}
	if got := r.show(t, "forgotten/demo-2026-11-28.tfstate"); got != stateWithRepo {
		t.Fatalf("remote forgotten copy = %q", got)
	}
	assertEmptied(t, []byte(r.show(t, "repos/demo.tfstate")))
	tomb := string(mustRead(t, filepath.Join(cfg.Dir, "forgotten", "demo.yaml")))
	for _, w := range []string{"reason: moved", "new_location: null", "state_key: forgotten/demo-2026-11-28.tfstate", "original_key: repos/demo.tfstate"} {
		if !strings.Contains(tomb, w) {
			t.Errorf("tombstone lacks %q:\n%s", w, tomb)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", "demo.yaml")); !os.IsNotExist(err) {
		t.Errorf("repos/demo.yaml still there: %v", err)
	}
	for _, h := range e.gh.hitsCopy() {
		if strings.HasPrefix(h, "/repositories/") {
			t.Errorf("moved forget used the gone-ID check: %s", h)
		}
	}
}
