package runner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
)

// stateRoot writes a throwaway root holding only `backend "s3" {}`. State
// moves run there rather than in terraform/root/repo: `init` and
// `state pull/push` then need no provider, no variables and no repo file.
func stateRoot() (string, error) {
	dir, err := os.MkdirTemp("", "github-yaml-state-")
	if err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backend.tf"), []byte("terraform {\n  backend \"s3\" {}\n}\n"), 0o644); err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("runner: %w", err)
	}
	return dir, nil
}

// copyState copies the state object at from to the key to, which must hold
// no managed resources, using `terraform state pull` and `state push`, and
// checks the copy by pulling it back. It returns the source state, nil when
// from holds none (nothing is copied).
func (e *engine) copyState(root, from, to string) (*tfState, error) {
	srcData, dstData := filepath.Join(root, "data-src"), filepath.Join(root, "data-dst")
	if err := e.tf(root, srcData, Stdout, Stderr, e.initArgs(from)...); err != nil {
		return nil, err
	}
	src, err := e.pullState(root, srcData, Stderr)
	if err != nil || src == nil {
		return nil, err
	}
	if err := e.tf(root, dstData, Stdout, Stderr, e.initArgs(to)...); err != nil {
		return nil, err
	}
	if has, err := e.stateHasResources(root, dstData, Stderr); err != nil {
		return nil, err
	} else if has {
		return nil, fmt.Errorf("runner: %s already holds state; refusing to overwrite it", to)
	}
	if err := e.pushState(root, dstData, "copy.tfstate", src.raw); err != nil {
		return nil, err
	}
	back, err := e.pullState(root, dstData, Stderr)
	if err != nil {
		return nil, err
	}
	if back == nil || back.Lineage != src.Lineage || back.Serial < src.Serial || len(back.Resources) != len(src.Resources) {
		return nil, fmt.Errorf("runner: copy at %s does not match %s (lineage/serial/resources); the source is untouched", to, from)
	}
	return src, nil
}

// pushState writes state to a file in root and runs `terraform state push`.
func (e *engine) pushState(root, dataDir, name string, state []byte) error {
	file := filepath.Join(root, name)
	if err := os.WriteFile(file, state, 0o600); err != nil {
		return fmt.Errorf("runner: %w", err)
	}
	return e.tf(root, dataDir, Stdout, Stderr, "state", "push", file)
}

// Rename moves a repository's stack from name from to name to: it copies
// the state object to the new key (the old object is left in place; delete
// it once the renamed stack plans cleanly) and `git mv`s repos/<from>.yaml
// and imports/<from>.json. The next plan of <to> renames the repository on
// GitHub in place.
func Rename(cfg config.Config, from, to string) error {
	for _, n := range []string{from, to} {
		if !repoNameRe.MatchString(n) {
			return fmt.Errorf("rename: invalid repository name %q", n)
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
	for _, rel := range []string{"repos/" + to + ".yaml", "imports/" + to + ".json"} {
		if exists(rel) && !strings.EqualFold(from, to) {
			return fmt.Errorf("rename: %s already exists", rel)
		}
	}
	e, err := prepare(cfg)
	if err != nil {
		return err
	}
	root, err := stateRoot()
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	if _, err := e.copyState(root, e.key(RepoStack(from)), e.key(RepoStack(to))); err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	moves := [][2]string{{"repos/" + from + ".yaml", "repos/" + to + ".yaml"}}
	if exists("imports/" + from + ".json") {
		moves = append(moves, [2]string{"imports/" + from + ".json", "imports/" + to + ".json"})
	}
	for _, m := range moves {
		cmd := exec.Command("git", "mv", m[0], m[1])
		cmd.Dir = e.dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("rename: state copied to %s, but git mv %s %s failed: %v\n%s", e.key(RepoStack(to)), m[0], m[1], err, out)
		}
	}
	_ = os.Remove(e.planFile(RepoStack(from)))
	_ = os.RemoveAll(e.dataDir(RepoStack(from)))
	return nil
}
