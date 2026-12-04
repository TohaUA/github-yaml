package main

import (
	"bufio"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Each planted fixture gives exactly one finding, naming its planted token;
// good.md gives none.
func TestDocCommands_FixturesFailAsPlanted(t *testing.T) {
	ck := doccmdNewChecker(t)
	dir := filepath.Join("testdata", "doccommands")
	want := map[string][]string{
		"good.md":          nil,
		"bad-command.md":   {"bad-command.md:5: plna: unknown command"},
		"bad-flag.md":      {"bad-flag.md:4: --rpeo: flag provided but not defined"},
		"bad-task.md":      {"bad-task.md:4: task plna: no such task in any golden Taskfile"},
		"bad-task-args.md": {"bad-task-args.md:4: --nope: flag provided but not defined"},
	}
	for name, w := range want {
		got, n := ck.file(filepath.Join(dir, name), name, ck.all)
		if !slices.Equal(got, w) {
			t.Errorf("%s: findings %q, want %q", name, got, w)
		}
		if n == 0 {
			t.Errorf("%s: no command line checked", name)
		}
	}
}

// Single lines, for the shell rules the fixtures do not show one by one.
func TestDocCommands_Lines(t *testing.T) {
	ck := doccmdNewChecker(t)
	for _, c := range []struct {
		line string
		want []string // tokens of the findings
	}{
		{"github-yaml plan --repo web", nil},
		{"github-yaml plan web", []string{"web"}},                            // a positional left over
		{"github-yaml plan --max-attempts many", []string{"--max-attempts"}}, // int flag, bad value
		{"github-yaml plan --max-attempts <n>", nil},                         // placeholder value
		{"github-yaml plan --repo", []string{"--repo"}},                      // value missing
		{"github-yaml plna", []string{"plna"}},
		{"github-yaml", []string{"github-yaml"}},
		{"github-yaml version --dir .", []string{"--dir"}},
		{"github-yaml help plna", []string{"plna"}},
		{"x=$(go tool github-yaml plna)", []string{"plna"}}, // command substitution
		{`tofu -chdir="$(go tool github-yaml version)-s3"`, nil},
		{"cd x && github-yaml plna; github-yaml nope", []string{"plna", "nope"}},
		{"echo github-yaml plna", nil}, // not at command position
		{"github-yaml plan --repo web | github-yaml plna", []string{"plna"}},
		{"task plan -- --repo web", nil},
		{"task -q plan", []string{"-q"}},
		{"task unmanaged -- --repo web", []string{"--repo"}}, // no {{.CLI_ARGS}}
		{"task upgrade", []string{"task upgrade"}},           // precondition: one argument
		{"task upgrade -- v1 v2", []string{"v2"}},
		{"task --list", nil},
	} {
		var got []string
		for _, f := range ck.line(c.line, ck.all) {
			got = append(got, f.Token)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: finding tokens %q, want %q", c.line, got, c.want)
		}
	}
}

// Every command line in the engine docs and in the five config README
// goldens parses.
func TestDocCommands_Repo(t *testing.T) {
	ck := doccmdNewChecker(t)
	root := filepath.Join("..", "..")
	files := doccmdEngineFiles(t, root)
	if !slices.Contains(files, "README.md") {
		t.Fatalf("README.md not scanned: %q", files)
	}
	var findings []string
	total := 0
	for _, f := range files {
		got, n := ck.file(filepath.Join(root, filepath.FromSlash(f)), f, ck.all)
		findings = append(findings, got...)
		total += n
	}
	if total == 0 {
		t.Fatal("no command line checked in the engine docs")
	}
	for _, g := range ck.goldens {
		rel := "internal/scaffold/testdata/" + g.name + "/README.md"
		got, n := ck.file(filepath.Join(g.dir, "README.md"), rel, []*doccmdTaskfile{g})
		if n == 0 {
			t.Errorf("%s: no command line checked", rel)
		}
		findings = append(findings, got...)
		total += n
	}
	t.Logf("%d command lines checked in %d engine files and %d goldens", total, len(files), len(ck.goldens))
	for _, f := range findings {
		t.Error(f)
	}
}

// The command-line check: every `github-yaml`, `go tool github-yaml`,
// `go run …/cmd/github-yaml[@v]` and `task` line in a sh, bash, shell or
// console fence must name a real command or task and pass only flags and
// arguments it takes.

// doccmdFinding is one line that does not parse: Token is the word at fault.
type doccmdFinding struct{ Token, Reason string }

// doccmdTaskfile is one golden config repo: its name, directory and tasks.
type doccmdTaskfile struct {
	name, dir string
	tasks     map[string]doccmdTask
}

type doccmdTask struct {
	Cmds          []any `yaml:"cmds"`
	Preconditions []struct {
		Sh string `yaml:"sh"`
	} `yaml:"preconditions"`
}

type doccmdChecker struct {
	t       *testing.T
	flags   map[string]*flag.FlagSet
	goldens []*doccmdTaskfile
	all     []*doccmdTaskfile // the goldens engine docs are checked against
}

// doccmdNewChecker loads the Taskfile of every config README golden.
func doccmdNewChecker(t *testing.T) *doccmdChecker {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join("..", "..", "internal", "scaffold", "testdata", "init_*"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(dirs)
	ck := &doccmdChecker{t: t, flags: map[string]*flag.FlagSet{}}
	for _, d := range dirs {
		b, err := os.ReadFile(filepath.Join(d, "Taskfile.yml"))
		if err != nil {
			t.Fatal(err)
		}
		var tf struct {
			Tasks map[string]doccmdTask `yaml:"tasks"`
		}
		if err := yaml.Unmarshal(b, &tf); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		if len(tf.Tasks) == 0 {
			t.Fatalf("%s: Taskfile.yml has no tasks", d)
		}
		ck.goldens = append(ck.goldens, &doccmdTaskfile{name: filepath.Base(d), dir: d, tasks: tf.Tasks})
	}
	if len(ck.goldens) < 5 {
		t.Fatalf("found %d config README goldens, want the five init_* ones", len(ck.goldens))
	}
	ck.all = ck.goldens
	return ck
}

// doccmdEngineFiles is every *.md under root, minus .git, testdata/,
// .terraform/, compat/, internal/scaffold/legacy/ and docs/releases/ (historical or generated text).
// AGENTS.md, CLAUDE.md and .claude/skills are included when present.
func doccmdEngineFiles(t *testing.T, root string) []string {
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
			case d.Name() == ".git", d.Name() == "testdata", d.Name() == ".terraform",
				rel == "compat", rel == "internal/scaffold/legacy", rel == "docs/releases":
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
	slices.Sort(out)
	return out
}

var doccmdFenceRe = regexp.MustCompile("^\\s*(`{3,}|~{3,})\\s*(\\S*)")

// file checks every shell-fence line of path (shown as rel) and returns
// "rel:line: token: reason" findings and the number of command lines it
// checked. Task names resolve against tfs.
func (ck *doccmdChecker) file(path, rel string, tfs []*doccmdTaskfile) ([]string, int) {
	ck.t.Helper()
	f, err := os.Open(path)
	if err != nil {
		ck.t.Fatal(err)
	}
	defer f.Close()
	var out []string
	checked := 0
	var fence string // the open fence marker, "" outside a fence
	shell := false
	pending, start := "", 0 // a line continued with a trailing backslash
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if m := doccmdFenceRe.FindStringSubmatch(line); m != nil {
			switch {
			case fence == "":
				fence = m[1]
				shell = slices.Contains([]string{"sh", "bash", "shell", "console"}, strings.ToLower(m[2]))
				continue
			case m[1][0] == fence[0] && len(m[1]) >= len(fence) && m[2] == "":
				fence, shell, pending = "", false, ""
				continue
			}
		}
		if !shell {
			continue
		}
		if pending == "" {
			start = n
		}
		if s, ok := strings.CutSuffix(strings.TrimRight(line, " \t"), "\\"); ok {
			pending += s + " "
			continue
		}
		line, pending = pending+line, ""
		trimmed := strings.TrimSpace(line)
		trimmed = strings.TrimPrefix(trimmed, "$ ")
		got, ok := ck.lineCount(trimmed, tfs)
		if ok {
			checked++
		}
		for _, g := range got {
			out = append(out, fmt.Sprintf("%s:%d: %s: %s", rel, start, g.Token, g.Reason))
		}
	}
	if err := sc.Err(); err != nil {
		ck.t.Fatal(err)
	}
	return out, checked
}

// line checks one shell line.
func (ck *doccmdChecker) line(line string, tfs []*doccmdTaskfile) []doccmdFinding {
	got, _ := ck.lineCount(line, tfs)
	return got
}

// lineCount checks one shell line; ok is true when it held a command the
// check knows.
func (ck *doccmdChecker) lineCount(line string, tfs []*doccmdTaskfile) (out []doccmdFinding, ok bool) {
	for _, seg := range doccmdSegments(line) {
		got, known := ck.segment(seg, tfs)
		out = append(out, got...)
		ok = ok || known
	}
	return out, ok
}

var (
	doccmdSubstRe  = regexp.MustCompile(`\$\(([^()]*)\)`)
	doccmdAssignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	doccmdRedirRe  = regexp.MustCompile(`^[0-9]*(>>?|<)(&[0-9]+)?$`)
	doccmdRedir2Re = regexp.MustCompile(`^[0-9]*>>?\S`)
	doccmdGoRunRe  = regexp.MustCompile(`/cmd/github-yaml(@\S*)?$`)
	doccmdPlaceRe  = regexp.MustCompile(`^<[^<>]+>`)
)

// doccmdSegments splits a shell line into simple commands (on ;, &&, ||,
// a spaced |, and &), each a list of words with quotes removed. Each
// $(...) becomes the word SUBST and its content a segment of its own. A
// # that starts a word ends the line. A | inside a word is synopsis
// notation (user|org), not a pipe. Redirections are dropped.
func doccmdSegments(line string) [][]string {
	var subs []string
	for {
		m := doccmdSubstRe.FindStringSubmatchIndex(line)
		if m == nil {
			break
		}
		subs = append(subs, line[m[2]:m[3]])
		line = line[:m[0]] + "SUBST" + line[m[1]:]
	}
	var segs [][]string
	var seg []string
	var word strings.Builder
	started := false
	endWord := func() {
		if started {
			seg = append(seg, word.String())
		}
		word.Reset()
		started = false
	}
	endSeg := func() {
		endWord()
		if len(seg) > 0 {
			segs = append(segs, seg)
		}
		seg = nil
	}
	var quote rune
	rs := []rune(line)
scan:
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, started = r, true
		case r == '\\' && i+1 < len(rs):
			i++
			word.WriteRune(rs[i])
			started = true
		case r == ' ' || r == '\t':
			endWord()
		case r == '#' && !started:
			break scan
		case r == ';':
			endSeg()
		case r == '&':
			if started && strings.HasSuffix(word.String(), ">") { // 2>&1
				word.WriteRune(r)
				continue
			}
			if i+1 < len(rs) && rs[i+1] == '&' {
				i++
			}
			endSeg()
		case r == '|':
			if i+1 < len(rs) && rs[i+1] == '|' {
				i++
				endSeg()
				continue
			}
			if started && i+1 < len(rs) && rs[i+1] != ' ' && rs[i+1] != '\t' {
				word.WriteRune(r)
				continue
			}
			endSeg()
		default:
			word.WriteRune(r)
			started = true
		}
	}
	endSeg()
	for i, s := range segs {
		var kept []string
		for j := 0; j < len(s); j++ {
			switch {
			case doccmdRedirRe.MatchString(s[j]) && !strings.Contains(s[j], "&"):
				j++ // the redirection's target
			case doccmdRedirRe.MatchString(s[j]), doccmdRedir2Re.MatchString(s[j]):
			default:
				kept = append(kept, s[j])
			}
		}
		segs[i] = kept
	}
	for _, sub := range subs {
		segs = append(segs, doccmdSegments(sub)...)
	}
	return segs
}

