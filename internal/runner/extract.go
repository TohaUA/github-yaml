// Package runner drives OpenTofu for one config repository: it extracts the
// embedded roots, re-executes the CLI inside a single `op run`, runs
// init/plan/apply per stack, and holds the preflight checks, the adopt-clean
// classifier and the state moves behind rename and forget.
package runner

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	githubyaml "github.com/TohaUA/github-yaml"
	"github.com/TohaUA/github-yaml/internal/config"
)

// EngineVersion is the running engine version; the CLI sets it from build
// info. It names the extraction directory.
var EngineVersion = "(devel)"

// cacheDir is $XDG_CACHE_HOME/github-yaml, or ~/.cache/github-yaml.
func cacheDir() (string, error) {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("runner: cache dir: %w", err)
		}
		base = filepath.Join(home, ".cache")
	}
	return filepath.Join(base, "github-yaml"), nil
}

// devVersion reports versions that do not name one fixed tree.
func devVersion(v string) bool {
	return v == "" || v == "(devel)" || v == "(unknown)" || strings.Contains(v, "+dirty")
}

const extractedMarker = ".extracted"

// Extract writes the embedded terraform/ and schema/ trees, with each root's
// backend.tf for state mode (config.StateGit or config.StateS3), to
// $XDG_CACHE_HOME/github-yaml/<version>-<mode>/ and returns that directory. A
// released version is extracted once; a development build ("(devel)") is
// re-extracted on every call, since its tree may have changed.
//
// Either way the tree is written to a temporary directory beside the target
// and renamed into place, so a reader never sees a half-written directory,
// and a complete tree is never removed while another process may use it:
//
//   - released: a target that already holds the marker is used as is, also
//     when another process renamed it into place first;
//   - (devel): a target identical to the fresh extraction is kept; one that
//     differs is first renamed aside, then replaced, then deleted.
//
// A target without the marker (an interrupted older engine) is replaced.
func Extract(version, mode string) (string, error) {
	backend, ok := backendTypes[mode]
	if !ok {
		return "", fmt.Errorf("runner: unknown state mode %q", mode)
	}
	cache, err := cacheDir()
	if err != nil {
		return "", err
	}
	if version == "" {
		version = "(devel)"
	}
	if strings.ContainsAny(version, `/\`) || version == "." || version == ".." {
		return "", fmt.Errorf("runner: unusable engine version %q", version)
	}
	dir := filepath.Join(cache, version+"-"+mode)
	dev := devVersion(version)
	if !dev && complete(dir) {
		return dir, nil
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	tmp, err := os.MkdirTemp(cache, ".extract-")
	if err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	defer os.RemoveAll(tmp) // a no-op once tmp is renamed into place
	if err := writeTree(tmp, backend); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmp, extractedMarker), []byte(version+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	for range 5 {
		rerr := os.Rename(tmp, dir) // fails while dir exists and is not empty
		if rerr == nil {
			return dir, nil
		}
		if complete(dir) && (!dev || sameTree(tmp, dir)) {
			return dir, nil // another process put the same tree in place
		}
		if _, err := os.Stat(dir); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // removed in between: try again
			}
			return "", fmt.Errorf("runner: %w", err)
		}
		// An incomplete tree, or a (devel) tree with other content: move it
		// aside in one rename, so dir is either the old or the new tree.
		old, err := os.MkdirTemp(cache, ".old-")
		if err != nil {
			return "", fmt.Errorf("runner: %w", err)
		}
		if err := os.Rename(dir, filepath.Join(old, "tree")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			os.RemoveAll(old)
			return "", fmt.Errorf("runner: %w (after %v)", err, rerr)
		}
		defer os.RemoveAll(old)
	}
	return "", fmt.Errorf("runner: could not put the engine tree in place at %s", dir)
}

// complete reports whether dir holds a finished extraction.
func complete(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, extractedMarker))
	return err == nil
}

// sameTree reports whether the regular files under a and b, and their
// contents, are the same.
func sameTree(a, b string) bool {
	files := func(root string) (map[string][]byte, error) {
		out := map[string][]byte{}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			if out[rel], err = os.ReadFile(p); err != nil {
				return err
			}
			return nil
		})
		return out, err
	}
	fa, err := files(a)
	if err != nil {
		return false
	}
	fb, err := files(b)
	if err != nil || len(fa) != len(fb) {
		return false
	}
	for k, v := range fa {
		if w, ok := fb[k]; !ok || !bytes.Equal(v, w) {
			return false
		}
	}
	return true
}

// importBlocksSource is the embedded file of each root that holds its import
// blocks, and importBlocksFile the name Extract gives it in the extracted
// root. `tofu test` crashes on a root that contains an import block
// (opentofu/opentofu#4776), so the embedded roots hold none and the suites
// test them without; every plan and apply runs on the extracted root, which
// has them. Move the blocks back into imports.tf once a release at or above
// .opentofu-version fixes #4776.
const (
	importBlocksSource = "imports.blocks.hcl"
	importBlocksFile   = "imports_blocks.tf"
)

// importBlockRoots are the roots whose import blocks and backend.tf Extract
// generates.
var importBlockRoots = []string{"terraform/root/repo", "terraform/root/org"}

// backendTypes maps a state mode to the backend type its roots declare. The
// block is empty: every setting comes from -backend-config (initArgs).
var backendTypes = map[string]string{config.StateGit: "local", config.StateS3: "s3"}

// backendTF is the generated backend.tf of a root for backend type typ.
func backendTF(typ string) []byte {
	return []byte("terraform {\n  backend \"" + typ + "\" {}\n}\n")
}

// writeTree copies terraform/ and schema/ from githubyaml.FS into dst, then
// writes each root's import blocks as importBlocksFile and its backend.tf
// for backend type backend. A local .terraform directory (left by a
// developer's init) is skipped.
func writeTree(dst, backend string) error {
	for _, root := range []string{"terraform", "schema"} {
		err := fs.WalkDir(githubyaml.FS, root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == ".terraform" {
				return fs.SkipDir
			}
			out := filepath.Join(dst, filepath.FromSlash(p))
			if d.IsDir() {
				return os.MkdirAll(out, 0o755)
			}
			b, err := fs.ReadFile(githubyaml.FS, p)
			if err != nil {
				return err
			}
			return os.WriteFile(out, b, 0o644)
		})
		if err != nil {
			return fmt.Errorf("runner: extract %s: %w", root, err)
		}
	}
	for _, root := range importBlockRoots {
		b, err := fs.ReadFile(githubyaml.FS, root+"/"+importBlocksSource)
		if err != nil {
			return fmt.Errorf("runner: extract import blocks: %w", err)
		}
		if err := os.WriteFile(filepath.Join(dst, filepath.FromSlash(root), importBlocksFile), b, 0o644); err != nil {
			return fmt.Errorf("runner: extract import blocks: %w", err)
		}
		if err := os.WriteFile(filepath.Join(dst, filepath.FromSlash(root), "backend.tf"), backendTF(backend), 0o644); err != nil {
			return fmt.Errorf("runner: extract backend: %w", err)
		}
	}
	return nil
}
