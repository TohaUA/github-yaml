package runner

import (
	"context"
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
// otherwise it fails and touches nothing. Then it copies the state object
// to <prefix>/forgotten/<repo>-<date>.tfstate, deletes the original key,
// writes forgotten/<repo>.yaml and removes repos/<repo>.yaml and
// imports/<repo>.json. reason is transferred or other; newLocation is
// owner/repo or empty.
func Forget(cfg config.Config, repo, reason, newLocation string) error {
	if !repoNameRe.MatchString(repo) {
		return fmt.Errorf("forget: invalid repository name %q", repo)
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
	c, err := ghapi.NewFromEnv()
	if err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	if err := checkGone(c, cfg.Owner, repo); err != nil {
		return err
	}

	e, err := prepare(cfg)
	if err != nil {
		return err
	}
	date := now().UTC().Format("2006-01-02")
	from := e.key(RepoStack(repo))
	to := strings.TrimRight(cfg.Backend.KeyPrefix, "/") + "/forgotten/" + repo + "-" + date + ".tfstate"
	copied, err := e.copyState(from, to)
	if err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	stateKey := "null"
	if copied {
		if err := deleteObject(cfg.Backend.Endpoint, cfg.Backend.Region, cfg.Backend.Bucket, from); err != nil {
			return fmt.Errorf("forget: state copied to %s but the original was not deleted: %w", to, err)
		}
		stateKey = to
	}

	loc := "null"
	if newLocation != "" {
		loc = newLocation
	}
	tomb := fmt.Sprintf("forgotten_on: %s\nreason: %s\nnew_location: %s\nstate_key: %s\n", strconv.Quote(date), reason, loc, stateKey)
	if err := os.MkdirAll(filepath.Join(e.dir, "forgotten"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(e.dir, "forgotten", repo+".yaml"), []byte(tomb), 0o644); err != nil {
		return err
	}
	for _, p := range []string{repoFile, filepath.Join(e.dir, "imports", repo+".json"), e.planFile(RepoStack(repo))} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("forget: %w", err)
		}
	}
	return os.RemoveAll(e.dataDir(RepoStack(repo)))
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
