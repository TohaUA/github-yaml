package docfacts

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// docsPages returns the Markdown pages under docs/, tracked or new, that git
// does not ignore (a checkout may hold ignored working notes there).
func docsPages(t *testing.T) []string {
	t.Helper()
	cmd := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard", "--", "docs/*.md")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	return strings.Fields(string(out))
}

// docsUnlisted returns the pages an index does not link. link is the page's
// target as that index writes it.
func docsUnlisted(index string, pages []string, link func(page string) string) []string {
	var out []string
	for _, p := range pages {
		l := link(p)
		if !strings.Contains(index, "]("+l+")") && !strings.Contains(index, "]("+l+"#") {
			out = append(out, p)
		}
	}
	return out
}

// TestDocsIndex_ListsEveryPage: docs/README.md links every page under docs/
// but the release notes (the releases page and docs/upgrading.md lead to
// those), and llms.txt lists every page. A page in a new directory is
// otherwise left out of both without a sign.
func TestDocsIndex_ListsEveryPage(t *testing.T) {
	pages := docsPages(t)
	if len(pages) < 20 {
		t.Fatalf("found %d pages under docs/: %q", len(pages), pages)
	}
	var indexed []string
	for _, p := range pages {
		if p != "docs/README.md" && !strings.HasPrefix(p, "docs/releases/") {
			indexed = append(indexed, p)
		}
	}
	for _, p := range docsUnlisted(engineRead(t, "docs/README.md"), indexed, func(p string) string { return strings.TrimPrefix(p, "docs/") }) {
		t.Errorf("docs/README.md does not link %s", p)
	}
	for _, p := range docsUnlisted(engineRead(t, "llms.txt"), pages, func(p string) string { return p }) {
		t.Errorf("llms.txt does not list %s: add its directory to llmsSections (internal/docgen/page_llms.go)", p)
	}
}

func TestDocsUnlisted(t *testing.T) {
	got := docsUnlisted("[a](a.md) [b](b.md#x) c.md", []string{"a.md", "b.md", "c.md"}, func(p string) string { return p })
	if len(got) != 1 || got[0] != "c.md" {
		t.Fatalf("unlisted %q, want c.md: a bare name is no link", got)
	}
}
