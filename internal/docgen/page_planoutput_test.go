package docgen

import (
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/runner"
)

// TestPlanOutput_BlocksListEveryReasonAndGate: the reasons block has a row
// per runner.ReasonDocs token and the gates block a row per runner.GateDocs
// name, in their order.
func TestPlanOutput_BlocksListEveryReasonAndGate(t *testing.T) {
	m, err := renderPlanOutputBlocks("../..")
	if err != nil {
		t.Fatal(err)
	}
	for block, tokens := range map[string][]string{
		"reasons": planoutReasonTokens(),
		"gates":   planoutGateNames(),
	} {
		text, ok := m[block]
		if !ok {
			t.Fatalf("no %q block", block)
		}
		at := 0
		for _, tok := range tokens {
			i := strings.Index(text[at:], "| `"+tok+"` |")
			if i < 0 {
				t.Fatalf("%s block: no row for %q after offset %d:\n%s", block, tok, at, text)
			}
			at += i + 1
		}
	}
}

func planoutReasonTokens() (out []string) {
	for _, d := range runner.ReasonDocs() {
		out = append(out, d.Token)
	}
	return out
}

func planoutGateNames() (out []string) {
	for _, g := range runner.GateDocs() {
		out = append(out, g.Name)
	}
	return out
}
