package runner

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A plan-all that fails before planning must not leave the plans of an
// earlier run behind, or apply-all would apply them.
func TestPlanAll_FailureLeavesNoStalePlans(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{
		"repos/a.yaml": "@repo description: a\n",
		"repos/b.yaml": "@repo description: b\n",
	})
	plans := filepath.Join(cfg.Dir, ".plans")

	// 1. A clean plan-all leaves both plans and the summary.
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"repos/a.tfplan", "repos/b.tfplan", "repos/a.tfplan.nochanges", "summary.txt"} {
		if _, err := os.Stat(filepath.Join(plans, p)); err != nil {
			t.Fatalf("after the first plan-all: %v", err)
		}
	}

	// 2. An unrelated file, then a tree that fails validation.
	keep := filepath.Join(plans, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	imports := filepath.Join(plans, "imports", "repos", "a.json")
	if err := os.MkdirAll(filepath.Dir(imports), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imports, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Dir, "repos", "a.yaml"),
		[]byte(fmt.Sprintf(hdr, "repo")+"nope: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := PlanAll(cfg, 2, DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "validate failed") {
		t.Fatalf("second plan-all: err %v, want validate failed", err)
	}

	// 3. No plan and no summary survive; nothing else is removed.
	var stale []string
	if err := filepath.WalkDir(plans, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && (strings.HasSuffix(p, ".tfplan") || strings.HasSuffix(p, ".tfplan.nochanges")) {
			stale = append(stale, p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(stale) != 0 {
		t.Fatalf("stale plans survived a failed plan-all: %v", stale)
	}
	if _, err := os.Stat(filepath.Join(plans, "summary.txt")); !os.IsNotExist(err) {
		t.Fatalf("summary.txt survived a failed plan-all: %v", err)
	}
	for _, p := range []string{keep, imports} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("plan-all removed a file it must keep: %v", err)
		}
	}

	// 4. apply-all refuses and applies nothing.
	n := len(readCalls(t, e.tfLog))
	err = ApplyAll(cfg, DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "run plan-all first") {
		t.Fatalf("apply-all: err %v, want run plan-all first", err)
	}
	for _, c := range readCalls(t, e.tfLog)[n:] {
		if c.sub() == "apply" {
			t.Fatal("terraform apply ran after a failed plan-all")
		}
	}
}
