package validate

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/repofile"
)

// hostedRunnerRe is the runner rule for a public-scope config repo: exactly
// one of GitHub's standard hosted Ubuntu labels (ubuntu-latest,
// ubuntu-NN.NN, ubuntu-NN.NN-arm), never a self-hosted runner set. A prefix
// match would pass a set that is merely named ubuntu-something.
var hostedRunnerRe = regexp.MustCompile(`^ubuntu-(latest|[0-9]{2}\.[0-9]{2}(-arm)?)$`)

// slimRunner is GitHub's single-CPU hosted runner. GitHub ends a job on it
// after 15 minutes, far below what the plan and apply jobs are sized for,
// and an apply cut off there may have begun writing.
const slimRunner = "ubuntu-slim"

// CIProblems reports the github-yaml.yaml ci rules Load cannot: no scope
// runs its CI on ubuntu-slim, and a public-scope config repo must run its
// CI on a GitHub-hosted runner, since a public repository's workflows must
// not reach the owner's self-hosted runners.
func CIProblems(c config.Config) []Problem {
	// runs-on labels match case-insensitively.
	if strings.EqualFold(c.Runner(), slimRunner) {
		return []Problem{{File: config.FileName, Path: "/ci/runner",
			Message: fmt.Sprintf("ci.runner %s cannot run this CI: GitHub ends a job on its single-CPU runner after 15 minutes, and a plan or an apply can take longer; use another runner, such as ubuntu-latest", c.Runner())}}
	}
	if c.Scope() != config.ScopePublic || hostedRunnerRe.MatchString(c.Runner()) {
		return nil
	}
	return []Problem{{File: config.FileName, Path: "/ci/runner",
		Message: fmt.Sprintf("ci.runner %s is not a GitHub-hosted runner label (ubuntu-latest, ubuntu-NN.NN or ubuntu-NN.NN-arm); a public-scope config repo runs its CI on GitHub-hosted runners only", c.Runner())}}
}

// SelectedActionsProblems warns for each named config repository whose
// effective actions.allowed is selected while selected.patterns_allowed has
// no pattern covering pattern (the engine's reusable workflows,
// <owner>/<repo>/.github/workflows/*@*): its CI could not call them. A repo
// without a file under repos/ is skipped.
func SelectedActionsProblems(dir string, repos []string, pattern string) []Problem {
	var probs []Problem
	seen := map[string]bool{}
	for _, r := range repos {
		if seen[r] || config.ValidRepoName(r) != nil {
			continue
		}
		seen[r] = true
		m, err := repofile.Merged(dir, r)
		if err != nil {
			continue
		}
		actions, _ := m["actions"].(map[string]any)
		if actions["allowed"] != "selected" {
			continue
		}
		selected, _ := actions["selected"].(map[string]any)
		allowed, _ := selected["patterns_allowed"].([]any)
		covered := false
		for _, a := range allowed {
			if s, ok := a.(string); ok && globCovers(s, pattern) {
				covered = true
				break
			}
		}
		if !covered {
			probs = append(probs, Problem{File: "repos/" + r + ".yaml", Path: "/actions/selected/patterns_allowed", Warning: true,
				Message: fmt.Sprintf("actions.allowed is selected but selected.patterns_allowed lacks %s; this config repo's CI calls the engine's reusable workflows and cannot run without it", pattern)})
		}
	}
	return probs
}

// globCovers reports whether allow-list pattern g matches the literal text
// s, with '*' in g matching any run of characters ('/' included).
func globCovers(g, s string) bool {
	parts := strings.Split(g, "*")
	if len(parts) == 1 {
		return g == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}
