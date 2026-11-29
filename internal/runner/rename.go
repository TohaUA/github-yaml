package runner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
)

// tempDirHook, when set (tests), sees every dir tempDir0700 creates.
var tempDirHook func(dir string)

// tempDir0700 creates a temp dir with mode 0700 (set explicitly, whatever
// the umask) and returns it with the func that removes it. Every temp root
// of a state move is one: it holds plaintext state on its way to
// `tofu state push`.
func tempDir0700(prefix string) (string, func(), error) {
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", nil, fmt.Errorf("runner: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	if err := os.Chmod(dir, 0o700); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("runner: %w", err)
	}
	if tempDirHook != nil {
		tempDirHook(dir)
	}
	return dir, cleanup, nil
}

// stateRoot writes a throwaway root, a tempDir0700, holding only the
// backend block of state mode mode (`backend "s3" {}` or `backend "local"
// {}`). Callers remove it in a defer. State moves run there rather than in
// terraform/root/repo: `init` and `state pull/push` then need no provider,
// no variables and no repo file.
func stateRoot(mode string) (string, error) {
	typ, ok := backendTypes[mode]
	if !ok {
		return "", fmt.Errorf("runner: unknown state mode %q", mode)
	}
	dir, cleanup, err := tempDir0700("github-yaml-state-")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "backend.tf"), backendTF(typ), 0o600); err != nil {
		cleanup()
		return "", fmt.Errorf("runner: %w", err)
	}
	return dir, nil
}

// readState inits root on key in its own data dir and pulls the state. It
// returns the state (nil when key holds none) and that data dir, which
// stays initialised on key for emptyState.
func (e *engine) readState(root, key, name string) (*tfState, string, error) {
	dd := filepath.Join(root, "data-"+name)
	if err := e.tf(root, dd, Stdout, Stderr, e.initArgs(key)...); err != nil {
		return nil, dd, err
	}
	st, err := e.pullState(root, dd, Stderr)
	return st, dd, err
}

// copyTo pushes src (the state at from) to the key to, which must hold no
// managed resources, and checks the copy by pulling it back.
func (e *engine) copyTo(root string, src *tfState, from, to string) error {
	dst, dd, err := e.readState(root, to, "dst")
	if err != nil {
		return err
	}
	if dst != nil {
		for _, r := range dst.Resources {
			if r.Mode == "managed" {
				return fmt.Errorf("runner: %s already holds state; refusing to overwrite it", to)
			}
		}
	}
	if err := e.pushState(root, dd, "copy.tfstate", src.raw); err != nil {
		return err
	}
	back, err := e.pullState(root, dd, Stderr)
	if err != nil {
		return err
	}
	if back == nil || back.Lineage != src.Lineage || back.Serial < src.Serial || len(back.Resources) != len(src.Resources) {
		return fmt.Errorf("runner: copy at %s does not match %s (lineage/serial/resources); the source is untouched", to, from)
	}
	return nil
}

// pushState writes state (plaintext) to a 0600 file in root, a
// tempDir0700, and runs `tofu state push` with the default -lock-timeout, so
// with locking on it waits for a held lock. OpenTofu stores it encrypted
// under TF_ENCRYPTION (spike S4: plaintext input is accepted and the stored
// file stays encrypted).
func (e *engine) pushState(root, dataDir, name string, state []byte) error {
	file := filepath.Join(root, name)
	if err := os.WriteFile(file, state, 0o600); err != nil {
		return fmt.Errorf("runner: %w", err)
	}
	return e.tf(root, dataDir, Stdout, Stderr, "state", "push", "-lock-timeout="+DefaultOptions().LockTimeout.String(), file)
}

