package runner

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/config"
)

// importBlockRe matches the start of a top-level import block.
var importBlockRe = regexp.MustCompile(`(?m)^import\s*\{`)

// The roots' import blocks are embedded as terraform/root/<kind>/
// imports.blocks.hcl (tofu test crashes on a root with import blocks,
// opentofu/opentofu#4776) and Extract writes them into the extracted root as
// imports_blocks.tf, byte for byte, so every plan and apply has them.
func TestExtract_WritesImportBlocks(t *testing.T) {
	setup(t)
	dir, err := Extract("v1.2.3", config.StateS3)
	if err != nil {
		t.Fatal(err)
	}
	var all string
	for _, kind := range []string{"repo", "org"} {
		src := "terraform/root/" + kind + "/" + importBlocksSource
		want, err := fs.ReadFile(githubyaml.FS, src)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(importBlockRe.FindAll(want, -1)); n == 0 {
			t.Fatalf("%s holds no import block", src)
		}
		got, err := os.ReadFile(filepath.Join(dir, "terraform", "root", kind, importBlocksFile))
		if err != nil {
			t.Fatalf("extracted %s root: %v", kind, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("extracted %s/%s differs from embedded %s", kind, importBlocksFile, src)
		}
		all += string(want)

		// No embedded .tf file of the root holds an import block: they all
		// live in the generated file.
		entries, err := fs.ReadDir(githubyaml.FS, "terraform/root/"+kind)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() || path.Ext(e.Name()) != ".tf" {
				continue
			}
			b, err := fs.ReadFile(githubyaml.FS, "terraform/root/"+kind+"/"+e.Name())
			if err != nil {
				t.Fatal(err)
			}
			if importBlockRe.Match(b) {
				t.Errorf("embedded terraform/root/%s/%s holds an import block; it belongs in %s", kind, e.Name(), importBlocksSource)
			}
		}
	}
	// Every keyed section the gates report has its import target, and so
	// does repo custom_properties, which the engine checks itself
	// (repoUnlistedProperties) instead of the unmanaged output.
	for _, p := range append(unmanagedAddresses, [2]string{"custom_properties", "module.repository.github_repository_custom_property.this"}) {
		if !strings.Contains(all, "to       = "+p[1]+"[each.key]") {
			t.Errorf("no import block targets %s[each.key] (section %s)", p[1], p[0])
		}
	}
}

// `tofu validate` accepts both extracted roots with their generated import
// blocks. Needs the real tofu on PATH (and network for the provider).
func TestExtract_ImportBlocksValidate(t *testing.T) {
	tofu, err := exec.LookPath(tofuBin)
	if err != nil {
		t.Skip("tofu not on PATH")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir, err := Extract("v1.2.3", config.StateS3)
	if err != nil {
		t.Fatal(err)
	}
	plugins := t.TempDir()
	for _, kind := range []string{"repo", "org"} {
		t.Run(kind, func(t *testing.T) {
			root := filepath.Join(dir, "terraform", "root", kind)
			if _, err := os.Stat(filepath.Join(root, importBlocksFile)); err != nil {
				t.Fatal(err)
			}
			env := append(os.Environ(), "TF_DATA_DIR="+t.TempDir(), "TF_PLUGIN_CACHE_DIR="+plugins, "TF_IN_AUTOMATION=1",
				"GITHUB_APP_ID=1", "GITHUB_APP_INSTALLATION_ID=1", "GITHUB_APP_PEM_FILE=dummy")
			for _, args := range [][]string{
				{"init", "-backend=false", "-input=false", "-lockfile=readonly", "-no-color"},
				{"validate", "-no-color"},
			} {
				cmd := exec.Command(tofu, append([]string{"-chdir=" + root}, args...)...)
				cmd.Env = env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("tofu %s: %v\n%s", args[0], err, out)
				}
			}
		})
	}
}
