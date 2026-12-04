package docgen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPermissionsPage_RendersEveryRow(t *testing.T) {
	b, err := renderPermissions(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	for _, want := range []string{
		Header(permissionsSource) + "\n",
		"## Repository permissions",
		"## Organization permissions",
		"| Metadata | read | read | read | read | repositories, collaborators, rulesets, private vulnerability reporting |",
		"| Issues (PATs: or Pull requests) | read | read and write | read | read and write | labels |",
		"| Self-hosted runners | not stated | not stated | read | read and write | not stated |",
		"| Secrets | none | none | not stated | not stated |",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("permissions.md lacks %q", want)
		}
	}
}

func TestPermissionsPage_RejectsBadData(t *testing.T) {
	cases := map[string]string{
		"bad level":     "tokens: [read-pat, write-pat, read-app, write-app]\npermissions:\n  - {name: A, level: repository, read-pat: write}\n",
		"bad scope":     "tokens: [read-pat, write-pat, read-app, write-app]\npermissions:\n  - {name: A, level: enterprise}\n",
		"unknown field": "tokens: [read-pat, write-pat, read-app, write-app]\npermissions:\n  - {name: A, level: repository, admin-pat: read}\n",
		"tokens":        "tokens: [read-pat]\npermissions: []\n",
		"duplicate":     "tokens: [read-pat, write-pat, read-app, write-app]\npermissions:\n  - {name: A, level: repository}\n  - {name: A, level: repository}\n",
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			f := filepath.Join(root, filepath.FromSlash(permissionsSource))
			if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := renderPermissions(root); err == nil {
				t.Fatal("renderPermissions accepted bad data")
			}
		})
	}
}
