package githubyaml

import (
	"os/exec"
	"strings"
	"testing"
)

// scripts/check-release.sh compares every engine workflow's ENGINE_VERSION
// with the tag (prerelease suffix dropped). CHECK_RELEASE_SKIP_RC=1 skips the
// check that a final tag sits on a commit some -rc tag also marks.
func TestCheckReleaseScript(t *testing.T) {
	run := func(tag string) (string, error) {
		cmd := exec.Command("bash", "scripts/check-release.sh", tag)
		cmd.Env = append(cmd.Environ(), "CHECK_RELEASE_SKIP_RC=1")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, tag := range []string{"v0.8.0", "v0.8.0-rc.1"} {
		if out, err := run(tag); err != nil {
			t.Errorf("%s: %v\n%s", tag, err, out)
		}
	}
	out, err := run("v0.8.1")
	if err == nil {
		t.Fatalf("v0.8.1 passed:\n%s", out)
	}
	if want := "ENGINE_VERSION v0.8.0 in ghyaml-plan-apply.yml does not match tag v0.8.1"; !strings.Contains(out, want) {
		t.Errorf("output %q lacks %q", out, want)
	}
	if want := "ENGINE_VERSION v0.8.0 in ghyaml-updatecli.yml does not match tag v0.8.1"; !strings.Contains(out, want) {
		t.Errorf("output %q lacks %q", out, want)
	}
	if out, err := run(""); err == nil {
		t.Errorf("an empty tag passed:\n%s", out)
	}
}
