package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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
	everyRequestCounted(t, e)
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

// propsFake answers acme-org/demo's custom property values: GET lists them
// (null included, as GitHub does) and PATCH sets them; patches lists the
// PATCH bodies. sticky makes a PATCH succeed without changing anything.
type propsFake struct {
	mu      sync.Mutex
	values  map[string]any
	patches []string
	sticky  bool
}

func (f *propsFake) install(e *env) {
	e.gh.mu.Lock()
	defer e.gh.mu.Unlock()
	e.gh.handle = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/acme-org/demo/properties/values" {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			var out []map[string]any
			for _, n := range sorted(slices.Collect(maps.Keys(f.values))) {
				out = append(out, map[string]any{"property_name": n, "value": f.values[n]})
			}
			_ = json.NewEncoder(w).Encode(out)
		case http.MethodPatch:
			b, _ := io.ReadAll(r.Body)
			f.patches = append(f.patches, strings.TrimSpace(string(b)))
			var body struct {
				Properties []struct {
					Name  string `json:"property_name"`
					Value any    `json:"value"`
				} `json:"properties"`
			}
			_ = json.Unmarshal(b, &body)
			if !f.sticky {
				for _, p := range body.Properties {
					f.values[p.Name] = p.Value
				}
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return true
	}
}

// A live value the YAML does not set (and the state does not hold) is
// planned as an API-step clear: listed in the plan text, counted in
// api-changes, classified property-cleared, and in changes.txt (so the
// digest of a held plan covers it). Apply sends one PATCH with a null per
// name after the OpenTofu apply, and reads the values back.
func TestPlanAll_ClearsUnlistedPropertyValues(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	liveRepo(e, "acme-org", "demo")
	f := &propsFake{values: map[string]any{"team": "infra", "tier": "x"}}
	f.install(e)
	cfg := tree(t, "org", "", orgFiles(map[string]string{
		"org/custom-properties.yaml": "@custom-properties tier:\n  value_type: string\nteam:\n  value_type: string\n",
		"repos/demo.yaml":            "@repo description: d\ncustom_properties: {tier: x}\n",
	}))
	opt := DefaultOptions()
	opt.Classify = true
	res, err := PlanAll(cfg, 1, opt)
	if err != nil {
		t.Fatal(err)
	}
	r := res[RepoStack("demo")]
	if !strings.Contains(r.Summary, " api-changes=1") || !slices.Equal(r.APIChanges, []string{"custom_properties.team"}) || r.AdoptClean {
		t.Fatalf("demo result %+v", r)
	}
	if !strings.Contains(r.Summary, "class=unsafe(property-cleared)") || !slices.Equal(r.Unsafe, []string{"property-cleared"}) {
		t.Fatalf("demo class: summary %q unsafe %q", r.Summary, r.Unsafe)
	}
	if !strings.Contains(r.Text, "  - custom_properties.team: infra -> (cleared)\n") {
		t.Errorf("plan text lacks the clear:\n%s", r.Text)
	}
	changes := string(mustRead(t, filepath.Join(cfg.Dir, ChangesFile)))
	if !strings.Contains(changes, "repos/demo api:custom_properties.team PATCH want="+hashHex([]byte("null"))+"\n") {
		t.Fatalf("changes.txt lacks the clear:\n%s", changes)
	}
	sum := mustRead(t, filepath.Join(cfg.Dir, SummaryFile))
	sl := strings.Split(strings.TrimSuffix(string(sum), "\n"), "\n")
	m := digestTrailer.FindStringSubmatch(sl[len(sl)-1])
	blobs, err := readStateBlobs(cfg.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if m == nil || m[1] != PlanDigest(sum, []byte(changes), blobs) {
		t.Fatalf("digest trailer does not bind changes.txt:\n%s", sum)
	}
	// Without the clear line the digest differs: the approval covers it.
	var kept []string
	for _, l := range strings.SplitAfter(changes, "\n") {
		if !strings.Contains(l, "api:custom_properties.team") {
			kept = append(kept, l)
		}
	}
	if PlanDigest(sum, []byte(strings.Join(kept, "")), blobs) == m[1] {
		t.Fatal("digest does not change without the clear line")
	}
	if n := countGET(e, "/repos/acme-org/demo/properties/values"); n != 1 {
		t.Fatalf("plan read properties/values %d times, want 1", n)
	}

	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	want := `{"properties":[{"property_name":"team","value":null}]}`
	if !slices.Equal(f.patches, []string{want}) {
		t.Fatalf("PATCH bodies %q, want [%s]", f.patches, want)
	}
	if f.values["team"] != nil || f.values["tier"] != "x" {
		t.Fatalf("live after apply %v", f.values)
	}
	seq := readSeq(t, e.tfLog)
	tfApply, write := -1, -1
	for i, l := range seq {
		if strings.HasPrefix(l, "TF apply") {
			tfApply = i
		}
		if l == "GH /repos/acme-org/demo/properties/values" {
			write = i // the last hit: the read-back after the write
		}
	}
	if tfApply < 0 || write < tfApply {
		t.Fatalf("sequence %q: the clear must follow tofu apply", seq)
	}
}

// A clear GitHub accepts without clearing fails the read-back: an
// interrupted apply (exit 75).
func TestApply_PropertyClearNotTakenIsInterrupted(t *testing.T) {
	e := setup(t)
	liveRepo(e, "acme-org", "demo")
	f := &propsFake{values: map[string]any{"tier": "infra"}, sticky: true}
	f.install(e)
	cfg := tree(t, "org", "", orgFiles(map[string]string{"repos/demo.yaml": "@repo description: d\n"}))
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	err := Apply(cfg, RepoStack("demo"), DefaultOptions())
	var ai *ApplyInterruptedError
	if !errors.As(err, &ai) || ai.Stack != RepoStack("demo") {
		t.Fatalf("err %v, want *ApplyInterruptedError", err)
	}
	if len(f.patches) != 1 {
		t.Fatalf("patches %q", f.patches)
	}
}

// countGET counts the GETs of path the fake GitHub answered (a handled
// request is recorded as "<METHOD> <path>").
func countGET(e *env, path string) int {
	n := 0
	for _, h := range e.gh.hitsCopy() {
		if h == path || h == "GET "+path {
			n++
		}
	}
	return n
}

// A saved clear whose property the effective YAML now sets (matched
// case-insensitively: GitHub reported Team, the file says team) is stale:
// apply refuses it before the OpenTofu apply or any write, telling to plan
// again, instead of clearing the value OpenTofu is to set.
func TestApply_RefusesClearOfPropertyNowSetInYAML(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	liveRepo(e, "acme-org", "demo")
	f := &propsFake{values: map[string]any{"Team": "infra"}}
	f.install(e)
	files := orgFiles(map[string]string{
		"org/custom-properties.yaml": "@custom-properties team:\n  value_type: string\n",
		"repos/demo.yaml":            "@repo description: d\n",
	})
	cfg := tree(t, "org", "", files)
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	d, err := apistep.Load(filepath.Join(cfg.Dir, APIFile(RepoStack("demo"))))
	if err != nil || len(d.ClearProperties) != 1 || d.ClearProperties[0].Name != "Team" {
		t.Fatalf("saved diff %+v %v, want a clear of Team", d, err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Dir, "repos", "demo.yaml"), []byte(fmt.Sprintf(hdr, "repo")+"description: d\ncustom_properties: {team: core}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = Apply(cfg, RepoStack("demo"), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "custom_properties.Team") || !strings.Contains(err.Error(), "run plan again") {
		t.Fatalf("err %v, want a refusal naming custom_properties.Team, run plan again", err)
	}
	if got := applied(t, e); len(got) != 0 || len(f.patches) != 0 {
		t.Fatalf("applied %q, patches %q", got, f.patches)
	}
}

// A repo stack whose OpenTofu plan is "No changes." (so plan records
// NoChangesFile) but whose API diff clears a value is still applied by
// apply-all: the record lets apply-all skip `tofu show`, never the API
// step (planHasChanges reads the API diff first).
func TestApplyAll_NoChangesPlanStillClearsProperties(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	liveRepo(e, "acme-org", "demo")
	f := &propsFake{values: map[string]any{"tier": "x"}}
	f.install(e)
	cfg := tree(t, "org", "", orgFiles(map[string]string{"repos/demo.yaml": "@repo description: d\n"}))
	res, err := PlanAll(cfg, 1, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if r := res[RepoStack("demo")]; r.Summary != "No changes. api-changes=1" || !slices.Equal(r.APIChanges, []string{"custom_properties.tier"}) {
		t.Fatalf("demo result %+v", r)
	}
	if !recordedNoChanges(filepath.Join(cfg.Dir, NoChangesFile(RepoStack("demo"))), filepath.Join(cfg.Dir, PlanFile(RepoStack("demo")))) {
		t.Fatal("plan did not record the OpenTofu plan as No changes.")
	}
	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	want := `{"properties":[{"property_name":"tier","value":null}]}`
	if !slices.Equal(f.patches, []string{want}) || f.values["tier"] != nil {
		t.Fatalf("PATCH bodies %q (want [%s]), tier = %v", f.patches, want, f.values["tier"])
	}
	if exists(filepath.Join(cfg.Dir, APIFile(RepoStack("demo")))) {
		t.Error("API diff left after apply")
	}
}
