package runner

import (
	"bytes"
	"encoding/json"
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

type stateMeta struct {
	Lineage string `json:"lineage"`
	Serial  int    `json:"serial"`
}

// copyState copies the state object at from to the empty key to, using
// `terraform state pull` and `state push`, and checks the copy by pulling it
// back. copied is false when from holds no state (nothing to copy).
func (e *engine) copyState(from, to string) (copied bool, err error) {
	root, err := stateRoot()
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(root)
	srcData, dstData := filepath.Join(root, "data-src"), filepath.Join(root, "data-dst")

	if err := e.tf(root, srcData, Stdout, Stderr, e.initArgs(from)...); err != nil {
		return false, err
	}
	src, err := e.tfOut(root, srcData, Stderr, "state", "pull")
	if err != nil {
		return false, err
	}
	if len(bytes.TrimSpace(src)) == 0 {
		return false, nil
	}
	var sm stateMeta
	if err := json.Unmarshal(src, &sm); err != nil || sm.Lineage == "" {
		return false, fmt.Errorf("runner: state at %s is not a Terraform state", from)
	}

	if err := e.tf(root, dstData, Stdout, Stderr, e.initArgs(to)...); err != nil {
		return false, err
	}
	if has, err := e.stateNonEmpty(root, dstData, Stderr); err != nil {
		return false, err
	} else if has {
		return false, fmt.Errorf("runner: %s already holds state; refusing to overwrite it", to)
	}
	file := filepath.Join(root, "pulled.tfstate")
	if err := os.WriteFile(file, src, 0o600); err != nil {
		return false, fmt.Errorf("runner: %w", err)
	}
	if err := e.tf(root, dstData, Stdout, Stderr, "state", "push", file); err != nil {
		return false, err
	}
	back, err := e.tfOut(root, dstData, Stderr, "state", "pull")
	if err != nil {
		return false, err
	}
	var bm stateMeta
	if err := json.Unmarshal(back, &bm); err != nil || bm.Lineage != sm.Lineage || bm.Serial < sm.Serial {
		return false, fmt.Errorf("runner: copy at %s does not match %s (lineage/serial); the source is untouched", to, from)
	}
	return true, nil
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
	if _, err := e.copyState(e.key(RepoStack(from)), e.key(RepoStack(to))); err != nil {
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
