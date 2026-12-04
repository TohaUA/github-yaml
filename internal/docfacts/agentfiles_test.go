package docfacts

// The contributor skills under .claude/skills follow the portable skill
// format and the engine's rules for them, and the agent files keep their
// size budgets.

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// agentSkillNames are the engine's contributor skills. Each one is also
// registered in internal/docgen/page_skills.go, which fills its never block.
var agentSkillNames = []string{
	"adding-a-github-yaml-repository-setting",
	"changing-github-yaml-engine-workflows",
	"preparing-a-github-yaml-release",
}

var (
	// agentNameRe is the portable skill name: lowercase words joined by
	// single hyphens.
	agentNameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	// agentNeverRe is the never GEN block's BEGIN marker.
	agentNeverRe = regexp.MustCompile(`(?m)^<!-- BEGIN GEN:never -->$`)
	// agentKeys are the portable frontmatter fields.
	agentKeys = map[string]bool{
		"name": true, "description": true, "license": true,
		"compatibility": true, "metadata": true, "allowed-tools": true,
	}
	// agentTools are the only tools a contributor skill pre-approves: reading
	// and git inspection, nothing that writes, commits or pushes.
	agentTools = map[string]bool{
		"Read": true, "Grep": true, "Glob": true,
		"Bash(git status *)": true, "Bash(git diff *)": true,
		"Bash(git log *)": true, "Bash(git show *)": true,
	}
)

// agentSkillFindings checks the skill file at rel (slash-separated, relative
// to the root that exists answers for, ending in <dir>/SKILL.md) and returns
// one "rel: reason" per broken rule. exists reports whether a
// root-relative path exists.
func agentSkillFindings(rel, doc string, exists func(string) bool) []string {
	var out []string
	fail := func(format string, a ...any) {
		out = append(out, rel+": "+fmt.Sprintf(format, a...))
	}
	skillDir := path.Dir(rel)
	dir := path.Base(skillDir)

	lines := strings.Split(doc, "\n")
	end := -1
	if len(lines) > 0 && lines[0] == "---" {
		for i := 1; i < len(lines); i++ {
			if lines[i] == "---" {
				end = i
				break
			}
		}
	}
	if end < 0 {
		fail("no frontmatter: line 1 is not ---, or no closing ---")
		return out
	}

	var fm yaml.Node
	if err := yaml.Unmarshal([]byte(strings.Join(lines[1:end], "\n")), &fm); err != nil {
		fail("frontmatter: %v", err)
		return out
	}
	if len(fm.Content) != 1 || fm.Content[0].Kind != yaml.MappingNode {
		fail("frontmatter is not a mapping")
		return out
	}
	m := fm.Content[0]
	seen := map[string]bool{}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i].Value, m.Content[i+1]
		seen[k] = true
		switch {
		case !agentKeys[k]:
			fail("frontmatter key %q is not a skill field", k)
		case k == "name":
			switch {
			case utf8.RuneCountInString(v.Value) > 64:
				fail("name %q is longer than 64 characters", v.Value)
			case !agentNameRe.MatchString(v.Value):
				fail("name %q is not lowercase words joined by hyphens", v.Value)
			case v.Value != dir:
				fail("name %q does not equal the directory %q", v.Value, dir)
			}
		case k == "description":
			if n := utf8.RuneCountInString(strings.TrimSpace(v.Value)); n < 1 || n > 1024 {
				fail("description has %d characters, want 1 to 1024", n)
			}
		case k == "allowed-tools":
			if v.Kind != yaml.SequenceNode {
				fail("allowed-tools is not a YAML list")
				continue
			}
			for _, t := range v.Content {
				if !agentTools[t.Value] {
					fail("allowed-tools entry %q is not allowed", t.Value)
				}
			}
		}
	}
	for _, k := range []string{"name", "description"} {
		if !seen[k] {
			fail("frontmatter has no %s", k)
		}
	}

	body := strings.Join(lines[end+1:], "\n")
	if n := len(strings.Split(strings.TrimSuffix(body, "\n"), "\n")); n >= 500 {
		fail("body has %d lines, want fewer than 500", n)
	}
	if !agentNeverRe.MatchString(body) {
		fail("no never GEN block")
	}

	owner := false
	for _, l := range mdLinks(rel, body) {
		p, _, _ := strings.Cut(l.Target, "#")
		p, _, _ = strings.Cut(p, "?")
		if p == "" {
			continue
		}
		target := path.Join(skillDir, p)
		if strings.HasPrefix(p, "/") {
			target = path.Clean(strings.TrimLeft(p, "/"))
		}
		switch {
		case target == ".." || strings.HasPrefix(target, "../"):
			fail("link %s leaves the repository", l.Target)
		case strings.HasPrefix(target, skillDir+"/") && strings.Count(strings.TrimPrefix(target, skillDir+"/"), "/") > 1:
			fail("link %s is more than one directory below the skill", l.Target)
		case !exists(target):
			fail("link %s: no such file", l.Target)
		case strings.HasPrefix(target, "docs/"):
			owner = true
		}
	}
	if !owner {
		fail("no link to an owner page under docs/")
	}
	return out
}

