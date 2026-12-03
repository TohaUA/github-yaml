package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/statestore"
)

// stateStore is the git state clone as the engine uses it
// (*statestore.Store; tests stub it).
type stateStore interface {
	File(key string) string
	BlobID(key string) (string, error)
	StateKeys() ([]string, error)
	CommitAndPush(ctx context.Context, msg string, paths []string) error
	Unpushed(ctx context.Context) (bool, error)
}

// gitRunner runs every git command of the state store.
var gitRunner statestore.GitRunner = statestore.ExecGit

// gitCommand is git with args in the config repository dir, without the
// state key variables or TF_ENCRYPTION in its environment
// (statestore.Environ).
func gitCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = statestore.Environ()
	return cmd
}

// StateBlobsFile maps each planned stack (StackName) to the git blob ID of
// its state file when it was planned ("" for none), relative to the config
// dir. Apply refuses a stack whose state file has changed since.
var StateBlobsFile = filepath.Join(".plans", "state-blobs.json")

// errStateRepo is the one refusal of an unfit state repository. It never
// names the repository: in a public config repo the name is secret.
var errStateRepo = errors.New("state: the state repository is public or is this repository; a public config repo keeps its state in a separate private repository (" + statestore.EnvStateRepo + ")")

// openStore locates the state (statestore.LocationFromEnv), checks the
// state repository on GitHub (checkStateRepo) with gh, or a client from the
// environment when gh is nil, and only then opens the clone in dir/.state.
func openStore(ctx context.Context, cfg config.Config, dir string, gh *ghapi.Client) (*statestore.Store, error) {
	self := statestore.SelfRepo(ctx, dir, gitRunner)
	loc, err := statestore.LocationFromEnv(cfg, self)
	if err != nil {
		return nil, err
	}
	c := gh
	if c == nil {
		if c, err = newClient(ghapi.WithClock(clockNow, clockSleep), ghapi.WithLogger(logf)); err != nil {
			return nil, fmt.Errorf("state: a GitHub token is needed to check the state repository: %w", err)
		}
	}
	if err := checkStateRepo(c, cfg, loc, self); err != nil {
		return nil, err
	}
	return statestore.Open(ctx, loc, dir, gitRunner)
}

// errSelfUnknown refuses a public-scope run that cannot tell its own config
// repository, so it cannot tell whether the state repository is that one.
var errSelfUnknown = errors.New("state: cannot tell which repository this config repo is; set GITHUB_REPOSITORY or an origin remote")

// checkStateRepo refuses, in scope public, an unknown config repository
// (selfRepo "") and a state repository equal to the config repository
// selfRepo (case-insensitive), and in every scope one whose live visibility
// is public (GET /repos/<loc.Repo>) or that the token cannot read. No error
// names loc.Repo.
func checkStateRepo(c *ghapi.Client, cfg config.Config, loc statestore.Location, selfRepo string) error {
	if cfg.Scope() == config.ScopePublic {
		if selfRepo == "" {
			return errSelfUnknown
		}
		if strings.EqualFold(loc.Repo, selfRepo) {
			return errStateRepo
		}
	}
	var r struct {
		Visibility string `json:"visibility"`
		Private    *bool  `json:"private"`
	}
	if err := c.Get(context.Background(), "/repos/"+loc.Repo, &r); err != nil {
		var ae *ghapi.APIError
		if errors.As(err, &ae) {
			return fmt.Errorf("state: the state repository is not readable with this token (HTTP %d)", ae.Status)
		}
		return errors.New("state: the state repository could not be read from GitHub")
	}
	switch {
	case r.Visibility == "public", r.Visibility == "" && r.Private != nil && !*r.Private:
		return errStateRepo
	case r.Visibility == "" && r.Private == nil:
		return errors.New("state: GitHub did not report the state repository's visibility")
	}
	return nil
}

