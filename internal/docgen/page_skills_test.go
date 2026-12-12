package docgen

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestSkills_EveryOneRegistered: every skill on disk is registered, so its
// never block is generated; a planted unregistered skill is reported.
func TestSkills_EveryOneRegistered(t *testing.T) {
	got, err := skillsUnregistered(repoRoot, skillNames)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("skills not in skillNames (page_skills.go): %v", got)
	}

	dir := t.TempDir()
	for _, n := range []string{"known", "planted"} {
		p := filepath.Join(dir, ".claude", "skills", n, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, ".claude", "skills", "no-skill-file"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err = skillsUnregistered(dir, []string{"known"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"planted"}; !reflect.DeepEqual(got, want) {
		t.Errorf("planted: skillsUnregistered = %v, want %v", got, want)
	}
}

// TestSkills_NeverBlockEqualsAgents: each skill's never block is the one in
// AGENTS.md.
func TestSkills_NeverBlockEqualsAgents(t *testing.T) {
	gen, err := Generate(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	want, ok := genBlock(string(gen["AGENTS.md"]), "never")
	if !ok || strings.TrimSpace(want) == "" {
		t.Fatal("AGENTS.md has no filled never GEN block")
	}
	for _, n := range skillNames {
		if got, ok := genBlock(string(gen[skillPath(n)]), "never"); !ok || got != want {
			t.Errorf("%s: never block = %q, want the AGENTS.md block", skillPath(n), got)
		}
	}
}
