package imports

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Write stores m at path as JSON: keys sorted, two-space indent, a trailing
// newline; an empty (or nil) map is "{}\n". It creates the parent
// directories and replaces the file atomically, so a reader never sees a
// partial map.
func Write(path string, m Map) error {
	if m == nil {
		m = Map{}
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("imports: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("imports: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".imports-*.json")
	if err != nil {
		return fmt.Errorf("imports: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("imports: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("imports: %w", err)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return fmt.Errorf("imports: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("imports: %w", err)
	}
	return nil
}
