package docfacts

// The token permissions of docs/data/permissions.yaml (the source of
// docs/reference/permissions.md) checked against the three hand copies that
// state them: the PAT table of the engine README, the same table in the
// rendered config README, and the App paragraphs of docs/ci.md
// "Organizations". A drift in any copy, or in the data, fails here.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const permDataPath = "docs/data/permissions.yaml"

// permTokens are the four tokens of the data file, in column order.
var permTokens = []string{"read-pat", "write-pat", "read-app", "write-app"}

// permLevels are the values a token's cell may hold; "" = no source states it.
var permLevels = map[string]bool{"read": true, "read and write": true, "none": true, "": true}

type permRow struct {
	Name     string `yaml:"name"`
	Level    string `yaml:"level"`
	Or       string `yaml:"or"`
	ReadPAT  string `yaml:"read-pat"`
	WritePAT string `yaml:"write-pat"`
	ReadApp  string `yaml:"read-app"`
	WriteApp string `yaml:"write-app"`
	For      string `yaml:"for"`
}

type permData struct {
	Tokens      []string  `yaml:"tokens"`
	Permissions []permRow `yaml:"permissions"`
}

// permLoad reads and validates the data file.
func permLoad(t *testing.T) permData {
	t.Helper()
	var d permData
	dec := yaml.NewDecoder(bytes.NewReader([]byte(engineRead(t, permDataPath))))
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil {
		t.Fatalf("%s: %v", permDataPath, err)
	}
	if strings.Join(d.Tokens, ",") != strings.Join(permTokens, ",") {
		t.Fatalf("%s: tokens = %v, want %v", permDataPath, d.Tokens, permTokens)
	}
	seen := map[string]bool{}
	for _, p := range d.Permissions {
		key := p.Level + "/" + p.Name
		if p.Name == "" || (p.Level != "repository" && p.Level != "organization") || seen[key] {
			t.Fatalf("%s: bad or duplicate row %q", permDataPath, key)
		}
		seen[key] = true
		for _, v := range []string{p.ReadPAT, p.WritePAT, p.ReadApp, p.WriteApp} {
			if !permLevels[v] {
				t.Fatalf("%s: %s: level %q is not one of read, read and write, none, \"\"", permDataPath, key, v)
			}
		}
	}
	return d
}

// permGrant reports whether a cell grants something.
func permGrant(v string) bool { return v == "read" || v == "read and write" }

// permTableHeader is the header line of the PAT table in both READMEs.
const permTableHeader = "| Permission | read PAT | write PAT | For |"

// permTable returns the first three cells (Permission, read PAT, write PAT)
// of each row of the PAT table in doc, or nil when doc has no such table.
func permTable(doc string) [][3]string {
	lines := strings.Split(doc, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != permTableHeader {
			continue
		}
		var rows [][3]string
		for _, r := range lines[i+2:] {
			r = strings.TrimSpace(r)
			if !strings.HasPrefix(r, "|") {
				break
			}
			c := strings.Split(strings.Trim(r, "|"), "|")
			if len(c) < 3 {
				continue
			}
			rows = append(rows, [3]string{strings.TrimSpace(c[0]), strings.TrimSpace(c[1]), strings.TrimSpace(c[2])})
		}
		return rows
	}
	return nil
}

// permParen matches a parenthetical aside with no nested parentheses.
var permParen = regexp.MustCompile(`\s*\([^()]*\)`)

// permCellLevel is a table cell's level with its parenthetical aside
// removed: "read and write (GitHub shows ...)" is "read and write".
func permCellLevel(cell string) string {
	return strings.TrimSpace(permParen.ReplaceAllString(cell, ""))
}

// permTableName is the Permission cell the READMEs print for a row.
func permTableName(p permRow) string {
	if p.Or != "" {
		return p.Name + " (or " + p.Or + ")"
	}
	return p.Name
}

