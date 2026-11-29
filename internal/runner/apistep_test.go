package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/TohaUA/github-yaml/internal/apistep"
)

// pvrFake answers jdoe/demo's private-vulnerability-reporting endpoint with
// a live value that PUT and DELETE change; writes lists the writes.
type pvrFake struct {
	mu      sync.Mutex
	enabled bool
	writes  []string
}

func (f *pvrFake) install(e *env) {
	e.gh.mu.Lock()
	defer e.gh.mu.Unlock()
	e.gh.handle = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/jdoe/demo/private-vulnerability-reporting" {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			fmt.Fprintf(w, `{"enabled":%v}`, f.enabled)
		case http.MethodPut, http.MethodDelete:
			f.enabled = r.Method == http.MethodPut
			f.writes = append(f.writes, r.Method)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return true
	}
}

const communityRepo = "@repo description: d\nvisibility: public\ncommunity:\n  private_vulnerability_reporting: true\n"

// The .tfplan says "No changes." and the API diff holds one change:
// plan-all records it (api-changes=1), apply-all applies the stack, runs the
// API write after the OpenTofu apply, and removes both plan files.
func TestPlanAll_APIOnlyChangeIsApplied(t *testing.T) {
	e := setup(t)
	f := &pvrFake{}
	f.install(e)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": communityRepo, "repos/other.yaml": "@repo description: o\n"})
	res, err := PlanAll(cfg, 1, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if r := res[RepoStack("demo")]; r.Summary != "No changes. api-changes=1" || !slices.Equal(r.APIChanges, []string{"community.private_vulnerability_reporting"}) || r.AdoptClean {
		t.Fatalf("demo result %+v", r)
	}
	if !strings.Contains(res[RepoStack("demo")].Text, "community.private_vulnerability_reporting") {
		t.Errorf("plan text lacks the API change:\n%s", res[RepoStack("demo")].Text)
	}
	sum := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile)))
	if !strings.Contains(sum, "repos/demo: No changes. api-changes=1\n") || !strings.Contains(sum, "repos/other: No changes.\n") {
		t.Fatalf("summary:\n%s", sum)
	}
	apiFile := filepath.Join(cfg.Dir, APIFile(RepoStack("demo")))
	d, err := apistep.Load(apiFile)
	if err != nil || len(d.Changes) != 1 || d.Changes[0].Method != "PUT" {
		t.Fatalf("saved diff %+v %v", d, err)
	}
	if sum, _ := apistep.FileSHA256(filepath.Join(cfg.Dir, PlanFile(RepoStack("demo")))); d.PlanSHA256 != sum {
		t.Fatalf("diff hash %q, plan file hash %q", d.PlanSHA256, sum)
	}
	// A stack without community still gets an (empty) diff file.
	if od, err := apistep.Load(filepath.Join(cfg.Dir, APIFile(RepoStack("other")))); err != nil || len(od.Changes) != 0 {
		t.Fatalf("other's diff %+v %v", od, err)
	}

	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := applied(t, e); !slices.Equal(got, []string{"demo.tfplan"}) {
		t.Fatalf("applied %q, want only demo.tfplan", got)
	}
	if !slices.Equal(f.writes, []string{"PUT"}) || !f.enabled {
		t.Fatalf("writes %q enabled %v", f.writes, f.enabled)
	}
	for _, p := range []string{PlanFile(RepoStack("demo")), APIFile(RepoStack("demo"))} {
		if exists(filepath.Join(cfg.Dir, p)) {
			t.Errorf("%s left after apply", p)
		}
	}
	// The write came after the OpenTofu apply.
	seq := readSeq(t, e.tfLog)
	tfApply, write := -1, -1
	for i, l := range seq {
		if strings.HasPrefix(l, "TF apply") {
			tfApply = i
		}
		if l == "GH /repos/jdoe/demo/private-vulnerability-reporting" {
			write = i // the last hit: the read-back after the write
		}
	}
	if tfApply < 0 || write < tfApply {
		t.Fatalf("sequence %q: the API step must follow tofu apply", seq)
	}
}

