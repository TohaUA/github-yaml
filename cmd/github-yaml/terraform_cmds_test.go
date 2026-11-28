package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestTerraformCommandFlags(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1") // never reach op
	dir := writeTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "description: ok\n"})
	for _, args := range [][]string{
		{"plan", "--dir", dir},
		{"plan", "--dir", dir, "--repo", "demo", "--org"},
		{"apply", "--dir", dir},
		{"rename", "--dir", dir, "--from", "demo"},
		{"forget", "--dir", dir, "--repo", "demo"},
		{"plan-all", "--dir", dir, "--jobs", "0"},
	} {
		if code, _, errs := do(args...); code != 2 || errs == "" {
			t.Errorf("%q: code %d err %q", args, code, errs)
		}
	}
	code, _, errs := do("apply", "--dir", dir, "--repo", "demo")
	if code != 2 || !strings.Contains(errs, "run plan first") {
		t.Fatalf("apply without plan: code %d err %q", code, errs)
	}
}

// Repository names from flags are checked before any path is built or op
// is reached: a "." or ".." name, or one with "/", never names a file.
func TestRepoNameFlagsRejected(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "") // a name that got past the check would hit op
	dir := writeTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "description: ok\n"})
	for _, bad := range []string{".", "..", "../demo", "a/b", "a b"} {
		for _, args := range [][]string{
			{"plan", "--dir", dir, "--repo", bad},
			{"apply", "--dir", dir, "--repo", bad},
			{"rename", "--dir", dir, "--from", bad, "--to", "x"},
			{"rename", "--dir", dir, "--from", "demo", "--to", bad},
			{"forget", "--dir", dir, "--repo", bad, "--reason", "other"},
			{"export", "--dir", dir, "--repo", bad},
		} {
			code, _, errs := do(args...)
			if code != 2 || !strings.Contains(errs, "invalid repository name") {
				t.Errorf("%q: code %d err %q", args, code, errs)
			}
		}
	}
}
