package githubyaml

import (
	"io/fs"
	"path"
	"strings"
	"testing"
)

// all:terraform would embed a local .terraform/ (provider binaries) or state
// files if a developer ran terraform inside the tree.
func TestEmbedHasNoTerraformDirs(t *testing.T) {
	err := fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path.Base(p) == ".terraform" {
			t.Errorf("embedded tree contains %s", p)
		}
		if !d.IsDir() && strings.Contains(path.Base(p), ".tfstate") {
			t.Errorf("embedded tree contains state file %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
