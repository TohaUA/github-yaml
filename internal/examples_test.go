package internal

import (
	"os"
	"path/filepath"
	"testing"
)

// TestExamplesValidate keeps examples/<name>/ valid config repos: every
// example must pass validate with no errors. Warnings (the $schema header
// version) are allowed, so an engine release does not break the examples.
func TestExamplesValidate(t *testing.T) {
	root := filepath.Join("..", "examples")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n++
		dir := filepath.Join(root, e.Name())
		t.Run(e.Name(), func(t *testing.T) {
			mustValidate(t, dir, "v0.1.0", "examples/"+e.Name())
		})
	}
	if n < 2 {
		t.Fatalf("found %d example directories under %s, want at least 2 (user, org)", n, root)
	}
}
