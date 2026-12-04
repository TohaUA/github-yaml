package apistep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// fakeGH holds the four community settings of acme-org/demo and answers the
// REST endpoints of those settings, writes included, recording every
// request.
type fakeGH struct {
	mu       sync.Mutex
	approval string
	pvr      bool
	prPolicy string
	csState  string
	reqs     []string
	// fail answers "<METHOD> <path>" with that status instead.
	fail map[string]int
	// sticky ignores writes to that key (the write "succeeds" but the value
	// stays), to exercise the re-read check.
	sticky map[string]bool
}

const base = "/repos/acme-org/demo"

func newFakeGH() *fakeGH {
	return &fakeGH{approval: "first_time_contributors", prPolicy: "all", csState: "not-configured",
		fail: map[string]int{}, sticky: map[string]bool{}}
}

func (f *fakeGH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.URL.Path
	f.reqs = append(f.reqs, key)
	if st, ok := f.fail[key]; ok {
		w.WriteHeader(st)
		fmt.Fprint(w, `{"message":"scripted failure"}`)
		return
	}
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch key {
	case "GET " + base + "/actions/permissions/fork-pr-contributor-approval":
		reply(map[string]any{"approval_policy": f.approval})
	case "PUT " + base + "/actions/permissions/fork-pr-contributor-approval":
		if !f.sticky[KeyForkPRApproval] {
			f.approval, _ = body["approval_policy"].(string)
		}
		w.WriteHeader(http.StatusNoContent)
	case "GET " + base + "/private-vulnerability-reporting":
		reply(map[string]any{"enabled": f.pvr})
	case "PUT " + base + "/private-vulnerability-reporting":
		if !f.sticky[KeyPrivateVulnerabilityReporting] {
			f.pvr = true
		}
		w.WriteHeader(http.StatusNoContent)
	case "DELETE " + base + "/private-vulnerability-reporting":
		if !f.sticky[KeyPrivateVulnerabilityReporting] {
			f.pvr = false
		}
		w.WriteHeader(http.StatusNoContent)
	case "GET " + base:
		reply(map[string]any{"name": "demo", "pull_request_creation_policy": f.prPolicy})
	case "PATCH " + base:
		if !f.sticky[KeyPullRequestCreation] {
			f.prPolicy, _ = body["pull_request_creation_policy"].(string)
		}
		reply(map[string]any{"name": "demo", "pull_request_creation_policy": f.prPolicy})
	case "GET " + base + "/code-scanning/default-setup":
		reply(map[string]any{"state": f.csState, "languages": []string{"go"}})
	case "PATCH " + base + "/code-scanning/default-setup":
		if !f.sticky[KeyCodeScanningDefaultSetup] {
			f.csState, _ = body["state"].(string)
		}
		reply(map[string]any{})
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

func (f *fakeGH) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func (f *fakeGH) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = nil
}

func client(t *testing.T, f *fakeGH) *ghapi.Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t0 := time.Unix(1_700_000_000, 0)
	return ghapi.New(srv.URL, "tok",
		ghapi.WithClock(func() time.Time { return t0 }, func(context.Context, time.Duration) error { return nil }),
		ghapi.WithLogger(func(string, ...any) {}))
}

