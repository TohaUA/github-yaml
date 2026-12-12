package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/statestore"
)

func testClient(e *env) *ghapi.Client { return ghapi.New(e.gh.srv.URL, "t") }

func fixNow(t *testing.T, s string) {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	old := now
	now = func() time.Time { return ts }
	t.Cleanup(func() { now = old })
}

type s3Fake struct {
	mu   sync.Mutex
	reqs []string // "METHOD path auth"
}

func (s *s3Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.reqs = append(s.reqs, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get("X-Amz-Content-Sha256"))
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func forgetTree(t *testing.T, e *env) (*s3Fake, string, func() []string) {
	s3 := &s3Fake{}
	srv := httptest.NewServer(s3)
	t.Cleanup(srv.Close)
	cfg := tree(t, "org", srv.URL, orgFiles(map[string]string{
		"repos/demo.yaml": "@repo description: d\n",
	}))
	keys := func() []string {
		var seq []string
		for _, c := range readCalls(t, e.tfLog) {
			switch c.sub() {
			case "init":
				for _, a := range c.args {
					if k, ok := strings.CutPrefix(a, "-backend-config=key="); ok {
						seq = append(seq, "init "+k)
					}
				}
			case "state":
				seq = append(seq, "state "+c.args[2])
			}
		}
		return seq
	}
	return s3, cfg.Dir, keys
}

func TestForgetWritesTombstone(t *testing.T) {
	for name, route := range map[string]func(e *env){
		"404": func(e *env) {},
		"redirect": func(e *env) {
			e.gh.routes["/repos/acme-org/demo"] = `{"name":"demo","full_name":"other-org/demo","owner":{"login":"other-org"}}`
			e.gh.routes["/repositories/4242"] = `{"id":4242,"full_name":"other-org/demo","owner":{"login":"other-org"}}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			fixNow(t, "2026-11-28T10:00:00Z")
			route(e)
			s3, dir, keys := forgetTree(t, e)
			orig, forgotten := "github/acme-org/repos/demo.tfstate", "github/acme-org/forgotten/demo-2026-11-28.tfstate"
			e.seed(t, orig, stateWithRepo)
			cfg := loadCfg(t, dir)
			if err := Forget(cfg, "demo", "transferred", "other-org/demo", false); err != nil {
				t.Fatal(err)
			}
			want := []string{
				"init " + orig, "state pull",
				"init " + forgotten, "state pull", "state push", "state pull",
				"state pull", "state push", "state pull", // empty the original
			}
			if seq := keys(); !slices.Equal(seq, want) {
				t.Fatalf("sequence %q\nwant %q", seq, want)
			}
			if !slices.Contains(e.gh.hitsCopy(), "/repositories/4242") {
				t.Fatalf("repository ID not checked: %q", e.gh.hitsCopy())
			}
			if len(s3.reqs) != 0 {
				t.Fatalf("S3 HTTP calls %q", s3.reqs)
			}
			if got := string(mustRead(t, e.object(forgotten))); got != stateWithRepo {
				t.Fatalf("forgotten copy %s", got)
			}
			assertEmptied(t, mustRead(t, e.object(orig)))
			tomb := string(mustRead(t, filepath.Join(dir, "forgotten", "demo.yaml")))
			for _, w := range []string{"forgotten_on: \"2026-11-28\"", "reason: transferred", "new_location: other-org/demo",
				"state_key: " + forgotten, "original_key: " + orig} {
				if !strings.Contains(tomb, w) {
					t.Errorf("tombstone lacks %q:\n%s", w, tomb)
				}
			}
			for _, f := range []string{"repos/demo.yaml"} {
				if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
					t.Errorf("%s still there", f)
				}
			}
		})
	}
}

// assertEmptied: the object is the empty state pushed over stateWithRepo.
func assertEmptied(t *testing.T, b []byte) {
	t.Helper()
	var st struct {
		Version          int    `json:"version"`
		TerraformVersion string `json:"terraform_version"`
		Serial           int    `json:"serial"`
		Lineage          string `json:"lineage"`
		Resources        []any  `json:"resources"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if st.Version != 4 || st.TerraformVersion != "1.17.2" || st.Serial != 4 || st.Lineage != "lin-1" || st.Resources == nil || len(st.Resources) != 0 {
		t.Fatalf("not emptied: %s", b)
	}
}

// The name 404s (a token that cannot see a private repo gets 404 too), so
// the repository ID from state decides; nothing is written unless it is
// gone or owned elsewhere.
func TestForgetChecksRepositoryID(t *testing.T) {
	for name, c := range map[string]struct {
		state, route, want string
	}{
		"id still ours": {stateWithRepo, `{"id":4242,"full_name":"acme-org/renamed","owner":{"login":"acme-org"}}`, "still resolves"},
		"no id":         {stateNoRepoID, "", "no repository ID"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			if c.route != "" {
				e.gh.routes["/repositories/4242"] = c.route
			}
			s3, dir, keys := forgetTree(t, e)
			orig := "github/acme-org/repos/demo.tfstate"
			e.seed(t, orig, c.state)
			err := Forget(loadCfg(t, dir), "demo", "transferred", "", false)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v", err)
			}
			for _, k := range keys() {
				if k == "state push" {
					t.Fatal("state pushed")
				}
			}
			if got := string(mustRead(t, e.object(orig))); got != c.state || len(s3.reqs) != 0 {
				t.Fatal("original state touched")
			}
			for _, f := range []string{"repos/demo.yaml"} {
				if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
					t.Errorf("%s removed", f)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "forgotten")); !os.IsNotExist(err) {
				t.Error("tombstone written")
			}
		})
	}
}

