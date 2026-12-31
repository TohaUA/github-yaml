package docgen

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestLLMSTxt_Shape: llms.txt follows the llmstxt.org layout: the H1 on
// line 1, the one-line "> " summary on line 3, then exactly the four H2
// sections in order, each holding only "- [title](relative path)" entries
// whose title is the page's H1, and the generated-file provenance comment
// as the last line.
func TestLLMSTxt_Shape(t *testing.T) {
	b, err := renderLLMSTxt(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range llmsShapeProblems(string(b)) {
		t.Error(p)
	}
}

// llmsShapeProblems returns one line per way doc breaks the llms.txt shape.
func llmsShapeProblems(doc string) []string {
	var out []string
	fail := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	lines := strings.Split(strings.TrimSuffix(doc, "\n"), "\n")
	if len(lines) < 5 {
		return []string{fmt.Sprintf("llms.txt has %d lines", len(lines))}
	}
	if last := lines[len(lines)-1]; last != Header(llmsSource) {
		fail("last line = %q, want the generated-file header", last)
	}
	lines = lines[:len(lines)-1]
	if lines[0] != "# github-yaml" {
		fail("line 1 = %q, want the H1 %q", lines[0], "# github-yaml")
	}
	if lines[1] != "" {
		fail("line 2 = %q, want blank", lines[1])
	}
	if !strings.HasPrefix(lines[2], "> ") || len(lines[2]) < 10 {
		fail("line 3 = %q, want a \"> \" summary", lines[2])
	}
	entry := regexp.MustCompile(`^- \[([^\]]+)\]\(([^)]+)\)$`)
	var h2s []string
	entries := 0
	for i, l := range lines[3:] {
		n := i + 4
		switch {
		case l == "":
		case strings.HasPrefix(l, "## "):
			h2s = append(h2s, strings.TrimPrefix(l, "## "))
		case strings.HasPrefix(l, "#"):
			fail("line %d: heading %q, want only the four H2s", n, l)
		default:
			m := entry.FindStringSubmatch(l)
			if m == nil {
				fail("line %d: %q is not a \"- [title](path)\" entry", n, l)
				continue
			}
			if len(h2s) == 0 {
				fail("line %d: entry before the first H2", n)
			}
			entries++
			target := m[2]
			if strings.Contains(target, ":") || strings.HasPrefix(target, "/") || strings.HasPrefix(target, "../") {
				fail("line %d: link %q is not relative", n, target)
				continue
			}
			page, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(target)))
			if err != nil {
				fail("line %d: %v", n, err)
				continue
			}
			if h1, ok := llmsH1(page); !ok || h1 != m[1] {
				fail("line %d: title %q, want the H1 of %s (%q)", n, m[1], target, h1)
			}
		}
	}
	if got, want := strings.Join(h2s, ","), "Reference,Guides,Contributing,Optional"; got != want {
		fail("H2s = %s, want %s", got, want)
	}
	if entries == 0 {
		fail("no entries")
	}
	return out
}

// TestLLMSTxt_ListsThePages: each section holds the pages the llms.txt layout puts there,
// found by glob, so a new reference or maintainer page is listed without
// an edit here.
func TestLLMSTxt_ListsThePages(t *testing.T) {
	b, err := renderLLMSTxt(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	sectionOf := map[string]string{}
	cur := ""
	for _, l := range strings.Split(doc, "\n") {
		if strings.HasPrefix(l, "## ") {
			cur = strings.TrimPrefix(l, "## ")
		}
		if _, p, ok := strings.Cut(l, "]("); ok && strings.HasPrefix(l, "- [") {
			sectionOf[strings.TrimSuffix(p, ")")] = cur
		}
	}
	want := map[string]string{
		"README.md": "Guides", "docs/README.md": "Guides", "docs/ci.md": "Guides", "docs/dependabot.md": "Guides", "docs/upgrading.md": "Guides",
		"AGENTS.md": "Contributing", "CONTRIBUTING.md": "Contributing",
		"ROADMAP.md": "Optional", "SECURITY.md": "Optional", "docs/opentofu-spike.md": "Optional",
	}
	for _, g := range []struct{ glob, section string }{
		{"docs/reference/*.md", "Reference"},
		{"docs/reference/config/*.md", "Reference"},
		{"docs/explanation/*.md", "Guides"},
		{"docs/how-to/*.md", "Guides"},
		{"docs/maintainers/*.md", "Contributing"},
		{"docs/releases/*.md", "Optional"},
	} {
		ms, err := filepath.Glob(filepath.Join(repoRoot, filepath.FromSlash(g.glob)))
		if err != nil || len(ms) == 0 {
			t.Fatalf("%s: %v (%d matches)", g.glob, err, len(ms))
		}
		for _, m := range ms {
			rel, _ := filepath.Rel(repoRoot, m)
			want[filepath.ToSlash(rel)] = g.section
		}
	}
	for p, s := range want {
		if sectionOf[p] != s {
			t.Errorf("%s: in section %q, want %q", p, sectionOf[p], s)
		}
	}
	for p := range sectionOf {
		if _, ok := want[p]; !ok {
			t.Errorf("%s: listed, but not a page the llms.txt layout lists", p)
		}
	}
}

// TestLLMSTxt_ShapeCheckFails: the shape check rejects a planted defect of
// each kind it guards.
func TestLLMSTxt_ShapeCheckFails(t *testing.T) {
	good, err := renderLLMSTxt(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		plant func(string) string
		want  string
	}{
		{"no H1", func(s string) string { return strings.Replace(s, "# github-yaml\n", "github-yaml\n", 1) }, `line 1 = "github-yaml"`},
		{"no provenance", func(s string) string { return strings.TrimSuffix(s, Header(llmsSource)+"\n") }, "last line = "},
		{"extra H2", func(s string) string { return strings.Replace(s, "\n<!--", "\n## Extra\n\n<!--", 1) }, "H2s = Reference,Guides,Contributing,Optional,Extra"},
		{"H3", func(s string) string { return strings.Replace(s, "\n<!--", "\n### Extra\n\n<!--", 1) }, `heading "### Extra"`},
		{"absolute link", func(s string) string {
			return strings.Replace(s, "(README.md)", "(https://example.test/README.md)", 1)
		}, `link "https://example.test/README.md" is not relative`},
		{"wrong title", func(s string) string {
			return strings.Replace(s, "[Roadmap](ROADMAP.md)", "[Plans](ROADMAP.md)", 1)
		}, `title "Plans", want the H1 of ROADMAP.md ("Roadmap")`},
		{"no summary", func(s string) string { return strings.Replace(s, "\n> ", "\n", 1) }, "want a \"> \" summary"},
		{"not an entry", func(s string) string { return strings.Replace(s, "\n<!--", "\nsome prose\n\n<!--", 1) }, `"some prose" is not a "- [title](path)" entry`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bad := c.plant(string(good))
			if bad == string(good) {
				t.Fatal("plant changed nothing")
			}
			got := llmsShapeProblems(bad)
			if len(got) != 1 || !strings.Contains(got[0], c.want) {
				t.Errorf("problems = %q, want exactly one containing %q", got, c.want)
			}
		})
	}
}

func TestLLMSTxt_RenderErrors(t *testing.T) {
	root := t.TempDir()
	if _, err := renderLLMSTxt(root); err == nil || !strings.Contains(err.Error(), "README.md") {
		t.Errorf("empty root: err = %v, want one naming README.md", err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("no heading\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := llmsEntry(root, "README.md"); err == nil || !strings.Contains(err.Error(), "no H1") {
		t.Errorf("README without H1: err = %v, want \"no H1\"", err)
	}
}
