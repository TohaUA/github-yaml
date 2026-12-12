package docgen

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var docgenWrite = flag.Bool("docgen", false, "write the generated docs instead of comparing them")

// repoRoot is the repository root, seen from this package's directory.
const repoRoot = "../.."

func TestReplaceBlocks_Errors(t *testing.T) {
	cases := []struct {
		name   string
		doc    string
		blocks map[string]string
		want   string // error substring; "" = no error
		out    string // expected output when want is ""
	}{
		{
			name:   "good",
			doc:    "intro\n<!-- BEGIN GEN:a -->\nold\nlines\n<!-- END GEN -->\nmiddle\n<!-- BEGIN GEN:b -->\n<!-- END GEN -->\nend\n",
			blocks: map[string]string{"a": "new a\n", "b": "new b"},
			out:    "intro\n<!-- BEGIN GEN:a -->\nnew a\n<!-- END GEN -->\nmiddle\n<!-- BEGIN GEN:b -->\nnew b\n<!-- END GEN -->\nend\n",
		},
		{
			name:   "begin without end",
			doc:    "<!-- BEGIN GEN:a -->\nold\n",
			blocks: map[string]string{"a": "x"},
			want:   `GEN block "a" (line 1) has no END`,
		},
		{
			name:   "nested begin",
			doc:    "<!-- BEGIN GEN:a -->\n<!-- BEGIN GEN:b -->\n<!-- END GEN -->\n<!-- END GEN -->\n",
			blocks: map[string]string{"a": "x", "b": "y"},
			want:   `line 2: GEN block "b" begins inside GEN block "a"`,
		},
		{
			name:   "block without renderer",
			doc:    "<!-- BEGIN GEN:a -->\n<!-- END GEN -->\n<!-- BEGIN GEN:orphan -->\n<!-- END GEN -->\n",
			blocks: map[string]string{"a": "x"},
			want:   `line 3: GEN block "orphan" has no renderer`,
		},
		{
			name:   "renderer without block",
			doc:    "<!-- BEGIN GEN:a -->\n<!-- END GEN -->\n",
			blocks: map[string]string{"a": "x", "missing": "y"},
			want:   `renderer "missing" has no GEN block in the document`,
		},
		{
			name:   "duplicate name",
			doc:    "<!-- BEGIN GEN:a -->\n<!-- END GEN -->\n<!-- BEGIN GEN:a -->\n<!-- END GEN -->\n",
			blocks: map[string]string{"a": "x"},
			want:   `line 3: duplicate GEN block "a"`,
		},
		{
			name:   "end without begin",
			doc:    "text\n<!-- END GEN -->\n",
			blocks: map[string]string{},
			want:   "line 2: END GEN without a BEGIN",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ReplaceBlocks([]byte(c.doc), c.blocks)
			if c.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if string(got) != c.out {
					t.Fatalf("got\n%q\nwant\n%q", got, c.out)
				}
				return
			}
			if err == nil {
				t.Fatalf("no error; want %q", c.want)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not contain %q", err, c.want)
			}
		})
	}
}

func TestStale_ReportsOnlyTheChangedFile(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hand.md"), []byte("a\n<!-- BEGIN GEN:x -->\n<!-- END GEN -->\nb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	page := func(path, body string) Page {
		return Page{Path: path, Source: "test", Render: func(string) ([]byte, error) {
			return []byte(Header("test") + "\n\n" + body + "\n"), nil
		}}
	}
	last := Page{Path: "llms.txt", Source: "test", HeaderLast: true, Render: func(string) ([]byte, error) {
		return []byte("# last\n\n" + Header("test") + "\n"), nil
	}}
	pages := []Page{page("one.md", "one"), page("sub/two.md", "two"), last}
	blocks := []Blocks{{Path: "hand.md", Render: func(string) (map[string]string, error) {
		return map[string]string{"x": "filled"}, nil
	}}}
	gen, err := generate(root, pages, blocks)
	if err != nil {
		t.Fatal(err)
	}
	if got := Stale(root, gen); !reflect.DeepEqual(got, []string{"hand.md", "llms.txt", "one.md", "sub/two.md"}) {
		t.Fatalf("before writing: Stale = %v, want every path", got)
	}
	if err := Write(root, gen); err != nil {
		t.Fatal(err)
	}
	if got := Stale(root, gen); len(got) != 0 {
		t.Fatalf("after writing: Stale = %v, want none", got)
	}
	p := filepath.Join(root, "sub", "two.md")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)-2] ^= 1 // one byte of the body
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Stale(root, gen); !reflect.DeepEqual(got, []string{"sub/two.md"}) {
		t.Fatalf("Stale = %v, want [sub/two.md]", got)
	}
	l := filepath.Join(root, "llms.txt")
	if err := os.WriteFile(l, []byte("# last\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Stale(root, gen); !reflect.DeepEqual(got, []string{"llms.txt", "sub/two.md"}) {
		t.Fatalf("Stale = %v, want [llms.txt sub/two.md]", got)
	}
}

