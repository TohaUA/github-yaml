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
	for _, r := range []string{"ubuntu-latest", "ubuntu-slim", "ubuntu-24.04", "ubuntu-22.04", "ubuntu-24.04-arm", ""} {
		c.CI.Runner = r
		if probs := CIProblems(c); len(probs) != 0 {
			t.Errorf("runner %q: %+v", r, probs)
		}
	}
	// The label is matched exactly: a self-hosted set whose name merely
	// starts with ubuntu- is not GitHub-hosted, nor is a label GitHub does
	// not offer.
	for _, r := range []string{"ubuntu-arc-selfhosted", "ubuntu-", "ubuntu-latest-8-cores", "ubuntu-24.04-arm-set",
		"ubuntu-latest-arm", "ubuntu-slim-arm", "ubuntu-2404", "ubuntu-24.4", "Ubuntu-latest", "my-ubuntu-latest",
		"ubuntu-latest\n", "windows-latest", "macos-latest"} {
		c.CI.Runner = r
		if probs := CIProblems(c); len(probs) != 1 {
			t.Errorf("runner %q accepted in scope public: %+v", r, probs)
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