// assertForgetUntouched checks that a refused forget wrote nothing: no
// state push, the original state as seeded, no S3 call, repos/demo.yaml
// kept and no tombstone.
func assertForgetUntouched(t *testing.T, e *env, s3 *s3Fake, dir string, keys func() []string, orig, state string) {
	t.Helper()
	for _, k := range keys() {
		if k == "state push" {
			t.Error("state pushed")
		}
	}
	if got := string(mustRead(t, e.object(orig))); got != state || len(s3.reqs) != 0 {
		t.Error("original state touched")
	}
	if _, err := os.Stat(filepath.Join(dir, "repos", "demo.yaml")); err != nil {
		t.Errorf("repos/demo.yaml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "forgotten")); !os.IsNotExist(err) {
		t.Error("tombstone written")
	}
}

// A tainted instance without repo_id is a create GitHub carried out whose
// apply failed before Read recorded the ID. Only the name can be checked,
// and a token that cannot see a private repository gets 404 for it too, so
// forget refuses by default and names the risk and the flag.
func TestForgetTaintedWithoutIDRefusedByDefault(t *testing.T) {
	e := setup(t)
	s3, dir, keys := forgetTree(t, e)
	orig := "github/acme-org/repos/demo.tfstate"
	e.seed(t, orig, stateTaintedNoID)
	err := Forget(loadCfg(t, dir), "demo", "other", "", false)
	if err == nil {
		t.Fatal("forget accepted a tainted state without an ID")
	}
	for _, want := range []string{
		"tainted", "no repository ID", "GitHub created the repository",
		"only the name can be checked", "cannot see a private repository also gets 404",
		"--tainted-no-id",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err %q lacks %q", err, want)
		}
	}
	assertForgetUntouched(t, e, s3, dir, keys, orig, stateTaintedNoID)
}

// With --tainted-no-id the name's 404 is the only check: the state is
// copied and emptied as for any forget.
func TestForgetTaintedWithoutIDWithFlag(t *testing.T) {
	e := setup(t)
	fixNow(t, "2026-11-28T10:00:00Z")
	s3, dir, keys := forgetTree(t, e)
	orig, forgotten := "github/acme-org/repos/demo.tfstate", "github/acme-org/forgotten/demo-2026-11-28.tfstate"
	e.seed(t, orig, stateTaintedNoID)
	if err := Forget(loadCfg(t, dir), "demo", "other", "", true); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"init " + orig, "state pull",
		"init " + forgotten, "state pull", "state push", "state pull",
		"state pull", "state push", "state pull",
	}
	if seq := keys(); !slices.Equal(seq, want) {
		t.Fatalf("sequence %q\nwant %q", seq, want)
	}
	if hits := e.gh.hitsCopy(); !slices.Contains(hits, "/repos/acme-org/demo") {
		t.Fatalf("name not checked: %q", hits)
	}
	if len(s3.reqs) != 0 {
		t.Fatalf("S3 HTTP calls %q", s3.reqs)
	}
	if got := string(mustRead(t, e.object(forgotten))); got != stateTaintedNoID {
		t.Fatalf("forgotten copy %s", got)
	}
	assertEmptied(t, mustRead(t, e.object(orig)))
	if _, err := os.Stat(filepath.Join(dir, "repos", "demo.yaml")); !os.IsNotExist(err) {
		t.Error("repos/demo.yaml still there")
	}
}