// apply refuses a repo stack whose API diff is missing or was planned with
// another plan file, before any OpenTofu apply or write.
func TestApply_RefusesMissingOrForeignAPIDiff(t *testing.T) {
	e := setup(t)
	f := &pvrFake{}
	f.install(e)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": communityRepo})
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	apiFile := filepath.Join(cfg.Dir, APIFile(RepoStack("demo")))
	saved := mustRead(t, apiFile)
	var d apistep.Diff
	if err := json.Unmarshal(saved, &d); err != nil {
		t.Fatal(err)
	}
	d.PlanSHA256 = strings.Repeat("0", 64)
	if err := apistep.Save(apiFile, d); err != nil {
		t.Fatal(err)
	}
	if err := Apply(cfg, RepoStack("demo"), DefaultOptions()); err == nil || !strings.Contains(err.Error(), "run plan again") {
		t.Fatalf("foreign diff: err %v", err)
	}
	if err := os.Remove(apiFile); err != nil {
		t.Fatal(err)
	}
	if err := Apply(cfg, RepoStack("demo"), DefaultOptions()); err == nil || !strings.Contains(err.Error(), "run plan first") {
		t.Fatalf("missing diff: err %v", err)
	}
	if got := applied(t, e); len(got) != 0 || len(f.writes) != 0 {
		t.Fatalf("applied %q, writes %q", got, f.writes)
	}
}

// A failed write after the OpenTofu apply is an interrupted apply (exit 75)
// when GitHub was written to, and the plan files are gone either way.
func TestApply_APIStepFailureIsInterrupted(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\nvisibility: public\ncommunity:\n  private_vulnerability_reporting: true\n  code_scanning_default_setup: configured\n"})
	f := &pvrFake{}
	f.install(e)
	e.gh.routes["/repos/jdoe/demo/code-scanning/default-setup"] = `{"state":"not-configured"}`
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	// The PVR write succeeds; the code scanning PATCH answers 422.
	e.gh.fail["/repos/jdoe/demo/code-scanning/default-setup"] = ghFail{Status: 422, Body: `{"message":"no"}`}
	err := Apply(cfg, RepoStack("demo"), DefaultOptions())
	var ai *ApplyInterruptedError
	if !errors.As(err, &ai) || ai.Stack != RepoStack("demo") {
		t.Fatalf("err %v, want *ApplyInterruptedError", err)
	}
	for _, p := range []string{PlanFile(RepoStack("demo")), APIFile(RepoStack("demo"))} {
		if exists(filepath.Join(cfg.Dir, p)) {
			t.Errorf("%s left after an interrupted API step", p)
		}
	}
}

// removeStalePlans deletes every saved API diff with the plans.
func TestRemoveStalePlans_DeletesAPIFiles(t *testing.T) {
	dir := t.TempDir()
	files := []string{
		filepath.Join(".plans", "repos", "a.tfplan"),
		filepath.Join(".plans", "api", "repos", "a.json"),
		filepath.Join(".plans", "api", "repos", "b.json"),
		filepath.Join(".plans", "imports", "repos", "a.json"),
	}
	for _, p := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeStalePlans(dir); err != nil {
		t.Fatal(err)
	}
	for i, p := range files {
		if got, want := exists(filepath.Join(dir, p)), i == 3; got != want {
			t.Errorf("%s exists = %v, want %v", p, got, want)
		}
	}
}

// --require no-changes and adopt-clean fail on API changes alone.
func TestGate_NoChangesCountsAPIChanges(t *testing.T) {
	res := Result{Summary: "No changes. api-changes=1", APIChanges: []string{"community.private_vulnerability_reporting"}}
	for _, req := range []string{RequireNoChanges, RequireAdoptClean} {
		ok, reason := CheckRequire(req, res)
		if ok || reason != "1 api changes" {
			t.Errorf("%s: ok=%v reason %q, want a failure naming 1 api changes", req, ok, reason)
		}
	}
	if ok, _ := CheckRequire(RequireNoChanges, Result{Summary: "No changes."}); !ok {
		t.Error("no-changes failed without changes")
	}

	// End to end: the gate removes both plan files.
	e := setup(t)
	f := &pvrFake{}
	f.install(e)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": communityRepo})
	opt := DefaultOptions()
	opt.Require = RequireNoChanges
	if _, err := Plan(cfg, RepoStack("demo"), opt); err == nil {
		t.Fatal("no-changes passed with an API change")
	}
	for _, p := range []string{PlanFile(RepoStack("demo")), APIFile(RepoStack("demo"))} {
		if exists(filepath.Join(cfg.Dir, p)) {
			t.Errorf("%s left after a failed gate", p)
		}
	}
}
