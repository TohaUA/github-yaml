package docfacts

// Section references to the config README: every `README "X"` that an engine
// message, an engine workflow or a rendered config-repo file names must be a
// `## X` or `### X` heading of each config README that the reference can
// reach. The config READMEs are the scaffold goldens, which the scaffold
// golden tests keep equal to the template.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// secrefSite is one `README "X"` reference.
type secrefSite struct {
	File    string // slash-separated, relative to the repository root
	Line    int
	Section string
	// Goldens are the golden variants whose README must have the section.
	// nil marks a template site: it is checked through its renders, and it
	// must be rendered by at least one golden.
	Goldens []string
}

// secrefGoldens are the five rendered config repos (R8).
var secrefGoldens = []string{"init_user", "init_org", "init_org_git_ci", "init_user_git_private", "init_user_git_public"}

const secrefGoldenDir = "internal/scaffold/testdata"

// secrefOnly limits a Go string-literal site, keyed "file|Section", to some
// goldens. A Go literal is otherwise checked against all five. Each entry
// needs a comment with its reason, and each key must match a site.
var secrefOnly = map[string][]string{}

// secrefRe matches README "X" and README \"X\". The gap after README may
// span a wrapped comment line, so it allows # as well as whitespace.
var secrefRe = regexp.MustCompile(`README[\s#]+\\?"([^"\\]+)\\?"`)

// secrefWrapRe is a line break inside a section name, with the comment
// marker of the next line.
var secrefWrapRe = regexp.MustCompile(`\s*\n[\s#]*`)

// secrefFind returns the sections text names, each with the 1-based line
// (counted from firstLine) where its reference starts.
func secrefFind(text string, firstLine int) (lines []int, sections []string) {
	for _, m := range secrefRe.FindAllStringSubmatchIndex(text, -1) {
		name := secrefWrapRe.ReplaceAllString(text[m[2]:m[3]], " ")
		lines = append(lines, firstLine+strings.Count(text[:m[0]], "\n"))
		sections = append(sections, strings.Join(strings.Fields(name), " "))
	}
	return lines, sections
}

// secrefGoSites returns the sites in the string literals of one Go source.
// Comments are not sites: they cite the engine README.
func secrefGoSites(rel string, src []byte) ([]secrefSite, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, 0)
	if err != nil {
		return nil, err
	}
	var sites []secrefSite
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		lines, secs := secrefFind(s, fset.Position(lit.Pos()).Line)
		for i := range secs {
			sites = append(sites, secrefSite{File: rel, Line: lines[i], Section: secs[i], Goldens: secrefGoldens})
		}
		return true
	})
	return sites, nil
}

// secrefTextSites returns the sites of a text file, line by line with wraps.
func secrefTextSites(rel, text string, goldens []string) []secrefSite {
	var sites []secrefSite
	lines, secs := secrefFind(text, 1)
	for i := range secs {
		sites = append(sites, secrefSite{File: rel, Line: lines[i], Section: secs[i], Goldens: goldens})
	}
	return sites
}

// secrefSites collects every site under root: string literals of non-test Go
// files under cmd/ and internal/, the engine workflows ghyaml-*.yml, the
// scaffold templates and each golden's rendered files.
func secrefSites(root string) ([]secrefSite, error) {
	var sites []secrefSite
	rel := func(p string) string { r, _ := filepath.Rel(root, p); return filepath.ToSlash(r) }

	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			s, err := secrefGoSites(rel(p), src)
			sites = append(sites, s...)
			return err
		})
		if err != nil {
			return nil, err
		}
	}

	// callers maps an engine workflow's file name to the goldens that render
	// a caller of it.
	callers := map[string][]string{}
	callRe := regexp.MustCompile(`ghyaml-[a-z0-9-]+\.yml`)
	for _, g := range secrefGoldens {
		dir := filepath.Join(root, filepath.FromSlash(secrefGoldenDir), g)
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sites = append(sites, secrefTextSites(rel(p), string(b), []string{g})...)
			if strings.Contains(rel(p), "/.github/workflows/") {
				for _, wf := range callRe.FindAllString(string(b), -1) {
					if n := len(callers[wf]); n == 0 || callers[wf][n-1] != g {
						callers[wf] = append(callers[wf], g)
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	wfs, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "ghyaml-*.yml"))
	if err != nil {
		return nil, err
	}
	for _, p := range wfs {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		goldens := append([]string{}, callers[filepath.Base(p)]...) // non-nil: no caller is a finding
		sites = append(sites, secrefTextSites(rel(p), string(b), goldens)...)
	}

	tmpls, err := filepath.Glob(filepath.Join(root, "internal", "scaffold", "templates", "*.tmpl"))
	if err != nil {
		return nil, err
	}
	for _, p := range tmpls {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		sites = append(sites, secrefTextSites(rel(p), string(b), nil)...)
	}
	return sites, nil
}

// secrefRendered returns the path, inside a config repo, that a scaffold
// template renders to.
func secrefRendered(tmpl string) string {
	name := strings.TrimSuffix(filepath.Base(tmpl), ".tmpl")
	switch {
	case strings.HasPrefix(name, "workflow-"):
		return ".github/workflows/" + strings.TrimPrefix(name, "workflow-")
	case name == "gitignore":
		return ".gitignore"
	case name == "dependabot.yml":
		return ".github/dependabot.yml"
	}
	return name
}

// secrefHeadings returns the `## X` and `### X` headings of a golden README.
func secrefHeadings(root, golden string) (map[string]bool, error) {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(secrefGoldenDir), golden, "README.md"))
	if err != nil {
		return nil, err
	}
	h := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimRight(l, " \t\r")
		for _, p := range []string{"## ", "### "} {
			if strings.HasPrefix(l, p) {
				h[strings.TrimSpace(l[len(p):])] = true
			}
		}
	}
	return h, nil
}

