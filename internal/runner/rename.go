package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/dependabot"
	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// tempDirHook, when set (tests), sees every dir tempDir0700 creates.
var tempDirHook func(dir string)

// tempDir0700 creates a temp dir with mode 0700 (set explicitly, whatever
// the umask) and returns it with the func that removes it. Every temp root
// of a state move is one: it holds the data dirs of the moved keys (state
// itself reaches `tofu state push` through stdin, never a file).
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
	if err := e.pushState(root, dd, src.raw); err != nil {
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

// pushState pipes state (plaintext) into `tofu state push -` with the
// default -lock-timeout, so with locking on it waits for a held lock. The
// plaintext never touches disk, so an interrupted run leaves none behind.
// OpenTofu stores it encrypted under TF_ENCRYPTION (spike S4: plaintext
// input is accepted and the stored file stays encrypted; S5: `-` reads
// stdin).
func (e *engine) pushState(root, dataDir string, state []byte) error {
	_, err := e.tfCallIn("", root, dataDir, bytes.NewReader(state), Stdout, Stderr,
		"state", "push", "-lock-timeout="+DefaultOptions().LockTimeout.String(), "-")
	return err
}

// Rename moves a repository's stack from name from to name to: it copies
// the state object to the new key, empties the old object (emptyState; it is
// not deleted), `git mv`s repos/<from>.yaml, and writes and stages the
// marker renamed/<from>.yaml ({to, renamed_on}) that `changed` needs to
// accept the move. The repo's unsupported.txt lines are renamed with it, and
// its Dependabot override dependabot/<from>.yaml is `git mv`ed to
// dependabot/<to>.yaml. Before anything is written it refuses a
// dependabot/<to>.yaml that exists and a dependabot-policy.yaml
// repositories entry for either name (github-yaml upgrade moves those into
// dependabot/ first).
//
// Two flows exist. A state without Pages or alerts instances (an archived
// repository without a managed site) may be moved before GitHub knows the
// new name: the next plan of <to> renames the repository on GitHub in place.
// A state with them (every repository that is not archived) needs the
// repository renamed on GitHub first. Their repository attribute is
// ForceNew and never refreshed, so Rename rewrites it to <to>
// (renameRepositoryAttr), and the next plan reads them by that name; were
// <to> not on GitHub yet, that read would fail (provider v6.13.0: alerts
// Read errors on a missing repository). So Rename checks, before it writes
// anything, that GET /repos/<owner>/<to> answers under the owner with the
// state's repository ID (checkRenamed).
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
	// The Dependabot override moves with the repository. prepare does not
	// validate the tree, so these checks are the only guard before the
	// state copy below.
	legacy, err := dependabot.LegacyRepositories(cfg.Dir)
	if err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	if slices.Contains(legacy, from) {
		return fmt.Errorf("rename: dependabot-policy.yaml repositories.%s configures %s; run github-yaml upgrade first so the override moves with the repository", from, from)
	}
	if slices.Contains(legacy, to) {
		return fmt.Errorf("rename: dependabot-policy.yaml repositories.%s exists; remove it or run github-yaml upgrade first", to)
	}
	// A case-only rename names one file on a case-insensitive disk; refuse
	// any other file, such as an orphan dependabot/Demo.yaml next to
	// dependabot/demo.yaml on a case-sensitive one.
	toOverride := dependabot.OverrideDir + "/" + to + ".yaml"
	if exists(toOverride) && !sameStateFile(filepath.Join(cfg.Dir, dependabot.OverrideDir, from+".yaml"), filepath.Join(cfg.Dir, filepath.FromSlash(toOverride))) {
		return fmt.Errorf("rename: %s already exists", toOverride)
	}
	fromOverride, hasOverride, err := dependabot.OverrideFile(cfg.Dir, from)
	if err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	// git mv refuses an untracked file, and only after the state copy; refuse
	// it here instead. Outside a git work tree the repos/ git mv decides, as
	// before.
	if hasOverride {
		if out, err := gitCommand(cfg.Dir, "rev-parse", "--is-inside-work-tree").Output(); err == nil && strings.TrimSpace(string(out)) == "true" {
			if err := gitCommand(cfg.Dir, "ls-files", "--error-unmatch", "--", fromOverride).Run(); err != nil {
				return fmt.Errorf("rename: %s is not tracked by git; git add it first so it moves with the repository", fromOverride)
			}
		}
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
		// The copy names the new repository in the resources that never
		// refresh it, so the next plan does not replace them.
		moved := *src
		if moved.raw, err = renameRepositoryAttr(src.raw, from, to); err != nil {
			return fmt.Errorf("rename: %w", err)
		}
		if !bytes.Equal(moved.raw, src.raw) {
			if err := checkRenamed(cfg.Owner, from, to, src.repoID()); err != nil {
				return err
			}
		}
		if err := e.copyTo(root, &moved, oldKey, newKey); err != nil {
			return fmt.Errorf("rename: %w", err)
		}
		// Empty the old key so a revived repos/<from>.yaml cannot make two
		// stacks manage one repository.
		if err := e.emptyState(root, srcData, oldKey, src); err != nil {
			return fmt.Errorf("rename: state copied to %s but %s was not emptied: %w", newKey, oldKey, err)
		}
	}
	fromFile, toFile := "repos/"+from+".yaml", "repos/"+to+".yaml"
	mv := gitCommand(e.dir, "mv", fromFile, toFile)
	if out, err := mv.CombinedOutput(); err != nil {
		return fmt.Errorf("rename: state copied to %s, but git mv %s %s failed: %v\n%s", e.key(RepoStack(to)), fromFile, toFile, err, out)
	}
	if hasOverride {
		mv := gitCommand(e.dir, "mv", fromOverride, toOverride)
		if out, err := mv.CombinedOutput(); err != nil {
			return fmt.Errorf("rename: state copied to %s and repos/ moved, but git mv %s %s failed: %v\n%s", e.key(RepoStack(to)), fromOverride, toOverride, err, out)
		}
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
	add := gitCommand(e.dir, "add", "--", filepath.ToSlash(marker))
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
		add := gitCommand(e.dir, "add", "--", UnsupportedFile)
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

// forceNewRepositoryTypes are module.repository's resource types whose
// repository attribute is ForceNew and never refreshed by Read (provider
// v6.13.0): after a rename their state still names the old repository, and
// the next plan would replace them (Pages: the site is disabled and
// re-enabled, its settings lost; security updates: turned off, then on).
var forceNewRepositoryTypes = map[string]bool{
	"github_repository_pages":                       true,
	"github_repository_vulnerability_alerts":        true,
	"github_repository_dependabot_security_updates": true,
}

// renameRepositoryAttr sets attributes.repository to to on every managed
// instance of forceNewRepositoryTypes in module.repository whose value is
// from. The state is decoded generically (numbers kept as written), so
// everything else survives; raw comes back unchanged when nothing matched.
func renameRepositoryAttr(raw []byte, from, to string) ([]byte, error) {
	var st map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&st); err != nil {
		return nil, fmt.Errorf("runner: state is not JSON: %w", err)
	}
	changed := false
	resources, _ := st["resources"].([]any)
	for _, r := range resources {
		res, _ := r.(map[string]any)
		if res["mode"] != "managed" || res["module"] != "module.repository" {
			continue
		}
		if typ, _ := res["type"].(string); !forceNewRepositoryTypes[typ] {
			continue
		}
		instances, _ := res["instances"].([]any)
		for _, in := range instances {
			attrs, _ := in.(map[string]any)["attributes"].(map[string]any)
			if attrs != nil && attrs["repository"] == from {
				attrs["repository"] = to
				changed = true
			}
		}
	}
	if !changed {
		return raw, nil
	}
	return json.Marshal(st)
}

// checkRenamed fails unless GitHub answers GET /repos/<owner>/<to> under
// owner with the repository ID id from state: the rename was made on GitHub,
// so the rewritten Pages, alerts and security updates instances can be read
// by the new name.
func checkRenamed(owner, from, to string, id int64) error {
	if id == 0 {
		return fmt.Errorf("rename: the state of %s has no repository ID; refusing to rewrite its Pages, alerts and security updates resources", from)
	}
	c, err := newClient(ghapi.WithClock(clockNow, clockSleep), ghapi.WithLogger(logf))
	if err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	var r struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		FullName string `json:"full_name"`
		Owner    struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	full := owner + "/" + to
	err = c.Get(context.Background(), "/repos/"+full, &r)
	var ae *ghapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return fmt.Errorf("rename: %s is not on GitHub (404); rename it on GitHub first, then run rename: the state's Pages, alerts and security updates resources are read by the new name, so the next plan would fail; nothing was changed", full)
	}
	if err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	if !strings.EqualFold(r.Owner.Login, owner) {
		return fmt.Errorf("rename: %s resolves to %s; nothing was changed", full, r.FullName)
	}
	if r.ID != id {
		return fmt.Errorf("rename: %s is repository ID %d, but the state of %s holds %d; nothing was changed", full, r.ID, from, id)
	}
	// GitHub redirects a repository's former names: the same ID under
	// another name means it was not renamed to `to` yet.
	if r.Name != to {
		return fmt.Errorf("rename: %s is a former name; GitHub still calls it %s: rename it on GitHub first, then run rename; nothing was changed", full, r.FullName)
	}
	return nil
}
