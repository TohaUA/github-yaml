package docgen

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const permissionsSource = "docs/data/permissions.yaml"

func init() {
	register(Page{Path: "docs/reference/permissions.md", Source: permissionsSource, Render: renderPermissions})
}

// permTokenOrder is the column order of the data file's tokens.
var permTokenOrder = []string{"read-pat", "write-pat", "read-app", "write-app"}

type permission struct {
	Name     string `yaml:"name"`
	Level    string `yaml:"level"`
	Or       string `yaml:"or"`
	ReadPAT  string `yaml:"read-pat"`
	WritePAT string `yaml:"write-pat"`
	ReadApp  string `yaml:"read-app"`
	WriteApp string `yaml:"write-app"`
	For      string `yaml:"for"`
}

// loadPermissions reads and validates docs/data/permissions.yaml.
func loadPermissions(root string) ([]permission, error) {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(permissionsSource)))
	if err != nil {
		return nil, err
	}
	var d struct {
		Tokens      []string     `yaml:"tokens"`
		Permissions []permission `yaml:"permissions"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil {
		return nil, err
	}
	if strings.Join(d.Tokens, ",") != strings.Join(permTokenOrder, ",") {
		return nil, fmt.Errorf("tokens = %v, want %v", d.Tokens, permTokenOrder)
	}
	seen := map[string]bool{}
	for _, p := range d.Permissions {
		key := p.Level + "/" + p.Name
		if p.Name == "" || (p.Level != "repository" && p.Level != "organization") {
			return nil, fmt.Errorf("%q: needs a name and level repository or organization", key)
		}
		if seen[key] {
			return nil, fmt.Errorf("%q: listed twice", key)
		}
		seen[key] = true
		for _, v := range []string{p.ReadPAT, p.WritePAT, p.ReadApp, p.WriteApp} {
			switch v {
			case "read", "read and write", "none", "":
			default:
				return nil, fmt.Errorf("%q: level %q is not read, read and write, none or \"\"", key, v)
			}
		}
	}
	return d.Permissions, nil
}

// stated renders an empty value as "not stated".
func stated(s string) string {
	if s == "" {
		return "not stated"
	}
	return s
}

// renderPermissions renders docs/reference/permissions.md: one table per
// permission level, rows in data order.
func renderPermissions(root string) ([]byte, error) {
	ps, err := loadPermissions(root)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString(Header(permissionsSource) + "\n\n# Token permissions\n\n")
	b.WriteString("The fine-grained permissions of the four CI tokens. A user's config repository uses two fine-grained PATs, ")
	b.WriteString("read and write ([CI for config repositories, Tokens](../ci.md#tokens)); an organization's uses two GitHub Apps, ")
	b.WriteString("read and write ([CI for config repositories, Organizations](../ci.md#organizations)). ")
	b.WriteString("`none`: a source says the token does not need the permission. `not stated`: no engine doc states it for that token.\n")
	for _, level := range []string{"repository", "organization"} {
		var rows [][]string
		for _, p := range ps {
			if p.Level != level {
				continue
			}
			name := p.Name
			if p.Or != "" {
				name += " (PATs: or " + p.Or + ")"
			}
			rows = append(rows, []string{name, stated(p.ReadPAT), stated(p.WritePAT), stated(p.ReadApp), stated(p.WriteApp), stated(p.For)})
		}
		if rows == nil {
			continue
		}
		fmt.Fprintf(&b, "\n## %s%s permissions\n\n", strings.ToUpper(level[:1]), level[1:])
		b.WriteString(Table([]string{"Permission", "read PAT", "write PAT", "read App", "write App", "For"}, rows))
	}
	return []byte(b.String()), nil
}
