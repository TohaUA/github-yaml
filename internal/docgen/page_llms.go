package docgen

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// llms.txt (llmstxt.org) lists the engine's pages for LLM readers. Its
// source is the page list below (docs/README.md is the index for people);
// each entry's text is the page's H1, and the summary is the README's first
// prose paragraph.
const llmsSource = "internal/docgen/page_llms.go, the listed pages' H1s and the README's first paragraph"

func init() {
	// llmstxt.org puts the H1 on line 1, so the provenance line comes last.
	register(Page{Path: "llms.txt", Source: llmsSource, HeaderLast: true, Render: renderLLMSTxt})
}

// llmsSections are the llms.txt H2 sections in order. A pattern containing
// * is a glob over the repository; its matches are listed in path order and
// a glob matching nothing is an error. Paths in llmsGuideSkip are left out
// of the docs/*.md glob because Optional lists them.
var llmsSections = []struct {
	Name     string
	Patterns []string
}{
	{"Reference", []string{"docs/reference/*.md", "docs/reference/config/*.md"}},
	{"Guides", []string{"README.md", "docs/*.md", "docs/explanation/*.md", "docs/how-to/*.md"}},
	{"Contributing", []string{"AGENTS.md", "CONTRIBUTING.md", "docs/maintainers/*.md"}},
	{"Optional", []string{"ROADMAP.md", "SECURITY.md", "docs/releases/*.md", "docs/opentofu-spike.md"}},
}

var llmsGuideSkip = map[string]bool{"docs/opentofu-spike.md": true}

func renderLLMSTxt(root string) ([]byte, error) {
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		return nil, err
	}
	summary, err := llmsSummary(readme)
	if err != nil {
		return nil, fmt.Errorf("README.md: %w", err)
	}
	var b strings.Builder
	b.WriteString("# github-yaml\n\n> " + summary + "\n")
	for _, s := range llmsSections {
		fmt.Fprintf(&b, "\n## %s\n\n", s.Name)
		for _, pat := range s.Patterns {
			paths := []string{pat}
			if strings.Contains(pat, "*") {
				ms, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pat)))
				if err != nil {
					return nil, err
				}
				if len(ms) == 0 {
					return nil, fmt.Errorf("%s: matches no page", pat)
				}
				paths = paths[:0]
				for _, m := range ms {
					rel, err := filepath.Rel(root, m)
					if err != nil {
						return nil, err
					}
					rel = filepath.ToSlash(rel)
					if s.Name == "Guides" && llmsGuideSkip[rel] {
						continue
					}
					paths = append(paths, rel)
				}
				sort.Strings(paths)
			}
			for _, p := range paths {
				e, err := llmsEntry(root, p)
				if err != nil {
					return nil, err
				}
				b.WriteString(e + "\n")
			}
		}
	}
	b.WriteString("\n" + Header(llmsSource) + "\n")
	return []byte(b.String()), nil
}

// llmsEntry is the "- [H1](path)" line of the page at the slash path p.
func llmsEntry(root, p string) (string, error) {
	if path.Clean(p) != p || path.IsAbs(p) || strings.HasPrefix(p, "../") {
		return "", fmt.Errorf("%q: not a clean relative path", p)
	}
	doc, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
	if err != nil {
		return "", err
	}
	h1, ok := llmsH1(doc)
	if !ok {
		return "", fmt.Errorf("%s: no H1", p)
	}
	if strings.ContainsAny(h1, "[]") {
		return "", fmt.Errorf("%s: H1 %q has a bracket, which would break the link text", p, h1)
	}
	return "- [" + h1 + "](" + p + ")", nil
}

// llmsH1 returns the text of the first "# " heading outside fenced code.
func llmsH1(doc []byte) (string, bool) {
	fence := ""
	for _, l := range strings.Split(string(doc), "\n") {
		t := strings.TrimSpace(l)
		if fence != "" {
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fence = t[:3]
			continue
		}
		if strings.HasPrefix(l, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(l, "# ")), true
		}
	}
	return "", false
}

// llmsSummary returns the README's first prose paragraph after its H1 as
// one line: paragraphs that are badges, HTML or headings are skipped.
func llmsSummary(readme []byte) (string, error) {
	_, body, ok := bytes.Cut(readme, []byte("\n"))
	if !ok || !bytes.HasPrefix(readme, []byte("# ")) {
		return "", fmt.Errorf("does not start with an H1")
	}
	for _, para := range strings.Split(string(body), "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" || strings.HasPrefix(para, "[![") || strings.HasPrefix(para, "<") {
			continue
		}
		if strings.HasPrefix(para, "#") || strings.HasPrefix(para, "```") {
			break
		}
		return strings.Join(strings.Fields(para), " "), nil
	}
	return "", fmt.Errorf("no prose paragraph before the first section")
}
