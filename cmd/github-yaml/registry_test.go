package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// regWords splits a command name into the words typed on the command line.
func regWords(c command) []string { return strings.Fields(c.Name) }

// regHasFlags reports whether c is one of helpCommands (it parses flags).
func regHasFlags(c command) bool {
	return c.Name != "version" && c.Name != "help"
}

func TestRegistry_CoversHelpCommands(t *testing.T) {
	var got, want []string
	for _, c := range commands {
		if regHasFlags(c) {
			got = append(got, c.Name)
		}
	}
	for _, h := range helpCommands {
		want = append(want, strings.Join(h, " "))
	}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Fatalf("registry commands %v, helpCommands %v", got, want)
	}
	for _, n := range []string{"version", "help"} {
		if _, _, ok := lookup([]string{n}); !ok {
			t.Errorf("registry lacks %q", n)
		}
	}
}

// version and help take no flags: their unknown-flag paths are covered by
// TestHelp_VersionExitZero and TestHelp_UnknownCommand.
func TestRegistry_DispatchesEveryCommand(t *testing.T) {
	for _, c := range commands {
		if !regHasFlags(c) {
			continue
		}
		args := append(regWords(c), "--no-such-flag")
		code, _, errs := do(args...)
		if code != 2 || !strings.Contains(errs, "usage: github-yaml "+c.Name) {
			t.Errorf("%q: code %d stderr %q", args, code, errs)
		}
	}
}

func TestHelp_HelpCommandExitZero(t *testing.T) {
	code, out, errs := do("help")
	if code != 0 || errs != "" || out != usageText()+"\n" {
		t.Fatalf("help: code %d stdout %q stderr %q", code, out, errs)
	}
	if !strings.HasPrefix(out, "usage: github-yaml <command> [flags]\n") {
		t.Fatalf("help: usage starts %q", out)
	}
}

func TestHelp_SubcommandMatchesDashH(t *testing.T) {
	for _, c := range commands {
		args := append([]string{"help"}, regWords(c)...)
		code, out, errs := do(args...)
		_, want, _ := do(append(regWords(c), "-h")...)
		if code != 0 || errs != "" || out != want || out == "" {
			t.Errorf("%q: code %d stderr %q\nstdout %q\nwant   %q", args, code, errs, out, want)
		}
	}
	code, out, _ := do("help", "state")
	_, want, _ := do("state", "push", "-h")
	if code != 0 || out != want {
		t.Errorf("help state: code %d stdout %q, want %q", code, out, want)
	}
}

func TestHelp_UnknownCommand(t *testing.T) {
	code, out, errs := do("help", "nope")
	if code != 2 || out != "" || !strings.Contains(errs, `github-yaml help: unknown command "nope"`) ||
		!strings.Contains(errs, "usage: github-yaml <command> [flags]") {
		t.Fatalf("help nope: code %d stdout %q stderr %q", code, out, errs)
	}
}

func TestUsage_ListsEveryCommandOnce(t *testing.T) {
	lines := strings.Split(usageText(), "\n")
	for _, c := range commands {
		n := 0
		for _, l := range lines {
			if strings.HasPrefix(l, "  "+c.Name+"  ") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%q starts %d usage lines, want 1", c.Name, n)
		}
		if c.Summary == "" || strings.HasSuffix(c.Summary, ".") {
			t.Errorf("%q: summary %q must be one line without a trailing period", c.Name, c.Summary)
		}
	}
	if !strings.Contains(usageText(), "\nexit: ") {
		t.Errorf("usage has no exit: line:\n%s", usageText())
	}
	if !strings.HasSuffix(usageText(), "\ngithub-yaml help <command> (or <command> -h) prints that command's flags.") {
		t.Errorf("usage does not end with the help line:\n%s", usageText())
	}
}

// regKebab turns a cmdX name's X into its command name: PlanAll -> plan-all.
func regKebab(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('-')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// regParsePackage parses the package's non-test files.
func regParsePackage(t *testing.T) (*token.FileSet, []*ast.File) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var out []*ast.File
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, af)
	}
	return fset, out
}

// TestRegistry_FindingsMatchSource: a command has Findings exactly when its
// source can exit 1. That is the rule of TestEngineExitOneCommands (a cmdX
// func, or an exporter method for export, that uses exitFindings or
// `return 1`), plus every cmdX that declares --require: its gate fails
// with exit 1 through exitCodeFor (*runner.GateError).
func TestRegistry_FindingsMatchSource(t *testing.T) {
	_, files := regParsePackage(t)
	src := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := ""
			switch {
			case fd.Recv == nil && strings.HasPrefix(fd.Name.Name, "cmd") && len(fd.Name.Name) > 3 && unicode.IsUpper(rune(fd.Name.Name[3])):
				name = regKebab(fd.Name.Name[3:])
			case fd.Recv != nil && len(fd.Recv.List) == 1:
				if id, ok := fd.Recv.List[0].Type.(*ast.Ident); ok && id.Name == "exporter" {
					name = "export"
				}
			}
			if name == "" {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					if x.Name == "exitFindings" {
						src[name] = true
					}
				case *ast.ReturnStmt:
					if len(x.Results) == 1 {
						if bl, ok := x.Results[0].(*ast.BasicLit); ok && bl.Value == "1" {
							src[name] = true
						}
					}
				case *ast.CallExpr:
					if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "requireFlag" {
						src[name] = true
					}
				}
				return true
			})
		}
	}
	// cmdState serves `state push`.
	if src["state"] {
		src["state push"] = true
		delete(src, "state")
	}
	// cmdPlans serves `plans pack` and `plans unpack`.
	if src["plans"] {
		src["plans pack"] = true
		src["plans unpack"] = true
		delete(src, "plans")
	}
	var want, got []string
	for n := range src {
		want = append(want, n)
	}
	for _, c := range commands {
		if c.Findings != "" {
			got = append(got, c.Name)
		}
	}
	sort.Strings(want)
	sort.Strings(got)
	if len(want) < 8 {
		t.Fatalf("found %d commands that exit 1, want at least 8: %v", len(want), want)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("commands with Findings %v, commands whose source exits 1 %v", got, want)
	}
}

