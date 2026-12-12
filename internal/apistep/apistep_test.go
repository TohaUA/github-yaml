package apistep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
	// props are the repository's custom property values by name (nil: no
	// value); a name not in props is not defined, and a PATCH naming one is
	// refused whole with 422 "Unexpected property", as GitHub does.
	props map[string]any
	// patches are the bodies of PATCH /properties/values, raw.
	patches []string
	// deleteOnPatch are properties deleted (definition and value) just
	// before the next PATCH /properties/values is served: deleted between
	// Apply's read and its write.
	deleteOnPatch []string
	// defaults are required properties' default_value: GitHub reports the
	// default after a null write instead of clearing the value. GET
	// /orgs/acme-org/properties/schema lists every property of props.
	defaults map[string]string
}

const base = "/repos/acme-org/demo"

func newFakeGH() *fakeGH {
	return &fakeGH{approval: "first_time_contributors", prPolicy: "all", csState: "not-configured",
		fail: map[string]int{}, sticky: map[string]bool{}, props: map[string]any{}}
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
	case "GET " + base + "/properties/values":
		out := []map[string]any{}
		for _, n := range slices.Sorted(maps.Keys(f.props)) {
			out = append(out, map[string]any{"property_name": n, "value": f.props[n]})
		}
		reply(out)
	case "GET /orgs/acme-org/properties/schema":
		out := []map[string]any{}
		for _, n := range slices.Sorted(maps.Keys(f.props)) {
			d := map[string]any{"property_name": n, "source_type": "organization", "value_type": "string"}
			if v, ok := f.defaults[n]; ok {
				d["required"], d["default_value"] = true, v
			}
			out = append(out, d)
		}
		reply(out)
	case "PATCH " + base + "/properties/values":
		f.patches = append(f.patches, string(b))
		for _, n := range f.deleteOnPatch {
			delete(f.props, n)
		}
		f.deleteOnPatch = nil
		list, _ := body["properties"].([]any)
		for _, p := range list {
			n, _ := p.(map[string]any)["property_name"].(string)
			if _, ok := f.props[n]; !ok {
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprintf(w, `{"message":"Unexpected property: %s"}`, n)
				return
			}
		}
		if !f.sticky["custom_properties"] {
			for _, p := range list {
				m := p.(map[string]any)
				n := m["property_name"].(string)
				f.props[n] = m["value"]
				if d, ok := f.defaults[n]; ok && m["value"] == nil {
					f.props[n] = d
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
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

// clearDiff is a diff that clears names on acme-org/demo, planned with pf.
func clearDiff(t *testing.T, pf string, names ...string) Diff {
	t.Helper()
	d := Diff{Repo: "demo", Changes: []Change{}}
	for _, n := range names {
		d.ClearProperties = append(d.ClearProperties, PropertyClear{Name: n, Live: []string{"infra"}})
	}
	var err error
	if d.PlanSHA256, err = FileSHA256(pf); err != nil {
		t.Fatal(err)
	}
	return d
}

// A diff that only clears custom property values has changes, and survives
// Save and Load.
func TestApistepClearProperties_HasChangesAndRoundTrip(t *testing.T) {
	d := Diff{Repo: "demo", PlanSHA256: "ab", Changes: []Change{},
		ClearProperties: []PropertyClear{{Name: "langs", Live: []string{"go", "dart"}}, {Name: "team", Live: []string{"infra"}}}}
	if !d.HasChanges() {
		t.Fatal("a diff with clears has no changes")
	}
	if (Diff{Repo: "demo"}).HasChanges() {
		t.Fatal("an empty diff has changes")
	}
	p := filepath.Join(t.TempDir(), "demo.json")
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
}

// Apply reads the values once before any write, clears every planned value
// with one PATCH of /properties/values, null for each name in order, after
// the community writes, then reads the values back once.
func TestApistepApply_ClearsPropertiesInOneRequest(t *testing.T) {
	f := newFakeGH()
	f.props = map[string]any{"langs": []any{"go"}, "team": "infra", "tier": "prod"}
	c := client(t, f)
	pf := planFile(t, "plan")
	d := plannedDiff(t, c, pf, map[string]any{KeyPrivateVulnerabilityReporting: true})
	d.ClearProperties = []PropertyClear{{Name: "langs", Live: []string{"go"}}, {Name: "team", Live: []string{"infra"}}}
	f.reset()
	if err := Apply(context.Background(), c, "acme-org", d, pf); err != nil {
		t.Fatal(err)
	}
	wantReqs := []string{
		"GET " + base + "/properties/values",
		"PUT " + base + "/private-vulnerability-reporting",
		"PATCH " + base + "/properties/values",
		"GET " + base + "/private-vulnerability-reporting",
		"GET " + base + "/properties/values",
	}
	if got := f.requests(); !reflect.DeepEqual(got, wantReqs) {
		t.Fatalf("requests %q, want %q", got, wantReqs)
	}
	wantBody := `{"properties":[{"property_name":"langs","value":null},{"property_name":"team","value":null}]}`
	if len(f.patches) != 1 || strings.TrimSpace(f.patches[0]) != wantBody {
		t.Fatalf("PATCH bodies %q, want one %s", f.patches, wantBody)
	}
	if f.props["langs"] != nil || f.props["team"] != nil || f.props["tier"] != "prod" {
		t.Fatalf("live after apply: %v", f.props)
	}
}

// A clear GitHub accepts but does not keep fails the read-back: ErrPartial
// naming the property.
func TestApistepApply_ClearReadBackMismatchIsErrPartial(t *testing.T) {
	f := newFakeGH()
	f.props = map[string]any{"team": "infra"}
	f.sticky["custom_properties"] = true
	c := client(t, f)
	pf := planFile(t, "plan")
	err := Apply(context.Background(), c, "acme-org", clearDiff(t, pf, "team"), pf)
	if !errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), "custom_properties.team") {
		t.Fatalf("err %v, want ErrPartial naming custom_properties.team", err)
	}
}

// A failed clear is a plain error when it is the step's first write, and
// ErrPartial after a community write.
func TestApistepApply_ClearFailure(t *testing.T) {
	f := newFakeGH()
	f.props = map[string]any{"team": "infra"}
	c := client(t, f)
	pf := planFile(t, "plan")
	f.fail["PATCH "+base+"/properties/values"] = http.StatusForbidden
	err := Apply(context.Background(), c, "acme-org", clearDiff(t, pf, "team"), pf)
	if err == nil || errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), "custom_properties") {
		t.Fatalf("first write: err %v, want a plain error naming custom_properties", err)
	}
	d := plannedDiff(t, c, pf, map[string]any{KeyPrivateVulnerabilityReporting: true})
	d.ClearProperties = []PropertyClear{{Name: "team", Live: []string{"infra"}}}
	err = Apply(context.Background(), c, "acme-org", d, pf)
	var ae *ghapi.APIError
	if !errors.Is(err, ErrPartial) || !errors.As(err, &ae) || ae.Status != http.StatusForbidden {
		t.Fatalf("after a write: err %v, want ErrPartial wrapping the 403", err)
	}
}