// stateCommitMsg is `state: <names> (<GITHUB_REPOSITORY or local>@<GITHUB_SHA
// or the config repo's short HEAD>)`.
func stateCommitMsg(dir string, names []string) string {
	src := os.Getenv("GITHUB_REPOSITORY")
	if src == "" {
		src = "local"
	}
	sha := os.Getenv("GITHUB_SHA")
	if sha == "" {
		sha = "unknown"
		cmd := gitCommand(dir, "rev-parse", "--short", "HEAD")
		if out, err := cmd.Output(); err == nil {
			sha = strings.TrimSpace(string(out))
		}
	}
	return fmt.Sprintf("state: %s (%s@%s)", strings.Join(names, ", "), src, sha)
}

// commitState commits and pushes the state files of stacks (git mode only)
// and joins any failure into *err. Callers defer it, so it runs on success
// and on failure.
func (e *engine) commitState(err *error, stacks []Stack) {
	keys := make([]string, 0, len(stacks))
	for _, s := range stacks {
		keys = append(keys, e.key(s))
	}
	e.commitKeys(err, keys)
}

// commitKeys commits and pushes the state files keys (git mode only) in one
// commit named after them (stateCommitMsg, each key without .tfstate), and
// joins any failure into *err. Callers defer it, so it runs on success and
// on failure; keys whose files were never written are skipped. In scope
// public the unsupported baseline goes in the same commit (statePaths).
func (e *engine) commitKeys(err *error, keys []string) {
	if e.store == nil {
		return
	}
	names := make([]string, 0, len(keys))
	for _, k := range keys {
		names = append(names, strings.TrimSuffix(k, ".tfstate"))
	}
	if cerr := e.store.CommitAndPush(e.opt.ctx(), stateCommitMsg(e.dir, names), statePaths(e.cfg, keys)); cerr != nil {
		*err = errors.Join(*err, cerr)
	}
}

// readStateBlobs reads StateBlobsFile; a missing file is an empty map.
func readStateBlobs(dir string) (map[string]string, error) {
	b, err := os.ReadFile(filepath.Join(dir, StateBlobsFile))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", StateBlobsFile, err)
	}
	return m, nil
}

