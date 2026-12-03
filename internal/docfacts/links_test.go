package docfacts

// Relative links and anchors in the engine's Markdown, and in the rendered
// config README of each golden variant, resolve.

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"
)

// mdFenceLines reports, for each line of doc, whether it is part of a fenced
// code block (the fence lines included). A fence opens with three or more
// backticks or tildes, indented by up to three spaces (or more, inside list
// items), and closes with a run of the same character at least as long.
func mdFenceLines(lines []string) []bool {
	in := make([]bool, len(lines))
	var fence string
	for i, l := range lines {
		t := strings.TrimLeft(l, " \t")
		if fence == "" {
			for _, c := range []string{"`", "~"} {
				if n := len(t) - len(strings.TrimLeft(t, c)); n >= 3 {
					// A backtick fence's info string may not contain a backtick.
					if c == "`" && strings.Contains(t[n:], "`") {
						continue
					}
					fence = strings.Repeat(c, n)
				}
			}
			in[i] = fence != ""
			continue
		}
		in[i] = true
		c := fence[:1]
		if n := len(t) - len(strings.TrimLeft(t, c)); n >= len(fence) && strings.TrimSpace(t[n:]) == "" {
			fence = ""
		}
	}
	return in
}

var (
	mdHeadingRe   = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?[ \t]*$`)
	mdClosingRe   = regexp.MustCompile(`(?:^|[ \t]+)#+$`)
	mdInlineRe    = regexp.MustCompile(`!?\[[^\]]*\]\(([^()]*)\)`)
	mdHeadLinkRe  = regexp.MustCompile(`!?\[([^\]]*)\]\([^()]*\)`)
	mdRefDefRe    = regexp.MustCompile(`^ {0,3}\[[^\]]+\]:[ \t]*(\S+)`)
	mdHTMLTagRe   = regexp.MustCompile(`</?[A-Za-z][^>]*>`)
	mdSchemeRe    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
	mdTitleTailRe = regexp.MustCompile(`[ \t]+(?:"[^"]*"|'[^']*')[ \t]*$`)
)

// mdStripCode removes inline code spans (a run of n backticks up to the next
// run of exactly n) from one line.
func mdStripCode(l string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(l, '`')
		if i < 0 {
			b.WriteString(l)
			return b.String()
		}
		n := i
		for n < len(l) && l[n] == '`' {
			n++
		}
		run := l[i:n]
		rest := l[n:]
		closed := -1
		for j := 0; j < len(rest); {
			k := strings.Index(rest[j:], run)
			if k < 0 {
				break
			}
			k += j
			e := k + len(run)
			if e < len(rest) && rest[e] == '`' {
				for e < len(rest) && rest[e] == '`' {
					e++
				}
				j = e
				continue
			}
			closed = k
			break
		}
		if closed < 0 {
			// An unclosed run is literal text.
			b.WriteString(l[:n])
			l = rest
			continue
		}
		b.WriteString(l[:i])
		b.WriteString(" ")
		l = rest[closed+len(run):]
	}
}

// mdSlug turns heading text into its GitHub anchor: code-span backticks,
// link targets, emphasis asterisks and HTML tags are dropped as rendering
// drops them; then the text is lowercased, every character other than a
// letter, digit, mark, space, - or _ is dropped, and each space becomes -.
// Underscores are kept, so a heading using _emphasis_ gets a wrong anchor;
// no engine heading does.
func mdSlug(text string) string {
	text = mdHeadLinkRe.ReplaceAllString(text, "$1")
	text = mdHTMLTagRe.ReplaceAllString(text, "")
	text = strings.NewReplacer("`", "", "*", "").Replace(text)
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(text)) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// mdSlugs returns the GitHub anchors of the ATX headings of doc, outside
// fenced code. A repeated anchor gets -1, -2, … as github-slugger does.
func mdSlugs(doc string) map[string]bool {
	lines := strings.Split(doc, "\n")
	fenced := mdFenceLines(lines)
	seen := map[string]bool{}
	count := map[string]int{}
	for i, l := range lines {
		if fenced[i] {
			continue
		}
		m := mdHeadingRe.FindStringSubmatch(strings.TrimRight(l, "\r"))
		if m == nil {
			continue
		}
		base := mdSlug(mdClosingRe.ReplaceAllString(m[2], ""))
		s := base
		for seen[s] {
			count[base]++
			s = fmt.Sprintf("%s-%d", base, count[base])
		}
		seen[s] = true
	}
	return seen
}