func TestGenerate_RejectsBadRegistrations(t *testing.T) {
	root := t.TempDir()
	noHeader := Page{Path: "a.md", Source: "s", Render: func(string) ([]byte, error) { return []byte("# a\n"), nil }}
	if _, err := generate(root, []Page{noHeader}, nil); err == nil || !strings.Contains(err.Error(), "a.md: does not start with the generated-file header") {
		t.Fatalf("missing header: err = %v", err)
	}
	headerFirst := Page{Path: "b.txt", Source: "s", HeaderLast: true, Render: func(string) ([]byte, error) {
		return []byte(Header("s") + "\n\n# b\n"), nil
	}}
	if _, err := generate(root, []Page{headerFirst}, nil); err == nil || !strings.Contains(err.Error(), "b.txt: does not end with the generated-file header") {
		t.Fatalf("HeaderLast page with the header first: err = %v", err)
	}
	headerLast := Page{Path: "b.txt", Source: "s", HeaderLast: true, Render: func(string) ([]byte, error) {
		return []byte("# b\n\n" + Header("s") + "\n"), nil
	}}
	if _, err := generate(root, []Page{headerLast}, nil); err != nil {
		t.Fatalf("HeaderLast page ending with the header: err = %v", err)
	}
	ok := Page{Path: "a.md", Source: "s", Render: func(string) ([]byte, error) { return []byte(Header("s") + "\n"), nil }}
	if _, err := generate(root, []Page{ok, ok}, nil); err == nil || !strings.Contains(err.Error(), "a.md: registered twice") {
		t.Fatalf("duplicate path: err = %v", err)
	}
}