// A property deleted between plan and apply (GitHub clears its values with
// the definition) has no value at Apply's read: it is done and left out of
// the PATCH. Deleted between that read and the PATCH, it makes GitHub refuse
// the PATCH with 422 "Unexpected property"; the read-back decides: when no
// cleared name has a value left, the clear is done; when one still has, the
// 422 is the error.
func TestApistepApply_ClearOfDeletedProperty(t *testing.T) {
	f := newFakeGH()
	f.props = map[string]any{} // team was deleted: no value, not defined
	c := client(t, f)
	pf := planFile(t, "plan")
	if err := Apply(context.Background(), c, "acme-org", clearDiff(t, pf, "team"), pf); err != nil {
		t.Fatalf("deleted before apply: %v", err)
	}
	if got := f.requests(); !reflect.DeepEqual(got, []string{"GET " + base + "/properties/values"}) || len(f.patches) != 0 {
		t.Fatalf("deleted before apply: requests %q patches %q, want only the read", got, f.patches)
	}

	// langs was deleted before apply, team was not: only team is sent.
	f.reset()
	f.props = map[string]any{"team": "infra"}
	if err := Apply(context.Background(), c, "acme-org", clearDiff(t, pf, "langs", "team"), pf); err != nil {
		t.Fatalf("one deleted before apply: %v", err)
	}
	if want := `{"properties":[{"property_name":"team","value":null}]}`; len(f.patches) != 1 || strings.TrimSpace(f.patches[0]) != want || f.props["team"] != nil {
		t.Fatalf("one deleted before apply: patches %q (want one %s), team = %v", f.patches, want, f.props["team"])
	}

	// team is deleted after the read, before the PATCH: 422, and the
	// read-back finds no value.
	f.reset()
	f.patches = nil
	f.props = map[string]any{"team": "infra"}
	f.deleteOnPatch = []string{"team"}
	if err := Apply(context.Background(), c, "acme-org", clearDiff(t, pf, "team"), pf); err != nil {
		t.Fatalf("deleted during apply: %v", err)
	}
	if got := f.requests(); !reflect.DeepEqual(got, []string{"GET " + base + "/properties/values", "PATCH " + base + "/properties/values", "GET " + base + "/properties/values"}) {
		t.Fatalf("deleted during apply: requests %q", got)
	}

	// langs is deleted after the read, team still has its value: GitHub
	// refused the whole request, so team is not cleared.
	f.props = map[string]any{"langs": "infra", "team": "infra"}
	f.deleteOnPatch = []string{"langs"}
	err := Apply(context.Background(), c, "acme-org", clearDiff(t, pf, "langs", "team"), pf)
	var ae *ghapi.APIError
	if err == nil || errors.Is(err, ErrPartial) || !errors.As(err, &ae) || ae.Status != http.StatusUnprocessableEntity {
		t.Fatalf("value left: err %v, want the plain 422", err)
	}
	if f.props["team"] != "infra" {
		t.Fatalf("team = %v", f.props["team"])
	}
}