// Rename moves a repository's stack from name from to name to: it copies
// the state object to the new key, empties the old object (emptyState; it is
// not deleted), `git mv`s repos/<from>.yaml, and writes and stages the marker renamed/<from>.yaml ({to, renamed_on}) that
// `changed` needs to accept the move. The repo's unsupported.txt lines are
// renamed with it. The next plan of <to> renames the
// repository on GitHub in place.
//
// In state mode git both keys live in the state clone: the copy and the
// emptied old key are committed and pushed in one commit, in a defer that
// runs on success and on failure (a failed push joins `state not pushed`).
func Rename(cfg config.Config, from, to string) (err error) {
	for _, n := range []string{from, to} {
		if err := config.ValidRepoName(n); err != nil {
			return fmt.Errorf("rename: %w", err)
		}
	}
	if from == to {
		return errors.New("rename: --from and --to are the same")
	}
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(cfg.Dir, rel))
		return err == nil
	}
	if !exists("repos/" + from + ".yaml") {
		return fmt.Errorf("rename: repos/%s.yaml does not exist", from)
	}
	// Same-name-different-case targets collide on case-insensitive disks,
	// which is what a case-only rename is; only refuse a different file.
	if rel := "repos/" + to + ".yaml"; exists(rel) && !strings.EqualFold(from, to) {
		return fmt.Errorf("rename: %s already exists", rel)
	}
	e, err := prepare(cfg, DefaultOptions(), nil, nil)
	if err != nil {
		return err
	}
	oldKey, newKey := e.key(RepoStack(from)), e.key(RepoStack(to))
	// In state mode git a case-only rename on a case-insensitive disk names
	// one state file twice; the copy would find its own source as the
	// target. Moving the file with git mv is not done here.
	if e.store != nil && strings.EqualFold(oldKey, newKey) && sameStateFile(e.store.File(oldKey), e.store.File(newKey)) {
		return fmt.Errorf("rename: a case-only rename is not supported with state in git on this filesystem (%s and %s are one file on a case-insensitive disk); nothing was changed", oldKey, newKey)
	}
	defer e.commitKeys(&err, []string{oldKey, newKey})
	root, err := stateRoot(cfg.StateMode())
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	src, srcData, err := e.readState(root, oldKey, "src")
	if err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	if src != nil {
		if err := e.copyTo(root, src, oldKey, newKey); err != nil {
			return fmt.Errorf("rename: %w", err)
		}
		// Empty the old key so a revived repos/<from>.yaml cannot make two
		// stacks manage one repository.
		if err := e.emptyState(root, srcData, oldKey, src); err != nil {
			return fmt.Errorf("rename: state copied to %s but %s was not emptied: %w", newKey, oldKey, err)
		}
	}
	fromFile, toFile := "repos/"+from+".yaml", "repos/"+to+".yaml"
	mv := exec.Command("git", "mv", fromFile, toFile)
	mv.Dir = e.dir
	if out, err := mv.CombinedOutput(); err != nil {
		return fmt.Errorf("rename: state copied to %s, but git mv %s %s failed: %v\n%s", e.key(RepoStack(to)), fromFile, toFile, err, out)
	}
	// The marker lets `changed` accept the move above (changes.Affected).
	// Plain YAML without a $schema header, like forgotten/ tombstones.
	marker := filepath.Join("renamed", from+".yaml")
	body := fmt.Sprintf("to: %s\nrenamed_on: %s\n", to, strconv.Quote(now().UTC().Format("2006-01-02")))
	if err := os.MkdirAll(filepath.Join(e.dir, "renamed"), 0o755); err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, marker), []byte(body), 0o644); err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	add := exec.Command("git", "add", "--", filepath.ToSlash(marker))
	add.Dir = e.dir
	if out, err := add.CombinedOutput(); err != nil {
		return fmt.Errorf("rename: files moved, but git add %s failed: %v\n%s", marker, err, out)
	}
	// The repo's unsupported.txt lines follow it, so task verify sees no
	// stale baseline; the rewrite is staged with the moves, or, in scope
	// public, goes into the state commit (commitKeys).
	fromPrefix := StackName(RepoStack(from)) + ": "
	had, err := rewriteUnsupported(e.unsupportedPath(), func(l string) (string, bool) {
		if rest, ok := strings.CutPrefix(l, fromPrefix); ok {
			return StackName(RepoStack(to)) + ": " + rest, true
		}
		return l, true
	})
	if err != nil {
		return fmt.Errorf("rename: files moved, but %s was not rewritten: %w", UnsupportedFile, err)
	}
	if had && cfg.Scope() != config.ScopePublic {
		add := exec.Command("git", "add", "--", UnsupportedFile)
		add.Dir = e.dir
		if out, err := add.CombinedOutput(); err != nil {
			return fmt.Errorf("rename: files moved, but git add %s failed: %v\n%s", UnsupportedFile, err, out)
		}
	}
	removePlanFiles(e.dir, RepoStack(from))
	_ = os.RemoveAll(e.dataDir(RepoStack(from)))
	return nil
}

// sameStateFile reports whether paths a and b name one existing file (a
// seam: tests stand in a case-insensitive disk).
var sameStateFile = func(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}