func TestDocgen_Current(t *testing.T) {
	gen, err := Generate(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	if *docgenWrite {
		if err := Write(repoRoot, gen); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, p := range Stale(repoRoot, gen) {
		t.Errorf("%s is stale: run go generate ./...", p)
	}
}

func TestDocgen_Deterministic(t *testing.T) {
	a, err := Generate(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatal("two Generate runs differ")
	}
	for p, c := range a {
		if strings.Contains(string(c), "\r") {
			t.Errorf("%s has a carriage return", p)
		}
	}
}

func TestCIWorkflows_ListsEveryInput(t *testing.T) {
	page, err := os.ReadFile(filepath.Join(repoRoot, "docs", "reference", "ci-workflows.md"))
	if err != nil {
		t.Fatal(err)
	}
	sections := map[string]string{}
	for _, s := range strings.Split(string(page), "\n## ")[1:] {
		head, body, _ := strings.Cut(s, "\n")
		sections[head] = body
	}
	files, err := filepath.Glob(filepath.Join(repoRoot, ".github", "workflows", "ghyaml-*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no ghyaml-*.yml workflows (err %v)", err)
	}
	var heads []string
	for _, f := range files {
		name := filepath.Base(f)
		heads = append(heads, name)
		var wf struct {
			On struct {
				WorkflowCall struct {
					Inputs map[string]any `yaml:"inputs"`
				} `yaml:"workflow_call"`
			} `yaml:"on"`
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(b, &wf); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		body, ok := sections[name]
		if !ok {
			t.Errorf("ci-workflows.md has no section %q", "## "+name)
			continue
		}
		for in := range wf.On.WorkflowCall.Inputs {
			if !strings.Contains(body, "\n| `"+in+"` |") {
				t.Errorf("ci-workflows.md %s: no row for input %q", name, in)
			}
		}
	}
	sort.Strings(heads)
	var got []string
	for _, l := range strings.Split(string(page), "\n") {
		if h, ok := strings.CutPrefix(l, "## "); ok {
			got = append(got, h)
		}
	}
	if !reflect.DeepEqual(got, heads) {
		t.Errorf("sections %v, want one per workflow in file-name order %v", got, heads)
	}
	if !strings.Contains(sections["ghyaml-plan-apply.yml"], "\n| `kind` | string | no | `user` |") {
		t.Error("ci-workflows.md: the kind input row does not show its default `user`")
	}
}

func TestTable_Escapes(t *testing.T) {
	got := Table([]string{"A", "B"}, [][]string{{"x|y", "line1\nline2\n"}})
	want := "| A | B |\n|---|---|\n| x\\|y | line1<br>line2 |\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestCLIPages_Render(t *testing.T) {
	cmds := []Command{
		{Name: "plan", Summary: "Plan one stack", Usage: "usage: github-yaml plan [flags]\n  -repo string\n", Findings: "a failed --require gate"},
		{Name: "label rename", Summary: "Rename a label", Usage: "usage: github-yaml label rename\n"},
	}
	cli := string(CLIPage(cmds))
	if !strings.HasPrefix(cli, Header(CLISource)+"\n") {
		t.Errorf("cli page does not start with its header:\n%s", cli)
	}
	for _, want := range []string{
		"\n## plan\n\nPlan one stack.\n\n```text\nusage: github-yaml plan [flags]\n  -repo string\n```\n",
		"\n## label rename\n\nRename a label.\n\n```text\nusage: github-yaml label rename\n```\n",
	} {
		if !strings.Contains(cli, want) {
			t.Errorf("cli page lacks %q:\n%s", want, cli)
		}
	}
	ex := string(ExitCodesPage([]ExitCode{{0, "success"}, {1, "findings"}}, cmds))
	if !strings.HasPrefix(ex, Header(ExitCodesSource)+"\n") {
		t.Errorf("exit-codes page does not start with its header:\n%s", ex)
	}
	for _, want := range []string{
		"| `0` | success |\n| `1` | findings |\n",
		"| `plan` | a failed --require gate |\n",
		"| `201` |",
	} {
		if !strings.Contains(ex, want) {
			t.Errorf("exit-codes page lacks %q:\n%s", want, ex)
		}
	}
	if strings.Contains(ex, "| `label rename` |") {
		t.Errorf("exit-codes page lists a command without findings:\n%s", ex)
	}
}

// genBlock returns the content of GEN block name in doc, and whether the
// block is there.
func genBlock(doc, name string) (string, bool) {
	_, rest, ok := strings.Cut(doc, "<!-- BEGIN GEN:"+name+" -->\n")
	if !ok {
		return "", false
	}
	body, _, ok := strings.Cut(rest, "<!-- END GEN -->")
	return body, ok
}

// TestAgents_GENBlocksPresent: the hand-written AGENTS.md and
// CONTRIBUTING.md carry the GEN markers their renderers fill.
func TestAgents_GENBlocksPresent(t *testing.T) {
	gen, err := Generate(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"AGENTS.md", "CONTRIBUTING.md"} {
		if c, ok := genBlock(string(gen[f]), "checks"); !ok || strings.TrimSpace(c) == "" {
			t.Errorf("%s has no filled checks GEN block", f)
		}
	}
	if n, ok := genBlock(string(gen["AGENTS.md"]), "never"); !ok || strings.TrimSpace(n) == "" {
		t.Error("AGENTS.md has no filled never GEN block")
	}
}

// ciMissingChecks returns the commands that are no line of any run: step
// of the workflow ci.
func ciMissingChecks(ci []byte, cmds []string) ([]string, error) {
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(ci, &wf); err != nil {
		return nil, err
	}
	lines := map[string]bool{}
	for _, j := range wf.Jobs {
		for _, st := range j.Steps {
			for _, l := range strings.Split(st.Run, "\n") {
				lines[strings.TrimSpace(l)] = true
			}
		}
	}
	var missing []string
	for _, c := range cmds {
		if !lines[c] {
			missing = append(missing, c)
		}
	}
	return missing, nil
}

// TestChecks_RunByCI: every command the checks block tells a contributor
// to run is a run: line of .github/workflows/ci.yml, so "CI runs these"
// stays true.
func TestChecks_RunByCI(t *testing.T) {
	ci, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	missing, err := ciMissingChecks(ci, checkCommands)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Errorf("checkCommands not run by ci.yml: %q", missing)
	}
	planted := append(append([]string(nil), checkCommands...), "go test -race ./...")
	missing, err = ciMissingChecks(ci, planted)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 1 || missing[0] != "go test -race ./..." {
		t.Errorf("planted command: missing = %q, want [go test -race ./...]", missing)
	}
}