// A value already unset at apply (null, or an empty multi_select list) is
// done: no PATCH is sent for it.
func TestApistepApply_ClearOfUnsetValueIsDone(t *testing.T) {
	f := newFakeGH()
	f.props = map[string]any{"langs": []any{}, "team": nil}
	c := client(t, f)
	pf := planFile(t, "plan")
	if err := Apply(context.Background(), c, "acme-org", clearDiff(t, pf, "langs", "team"), pf); err != nil {
		t.Fatal(err)
	}
	if got := f.requests(); !reflect.DeepEqual(got, []string{"GET " + base + "/properties/values"}) || len(f.patches) != 0 {
		t.Fatalf("requests %q patches %q, want only the read", got, f.patches)
	}
}

// A value that changed since plan is refused before any write of the step,
// the community writes included: a plain error (GitHub unchanged) telling
// to plan again.
func TestApistepApply_ClearRefusesValueChangedSincePlan(t *testing.T) {
	f := newFakeGH()
	f.props = map[string]any{"team": "infra"}
	c := client(t, f)
	pf := planFile(t, "plan")
	d := plannedDiff(t, c, pf, map[string]any{KeyPrivateVulnerabilityReporting: true})
	d.ClearProperties = []PropertyClear{{Name: "team", Live: []string{"infra"}}}
	f.props["team"] = "platform" // set on GitHub after the plan
	f.reset()
	err := Apply(context.Background(), c, "acme-org", d, pf)
	if err == nil || errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), "custom_properties.team") ||
		!strings.Contains(err.Error(), "changed since plan") || !strings.Contains(err.Error(), "run plan again") {
		t.Fatalf("err %v, want a plain error naming custom_properties.team, changed since plan, run plan again", err)
	}
	if got := f.requests(); !reflect.DeepEqual(got, []string{"GET " + base + "/properties/values"}) {
		t.Fatalf("requests %q, want only the read", got)
	}
	if f.pvr || f.props["team"] != "platform" {
		t.Fatalf("GitHub changed: pvr %v team %v", f.pvr, f.props["team"])
	}
}

// GitHub falls back to a required property's default_value instead of
// clearing it: the read-back accepts a value equal to the default GitHub
// reports for the property (GET /orgs/{org}/properties/schema, read only
// when a value is left). Any other value left is still ErrPartial.
func TestApistepApply_ClearReadBackAcceptsDefault(t *testing.T) {
	f := newFakeGH()
	f.props = map[string]any{"tier": "prod"}
	f.defaults = map[string]string{"tier": "internal"}
	c := client(t, f)
	pf := planFile(t, "plan")
	d := clearDiff(t, pf)
	d.ClearProperties = []PropertyClear{{Name: "tier", Live: []string{"prod"}}}
	if err := Apply(context.Background(), c, "acme-org", d, pf); err != nil {
		t.Fatalf("default left: %v", err)
	}
	if f.props["tier"] != "internal" {
		t.Fatalf("tier = %v", f.props["tier"])
	}
	if got := f.requests(); !slices.Contains(got, "GET /orgs/acme-org/properties/schema") {
		t.Fatalf("requests %q: the defaults were not read", got)
	}

	f.props["tier"] = "prod"
	f.sticky["custom_properties"] = true
	err := Apply(context.Background(), c, "acme-org", d, pf)
	if !errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), "custom_properties.tier") {
		t.Fatalf("non-default left: err %v, want ErrPartial naming custom_properties.tier", err)
	}
}

// Apply refuses a saved clear list that is not the planned one (empty,
// unsorted or repeated names) before any request.
func TestApistepApply_RefusesBadClearList(t *testing.T) {
	f := newFakeGH()
	c := client(t, f)
	pf := planFile(t, "plan")
	for _, names := range [][]string{{""}, {"team", "langs"}, {"team", "team"}} {
		f.reset()
		err := Apply(context.Background(), c, "acme-org", clearDiff(t, pf, names...), pf)
		if err == nil || !strings.Contains(err.Error(), "run plan again") {
			t.Errorf("%q: err %v", names, err)
		}
		if got := f.requests(); len(got) != 0 {
			t.Errorf("%q: requests %q", names, got)
		}
	}
}