// permTableDiff compares a PAT table with the data: the table must list,
// in data order, exactly the repository permissions that grant either PAT
// something, with both PAT levels equal. Each finding names its row.
func permTableDiff(d permData, rows [][3]string) []string {
	want := map[string]permRow{}
	var order []string
	for _, p := range d.Permissions {
		if p.Level == "repository" && (permGrant(p.ReadPAT) || permGrant(p.WritePAT)) {
			want[permTableName(p)] = p
			order = append(order, permTableName(p))
		}
	}
	var out []string
	seen := map[string]bool{}
	var got []string
	for _, r := range rows {
		name := r[0]
		got = append(got, name)
		p, ok := want[name]
		if !ok {
			out = append(out, fmt.Sprintf("row %q: not in %s", name, permDataPath))
			continue
		}
		seen[name] = true
		if l := permCellLevel(r[1]); l != p.ReadPAT {
			out = append(out, fmt.Sprintf("row %q: read PAT is %q, data says %q", name, l, p.ReadPAT))
		}
		if l := permCellLevel(r[2]); l != p.WritePAT {
			out = append(out, fmt.Sprintf("row %q: write PAT is %q, data says %q", name, l, p.WritePAT))
		}
	}
	for _, n := range order {
		if !seen[n] {
			out = append(out, fmt.Sprintf("row %q: in %s, missing from the table", n, permDataPath))
		}
	}
	if len(out) == 0 && strings.Join(got, "\n") != strings.Join(order, "\n") {
		out = append(out, fmt.Sprintf("rows in order %q, data order is %q", got, order))
	}
	return out
}

