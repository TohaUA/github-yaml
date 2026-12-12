package dependabot

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// OverrideDir is the config-root folder that holds one dependabot/<repo>.yaml
// override per repository.
const OverrideDir = "dependabot"

// ErrBothPlaces reports a repository configured both in dependabot/<repo>.yaml
// and in dependabot-policy.yaml repositories.
var ErrBothPlaces = errors.New("configured in both dependabot/ and dependabot-policy.yaml repositories")

// OverrideFile finds dependabot/<repo>.yaml by an exact, case-sensitive name
// match in the directory listing, so a case-insensitive disk resolves the
// same as a case-sensitive one. rel is a slash path relative to dir.
func OverrideFile(dir, repo string) (rel string, ok bool, err error) {
	entries, err := os.ReadDir(filepath.Join(dir, OverrideDir))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	want := repo + ".yaml"
	for _, e := range entries {
		if e.Name() == want && !e.IsDir() {
			return path.Join(OverrideDir, want), true, nil
		}
	}
	return "", false, nil
}

// ReadOverride decodes dependabot/<repo>.yaml. An empty or comment-only file
// is found but overrides nothing.
func ReadOverride(dir, repo string) (Rules, bool, error) {
	rel, ok, err := OverrideFile(dir, repo)
	if err != nil || !ok {
		return Rules{}, false, err
	}
	f, err := os.Open(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		return Rules{}, false, fmt.Errorf("%s: %w", rel, err)
	}
	defer f.Close()
	var rules Rules
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&rules); errors.Is(err, io.EOF) {
		return Rules{}, true, nil
	} else if err != nil {
		return Rules{}, false, fmt.Errorf("%s: %w", rel, err)
	}
	return rules, true, nil
}

// LegacyRepositories lists the keys of dependabot-policy.yaml repositories,
// sorted. A missing policy file lists none.
func LegacyRepositories(dir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "dependabot-policy.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var policy struct {
		Repositories map[string]yaml.Node `yaml:"repositories"`
	}
	if err := yaml.Unmarshal(data, &policy); err != nil {
		return nil, fmt.Errorf("dependabot-policy.yaml: %w", err)
	}
	if len(policy.Repositories) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(policy.Repositories))
	for name := range policy.Repositories {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// OverrideNames lists <n> for every file dependabot/<n>.yaml, sorted.
// Subdirectories and other extensions are not overrides.
func OverrideNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(dir, OverrideDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}