// doccmdCommandStart skips what may stand before a command: variable
// assignments, `env [-u NAME|-i] ...` and `op run [flags] --`.
func doccmdCommandStart(w []string) []string {
	for len(w) > 0 {
		switch {
		case doccmdAssignRe.MatchString(w[0]):
			w = w[1:]
		case w[0] == "env":
			w = w[1:]
			for len(w) > 0 && strings.HasPrefix(w[0], "-") {
				if w[0] == "-u" && len(w) > 1 {
					w = w[1:]
				}
				w = w[1:]
			}
		case w[0] == "op" && len(w) > 1 && w[1] == "run":
			i := slices.Index(w, "--")
			if i < 0 {
				return nil
			}
			w = w[i+1:]
		default:
			return w
		}
	}
	return w
}

// segment checks one simple command; known is true when it is one the
// check covers.
func (ck *doccmdChecker) segment(w []string, tfs []*doccmdTaskfile) (out []doccmdFinding, known bool) {
	w = doccmdCommandStart(w)
	switch {
	case len(w) >= 3 && w[0] == "go" && w[1] == "tool" && w[2] == "github-yaml":
		return ck.cli(w[3:], w[2]), true
	case len(w) >= 3 && w[0] == "go" && w[1] == "run" && doccmdGoRunRe.MatchString(w[2]):
		return ck.cli(w[3:], w[2]), true
	case len(w) >= 1 && w[0] == "github-yaml":
		return ck.cli(w[1:], w[0]), true
	case len(w) >= 1 && w[0] == "task":
		return ck.task(w[1:], tfs), true
	}
	return nil, false
}

