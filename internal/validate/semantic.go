package validate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/repofile"
	"gopkg.in/yaml.v3"
)

// Semantic reports the rules a schema cannot express, over every
// repos/*.yaml read through repofile.Effective (defaults.yaml layered in):
//
//   - an effective visibility outside opts.Scope (repos.visibility) is an
//     error: private in a public config repo, public in a private one. Scope
//     all, or none given, allows both.
//   - two effective label names that differ only in case are an error
//     (repofile.Labels): GitHub treats label names case-insensitively.
//   - an archived repo file that sets labels is a warning: the root ignores
//     them (an archived repository is frozen).
//   - community (repofile.Community, effective): interaction_limit is
//     reserved and an error ("not supported yet"); fork_pr_approval and
//     pull_request_creation on a repository whose effective visibility is not
//     public are errors (they govern public repositories' outside
//     contributors); an archived repo file that sets community is a warning
//     (the engine ignores it).
//   - fork (repofile.CreateSources, effective): with template is an error
//     (both are create-only sources of the content); with an effective
//     visibility other than public is an error (a fork of a public
//     repository is public); in an archived repo file it is a warning (fork
//     is create-only and an archived repository is frozen).
//   - archived, fork and template are per repository: a value in
//     defaults.yaml other than null (or archived: false) is an error (the
//     root reads archived from the repo file only, so a defaults archived:
//     true archived every repository while defaults.yaml still applied).
//   - an archived repo file that sets security.vulnerability_alerts or
//     security.dependabot_security_updates is a warning: an archived
//     repository has no github_repository_vulnerability_alerts and no
//     github_repository_dependabot_security_updates (the module's counts
//     are 0; GitHub turns security updates off on archive, issue #41).
//   - the repository module's cross-field validations (moduleRuleProblems,
//     on repofile.Merged) are errors, so a file that passes validate does
//     not fail at plan.
//
// A file Effective cannot read is skipped; the schema check reports it.
//
// Two repos/ file names equal ignoring case (a case-sensitive filesystem)
// are an error on the later one (CaseCollisions).
func Semantic(dir string, opts Options) []Problem {
	probs := defaultsProblems(dir)
	entries, err := os.ReadDir(filepath.Join(dir, "repos"))
	if err != nil {
		return probs
	}
	var repos []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() {
			repos = append(repos, n)
		}
	}
	sort.Strings(repos)
	for _, c := range CaseCollisions(repos) {
		probs = append(probs, Problem{File: "repos/" + c[1] + ".yaml",
			Message: fmt.Sprintf("file name equals repos/%s.yaml ignoring case; GitHub repository names are case-insensitive, so both files name one repository", c[0])})
	}
	kind := ownerKind(dir)
	for _, r := range repos {
		m, err := repofile.Effective(dir, r)
		if err != nil {
			continue
		}
		file := "repos/" + r + ".yaml"
		if !InScope(opts.Scope, m.Visibility) {
			probs = append(probs, Problem{File: file, Path: "/visibility",
				Message: fmt.Sprintf("effective visibility %s is outside this config repo's scope (repos.visibility: %s)", m.Visibility, opts.Scope)})
		}
		if _, err := repofile.Dependabot(dir, r); err != nil {
			probs = append(probs, Problem{File: file, Path: "/dependabot", Message: err.Error()})
		}
		probs = append(probs, communityProblems(dir, r, file, m.Visibility)...)
		probs = append(probs, forkProblems(dir, r, file, m)...)
		probs = append(probs, moduleRuleProblems(dir, r, file, kind)...)
		if m.Archived {
			alerts, updates := archivedSecuritySet(dir, r)
			if alerts {
				probs = append(probs, Problem{File: file, Path: "/security/vulnerability_alerts", Warning: true,
					Message: "ignored: an archived repository's Dependabot alerts are not managed"})
			}
			if updates {
				probs = append(probs, Problem{File: file, Path: "/security/dependabot_security_updates", Warning: true,
					Message: "ignored: an archived repository's Dependabot security updates are not managed"})
			}
		}
		names, _, ignored, err := repofile.Labels(dir, r)
		if err != nil {
			continue
		}
		if ignored {
			probs = append(probs, Problem{File: file, Path: "/labels", Warning: true,
				Message: "labels are ignored for an archived repository"})
		}
		if a, b, ok := caseClash(names); ok {
			probs = append(probs, Problem{File: file, Path: "/labels",
				Message: fmt.Sprintf("label names %s and %s differ only in case (GitHub treats label names case-insensitively); set the other spelling to null", a, b)})
		}
	}
	return probs
}

// repoOnlyKeys are the repo schema keys defaults.yaml must not set.
var repoOnlyKeys = []string{"archived", "fork", "template", "dependabot"}