// planFile writes a stand-in .tfplan and returns its path.
func planFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "demo.tfplan")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// Plan reads only the keys present in want: no request for an absent key,
// and an equal live value is no change.
func TestApistepPlan_OnlyManagedKeys(t *testing.T) {
	f := newFakeGH()
	c := client(t, f)
	ctx := context.Background()

	d, err := Plan(ctx, c, "acme-org", "demo", map[string]any{})
	if err != nil || len(d.Changes) != 0 || d.Repo != "demo" {
		t.Fatalf("empty want: %+v %v", d, err)
	}
	if got := f.requests(); len(got) != 0 {
		t.Fatalf("empty want sent %q", got)
	}

	d, err = Plan(ctx, c, "acme-org", "demo", map[string]any{KeyPrivateVulnerabilityReporting: true, KeyPullRequestCreation: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := f.requests(), []string{"GET " + base + "/private-vulnerability-reporting", "GET " + base}; !reflect.DeepEqual(got, want) {
		t.Fatalf("requests %q, want %q", got, want)
	}
	want := []Change{{Key: KeyPrivateVulnerabilityReporting, Live: false, Want: true, Method: "PUT", Path: base + "/private-vulnerability-reporting"}}
	if !reflect.DeepEqual(d.Changes, want) {
		t.Fatalf("changes %+v, want %+v", d.Changes, want)
	}

	// Every key, in the fixed order; disabling reporting is a DELETE.
	f.reset()
	f.pvr = true
	d, err = Plan(ctx, c, "acme-org", "demo", map[string]any{
		KeyCodeScanningDefaultSetup: "configured", KeyPullRequestCreation: "collaborators_only",
		KeyPrivateVulnerabilityReporting: false, KeyForkPRApproval: "all_external_contributors",
	})
	if err != nil {
		t.Fatal(err)
	}
	var keys, methods []string
	for _, ch := range d.Changes {
		keys, methods = append(keys, ch.Key), append(methods, ch.Method)
	}
	if !reflect.DeepEqual(keys, Keys) || !reflect.DeepEqual(methods, []string{"PUT", "DELETE", "PATCH", "PATCH"}) {
		t.Fatalf("keys %q methods %q", keys, methods)
	}
	if d.Changes[0].Body == nil || d.Changes[1].Body != nil {
		t.Fatalf("bodies %+v", d.Changes)
	}

	// A key the step does not know, or a value outside its enum, is an
	// error before any request.
	for _, w := range []map[string]any{{"interaction_limit": "none"}, {KeyForkPRApproval: "everyone"}, {KeyPrivateVulnerabilityReporting: "yes"}} {
		f.reset()
		if _, err := Plan(ctx, c, "acme-org", "demo", w); err == nil {
			t.Errorf("want %v: no error", w)
		}
		if got := f.requests(); len(got) != 0 {
			t.Errorf("want %v sent %q", w, got)
		}
	}

	// A managed key whose endpoint answers 403 fails the plan.
	f.fail["GET "+base+"/code-scanning/default-setup"] = http.StatusForbidden
	if _, err := Plan(ctx, c, "acme-org", "demo", map[string]any{KeyCodeScanningDefaultSetup: "configured"}); err == nil || !strings.Contains(err.Error(), KeyCodeScanningDefaultSetup) {
		t.Fatalf("403: err %v", err)
	}
}

// For a repository the plan creates, nothing can be read: every managed key
// becomes a change.
func TestApistepPlanCreate_EveryKeyIsAChange(t *testing.T) {
	d, err := PlanCreate("acme-org", "demo", map[string]any{KeyPullRequestCreation: "collaborators_only", KeyPrivateVulnerabilityReporting: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Changes) != 2 || d.Changes[0].Key != KeyPrivateVulnerabilityReporting || d.Changes[0].Live != nil || d.Changes[1].Method != "PATCH" {
		t.Fatalf("%+v", d)
	}
}

func TestApistepSaveLoad_RoundTrip(t *testing.T) {
	d := Diff{Repo: "demo", PlanSHA256: "ab", Changes: []Change{
		{Key: KeyForkPRApproval, Live: "first_time_contributors", Want: "all_external_contributors", Method: "PUT",
			Path: base + "/actions/permissions/fork-pr-contributor-approval", Body: map[string]any{"approval_policy": "all_external_contributors"}},
		{Key: KeyPrivateVulnerabilityReporting, Live: false, Want: true, Method: "PUT", Path: base + "/private-vulnerability-reporting"},
	}}
	p := filepath.Join(t.TempDir(), "api", "repos", "demo.json")
	if err := Save(p, d); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, d) {
		t.Fatalf("loaded %+v, want %+v", got, d)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Fatal("missing file: no error")
	}
}

func plannedDiff(t *testing.T, c *ghapi.Client, pf string, want map[string]any) Diff {
	t.Helper()
	d, err := Plan(context.Background(), c, "acme-org", "demo", want)
	if err != nil {
		t.Fatal(err)
	}
	if d.PlanSHA256, err = FileSHA256(pf); err != nil {
		t.Fatal(err)
	}
	return d
}

// Apply refuses a diff planned next to another plan file, before any write.
func TestApistepApply_RefusesPlanHashMismatch(t *testing.T) {
	f := newFakeGH()
	c := client(t, f)
	pf := planFile(t, "plan one")
	d := plannedDiff(t, c, pf, map[string]any{KeyPrivateVulnerabilityReporting: true})
	if err := os.WriteFile(pf, []byte("plan two"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.reset()
	err := Apply(context.Background(), c, "acme-org", d, pf)
	if err == nil || !strings.Contains(err.Error(), "plan") || errors.Is(err, ErrPartial) {
		t.Fatalf("err %v", err)
	}
	if got := f.requests(); len(got) != 0 {
		t.Fatalf("requests %q after a hash mismatch", got)
	}
	// A change outside the diff's own repository is refused too.
	d.PlanSHA256, _ = FileSHA256(pf)
	d.Changes[0].Path = "/repos/acme-org/other/private-vulnerability-reporting"
	if err := Apply(context.Background(), c, "acme-org", d, pf); err == nil {
		t.Fatal("foreign path applied")
	}
	if got := f.requests(); len(got) != 0 {
		t.Fatalf("requests %q for a foreign path", got)
	}
}

// Apply writes the changes in order, then re-reads every value; a value that
// did not take is an error (ErrPartial: GitHub was written to).
func TestApistepApply_VerifiesAfterWrite(t *testing.T) {
	f := newFakeGH()
	c := client(t, f)
	pf := planFile(t, "plan")
	want := map[string]any{KeyForkPRApproval: "all_external_contributors", KeyPrivateVulnerabilityReporting: true}
	d := plannedDiff(t, c, pf, want)
	f.reset()
	if err := Apply(context.Background(), c, "acme-org", d, pf); err != nil {
		t.Fatal(err)
	}
	wantReqs := []string{
		"PUT " + base + "/actions/permissions/fork-pr-contributor-approval",
		"PUT " + base + "/private-vulnerability-reporting",
		"GET " + base + "/actions/permissions/fork-pr-contributor-approval",
		"GET " + base + "/private-vulnerability-reporting",
	}
	if got := f.requests(); !reflect.DeepEqual(got, wantReqs) {
		t.Fatalf("requests %q, want %q", got, wantReqs)
	}
	if f.approval != "all_external_contributors" || !f.pvr {
		t.Fatalf("live after apply: %q %v", f.approval, f.pvr)
	}

	// A write GitHub accepts but does not keep fails the re-read.
	f2 := newFakeGH()
	c2 := client(t, f2)
	d2 := plannedDiff(t, c2, pf, map[string]any{KeyCodeScanningDefaultSetup: "configured"})
	f2.sticky[KeyCodeScanningDefaultSetup] = true
	err := Apply(context.Background(), c2, "acme-org", d2, pf)
	if !errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), KeyCodeScanningDefaultSetup) {
		t.Fatalf("err %v, want ErrPartial naming the key", err)
	}
}

// A failure on the first write is a plain error (nothing was written); a
// failure after a write is ErrPartial.
func TestApistepApply_PartialIsErrPartial(t *testing.T) {
	f := newFakeGH()
	c := client(t, f)
	pf := planFile(t, "plan")
	want := map[string]any{KeyForkPRApproval: "all_external_contributors", KeyPullRequestCreation: "collaborators_only"}
	d := plannedDiff(t, c, pf, want)

	f.fail["PUT "+base+"/actions/permissions/fork-pr-contributor-approval"] = http.StatusUnprocessableEntity
	err := Apply(context.Background(), c, "acme-org", d, pf)
	if err == nil || errors.Is(err, ErrPartial) {
		t.Fatalf("first write failed: err %v, want a plain error", err)
	}
	delete(f.fail, "PUT "+base+"/actions/permissions/fork-pr-contributor-approval")

	f.fail["PATCH "+base] = http.StatusUnprocessableEntity
	err = Apply(context.Background(), c, "acme-org", d, pf)
	if !errors.Is(err, ErrPartial) {
		t.Fatalf("second write failed: err %v, want ErrPartial", err)
	}
	var ae *ghapi.APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusUnprocessableEntity {
		t.Fatalf("err %v does not wrap the API error", err)
	}
}
