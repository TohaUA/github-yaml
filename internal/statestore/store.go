// Package statestore keeps OpenTofu state files on a branch of a git
// repository (state.mode git). Open clones the branch into <config dir>/.state
// (or bootstraps an orphan branch there); CommitAndPush commits only the paths
// it is given and pushes, rebasing on a non-fast-forward, never forcing.
//
// Git always runs with `-c credential.helper=`, no hooks
// (`core.hooksPath=/dev/null`), no commit signing, and quiet, and never
// inherits the state key variables or TF_ENCRYPTION (Environ). The token from
// GITHUB_TOKEN reaches git only as an http.<GitHubURL>/.extraheader set
// through the GIT_CONFIG_* environment (the header actions/checkout uses), so
// it is never in argv, a URL or a log. Git output that reaches an error has the
// state repository's name and URL replaced, because a public config repo must
// not print it.
package statestore

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
)

// The environment variables that locate the state.
const (
	EnvStateRepo   = "GITHUB_YAML_STATE_REPO"   // secret-scan: allow
	EnvStateBranch = "GITHUB_YAML_STATE_BRANCH" // secret-scan: allow
	EnvStatePath   = "GITHUB_YAML_STATE_PATH"   // secret-scan: allow
)

// DefaultBranch is the state branch when EnvStateBranch is unset.
const DefaultBranch = "tfstate"

// Dir is the state clone, relative to the config repository root.
const Dir = ".state"

// GitHubURL is the server state repositories are cloned from
// (<GitHubURL>/<owner>/<name>.git). Tests point it at a file:// directory.
var GitHubURL = "https://github.com"

var (
	// ErrStateMoved: the state changed under us (a rebase conflict on the
	// same file, or a blob that differs from the one a plan read).
	ErrStateMoved = errors.New("state moved")
	// ErrNotPushed: the state commit exists in .state/ but is not on the
	// remote; `github-yaml state push` retries the push.
	ErrNotPushed = errors.New("state not pushed")
)

// Location is where the state lives: Path on Branch of the GitHub repository
// Repo (owner/name).
type Location struct{ Repo, Branch, Path string }

func (l Location) url() string { return strings.TrimRight(GitHubURL, "/") + "/" + l.Repo + ".git" }