// agentExists answers for paths relative to root.
func agentExists(root string) func(string) bool {
	return func(rel string) bool {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		return err == nil
	}
}

// TestAgentFiles_SkillRules: every skill under .claude/skills keeps the
// rules, and the engine's skills are all there.
func TestAgentFiles_SkillRules(t *testing.T) {
	root := filepath.Join("..", "..")
	files, err := filepath.Glob(filepath.Join(root, ".claude", "skills", "*", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range files {
		rel, err := filepath.Rel(root, f)
		if err != nil {
			t.Fatal(err)
		}
		rel = filepath.ToSlash(rel)
		got[path.Base(path.Dir(rel))] = true
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, finding := range agentSkillFindings(rel, string(b), agentExists(root)) {
			t.Error(finding)
		}
	}
	for _, n := range agentSkillNames {
		if !got[n] {
			t.Errorf(".claude/skills/%s/SKILL.md is missing", n)
		}
	}
}

// TestAgentFiles_FixturesFailAsPlanted: each planted skill under
// testdata/agentfiles gives exactly its one finding.
func TestAgentFiles_FixturesFailAsPlanted(t *testing.T) {
	root := filepath.Join("testdata", "agentfiles")
	want := map[string][]string{
		"bad-name-dir":         {`bad-name-dir/SKILL.md: name "other-name" does not equal the directory "bad-name-dir"`},
		"bad-field":            {`bad-field/SKILL.md: frontmatter key "version" is not a skill field`},
		"bad-tool":             {`bad-tool/SKILL.md: allowed-tools entry "Bash(git push *)" is not allowed`},
		"bad-long-description": {`bad-long-description/SKILL.md: description has 1025 characters, want 1 to 1024`},
		"bad-no-never":         {`bad-no-never/SKILL.md: no never GEN block`},
	}
	dirs, err := filepath.Glob(filepath.Join(root, "bad-*"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range dirs {
		names = append(names, filepath.Base(d))
	}
	var wantNames []string
	for n := range want {
		wantNames = append(wantNames, n)
	}
	sort.Strings(wantNames)
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("fixtures = %v, want %v", names, wantNames)
	}
	for _, n := range names {
		rel := n + "/SKILL.md"
		b, err := os.ReadFile(filepath.Join(root, n, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		if got := agentSkillFindings(rel, string(b), agentExists(root)); !reflect.DeepEqual(got, want[n]) {
			t.Errorf("%s: findings =\n%q\nwant\n%q", n, got, want[n])
		}
	}
}

// TestAgentFiles_RulesFailInMemory: the rules without an on-disk fixture,
// each planted in an otherwise valid skill.
func TestAgentFiles_RulesFailInMemory(t *testing.T) {
	const (
		rel   = ".claude/skills/good/SKILL.md"
		front = "---\nname: good\ndescription: A skill.\nallowed-tools:\n  - Read\n---\n"
		body  = "[owner](../../../docs/ci.md)\n\n<!-- BEGIN GEN:never -->\n<!-- END GEN -->\n"
	)
	exists := func(p string) bool {
		return p == ".claude/skills/good/ref/a.md" || p == ".claude/skills/good/ref/deep/a.md" || agentExists(filepath.Join("..", ".."))(p)
	}
	long := strings.Repeat("a", 65)
	for _, tc := range []struct {
		name, rel, doc string
		want           []string
	}{
		{"valid", rel, front + body, nil},
		{"valid one level down", rel, front + "[a](ref/a.md)\n" + body, nil},
		{"no frontmatter", rel, "# Good\n" + front + body, []string{rel + ": no frontmatter: line 1 is not ---, or no closing ---"}},
		{"unclosed frontmatter", rel, "---\nname: good\n", []string{rel + ": no frontmatter: line 1 is not ---, or no closing ---"}},
		{"name pattern", ".claude/skills/Good_Skill/SKILL.md",
			strings.Replace(front, "name: good", "name: Good_Skill", 1) + body,
			[]string{`.claude/skills/Good_Skill/SKILL.md: name "Good_Skill" is not lowercase words joined by hyphens`}},
		{"name too long", ".claude/skills/" + long + "/SKILL.md",
			strings.Replace(front, "name: good", "name: "+long, 1) + body,
			[]string{".claude/skills/" + long + `/SKILL.md: name "` + long + `" is longer than 64 characters`}},
		{"no name", rel, strings.Replace(front, "name: good\n", "", 1) + body, []string{rel + ": frontmatter has no name"}},
		{"empty description", rel, strings.Replace(front, "A skill.", `""`, 1) + body, []string{rel + ": description has 0 characters, want 1 to 1024"}},
		{"tools as a string", rel, strings.Replace(front, "allowed-tools:\n  - Read", "allowed-tools: Read Grep", 1) + body, []string{rel + ": allowed-tools is not a YAML list"}},
		{"body too long", rel, front + strings.Repeat("x\n", 500) + body, []string{rel + ": body has 504 lines, want fewer than 500"}},
		{"deep link", rel, front + "[a](ref/deep/a.md)\n" + body, []string{rel + ": link ref/deep/a.md is more than one directory below the skill"}},
		{"missing link", rel, front + "[a](../../../docs/missing.md)\n" + body, []string{rel + ": link ../../../docs/missing.md: no such file"}},
		{"link leaves the repo", rel, front + "[a](../../../../x.md)\n" + body, []string{rel + ": link ../../../../x.md leaves the repository"}},
		{"no owner page", rel, front + strings.Replace(body, "[owner](../../../docs/ci.md)", "", 1), []string{rel + ": no link to an owner page under docs/"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentSkillFindings(tc.rel, tc.doc, exists); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("findings =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// agentBudgetFindings checks the size budgets of CLAUDE.md and AGENTS.md:
// CLAUDE.md under 200 lines with @AGENTS.md on line 1, AGENTS.md at most
// 1,000 words.
func agentBudgetFindings(claude, agents string) []string {
	var out []string
	lines := strings.Split(strings.TrimSuffix(claude, "\n"), "\n")
	if lines[0] != "@AGENTS.md" {
		out = append(out, "CLAUDE.md: line 1 is not @AGENTS.md")
	}
	if len(lines) >= 200 {
		out = append(out, fmt.Sprintf("CLAUDE.md: %d lines, want fewer than 200", len(lines)))
	}
	if n := len(strings.Fields(agents)); n > 1000 {
		out = append(out, fmt.Sprintf("AGENTS.md: %d words, want at most 1000", n))
	}
	return out
}

// TestAgentFiles_Budgets: CLAUDE.md and AGENTS.md stay within budget, and
// the check fails on each planted breach.
func TestAgentFiles_Budgets(t *testing.T) {
	root := filepath.Join("..", "..")
	claude, err := os.ReadFile(filepath.Join(root, "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	agents, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range agentBudgetFindings(string(claude), string(agents)) {
		t.Error(f)
	}

	planted := agentBudgetFindings("# Claude\n"+strings.Repeat("x\n", 199), strings.Repeat("w ", 1001))
	want := []string{
		"CLAUDE.md: line 1 is not @AGENTS.md",
		"CLAUDE.md: 200 lines, want fewer than 200",
		"AGENTS.md: 1001 words, want at most 1000",
	}
	if !reflect.DeepEqual(planted, want) {
		t.Errorf("planted budgets: findings =\n%q\nwant\n%q", planted, want)
	}
	if got := agentBudgetFindings("@AGENTS.md\n"+strings.Repeat("x\n", 198), strings.Repeat("w ", 1000)); got != nil {
		t.Errorf("at the limits: findings = %q, want none", got)
	}
}