// secrefCheck returns one finding per site that does not resolve, as
// "file:line: README "X": reason", plus one per stale key of only.
func secrefCheck(root string, sites []secrefSite, only map[string][]string) ([]string, error) {
	headings := map[string]map[string]bool{}
	for _, g := range secrefGoldens {
		h, err := secrefHeadings(root, g)
		if err != nil {
			return nil, err
		}
		headings[g] = h
	}
	// rendered holds "golden-relative path|Section" for every golden site.
	rendered := map[string]bool{}
	prefix := secrefGoldenDir + "/"
	for _, s := range sites {
		if r, ok := strings.CutPrefix(s.File, prefix); ok {
			if _, path, ok := strings.Cut(r, "/"); ok {
				rendered[path+"|"+s.Section] = true
			}
		}
	}

	var out []string
	used := map[string]bool{}
	for _, s := range sites {
		at := s.File + ":" + strconv.Itoa(s.Line) + `: README "` + s.Section + `": `
		goldens := s.Goldens
		if g, ok := only[s.File+"|"+s.Section]; ok {
			used[s.File+"|"+s.Section] = true
			goldens = g
		}
		switch {
		case goldens == nil:
			if !rendered[secrefRendered(s.File)+"|"+s.Section] {
				out = append(out, at+"rendered by no golden, so unchecked")
			}
		case len(goldens) == 0:
			out = append(out, at+"no golden renders a caller of this workflow")
		default:
			var missing []string
			for _, g := range goldens {
				if !headings[g][s.Section] {
					missing = append(missing, g)
				}
			}
			if len(missing) > 0 {
				out = append(out, at+"no such section in "+strings.Join(missing, ", "))
			}
		}
	}
	for k := range only {
		if !used[k] {
			out = append(out, "secrefOnly "+strconv.Quote(k)+": matches no site")
		}
	}
	sort.Strings(out)
	return out, nil
}

// secrefFixture returns the sites of one fixture under testdata/sectionrefs.
func secrefFixture(t *testing.T, name string) []secrefSite {
	t.Helper()
	rel := "testdata/sectionrefs/" + name
	src, err := os.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	sites, err := secrefGoSites(rel, src)
	if err != nil {
		t.Fatal(err)
	}
	return sites
}

func TestSectionRefs_FixtureFails(t *testing.T) {
	root := filepath.Join("..", "..")
	bad, good := secrefFixture(t, "bad.go.txt"), secrefFixture(t, "good.go.txt")
	if len(good) != 1 || good[0].Section != "After exit 75" {
		t.Fatalf("good.go.txt sites = %+v, want one: After exit 75", good)
	}
	cases := []struct {
		name  string
		sites []secrefSite
		only  map[string][]string
		want  []string
	}{
		{"bad literal", bad, nil, []string{
			`testdata/sectionrefs/bad.go.txt:6: README "No Such Section": no such section in init_user, init_org, init_org_git_ci, init_user_git_private, init_user_git_public`,
		}},
		{"good literal", good, nil, nil},
		{"stale secrefOnly key", good, map[string][]string{"x.go|Nope": {"init_user"}}, []string{
			`secrefOnly "x.go|Nope": matches no site`,
		}},
		{"secrefOnly limits a site", bad[:1], map[string][]string{"testdata/sectionrefs/bad.go.txt|No Such Section": {"init_org"}}, []string{
			`testdata/sectionrefs/bad.go.txt:6: README "No Such Section": no such section in init_org`,
		}},
		{"template rendered by no golden", []secrefSite{{File: "internal/scaffold/templates/op.env.tmpl", Line: 3, Section: "State in git"}}, nil, []string{
			`internal/scaffold/templates/op.env.tmpl:3: README "State in git": rendered by no golden, so unchecked`,
		}},
		{"workflow with no caller", []secrefSite{{File: ".github/workflows/ghyaml-x.yml", Line: 1, Section: "CI", Goldens: []string{}}}, nil, []string{
			`.github/workflows/ghyaml-x.yml:1: README "CI": no golden renders a caller of this workflow`,
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := secrefCheck(root, c.sites, c.only)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

func TestSectionRefs_FindWrapped(t *testing.T) {
	text := "x\n# github-yaml reusable workflow: rotate the state key (README \"Rotate the\n# state key\").\n" +
		`    desc: "a (README \"After exit 75\")"` + "\n"
	lines, secs := secrefFind(text, 1)
	if strings.Join(secs, "|") != "Rotate the state key|After exit 75" || len(lines) != 2 || lines[0] != 2 || lines[1] != 4 {
		t.Errorf("secrefFind = %v %q, want [2 4] [Rotate the state key After exit 75]", lines, secs)
	}
}

func TestSectionRefs_ConfigReadme(t *testing.T) {
	root := filepath.Join("..", "..")
	sites, err := secrefSites(root)
	if err != nil {
		t.Fatal(err)
	}
	// The collector must see each kind of site, or the check passes on nothing.
	for _, want := range []string{
		"internal/runner/retry.go|After exit 75",
		"internal/scaffold/scaffold.go|CI",
		".github/workflows/ghyaml-rotate.yml|Rotate the state key",
		"internal/scaffold/templates/Taskfile.yml.tmpl|Rotate the state key",
		secrefGoldenDir + "/init_org_git_ci/Taskfile.yml|Rotate the state key",
	} {
		found := false
		for _, s := range sites {
			found = found || s.File+"|"+s.Section == want
		}
		if !found {
			t.Errorf("no site %s", want)
		}
	}
	got, err := secrefCheck(root, sites, secrefOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range got {
		t.Error(f)
	}
}