// doccmdNormalize removes synopsis brackets: "[--visibility" is
// "--visibility", "all]" is "all"; a bare bracket goes.
func doccmdNormalize(args []string) []string {
	var out []string
	for _, a := range args {
		a = strings.TrimLeft(a, "[")
		if !doccmdPlaceRe.MatchString(a) {
			a = strings.TrimRight(a, "]")
		}
		if a != "" {
			out = append(out, a)
		}
	}
	return out
}

func doccmdEllipsis(s string) bool { return s == "…" || s == "..." }

// doccmdPlaceholder reports a placeholder: <…>, vX.Y.Z, R, A, B, … or ....
func doccmdPlaceholder(s string) bool {
	return doccmdPlaceRe.MatchString(s) || doccmdEllipsis(s) ||
		slices.Contains([]string{"vX.Y.Z", "R", "A", "B"}, s)
}

// cli checks the words after github-yaml (bin is the word that named it).
func (ck *doccmdChecker) cli(args []string, bin string) []doccmdFinding {
	args = doccmdNormalize(args)
	if len(args) == 0 {
		return []doccmdFinding{{bin, "no command"}}
	}
	if doccmdPlaceholder(args[0]) {
		return nil
	}
	c, rest, ok := lookup(args)
	if !ok {
		return []doccmdFinding{{args[0], "unknown command"}}
	}
	switch c.Name {
	case "version":
		if len(rest) == 0 || (len(rest) == 1 && isHelpArg(rest[0])) {
			return nil
		}
		return []doccmdFinding{{rest[0], "unexpected argument"}}
	case "help":
		if len(rest) == 0 || slices.Equal(rest, []string{"state"}) {
			return nil
		}
		if _, r, ok := lookup(rest); ok && len(r) == 0 {
			return nil
		}
		return []doccmdFinding{{rest[0], "unknown command"}}
	}
	fl, ok := ck.flags[c.Name]
	if !ok {
		var err error
		if fl, err = flagsOf(c); err != nil {
			ck.t.Fatalf("flagsOf(%s): %v", c.Name, err)
		}
		ck.flags[c.Name] = fl
	}
	return doccmdParse(fl, rest)
}

