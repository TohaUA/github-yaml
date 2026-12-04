package docgen

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// A GEN block in a hand-written file is the line `<!-- BEGIN GEN:<name> -->`,
// generated lines, and the line `<!-- END GEN -->`. Marker lines may be
// indented; everything between them belongs to the generator.
var (
	beginRe = regexp.MustCompile(`^\s*<!-- BEGIN GEN:([a-z0-9][a-z0-9-]*) -->\s*$`)
	endRe   = regexp.MustCompile(`^\s*<!-- END GEN -->\s*$`)
)

// ReplaceBlocks replaces the content of every GEN block in doc with
// blocks[name], followed by a newline when it lacks one. It fails on a BEGIN
// with no END, an END with no BEGIN, a nested BEGIN, a block with no
// renderer, a renderer with no block, and a block name used twice.
func ReplaceBlocks(doc []byte, blocks map[string]string) ([]byte, error) {
	lines := strings.SplitAfter(string(doc), "\n")
	var out strings.Builder
	seen := map[string]bool{}
	open, openLine := "", 0
	for i, l := range lines {
		n := i + 1
		text := strings.TrimSuffix(l, "\n")
		if m := beginRe.FindStringSubmatch(text); m != nil {
			name := m[1]
			if open != "" {
				return nil, fmt.Errorf("line %d: GEN block %q begins inside GEN block %q", n, name, open)
			}
			if seen[name] {
				return nil, fmt.Errorf("line %d: duplicate GEN block %q", n, name)
			}
			content, ok := blocks[name]
			if !ok {
				return nil, fmt.Errorf("line %d: GEN block %q has no renderer", n, name)
			}
			seen[name] = true
			open, openLine = name, n
			out.WriteString(l)
			if content != "" {
				out.WriteString(content)
				if !strings.HasSuffix(content, "\n") {
					out.WriteString("\n")
				}
			}
			continue
		}
		if endRe.MatchString(text) {
			if open == "" {
				return nil, fmt.Errorf("line %d: END GEN without a BEGIN", n)
			}
			open = ""
			out.WriteString(l)
			continue
		}
		if open == "" {
			out.WriteString(l)
		}
	}
	if open != "" {
		return nil, fmt.Errorf("GEN block %q (line %d) has no END", open, openLine)
	}
	var missing []string
	for name := range blocks {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("renderer %q has no GEN block in the document", missing[0])
	}
	return []byte(out.String()), nil
}
