package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// UnsupportedFile is the committed baseline of what export reports as
// unsupported, relative to the config dir: sorted `<stack>: <entry>` lines
// (`repos/<r>` or `org`). `export --check-unsupported` compares it with live
// GitHub.
const UnsupportedFile = "unsupported.txt"

// ReadUnsupported returns the baseline's lines; ok is false when the file
// does not exist.
func ReadUnsupported(dir string) (lines []string, ok bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, UnsupportedFile))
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

// WriteUnsupported writes the sorted baseline.
func WriteUnsupported(dir string, lines []string) error {
	return os.WriteFile(filepath.Join(dir, UnsupportedFile), UnsupportedText(lines), 0o644)
}

// UnsupportedStack is the `<stack>` of a baseline line.
func UnsupportedStack(line string) string {
	s, _, _ := strings.Cut(line, ": ")
	return s
}

// rewriteUnsupported maps every baseline line through f (dropping it when f
// returns false) and rewrites the file sorted. A missing file stays missing.
func rewriteUnsupported(dir string, f func(line string) (string, bool)) (bool, error) {
	lines, ok, err := ReadUnsupported(dir)
	if err != nil || !ok {
		return false, err
	}
	var out []string
	for _, l := range lines {
		if n, keep := f(l); keep {
			out = append(out, n)
		}
	}
	return true, WriteUnsupported(dir, out)
}