// permNeither is the sentence both READMEs state for the permissions
// neither PAT needs: "Neither PAT needs A or B".
func permNeither(d permData) string {
	var names []string
	for _, p := range d.Permissions {
		if p.ReadPAT == "none" && p.WritePAT == "none" {
			names = append(names, p.Name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "Neither PAT needs " + strings.Join(names, " or ")
}

func TestPermissionsData_MatchesReadmeTables(t *testing.T) {
	d := permLoad(t)
	docs := map[string]string{"docs/ci.md": engineRead(t, "docs/ci.md")}
	goldens, err := filepath.Glob(filepath.Join("..", "scaffold", "testdata", "init_*", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range goldens {
		b, err := os.ReadFile(g)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), permTableHeader) {
			docs[filepath.ToSlash(g)] = string(b)
		}
	}
	// The variants that render the table; a template change that drops it
	// from one of them fails here instead of leaving it unchecked.
	for _, v := range []string{"init_user_git_private", "init_user_git_public"} {
		if _, ok := docs["../scaffold/testdata/"+v+"/README.md"]; !ok {
			t.Errorf("golden %s has no PAT table (%s)", v, permTableHeader)
		}
	}
	neither := permNeither(d)
	if neither == "" {
		t.Errorf("%s: no permission with read-pat and write-pat none", permDataPath)
	}
	names := make([]string, 0, len(docs))
	for n := range docs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		rows := permTable(docs[n])
		if rows == nil {
			t.Errorf("%s: no PAT table (%s)", n, permTableHeader)
			continue
		}
		for _, f := range permTableDiff(d, rows) {
			t.Errorf("%s: %s", n, f)
		}
		if !strings.Contains(engineFlat(docs[n]), neither) {
			t.Errorf("%s: does not say %q", n, neither)
		}
	}
}

// permApps are the bold leads of the App paragraphs in docs/ci.md and the
// data token each one states.
var permApps = []struct{ lead, token string }{
	{"**Read App permissions.**", "read-app"},
	{"**Write App permissions.**", "write-app"},
}

// permAppParse reads one App paragraph ("Repository: Metadata read, ...
// Organization: Administration read, ...") into level -> name -> level.
// Parenthetical asides are dropped; "Contents: read and write" is read as
// Contents with level read and write.
func permAppParse(para string) (map[string]map[string]string, error) {
	s := permParen.ReplaceAllString(engineFlat(para), "")
	out := map[string]map[string]string{}
	for _, part := range []struct{ label, level, end string }{
		{"Repository: ", "repository", ". Organization: "},
		{"Organization: ", "organization", "."},
	} {
		i := strings.Index(s, part.label)
		if i < 0 {
			return nil, fmt.Errorf("no %q", part.label)
		}
		rest := s[i+len(part.label):]
		j := strings.Index(rest, part.end)
		if j < 0 {
			return nil, fmt.Errorf("%q has no end %q", part.label, part.end)
		}
		out[part.level] = map[string]string{}
		for _, item := range strings.Split(rest[:j], ", ") {
			var name, level string
			for _, l := range []string{" read and write", " read", " none"} {
				if strings.HasSuffix(item, l) {
					name, level = strings.TrimSuffix(strings.TrimSuffix(item, l), ":"), l[1:]
					break
				}
			}
			if name == "" {
				return nil, fmt.Errorf("%s permission %q has no level", part.level, item)
			}
			out[part.level][name] = level
		}
	}
	return out, nil
}

// permAppDiff compares one App's parsed paragraph with the data token, both
// ways. Each finding names the permission.
func permAppDiff(d permData, token string, got map[string]map[string]string) []string {
	var out []string
	want := map[string]bool{}
	for _, p := range d.Permissions {
		v := map[string]string{"read-app": p.ReadApp, "write-app": p.WriteApp}[token]
		if v == "" {
			continue
		}
		want[p.Level+"/"+p.Name] = true
		if g, ok := got[p.Level][p.Name]; !ok {
			out = append(out, fmt.Sprintf("%s %s %s: in %s, not in docs/ci.md", token, p.Level, p.Name, permDataPath))
		} else if g != v {
			out = append(out, fmt.Sprintf("%s %s %s: docs/ci.md says %q, data says %q", token, p.Level, p.Name, g, v))
		}
	}
	for level, m := range got {
		for name := range m {
			if !want[level+"/"+name] {
				out = append(out, fmt.Sprintf("%s %s %s: in docs/ci.md, not in %s", token, level, name, permDataPath))
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestPermissionsData_MatchesAppParagraphs(t *testing.T) {
	d := permLoad(t)
	sec := engineSection(t, "docs/ci.md", "## Organizations")
	for _, a := range permApps {
		i := strings.Index(sec, a.lead)
		if i < 0 {
			t.Errorf("docs/ci.md Organizations: no %q", a.lead)
			continue
		}
		para := sec[i+len(a.lead):]
		if j := strings.Index(para, "**"); j >= 0 {
			para = para[:j]
		}
		got, err := permAppParse(para)
		if err != nil {
			t.Errorf("docs/ci.md %s %v", a.lead, err)
			continue
		}
		for _, f := range permAppDiff(d, a.token, got) {
			t.Error(f)
		}
	}
}

func TestPermTable_ReportsMismatch(t *testing.T) {
	d := permLoad(t)
	b, err := os.ReadFile(filepath.Join("testdata", "permissions", "mismatch.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := permTable(string(b))
	if rows == nil {
		t.Fatal("mismatch.md: no PAT table")
	}
	got := permTableDiff(d, rows)
	want := []string{`row "Variables": write PAT is "read", data says "read and write"`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("permTableDiff = %q, want %q", got, want)
	}
}

func TestPermApp_ReportsMismatch(t *testing.T) {
	d := permLoad(t)
	// The read App paragraph with Variables raised to read and write and an
	// extra Packages permission planted.
	para := "Repository: Metadata read, Administration read, Actions read, " +
		"Contents: read and write (GitHub shows merge settings only to contents:write), " +
		"Issues read, Variables read and write, Pages read, Packages read. " +
		"Organization: Administration read, Members read, Self-hosted runners read. Install it."
	got, err := permAppParse(para)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`read-app repository Packages: in docs/ci.md, not in docs/data/permissions.yaml`,
		`read-app repository Variables: docs/ci.md says "read and write", data says "read"`,
	}
	if diff := permAppDiff(d, "read-app", got); strings.Join(diff, "\n") != strings.Join(want, "\n") {
		t.Fatalf("permAppDiff = %q, want %q", diff, want)
	}
}
