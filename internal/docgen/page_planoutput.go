package docgen

import "github.com/TohaUA/github-yaml/internal/runner"

func init() {
	registerBlocks(Blocks{Path: "docs/reference/plan-output.md", Render: renderPlanOutputBlocks})
}

// renderPlanOutputBlocks fills the GEN blocks of plan-output.md: reasons
// (runner.ReasonDocs) and gates (runner.GateDocs).
func renderPlanOutputBlocks(string) (map[string]string, error) {
	var reasons [][]string
	for _, d := range runner.ReasonDocs() {
		reasons = append(reasons, []string{code(d.Token), d.Meaning})
	}
	var gates [][]string
	for _, g := range runner.GateDocs() {
		gates = append(gates, []string{code(g.Name), g.Passes, g.FailsOn})
	}
	return map[string]string{
		"reasons": Table([]string{"Reason", "Meaning and typical cause"}, reasons),
		"gates":   Table([]string{"Gate", "Passes when", "Failed parts of the reason"}, gates),
	}, nil
}