// The flag does not skip the name check: a name that still resolves under
// the owner is refused first and nothing is touched.
func TestForgetTaintedFlagRefusesWhileRepoResolves(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/acme-org/demo"] = `{"name":"demo","full_name":"acme-org/demo","owner":{"login":"acme-org"}}`
	s3, dir, keys := forgetTree(t, e)
	orig := "github/acme-org/repos/demo.tfstate"
	e.seed(t, orig, stateTaintedNoID)
	err := Forget(loadCfg(t, dir), "demo", "other", "", true)
	if err == nil || !strings.Contains(err.Error(), "still resolves") {
		t.Fatalf("err %v", err)
	}
	assertForgetUntouched(t, e, s3, dir, keys, orig, stateTaintedNoID)
}

// The flag is for tainted instances only: a state whose instance is not
// tainted and has no ID is still refused.
func TestForgetTaintedFlagNeedsTaintedState(t *testing.T) {
	e := setup(t)
	s3, dir, keys := forgetTree(t, e)
	orig := "github/acme-org/repos/demo.tfstate"
	e.seed(t, orig, stateNoRepoID)
	err := Forget(loadCfg(t, dir), "demo", "other", "", true)
	if err == nil || !strings.Contains(err.Error(), "no repository ID") {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), "--tainted-no-id") {
		t.Errorf("err %q suggests the flag for a state that is not tainted", err)
	}
	assertForgetUntouched(t, e, s3, dir, keys, orig, stateNoRepoID)
}

func TestForgetRefusesWhileRepoResolves(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/acme-org/demo"] = `{"name":"demo","full_name":"acme-org/demo","owner":{"login":"ACME-org"}}`
	s3, dir, _ := forgetTree(t, e)
	cfg := loadCfg(t, dir)
	err := Forget(cfg, "demo", "other", "", false)
	if err == nil || !strings.Contains(err.Error(), "still resolves") {
		t.Fatalf("err %v", err)
	}
	if len(readCalls(t, e.tfLog)) != 0 || len(s3.reqs) != 0 {
		t.Fatal("state touched")
	}
	for _, f := range []string{"repos/demo.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s removed", f)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "forgotten")); !os.IsNotExist(err) {
		t.Error("tombstone written")
	}
}

func TestForgetArgs(t *testing.T) {
	e := setup(t)
	_, dir, _ := forgetTree(t, e)
	cfg := loadCfg(t, dir)
	for _, c := range [][3]string{
		{"demo", "archived", ""},
		{"demo", "transferred", "not-a-full-name"},
		{"missing", "other", ""},
	} {
		if err := Forget(cfg, c[0], c[1], c[2], false); err == nil {
			t.Errorf("%q accepted", c)
		}
	}
}

func TestForgetWithoutState(t *testing.T) {
	e := setup(t)
	fixNow(t, "2026-11-28T10:00:00Z")
	s3, dir, keys := forgetTree(t, e)
	if err := Forget(loadCfg(t, dir), "demo", "other", "", false); err != nil {
		t.Fatal(err)
	}
	if seq := keys(); !slices.Equal(seq, []string{"init github/acme-org/repos/demo.tfstate", "state pull"}) {
		t.Fatalf("sequence %q", seq)
	}
	if len(s3.reqs) != 0 {
		t.Fatal("S3 HTTP call")
	}
	tomb := string(mustRead(t, filepath.Join(dir, "forgotten", "demo.yaml")))
	if !strings.Contains(tomb, "state_key: null") || !strings.Contains(tomb, "original_key: github/acme-org/repos/demo.tfstate") || !strings.Contains(tomb, "new_location: null") {
		t.Fatalf("tombstone:\n%s", tomb)
	}
}