// doccmdParse parses args with fl's flags, by the flag package's rules,
// and names the word at fault: an undefined flag, a missing or invalid
// value, or a positional argument (no command takes one). A placeholder
// is a valid value; an alternative list a|b must hold valid values only.
func doccmdParse(fl *flag.FlagSet, args []string) []doccmdFinding {
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		if doccmdEllipsis(a) {
			continue
		}
		if a == "--" {
			i++
			break
		}
		if len(a) < 2 || a[0] != '-' {
			break
		}
		name := strings.TrimPrefix(a[1:], "-")
		if name == "" || name[0] == '-' || name[0] == '=' {
			return []doccmdFinding{{a, "bad flag syntax"}}
		}
		name, val, hasVal := strings.Cut(name, "=")
		f := fl.Lookup(name)
		if f == nil {
			if name == "h" || name == "help" {
				continue
			}
			return []doccmdFinding{{a, "flag provided but not defined"}}
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() && !hasVal {
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				return []doccmdFinding{{a, "flag needs an argument"}}
			}
			i++
			val = args[i]
		}
		if doccmdPlaceholder(val) {
			continue
		}
		for _, alt := range strings.Split(val, "|") {
			if doccmdPlaceholder(alt) {
				continue
			}
			if err := f.Value.Set(alt); err != nil {
				return []doccmdFinding{{a, fmt.Sprintf("invalid value %q: %v", alt, err)}}
			}
		}
	}
	for ; i < len(args); i++ {
		if !doccmdEllipsis(args[i]) {
			return []doccmdFinding{{args[i], "unexpected argument"}}
		}
	}
	return nil
}