// mdLink is one link target found in a Markdown file.
type mdLink struct {
	File   string
	Line   int
	Target string
}

// mdLinks returns the targets of the inline links, images and reference
// definitions of doc, in order. Fenced code, inline code and absolute URLs
// (any target with a scheme:) are skipped.
func mdLinks(file, doc string) []mdLink {
	lines := strings.Split(doc, "\n")
	fenced := mdFenceLines(lines)
	var out []mdLink
	for i, l := range lines {
		if fenced[i] {
			continue
		}
		l = mdStripCode(strings.TrimRight(l, "\r"))
		var targets []string
		if m := mdRefDefRe.FindStringSubmatch(l); m != nil {
			targets = append(targets, strings.Trim(m[1], "<>"))
		} else {
			for _, m := range mdInlineRe.FindAllStringSubmatch(l, -1) {
				t := strings.TrimSpace(mdTitleTailRe.ReplaceAllString(m[1], ""))
				if strings.HasPrefix(t, "<") && strings.HasSuffix(t, ">") {
					t = t[1 : len(t)-1]
				}
				targets = append(targets, t)
			}
		}
		for _, t := range targets {
			if t == "" || mdSchemeRe.MatchString(t) {
				continue
			}
			out = append(out, mdLink{File: file, Line: i + 1, Target: t})
		}
	}
	return out
}

// linkCheck resolves every relative link of files (slash-separated, relative
// to root) inside root and returns one "file:line: target: reason" per link
// that does not resolve. A path is relative to its file, or to root when it
// starts with /, as on github.com. An anchor is checked only in a .md
// target.
func linkCheck(root string, files []string) []string {
	slugs := map[string]map[string]bool{}
	slugsOf := func(rel string) (map[string]bool, error) {
		if s, ok := slugs[rel]; ok {
			return s, nil
		}
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		slugs[rel] = mdSlugs(string(b))
		return slugs[rel], nil
	}
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			out = append(out, fmt.Sprintf("%s:0: %s: %v", f, f, err))
			continue
		}
		for _, l := range mdLinks(f, string(b)) {
			fail := func(reason string) {
				out = append(out, fmt.Sprintf("%s:%d: %s: %s", l.File, l.Line, l.Target, reason))
			}
			p, anchor, _ := strings.Cut(l.Target, "#")
			p, _, _ = strings.Cut(p, "?")
			p, err1 := url.PathUnescape(p)
			anchor, err2 := url.PathUnescape(anchor)
			if err1 != nil || err2 != nil {
				fail("bad escape")
				continue
			}
			rel := f
			if p != "" {
				if strings.HasPrefix(p, "/") {
					rel = path.Clean(strings.TrimLeft(p, "/"))
				} else {
					rel = path.Join(path.Dir(f), p)
				}
				if rel == ".." || strings.HasPrefix(rel, "../") {
					fail("outside the root")
					continue
				}
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
					fail("no such file")
					continue
				}
			}
			if anchor == "" || !strings.HasSuffix(rel, ".md") {
				continue
			}
			s, err := slugsOf(rel)
			if err != nil {
				fail(err.Error())
				continue
			}
			if !s[anchor] {
				fail("no such anchor")
			}
		}
	}
	return out
}

