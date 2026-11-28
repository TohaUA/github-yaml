package validate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/repofile"
)

// Semantic reports the rules a schema cannot express, over every
// repos/*.yaml read through repofile.Effective (defaults.yaml layered in):
//
//   - an effective visibility outside opts.Scope (repos.visibility) is an
//     error: private in a public config repo, public in a private one. Scope
//     all, or none given, allows both.
//
// A file Effective cannot read is skipped; the schema check reports it.
func Semantic(dir string, opts Options) []Problem {
	entries, err := os.ReadDir(filepath.Join(dir, "repos"))
	if err != nil {
		return nil
	}
	var repos []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() {
			repos = append(repos, n)
		}
	}
	sort.Strings(repos)
	var probs []Problem
	for _, r := range repos {
		m, err := repofile.Effective(dir, r)
		if err != nil {
			continue
		}
		if !InScope(opts.Scope, m.Visibility) {
			probs = append(probs, Problem{File: "repos/" + r + ".yaml", Path: "/visibility",
				Message: fmt.Sprintf("effective visibility %s is outside this config repo's scope (repos.visibility: %s)", m.Visibility, opts.Scope)})
		}
	}
	return probs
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
