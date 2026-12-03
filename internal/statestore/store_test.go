package statestore

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
)

// The tests run git against a local bare repository through file://, with
// no global or system git config, so no identity, signing or helper of the
// machine applies.
func TestMain(m *testing.M) {
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{EnvStateRepo, EnvStateBranch, EnvStatePath, "GITHUB_REPOSITORY", "GITHUB_TOKEN"} {
		os.Unsetenv(k)
	}
	os.Exit(m.Run())
}

const stateRepo = "acme-org/cfg-state"

type remote struct {
	bare string // the bare repository
	loc  Location
}

// newRemote creates an empty bare repository for stateRepo and points
// GitHubURL at its parent.
func newRemote(t *testing.T) remote {
	t.Helper()
	base := t.TempDir()
	old := GitHubURL
	GitHubURL = "file://" + base
	t.Cleanup(func() { GitHubURL = old })
	bare := filepath.Join(base, stateRepo+".git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, bare, "init", "--quiet", "--bare", "--initial-branch=main")
	return remote{bare: bare, loc: Location{Repo: stateRepo, Branch: DefaultBranch, Path: "."}}
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-c", "user.name=test", "-c", "user.email=test@example.invalid"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// seed pushes a commit with files onto the state branch from a scratch clone.
func (r remote) seed(t *testing.T, files map[string]string) {
	t.Helper()
	w := t.TempDir()
	gitT(t, w, "init", "--quiet", "--initial-branch="+r.loc.Branch)
	if gitT(t, r.bare, "for-each-ref", "refs/heads/"+r.loc.Branch) != "" {
		gitT(t, w, "fetch", "--quiet", r.bare, r.loc.Branch)
		gitT(t, w, "reset", "--quiet", "--hard", "FETCH_HEAD")
	}
	for p, body := range files {
		writeFile(t, filepath.Join(w, p), body)
		gitT(t, w, "add", "--", p)
	}
	gitT(t, w, "commit", "--quiet", "-m", "seed")
	gitT(t, w, "push", "--quiet", r.bare, "HEAD:refs/heads/"+r.loc.Branch)
}

// show is the remote's copy of p on the state branch.
func (r remote) show(t *testing.T, p string) string {
	t.Helper()
	return gitT(t, r.bare, "show", r.loc.Branch+":"+p)
}

func (r remote) tree(t *testing.T) []string {
	t.Helper()
	return strings.Fields(gitT(t, r.bare, "ls-tree", "-r", "--name-only", r.loc.Branch))
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, r remote, git GitRunner) (*Store, string) {
	t.Helper()
	cfgDir := t.TempDir()
	s, err := Open(context.Background(), r.loc, cfgDir, git)
	if err != nil {
		t.Fatal(err)
	}
	return s, cfgDir
}

func TestOpen_ClonesExistingBranch(t *testing.T) {
	r := newRemote(t)
	r.seed(t, map[string]string{"repos/a.tfstate": "v1"})
	s, cfgDir := open(t, r, nil)
	if got := string(mustRead(t, s.File("repos/a.tfstate"))); got != "v1" {
		t.Fatalf("repos/a.tfstate = %q", got)
	}
	if want := filepath.Join(cfgDir, ".state", "repos", "a.tfstate"); s.File("repos/a.tfstate") != want {
		t.Errorf("File = %s, want %s", s.File("repos/a.tfstate"), want)
	}
	fi, err := os.Stat(filepath.Join(cfgDir, ".state"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf(".state mode %v, want 0700", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(cfgDir, ".state", ".git", "shallow")); err != nil {
		t.Errorf("not a shallow clone: %v", err)
	}
	id, err := s.BlobID("repos/a.tfstate")
	if err != nil || len(id) < 40 {
		t.Errorf("BlobID = %q, %v", id, err)
	}
	if id, err := s.BlobID("repos/missing.tfstate"); err != nil || id != "" {
		t.Errorf("BlobID of a missing file = %q, %v; want empty", id, err)
	}

	// A second Open of the same clone fetches what another clone pushed.
	r.seed(t, map[string]string{"repos/a.tfstate": "v2"})
	again, err := Open(context.Background(), r.loc, cfgDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(mustRead(t, again.File("repos/a.tfstate"))); got != "v2" {
		t.Fatalf("after reopen repos/a.tfstate = %q, want v2", got)
	}
}

func TestOpen_BootstrapsOrphanBranch(t *testing.T) {
	r := newRemote(t)
	s, cfgDir := open(t, r, nil)
	for name, want := range map[string]string{"README.md": "encrypted OpenTofu state; do not edit", ".gitignore": "*.lock.info"} {
		b := string(mustRead(t, filepath.Join(cfgDir, ".state", name)))
		if !strings.Contains(b, want) {
			t.Errorf("%s = %q, want it to contain %q", name, b, want)
		}
	}
	ign := string(mustRead(t, filepath.Join(cfgDir, ".state", ".gitignore")))
	for _, p := range []string{"*.lock.info", "*.backup", "*.tfstate.backup"} {
		if !slices.Contains(strings.Split(ign, "\n"), p) {
			t.Errorf(".gitignore lacks %s", p)
		}
	}
	if got := gitT(t, s.dir, "log", "--format=%s"); got != "state: bootstrap" {
		t.Errorf("log = %q, want one bootstrap commit", got)
	}
	if refs := gitT(t, r.bare, "for-each-ref"); refs != "" {
		t.Fatalf("bootstrap pushed: %q", refs)
	}
	fi, _ := os.Stat(filepath.Join(cfgDir, ".state"))
	if fi.Mode().Perm() != 0o700 {
		t.Errorf(".state mode %v, want 0700", fi.Mode().Perm())
	}

	// The first CommitAndPush pushes the bootstrap commit with the state.
	writeFile(t, s.File("repos/a.tfstate"), "A")
	if err := s.CommitAndPush(context.Background(), "state: repos/a", []string{"repos/a.tfstate"}); err != nil {
		t.Fatal(err)
	}
	if got := r.tree(t); !slices.Equal(got, []string{".gitignore", "README.md", "repos/a.tfstate"}) {
		t.Errorf("remote tree %q", got)
	}
}

func TestCommitAndPush_OnlyGivenPathspec(t *testing.T) {
	r := newRemote(t)
	r.seed(t, map[string]string{".gitignore": bootstrapIgnore})
	s, _ := open(t, r, nil)
	writeFile(t, s.File("repos/a.tfstate"), "A")
	writeFile(t, s.File("repos/b.tfstate"), "B") // not in paths
	writeFile(t, s.File("x.lock.info"), "lock")
	writeFile(t, s.File("foo.txt"), "stray")
	if err := s.CommitAndPush(context.Background(), "state: repos/a (local@abc)", []string{"repos/a.tfstate", "repos/gone.tfstate"}); err != nil {
		t.Fatal(err)
	}
	if got := r.tree(t); !slices.Equal(got, []string{".gitignore", "repos/a.tfstate"}) {
		t.Errorf("remote tree %q, want only .gitignore and repos/a.tfstate", got)
	}
	if got := gitT(t, r.bare, "log", "-1", "--format=%s", r.loc.Branch); got != "state: repos/a (local@abc)" {
		t.Errorf("message %q", got)
	}
	st := gitT(t, s.dir, "status", "--porcelain", "--untracked-files=all")
	for _, want := range []string{"?? foo.txt", "?? repos/b.tfstate"} {
		if !strings.Contains(st, want) {
			t.Errorf("status lacks %q:\n%s", want, st)
		}
	}
	if strings.Contains(st, "lock.info") {
		t.Errorf("x.lock.info not ignored:\n%s", st)
	}

	// Nothing staged: no commit, no push.
	before := gitT(t, r.bare, "rev-parse", r.loc.Branch)
	if err := s.CommitAndPush(context.Background(), "state: again", []string{"repos/a.tfstate"}); err != nil {
		t.Fatal(err)
	}
	if after := gitT(t, r.bare, "rev-parse", r.loc.Branch); after != before {
		t.Errorf("a no-op CommitAndPush moved the branch")
	}
}

// Commit is the commit half of CommitAndPush: one commit of the given path
// alone, and the remote branch never moves. (That CommitAndPush still
// pushes is TestCommitAndPush_OnlyGivenPathspec.)
func TestCommit_DoesNotPush(t *testing.T) {
	r := newRemote(t)
	r.seed(t, map[string]string{"repos/a.tfstate": "a1"})
	s, _ := open(t, r, nil)
	remoteBefore := gitT(t, r.bare, "rev-parse", r.loc.Branch)
	headBefore := gitT(t, s.dir, "rev-parse", "HEAD")
	writeFile(t, s.File("unsupported.txt"), "repos/a: x\n")
	writeFile(t, s.File("repos/a.tfstate"), "a2") // not in paths
	if err := s.Commit(context.Background(), "state: unsupported", []string{"unsupported.txt"}); err != nil {
		t.Fatal(err)
	}
	if after := gitT(t, r.bare, "rev-parse", r.loc.Branch); after != remoteBefore {
		t.Errorf("Commit moved the remote branch")
	}
	if got := gitT(t, s.dir, "rev-parse", "HEAD~1"); got != headBefore {
		t.Errorf("HEAD~1 = %s, want the clone's previous HEAD %s", got, headBefore)
	}
	if got := gitT(t, s.dir, "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD"); got != "unsupported.txt" {
		t.Errorf("commit holds %q, want only unsupported.txt", got)
	}
	if ahead, err := s.Unpushed(context.Background()); err != nil || !ahead {
		t.Errorf("Unpushed = %v, %v; want true", ahead, err)
	}
}

// UnpushedPaths lists what a push would carry beyond the remote, and what
// is waiting in the working tree: paths of commits ahead, tracked changes,
// and untracked state files; never other untracked files.
func TestUnpushedPaths_AheadDirtyAndUntrackedState(t *testing.T) {
	r := newRemote(t)
	r.seed(t, map[string]string{"p/a.tfstate": "a1"})
	s, _ := open(t, r, nil)
	writeFile(t, s.File("p/unsupported.txt"), "baseline\n")
	if err := s.Commit(context.Background(), "state: unsupported", []string{"p/unsupported.txt"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, s.File("p/a.tfstate"), "a2")
	writeFile(t, s.File("p/b.tfstate"), "b1")
	writeFile(t, s.File("notes.txt"), "stray")
	got, err := s.UnpushedPaths(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"p/a.tfstate", "p/b.tfstate", "p/unsupported.txt"}; !slices.Equal(got, want) {
		t.Fatalf("UnpushedPaths = %q, want %q", got, want)
	}
}

// A state branch the remote does not have yet (a first push of a new
// config repo): there is no remote-tracking ref, so every file of HEAD is
// unpushed, the bootstrap commit's files included, and a committed state
// file must show up too.
func TestUnpushedPaths_NeverPushedBranchListsAllOfHead(t *testing.T) {
	r := newRemote(t)
	s, _ := open(t, r, nil)
	ctx := context.Background()
	writeFile(t, s.File("unsupported.txt"), "baseline\n")
	if err := s.Commit(ctx, "state: unsupported", []string{"unsupported.txt"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.UnpushedPaths(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".gitignore", "README.md", "unsupported.txt"}; !slices.Equal(got, want) {
		t.Fatalf("UnpushedPaths = %q, want %q", got, want)
	}
	writeFile(t, s.File("repos/a.tfstate"), "a1")
	if err := s.Commit(ctx, "state: repos/a", []string{"repos/a.tfstate"}); err != nil {
		t.Fatal(err)
	}
	got, err = s.UnpushedPaths(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".gitignore", "README.md", "repos/a.tfstate", "unsupported.txt"}; !slices.Equal(got, want) {
		t.Fatalf("after a state commit UnpushedPaths = %q, want %q", got, want)
	}
}

func TestCommitAndPush_RebasesDisjointChange(t *testing.T) {
	r := newRemote(t)
	r.seed(t, map[string]string{"repos/a.tfstate": "a1", "repos/b.tfstate": "b1"})
	ours, _ := open(t, r, nil)
	theirs, _ := open(t, r, nil)
	writeFile(t, theirs.File("repos/b.tfstate"), "b2")
	if err := theirs.CommitAndPush(context.Background(), "state: repos/b", []string{"repos/b.tfstate"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, ours.File("repos/a.tfstate"), "a2")
	if err := ours.CommitAndPush(context.Background(), "state: repos/a", []string{"repos/a.tfstate"}); err != nil {
		t.Fatal(err)
	}
	if a, b := r.show(t, "repos/a.tfstate"), r.show(t, "repos/b.tfstate"); a != "a2" || b != "b2" {
		t.Fatalf("remote a=%q b=%q, want a2 b2", a, b)
	}
}

func TestCommitAndPush_SameFileConflictIsStateMoved(t *testing.T) {
	r := newRemote(t)
	r.seed(t, map[string]string{"repos/a.tfstate": "a1"})
	ours, _ := open(t, r, nil)
	theirs, _ := open(t, r, nil)
	writeFile(t, theirs.File("repos/a.tfstate"), "theirs")
	if err := theirs.CommitAndPush(context.Background(), "state: repos/a", []string{"repos/a.tfstate"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, ours.File("repos/a.tfstate"), "ours")
	err := ours.CommitAndPush(context.Background(), "state: repos/a", []string{"repos/a.tfstate"})
	if !errors.Is(err, ErrStateMoved) || !strings.Contains(err.Error(), "repos/a.tfstate") {
		t.Fatalf("err = %v, want ErrStateMoved naming repos/a.tfstate", err)
	}
	if _, err := os.Stat(filepath.Join(ours.dir, ".git", "rebase-merge")); !os.IsNotExist(err) {
		t.Errorf("rebase not aborted: %v", err)
	}
	if got := r.show(t, "repos/a.tfstate"); got != "theirs" {
		t.Errorf("remote a = %q, want theirs", got)
	}
	if got := gitT(t, ours.dir, "log", "-1", "--format=%s"); got != "state: repos/a" {
		t.Errorf("local commit lost: %q", got)
	}
}

func TestCommitAndPush_RemoteUnreachable_KeepsCommit(t *testing.T) {
	r := newRemote(t)
	r.seed(t, map[string]string{"repos/a.tfstate": "a1"})
	s, cfgDir := open(t, r, nil)
	moved := r.bare + ".away"
	if err := os.Rename(r.bare, moved); err != nil {
		t.Fatal(err)
	}
	writeFile(t, s.File("repos/a.tfstate"), "a2")
	err := s.CommitAndPush(context.Background(), "state: repos/a (local@abc)", []string{"repos/a.tfstate"})
	if !errors.Is(err, ErrNotPushed) || !strings.Contains(err.Error(), "state not pushed") {
		t.Fatalf("err = %v, want state not pushed", err)
	}
	if strings.Contains(err.Error(), stateRepo) || strings.Contains(err.Error(), "cfg-state") {
		t.Errorf("error names the state repository: %v", err)
	}
	if got := gitT(t, s.dir, "log", "-1", "--format=%s"); got != "state: repos/a (local@abc)" {
		t.Fatalf("local commit %q, want the state commit", got)
	}
	if err := os.Rename(moved, r.bare); err != nil {
		t.Fatal(err)
	}
	// The recovery (`state push`) attaches to the clone as it is and pushes
	// the kept commit; nothing new is staged.
	again, err := Attach(context.Background(), r.loc, cfgDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := again.StateKeys()
	if err != nil || !slices.Equal(keys, []string{"repos/a.tfstate"}) {
		t.Fatalf("StateKeys = %q, %v", keys, err)
	}
	if err := again.CommitAndPush(context.Background(), "state: push", keys); err != nil {
		t.Fatal(err)
	}
	if got := r.show(t, "repos/a.tfstate"); got != "a2" {
		t.Fatalf("remote a = %q, want a2", got)
	}
	if got := gitT(t, r.bare, "log", "-1", "--format=%s", r.loc.Branch); got != "state: repos/a (local@abc)" {
		t.Errorf("pushed commit %q", got)
	}
}

// snapshot is what a refused Open must leave alone in a .state/ directory:
// every file's content outside .git, and, in a clone, HEAD's commit and
// branch and the index-and-worktree status.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			snap["file:"+filepath.ToSlash(rel)] = string(mustRead(t, p))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		snap["head"] = gitT(t, dir, "rev-parse", "HEAD")
		snap["branch"] = gitT(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
		snap["status"] = gitT(t, dir, "status", "--porcelain", "--untracked-files=all")
	}
	return snap
}

// TestOpen_RefusesWrongOrDirtyState: Open must not reuse a .state/ that is
// not a clean clone of the state location, so a local run never rebases over
// or discards what a failed run left. Each case is refused with its own
// message and leaves .state/ as it found it, even when the remote has moved
// on (a reuse would rebase onto it).
func TestOpen_RefusesWrongOrDirtyState(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, r remote, cfgDir string) Location
		want  string
	}{
		{
			name: "non-git directory",
			setup: func(t *testing.T, r remote, cfgDir string) Location {
				writeFile(t, filepath.Join(cfgDir, Dir, "repos", "a.tfstate"), "left behind")
				return r.loc
			},
			want: "state: .state/ exists and is not a git clone; remove it",
		},
		{
			name: "clone of another location",
			setup: func(t *testing.T, r remote, cfgDir string) Location {
				mustOpen(t, r.loc, cfgDir)
				other := r.loc
				other.Repo = "acme-org/other-state"
				return other
			},
			want: "state: .state/ is a clone of another state location; push or remove it",
		},
		{
			name: "clone on another branch",
			setup: func(t *testing.T, r remote, cfgDir string) Location {
				s := mustOpen(t, r.loc, cfgDir)
				gitT(t, s.dir, "checkout", "--quiet", "-b", "elsewhere")
				return r.loc
			},
			want: "state: .state/ is not on the state branch; push or remove it",
		},
		{
			name: "modified tracked tfstate",
			setup: func(t *testing.T, r remote, cfgDir string) Location {
				s := mustOpen(t, r.loc, cfgDir)
				writeFile(t, s.File("repos/a.tfstate"), "local, uncommitted")
				return r.loc
			},
			want: "state: .state/ has uncommitted state changes; run github-yaml state push first",
		},
		{
			name: "untracked new tfstate",
			setup: func(t *testing.T, r remote, cfgDir string) Location {
				s := mustOpen(t, r.loc, cfgDir)
				writeFile(t, s.File("repos/new.tfstate"), "never committed")
				return r.loc
			},
			want: "state: .state/ has uncommitted state changes; run github-yaml state push first",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRemote(t)
			r.seed(t, map[string]string{"repos/a.tfstate": "a1"})
			cfgDir := t.TempDir()
			loc := tc.setup(t, r, cfgDir)
			r.seed(t, map[string]string{"repos/a.tfstate": "a2"}) // the remote moves on
			dir := filepath.Join(cfgDir, Dir)
			before := snapshot(t, dir)

			s, err := Open(context.Background(), loc, cfgDir, nil)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Open = %v, %v; want the error %q", s, err, tc.want)
			}
			if after := snapshot(t, dir); !maps.Equal(after, before) {
				t.Errorf(".state/ changed under a refused Open:\nbefore %q\nafter  %q", before, after)
			}
		})
	}
}

// A stray untracked file that is not a *.tfstate does not hold state, so it
// does not block Open: the dirty-state refusal is about state only.
func TestOpen_StrayUntrackedFileIsNotDirtyState(t *testing.T) {
	r := newRemote(t)
	r.seed(t, map[string]string{"repos/a.tfstate": "a1"})
	cfgDir := t.TempDir()
	s := mustOpen(t, r.loc, cfgDir)
	writeFile(t, filepath.Join(s.dir, "notes.txt"), "stray")
	if _, err := Open(context.Background(), r.loc, cfgDir, nil); err != nil {
		t.Fatalf("Open with only a stray notes.txt: %v", err)
	}
}

// A url.<base>.insteadOf rewrite of the state server in the user's global git
// config (https://github.com/<org>/ to SSH, say) changes what `git remote
// get-url` prints but not the clone's configured origin: a later Open must
// reuse the clone, and a clone of another location must still be refused.
func TestOpen_ReusesCloneUnderInsteadOfRewrite(t *testing.T) {
	r := newRemote(t)
	r.seed(t, map[string]string{"repos/a.tfstate": "a1"})
	base := strings.TrimPrefix(GitHubURL, "file://")
	global := filepath.Join(t.TempDir(), "gitconfig")
	gitT(t, t.TempDir(), "config", "--file", global, "url."+base+"/.insteadOf", GitHubURL+"/")
	t.Setenv("GIT_CONFIG_GLOBAL", global)

	cfgDir := t.TempDir()
	mustOpen(t, r.loc, cfgDir)
	r.seed(t, map[string]string{"repos/a.tfstate": "a2"})
	s, err := Open(context.Background(), r.loc, cfgDir, nil)
	if err != nil {
		t.Fatalf("reopen under an insteadOf rewrite: %v", err)
	}
	if got := string(mustRead(t, s.File("repos/a.tfstate"))); got != "a2" {
		t.Fatalf("after reopen repos/a.tfstate = %q, want a2", got)
	}

	other := r.loc
	other.Repo = "acme-org/other-state"
	want := "state: .state/ is a clone of another state location; push or remove it"
	if _, err := Open(context.Background(), other, cfgDir, nil); err == nil || err.Error() != want {
		t.Fatalf("Open of another location = %v; want the error %q", err, want)
	}
}

func TestAttach_RefusesMissingClone(t *testing.T) {
	r := newRemote(t)
	r.seed(t, map[string]string{"repos/a.tfstate": "a1"})
	cfgDir := t.TempDir()
	s, err := Attach(context.Background(), r.loc, cfgDir, nil)
	if want := "state: no .state/ clone here; nothing to push"; err == nil || err.Error() != want {
		t.Fatalf("Attach = %v, %v; want the error %q", s, err, want)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, Dir)); !os.IsNotExist(err) {
		t.Errorf("Attach created .state/: %v", err)
	}
}

func mustOpen(t *testing.T, loc Location, cfgDir string) *Store {
	t.Helper()
	s, err := Open(context.Background(), loc, cfgDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// recorder wraps ExecGit and keeps every argv.
type recorder struct {
	mu    sync.Mutex
	calls [][]string
}

func (r *recorder) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, append([]string(nil), args...))
	r.mu.Unlock()
	return ExecGit(ctx, dir, args...)
}

func TestCommitAndPush_NeverForces(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "tok-never-in-argv")
	r := newRemote(t)
	r.seed(t, map[string]string{"repos/a.tfstate": "a1", "repos/b.tfstate": "b1"})
	rec := &recorder{}
	ours, _ := open(t, r, rec.run)
	theirs, _ := open(t, r, nil)
	writeFile(t, theirs.File("repos/b.tfstate"), "b2")
	if err := theirs.CommitAndPush(context.Background(), "state: repos/b", []string{"repos/b.tfstate"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, ours.File("repos/a.tfstate"), "a2")
	if err := ours.CommitAndPush(context.Background(), "state: repos/a", []string{"repos/a.tfstate"}); err != nil {
		t.Fatal(err)
	}
	pushes := 0
	for _, c := range rec.calls {
		if len(c) < 2 || c[0] != "-c" || c[1] != "credential.helper=" {
			t.Errorf("git %q runs without an empty credential.helper", c)
		}
		if subcommand(c) == "push" {
			pushes++
		}
		for _, a := range c {
			if a == "-f" || strings.HasPrefix(a, "--force") || strings.HasPrefix(a, "+") && subcommand(c) == "push" {
				t.Errorf("forcing argument %q in git %q", a, c)
			}
			if strings.Contains(a, "tok-never-in-argv") {
				t.Errorf("token in argv: %q", c)
			}
			if a == "-A" || a == "--all" {
				t.Errorf("git %q stages everything", c)
			}
		}
	}
	if pushes < 2 {
		t.Errorf("%d pushes, want a rejected push and its retry", pushes)
	}
}

func TestGitEnv_TokenAsExtraHeader(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_DIR", "/elsewhere")
	env := gitEnv()
	want := []string{
		"GIT_CONFIG_KEY_1=http.https://github.com/.extraheader",
		"GIT_CONFIG_VALUE_1=AUTHORIZATION: basic eC1hY2Nlc3MtdG9rZW46dG9r", // base64("x-access-token:tok")
		"GIT_CONFIG_COUNT=2", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C",
	}
	for _, w := range want {
		if !slices.Contains(env, w) {
			t.Errorf("env lacks %q", w)
		}
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_DIR=") || kv == "GIT_CONFIG_COUNT=1" {
			t.Errorf("env keeps %q", kv)
		}
	}
}

// stateKeyVars are the variables no git child may inherit: the state keys
// and OpenTofu's encryption settings built from them.
var stateKeyVars = []string{"GITHUB_YAML_STATE_KEY", "GITHUB_YAML_STATE_KEY_NEXT", "TF_ENCRYPTION"} // secret-scan: allow

func TestGitEnv_DropsStateKeys(t *testing.T) {
	for _, k := range stateKeyVars {
		t.Setenv(k, "k1:dummy-passphrase-for-statestore-tests")
	}
	for _, env := range [][]string{gitEnv(), Environ()} {
		for _, kv := range env {
			k, _, _ := strings.Cut(kv, "=")
			if slices.Contains(stateKeyVars, k) {
				t.Errorf("git env keeps %s", k)
			}
		}
	}
}

// State commits are machine commits: the user's global hooks
// (core.hooksPath) never run, commit signing is off, and no hook could see
// the state keys anyway. A global config that sets both must not change a
// clone, a commit, a rebase or a push.
func TestCommitAndPush_IgnoresGlobalHooksAndSigning(t *testing.T) {
	for _, k := range stateKeyVars {
		t.Setenv(k, "k1:dummy-passphrase-for-statestore-tests")
	}
	home := t.TempDir()
	hooks := filepath.Join(home, "hooks")
	marker := filepath.Join(home, "hook-ran")
	for _, h := range []string{"pre-commit", "commit-msg", "post-commit", "post-checkout", "pre-push", "post-rewrite", "reference-transaction"} {
		// The bare remote's receive side (GitHub in real runs) reads the
		// same global config; only our side counts.
		writeFile(t, filepath.Join(hooks, h), "#!/bin/sh\ncase \"$PWD\" in *.git) exit 0 ;; esac\nenv >>"+marker+"\n")
		if err := os.Chmod(filepath.Join(hooks, h), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	failGPG := filepath.Join(home, "fail-gpg")
	writeFile(t, failGPG, "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(failGPG, 0o755); err != nil {
		t.Fatal(err)
	}
	r := newRemote(t)
	r.seed(t, map[string]string{"repos/a.tfstate": "a1", "repos/b.tfstate": "b1"})
	global := filepath.Join(home, "gitconfig")
	writeFile(t, global, "[core]\n\thooksPath = "+hooks+"\n[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = "+failGPG+"\n")
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", global)

	ours, _ := open(t, r, nil)
	theirs, _ := open(t, r, nil)
	writeFile(t, theirs.File("repos/b.tfstate"), "b2")
	if err := theirs.CommitAndPush(context.Background(), "state: repos/b", []string{"repos/b.tfstate"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, ours.File("repos/a.tfstate"), "a2") // rebased onto theirs
	if err := ours.CommitAndPush(context.Background(), "state: repos/a", []string{"repos/a.tfstate"}); err != nil {
		t.Fatal(err)
	}
	if r.show(t, "repos/a.tfstate") != "a2" || r.show(t, "repos/b.tfstate") != "b2" {
		t.Fatal("remote lacks a commit")
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Errorf("a global hook ran in a state git call; its env:\n%s", b)
	}
	// A bootstrapped clone (git init, no branch on the remote yet) too.
	r2 := newRemote(t)
	s, _ := open(t, r2, nil)
	writeFile(t, s.File("org.tfstate"), "o1")
	if err := s.CommitAndPush(context.Background(), "state: org", []string{"org.tfstate"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a global hook ran in a bootstrapped clone")
	}
}

func TestLocationFromEnv_PublicScopeRequiresStateRepo(t *testing.T) {
	public := config.Config{Repos: config.Repos{Visibility: config.ScopePublic}}
	private := config.Config{Repos: config.Repos{Visibility: config.ScopePrivate}}

	_, err := LocationFromEnv(public, "acme-org/cfg")
	if err == nil || !strings.Contains(err.Error(), "GITHUB_YAML_STATE_REPO is required for a public config repo") {
		t.Fatalf("public, unset: err = %v", err)
	}

	loc, err := LocationFromEnv(private, "acme-org/cfg")
	if err != nil || loc != (Location{Repo: "acme-org/cfg", Branch: "tfstate", Path: "."}) {
		t.Fatalf("private, unset: %+v, %v", loc, err)
	}

	t.Setenv(EnvStateRepo, "acme-org/cfg-state")
	t.Setenv(EnvStateBranch, "state/main")
	t.Setenv(EnvStatePath, "github/./acme")
	loc, err = LocationFromEnv(public, "acme-org/cfg")
	if err != nil || loc != (Location{Repo: "acme-org/cfg-state", Branch: "state/main", Path: "github/acme"}) {
		t.Fatalf("public, set: %+v, %v", loc, err)
	}

	for k, bad := range map[string]string{EnvStateRepo: "secret-name-no-slash", EnvStateBranch: "-x", EnvStatePath: "../up"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, bad)
			_, err := LocationFromEnv(public, "acme-org/cfg")
			if err == nil || strings.Contains(err.Error(), bad) {
				t.Fatalf("err = %v, want an error that does not echo %q", err, bad)
			}
		})
	}
}

func TestParseRemote(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/acme-org/cfg.git":     "acme-org/cfg",
		"https://github.com/acme-org/cfg":         "acme-org/cfg",
		"git@github.com:acme-org/cfg.git":         "acme-org/cfg",
		"ssh://git@github.com/example-user/c.git": "example-user/c",
		"/local/path": "local/path",
		"nothing":     "",
	} {
		if got := parseRemote(in); got != want {
			t.Errorf("parseRemote(%q) = %q, want %q", in, got, want)
		}
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