// mdEngineFiles returns every *.md under the repository root, slash-separated
// and sorted, minus .git, compat/, every testdata/ directory,
// internal/scaffold/legacy/ and tofu's .terraform/ caches. Ignored paths such
// as .claude/skills are included: the walk does not consult git.
func mdEngineFiles(t *testing.T) []string {
	t.Helper()
	root := filepath.Join("..", "..")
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
			case d.Name() == ".git", d.Name() == "testdata", d.Name() == ".terraform",
				rel == "compat", rel == "internal/scaffold/legacy":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(rel, ".md") {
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

// TestMdSlugs_GitHub: headings get the anchors github.com gives them. The
// punctuation cases were checked against the rendered engine README and
// docs/ci.md on github.com (2026-12-03): "Plan classification
// (`adopt-clean`)", "Gates (`--require`)", "The CLI's own GitHub requests",
// "Unsafe plans applied on merge (`ci.unsafe: auto`)", and a `#` line inside
// a fence got no anchor.
func TestMdSlugs_GitHub(t *testing.T) {
	for _, tc := range []struct {
		name, doc string
		want      []string
	}{
		{"code span", "## Plan classification (`adopt-clean`)\n", []string{"plan-classification-adopt-clean"}},
		{"flag in code", "### Gates (`--require`)\n", []string{"gates---require"}},
		{"apostrophe", "## The CLI's own GitHub requests\n", []string{"the-clis-own-github-requests"}},
		{"colon and dot", "### Unsafe plans applied on merge (`ci.unsafe: auto`)\n", []string{"unsafe-plans-applied-on-merge-ciunsafe-auto"}},
		{"comma", "## Repositories are archived, never deleted\n", []string{"repositories-are-archived-never-deleted"}},
		{"version dots", "## v0.4.1 to v0.4.2\n", []string{"v041-to-v042"}},
		{"leading digit", "## 1Password\n", []string{"1password"}},
		{"closing hashes", "## Exit 75 ##\n", []string{"exit-75"}},
		{"link text", "## See [the docs](docs/ci.md)\n", []string{"see-the-docs"}},
		{"duplicates", "## Notes\n## Notes\n## Notes\n", []string{"notes", "notes-1", "notes-2"}},
		{"heading in fence", "# Top\n```yaml\n# github-yaml.yaml\n```\n~~~\n## Also not\n~~~\n", []string{"top"}},
		{"not a heading", "#hashtag\n####### seven\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mdSlugs(tc.doc)
			want := map[string]bool{}
			for _, s := range tc.want {
				want[s] = true
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("mdSlugs(%q) = %v, want %v", tc.doc, got, want)
			}
		})
	}
}

// TestMdLinks_Kinds: inline links, images and reference definitions are
// collected with their line; fences, inline code and absolute URLs are not.
func TestMdLinks_Kinds(t *testing.T) {
	doc := "[a](a.md) and ![b](b.png \"t\")\n" +
		"`[c](c.md)` [d](https://example.test/d.md) [e](mailto:x)\n" +
		"```\n[f](f.md)\n```\n" +
		"[g]: g.md#x\n" +
		"[h](<h h.md>) [i](#i)\n"
	got := mdLinks("x.md", doc)
	want := []mdLink{
		{"x.md", 1, "a.md"}, {"x.md", 1, "b.png"},
		{"x.md", 6, "g.md#x"},
		{"x.md", 7, "h h.md"}, {"x.md", 7, "#i"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mdLinks = %v\nwant %v", got, want)
	}
}

// TestLinks_FixturesFailAsPlanted: the checker finds exactly the two planted
// defects, and nothing in good.md or inside fences.
func TestLinks_FixturesFailAsPlanted(t *testing.T) {
	root := filepath.Join("testdata", "links")
	files := []string{"bad-anchor.md", "bad-file.md", "bad-in-fence-ignored.md", "good.md", "target.md"}
	got := linkCheck(root, files)
	want := []string{
		"bad-anchor.md:3: target.md#no-such-heading: no such anchor",
		"bad-file.md:3: missing.md: no such file",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("linkCheck(fixtures) =\n%q\nwant\n%q", got, want)
	}
}

// TestLinks_OutsideRoot: a link that leaves the checked root is a finding,
// even when the file exists there.
func TestLinks_OutsideRoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "root"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"outside.md":    "# Out\n",
		"root/doc.md":   "[up](../outside.md) [abs](/doc.md)\n",
		"root/sub/x.md": "[root](/doc.md#nope)\n",
	} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := linkCheck(filepath.Join(dir, "root"), []string{"doc.md", "sub/x.md"})
	want := []string{
		"doc.md:1: ../outside.md: outside the root",
		"sub/x.md:1: /doc.md#nope: no such anchor",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("linkCheck =\n%q\nwant\n%q", got, want)
	}
}

// TestLinks_EngineDocs: every relative link and anchor in the engine's
// Markdown resolves.
func TestLinks_EngineDocs(t *testing.T) {
	files := mdEngineFiles(t)
	if len(files) == 0 {
		t.Fatal("no Markdown files found")
	}
	for _, f := range linkCheck(filepath.Join("..", ".."), files) {
		t.Error(f)
	}
}

// TestLinks_ConfigReadmeVariants: in each golden config README, every
// #anchor resolves in that README and every relative file link resolves
// inside that golden directory.
func TestLinks_ConfigReadmeVariants(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join("..", "scaffold", "testdata", "init_*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) < 5 {
		t.Fatalf("found %d golden variants, want at least 5: %v", len(dirs), dirs)
	}
	for _, d := range dirs {
		for _, f := range linkCheck(d, []string{"README.md"}) {
			t.Errorf("%s: %s", filepath.Base(d), f)
		}
	}
}
