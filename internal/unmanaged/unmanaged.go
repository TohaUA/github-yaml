// Package unmanaged compares the repositories that exist on GitHub with the
// ones a config repository describes.
package unmanaged

import (
	"slices"
	"strings"
)

// Diff returns the GitHub repositories with no config file (missing) and the
// ones whose config file name differs only by case (caseMismatch, each
// {github, file}). Repository file names must match GitHub's exact case
// because the Terraform stacks key on it. Both results are sorted.
func Diff(onGitHub, inConfig []string) (missing []string, caseMismatch [][2]string) {
	exact := make(map[string]bool, len(inConfig))
	folded := make(map[string]string, len(inConfig))
	for _, n := range inConfig {
		exact[n] = true
		folded[strings.ToLower(n)] = n
	}
	for _, n := range onGitHub {
		if exact[n] {
			continue
		}
		if f, ok := folded[strings.ToLower(n)]; ok {
			caseMismatch = append(caseMismatch, [2]string{n, f})
			continue
		}
		missing = append(missing, n)
	}
	slices.Sort(missing)
	slices.SortFunc(caseMismatch, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	return missing, caseMismatch
}
