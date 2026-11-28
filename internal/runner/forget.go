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
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
)

var fullNameRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[-a-zA-Z0-9_.]{1,100}$`)

// Forget retires a repository that left this owner (transferred, or gone
// for another reason). It first checks that GET /repos/<owner>/<repo> no
// longer resolves under this owner (404, or a redirect to another owner);
// otherwise it fails and touches nothing. The repository ID recorded in the
// state must also be gone (GET /repositories/<id> 404 or another owner);
// a state without an ID is refused. Then, all through Terraform from a
// backend-only root, it copies the state object to
// <prefix>/forgotten/<repo>-<date>.tfstate (verified by reading it back) and
// replaces the original object with an empty state (emptyState); the
// original object is not deleted. Finally it writes forgotten/<repo>.yaml
// (state_key = the copy, original_key = the emptied object) and removes
// repos/<repo>.yaml and the repo's unsupported.txt lines. reason is transferred or other;
// newLocation is owner/repo or empty.
func Forget(cfg config.Config, repo, reason, newLocation string) error {
	if err := config.ValidRepoName(repo); err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	if reason != "transferred" && reason != "other" {
		return fmt.Errorf("forget: --reason must be transferred or other, got %q", reason)
	}
	if newLocation != "" && !fullNameRe.MatchString(newLocation) {
		return fmt.Errorf("forget: --new-location must be owner/repo, got %q", newLocation)
	}
	repoFile := filepath.Join(cfg.Dir, "repos", repo+".yaml")
	if _, err := os.Stat(repoFile); err != nil {
		return fmt.Errorf("forget: repos/%s.yaml: %w", repo, err)
	}
	c, err := newClient(ghapi.WithClock(clockNow, clockSleep), ghapi.WithLogger(logf))
	if err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	if err := checkGone(c, cfg.Owner, repo); err != nil {
		return err
	}

	e, err := prepare(cfg, DefaultOptions(), nil, nil)
	if err != nil {
		return err
	}
	date := now().UTC().Format("2006-01-02")
	from := e.key(RepoStack(repo))
	to := strings.TrimRight(cfg.Backend.KeyPrefix, "/") + "/forgotten/" + repo + "-" + date + ".tfstate"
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
		id := src.repoID()
		if id == 0 {
			return fmt.Errorf("forget: %s has no repository ID in state; refusing to empty it", from)
		}
		if err := checkGoneID(c, cfg.Owner, repo, id); err != nil {
			return err
		}
		if err := e.copyTo(root, src, from, to); err != nil {
			return fmt.Errorf("forget: %w", err)
		}
		if err := e.emptyState(root, srcData, from, src); err != nil {
			return fmt.Errorf("forget: state copied to %s but the original was not emptied: %w", to, err)
		}
		stateKey = to
	}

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
	for _, p := range []string{repoFile, e.planFile(RepoStack(repo))} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("forget: %w", err)
		}
	}
	// The repo's unsupported.txt lines leave with it.
	prefix := StackName(RepoStack(repo)) + ": "
	if _, err := rewriteUnsupported(e.dir, func(l string) (string, bool) { return l, !strings.HasPrefix(l, prefix) }); err != nil {
		return fmt.Errorf("forget: %s: %w", UnsupportedFile, err)
	}
	return os.RemoveAll(e.dataDir(RepoStack(repo)))
}

// emptyState replaces the state at key (dd is a data dir initialised on
// it), which must still be src, with a
// state holding no resources: same lineage, serial src.Serial+1, pushed
// with `terraform state push` (accepted because the lineage matches and the
// serial is higher; checked with terraform 1.17.2 on the local backend, not
// yet on the S3 store). The object stays; deleting it is left to the operator.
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
	if err := e.pushState(root, dd, "empty.tfstate", empty); err != nil {
		return err
	}
	back, err := e.pullState(root, dd, Stderr)
	if err != nil {
		return err
	}
	// Terraform may bump the serial again when it persists the push (the
	// local backend reads back serial+2), so only "newer" is checked.
	if back == nil || back.Lineage != src.Lineage || back.Serial <= src.Serial || len(back.Resources) != 0 {
		return fmt.Errorf("runner: %s did not read back as an empty state", key)
	}
	return nil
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
