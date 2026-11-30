package validate

import (
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
)

func TestCIProblems_PublicNeedsHostedRunner(t *testing.T) {
	c := config.Config{Owner: "example-user", Kind: "user",
		Repos: config.Repos{Visibility: config.ScopePublic}, CI: config.CI{Runner: "example-runner-set"}}
	probs := CIProblems(c)
	if len(probs) != 1 || probs[0].Warning || probs[0].File != "github-yaml.yaml" || probs[0].Path != "/ci/runner" ||
		!strings.Contains(probs[0].Message, "GitHub-hosted") {
		t.Fatalf("problems = %+v", probs)
	}
	for _, r := range []string{"ubuntu-latest", "ubuntu-24.04", ""} {
		c.CI.Runner = r
		if probs := CIProblems(c); len(probs) != 0 {
			t.Errorf("runner %q: %+v", r, probs)
		}
	}
	// A private or all scope config may run on a self-hosted runner set.
	c.CI.Runner = "example-runner-set"
	for _, s := range []string{config.ScopePrivate, config.ScopeAll, ""} {
		c.Repos.Visibility = s
		if probs := CIProblems(c); len(probs) != 0 {
			t.Errorf("scope %q: %+v", s, probs)
		}
	}
}

func TestGlobCovers(t *testing.T) {
	const p = "example-user/github-yaml/.github/workflows/*@*"
	for g, want := range map[string]bool{
		p:                true,
		"example-user/*": true,
		"*":              true,
		"example-user/github-yaml/.github/workflows/*": true,
		"example-user/github-yaml@*":                   false,
		"other/*":                                      false,
		"example-user/github-yaml/.github/workflows/ghyaml-plan-apply.yml@*": false,
	} {
		if got := globCovers(g, p); got != want {
			t.Errorf("globCovers(%q) = %v, want %v", g, got, want)
		}
	}
}