// defaultsProblems is Semantic's defaults.yaml rule. archived: false and
// null change nothing, so they pass. An unreadable file is skipped.
func defaultsProblems(dir string) []Problem {
	b, err := os.ReadFile(filepath.Join(dir, "defaults.yaml"))
	if err != nil {
		return nil
	}
	var d map[string]any
	if yaml.Unmarshal(b, &d) != nil {
		return nil
	}
	var probs []Problem
	for _, k := range repoOnlyKeys {
		if v := d[k]; v != nil && v != false {
			probs = append(probs, Problem{File: "defaults.yaml", Path: "/" + k,
				Message: k + " is per repository and not allowed in defaults.yaml; set it in repos/<repo>.yaml"})
		}
	}
	return probs
}

// publicOnlyCommunity are the community keys that apply to public
// repositories only. fork_pr_approval and pull_request_creation govern
// public repositories' outside contributors. For private vulnerability
// reporting the GitHub docs say only that owners and administrators of
// public repositories can allow it; on 2026-11-29 GET
// /repos/{owner}/{repo}/private-vulnerability-reporting answered 404 Not
// Found for a private repository.
var publicOnlyCommunity = []string{"fork_pr_approval", "private_vulnerability_reporting", "pull_request_creation"}

// communityProblems is Semantic's community rules for one repo file.
func communityProblems(dir, repo, file, visibility string) []Problem {
	var probs []Problem
	if ignored, err := repofile.CommunityIgnored(dir, repo); err == nil && ignored {
		probs = append(probs, Problem{File: file, Path: "/community", Warning: true,
			Message: "community is ignored for an archived repository"})
	}
	c, ok, err := repofile.Community(dir, repo)
	if err != nil || !ok {
		return probs
	}
	if _, set := c["interaction_limit"]; set {
		probs = append(probs, Problem{File: file, Path: "/community/interaction_limit",
			Message: "community.interaction_limit is not supported yet (reserved)"})
	}
	if visibility != "public" {
		for _, k := range publicOnlyCommunity {
			if _, set := c[k]; set {
				// private_vulnerability_reporting was a warning in v0.2.x and
				// is an error since v0.3.0, like the other public-only keys.
				msg := fmt.Sprintf("community.%s applies to public repositories only; this repository's effective visibility is %s (set it to null here to opt out of defaults.yaml)", k, visibility)
				probs = append(probs, Problem{File: file, Path: "/community/" + k, Message: msg})
			}
		}
	}
	return probs
}

// forkProblems is Semantic's fork rules for one repo file.
func forkProblems(dir, repo, file string, m repofile.Meta) []Problem {
	fork, template, err := repofile.CreateSources(dir, repo)
	if err != nil || !fork {
		return nil
	}
	var probs []Problem
	if template {
		probs = append(probs, Problem{File: file, Path: "/fork",
			Message: "fork and template are both create-only sources of a repository's content; set only one"})
	}
	if m.Visibility != "public" {
		probs = append(probs, Problem{File: file, Path: "/fork",
			Message: fmt.Sprintf("a fork of a public repository is public; this repository's effective visibility is %s", m.Visibility)})
	}
	if m.Archived {
		probs = append(probs, Problem{File: file, Path: "/fork", Warning: true,
			Message: "fork is create-only and has no effect on an archived repository"})
	}
	return probs
}

// archivedSecuritySet reports a non-null security.vulnerability_alerts and
// security.dependabot_security_updates in the effective config of an
// archived repository, which is its own file only (repofile.Merged ignores
// defaults.yaml for an archived repository).
func archivedSecuritySet(dir, repo string) (alerts, updates bool) {
	m, err := repofile.Merged(dir, repo)
	if err != nil {
		return false, false
	}
	sec, _ := m["security"].(map[string]any)
	return sec["vulnerability_alerts"] != nil, sec["dependabot_security_updates"] != nil
}

// caseClash returns the first two of the sorted names that are equal when
// case is ignored.
func caseClash(names []string) (a, b string, ok bool) {
	seen := map[string]string{}
	for _, n := range names {
		k := strings.ToLower(n)
		if first, dup := seen[k]; dup {
			return first, n, true
		}
		seen[k] = n
	}
	return "", "", false
}

// LiveVisibility is a repository's visibility as GitHub reports it: the
// visibility field, else public or private from the private flag, else "".
func LiveVisibility(visibility string, private *bool) string {
	if visibility != "" || private == nil {
		return visibility
	}
	if *private {
		return "private"
	}
	return "public"
}

// CaseCollisions returns, in names order, each name that equals an earlier
// one ignoring case, paired with the first such name: {first, later}.
func CaseCollisions(names []string) [][2]string {
	first := map[string]string{}
	var out [][2]string
	for _, n := range names {
		k := strings.ToLower(n)
		if f, ok := first[k]; ok {
			out = append(out, [2]string{f, n})
			continue
		}
		first[k] = n
	}
	return out
}

// InScope reports whether a repository of visibility vis (public, private
// or internal) belongs to scope (repos.visibility): public takes only
// public, private everything else, and all (or "") everything.
func InScope(scope, vis string) bool {
	switch scope {
	case config.ScopePublic:
		return vis == "public"
	case config.ScopePrivate:
		return vis != "public"
	}
	return true
}
