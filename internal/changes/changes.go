// Package changes maps a git diff of a config repository to the Terraform
// stacks it affects.
package changes

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// Stack is one Terraform stack: a repo stack or the org stack.
type Stack struct {
	Kind string `json:"kind"` // repo | org
	Repo string `json:"repo,omitempty"`
}

// Affected maps `git diff --name-status` lines to stacks. repos lists every
// repository file in the config repo (the "all repos" set), kind is the
// config's kind (user or org). Repo stacks come back sorted, then the org
// stack; the result is never nil.
//
// Rules: repos/<r>.yaml and imports/<r>.json affect <r>; defaults.yaml,
// github-yaml.yaml, go.mod and go.sum affect every repo; org/*.yaml and
// imports/org.json affect the org. For an org config the org stack also reads
// runner_group and archived from repo files and runner_group from
// defaults.yaml, so any repo or defaults change adds it. Everything else
// (README, Taskfile, .github, docs, forgotten tombstones) affects nothing.
// A deleted repo file is an error unless the same diff adds its tombstone;
// a rename of a repo file is an error (use `github-yaml rename`).
func Affected(nameStatus []string, repos []string, kind string) ([]Stack, error) {
	if kind != "user" && kind != "org" {
		return nil, fmt.Errorf(`changes: kind must be "user" or "org", got %q`, kind)
	}
	type change struct {
		status string // first letter
		paths  []string
	}
	var cs []change
	tombstones := map[string]bool{}
	for _, line := range nameStatus {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 2 {
			fields = strings.Fields(line)
		}
		if len(fields) < 2 {
			return nil, fmt.Errorf("changes: cannot parse diff line %q", line)
		}
		c := change{status: fields[0][:1], paths: fields[1:]}
		if !strings.Contains("AMDRCT", c.status) {
			return nil, fmt.Errorf("changes: unknown status %q in %q", fields[0], line)
		}
		cs = append(cs, c)
		if c.status == "A" {
			if n, ok := fileName(c.paths[0], "forgotten/", ".yaml"); ok {
				tombstones[n] = true
			}
		}
	}

	repoSet := map[string]bool{}
	orgHit, all := false, false
	touchRepo := func(n string) {
		repoSet[n] = true
		if kind == "org" {
			orgHit = true
		}
	}
	touch := func(p string) {
		switch {
		case p == "defaults.yaml":
			all = true
			orgHit = orgHit || kind == "org"
		case p == "github-yaml.yaml", p == "go.mod", p == "go.sum":
			all = true
			orgHit = orgHit || kind == "org"
		case strings.HasPrefix(p, "org/") && strings.HasSuffix(p, ".yaml"):
			orgHit = orgHit || kind == "org"
		case p == "imports/org.json":
			orgHit = orgHit || kind == "org"
		default:
			if n, ok := fileName(p, "repos/", ".yaml"); ok {
				touchRepo(n)
			} else if n, ok := fileName(p, "imports/", ".json"); ok {
				repoSet[n] = true
			}
		}
	}

	for _, c := range cs {
		switch c.status {
		case "D":
			if n, ok := fileName(c.paths[0], "repos/", ".yaml"); ok {
				if !tombstones[n] {
					return nil, fmt.Errorf("changes: %s was deleted; a repository is never deleted: set `archived: true` in the file instead, or run `github-yaml forget` for a repository that left this owner", c.paths[0])
				}
				// The org stack reads archived and runner_group from repo files.
				orgHit = orgHit || kind == "org"
				continue
			}
			if n, ok := fileName(c.paths[0], "imports/", ".json"); ok && tombstones[n] {
				continue // forget removes the import with the repo
			}
			touch(c.paths[0])
		case "R":
			for _, p := range c.paths {
				if _, ok := fileName(p, "repos/", ".yaml"); ok {
					return nil, fmt.Errorf("changes: %s -> %s renames a repository file; use `github-yaml rename --from A --to B` so the Terraform state moves with it", c.paths[0], c.paths[len(c.paths)-1])
				}
			}
			for _, p := range c.paths {
				touch(p)
			}
		default: // A M T C: the new path is the last one
			touch(c.paths[len(c.paths)-1])
		}
	}

	if all {
		for _, r := range repos {
			touchRepo(r)
		}
	}
	names := make([]string, 0, len(repoSet))
	for n := range repoSet {
		names = append(names, n)
	}
	slices.Sort(names)
	out := make([]Stack, 0, len(names)+1)
	for _, n := range names {
		out = append(out, Stack{Kind: "repo", Repo: n})
	}
	if orgHit {
		out = append(out, Stack{Kind: "org"})
	}
	return out, nil
}

// fileName returns the base name of p without ext when p is directly inside dir.
func fileName(p, dir, ext string) (string, bool) {
	rest, ok := strings.CutPrefix(p, dir)
	if !ok || strings.Contains(rest, "/") || !strings.HasSuffix(rest, ext) {
		return "", false
	}
	n := strings.TrimSuffix(path.Base(rest), ext)
	return n, n != ""
}
