package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// untaintAddr is the one address Untaint clears.
const untaintAddr = "module.repository.github_repository.this"

// Untaint clears the taint of repo's github_repository.this, left by a
// create that GitHub carried out but whose apply failed part-way (a token
// that could create the repository but not write to it), so the next plan
// refreshes the repository and plans its remaining settings instead of
// replacing it. It returns the live repository ID.
//
// It reads the stack's state from a backend-only root (stateRoot, as rename
// and forget do) and refuses, changing nothing, when there is no state, no
// github_repository.this, or one that is not tainted; when GET
// /repos/<owner>/<repo> does not answer 200 with this owner (a 404 too: a
// token that cannot see a private repository gets 404) or answers by
// another name (a former name); or when the state's repo_id is set and is
// not the live ID. Otherwise it runs `tofu untaint` of that one address in
// the same root, with the engine's environment (TF_ENCRYPTION of the current
// key), and pulls the state back to check it. In state mode git the state is
// committed and pushed with commitKeys, as rename and forget do; the commit
// is deferred only once the checks have passed, so a refusal pushes nothing.
func Untaint(cfg config.Config, repo string) (id int64, err error) {
	if err := config.ValidRepoName(repo); err != nil {
		return 0, fmt.Errorf("untaint: %w", err)
	}
	stack := StackName(RepoStack(repo))
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("untaint: %s: %s; nothing was changed", stack, fmt.Sprintf(format, args...))
	}
	e, err := prepare(cfg, DefaultOptions(), nil, nil)
	if err != nil {
		return 0, err
	}
	key := e.key(RepoStack(repo))
	root, err := stateRoot(cfg.StateMode())
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(root)
	st, dd, err := e.readState(root, key, "src")
	if err != nil {
		return 0, fmt.Errorf("untaint: %s: %w", stack, err)
	}
	if st == nil {
		return 0, refuse("no state at %s", key)
	}
	found, tainted := st.repositoryStatus()
	if !found {
		return 0, refuse("the state holds no github_repository.this")
	}
	if !tainted {
		return 0, refuse("github_repository.this is not tainted; nothing to do")
	}
	liveID, err := checkUntaint(cfg.Owner, repo, refuse)
	if err != nil {
		return 0, err
	}
	if sid := st.repoID(); sid != 0 && sid != liveID {
		return 0, refuse("%s/%s is repository ID %d, but the state holds %d", cfg.Owner, repo, liveID, sid)
	}

	defer e.commitKeys(&err, []string{key})
	if _, err := e.tfCallIn("", root, dd, nil, Stdout, Stderr,
		"untaint", "-lock-timeout="+DefaultOptions().LockTimeout.String(), untaintAddr); err != nil {
		return 0, fmt.Errorf("untaint: %s: %w", stack, err)
	}
	back, err := e.pullState(root, dd, Stderr)
	if err != nil {
		return 0, fmt.Errorf("untaint: %s: %w", stack, err)
	}
	if back == nil || back.Lineage != st.Lineage || back.Serial <= st.Serial {
		return 0, fmt.Errorf("untaint: %s: %s did not read back as a newer state of the same lineage", stack, key)
	}
	if found, tainted := back.repositoryStatus(); !found || tainted {
		return 0, fmt.Errorf("untaint: %s: %s still holds a tainted github_repository.this", stack, key)
	}
	return liveID, nil
}

// repositoryStatus reports whether module.repository's
// github_repository.this has an instance in the state, and whether any of
// its instances is tainted.
func (st *tfState) repositoryStatus() (found, tainted bool) {
	for _, r := range st.Resources {
		if r.Mode != "managed" || r.Type != "github_repository" || r.Name != "this" || r.Module != "module.repository" {
			continue
		}
		for _, in := range r.Instances {
			found = true
			tainted = tainted || in.Status == "tainted"
		}
	}
	return found, tainted
}

// checkUntaint returns the live ID of owner/repo, or refuse's error unless
// GET /repos/<owner>/<repo> answers 200 with this owner and this name (case
// ignored). GitHub redirects a former name to the repository's new name, so
// a different name is refused like a different owner.
func checkUntaint(owner, repo string, refuse func(string, ...any) error) (int64, error) {
	c, err := newClient(ghapi.WithClock(clockNow, clockSleep), ghapi.WithLogger(logf))
	if err != nil {
		return 0, fmt.Errorf("untaint: %w", err)
	}
	var r struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		FullName string `json:"full_name"`
		Owner    struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	full := owner + "/" + repo
	err = c.Get(context.Background(), "/repos/"+full, &r)
	var ae *ghapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return 0, refuse("GitHub does not show %s (404; a token that cannot see a private repository also gets 404): if GitHub has it, add it to this token's selection (a fine-grained PAT limited to selected repositories) and run untaint again; use forget --tainted-no-id only if the owner sees it gone on GitHub", full)
	}
	if err != nil {
		return 0, refuse("GET /repos/%s failed: %v", full, err)
	}
	if !strings.EqualFold(r.Owner.Login, owner) {
		return 0, refuse("%s resolves to %s", full, r.FullName)
	}
	if !strings.EqualFold(r.Name, repo) {
		return 0, refuse("%s is a former name; GitHub calls it %s: follow the rename with rename first", full, r.FullName)
	}
	if r.ID == 0 {
		return 0, refuse("GitHub did not report the repository ID of %s", full)
	}
	return r.ID, nil
}