// doccmdTaskFlags are the go-task options the docs use before a task name.
var doccmdTaskFlags = []string{"-x", "--exit-code", "-l", "--list", "-a", "--list-all"}

// task checks the words after task: each task name must be a task of one
// of tfs, and the arguments after -- must fit at least one such task.
func (ck *doccmdChecker) task(args []string, tfs []*doccmdTaskfile) []doccmdFinding {
	args = doccmdNormalize(args)
	var names, cliArgs []string
	for i, a := range args {
		if a == "--" {
			cliArgs = args[i+1:]
			break
		}
		if strings.HasPrefix(a, "-") {
			if !slices.Contains(doccmdTaskFlags, a) {
				return []doccmdFinding{{a, "unknown task flag"}}
			}
			continue
		}
		names = append(names, a)
	}
	var out []doccmdFinding
	for _, name := range names {
		if doccmdPlaceholder(name) {
			continue
		}
		var first []doccmdFinding
		found, fits := false, false
		for _, tf := range tfs {
			tk, ok := tf.tasks[name]
			if !ok {
				continue
			}
			got := ck.taskArgs(name, tk, cliArgs)
			if len(got) == 0 {
				fits = true
				break
			}
			if !found {
				first = got
			}
			found = true
		}
		switch {
		case fits:
		case !found && len(tfs) == 1:
			out = append(out, doccmdFinding{"task " + name, "no such task in " + tfs[0].name + "/Taskfile.yml"})
		case !found:
			out = append(out, doccmdFinding{"task " + name, "no such task in any golden Taskfile"})
		default:
			out = append(out, first...)
		}
	}
	return out
}

// taskArgs checks the arguments after -- against one task. A command that
// ends in {{.CLI_ARGS}} gets them spliced in and is checked as a line; a
// task with the precondition test -n "{{.CLI_ARGS}}" takes exactly one;
// any other task takes none.
func (ck *doccmdChecker) taskArgs(name string, tk doccmdTask, args []string) []doccmdFinding {
	spliced := false
	var out []doccmdFinding
	for _, c := range tk.Cmds {
		s, ok := c.(string)
		if !ok {
			m, _ := c.(map[string]any)
			s, _ = m["cmd"].(string)
		}
		for _, seg := range doccmdSegments(s) {
			if n := len(seg); n > 0 && seg[n-1] == "{{.CLI_ARGS}}" {
				seg = append(seg[:n-1:n-1], args...)
				spliced = true
				got, _ := ck.segment(seg, nil)
				out = append(out, got...)
			}
		}
	}
	if spliced {
		return out
	}
	var pos []string
	for _, a := range args {
		if !doccmdEllipsis(a) {
			pos = append(pos, a)
		}
	}
	for _, p := range tk.Preconditions {
		if strings.TrimSpace(p.Sh) == `test -n "{{.CLI_ARGS}}"` {
			switch {
			case len(pos) == 0:
				return []doccmdFinding{{"task " + name, "needs one argument after --"}}
			case len(pos) > 1:
				return []doccmdFinding{{pos[1], "unexpected argument"}}
			}
			return nil
		}
	}
	if len(pos) > 0 {
		return []doccmdFinding{{pos[0], "unexpected argument; task " + name + " takes none"}}
	}
	return nil
}
