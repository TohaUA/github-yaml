package runner

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
)

// orphanErr is the refusal of repo's state when repos/<repo>.yaml is gone.
// Forget and rename both start from the repo file, so the file comes back
// first whatever the operator then does.
func orphanErr(repo string) error {
	return fmt.Errorf("repos/%s: state exists but repos/%s.yaml is gone; restore the file, then: to retire the repository set archived: true and keep the file; if it was renamed run task rename -- --from %s --to NEW; if it left this owner run task forget -- --repo %s --reason transferred|other|moved", repo, repo, repo, repo)
}

// checkOrphans fails, in state mode git, for every repos/<name>.tfstate in
// the state clone (directly under repos/; forgotten/ copies and org.tfstate
// are not stack states of a repo file) that holds a managed resource while
// no repos/<name>.yaml names it (case-insensitively, as GitHub names are):
// deleting the file would otherwise leave the repository managed by nothing
// and its state behind unseen. A state forget or rename emptied holds no
// resources and passes; so does one with data sources only. A state that
// cannot be read is an error too. With only set, just repos/<only>.tfstate
// is checked. Errors are one line each, joined in key order.
//
// The s3 mode has no check: the engine reaches S3 only through OpenTofu's
// backend, which cannot list keys.
func (e *engine) checkOrphans(only string) error {
	if e.store == nil {
		return nil
	}
	files, err := repoFileNames(e.cfg)
	if err != nil {
		return err
	}
	keys, err := e.store.StateKeys()
	if err != nil {
		return err
	}
	var cands []string
	for _, k := range keys {
		n, ok := strings.CutPrefix(k, "repos/")
		if !ok {
			continue
		}
		if n, ok = strings.CutSuffix(n, ".tfstate"); !ok || strings.Contains(n, "/") || files[strings.ToLower(n)] {
			continue
		}
		if only == "" || strings.EqualFold(n, only) {
			cands = append(cands, n)
		}
	}
	if len(cands) == 0 {
		return nil
	}
	root, err := stateRoot(e.cfg.StateMode())
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	var errs []error
	for i, n := range cands {
		var log bytes.Buffer
		dd := filepath.Join(root, "data-orphan-"+strconv.Itoa(i))
		key := "repos/" + n + ".tfstate"
		if err := e.tf(root, dd, &log, &log, e.initArgs(key)...); err != nil {
			errs = append(errs, fmt.Errorf("repos/%s: state exists but repos/%s.yaml is gone, and the state could not be read: %w\n%s", n, n, err, strings.TrimSpace(log.String())))
			continue
		}
		st, err := e.pullState(root, dd, &log)
		if err != nil {
			errs = append(errs, fmt.Errorf("repos/%s: state exists but repos/%s.yaml is gone, and the state could not be read: %w\n%s", n, n, err, strings.TrimSpace(log.String())))
			continue
		}
		if st != nil && st.hasManaged() {
			errs = append(errs, orphanErr(n))
		}
	}
	return errors.Join(errs...)
}

// hasManaged reports whether the state holds a managed resource.
func (st *tfState) hasManaged() bool {
	for _, r := range st.Resources {
		if r.Mode == "managed" {
			return true
		}
	}
	return false
}

// repoFileNames is the set of repos/*.yaml names, lowercased.
func repoFileNames(cfg config.Config) (map[string]bool, error) {
	entries, err := os.ReadDir(filepath.Join(cfg.Dir, "repos"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	out := map[string]bool{}
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() {
			out[strings.ToLower(n)] = true
		}
	}
	return out, nil
}

// checkPlanStack is checkStack for a single plan, which in state mode git
// also names an orphaned state (checkOrphans) when the stack's repo file is
// missing; otherwise checkStack's error stands.
func checkPlanStack(cfg config.Config, s Stack, opt Options) error {
	err := checkStack(cfg, s)
	if err == nil || s.Kind != "repo" || cfg.StateMode() != config.StateGit || !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	e, perr := prepare(cfg, opt, nil, nil)
	if perr != nil {
		return errors.Join(err, perr)
	}
	if oerr := e.checkOrphans(s.Repo); oerr != nil {
		return oerr
	}
	return err
}
