package runner

import (
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Self-tests for the test harness: the scriptable fake terraform, the ghFake
// failure and redirect answers, and the shared GitHub-plus-terraform sequence.

func runFake(t *testing.T, extraEnv []string, args ...string) (stdout, stderr string, rc int) {
	t.Helper()
	cmd := exec.Command("terraform", args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		rc = ee.ExitCode()
	default:
		t.Fatal(err)
	}
	return out.String(), errb.String(), rc
}

func TestFakeTFScriptPerCall(t *testing.T) {
	e := setup(t)
	script(t, e, "plan", 1, "", "boom", 1)
	tmp := t.TempDir()
	p := filepath.Join(tmp, "p")

	_, stderr, rc := runFake(t, nil, "plan", "-out="+p)
	if rc != 1 || stderr != "boom\n" {
		t.Fatalf("call 1: rc=%d stderr=%q, want 1 and %q", rc, stderr, "boom\n")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("call 1 wrote the plan file: %v", err)
	}
	_, stderr, rc = runFake(t, nil, "plan", "-out="+p)
	if rc != 0 {
		t.Fatalf("call 2: rc=%d stderr=%q, want 0", rc, stderr)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("call 2 did not write the plan file: %v", err)
	}
	n := strings.TrimSpace(string(mustRead(t, filepath.Join(os.Getenv("FAKE_TF_SCRIPT_DIR"), "plan.n"))))
	if n != "2" {
		t.Fatalf("plan.n = %q, want 2", n)
	}
}

func TestFakeTFScriptSleep(t *testing.T) {
	e := setup(t)
	dir := filepath.Join(e.tmp, "tfscript")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_TF_SCRIPT_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "plan.1.sleep"), []byte("0.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "p")
	start := time.Now()
	_, stderr, rc := runFake(t, nil, "plan", "-out="+p)
	took := time.Since(start)
	if took < 200*time.Millisecond {
		t.Fatalf("call 1 took %s, want at least 200ms", took)
	}
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%q, want 0", rc, stderr)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("plan file not written after the sleep: %v", err)
	}
}

// Without <cmd>.<N>.rc, the scripted .err is printed and the call then
// behaves as usual (Task 4: a provider WARN line on a plan that succeeds).
func TestFakeTFScriptPrintsWithoutRC(t *testing.T) {
	e := setup(t)
	dir := filepath.Join(e.tmp, "tfscript")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_TF_SCRIPT_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "plan.1.err"), []byte("warned\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "p")
	_, stderr, rc := runFake(t, nil, "plan", "-out="+p)
	if rc != 0 || stderr != "warned\n" {
		t.Fatalf("rc=%d stderr=%q, want 0 and %q", rc, stderr, "warned\n")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("plan file not written: %v", err)
	}
}

func TestFakeTFRecordsImportsFile(t *testing.T) {
	e := setup(t)
	existing := filepath.Join(e.tmp, "imports.json")
	if err := os.WriteFile(existing, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(e.tmp, "nope.json")
	for _, f := range []string{existing, missing} {
		if _, stderr, rc := runFake(t, nil, "plan", "-var", "imports_file="+f); rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr)
		}
	}
	calls := readCalls(t, e.tfLog)
	if len(calls) != 2 {
		t.Fatalf("got %d calls, want 2", len(calls))
	}
	for i, want := range []string{"1", "0"} {
		got, ok := calls[i].env["IMPORTS_EXISTS"]
		if !ok || got != want {
			t.Fatalf("call %d: IMPORTS_EXISTS=%q (recorded %v), want %q", i+1, got, ok, want)
		}
	}
}

func TestFakeTFWatchesLegacyClient(t *testing.T) {
	e := setup(t)
	if _, stderr, rc := runFake(t, []string{"GITHUB_LEGACY_CLIENT=true", "TF_LOG_PROVIDER=TRACE", "TF_CLI_ARGS_apply=-x"}, "plan"); rc != 0 {
		t.Fatalf("rc=%d stderr=%q", rc, stderr)
	}
	calls := readCalls(t, e.tfLog)
	if len(calls) != 1 {
		t.Fatalf("got %d calls, want 1", len(calls))
	}
	for k, want := range map[string]string{"GITHUB_LEGACY_CLIENT": "true", "TF_LOG_PROVIDER": "TRACE", "TF_CLI_ARGS_apply": "-x"} {
		if got, ok := calls[0].env[k]; !ok || got != want {
			t.Fatalf("%s=%q (recorded %v), want %q", k, got, ok, want)
		}
	}
}

func TestGhFakeFailAndRedirect(t *testing.T) {
	e := setup(t)
	e.gh.fail["/x"] = ghFail{Status: 502, Body: "{}", Header: map[string]string{"Retry-After": "3"}}
	e.gh.redirect["/a"] = "/b"
	e.gh.routes["/b"] = `{"ok":true}`
	e.gh.routes["/x"] = `{"ok":true}` // fail wins over routes

	resp, err := http.Get(e.gh.srv.URL + "/x")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || string(body) != "{}" || resp.Header.Get("Retry-After") != "3" {
		t.Fatalf("/x: status=%d body=%q Retry-After=%q, want 502 {} 3", resp.StatusCode, body, resp.Header.Get("Retry-After"))
	}

	resp, err = http.Get(e.gh.srv.URL + "/a")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/b" || string(body) != `{"ok":true}` {
		t.Fatalf("/a: status=%d final=%s body=%q, want 200 at /b", resp.StatusCode, resp.Request.URL.Path, body)
	}
	if hits := e.gh.hitsCopy(); !slices.Equal(hits, []string{"/x", "/a", "/b"}) {
		t.Fatalf("hits = %q", hits)
	}

	// Without a redirect, /a is a plain 404.
	delete(e.gh.redirect, "/a")
	resp, err = http.Get(e.gh.srv.URL + "/a")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("/a without redirect: status=%d, want 404", resp.StatusCode)
	}
}

func TestReadSeqOrdersGitHubAndTerraform(t *testing.T) {
	e := setup(t)
	resp, err := http.Get(e.gh.srv.URL + "/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, stderr, rc := runFake(t, nil, "plan"); rc != 0 {
		t.Fatalf("rc=%d stderr=%q", rc, stderr)
	}
	if _, stderr, rc := runFake(t, []string{"TF_DATA_DIR=/d"}, "plan"); rc != 0 {
		t.Fatalf("rc=%d stderr=%q", rc, stderr)
	}
	want := []string{"GH /x", "TF plan", "TF plan /d"}
	if got := readSeq(t, e.tfLog); !slices.Equal(got, want) {
		t.Fatalf("readSeq = %q, want %q", got, want)
	}
	// readCalls still sees only the terraform calls.
	if calls := readCalls(t, e.tfLog); len(calls) != 2 {
		t.Fatalf("readCalls saw %d calls, want 2", len(calls))
	}
}