func TestForget_RemovesUnsupportedLines(t *testing.T) {
	e := setup(t)
	fixNow(t, "2026-11-28T10:00:00Z")
	_, dir, _ := forgetTree(t, e)
	if err := os.WriteFile(filepath.Join(dir, "unsupported.txt"), []byte("repos/demo: x\nrepos/c: y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Forget(loadCfg(t, dir), "demo", "other", "", false); err != nil {
		t.Fatal(err)
	}
	if got := string(mustRead(t, filepath.Join(dir, "unsupported.txt"))); got != "repos/c: y\n" {
		t.Fatalf("unsupported.txt %q", got)
	}

	// A missing unsupported.txt is left missing.
	e = setup(t)
	fixNow(t, "2026-11-28T10:00:00Z")
	_, dir, _ = forgetTree(t, e)
	if err := Forget(loadCfg(t, dir), "demo", "other", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "unsupported.txt")); !os.IsNotExist(err) {
		t.Fatalf("unsupported.txt: %v", err)
	}
}

// In git mode the forgotten copy (under the state path's forgotten/) and the
// emptied original land in one state commit; the tombstone names both keys
// relative to the state path.
func TestForget_GitMode_CommitsCopyAndEmptied(t *testing.T) {
	e := setup(t)
	fixNow(t, "2026-11-28T10:00:00Z")
	cfg := userTree(t, "demo")
	r := gitMode(t, e, &cfg)
	t.Setenv(statestore.EnvStatePath, "states/cfg")
	r.push(t, map[string]string{"states/cfg/repos/demo.tfstate": stateWithRepo})
	if err := Forget(cfg, "demo", "transferred", "other-org/demo", false); err != nil {
		t.Fatal(err)
	}
	if got := r.show(t, "states/cfg/forgotten/demo-2026-11-28.tfstate"); got != stateWithRepo {
		t.Fatalf("remote forgotten copy = %q", got)
	}
	assertEmptied(t, []byte(r.show(t, "states/cfg/repos/demo.tfstate")))
	if got := gitQ(t, r.bare, "show", "--name-only", "--format=", r.branch); got != "states/cfg/forgotten/demo-2026-11-28.tfstate\nstates/cfg/repos/demo.tfstate" {
		t.Errorf("head commit files %q, want the copy and the original", got)
	}
	if got := gitQ(t, r.bare, "rev-list", "--count", r.branch); got != "2" {
		t.Errorf("%s commits on the state branch, want 2 (the seed and one state commit)", got)
	}
	if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: repos/demo, forgotten/demo-2026-11-28 (jdoe/cfg@0123abc)" {
		t.Errorf("commit message %q", got)
	}
	tomb := string(mustRead(t, filepath.Join(cfg.Dir, "forgotten", "demo.yaml")))
	for _, w := range []string{"state_key: forgotten/demo-2026-11-28.tfstate", "original_key: repos/demo.tfstate"} {
		if !strings.Contains(tomb, w) {
			t.Errorf("tombstone lacks %q:\n%s", w, tomb)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", "demo.yaml")); !os.IsNotExist(err) {
		t.Errorf("repos/demo.yaml still there: %v", err)
	}
}

// A state move never writes plaintext state to disk: every `tofu state
// push` of rename and forget reads the state from stdin, so an interrupted
// run (Ctrl-C, SIGTERM) leaves no plaintext *.tfstate in TMPDIR.
func TestStateMovesPushFromStdin(t *testing.T) {
	for name, run := range map[string]func(t *testing.T, e *env){
		"rename": func(t *testing.T, e *env) {
			cfg := userTree(t, "old")
			r := gitMode(t, e, &cfg)
			git(t, cfg.Dir, "init", "-q")
			git(t, cfg.Dir, "add", "-A")
			r.push(t, map[string]string{"repos/old.tfstate": stateWithRepo})
			if err := Rename(cfg, "old", "new"); err != nil {
				t.Fatal(err)
			}
		},
		"forget": func(t *testing.T, e *env) {
			fixNow(t, "2026-11-28T10:00:00Z")
			cfg := userTree(t, "demo")
			r := gitMode(t, e, &cfg)
			r.push(t, map[string]string{"repos/demo.tfstate": stateWithRepo})
			if err := Forget(cfg, "demo", "other", "", false); err != nil {
				t.Fatal(err)
			}
			if got := r.show(t, "forgotten/demo-2026-11-28.tfstate"); got != stateWithRepo {
				t.Fatalf("forgotten copy = %q", got)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			run(t, e)
			pushes := 0
			for _, c := range readCalls(t, e.tfLog) {
				if c.sub() == "state" && c.args[2] == "push" {
					pushes++
					if last := c.args[len(c.args)-1]; last != "-" {
						t.Errorf("state push argv %q: want the state from stdin, not a file", c.args)
					}
				}
			}
			if pushes == 0 {
				t.Fatal("no state push")
			}
			_ = filepath.WalkDir(tmp, func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.HasSuffix(p, ".tfstate") {
					t.Errorf("plaintext state left in TMPDIR: %s", p)
				}
				return nil
			})
		})
	}
}

