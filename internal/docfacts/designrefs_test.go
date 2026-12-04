package docfacts

// Code and workflow comments cite public docs, never the private design
// document: no section sign anywhere in the tree, and every docs path a
// non-Markdown file names exists, with its anchor.

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// designrefSign is the section sign (U+00A7), built from its code point so
// this file does not contain it.
var designrefSign = string(rune(0xa7))

// designrefLinkRe matches a repo-root docs path, group 1. The path must start
// at a boundary: a match that continues a longer path or token (such as
// example/docs/x.md, or the Go string "A\tdocs/x.md", a config repo path in a
// test table) is another tree's path, not an engine doc.
var designrefLinkRe = regexp.MustCompile(`(?:^|[^\w./-])((?:docs/[\w./-]+\.md|CONTRIBUTING\.md|scripts/[\w.-]+\.sh)(?:#[\w-]+)?)`)

// designrefFiles returns every regular file under root, slash-separated,
// relative to root and sorted, minus .git, compat/, every testdata/
// directory and tofu's .terraform/ caches.
func designrefFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch {
			case d.Name() == ".git", d.Name() == "testdata", d.Name() == ".terraform", rel == "compat":
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// designrefSigns returns one "file:line: <sign>: private design citation"
// per line of files (read from dir) that holds a section sign.
func designrefSigns(dir string, files []string) []string {
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil {
			out = append(out, fmt.Sprintf("%s:0: %v", f, err))
			continue
		}
		if !bytes.Contains(b, []byte(designrefSign)) {
			continue
		}
		for i, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, designrefSign) {
				out = append(out, fmt.Sprintf("%s:%d: %s: private design citation", f, i+1, designrefSign))
			}
		}
	}
	return out
}

// designrefLinks checks every docs path named in the non-Markdown files of
// files (read from dir): the path, relative to root, must exist, and an
// anchor must be a heading of that Markdown file (mdSlugs). It returns one
// "file:line: target: reason" per path that does not resolve.
func designrefLinks(root, dir string, files []string) []string {
	slugs := map[string]map[string]bool{}
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f, ".md") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil {
			out = append(out, fmt.Sprintf("%s:0: %v", f, err))
			continue
		}
		for i, l := range strings.Split(string(b), "\n") {
			for _, m := range designrefLinkRe.FindAllStringSubmatch(l, -1) {
				target := m[1]
				fail := func(reason string) {
					out = append(out, fmt.Sprintf("%s:%d: %s: %s", f, i+1, target, reason))
				}
				p, anchor, _ := strings.Cut(target, "#")
				full := filepath.Join(root, filepath.FromSlash(p))
				if _, err := os.Stat(full); err != nil {
					fail("no such file")
					continue
				}
				if anchor == "" || !strings.HasSuffix(p, ".md") {
					continue
				}
				s, ok := slugs[p]
				if !ok {
					doc, err := os.ReadFile(full)
					if err != nil {
						fail(err.Error())
						continue
					}
					s = mdSlugs(string(doc))
					slugs[p] = s
				}
				if !s[anchor] {
					fail("no such anchor")
				}
			}
		}
	}
	return out
}

// TestNoPrivateDesignCitations: no file of the tree cites a design section.
// The design document is private; a comment links a public page that states
// the rule, or states it itself.
func TestNoPrivateDesignCitations(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, f := range designrefSigns(root, designrefFiles(t, root)) {
		t.Error(f)
	}
}

// TestCodeDocLinksResolve: every docs/*.md, CONTRIBUTING.md or scripts/*.sh
// path a non-Markdown file names exists, and its #anchor is a heading there,
// so moving or renaming a heading cannot silently break a code comment.
func TestCodeDocLinksResolve(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, f := range designrefLinks(root, root, designrefFiles(t, root)) {
		t.Error(f)
	}
}

// TestDesignRefs_FixturesFailAsPlanted: both checks can fail. bad.txt plants
// one section sign and one dangling anchor; good.txt holds resolving links
// of every kind the pattern matches.
func TestDesignRefs_FixturesFailAsPlanted(t *testing.T) {
	root := filepath.Join("..", "..")
	dir := filepath.Join("testdata", "designrefs")
	files := []string{"bad.txt", "good.txt"}
	got := append(designrefSigns(dir, files), designrefLinks(root, dir, files)...)
	want := []string{
		"bad.txt:1: " + designrefSign + ": private design citation",
		// Split so this file does not name the dangling anchor itself.
		"bad.txt:2: docs/ci.md" + "#no-such-anchor: no such anchor",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("findings:\n got %q\nwant %q", got, want)
	}
}
