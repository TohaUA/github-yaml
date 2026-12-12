package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/runner"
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
		{"untaint", "--dir", dir},
		{"plan-all", "--dir", dir, "--jobs", "0"},
		{"refresh", "--dir", dir},
		{"refresh", "--dir", dir, "--repo", "demo", "--org"},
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
			{"refresh", "--dir", dir, "--repo", bad},
			{"apply", "--dir", dir, "--repo", bad},
			{"rename", "--dir", dir, "--from", bad, "--to", "x"},
			{"rename", "--dir", dir, "--from", "demo", "--to", bad},
			{"forget", "--dir", dir, "--repo", bad, "--reason", "other"},
			{"untaint", "--dir", dir, "--repo", bad},
			{"export", "--dir", dir, "--repo", bad},
		} {
			code, _, errs := do(args...)
			if code != 2 || !strings.Contains(errs, "invalid repository name") {
				t.Errorf("%q: code %d err %q", args, code, errs)
			}
		}
	}
}

func TestExitCodeFor(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{&runner.ApplyInterruptedError{}, 75},
		{&runner.LockedError{}, 75},
		{&runner.GateError{}, 1},
		{fmt.Errorf("wrapped: %w", &runner.GateError{Require: "no-changes"}), 1},
		{fmt.Errorf("wrapped: %w", &runner.LockedError{}), 75},
		{errors.New("x"), 2},
		{nil, 0},
		// plan-all joins every stack's error: 75 only when all are temporary.
		{errors.Join(fmt.Errorf("%w\nlog", &runner.LockedError{}), fmt.Errorf("repos/b: %w\nlog", errors.New("provider error"))), 2},
		{errors.Join(&runner.LockedError{}, &runner.ApplyInterruptedError{}), 75},
		{fmt.Errorf("wrapped: %w", errors.Join(&runner.LockedError{}, &runner.LockedError{})), 75},
		{fmt.Errorf("wrapped: %w", errors.Join(&runner.LockedError{}, errors.New("x"))), 2},
		// plan-all joins a failed gate with the stacks' errors: the gate
		// always makes it 1.
		{errors.Join(&runner.LockedError{}, &runner.GateError{}), 1},
		{errors.Join(&runner.ApplyInterruptedError{}, &runner.LockedError{}, &runner.GateError{}), 1},
		{errors.Join(&runner.LockedError{}, errors.New("x"), &runner.GateError{}), 1},
	} {
		if got := exitCodeFor(tc.err); got != tc.want {
			t.Errorf("exitCodeFor(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}

// userTree is a valid user-kind config repo with repos/x.yaml.
func userTree(t *testing.T) string {
	t.Helper()
	dir := writeTree(t, map[string]string{"repos/x.yaml": fmt.Sprintf(hdr, "repo") + "description: ok\n"})
	cfg := fmt.Sprintf(hdr, "config") + "owner: jdoe\nkind: user\nbackend: {bucket: b, endpoint: \"https://s3.example.test\", region: main, key_prefix: github/jdoe}\n"
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// orgGitTree is a valid org-kind config repo in state mode git with
// repos/x.yaml.
func orgGitTree(t *testing.T) string {
	t.Helper()
	dir := writeTree(t, map[string]string{"repos/x.yaml": fmt.Sprintf(hdr, "repo") + "description: ok\n"})
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(fmt.Sprintf(hdr, "config")+orgGitBody), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// orgStateOnlyEnv is an org's CI environment for a state-only command: the
// state branch's token and the state key, no GitHub App.
func orgStateOnlyEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GITHUB_YAML_IN_OP", "")
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_YAML_STATE_KEY", "key-value")
	for _, k := range []string{"GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE"} {
		t.Setenv(k, "")
	}
}

func TestCmdApply_InterruptedExits75(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	dir := userTree(t)
	oldApply, oldAll := runApply, runApplyAll
	t.Cleanup(func() { runApply, runApplyAll = oldApply, oldAll })
	runApplyAll = func(config.Config, runner.Options) error {
		return &runner.ApplyInterruptedError{Stack: runner.RepoStack("x"), Marker: "REST 5xx", Batch: true}
	}
	for _, tc := range []struct {
		err      error
		want     int
		inStderr string
	}{
		{&runner.ApplyInterruptedError{Stack: runner.RepoStack("x"), Marker: "REST 5xx"}, 75, "stopped mid-way"},
		{&runner.LockedError{Stack: runner.RepoStack("x"), LockID: "id1"}, 75, "state locked by another run"},
		{errors.New("x"), 2, "x"},
	} {
		runApply = func(config.Config, runner.Stack, runner.Options) error { return tc.err }
		code, _, errs := do("apply", "--dir", dir, "--repo", "x")
		if code != tc.want || !strings.Contains(errs, tc.inStderr) {
			t.Errorf("apply with %v: code %d stderr %q", tc.err, code, errs)
		}
		// The exit-75 line goes through runner's logf: prefixed, one line.
		if tc.want == 75 && errs != "github-yaml: "+tc.err.Error()+"\n" {
			t.Errorf("apply with %v: stderr %q, want the logf line", tc.err, errs)
		}
	}
	code, _, errs := do("apply-all", "--dir", dir)
	want := "github-yaml: " + (&runner.ApplyInterruptedError{Stack: runner.RepoStack("x"), Marker: "REST 5xx", Batch: true}).Error() + "\n"
	if code != 75 || !strings.Contains(errs, "stopped mid-way") || errs != want {
		t.Errorf("apply-all: code %d stderr %q, want %q", code, errs, want)
	}
}

// plan-all with one locked stack and one stack that failed for another
// reason is a permanent failure: exit 2, the whole error on stderr.
func TestCmdPlanAll_LockedPlusHardErrorExits2(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	dir := userTree(t)
	old := runPlanAll
	t.Cleanup(func() { runPlanAll = old })
	locked := &runner.LockedError{Stack: runner.RepoStack("a"), LockID: "id1"}
	hard := errors.New("repos/b: Error: Invalid provider configuration")
	runPlanAll = func(config.Config, int, runner.Options) (map[runner.Stack]runner.Result, error) {
		return nil, errors.Join(locked, hard)
	}
	code, _, errs := do("plan-all", "--dir", dir)
	if code != 2 || !strings.Contains(errs, "Invalid provider configuration") || !strings.Contains(errs, "state locked by another run") {
		t.Errorf("plan-all: code %d stderr %q", code, errs)
	}
	runPlanAll = func(config.Config, int, runner.Options) (map[runner.Stack]runner.Result, error) {
		return nil, errors.Join(locked, &runner.LockedError{Stack: runner.RepoStack("b"), LockID: "id2"})
	}
	if code, _, errs := do("plan-all", "--dir", dir); code != 75 {
		t.Errorf("plan-all all locked: code %d stderr %q", code, errs)
	}
}

// reportRunErr writes an exit-75 error as one runner logf line (no command
// prefix) and any other error as `<cmd>: <err>` or bare.
func TestReportRunErr(t *testing.T) {
	old := runner.Stderr
	t.Cleanup(func() { runner.Stderr = old })
	locked := &runner.LockedError{Stack: runner.OrgStack(), LockID: "id1"}
	for _, tc := range []struct {
		prefix string
		err    error
		code   int
		want   string
	}{
		{"plan", locked, 75, "github-yaml: " + locked.Error() + "\n"},
		{"", fmt.Errorf("wrapped: %w", locked), 75, "github-yaml: wrapped: " + locked.Error() + "\n"},
		{"apply", errors.New("boom"), 2, "apply: boom\n"},
		{"", errors.New("boom"), 2, "boom\n"},
	} {
		var b strings.Builder
		runner.Stderr = &b
		if code := reportRunErr(&b, tc.prefix, tc.err, runner.LogFull); code != tc.code || b.String() != tc.want {
			t.Errorf("reportRunErr(%q, %v) = %d %q, want %d %q", tc.prefix, tc.err, code, b.String(), tc.code, tc.want)
		}
	}
	// Summary mode: one line per joined part, cut at quoted text; a held
	// lock keeps its text.
	var b strings.Builder
	runner.Stderr = &b
	joined := errors.Join(errors.New("repos/a: bad \"PLAN-BODY-MARKER\"\nresource \"x\" {"), locked, errors.New("repos/b: tofu plan: exit status 1\nlog"))
	want := "repos/a: bad [...]\n" + locked.Error() + "\nrepos/b: tofu plan: exit status 1\n"
	if code := reportRunErr(&b, "", joined, runner.LogSummary); code != 2 || b.String() != want {
		t.Errorf("summary: code %d\n%q\nwant\n%q", code, b.String(), want)
	}
}

func TestRetryFlags(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1") // never reach op
	dir := userTree(t)
	for _, tc := range []struct {
		args []string
		flag string
	}{
		{[]string{"plan", "--dir", dir, "--repo", "x", "--retry-budget", "-1s"}, "--retry-budget"},
		{[]string{"plan-all", "--dir", dir, "--max-attempts", "-1"}, "--max-attempts"},
		{[]string{"apply", "--dir", dir, "--repo", "x", "--lock-timeout", "-1s"}, "--lock-timeout"},
		{[]string{"apply-all", "--dir", dir, "--retry-budget", "-1s"}, "--retry-budget"},
		{[]string{"refresh", "--dir", dir, "--repo", "x", "--max-attempts", "-1"}, "--max-attempts"},
	} {
		code, _, errs := do(tc.args...)
		if code != 2 || !strings.Contains(errs, tc.flag+" must not be negative") {
			t.Errorf("%q: code %d stderr %q", tc.args, code, errs)
		}
	}
}

// refresh runs runner.Refresh and prints the show text and its summary
// line; a runner error exits through exitCodeFor.
func TestCmdRefresh(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1") // never reach op
	dir := userTree(t)
	var got runner.Stack
	old := runRefresh
	t.Cleanup(func() { runRefresh = old })
	runRefresh = func(_ config.Config, s runner.Stack, opt runner.Options) (runner.Result, error) {
		got = s
		if opt.MaxAttempts != 3 {
			t.Errorf("--max-attempts not passed: %+v", opt)
		}
		return runner.Result{Text: "refresh text\n", Summary: "Refresh-only: 1 changed outside OpenTofu"}, nil
	}
	code, out, errs := do("refresh", "--dir", dir, "--repo", "x", "--max-attempts", "3")
	if code != 0 || got != runner.RepoStack("x") {
		t.Fatalf("code %d stack %+v err %q", code, got, errs)
	}
	if out != "refresh text\nrepos/x: Refresh-only: 1 changed outside OpenTofu\n" {
		t.Errorf("stdout %q", out)
	}
	runRefresh = func(config.Config, runner.Stack, runner.Options) (runner.Result, error) {
		return runner.Result{}, &runner.RecreatedError{Stack: runner.RepoStack("x"), Section: "rulesets", Key: "main", StateID: "1", LiveID: "2"}
	}
	if code, _, errs := do("refresh", "--dir", dir, "--repo", "x"); code != exitError || !strings.Contains(errs, "rulesets[main]") {
		t.Errorf("runner error: code %d err %q", code, errs)
	}
}

// --require takes adopt-clean|no-changes|creates-repo on plan and
// adopt-clean|no-changes on plan-all; anything else exits 2 before op.
func TestPlanRequireFlagValues(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1") // never reach op
	t.Setenv("GITHUB_API_URL", "http://127.0.0.1:1")
	t.Setenv("GH_TOKEN", "t")
	dir := userTree(t)
	for _, args := range [][]string{
		{"plan", "--dir", dir, "--repo", "x", "--require", "bogus"},
		{"plan-all", "--dir", dir, "--require", "creates-repo"},
		{"plan-all", "--dir", dir, "--require", "bogus"},
	} {
		code, _, errs := do(args...)
		if code != 2 || !strings.Contains(errs, "--require") {
			t.Errorf("%q: code %d err %q", args, code, errs)
		}
	}
}

func TestPrintResult_CreatesRepositorySuffix(t *testing.T) {
	var buf strings.Builder
	printResult(&buf, "repos/x", runner.Result{Summary: "Plan: 1 to add, 0 to change, 0 to destroy. CREATES REPOSITORY", Unmanaged: []string{"rulesets[z]"}}, runner.LogFull)
	lines := strings.Split(buf.String(), "\n")
	if lines[0] != "repos/x: Plan: 1 to add, 0 to change, 0 to destroy. CREATES REPOSITORY" {
		t.Fatalf("first line %q", lines[0])
	}
	found := false
	for _, l := range lines[1:] {
		found = found || l == "  live, not in YAML: rulesets[z]"
	}
	if !found {
		t.Fatalf("no live-not-in-YAML line:\n%s", buf.String())
	}
}

// state push runs runner.StatePush on the loaded config and reports its
// error; any other state subcommand is a usage error.
func TestCmdStatePush(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	dir := userTree(t)
	old := runStatePush
	t.Cleanup(func() { runStatePush = old })
	var got string
	runStatePush = func(cfg config.Config) error {
		got = cfg.Dir
		return errors.New("state not pushed (x)")
	}
	code, _, errs := do("state", "push", "--dir", dir)
	if code != 2 || got != dir || !strings.Contains(errs, "state push: state not pushed") {
		t.Fatalf("code %d dir %q stderr %q", code, got, errs)
	}
	runStatePush = func(config.Config) error { return nil }
	if code, _, errs := do("state", "push", "--dir", dir); code != 0 || errs != "" {
		t.Fatalf("code %d stderr %q", code, errs)
	}
	for _, args := range [][]string{{"state"}, {"state", "pull"}} {
		if code, _, errs := do(args...); code != 2 || !strings.Contains(errs, "state push") {
			t.Errorf("%q: code %d stderr %q", args, code, errs)
		}
	}
}

// state push --baseline-only runs runner.StatePushBaseline, never
// runner.StatePush, and reports its error like state push.
func TestCmdStatePush_BaselineOnly(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	dir := userTree(t)
	oldPush, oldBase := runStatePush, runStatePushBaseline
	t.Cleanup(func() { runStatePush, runStatePushBaseline = oldPush, oldBase })
	runStatePush = func(config.Config) error {
		t.Error("state push --baseline-only ran runStatePush")
		return nil
	}
	var got string
	runStatePushBaseline = func(cfg config.Config) error {
		got = cfg.Dir
		return errors.New("only for repos.visibility public")
	}
	code, _, errs := do("state", "push", "--baseline-only", "--dir", dir)
	if code != 2 || got != dir || !strings.HasPrefix(errs, "state push: ") || !strings.Contains(errs, "only for repos.visibility public") {
		t.Fatalf("code %d dir %q stderr %q", code, got, errs)
	}
	runStatePushBaseline = func(config.Config) error { return nil }
	if code, _, errs := do("state", "push", "--baseline-only", "--dir", dir); code != 0 || errs != "" {
		t.Fatalf("code %d stderr %q", code, errs)
	}
	if code, out, _ := do("state", "--help"); code != 0 || !strings.Contains(out, "[--baseline-only]") {
		t.Errorf("usage %q lacks [--baseline-only]", out)
	}
}

// An org in state git rotates its key in CI without its App: --secrets env
// with GITHUB_TOKEN and the state key alone reaches rekey.
func TestCmdRekey_OrgEnvWithoutApp(t *testing.T) {
	ran := fakeOpOnPath(t)
	orgStateOnlyEnv(t)
	dir := orgGitTree(t)
	old := runRekey
	t.Cleanup(func() { runRekey = old })
	called := false
	runRekey = func(config.Config) (runner.RekeyResult, error) {
		called = true
		return runner.RekeyResult{Rekeyed: 1}, nil
	}
	code, out, errs := do("rekey", "--dir", dir, "--secrets", "env")
	if code != 0 || !called || out != "rekeyed=1 failed=0\n" || errs != "" {
		t.Fatalf("code %d called %v stdout %q stderr %q", code, called, out, errs)
	}
	if ran() {
		t.Error("op ran")
	}
}

// The same for state push, which the rotation's push step runs.
func TestCmdStatePush_OrgEnvWithoutApp(t *testing.T) {
	ran := fakeOpOnPath(t)
	orgStateOnlyEnv(t)
	dir := orgGitTree(t)
	old := runStatePush
	t.Cleanup(func() { runStatePush = old })
	called := false
	runStatePush = func(config.Config) error {
		called = true
		return nil
	}
	if code, _, errs := do("state", "push", "--dir", dir, "--secrets", "env"); code != 0 || !called || errs != "" {
		t.Fatalf("code %d called %v stderr %q", code, called, errs)
	}
	if ran() {
		t.Error("op ran")
	}
}

// rekey prints only the counts and exits 1 when any file failed, 2 on an
// error, 0 otherwise; nothing else reaches stdout or stderr.
func TestCmdRekey(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	dir := userTree(t)
	old := runRekey
	t.Cleanup(func() { runRekey = old })
	var got string
	runRekey = func(cfg config.Config) (runner.RekeyResult, error) {
		got = cfg.Dir
		return runner.RekeyResult{Rekeyed: 2, Failed: 1}, nil
	}
	code, out, errs := do("rekey", "--dir", dir)
	if code != 1 || got != dir || out != "rekeyed=2 failed=1\n" || errs != "" {
		t.Fatalf("code %d dir %q stdout %q stderr %q", code, got, out, errs)
	}
	runRekey = func(config.Config) (runner.RekeyResult, error) { return runner.RekeyResult{Rekeyed: 3}, nil }
	if code, out, errs := do("rekey", "--dir", dir); code != 0 || out != "rekeyed=3 failed=0\n" || errs != "" {
		t.Fatalf("code %d stdout %q stderr %q", code, out, errs)
	}
	runRekey = func(config.Config) (runner.RekeyResult, error) {
		return runner.RekeyResult{}, errors.New("rekey: GITHUB_YAML_STATE_KEY_NEXT is required")
	}
	if code, out, errs := do("rekey", "--dir", dir); code != 2 || out != "rekeyed=0 failed=0\n" || !strings.Contains(errs, "GITHUB_YAML_STATE_KEY_NEXT is required") {
		t.Fatalf("code %d stdout %q stderr %q", code, out, errs)
	}
	if code, _, errs := do("rekey", "--dir", dir, "extra"); code != 2 || !strings.Contains(errs, "usage: github-yaml rekey") {
		t.Fatalf("extra arg: code %d stderr %q", code, errs)
	}
}

// fakeOpOnPath puts an `op` first on PATH that records that it ran and
// fails, so a test that wrongly re-executes under op never reaches the real
// one; ran reports whether it was called.
func fakeOpOnPath(t *testing.T) (ran func() bool) {
	t.Helper()
	bin := t.TempDir()
	marker := filepath.Join(bin, "op.ran")
	script := "#!/bin/sh\ntouch '" + marker + "'\nexit 97\n"
	if err := os.WriteFile(filepath.Join(bin, "op"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() bool { _, err := os.Stat(marker); return err == nil }
}

// Every command that runs under op takes --secrets op|env; any other value
// is a usage error before op is reached.
func TestSecretsFlag_EveryOpCommand(t *testing.T) {
	ran := fakeOpOnPath(t)
	t.Setenv("GITHUB_YAML_IN_OP", "")
	dir := userTree(t)
	for _, args := range [][]string{
		{"plan", "--repo", "x"},
		{"apply", "--repo", "x"},
		{"refresh", "--repo", "x"},
		{"plan-all"},
		{"apply-all"},
		{"rename", "--from", "x", "--to", "y"},
		{"forget", "--repo", "x", "--reason", "other"},
		{"untaint", "--repo", "x"},
		{"state", "push"},
		{"rekey"},
		{"plans", "pack", "--out", "x"},
		{"plans", "unpack", "--in", "x", "--digest", "y"},
	} {
		args = append(args, "--dir", dir, "--secrets", "vault")
		code, _, errs := do(args...)
		if code != 2 || !strings.Contains(errs, "--secrets") {
			t.Errorf("%q: code %d stderr %q", args, code, errs)
		}
	}
	if ran() {
		t.Fatal("op ran")
	}
}

// --secrets env (or CI=true with no env file) runs the command in this
// process without op; a missing credential is named, its value never is.
func TestSecretsEnv_RunsWithoutOp(t *testing.T) {
	ran := fakeOpOnPath(t)
	t.Setenv("GITHUB_YAML_IN_OP", "")
	t.Setenv("CI", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	dir := userTree(t)
	oldPush, oldRekey := runStatePush, runRekey
	t.Cleanup(func() { runStatePush, runRekey = oldPush, oldRekey })
	calls := 0
	runStatePush = func(config.Config) error { calls++; return nil }
	runRekey = func(config.Config) (runner.RekeyResult, error) { calls++; return runner.RekeyResult{Rekeyed: 1}, nil }

	if code, _, errs := do("state", "push", "--dir", dir, "--secrets", "env"); code != 2 || !strings.Contains(errs, "GITHUB_TOKEN") || calls != 0 {
		t.Fatalf("no token: code %d calls %d stderr %q", code, calls, errs)
	}
	t.Setenv("GITHUB_TOKEN", "tok-value-must-not-leak")
	if code, _, errs := do("state", "push", "--dir", dir, "--secrets", "env"); code != 0 || errs != "" || calls != 1 {
		t.Fatalf("--secrets env: code %d calls %d stderr %q", code, calls, errs)
	}
	t.Setenv("CI", "true") // no op.env in this tree
	if code, out, errs := do("rekey", "--dir", dir); code != 0 || out != "rekeyed=1 failed=0\n" || errs != "" || calls != 2 {
		t.Fatalf("CI without env file: code %d calls %d stdout %q stderr %q", code, calls, out, errs)
	}
	if ran() {
		t.Fatal("op ran in env mode")
	}
	// --secrets op still goes through op (the fake one here, exit 97 before
	// it runs github-yaml: an op failure, exit 2).
	if err := os.WriteFile(filepath.Join(dir, "op.env"), []byte("GITHUB_TOKEN=op://Vault/item/field\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := do("rekey", "--dir", dir, "--secrets", "op"); code != 2 || !ran() || calls != 2 || !strings.Contains(errs, "exit status 97") {
		t.Fatalf("--secrets op: code %d calls %d stderr %q", code, calls, errs)
	}
}

// fakeTofu runs the CLI against the runner's fake tofu
// (internal/runner/testdata/bin) and a GitHub stand-in that answers 404 to
// everything, inside this process (GITHUB_YAML_IN_OP=1).
func fakeTofu(t *testing.T) {
	t.Helper()
	bin, err := filepath.Abs(filepath.Join("..", "..", "internal", "runner", "testdata", "bin"))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "cache"))
	t.Setenv("FAKE_TF_LOG", filepath.Join(tmp, "tf.log"))
	t.Setenv("FAKE_TF_BACKEND", filepath.Join(tmp, "backend"))
	for _, k := range []string{"FAKE_TF_VERSION", "FAKE_TF_PLAN_FAIL", "FAKE_TF_DIR", "FAKE_TF_SHOW_JSON",
		"FAKE_TF_SHOW_FAIL", "FAKE_TF_APPLY_FAIL", "FAKE_TF_SCRIPT_DIR", "FAKE_TF_CONC_DIR", "TF_DATA_DIR", "TF_ENCRYPTION"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	t.Setenv("CI", "")
	oldOut, oldErr := runner.Stdout, runner.Stderr
	t.Cleanup(func() { runner.Stdout, runner.Stderr = oldOut, oldErr })
}

// publicScope makes dir's config repo a public-scope one. Scope public
// keeps its state in git (config.Load refuses it with S3 state), so the
// one-line backend of userTree and writeTree becomes state: {mode: git}.
func publicScope(t *testing.T, dir string) {
	t.Helper()
	p := filepath.Join(dir, "github-yaml.yaml")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, l := range strings.SplitAfter(string(b), "\n") {
		if !strings.HasPrefix(l, "backend:") {
			kept = append(kept, l)
		}
	}
	cfg := strings.Join(kept, "") + "state: {mode: git}\nrepos: {visibility: public}\n"
	if err := os.WriteFile(p, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
}

const planBody = "Error: Invalid value\n\n  on main.tf line 3:\n   3: resource \"github_actions_variable\" \"this\" {\n   4:   value = \"PLAN-BODY-MARKER\"\n"

// A stack whose plan fails prints, in summary mode, its name and nothing of
// the OpenTofu output (plan, plan-all); full mode still shows all of it.
func TestLogSummary_FailingStackPrintsNoPlanBody(t *testing.T) {
	fakeTofu(t)
	dir := userTree(t)
	t.Setenv("FAKE_TF_PLAN_FAIL", planBody)
	code, out, errs := do("plan", "--dir", dir, "--repo", "x")
	if code != 2 || !strings.Contains(out+errs, "PLAN-BODY-MARKER") {
		t.Fatalf("full mode: code %d stdout %q stderr %q (the test cannot fail)", code, out, errs)
	}
	for _, args := range [][]string{
		{"plan", "--dir", dir, "--repo", "x", "--log", "summary"},
		{"plan-all", "--dir", dir, "--log", "summary"},
	} {
		code, out, errs := do(args...)
		all := out + errs
		if code != 2 || strings.Contains(all, "PLAN-BODY-MARKER") || strings.Contains(all, `resource "github_actions_variable"`) ||
			strings.Contains(all, "Invalid value") {
			t.Errorf("%q: code %d stdout %q stderr %q", args, code, out, errs)
		}
		if !strings.Contains(errs, "repos/x: ") {
			t.Errorf("%q: stack name missing from stderr %q", args, errs)
		}
	}
}

// A validate failure prints, in summary mode, the problem count and each
// problem's file:path, never its message (a message can quote a YAML value).
func TestLogSummary_ValidateFailureNamesFiles(t *testing.T) {
	fakeTofu(t)
	dir := userTree(t)
	bad := fmt.Sprintf(hdr, "repo") + "visibility: VALUE-MARKER\nfeatures: {wikii: false}\n"
	if err := os.WriteFile(filepath.Join(dir, "repos", "x.yaml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errs := do("validate", "--dir", dir)
	if code != 1 {
		t.Fatalf("validate: code %d stderr %q (the test cannot fail)", code, errs)
	}
	for _, args := range [][]string{
		{"plan", "--dir", dir, "--repo", "x", "--log", "summary"},
		{"plan-all", "--dir", dir, "--log", "summary"},
	} {
		code, out, errs := do(args...)
		all := out + errs
		if code != 2 || strings.Contains(all, "VALUE-MARKER") || strings.Contains(all, "wikii") {
			t.Errorf("%q: code %d stdout %q stderr %q", args, code, out, errs)
		}
		for _, want := range []string{"validate failed; nothing planned: 2 problems: ", "repos/x.yaml:/visibility", "repos/x.yaml:/features"} {
			if !strings.Contains(errs, want) {
				t.Errorf("%q: stderr lacks %q: %q", args, want, errs)
			}
		}
	}
}

// In a public-scope config repo under CI=true, plan and refresh never print
// the show text, even with --log full.
func TestLogSummary_ForcedInPublicScopeCIPlan(t *testing.T) {
	fakeTofu(t)
	// Scope public keeps its state in git (publicGitTree).
	dir, _ := publicGitTree(t, map[string]string{
		// A public config repo describes public repositories only (validate).
		"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "visibility: public\n",
	})
	publicDemo(t, nil)
	const show = "Your infrastructure matches the configuration"
	code, out, errs := do("plan", "--dir", dir, "--repo", "demo", "--log", "full")
	if code != 0 || !strings.Contains(out, show) {
		t.Fatalf("local: code %d stdout %q stderr %q (the test cannot fail)", code, out, errs)
	}
	t.Setenv("CI", "true")
	code, out, errs = do("plan", "--dir", dir, "--repo", "demo", "--log", "full")
	if code != 0 || strings.Contains(out+errs, show) || !strings.Contains(out, "repos/demo: No changes.") {
		t.Fatalf("public CI: code %d stdout %q stderr %q", code, out, errs)
	}

	old := runRefresh
	t.Cleanup(func() { runRefresh = old })
	var got runner.Options
	runRefresh = func(_ config.Config, _ runner.Stack, opt runner.Options) (runner.Result, error) {
		got = opt
		return runner.Result{Text: "REFRESH-TEXT\n", Summary: "Refresh-only: 0 changed outside OpenTofu"}, nil
	}
	code, out, errs = do("refresh", "--dir", dir, "--repo", "demo")
	if code != 0 || strings.Contains(out, "REFRESH-TEXT") || out != "repos/demo: Refresh-only: 0 changed outside OpenTofu\n" || got.Log != runner.LogSummary {
		t.Fatalf("refresh: code %d stdout %q stderr %q opt.Log %q", code, out, errs, got.Log)
	}
}

// Summary mode prints counts, never names: unmanaged's missing and
// case-mismatch repositories, and a plan's live-not-in-YAML and
// not-state-only objects.
func TestLogSummary_UnmanagedPrintsCounts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The public listing reports each repository's visibility, which a
		// public-scope config repo requires.
		fmt.Fprint(w, `[{"name":"demo","visibility":"public"},{"name":"secret-extra","visibility":"public"},{"name":"MixedCase","visibility":"public"}]`)
	}))
	defer srv.Close()
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("CI", "")
	dir := writeTree(t, map[string]string{
		"repos/demo.yaml":      fmt.Sprintf(hdr, "repo"),
		"repos/mixedcase.yaml": fmt.Sprintf(hdr, "repo"),
	})
	code, out, errs := do("unmanaged", "--dir", dir, "--log", "summary")
	if code != 1 || out != "unmanaged: missing=1 case-mismatch=1\n" || strings.Contains(out+errs, "secret-extra") {
		t.Fatalf("summary: code %d stdout %q stderr %q", code, out, errs)
	}
	publicScope(t, dir)
	t.Setenv("CI", "true")
	if code, out, _ := do("unmanaged", "--dir", dir); code != 1 || out != "unmanaged: missing=1 case-mismatch=1\n" {
		t.Fatalf("public CI: code %d stdout %q", code, out)
	}

	var buf strings.Builder
	printResult(&buf, "repos/x", runner.Result{Summary: "Plan: 0 to add, 1 to change, 0 to destroy. live-not-in-yaml=2",
		Offending: []string{"github_repository.this.description"}, Unmanaged: []string{"rulesets[z]", "variables[V]"}}, runner.LogSummary)
	want := "repos/x: Plan: 0 to add, 1 to change, 0 to destroy. live-not-in-yaml=2\n  not state-only: 1\n  live, not in YAML: 2\n"
	if buf.String() != want {
		t.Fatalf("printResult summary\n%q\nwant\n%q", buf.String(), want)
	}
}

// A visibility change names the repository: full mode prints it, summary
// mode prints only the class token and how many stacks carry it (plan,
// plan-all). Other warnings print as before in both modes.
func TestLogSummary_VisibilityWarningIsAToken(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	dir := writeTree(t, map[string]string{
		"repos/x.yaml": fmt.Sprintf(hdr, "repo") + "description: ok\n",
		"repos/y.yaml": fmt.Sprintf(hdr, "repo") + "description: ok\n",
	})
	cfg := fmt.Sprintf(hdr, "config") + "owner: jdoe\nkind: user\nbackend: {bucket: b, endpoint: \"https://s3.example.test\", region: main, key_prefix: github/jdoe}\n"
	if err := os.WriteFile(filepath.Join(dir, "github-yaml.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	oldAll, oldPlan := runPlanAll, runPlan
	t.Cleanup(func() { runPlanAll, runPlan = oldAll, oldPlan })
	res := func(repo string) runner.Result {
		return runner.Result{Summary: "Plan: 0 to add, 1 to change, 0 to destroy.",
			Warnings:          []string{"the GitHub token expires on 2026-12-01 (within 30 days)"},
			VisibilityChanges: []string{"visibility of jdoe/" + repo + " changes from private to public"}}
	}
	runPlan = func(config.Config, runner.Stack, runner.Options) (runner.Result, error) { return res("x"), nil }
	runPlanAll = func(config.Config, int, runner.Options) (map[runner.Stack]runner.Result, error) {
		return map[runner.Stack]runner.Result{runner.RepoStack("x"): res("x"), runner.RepoStack("y"): res("y")}, nil
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"plan", "--dir", dir, "--repo", "x"},
			"warning: the GitHub token expires on 2026-12-01 (within 30 days)\nwarning: visibility of jdoe/x changes from private to public\n"},
		{[]string{"plan", "--dir", dir, "--repo", "x", "--log", "summary"},
			"warning: the GitHub token expires on 2026-12-01 (within 30 days)\nwarning: visibility-change (1 stack(s))\n"},
		{[]string{"plan-all", "--dir", dir},
			"warning: repos/x: the GitHub token expires on 2026-12-01 (within 30 days)\nwarning: repos/x: visibility of jdoe/x changes from private to public\n" +
				"warning: repos/y: the GitHub token expires on 2026-12-01 (within 30 days)\nwarning: repos/y: visibility of jdoe/y changes from private to public\n"},
		{[]string{"plan-all", "--dir", dir, "--log", "summary"},
			"warning: repos/x: the GitHub token expires on 2026-12-01 (within 30 days)\nwarning: repos/y: the GitHub token expires on 2026-12-01 (within 30 days)\n" +
				"warning: visibility-change (2 stack(s))\n"},
	} {
		code, _, errs := do(tc.args...)
		if code != 0 || errs != tc.want {
			t.Errorf("%q: code %d stderr\n%q\nwant\n%q", tc.args, code, errs, tc.want)
		}
	}
}

// The forced summary mode (public scope under CI=true) hides the
// repository a visibility change names, even with --log full. Without CI the
// same plan prints the name, so the check can fail.
func TestLogSummary_ForcedVisibilityWarningIsAToken(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	dir, _ := publicGitTree(t, map[string]string{
		"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "visibility: public\n",
	})
	old := runPlan
	t.Cleanup(func() { runPlan = old })
	runPlan = func(config.Config, runner.Stack, runner.Options) (runner.Result, error) {
		return runner.Result{Summary: "Plan: 0 to add, 1 to change, 0 to destroy.",
			VisibilityChanges: []string{"visibility of jdoe/demo changes from private to public"}}, nil
	}
	t.Setenv("CI", "")
	code, _, errs := do("plan", "--dir", dir, "--repo", "demo", "--log", "full")
	if code != 0 || !strings.Contains(errs, "warning: visibility of jdoe/demo changes from private to public\n") {
		t.Fatalf("local: code %d stderr %q (the test cannot fail)", code, errs)
	}
	t.Setenv("CI", "true")
	t.Setenv("GITHUB_TOKEN", "tok") // CI=true reads secrets from the environment
	code, out, errs := do("plan", "--dir", dir, "--repo", "demo", "--log", "full")
	if code != 0 || !strings.Contains(errs, "warning: visibility-change (1 stack(s))\n") || strings.Contains(out+errs, "jdoe/demo") {
		t.Fatalf("public CI: code %d stdout %q stderr %q", code, out, errs)
	}
}

// --log takes full or summary; anything else is a usage error before op.
func TestLogFlagValues(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	dir := userTree(t)
	for _, args := range [][]string{
		{"plan", "--repo", "x"}, {"plan-all"}, {"apply", "--repo", "x"}, {"apply-all"}, {"refresh", "--repo", "x"}, {"unmanaged"},
	} {
		args = append(args, "--dir", dir, "--log", "quiet")
		if code, _, errs := do(args...); code != 2 || !strings.Contains(errs, "--log") {
			t.Errorf("%q: code %d stderr %q", args, code, errs)
		}
	}
}

// --classify on plan and plan-all sets Options.Classify; its absence leaves
// it off. The class is part of the summary, so printResult shows it.
func TestClassifyFlag(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	dir := userTree(t)
	oldAll, oldPlan := runPlanAll, runPlan
	t.Cleanup(func() { runPlanAll, runPlan = oldAll, oldPlan })
	var got []bool
	runPlanAll = func(_ config.Config, _ int, opt runner.Options) (map[runner.Stack]runner.Result, error) {
		got = append(got, opt.Classify)
		return nil, nil
	}
	runPlan = func(_ config.Config, _ runner.Stack, opt runner.Options) (runner.Result, error) {
		got = append(got, opt.Classify)
		return runner.Result{Summary: "No changes. class=safe"}, nil
	}
	for _, args := range [][]string{
		{"plan-all", "--dir", dir, "--classify"},
		{"plan-all", "--dir", dir},
		{"plan", "--dir", dir, "--repo", "x", "--classify"},
		{"plan", "--dir", dir, "--repo", "x"},
	} {
		if code, _, errs := do(args...); code != 0 {
			t.Fatalf("%q: code %d stderr %q", args, code, errs)
		}
	}
	if want := []bool{true, false, true, false}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Classify per call %v, want %v", got, want)
	}
	if _, out, _ := do("plan", "--dir", dir, "--repo", "x", "--classify"); !strings.Contains(out, "class=safe") {
		t.Fatalf("stdout %q", out)
	}
}

// --only takes a comma-separated list of stack names (repos/<r> or org) and
// passes it to PlanAll; a name that is neither exits 2 before any run.
func TestCmdPlanAll_OnlyParses(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	old := runPlanAll
	t.Cleanup(func() { runPlanAll = old })
	var got []string
	ran := false
	runPlanAll = func(_ config.Config, _ int, opt runner.Options) (map[runner.Stack]runner.Result, error) {
		ran, got = true, opt.Only
		return nil, nil
	}
	user := userTree(t)
	org := writeTree(t, map[string]string{"repos/x.yaml": fmt.Sprintf(hdr, "repo") + "description: ok\n"})
	for _, tc := range []struct {
		dir, only string
		want      []string
	}{
		{user, "repos/a,repos/b", []string{"repos/a", "repos/b"}},
		{org, "org", []string{"org"}},
	} {
		ran, got = false, nil
		code, _, errs := do("plan-all", "--dir", tc.dir, "--only", tc.only)
		if code != 0 || !ran || !slices.Equal(got, tc.want) {
			t.Errorf("--only %s: code %d stderr %q Only %q, want %q", tc.only, code, errs, got, tc.want)
		}
	}
	for _, bad := range []string{"../x", "repos/../x", "repos/a,", "x", "repos/"} {
		ran = false
		code, _, errs := do("plan-all", "--dir", user, "--only", bad)
		if code != 2 || ran || !strings.Contains(errs, "--only") {
			t.Errorf("--only %q: code %d ran %v stderr %q", bad, code, ran, errs)
		}
	}
	// An --only given with an empty value is an error, not "no filter": a
	// caller whose list came out empty must not plan every stack.
	for _, args := range [][]string{{"--only", ""}, {"--only="}} {
		ran = false
		code, _, errs := do(append([]string{"plan-all", "--dir", user}, args...)...)
		if code != 2 || ran || !strings.Contains(errs, "plan-all: --only is empty") {
			t.Errorf("%q: code %d ran %v stderr %q, want 2 and no run", args, code, ran, errs)
		}
	}
	// Without the flag every stack is planned.
	ran, got = false, []string{"unset"}
	if code, _, errs := do("plan-all", "--dir", user); code != 0 || !ran || got != nil {
		t.Errorf("no --only: code %d ran %v stderr %q Only %q, want a run with no filter", code, ran, errs, got)
	}
}

// Without op on PATH, a command that runs under op says so on stderr and
// names both ways out (install op, or --secrets env) instead of exiting 2
// with no output. The exit code stays 2.
func TestOpMissing_StderrNamesOpAndSecretsEnv(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "")
	t.Setenv("CI", "")
	t.Setenv("PATH", t.TempDir())
	dir := privateUserTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "description: ok\n"},
		"ci:\n  watch: [demo/ci.yml]\n")
	if err := os.WriteFile(filepath.Join(dir, "op.env"), []byte("GITHUB_TOKEN=op://Vault/item/field\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"plan", "--repo", "demo"},
		{"plan-all"},
		{"rekey", "--secrets", "op"},
		{"watch-workflows"},
	} {
		args = append(args, "--dir", dir)
		code, _, errs := do(args...)
		if code != 2 || !strings.Contains(errs, `"op"`) || !strings.Contains(errs, "1Password CLI (op)") ||
			!strings.HasSuffix(errs, "or pass --secrets env to take credentials from the environment\n") {
			t.Errorf("%q: code %d stderr %q", args, code, errs)
		}
	}
}

// op on PATH but failing before github-yaml runs inside it (exit 1, as
// for a bad op:// reference): the CLI prints the op error and exits 2, a
// runtime error, never op's 1, which means findings.
func TestOpMissing_OpFailsBeforeChildExits2(t *testing.T) {
	t.Setenv("GITHUB_YAML_IN_OP", "")
	t.Setenv("GITHUB_YAML_SOUND", "")
	t.Setenv("CI", "")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "op"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	dir := privateUserTree(t, map[string]string{"repos/demo.yaml": fmt.Sprintf(hdr, "repo") + "description: ok\n"}, "")
	if err := os.WriteFile(filepath.Join(dir, "op.env"), []byte("GITHUB_TOKEN=op://Vault/item/field\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errs := do("plan-all", "--dir", dir)
	if code != 2 || !strings.Contains(errs, "before github-yaml started") || !strings.Contains(errs, "exit status 1") {
		t.Errorf("code %d stderr %q, want 2 and the op error", code, errs)
	}
}

// plan-all prints "digest: sha256:<64 hex>", the summary.txt trailer's
// value, right after "retries: N, waited: D", in both log modes.
func TestCmdPlanAll_PrintsDigest(t *testing.T) {
	fakeTofu(t)
	dir := userTree(t)
	for _, mode := range []string{"full", "summary"} {
		code, out, errs := do("plan-all", "--dir", dir, "--log", mode)
		if code != 0 {
			t.Fatalf("%s: code %d stderr %q", mode, code, errs)
		}
		sum, err := os.ReadFile(filepath.Join(dir, ".plans", "summary.txt"))
		if err != nil {
			t.Fatal(err)
		}
		_, trailer, ok := strings.Cut(strings.TrimSuffix(string(sum), "\n"), "\n# digest: ")
		if !ok || len(trailer) != len("sha256:")+64 {
			t.Fatalf("%s: summary.txt %q", mode, sum)
		}
		if !strings.Contains(out, "retries: 0, waited: 0s\ndigest: "+trailer+"\n") {
			t.Errorf("%s: stdout lacks the retries line then digest: %s\n%s", mode, trailer, out)
		}
	}
	if code, out, _ := do("plan", "--dir", dir, "--repo", "x"); code != 0 || strings.Contains(out, "digest: ") {
		t.Errorf("plan: code %d prints a digest line:\n%s", code, out)
	}
}

// untaint without --repo is a usage error before op is reached; with it,
// the command runs runner.Untaint in this process (inside op) and prints the
// next step, or the refusal on stderr with exit 2, as forget reports one.
func TestUntaintCommand(t *testing.T) {
	ran := fakeOpOnPath(t)
	t.Setenv("GITHUB_YAML_IN_OP", "")
	dir := userTree(t)
	if code, out, errs := do("untaint", "--dir", dir); code != 2 || out != "" || errs != "untaint: --repo R is required\n" {
		t.Errorf("no --repo: code %d stdout %q stderr %q", code, out, errs)
	}
	if ran() {
		t.Fatal("op ran")
	}
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	old := runUntaint
	t.Cleanup(func() { runUntaint = old })
	var got []string
	runUntaint = func(cfg config.Config, repo string) (int64, error) {
		got = append(got, cfg.Owner+"/"+repo)
		return 4242, nil
	}
	code, out, errs := do("untaint", "--dir", dir, "--repo", "x")
	if code != 0 || errs != "" || out != "untaint: repos/x: github_repository.this is no longer tainted (GitHub repository 4242); run plan --repo x next\n" {
		t.Errorf("success: code %d stdout %q stderr %q", code, out, errs)
	}
	if !slices.Equal(got, []string{"jdoe/x"}) {
		t.Errorf("runner.Untaint called with %q", got)
	}
	runUntaint = func(config.Config, string) (int64, error) {
		return 0, errors.New("untaint: repos/x: github_repository.this is not tainted; nothing to do; nothing was changed")
	}
	code, out, errs = do("untaint", "--dir", dir, "--repo", "x")
	if code != exitError || out != "" || errs != "untaint: repos/x: github_repository.this is not tainted; nothing to do; nothing was changed\n" {
		t.Errorf("refusal: code %d stdout %q stderr %q", code, out, errs)
	}
}