// Every temp root of a state move is a 0700 dir (it holds plaintext state
// for `state push`), removed before Rename or Forget returns.
func TestStateTempDirsAre0700AndRemoved(t *testing.T) {
	for name, run := range map[string]func(t *testing.T, e *env){
		"rename": func(t *testing.T, e *env) {
			cfg := userTree(t, "old")
			r := gitMode(t, e, &cfg)
			git(t, cfg.Dir, "init", "-q")
			git(t, cfg.Dir, "add", "-A")
			r.push(t, map[string]string{"repos/old.tfstate": stateWithRepo})
			if err := Rename(cfg, "old", "new"); err != nil {
				t.Fatal(err)
			}
		},
		"forget": func(t *testing.T, e *env) {
			cfg := userTree(t, "demo")
			r := gitMode(t, e, &cfg)
			r.push(t, map[string]string{"repos/demo.tfstate": stateWithRepo})
			if err := Forget(cfg, "demo", "other", "", false); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			modes := map[string]os.FileMode{}
			old := tempDirHook
			tempDirHook = func(dir string) {
				fi, err := os.Stat(dir)
				if err != nil {
					t.Errorf("stat %s: %v", dir, err)
					return
				}
				modes[dir] = fi.Mode().Perm()
			}
			t.Cleanup(func() { tempDirHook = old })
			run(t, e)
			if len(modes) == 0 {
				t.Fatal("no temp dir recorded")
			}
			for dir, m := range modes {
				if m != 0o700 {
					t.Errorf("%s mode %o, want 700", dir, m)
				}
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Errorf("%s left behind: %v", dir, err)
				}
			}
		})
	}
}

// forgetWithOverride is forgetTree plus dependabot/demo.yaml and a
// dependabot-policy.yaml, seeded for a transferred forget.
func forgetWithOverride(t *testing.T, e *env) (dir string, policy []byte) {
	t.Helper()
	fixNow(t, "2026-11-28T10:00:00Z")
	_, dir, _ = forgetTree(t, e)
	policy = []byte(fmt.Sprintf(hdr, "dependabot-policy") + "labels: [deps]\n")
	for rel, body := range map[string][]byte{
		"dependabot/demo.yaml":   []byte(fmt.Sprintf(hdr, "dependabot-repo") + "ecosystems: {}\n"),
		"dependabot-policy.yaml": policy,
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.seed(t, "github/acme-org/repos/demo.tfstate", stateWithRepo)
	return dir, policy
}

func TestForget_RemovesDependabotOverride(t *testing.T) {
	e := setup(t)
	dir, policy := forgetWithOverride(t, e) // not a git repository
	if err := Forget(loadCfg(t, dir), "demo", "transferred", "other-org/demo", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "dependabot", "demo.yaml")); !os.IsNotExist(err) {
		t.Errorf("dependabot/demo.yaml still there: %v", err)
	}
	if got := mustRead(t, filepath.Join(dir, "dependabot-policy.yaml")); !bytes.Equal(got, policy) {
		t.Errorf("dependabot-policy.yaml changed:\n%s", got)
	}
}

// A config README stages a forget with `git add -A repos forgotten`, so
// Forget stages the override's deletion itself.
func TestForget_StagesDependabotOverrideDeletion(t *testing.T) {
	e := setup(t)
	dir, _ := forgetWithOverride(t, e)
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	// A commit, so the staged deletion shows against HEAD.
	git(t, dir, "-c", "user.name=example-user", "-c", "user.email=example-user@example.test", "commit", "-q", "--no-gpg-sign", "-m", "init")
	if err := Forget(loadCfg(t, dir), "demo", "transferred", "other-org/demo", false); err != nil {
		t.Fatal(err)
	}
	if out := stagedNameStatus(t, dir); !strings.Contains(out, "D\tdependabot/demo.yaml") {
		t.Fatalf("deletion not staged:\n%s", out)
	}
}
