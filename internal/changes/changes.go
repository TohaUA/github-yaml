// Package changes maps a git diff of a config repository to the Terraform
// stacks it affects.
package changes

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"gopkg.in/yaml.v3"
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
// Rules: repos/<r>.yaml affects <r>; defaults.yaml, github-yaml.yaml, go.mod
// and go.sum affect every repo; org/*.yaml affects the org, and for an org
// config org/org.yaml also affects every repo (repo stacks read its
// settings.members_can_fork_private_repositories), as does
// org/custom-properties.yaml (repo stacks read each property's value_type).
// For an org config
// the org stack also reads runner_group and archived from repo files and
// runner_group from defaults.yaml, so any repo or defaults change adds it.
// Everything else (README, Taskfile, .github, docs, forgotten tombstones,
// rename markers, and an imports/ path: import IDs are resolved at plan time,
// never committed) affects nothing.
//
// dependabot/<r>.yaml (a direct child, added, modified or deleted) affects
// <r> only, never the org stack, and only when <r> is a repository: one of
// repos or a repo file the diff adds. So an override renamed or forgotten
// with its repository, or one naming no repository, adds no stack without a
// repo file.
// A deleted repo file is an error unless the same diff adds its tombstone.
//
// A rename of a repo file (R* repos/a.yaml repos/b.yaml, or D repos/a.yaml
// with A repos/b.yaml) is accepted only when the same diff adds (or updates)
// the marker renamed/a.yaml that `github-yaml rename` writes, and the
// marker's `to` is b: it affects b only (plus the org for an org config).
// Without the marker a rename is an error (use `github-yaml rename`, which moves the
// state). readFile returns a marker's content as of the diff's new side
// (`git show HEAD:<path>`); it is called only for renamed/*.yaml in the diff.
func Affected(nameStatus []string, repos []string, kind string, readFile func(path string) ([]byte, error)) ([]Stack, error) {
	if kind != "user" && kind != "org" {
		return nil, fmt.Errorf(`changes: kind must be "user" or "org", got %q`, kind)
	}
	type change struct {
		status string // first letter
		paths  []string
	}
	var cs []change
	tombstones := map[string]bool{}
	renamed := map[string]string{} // renamed/<from>.yaml in the diff: from -> to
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
		if c.status == "A" || c.status == "M" {
			if n, ok := fileName(c.paths[len(c.paths)-1], "renamed/", ".yaml"); ok {
				to, err := markerTarget(c.paths[len(c.paths)-1], readFile)
				if err != nil {
					return nil, err
				}
				renamed[n] = to
			}
		}
	}
	// added lists the repo files the diff adds (the new side of D + A).
	added := map[string]bool{}
	for _, c := range cs {
		if c.status == "A" {
			if n, ok := fileName(c.paths[0], "repos/", ".yaml"); ok {
				added[n] = true
			}
		}
	}
	// known lists the repositories after the diff: an override names a stack
	// only when its repo file exists.
	known := map[string]bool{}
	for _, n := range repos {
		known[n] = true
	}
	for n := range added {
		known[n] = true
	}
	// moved reports a rename from -> to that the diff's marker records.
	moved := func(from, to string) bool { t, ok := renamed[from]; return ok && t == to }
	// renamedAway reports a deleted repos/<from>.yaml whose marker points at
	// a repo file the same diff adds.
	renamedAway := func(from string) bool { t, ok := renamed[from]; return ok && added[t] }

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
		case p == "dependabot-policy.yaml", p == "defaults.yaml":
			all = true
			orgHit = orgHit || kind == "org"
		case p == "github-yaml.yaml", p == "go.mod", p == "go.sum":
			all = true
			orgHit = orgHit || kind == "org"
		case p == "org/org.yaml", p == "org/custom-properties.yaml":
			// Repo stacks read settings.members_can_fork_private_repositories
			// and each custom property's value_type.
			all = all || kind == "org"
			orgHit = orgHit || kind == "org"
		case strings.HasPrefix(p, "org/") && strings.HasSuffix(p, ".yaml"):
			orgHit = orgHit || kind == "org"
		default:
			if n, ok := fileName(p, "repos/", ".yaml"); ok {
				touchRepo(n)
			} else if n, ok := fileName(p, "dependabot/", ".yaml"); ok && known[n] {
				// Not touchRepo: the org stack reads no override.
				repoSet[n] = true
			}
		}
	}

	for _, c := range cs {
		switch c.status {
		case "D":
			if n, ok := fileName(c.paths[0], "repos/", ".yaml"); ok {
				if renamedAway(n) {
					continue // the added repos/<to>.yaml is the stack
				}
				if !tombstones[n] {
					return nil, fmt.Errorf("changes: %s was deleted; a repository is never deleted: set `archived: true` in the file instead, or run `github-yaml forget` for a repository that left this owner", c.paths[0])
				}
				// The org stack reads archived and runner_group from repo files.
				orgHit = orgHit || kind == "org"
				continue
			}
			touch(c.paths[0])
		case "R":
			from, to := c.paths[0], c.paths[len(c.paths)-1]
			fr, fok := fileName(from, "repos/", ".yaml")
			tr, tok := fileName(to, "repos/", ".yaml")
			if fok || tok {
				if !fok || !tok || !moved(fr, tr) {
					return nil, fmt.Errorf("changes: %s -> %s renames a repository file; use `github-yaml rename --from A --to B` so the Terraform state moves with it (it also writes the renamed/ marker this check needs)", from, to)
				}
				touchRepo(tr)
				continue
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

// markerTarget reads renamed/<from>.yaml and returns its `to`, a valid
// repository name.
func markerTarget(p string, readFile func(string) ([]byte, error)) (string, error) {
	if readFile == nil {
		return "", fmt.Errorf("changes: %s: no reader for rename markers", p)
	}
	b, err := readFile(p)
	if err != nil {
		return "", fmt.Errorf("changes: rename marker %s: %w", p, err)
	}
	var m struct {
		To string `yaml:"to"`
	}
	if err := yaml.Unmarshal(b, &m); err != nil {
		return "", fmt.Errorf("changes: rename marker %s: %w", p, err)
	}
	if m.To == "" {
		return "", fmt.Errorf("changes: rename marker %s has no `to`", p)
	}
	if err := config.ValidRepoName(m.To); err != nil {
		return "", fmt.Errorf("changes: rename marker %s: %w", p, err)
	}
	return m.To, nil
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
