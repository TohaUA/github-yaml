package repofile

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"gopkg.in/yaml.v3"
)

// OrgRulesetNames reads dir/org/rulesets.yaml: the ruleset names, sorted,
// and whether the file exists (an absent file manages nothing; a present
// one, even {} or comments only, is authoritative).
func OrgRulesetNames(dir string) (names []string, present bool, err error) {
	p := filepath.Join(dir, "org", "rulesets.yaml")
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var doc map[string]yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, true, fmt.Errorf("%s: %w", p, err)
	}
	return slices.Sorted(maps.Keys(doc)), true, nil
}
