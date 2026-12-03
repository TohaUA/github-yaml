package docfacts

import (
	"path/filepath"
	"testing"
)

// TestLLMSTxt_LinksResolve: every link in the generated llms.txt resolves
// in the repository (linkCheck's own fixtures prove it can fail).
func TestLLMSTxt_LinksResolve(t *testing.T) {
	for _, f := range linkCheck(filepath.Join("..", ".."), []string{"llms.txt"}) {
		t.Error(f)
	}
}
