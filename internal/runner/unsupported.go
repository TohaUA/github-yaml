package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/statestore"
)

// UnsupportedFile is the baseline of what export reports as unsupported:
// sorted `<stack>: <entry>` lines (`repos/<r>` or `org`). `export
// --check-unsupported` compares it with live GitHub. Where it lives is
// UnsupportedPath.
const UnsupportedFile = "unsupported.txt"

// errNoBaseline: a public config repo without a state clone has nowhere to
// keep the baseline (it is never written into the public config repo).
var errNoBaseline = errors.New(UnsupportedFile + ": a public config repo keeps it in the state repository, which needs state.mode git")

// UnsupportedPath is where the unsupported baseline of cfg lives (design
// "Decisions after plan drafting" 1):
//
//   - scope public: <state clone>/<state path>/unsupported.txt in store, the
//     state repository checkout, committed with every state commit
//     (statePaths) and never written into the public config repo, whose
//     listing names Actions secrets and webhooks. With no store (state mode
//     s3) it is "", which ReadUnsupported and WriteUnsupported refuse;
//   - any other scope: <config dir>/unsupported.txt, committed by the owner.
func UnsupportedPath(cfg config.Config, store *statestore.Store) string {
	if store == nil {
		return unsupportedPath(cfg.Scope(), cfg.Dir, nil)
	}
	return unsupportedPath(cfg.Scope(), cfg.Dir, store)
}

// unsupportedPath is UnsupportedPath for a scope, a config dir and the
// engine's state store (nil in state mode s3).
func unsupportedPath(scope, dir string, store interface{ File(key string) string }) string {
	if scope != config.ScopePublic {
		return filepath.Join(dir, UnsupportedFile)
	}
	if store == nil {
		return ""
	}
	return store.File(UnsupportedFile)
}

// statePaths is keys plus, in scope public, the unsupported baseline: the
// paths (relative to the state path) of a state commit.
func statePaths(cfg config.Config, keys []string) []string {
	if cfg.Scope() != config.ScopePublic {
		return keys
	}
	return append(slices.Clone(keys), UnsupportedFile)
}

// ReadUnsupported returns the lines of the baseline at path
// (UnsupportedPath); ok is false when the file does not exist.
func ReadUnsupported(path string) (lines []string, ok bool, err error) {
	if path == "" {
		return nil, false, errNoBaseline
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines, true, nil
}

// UnsupportedText is lines sorted, one per line; no lines is the empty file.
func UnsupportedText(lines []string) []byte {
	lines = slices.Clone(lines)
	slices.Sort(lines)
	if len(lines) == 0 {
		return []byte{}
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// WriteUnsupported writes the sorted baseline to path (UnsupportedPath).
func WriteUnsupported(path string, lines []string) error {
	if path == "" {
		return errNoBaseline
	}
	return os.WriteFile(path, UnsupportedText(lines), 0o644)
}

// UnsupportedStack is the `<stack>` of a baseline line.
func UnsupportedStack(line string) string {
	s, _, _ := strings.Cut(line, ": ")
	return s
}

// rewriteUnsupported maps every line of the baseline at path
// (unsupportedPath) through f (dropping it when f returns false) and
// rewrites the file sorted. A missing file stays missing, and so does one
// with no location ("": scope public in state mode s3).
func rewriteUnsupported(path string, f func(line string) (string, bool)) (bool, error) {
	if path == "" {
		return false, nil
	}
	lines, ok, err := ReadUnsupported(path)
	if err != nil || !ok {
		return false, err
	}
	var out []string
	for _, l := range lines {
		if n, keep := f(l); keep {
			out = append(out, n)
		}
	}
	return true, WriteUnsupported(path, out)
}

// UnsupportedKey is the `<stack>: <what>` of a baseline line, where <what>
// is the text up to the next ": ", and whether the rest says the token could
// not read it (`not readable …`, export's unreadable). An environment's
// count line `environment <env>: secrets: N (…)` (and `variables`) keys as
// its unreadable twin `environment <env> secrets: not readable …` does.
func UnsupportedKey(line string) (key string, unreadable bool) {
	stack, rest, _ := strings.Cut(line, ": ")
	what, tail, _ := strings.Cut(rest, ": ")
	if strings.HasPrefix(what, "environment ") {
		for _, k := range []string{"secrets", "variables"} {
			if strings.HasPrefix(tail, k+": ") {
				what += " " + k
				tail = strings.TrimPrefix(tail, k+": ")
			}
		}
	}
	return stack + ": " + what, strings.HasPrefix(tail, "not readable")
}

// unreadableKeys is the set of keys lines report as not readable.
func unreadableKeys(lines []string) map[string]bool {
	m := map[string]bool{}
	for _, l := range lines {
		if k, u := UnsupportedKey(l); u {
			m[k] = true
		}
	}
	return m
}

// DiffUnsupported is export --check-unsupported: the live lines the
// baseline lacks and the baseline lines live lacks. A count the token
// cannot read is unknown (Q1), never a difference: an unreadable line is
// not reported, and neither is a line whose key the other side reports as
// unreadable. skipped is those keys (UnsupportedKey), sorted, each once:
// what either side could not read and the comparison therefore left out, so
// the caller can say where it was blind.
func DiffUnsupported(base, live []string) (added, removed, skipped []string) {
	ub, ul := unreadableKeys(base), unreadableKeys(live)
	onlyIn := func(lines, other []string, hidden map[string]bool) (out []string) {
		for _, l := range lines {
			k, u := UnsupportedKey(l)
			if !u && !hidden[k] && !slices.Contains(other, l) {
				out = append(out, l)
			}
		}
		return out
	}
	for k := range ub {
		skipped = append(skipped, k)
	}
	for k := range ul {
		if !ub[k] {
			skipped = append(skipped, k)
		}
	}
	slices.Sort(skipped)
	return onlyIn(live, base, ub), onlyIn(base, live, ul), skipped
}

// MergeUnsupported is the baseline export --check-unsupported --update
// writes: the live lines, except that where live cannot read a count the
// baseline knows, the baseline's known line is kept. An unreadable baseline
// line is replaced by the live line for its key, or dropped when live has
// none. The result is sorted.
func MergeUnsupported(base, live []string) []string {
	known := map[string]bool{}
	for _, l := range base {
		if k, u := UnsupportedKey(l); !u {
			known[k] = true
		}
	}
	ul := unreadableKeys(live)
	var out []string
	for _, l := range live {
		if k, u := UnsupportedKey(l); !u || !known[k] {
			out = append(out, l)
		}
	}
	for _, l := range base {
		if k, u := UnsupportedKey(l); !u && ul[k] {
			out = append(out, l)
		}
	}
	slices.Sort(out)
	return out
}

// OrphanedUnsupported is the lines of base whose stack (UnsupportedStack)
// is not in stacks, sorted: baseline lines for a stack the config repo has
// no file for, such as those an adopt pull request closed unmerged left
// behind. export --check-unsupported reports them as their own verdict;
// --update drops them (MergeUnsupported keeps only what live reports).
func OrphanedUnsupported(base []string, stacks []string) []string {
	var out []string
	for _, l := range base {
		if !slices.Contains(stacks, UnsupportedStack(l)) {
			out = append(out, l)
		}
	}
	slices.Sort(out)
	return out
}
