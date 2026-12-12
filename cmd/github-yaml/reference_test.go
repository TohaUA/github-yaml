package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/docgen"
)

// refDocgen makes TestReference_CLIPagesCurrent write the CLI pages instead
// of comparing them; `go generate ./...` passes it (see registry.go).
var refDocgen = flag.Bool("docgen", false, "write the generated CLI reference pages instead of comparing them")

// refRoot is the repository root, seen from cmd/github-yaml.
const refRoot = "../.."

// refCommands is the registry as docgen reads it: each command with its
// verbatim -h output.
func refCommands(t *testing.T) []docgen.Command {
	t.Helper()
	var cmds []docgen.Command
	for _, c := range commands {
		var out, errs bytes.Buffer
		if code := c.Run([]string{"-h"}, &out, &errs); code != 0 || errs.Len() > 0 {
			t.Fatalf("%s -h: code %d stderr %q", c.Name, code, errs.String())
		}
		cmds = append(cmds, docgen.Command{Name: c.Name, Summary: c.Summary, Usage: out.String(), Findings: c.Findings})
	}
	return cmds
}

// refPages renders docs/reference/cli.md and exit-codes.md.
func refPages(t *testing.T) map[string][]byte {
	t.Helper()
	cmds := refCommands(t)
	var codes []docgen.ExitCode
	for _, e := range exitCodes {
		codes = append(codes, docgen.ExitCode{Code: e.Code, Meaning: e.Meaning})
	}
	return map[string][]byte{
		"docs/reference/cli.md":        docgen.CLIPage(cmds),
		"docs/reference/exit-codes.md": docgen.ExitCodesPage(codes, cmds),
	}
}

func TestReference_CLIPagesCurrent(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "") // -h must return before op is reached
	ran := fakeOpOnPath(t)
	gen := refPages(t)
	if ran() {
		t.Fatal("op ran while rendering the CLI pages")
	}
	if *refDocgen {
		if err := docgen.Write(refRoot, gen); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, p := range docgen.Stale(refRoot, gen) {
		t.Errorf("%s is stale: run go generate ./...", p)
	}
}

// The current-check can fail: a page that differs by one byte is stale, and
// only that page.
func TestReference_StaleReportsAChangedPage(t *testing.T) {
	gen := refPages(t)
	root := t.TempDir()
	if err := docgen.Write(root, gen); err != nil {
		t.Fatal(err)
	}
	if s := docgen.Stale(root, gen); len(s) != 0 {
		t.Fatalf("fresh pages reported stale: %v", s)
	}
	f := filepath.Join(root, "docs", "reference", "exit-codes.md")
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := docgen.Stale(root, gen); len(s) != 1 || s[0] != "docs/reference/exit-codes.md" {
		t.Fatalf("Stale = %v, want [docs/reference/exit-codes.md]", s)
	}
}

func TestReference_CLIPageHasEveryCommand(t *testing.T) {
	page := refReadPage(t, "docs/reference/cli.md")
	count := map[string]int{}
	for _, l := range strings.Split(page, "\n") {
		if name, ok := strings.CutPrefix(l, "## "); ok {
			count[name]++
		}
	}
	for _, c := range commands {
		if count[c.Name] != 1 {
			t.Errorf("cli.md: %d \"## %s\" headings, want 1", count[c.Name], c.Name)
		}
		delete(count, c.Name)
	}
	for name := range count {
		t.Errorf("cli.md: heading \"## %s\" names no registry command", name)
	}
}

func TestReference_TaskExit201(t *testing.T) {
	tmpl := refReadPage(t, "internal/scaffold/templates/Taskfile.yml.tmpl")
	if !strings.Contains(tmpl, "exit 201") || !strings.Contains(tmpl, "`task -x` passes") {
		t.Error("Taskfile.yml.tmpl no longer says `task` exits 201 and `task -x` passes the code through; update docgen.TaskExit201")
	}
	page := refReadPage(t, "docs/reference/exit-codes.md")
	if !strings.Contains(page, "| `201` | "+docgen.TaskExit201+" |") {
		t.Errorf("exit-codes.md has no 201 row %q", docgen.TaskExit201)
	}
}

func refReadPage(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(refRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
