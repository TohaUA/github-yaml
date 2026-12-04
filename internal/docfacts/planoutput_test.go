package docfacts

import (
	"strings"
	"testing"
)

// planoutPage is the plan output reference page.
const planoutPage = "docs/reference/plan-output.md"

// TestPlanOutputDocs: docs/reference/plan-output.md shows the summary-line
// suffixes, the digest trailer and stdout line, and both changes.txt line
// forms. Each fact is first asserted in the code that writes it, so a change
// there fails here until the page follows.
func TestPlanOutputDocs(t *testing.T) {
	for _, src := range []struct{ file, code string }{
		{"internal/runner/terraform.go", `res.Summary += " CREATES REPOSITORY"`},
		{"internal/runner/terraform.go", `res.Summary += fmt.Sprintf(" live-not-in-yaml=%d", n)`},
		{"internal/runner/terraform.go", `res.Summary += " class=safe"`},
		{"internal/runner/terraform.go", `res.Summary += " class=unsafe(" + strings.Join(res.Unsafe, ",") + ")"`},
		{"internal/runner/gates.go", `parts = append(parts, "CREATES REPOSITORY")`},
		{"internal/runner/gates.go", `fmt.Sprintf("live-not-in-yaml=%d", len(res.Unmanaged))`},
		{"internal/runner/batch.go", `entry = StackName(s) + ": error: " + ge.Error()`},
		{"internal/runner/gates.go", `fmt.Sprintf("gate %s failed: %s", e.require, e.reason)`},
		{"internal/runner/digest.go", `const digestTrailerPrefix = "# digest: "`},
		{"internal/runner/batch.go", `digest := "sha256:" + PlanDigest(`},
		{"internal/runner/batch.go", `fmt.Fprintln(stdWriter{}, "digest: "+digest)`},
		{"internal/runner/digest.go", `fmt.Sprintf("%s %s %s after=%s", stack, rc.Address, act, afterHash(rc))`},
		{"internal/runner/digest.go", `fmt.Sprintf("%s api:%s %s want=%s", stack, ch.Key, ch.Method, hashHex(b))`},
		{"internal/runner/batch.go", `var SummaryFile = filepath.Join(".plans", "summary.txt")`},
		{"internal/runner/digest.go", `var ChangesFile = filepath.Join(".plans", "changes.txt")`},
	} {
		if !strings.Contains(engineRead(t, src.file), src.code) {
			t.Fatalf("%s no longer has %s; update this test and %s", src.file, src.code, planoutPage)
		}
	}
	page := engineRead(t, planoutPage)
	for _, want := range []string{
		"class=safe",
		"class=unsafe(",
		"CREATES REPOSITORY",
		"live-not-in-yaml=",
		"<stack>: error: gate <gate> failed: <reason>",
		"# digest: sha256:",
		"digest: sha256:<64hex>",
		".plans/summary.txt",
		".plans/changes.txt",
		"<stack> <address> <action> after=<64hex>",
		"<stack> api:<key> <method> want=<64hex>",
		// The plan output page links #reasons and #digest.
		"\n## Reasons\n",
		"\n## Digest\n",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("%s: missing %q", planoutPage, want)
		}
	}
}