// writeStateBlobs merges blobs into StateBlobsFile.
func writeStateBlobs(dir string, blobs map[string]string) error {
	m, err := readStateBlobs(dir)
	if err != nil {
		return err
	}
	for k, v := range blobs {
		m[k] = v
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(dir, StateBlobsFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, append(b, '\n'), 0o644)
}

// checkStateBlob refuses s when its state file is not the one its plan read.
func (e *engine) checkStateBlob(s Stack, blobs map[string]string) error {
	name := StackName(s)
	want, ok := blobs[name]
	if !ok {
		return fmt.Errorf("%s: no state blob recorded at plan time in %s; run plan again", name, StateBlobsFile)
	}
	have, err := e.store.BlobID(e.key(s))
	if err != nil {
		return stackErr(s, err)
	}
	if have != want {
		return fmt.Errorf("%w since plan: %s; run plan again", statestore.ErrStateMoved, name)
	}
	return nil
}

// StatePush commits and pushes every *.tfstate file (and, in scope public,
// the unsupported baseline) in the existing state clone (.state/) as it is,
// without fetching first: the recovery after a run whose state push failed.
// The state repository is checked first, as before every push
// (checkStateRepo). Nothing is planned or applied.
func StatePush(cfg config.Config) error {
	if cfg.StateMode() != config.StateGit {
		return errors.New("state push: only for state.mode git")
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return fmt.Errorf("state push: %w", err)
	}
	ctx := context.Background()
	self := statestore.SelfRepo(ctx, dir, gitRunner)
	loc, err := statestore.LocationFromEnv(cfg, self)
	if err != nil {
		return err
	}
	c, err := newClient(ghapi.WithClock(clockNow, clockSleep), ghapi.WithLogger(logf))
	if err != nil {
		return fmt.Errorf("state: a GitHub token is needed to check the state repository: %w", err)
	}
	if err := checkStateRepo(c, cfg, loc, self); err != nil {
		return err
	}
	st, err := statestore.Attach(ctx, loc, dir, gitRunner)
	if err != nil {
		return err
	}
	keys, err := st.StateKeys()
	if err != nil {
		return err
	}
	return st.CommitAndPush(ctx, stateCommitMsg(dir, []string{"push"}), statePaths(cfg, keys))
}

// unsupportedPath is where this run keeps the unsupported baseline
// (UnsupportedPath).
func (e *engine) unsupportedPath() string {
	return unsupportedPath(e.cfg.Scope(), e.dir, e.store)
}

// OpenStore opens the state clone of cfg (state mode git), after the same
// checks as an OpenTofu run (openStore), with gh, or a client from the
// environment when gh is nil. Export uses it in scope public, where the
// unsupported baseline lives in the state repository.
func OpenStore(cfg config.Config, gh *ghapi.Client) (*statestore.Store, error) {
	if cfg.StateMode() != config.StateGit {
		return nil, errNoBaseline
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	return openStore(context.Background(), cfg, dir, gh)
}

// PushBaseline commits and pushes the unsupported baseline in st (scope
// public, where it lives in the state repository; UnsupportedPath) in one
// commit `state: unsupported (...)` (stateCommitMsg). An unchanged baseline
// is no commit. Export calls it after writing the baseline, so the clone is
// left clean for the next run.
func PushBaseline(cfg config.Config, st *statestore.Store) error {
	if st == nil || cfg.Scope() != config.ScopePublic {
		return nil
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	return st.CommitAndPush(context.Background(), stateCommitMsg(dir, []string{"unsupported"}), statePaths(cfg, nil))
}

// CommitBaseline commits the unsupported baseline in st (scope public;
// UnsupportedPath) in one commit `state: unsupported (...)`
// (stateCommitMsg), like PushBaseline, but does not push it: a run that may
// not push the state branch yet leaves the commit for
// `state push --baseline-only` (StatePushBaseline). An unchanged baseline is
// no commit. Outside scope public, or with no store, it does nothing.
func CommitBaseline(cfg config.Config, st *statestore.Store) error {
	if st == nil || cfg.Scope() != config.ScopePublic {
		return nil
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	return st.Commit(context.Background(), stateCommitMsg(dir, []string{"unsupported"}), statePaths(cfg, nil))
}

// StatePushBaseline is `state push --baseline-only`: it pushes the
// unsupported baseline commits CommitBaseline left in the existing state
// clone (.state/), and nothing else. Only in scope public, where the
// baseline lives in the state repository. The state repository is checked
// first (checkStateRepo). It refuses, pushing nothing, when the clone holds
// any change (UnpushedPaths) other than the baseline or the bootstrap's
// README.md and .gitignore; the error names no path, since a state file's
// name is a stack's name.
func StatePushBaseline(cfg config.Config) error {
	if cfg.Scope() != config.ScopePublic {
		return errors.New("state push --baseline-only: only for repos.visibility public")
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return fmt.Errorf("state push --baseline-only: %w", err)
	}
	ctx := context.Background()
	self := statestore.SelfRepo(ctx, dir, gitRunner)
	loc, err := statestore.LocationFromEnv(cfg, self)
	if err != nil {
		return err
	}
	c, err := newClient(ghapi.WithClock(clockNow, clockSleep), ghapi.WithLogger(logf))
	if err != nil {
		return fmt.Errorf("state: a GitHub token is needed to check the state repository: %w", err)
	}
	if err := checkStateRepo(c, cfg, loc, self); err != nil {
		return err
	}
	st, err := statestore.Attach(ctx, loc, dir, gitRunner)
	if err != nil {
		return err
	}
	changed, err := st.UnpushedPaths(ctx)
	if err != nil {
		return err
	}
	allowed := []string{path.Join(loc.Path, UnsupportedFile), "README.md", ".gitignore"}
	for _, p := range changed {
		if !slices.Contains(allowed, p) {
			return errors.New("state push --baseline-only: the state clone holds changes other than the unsupported baseline; nothing pushed")
		}
	}
	return st.CommitAndPush(ctx, stateCommitMsg(dir, []string{"unsupported"}), statePaths(cfg, nil))
}
