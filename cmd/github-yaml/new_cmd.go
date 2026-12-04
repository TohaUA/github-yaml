package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
	"github.com/TohaUA/github-yaml/internal/validate"
)

// cmdNew writes repos/R.yaml for a repository that does not exist yet
// (visibility private, or public in scope public; the first plan must say
// CREATES REPOSITORY). It runs
// outside op run with the token from GH_TOKEN and only reads GitHub:
//
//  1. GET /users/<owner> (kind user) or /orgs/<owner> (kind org) must be 200,
//     otherwise exit 2: the token cannot see the owner at all. This does not
//     prove the token can see the owner's private repositories; the
//     creates-repo gate of the following plan (run with the plan token) and
//     GitHub's own name-conflict refusal at apply are the safeguards.
//  2. imports.LookupRepo: a found repository exits 1 (use task adopt-repo),
//     as does an identity error (a rename, transfer or case variant); any
//     other error exits 2.
//  3. An existing repos/R.yaml, or a repos/ file whose name equals R
//     ignoring case, exits 1; otherwise the file is written.
func cmdNew(args []string, stdout, stderr io.Writer) int {
	fl, dir := newFlags("new", stderr)
	repo := fl.String("repo", "", "repository to create: repos/R.yaml")
	if code, stop := parseFlags(fl, args, stdout); stop {
		return code
	}
	if *repo == "" {
		fmt.Fprintln(stderr, "new: --repo R is required")
		return exitError
	}
	if err := config.ValidRepoName(*repo); err != nil {
		fmt.Fprintln(stderr, "new:", err)
		return exitError
	}
	cfg, err := config.Load(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "new:", err)
		return exitError
	}
	c, err := ghapi.NewFromEnv()
	if err != nil {
		fmt.Fprintln(stderr, "new:", err)
		return exitError
	}
	ctx := context.Background()
	ownerPath := "/orgs/" + cfg.Owner
	if cfg.Kind == "user" {
		ownerPath = "/users/" + cfg.Owner
	}
	var owner map[string]any
	if err := c.Get(ctx, ownerPath, &owner); err != nil {
		var ae *ghapi.APIError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			fmt.Fprintf(stderr, "new: this token cannot see %s\n", cfg.Owner)
		} else {
			fmt.Fprintf(stderr, "new: this token cannot see %s: %v\n", cfg.Owner, err)
		}
		return exitError
	}
	_, found, err := imports.LookupRepo(ctx, c, cfg.Owner, *repo)
	var ie *imports.IdentityError
	switch {
	case errors.As(err, &ie):
		fmt.Fprintln(stderr, "new:", scrubIdentity(cfg, err))
		return exitFindings
	case err != nil:
		fmt.Fprintln(stderr, "new:", err)
		return exitError
	case found:
		fmt.Fprintf(stderr, "new: %s/%s exists on GitHub; use task adopt-repo -- %s\n", cfg.Owner, *repo, *repo)
		return exitFindings
	}
	rel := "repos/" + *repo + ".yaml"
	path := filepath.Join(*dir, "repos", *repo+".yaml")
	if other, ok, err := caseVariant(*dir, *repo); err != nil {
		fmt.Fprintln(stderr, "new:", err)
		return exitError
	} else if ok {
		fmt.Fprintf(stderr, "new: repos/%s.yaml exists; its name equals %s ignoring case\n", other, *repo)
		return exitFindings
	}
	if _, err := os.Stat(path); err == nil {
		fmt.Fprintf(stderr, "new: %s exists\n", rel)
		return exitFindings
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintln(stderr, "new:", err)
		return exitError
	}
	// A public config repo manages only public repositories (validate's
	// scope rule); every other scope starts private.
	vis := "private"
	if cfg.Scope() == config.ScopePublic {
		vis = "public"
	}
	body := validate.Header("repo", engineVersion()) + "\nvisibility: " + vis + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		fmt.Fprintln(stderr, "new:", err)
		return exitError
	}
	fmt.Fprintf(stdout, "new: GitHub has no %s/%s visible to this token; wrote %s; the plan must say CREATES REPOSITORY", cfg.Owner, *repo, rel)
	// GitHub does not add a repository a token creates to that token's
	// selection, so an apply with selected-repository PATs creates it and
	// then fails to write to it, leaving it tainted (runner.Untaint). An
	// organization plans and applies with GitHub Apps, not PATs.
	if cfg.Kind != "org" {
		fmt.Fprintf(stdout, "; with fine-grained PATs limited to selected repositories, the apply that creates %s/%s fails after the create "+
			"(GitHub does not add a repository a token creates to that token's selection): add %s/%s to both PATs' selection, then run github-yaml untaint --repo %s",
			cfg.Owner, *repo, cfg.Owner, *repo, *repo)
	}
	fmt.Fprintln(stdout)
	return 0
}