var (
	repoRe   = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[-A-Za-z0-9_.]{1,100}$`)
	branchRe = regexp.MustCompile(`^[A-Za-z0-9][-A-Za-z0-9_./]{0,99}$`)
)

func validRepo(r string) bool {
	_, name, _ := strings.Cut(r, "/")
	return repoRe.MatchString(r) && name != "." && name != ".."
}

func validBranch(b string) bool {
	return branchRe.MatchString(b) && !strings.Contains(b, "..") && !strings.Contains(b, "//") &&
		!strings.HasSuffix(b, "/") && !strings.HasSuffix(b, ".lock") && !strings.HasSuffix(b, ".")
}

// LocationFromEnv reads EnvStateRepo, EnvStateBranch (default tfstate) and
// EnvStatePath (default .). selfRepo is the config repository's owner/name
// (SelfRepo); an unset EnvStateRepo means selfRepo, except in scope public,
// where it is required. Errors never print the variables' values.
func LocationFromEnv(cfg config.Config, selfRepo string) (Location, error) {
	loc := Location{Repo: os.Getenv(EnvStateRepo), Branch: os.Getenv(EnvStateBranch), Path: os.Getenv(EnvStatePath)}
	if loc.Repo == "" {
		if cfg.Scope() == config.ScopePublic {
			return Location{}, errors.New("state: " + EnvStateRepo + " is required for a public config repo")
		}
		if selfRepo == "" {
			return Location{}, errors.New("state: " + EnvStateRepo + " is unset and this config repository's owner/name is unknown (set GITHUB_REPOSITORY or an origin remote)")
		}
		loc.Repo = selfRepo
	}
	if !validRepo(loc.Repo) {
		return Location{}, errors.New("state: the state repository is not owner/name (" + EnvStateRepo + ", or this config repository)")
	}
	if loc.Branch == "" {
		loc.Branch = DefaultBranch
	}
	if !validBranch(loc.Branch) {
		return Location{}, errors.New("state: " + EnvStateBranch + " is not a valid branch name")
	}
	if loc.Path == "" {
		loc.Path = "."
	}
	p := path.Clean(filepath.ToSlash(loc.Path))
	if path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") || slices.Contains(strings.Split(p, "/"), ".git") {
		return Location{}, errors.New("state: " + EnvStatePath + " must be a relative path inside the state repository")
	}
	loc.Path = p
	return loc, nil
}

// SelfRepo is the config repository's owner/name: GITHUB_REPOSITORY, or else
// parsed from `git remote get-url origin` in configDir; "" when neither
// tells.
func SelfRepo(ctx context.Context, configDir string, git GitRunner) string {
	if r := os.Getenv("GITHUB_REPOSITORY"); r != "" {
		return r
	}
	if git == nil {
		git = ExecGit
	}
	out, err := git(ctx, configDir, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	return parseRemote(strings.TrimSpace(string(out)))
}

// parseRemote reads owner/name from an https, ssh or scp-style remote URL.
func parseRemote(u string) string {
	u = strings.TrimSuffix(strings.TrimRight(u, "/"), ".git")
	parts := strings.FieldsFunc(u, func(r rune) bool { return r == '/' || r == ':' })
	if len(parts) < 2 {
		return ""
	}
	r := parts[len(parts)-2] + "/" + parts[len(parts)-1]
	if !validRepo(r) {
		return ""
	}
	return r
}

// GitRunner runs git with args in dir and returns its combined output.
type GitRunner func(ctx context.Context, dir string, args ...string) ([]byte, error)

// ExecGit is the GitRunner of real runs: the git on PATH, with LC_ALL=C (so
// output can be matched), no terminal prompt, no inherited GIT_DIR-style
// overrides, and the GITHUB_TOKEN extraheader in the environment.
func ExecGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("git %s: %w", subcommand(args), err)
	}
	return out, nil
}

// The state key variables (runner.EnvStateKey, runner.EnvStateKeyNext) and
// OpenTofu's encryption settings: secret, so no git child inherits them.
const (
	EnvStateKey     = "GITHUB_YAML_STATE_KEY"      // secret-scan: allow
	EnvStateKeyNext = "GITHUB_YAML_STATE_KEY_NEXT" // secret-scan: allow
	envEncryption   = "TF_ENCRYPTION"
)

// Environ is os.Environ without the state key variables and TF_ENCRYPTION:
// the base environment of every git child, here and in the runner, so no
// hook, credential helper or signing program sees the key.
func Environ() []string {
	var out []string
	for _, kv := range os.Environ() {
		switch k, _, _ := strings.Cut(kv, "="); k {
		case EnvStateKey, EnvStateKeyNext, envEncryption:
			continue
		}
		out = append(out, kv)
	}
	return out
}

// gitEnv is the environment of every git child.
func gitEnv() []string {
	drop := map[string]bool{"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true,
		"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_CEILING_DIRECTORIES": true,
		"LC_ALL": true, "GIT_TERMINAL_PROMPT": true}
	var out []string
	n := 0
	for _, kv := range Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if drop[k] {
			continue
		}
		if k == "GIT_CONFIG_COUNT" {
			n, _ = strconv.Atoi(v)
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" {
		cred := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok))
		out = append(out,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=http.%s/.extraheader", n, strings.TrimRight(GitHubURL, "/")),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=AUTHORIZATION: basic %s", n, cred))
		n++
	}
	if n > 0 {
		out = append(out, "GIT_CONFIG_COUNT="+strconv.Itoa(n))
	}
	return out
}

// subcommand is the first argument that is not a `-c <k=v>` pair.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

// Store is the state clone at <config dir>/.state.
type Store struct {
	loc   Location
	dir   string // absolute
	git   GitRunner
	ident []string // -c user.name/user.email when git has none configured
}

// Open makes <configDir>/.state (mode 0700) a clone of loc and returns it.
//
//   - No clone yet, and the branch exists: a shallow clone of it.
//   - No clone yet, no such branch: a new repository on an orphan branch with
//     README.md and .gitignore, committed but not pushed (the first
//     CommitAndPush pushes it).
//   - A clone of loc already there (an earlier local run): fetched and
//     rebased onto the remote branch, keeping any commit a failed push left.
//     It is refused while it holds uncommitted state (run `state push`).
func Open(ctx context.Context, loc Location, configDir string, git GitRunner) (*Store, error) {
	s, err := newStore(loc, configDir, git)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(s.dir, ".git")); err == nil {
		if err := s.checkClone(ctx); err != nil {
			return nil, err
		}
		if err := s.checkClean(ctx); err != nil {
			return nil, err
		}
		if err := s.setIdent(ctx); err != nil {
			return nil, err
		}
		has, err := s.remoteHasBranch(ctx)
		if err != nil {
			return nil, err
		}
		if has {
			if err := s.fetchRebase(ctx); err != nil {
				return nil, err
			}
		}
		return s, nil
	}
	if entries, err := os.ReadDir(s.dir); err == nil && len(entries) > 0 {
		return nil, errors.New("state: " + Dir + "/ exists and is not a git clone; remove it")
	}
	has, err := s.remoteHasBranch(ctx)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	if err := os.Chmod(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	if has {
		if out, err := s.git(ctx, filepath.Dir(s.dir), machine("clone", "--quiet", "--depth", "1",
			"--branch", loc.Branch, loc.url(), s.dir)...); err != nil {
			return nil, s.fail("clone", err, out)
		}
		if err := s.setIdent(ctx); err != nil {
			return nil, err
		}
		return s, nil
	}
	return s, s.bootstrap(ctx)
}

// Attach returns the existing clone of loc at <configDir>/.state as it is,
// without fetching: `state push` uses it to push what a failed run left.
func Attach(ctx context.Context, loc Location, configDir string, git GitRunner) (*Store, error) {
	s, err := newStore(loc, configDir, git)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(s.dir, ".git")); err != nil {
		return nil, errors.New("state: no " + Dir + "/ clone here; nothing to push")
	}
	if err := s.checkClone(ctx); err != nil {
		return nil, err
	}
	return s, s.setIdent(ctx)
}

func newStore(loc Location, configDir string, git GitRunner) (*Store, error) {
	if git == nil {
		git = ExecGit
	}
	abs, err := filepath.Abs(configDir)
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	return &Store{loc: loc, dir: filepath.Join(abs, Dir), git: git}, nil
}

// machineGit is the -c prefix of every state git call: no credential helper
// and, since state commits are machine commits, none of the user's hooks
// (core.hooksPath, or hooks init.templateDir copied in) and no commit
// signing.
var machineGit = []string{"-c", "credential.helper=", "-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}

// machine is machineGit followed by args.
func machine(args ...string) []string { return append(slices.Clone(machineGit), args...) }

// run runs git in the clone with machineGit and the identity fallback.
func (s *Store) run(ctx context.Context, args ...string) ([]byte, error) {
	full := machine(s.ident...)
	return s.git(ctx, s.dir, append(full, args...)...)
}

// redact replaces the state repository's URL and name in git output.
func (s *Store) redact(out []byte) string {
	t := strings.TrimSpace(string(out))
	for _, v := range []string{s.loc.url(), s.loc.Repo} {
		if v != "" {
			t = regexp.MustCompile(`(?i)`+regexp.QuoteMeta(v)).ReplaceAllString(t, "<state repository>")
		}
	}
	return t
}

// fail is the error of a failed git step: the step, the exit status and the
// redacted output, never err's own text when it could name the repository.
func (s *Store) fail(step string, err error, out []byte) error {
	status := "failed"
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		status = "exit " + strconv.Itoa(ee.ExitCode())
	}
	msg := fmt.Sprintf("state: git %s %s", step, status)
	if t := s.redact(out); t != "" {
		msg += ": " + t
	}
	return errors.New(msg)
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// remoteHasBranch asks the remote whether loc.Branch exists.
func (s *Store) remoteHasBranch(ctx context.Context) (bool, error) {
	out, err := s.git(ctx, filepath.Dir(s.dir), machine("ls-remote", "--quiet", "--exit-code", "--heads",
		s.loc.url(), "refs/heads/"+s.loc.Branch)...)
	if err == nil {
		return true, nil
	}
	if exitCode(err) == 2 {
		return false, nil
	}
	return false, s.fail("ls-remote", err, out)
}

// checkClone refuses a clone of another repository or branch. It compares the
// configured origin URL: `git remote get-url` applies url.*.insteadOf
// rewrites, so a user's global rewrite would refuse every reuse.
func (s *Store) checkClone(ctx context.Context) error {
	out, err := s.run(ctx, "config", "--get", "remote.origin.url")
	if err != nil || strings.TrimSpace(string(out)) != s.loc.url() {
		return errors.New("state: " + Dir + "/ is a clone of another state location; push or remove it")
	}
	out, err = s.run(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || strings.TrimSpace(string(out)) != s.loc.Branch {
		return errors.New("state: " + Dir + "/ is not on the state branch; push or remove it")
	}
	return nil
}

// checkClean refuses tracked changes and untracked *.tfstate files.
func (s *Store) checkClean(ctx context.Context) error {
	out, err := s.run(ctx, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return s.fail("status", err, out)
	}
	others, err := s.run(ctx, "ls-files", "--others", "--exclude-standard", "--", "*.tfstate")
	if err != nil {
		return s.fail("ls-files", err, others)
	}
	if len(strings.TrimSpace(string(out))+strings.TrimSpace(string(others))) > 0 {
		return errors.New("state: " + Dir + "/ has uncommitted state changes; run github-yaml state push first")
	}
	return nil
}

// setIdent sets the commit identity fallback when git has none configured
// (a CI runner): commits and rebases need one.
func (s *Store) setIdent(ctx context.Context) error {
	s.ident = nil
	name, nerr := s.run(ctx, "config", "--get", "user.name")
	email, eerr := s.run(ctx, "config", "--get", "user.email")
	if nerr != nil || eerr != nil || strings.TrimSpace(string(name)) == "" || strings.TrimSpace(string(email)) == "" {
		s.ident = []string{"-c", "user.name=github-yaml", "-c", "user.email=github-yaml@localhost"}
	}
	return nil
}

// bootstrapIgnore is the state branch's .gitignore.
const bootstrapIgnore = "*.lock.info\n*.backup\n*.tfstate.backup\n"

// bootstrapReadme is the state branch's README.md.
const bootstrapReadme = "# State\n\nencrypted OpenTofu state; do not edit\n\nWritten by github-yaml (state.mode git).\n"

// bootstrap creates the repository with an orphan branch and its first commit.
func (s *Store) bootstrap(ctx context.Context) error {
	if out, err := s.git(ctx, s.dir, machine("init", "--quiet", "--initial-branch="+s.loc.Branch)...); err != nil {
		return s.fail("init", err, out)
	}
	if out, err := s.run(ctx, "remote", "add", "origin", s.loc.url()); err != nil {
		return s.fail("remote add", err, out)
	}
	if err := s.setIdent(ctx); err != nil {
		return err
	}
	for name, body := range map[string]string{"README.md": bootstrapReadme, ".gitignore": bootstrapIgnore} {
		if err := os.WriteFile(filepath.Join(s.dir, name), []byte(body), 0o644); err != nil {
			return fmt.Errorf("state: %w", err)
		}
	}
	if out, err := s.run(ctx, "add", "--", "README.md", ".gitignore"); err != nil {
		return s.fail("add", err, out)
	}
	if out, err := s.run(ctx, "commit", "--quiet", "-m", "state: bootstrap", "--", "README.md", ".gitignore"); err != nil {
		return s.fail("commit", err, out)
	}
	return nil
}

// File is the absolute path of the state file key (relative to loc.Path).
func (s *Store) File(key string) string {
	return filepath.Join(s.dir, filepath.FromSlash(s.loc.Path), filepath.FromSlash(key))
}

// rel is key relative to the clone root, slash-separated.
func (s *Store) rel(key string) string { return path.Join(s.loc.Path, filepath.ToSlash(key)) }

// BlobID is the git blob ID of key's file (`git hash-object`), "" when the
// file does not exist.
func (s *Store) BlobID(key string) (string, error) {
	f := s.File(key)
	if _, err := os.Stat(f); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("state: %w", err)
	}
	out, err := s.run(context.Background(), "hash-object", "--", f)
	if err != nil {
		return "", s.fail("hash-object", err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// StateKeys lists every *.tfstate file under loc.Path, relative to it,
// sorted.
func (s *Store) StateKeys() ([]string, error) {
	base := filepath.Join(s.dir, filepath.FromSlash(s.loc.Path))
	var keys []string
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".tfstate") {
			r, err := filepath.Rel(base, p)
			if err != nil {
				return err
			}
			keys = append(keys, filepath.ToSlash(r))
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	slices.Sort(keys)
	return keys, nil
}

// maxRebases is how many times CommitAndPush fetches and rebases after a
// rejected push.
const maxRebases = 3

// CommitAndPush commits the given keys (Commit), then pushes the branch. A
// commit an earlier push left unpushed is still pushed.
//
// A rejected push is followed by fetch and rebase, then a new push, at most
// maxRebases times. A rebase conflict aborts the rebase and returns
// ErrStateMoved with the conflicting keys. Any other push failure returns
// ErrNotPushed, and the commit stays in .state/. It never force-pushes.
func (s *Store) CommitAndPush(ctx context.Context, msg string, paths []string) error {
	if err := s.Commit(ctx, msg, paths); err != nil {
		return err
	}
	ahead, err := s.ahead(ctx)
	if err != nil || !ahead {
		return err
	}
	for n := 0; ; n++ {
		out, err := s.run(ctx, "push", "--quiet", "origin", "HEAD:refs/heads/"+s.loc.Branch)
		if err == nil {
			return nil
		}
		if !rejected(out) || n == maxRebases {
			return s.notPushed(err, out)
		}
		if err := s.fetchRebase(ctx); err != nil {
			if errors.Is(err, ErrStateMoved) {
				return err
			}
			return fmt.Errorf("%w: %w", ErrNotPushed, err)
		}
	}
}

// Commit commits the given keys (relative to loc.Path; files that do not
// exist are skipped) in one commit with msg, through an explicit pathspec
// (never `add -A`). Nothing staged is no commit. It never pushes: a run
// that must not push yet (a public config repo's baseline, pushed later by
// `state push --baseline-only`) commits with it, and CommitAndPush pushes.
func (s *Store) Commit(ctx context.Context, msg string, paths []string) error {
	var add []string
	for _, k := range paths {
		r := s.rel(k)
		if _, err := os.Lstat(filepath.Join(s.dir, filepath.FromSlash(r))); err == nil {
			add = append(add, r)
		}
	}
	if len(add) == 0 {
		return nil
	}
	if out, err := s.run(ctx, append([]string{"add", "--"}, add...)...); err != nil {
		return s.fail("add", err, out)
	}
	out, err := s.run(ctx, append([]string{"diff", "--cached", "--quiet", "--"}, add...)...)
	switch {
	case err == nil: // nothing staged
	case exitCode(err) == 1:
		if out, err := s.run(ctx, append([]string{"commit", "--quiet", "-m", msg, "--"}, add...)...); err != nil {
			return s.fail("commit", err, out)
		}
	default:
		return s.fail("diff", err, out)
	}
	return nil
}

func (s *Store) notPushed(err error, out []byte) error {
	return fmt.Errorf("%w (the commit stays in %s/; run github-yaml state push): %w", ErrNotPushed, Dir, s.fail("push", err, out))
}

// rejected reports a push refused because the remote moved on.
func rejected(out []byte) bool {
	t := string(out)
	return strings.Contains(t, "[rejected]") || strings.Contains(t, "non-fast-forward") || strings.Contains(t, "fetch first")
}

// Unpushed reports commits in the clone that the remote branch does not
// have (a commit an earlier failed push left, or a bootstrap never pushed),
// judged from the remote-tracking ref without network access.
func (s *Store) Unpushed(ctx context.Context) (bool, error) { return s.ahead(ctx) }

// UnpushedPaths lists, repository-relative, sorted and unique, what the
// clone holds beyond the remote branch: the paths changed by commits ahead
// of the remote-tracking ref (every file of HEAD when that ref does not
// exist: never pushed), tracked files changed in the working tree or the
// index, and untracked *.tfstate files. Other untracked files are not
// listed: no state commit takes them. Judged without network access.
func (s *Store) UnpushedPaths(ctx context.Context) ([]string, error) {
	ref := "refs/remotes/origin/" + s.loc.Branch
	ahead := []string{"log", "-z", "--no-renames", "--format=", "--name-only", ref + "..HEAD"}
	if _, err := s.run(ctx, "rev-parse", "--verify", "--quiet", ref); err != nil {
		ahead = []string{"ls-tree", "-r", "-z", "--name-only", "HEAD"}
	}
	var paths []string
	for _, args := range [][]string{
		ahead,
		{"diff", "-z", "--no-renames", "--name-only", "HEAD"},
		{"ls-files", "-z", "--others", "--exclude-standard", "--", "*.tfstate"},
	} {
		out, err := s.run(ctx, args...)
		if err != nil {
			return nil, s.fail(args[0], err, out)
		}
		for _, p := range strings.Split(string(out), "\x00") {
			if p = strings.Trim(p, "\n"); p != "" {
				paths = append(paths, p)
			}
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

// ahead reports local commits the remote branch does not have, judged from
// the remote-tracking ref (no network): none means never pushed.
func (s *Store) ahead(ctx context.Context) (bool, error) {
	ref := "refs/remotes/origin/" + s.loc.Branch
	if _, err := s.run(ctx, "rev-parse", "--verify", "--quiet", ref); err != nil {
		return true, nil
	}
	out, err := s.run(ctx, "rev-list", "--count", ref+"..HEAD")
	if err != nil {
		return false, s.fail("rev-list", err, out)
	}
	return strings.TrimSpace(string(out)) != "0", nil
}

// fetchRebase fetches the branch and rebases onto it. A conflict aborts the
// rebase and returns ErrStateMoved naming the conflicting keys.
func (s *Store) fetchRebase(ctx context.Context) error {
	b := s.loc.Branch
	if out, err := s.run(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+b+":refs/remotes/origin/"+b); err != nil {
		return s.fail("fetch", err, out)
	}
	out, err := s.run(ctx, "rebase", "--quiet", "refs/remotes/origin/"+b)
	if err == nil {
		return nil
	}
	files, _ := s.run(ctx, "diff", "--name-only", "--diff-filter=U")
	if aout, aerr := s.run(ctx, "rebase", "--abort"); aerr != nil {
		return s.fail("rebase --abort", aerr, aout)
	}
	var keys []string
	for _, f := range strings.Fields(string(files)) {
		if s.loc.Path != "." {
			f = strings.TrimPrefix(f, s.loc.Path+"/")
		}
		keys = append(keys, f)
	}
	if len(keys) == 0 {
		return s.fail("rebase", err, out)
	}
	return fmt.Errorf("%w: %s changed on the remote too; the local commit is kept in %s/", ErrStateMoved, strings.Join(keys, ", "), Dir)
}
