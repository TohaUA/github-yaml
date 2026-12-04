package githubyaml

import (
	"io/fs"
	"path"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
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

// embedLockViolations returns the module lock files in fsys. A module carries
// no .terraform.lock.hcl (.gitignore); `tofu init` inside a module writes one,
// and all:terraform would then ship it in the binary.
func embedLockViolations(fsys fs.FS) []string {
	found, err := fs.Glob(fsys, "terraform/modules/*/.terraform.lock.hcl")
	if err != nil {
		return []string{err.Error()}
	}
	return found
}

func TestEmbedHasNoModuleLockFile(t *testing.T) {
	for _, p := range embedLockViolations(FS) {
		t.Errorf("embedded tree contains module lock file %s; delete it (a module carries none)", p)
	}
	roots, err := fs.Glob(FS, "terraform/root/*")
	if err != nil || len(roots) == 0 {
		t.Fatalf("no terraform/root/* in FS (err %v)", err)
	}
	for _, r := range roots {
		if _, err := fs.Stat(FS, r+"/.terraform.lock.hcl"); err != nil {
			t.Errorf("%s has no embedded .terraform.lock.hcl (the roots pin the provider): %v", r, err)
		}
	}
}

func TestEmbedLockViolations_FindsPlantedModuleLock(t *testing.T) {
	fsys := fstest.MapFS{
		"terraform/modules/repository/.terraform.lock.hcl": {},
		"terraform/modules/repository/main.tf":             {},
		"terraform/root/repo/.terraform.lock.hcl":          {},
	}
	got := embedLockViolations(fsys)
	if want := []string{"terraform/modules/repository/.terraform.lock.hcl"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("embedLockViolations = %v, want %v", got, want)
	}
}