var regFlagLine = regexp.MustCompile(`(?m)^  -([a-z][a-z0-9-]*)`)

func TestRegistry_FlagsOfCoversHelpOutput(t *testing.T) {
	for _, c := range commands {
		if !regHasFlags(c) {
			continue
		}
		fl, err := flagsOf(c)
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		_, out, _ := do(append(regWords(c), "-h")...)
		names := regFlagLine.FindAllStringSubmatch(out, -1)
		if len(names) == 0 {
			t.Errorf("%s -h lists no flags:\n%s", c.Name, out)
		}
		for _, m := range names {
			if fl.Lookup(m[1]) == nil {
				t.Errorf("%s: -h prints -%s, flagsOf lacks it", c.Name, m[1])
			}
		}
	}
	c, _, _ := lookup([]string{"plan"})
	fl, err := flagsOf(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"repo", "org", "require", "classify", "secrets", "retry-budget"} {
		if fl.Lookup(n) == nil {
			t.Errorf("flagsOf(plan) lacks %s", n)
		}
	}
}

func TestRegistry_FlagsOfFailsWithoutParse(t *testing.T) {
	fake := command{Name: "fake", Run: func([]string, io.Writer, io.Writer) int { return 0 }}
	if fl, err := flagsOf(fake); err == nil {
		t.Fatalf("flagsOf(fake) = %v, nil; want an error", fl)
	}
	// A command that parses another command's flag set is not captured.
	plan, _, _ := lookup([]string{"plan"})
	other := command{Name: "fake", Run: plan.Run}
	if _, err := flagsOf(other); err == nil {
		t.Fatal("flagsOf captured a flag set of another name")
	}
}

func TestRegistry_FlagsOfRunsNothing(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "") // help must return before op is reached
	ran := fakeOpOnPath(t)
	for _, c := range commands {
		_, _ = flagsOf(c)
		if code, _, errs := do(append([]string{"help"}, regWords(c)...)...); code != 0 {
			t.Errorf("help %s: code %d stderr %q", c.Name, code, errs)
		}
	}
	if ran() {
		t.Fatal("op ran for flagsOf or help")
	}
}

func TestExitCodes_CoverConstants(t *testing.T) {
	_, files := regParsePackage(t)
	consts := map[int]bool{0: true} // 0 is success, not a named constant
	for _, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, s := range gd.Specs {
				vs := s.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if !strings.HasPrefix(n.Name, "exit") || i >= len(vs.Values) {
						continue
					}
					bl, ok := vs.Values[i].(*ast.BasicLit)
					if !ok {
						t.Fatalf("%s is not a literal", n.Name)
					}
					v, err := strconv.Atoi(bl.Value)
					if err != nil {
						t.Fatal(err)
					}
					consts[v] = true
				}
			}
		}
	}
	if len(consts) < 4 {
		t.Fatalf("found exit codes %v, want at least 4", consts)
	}
	got := map[int]bool{}
	for _, e := range exitCodes {
		if got[e.Code] || e.Meaning == "" {
			t.Errorf("exitCodes: code %d repeated or without meaning", e.Code)
		}
		got[e.Code] = true
	}
	for c := range consts {
		if !got[c] {
			t.Errorf("exit code %d has no exitCodes entry", c)
		}
	}
	for c := range got {
		if !consts[c] {
			t.Errorf("exitCodes has %d, which is no exit constant", c)
		}
	}
}

// exitFindingsProblems checks the exit-1 meaning: it must name the
// repository page (relative to root) that lists, per command, what exit 1
// means, and that page must hold every command's Findings.
func exitFindingsProblems(meaning, root string, cmds []command) []string {
	m := regexp.MustCompile(`docs/[\w./-]+\.md`).FindString(meaning)
	if m == "" {
		return []string{"exit 1 meaning " + strconv.Quote(meaning) + " names no docs page"}
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(m)))
	if err != nil {
		return []string{err.Error()}
	}
	var out []string
	for _, c := range cmds {
		if c.Findings != "" && !strings.Contains(string(b), "| `"+c.Name+"` | "+c.Findings+" |") {
			out = append(out, m+" does not list exit 1 of "+c.Name)
		}
	}
	return out
}

// TestExitCodes_FindingsNamesThePerCommandList: the usage line's exit-1
// meaning points at the page that lists each command's findings.
func TestExitCodes_FindingsNamesThePerCommandList(t *testing.T) {
	var meaning string
	for _, e := range exitCodes {
		if e.Code == exitFindings {
			meaning = e.Meaning
		}
	}
	for _, p := range exitFindingsProblems(meaning, "../..", commands) {
		t.Error(p)
	}
	// Planted: the old pointer at help, which prints only -h output.
	if got := exitFindingsProblems("findings (help <command> says which)", "../..", commands); len(got) != 1 || !strings.Contains(got[0], "names no docs page") {
		t.Errorf("planted help pointer: problems = %q, want one \"names no docs page\"", got)
	}
	// Planted: a page that does not list the findings.
	if got := exitFindingsProblems("findings (docs/reference/cli.md)", "../..", commands); len(got) == 0 {
		t.Error("planted cli.md pointer: no problems, want one per command with findings")
	}
}
