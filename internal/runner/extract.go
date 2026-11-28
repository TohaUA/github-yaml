// Package runner drives Terraform for one config repository: it extracts the
// embedded roots, re-executes the CLI inside a single `op run`, runs
// init/plan/apply per stack, and holds the preflight checks, the adopt-clean
// classifier and the state moves behind rename and forget.
package runner

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	githubyaml "github.com/TohaUA/github-yaml"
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

// Extract writes the embedded terraform/ and schema/ trees to
// $XDG_CACHE_HOME/github-yaml/<version>/ and returns that directory. A
// released version is extracted once; a development build ("(devel)") is
// re-extracted on every call, since its tree may have changed. The tree is
// written to a temporary sibling and renamed into place, so a reader never
// sees a half-written directory.
func Extract(version string) (string, error) {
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
	dir := filepath.Join(cache, version)
	if !devVersion(version) {
		if _, err := os.Stat(filepath.Join(dir, extractedMarker)); err == nil {
			return dir, nil
		}
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	tmp, err := os.MkdirTemp(cache, ".extract-")
	if err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	defer os.RemoveAll(tmp)
	if err := writeTree(tmp); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmp, extractedMarker), []byte(version+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		// Another process may have won the race for a released version.
		if _, serr := os.Stat(filepath.Join(dir, extractedMarker)); serr == nil {
			return dir, nil
		}
		return "", fmt.Errorf("runner: %w", err)
	}
	return dir, nil
}

// writeTree copies terraform/ and schema/ from githubyaml.FS into dst. A
// local .terraform directory (left by a developer's init) is skipped.
func writeTree(dst string) error {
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
	return nil
}
