package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/dependabot"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/validate"
)

// ForgetReasons are the values of forget --reason.
var ForgetReasons = []string{"transferred", "other", "moved"}

var fullNameRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[-a-zA-Z0-9_.]{1,100}$`)

// Forget retires a repository that left this owner (transferred, or gone
// for another reason). It first checks that GET /repos/<owner>/<repo> no
// longer resolves under this owner (404, or a redirect to another owner);
// otherwise it fails and touches nothing. The repository ID recorded in the
// state must also be gone (GET /repositories/<id> 404 or another owner);
// a state without an ID is refused. A tainted instance without an ID
// (GitHub created the repository, but the apply failed before Read
// recorded repo_id) is refused too unless taintedNoID is set: then the
// name check is the only one (not for reason moved). Then, all through
// OpenTofu from a backend-only root, it copies the state to the forgotten key
// (forgottenKey: forgotten/<repo>-<date>.tfstate, under backend.key_prefix
// in s3 mode and under the state path in git mode), verified by reading it
// back, and replaces the original with an empty state (emptyState); the
// original is not deleted. In git mode both files are committed and pushed
// in one commit, in a defer that runs on success and on failure. Finally it
// writes forgotten/<repo>.yaml (state_key = the copy, original_key = the
// emptied state, both as the engine's keys) and removes repos/<repo>.yaml,
// the repo's unsupported.txt lines and its Dependabot override
// dependabot/<repo>.yaml. Inside a git work tree it stages that override's
// deletion (`git rm --cached`), since a config README stages a forget with
// `git add -A repos forgotten` only. A dependabot-policy.yaml repositories
// entry is left alone. reason is transferred, other or moved; newLocation
// is owner/repo or empty.
//
// reason moved is for a repository whose visibility was flipped out of this
// config repo's scope (design section 9). Its guard (checkMoved) replaces
// both gone checks: the repository must still resolve under this owner,
// its live visibility must be outside cfg.Scope() (never scope all), and
// the ID in state must be the live ID. In scope public a moved forget
// writes no tombstone and no forgotten/ state copy: it only empties the
// state, commits it, and removes the repo file.
func Forget(cfg config.Config, repo, reason, newLocation string, taintedNoID bool) (err error) {
	if err := config.ValidRepoName(repo); err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	if !slices.Contains(ForgetReasons, reason) {
		return fmt.Errorf("forget: --reason must be %s, got %q", strings.Join(ForgetReasons, ", "), reason)
	}
	moved := reason == "moved"
	if moved && cfg.Scope() == config.ScopeAll {
		return errors.New("forget: --reason moved needs repos.visibility public or private; a config repo of scope all manages every visibility, so nothing moved out of it")
	}
	if moved && taintedNoID {
		return errors.New("forget: --tainted-no-id is not for --reason moved: a moved repository is live, and its ID in state must be the live ID")
	}
	// A public config repo keeps no record of a repository that left it.
	record := !moved || cfg.Scope() != config.ScopePublic
	if newLocation != "" && !fullNameRe.MatchString(newLocation) {
		return fmt.Errorf("forget: --new-location must be owner/repo, got %q", newLocation)
	}
	repoFile := filepath.Join(cfg.Dir, "repos", repo+".yaml")
	if _, err := os.Stat(repoFile); err != nil {
		return fmt.Errorf("forget: repos/%s.yaml: %w", repo, err)
	}
	override, hasOverride, err := dependabot.OverrideFile(cfg.Dir, repo)
	if err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	c, err := newClient(ghapi.WithClock(clockNow, clockSleep), ghapi.WithLogger(logf))
	if err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	var liveID int64
	if moved {
		if liveID, err = checkMoved(c, cfg, repo); err != nil {
			return err
		}
	} else if err := checkGone(c, cfg.Owner, repo); err != nil {
		return err
	}

	e, err := prepare(cfg, DefaultOptions(), nil, nil)
	if err != nil {
		return err
	}
	date := now().UTC().Format("2006-01-02")
	from, to := e.key(RepoStack(repo)), e.forgottenKey(repo, date)
	keys := []string{from, to}
	if !record {
		keys = keys[:1]
	}
	defer e.commitKeys(&err, keys)
	root, err := stateRoot(cfg.StateMode())
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	src, srcData, err := e.readState(root, from, "src")
	if err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	stateKey := "null"
	if src != nil {
		// A 404 by name is not proof: a token that cannot see a private
		// repository gets 404 too. The ID from state must be gone as well.
		// A tainted instance without repo_id is a create GitHub carried
		// out whose apply failed before Read recorded the ID (provider
		// v6.13.0 sets the resource ID to the name right after the create
		// call, and repo_id only in Read). There is no ID to check, so it
		// is refused unless the operator accepts the name's 404 as the
		// only check (--tainted-no-id). A moved forget never gets here
		// with the flag.
		id := src.repoID()
		tainted := id == 0 && src.taintedWithoutID()
		switch {
		case id == 0 && tainted && !moved && !taintedNoID:
			return fmt.Errorf("forget: %s holds a tainted repository with no repository ID in state: GitHub created the repository, but the apply failed before its ID was recorded, so only the name can be checked, and a token that cannot see a private repository also gets 404 for it; refusing to empty it. If %s/%s is really gone, rerun with --tainted-no-id", from, cfg.Owner, repo)
		case id == 0 && !(tainted && taintedNoID):
			return fmt.Errorf("forget: %s has no repository ID in state; refusing to empty it", from)
		}
		if id == 0 {
			logf("forget: %s holds only a tainted repository without an ID; --tainted-no-id: the name's 404 is the only check", from)
		} else if moved {
			if id != liveID {
				return fmt.Errorf("forget: repository ID %d in state is not the live %s/%s (%d); refusing to forget it", id, cfg.Owner, repo, liveID)
			}
		} else if err := checkGoneID(c, cfg.Owner, repo, id); err != nil {
			return err
		}
		if record {
			if err := e.copyTo(root, src, from, to); err != nil {
				return fmt.Errorf("forget: %w", err)
			}
			stateKey = to
		}
		if err := e.emptyState(root, srcData, from, src); err != nil {
			if !record {
				return fmt.Errorf("forget: %w", err)
			}
			return fmt.Errorf("forget: state copied to %s but the original was not emptied: %w", to, err)
		}
	}

	if record {
		loc := "null"
		if newLocation != "" {
			loc = newLocation
		}
		tomb := fmt.Sprintf("forgotten_on: %s\nreason: %s\nnew_location: %s\nstate_key: %s\noriginal_key: %s\n",
			strconv.Quote(date), reason, loc, stateKey, from)
		if err := os.MkdirAll(filepath.Join(e.dir, "forgotten"), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(e.dir, "forgotten", repo+".yaml"), []byte(tomb), 0o644); err != nil {
			return err
		}
	}
	remove := []string{repoFile, e.planFile(RepoStack(repo)), e.apiFile(RepoStack(repo)), e.unmanageFile(RepoStack(repo)), filepath.Join(e.dir, legacyUnmanageLabelsFile(RepoStack(repo)))}
	if hasOverride {
		remove = append(remove, filepath.Join(e.dir, filepath.FromSlash(override)))
	}
	for _, p := range remove {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("forget: %w", err)
		}
	}
	// Stage the override's deletion, as rename stages its moves: the config
	// README's `git add -A repos forgotten` would leave it in the commit,
	// an orphan validate refuses. Outside a git work tree there is nothing
	// to stage.
	if hasOverride {
		if out, err := gitCommand(e.dir, "rev-parse", "--is-inside-work-tree").Output(); err == nil && strings.TrimSpace(string(out)) == "true" {
			rm := gitCommand(e.dir, "rm", "--quiet", "--cached", "--ignore-unmatch", "--", override)
			if out, err := rm.CombinedOutput(); err != nil {
				return fmt.Errorf("forget: removed %s but git rm failed: %v\n%s", override, err, out)
			}
		}
	}
	// The repo's unsupported.txt lines leave with it.
	prefix := StackName(RepoStack(repo)) + ": "
	if _, err := rewriteUnsupported(e.unsupportedPath(), func(l string) (string, bool) { return l, !strings.HasPrefix(l, prefix) }); err != nil {
		return fmt.Errorf("forget: %s: %w", UnsupportedFile, err)
	}
	return os.RemoveAll(e.dataDir(RepoStack(repo)))
}

// forgottenKey is the key Forget copies repo's state to on date:
// forgotten/<repo>-<date>.tfstate, relative to the state path in git mode
// (like every git-mode key) and under backend.key_prefix in s3 mode.
func (e *engine) forgottenKey(repo, date string) string {
	k := "forgotten/" + repo + "-" + date + ".tfstate"
	if e.cfg.StateMode() == config.StateGit {
		return k
	}
	return strings.TrimRight(e.cfg.Backend.KeyPrefix, "/") + "/" + k
}

// emptyState replaces the state at key (dd is a data dir initialised on
// it), which must still be src, with a
// state holding no resources: same lineage, serial src.Serial+1, pushed
// with `tofu state push` (spike S4, OpenTofu 1.13.9 on the local backend
// with enforced encryption: a plaintext push of a higher serial and the same
// lineage is accepted and the stored file stays encrypted; not yet checked
// on the S3 store). The object stays; deleting it is left to the operator.
// The result is pulled back and checked.
func (e *engine) emptyState(root, dd, key string, src *tfState) error {
	cur, err := e.pullState(root, dd, Stderr)
	if err != nil {
		return err
	}
	if cur == nil || cur.Lineage != src.Lineage || cur.Serial != src.Serial {
		return fmt.Errorf("runner: %s changed since it was copied; not emptied", key)
	}
	empty, err := json.Marshal(map[string]any{
		"version":           4,
		"terraform_version": src.TerraformVersion,
		"serial":            src.Serial + 1,
		"lineage":           src.Lineage,
		"outputs":           map[string]any{},
		"resources":         []any{},
		"check_results":     nil,
	})
	if err != nil {
		return err
	}
	if err := e.pushState(root, dd, empty); err != nil {
		return err
	}
	back, err := e.pullState(root, dd, Stderr)
	if err != nil {
		return err
	}
	// Terraform 1.17.2 read back serial+2 on the local backend; OpenTofu
	// 1.13.9 stores the pushed serial over an existing state (S4). Only
	// "newer" is checked.
	if back == nil || back.Lineage != src.Lineage || back.Serial <= src.Serial || len(back.Resources) != 0 {
		return fmt.Errorf("runner: %s did not read back as an empty state", key)
	}
	return nil
}

// checkMoved is the guard of a moved forget: GET /repos/<owner>/<repo>
// must resolve under owner (not 404, not redirected to another owner) and
// report a live visibility outside cfg.Scope(). It returns the live
// repository ID, which the caller compares with the one in state.
func checkMoved(c *ghapi.Client, cfg config.Config, repo string) (int64, error) {
	var r struct {
		ID         int64  `json:"id"`
		FullName   string `json:"full_name"`
		Visibility string `json:"visibility"`
		Private    *bool  `json:"private"`
		Owner      struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	full := cfg.Owner + "/" + repo
	err := c.Get(context.Background(), "/repos/"+full, &r)
	var ae *ghapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return 0, fmt.Errorf("forget: %s not found on GitHub; --reason moved is for a repository whose visibility changed (use transferred or other for one that left this owner)", full)
	}
	if err != nil {
		return 0, fmt.Errorf("forget: %w", err)
	}
	if !strings.EqualFold(r.Owner.Login, cfg.Owner) {
		return 0, fmt.Errorf("forget: %s resolves to %s; --reason moved is for a repository that stays with %s (use transferred)", full, r.FullName, cfg.Owner)
	}
	vis := validate.LiveVisibility(r.Visibility, r.Private)
	if vis == "" {
		return 0, fmt.Errorf("forget: %s: GitHub did not report its visibility", full)
	}
	if validate.InScope(cfg.Scope(), vis) {
		return 0, fmt.Errorf("forget: %s is %s on GitHub; this config repo manages %s repositories, so it has not moved out", full, vis, cfg.Scope())
	}
	if r.ID == 0 {
		return 0, fmt.Errorf("forget: %s: GitHub did not report its repository ID", full)
	}
	return r.ID, nil
}

// checkGoneID fails unless GET /repositories/<id> is 404 or resolves to
// another owner.
func checkGoneID(c *ghapi.Client, owner, repo string, id int64) error {
	var r struct {
		FullName string `json:"full_name"`
		Owner    struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	err := c.Get(context.Background(), fmt.Sprintf("/repositories/%d", id), &r)
	var ae *ghapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	if strings.EqualFold(r.Owner.Login, owner) {
		return fmt.Errorf("forget: repository ID %d of %s/%s still resolves under %s (as %s); refusing to forget it", id, owner, repo, owner, r.FullName)
	}
	return nil
}

// checkGone fails unless owner/repo is gone (404) or now belongs to another
// owner (GitHub redirects a transferred repository; the client follows it).
func checkGone(c *ghapi.Client, owner, repo string) error {
	var r struct {
		FullName string `json:"full_name"`
		Owner    struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	err := c.Get(context.Background(), "/repos/"+owner+"/"+repo, &r)
	var ae *ghapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	if strings.EqualFold(r.Owner.Login, owner) {
		return fmt.Errorf("forget: %s/%s still resolves under %s (as %s); forget is only for a repository that left this owner (use rename for a rename)", owner, repo, owner, r.FullName)
	}
	return nil
}
