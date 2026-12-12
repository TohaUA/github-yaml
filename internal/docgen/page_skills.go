package docgen

import (
	"path"
	"path/filepath"
	"slices"
)

// skillNames are the engine's contributor skills under .claude/skills. Each
// SKILL.md carries the never GEN block of AGENTS.md, rendered from the same
// neverRules. TestSkills_EveryOneRegistered fails on a skill directory that
// is not listed here.
var skillNames = []string{
	"adding-a-github-yaml-repository-setting",
	"changing-github-yaml-engine-workflows",
	"preparing-a-github-yaml-release",
}

func init() {
	for _, n := range skillNames {
		registerBlocks(Blocks{Path: skillPath(n), Render: func(string) (map[string]string, error) {
			return map[string]string{"never": neverBlock()}, nil
		}})
	}
}

// skillPath is the repository-relative path of skill name's SKILL.md.
func skillPath(name string) string { return path.Join(".claude", "skills", name, "SKILL.md") }

// skillsUnregistered returns, sorted, the skills under root/.claude/skills
// that have a SKILL.md and are not in names.
func skillsUnregistered(root string, names []string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(root, ".claude", "skills", "*", "SKILL.md"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range files {
		if n := filepath.Base(filepath.Dir(f)); !slices.Contains(names, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out, nil
}
