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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// oidcFake is acme-org's OIDC custom property inclusion list as GitHub
// serves it (verified against the GitHub REST API on 2026-12-05): GET lists
// {"custom_property_name","inclusion_source"}; POST of a name already
// included, in any case, is 422 "already been taken"; POST of an undefined
// property is 404; DELETE of a name not included is 404.
type oidcFake struct {
	mu         sync.Mutex
	included   []string // organization-sourced, as created
	enterprise []string
	defined    map[string]bool // lower-case names; nil: every name defined
	reqs       []string
	// fail answers "<METHOD> <path>" with that status instead.
	fail map[string]int
	// sticky drops writes (they answer success but change nothing).
	sticky bool
	// schema is the body of GET /orgs/acme-org/properties/schema ("[]"
	// when empty).
	schema string
}

const oidcPath = "/orgs/acme-org/actions/oidc/customization/properties/repo"

func (f *oidcFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	idx := func(name string) int {
		return slices.IndexFunc(f.included, func(n string) bool { return strings.EqualFold(n, name) })
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/orgs/acme-org/properties/schema":
		w.Header().Set("Content-Type", "application/json")
		if f.schema == "" {
			fmt.Fprint(w, "[]")
			return
		}
		fmt.Fprint(w, f.schema)
	case r.Method == http.MethodGet && r.URL.Path == oidcPath:
		out := []map[string]string{}
		for _, n := range f.included {
			out = append(out, map[string]string{"custom_property_name": n, "inclusion_source": "organization"})
		}
		for _, n := range f.enterprise {
			out = append(out, map[string]string{"custom_property_name": n, "inclusion_source": "enterprise"})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPost && r.URL.Path == oidcPath:
		var body struct {
			Name string `json:"custom_property_name"`
		}
		_ = json.Unmarshal(b, &body)
		switch {
		case f.defined != nil && !f.defined[strings.ToLower(body.Name)]:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, `{"message":"Custom property '%s' does not exist"}`, body.Name)
		case idx(body.Name) >= 0:
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"message":"Validation failed: Custom property name has already been taken"}`)
		default:
			if !f.sticky {
				f.included = append(f.included, body.Name)
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"custom_property_name":%q,"inclusion_source":"organization"}`, body.Name)
		}
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, oidcPath+"/"):
		name := strings.TrimPrefix(r.URL.Path, oidcPath+"/")
		i := idx(name)
		if i < 0 {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, `{"message":"Property '%s' not found"}`, name)
			return
		}
		if !f.sticky {
			f.included = slices.Delete(f.included, i, i+1)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

func (f *oidcFake) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func oidcClient(t *testing.T, f *oidcFake) *ghapi.Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t0 := time.Unix(1_700_000_000, 0)
	return ghapi.New(srv.URL, "tok",
		ghapi.WithClock(func() time.Time { return t0 }, func(context.Context, time.Duration) error { return nil }),
		ghapi.WithLogger(func(string, ...any) {}))
}

// PlanOrg compares names case-insensitively (GitHub's inclusion names are:
// verified against the GitHub REST API on 2026-12-05): a YAML name included
// in another case is no change, an enterprise inclusion counts as included
// and is never deleted, adds keep the YAML spelling and deletes the live
// one, both sorted. Only GETs are sent: the list, and, when there is a
// delete to plan, the property definitions (an inclusion of an
// enterprise-level definition is never deleted).
func TestApistepPlanOrg_InclusionDiff(t *testing.T) {
	f := &oidcFake{included: []string{"Area", "legacy", "zone"}, enterprise: []string{"cost_center"}}
	c := oidcClient(t, f)
	d, err := PlanOrg(context.Background(), c, "acme-org", []string{"tier", "area", "cost_center", "app"})
	if err != nil {
		t.Fatal(err)
	}
	o := d.OIDCCustomProperties
	if d.Repo != "" || o == nil || !slices.Equal(o.Add, []string{"app", "tier"}) || !slices.Equal(o.Delete, []string{"legacy", "zone"}) || !d.HasChanges() {
		t.Fatalf("diff %+v (oidc %+v)", d, o)
	}
	if got := f.requests(); !slices.Equal(got, []string{"GET " + oidcPath, "GET /orgs/acme-org/properties/schema"}) {
		t.Fatalf("requests %q", got)
	}
	// Equal sets: no change, and no OIDC entry at all.
	d, err = PlanOrg(context.Background(), c, "acme-org", []string{"zone", "AREA", "legacy"})
	if err != nil || d.OIDCCustomProperties != nil || d.HasChanges() {
		t.Fatalf("equal: %+v %v", d, err)
	}
	// [] deletes every organization inclusion, never an enterprise one.
	d, err = PlanOrg(context.Background(), c, "acme-org", []string{})
	if err != nil || len(d.OIDCCustomProperties.Add) != 0 || !slices.Equal(d.OIDCCustomProperties.Delete, []string{"Area", "legacy", "zone"}) {
		t.Fatalf("empty: %+v %v", d.OIDCCustomProperties, err)
	}
}

// An organization inclusion whose property is an enterprise-level
// definition (GET /orgs/{org}/properties/schema, source_type "enterprise")
// is not dangling: the YAML cannot list it (validate wants a definition in
// org/custom-properties.yaml), and it is never planned for delete. Only an
// inclusion whose property exists nowhere is dangling and deleted. Without
// a delete to plan, the definitions are not read.
func TestApistepPlanOrg_EnterpriseDefinedInclusionKept(t *testing.T) {
	f := &oidcFake{
		included: []string{"tier", "Cost_Center", "gone"},
		schema:   `[{"property_name":"tier","source_type":"organization","value_type":"string"},{"property_name":"cost_center","source_type":"enterprise","value_type":"string"}]`,
	}
	c := oidcClient(t, f)
	d, err := PlanOrg(context.Background(), c, "acme-org", []string{"tier"})
	if err != nil {
		t.Fatal(err)
	}
	if o := d.OIDCCustomProperties; o == nil || len(o.Add) != 0 || !slices.Equal(o.Delete, []string{"gone"}) {
		t.Fatalf("diff %+v", o)
	}
	f.included = []string{"tier", "cost_center"}
	f.reqs = nil
	d, err = PlanOrg(context.Background(), c, "acme-org", []string{"tier"})
	if err != nil || d.HasChanges() {
		t.Fatalf("enterprise-defined inclusion planned: %+v %v", d.OIDCCustomProperties, err)
	}
	f.included = []string{"tier"}
	f.reqs = nil
	if _, err := PlanOrg(context.Background(), c, "acme-org", []string{"tier"}); err != nil {
		t.Fatal(err)
	}
	if got := f.requests(); !slices.Equal(got, []string{"GET " + oidcPath}) {
		t.Fatalf("no delete to plan, requests %q", got)
	}
	// The definitions cannot be read: nothing is planned.
	f.included = []string{"tier", "cost_center"}
	f.fail = map[string]int{"GET /orgs/acme-org/properties/schema": http.StatusForbidden}
	if _, err := PlanOrg(context.Background(), c, "acme-org", []string{"tier"}); err == nil {
		t.Fatal("unreadable definitions: no error")
	}
}

func oidcDiff(t *testing.T, pf string, add, del []string) Diff {
	t.Helper()
	sum, err := FileSHA256(pf)
	if err != nil {
		t.Fatal(err)
	}
	return Diff{PlanSHA256: sum, Changes: []Change{}, OIDCCustomProperties: &OIDCInclusion{Add: add, Delete: del}}
}

// The org diff round-trips through Save and Load, and a diff without OIDC
// changes writes no oidc_custom_properties key (a repo stack's file is as
// before).
func TestApistepOIDC_SaveLoadRoundTrip(t *testing.T) {
	pf := planFile(t, "plan")
	d := oidcDiff(t, pf, []string{"tier"}, []string{"legacy"})
	p := t.TempDir() + "/org.json"
	if err := Save(p, d); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil || got.OIDCCustomProperties == nil || !slices.Equal(got.OIDCCustomProperties.Add, []string{"tier"}) || !slices.Equal(got.OIDCCustomProperties.Delete, []string{"legacy"}) {
		t.Fatalf("loaded %+v %v", got, err)
	}
	if err := Save(p, Diff{Repo: "demo"}); err != nil {
		t.Fatal(err)
	}
	if b := mustReadFile(t, p); strings.Contains(string(b), "oidc") {
		t.Fatalf("repo diff mentions oidc:\n%s", b)
	}
}

// ApplyOrg sends the adds (POST) and then the deletes (DELETE), and reads
// the list back once.
func TestApistepApplyOrg_WritesAndReadsBack(t *testing.T) {
	f := &oidcFake{included: []string{"legacy"}}
	c := oidcClient(t, f)
	pf := planFile(t, "plan")
	if err := ApplyOrg(context.Background(), c, "acme-org", oidcDiff(t, pf, []string{"area", "tier"}, []string{"legacy"}), pf); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST " + oidcPath, "POST " + oidcPath, "DELETE " + oidcPath + "/legacy", "GET " + oidcPath}
	if got := f.requests(); !slices.Equal(got, want) {
		t.Fatalf("requests\n %q\nwant\n %q", got, want)
	}
	if !slices.Equal(f.included, []string{"area", "tier"}) {
		t.Fatalf("included %q", f.included)
	}
}

// A 422 on POST (already included) and a 404 on DELETE (not included) are
// done when the read-back agrees: someone made the same change since plan.
func TestApistepApplyOrg_AlreadyDoneIsDone(t *testing.T) {
	f := &oidcFake{included: []string{"tier"}}
	c := oidcClient(t, f)
	pf := planFile(t, "plan")
	if err := ApplyOrg(context.Background(), c, "acme-org", oidcDiff(t, pf, []string{"TIER"}, []string{"legacy"}), pf); err != nil {
		t.Fatalf("already done: %v", err)
	}
}

// A dangling inclusion (its property definition deleted, which does not
// remove the inclusion: verified against the GitHub REST API on 2026-12-05)
// is deleted like any other.
func TestApistepApplyOrg_DeletesDanglingInclusion(t *testing.T) {
	f := &oidcFake{included: []string{"gone"}, defined: map[string]bool{"tier": true}}
	c := oidcClient(t, f)
	d, err := PlanOrg(context.Background(), c, "acme-org", []string{})
	if err != nil || !slices.Equal(d.OIDCCustomProperties.Delete, []string{"gone"}) {
		t.Fatalf("plan %+v %v", d.OIDCCustomProperties, err)
	}
	pf := planFile(t, "plan")
	if err := ApplyOrg(context.Background(), c, "acme-org", oidcDiff(t, pf, nil, []string{"gone"}), pf); err != nil || len(f.included) != 0 {
		t.Fatalf("apply %v, included %q", err, f.included)
	}
}

// A failure on the first write is a plain error (GitHub unchanged); after
// a write it is ErrPartial; a write that did not take, or a tolerated error
// the read-back does not confirm, is an error too.
func TestApistepApplyOrg_Failures(t *testing.T) {
	pf := planFile(t, "plan")
	ctx := context.Background()

	f := &oidcFake{defined: map[string]bool{"tier": true}}
	err := ApplyOrg(ctx, oidcClient(t, f), "acme-org", oidcDiff(t, pf, []string{"nope", "tier"}, nil), pf)
	if err == nil || errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), "oidc.custom_properties.nope") {
		t.Fatalf("first write 404: %v", err)
	}

	f = &oidcFake{included: []string{"legacy"}, fail: map[string]int{"DELETE " + oidcPath + "/legacy": 500}}
	err = ApplyOrg(ctx, oidcClient(t, f), "acme-org", oidcDiff(t, pf, []string{"tier"}, []string{"legacy"}), pf)
	if !errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), "oidc.custom_properties.legacy") {
		t.Fatalf("second write 500: %v", err)
	}

	f = &oidcFake{sticky: true}
	err = ApplyOrg(ctx, oidcClient(t, f), "acme-org", oidcDiff(t, pf, []string{"tier"}, nil), pf)
	if !errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), "did not take") {
		t.Fatalf("sticky: %v", err)
	}

	// 422 on POST, yet the read-back does not list it: the 422 is returned
	// (nothing was written).
	f = &oidcFake{fail: map[string]int{"POST " + oidcPath: 422}}
	err = ApplyOrg(ctx, oidcClient(t, f), "acme-org", oidcDiff(t, pf, []string{"tier"}, nil), pf)
	if err == nil || errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), "422") {
		t.Fatalf("unconfirmed 422: %v", err)
	}

	// The read-back fails after a write.
	f = &oidcFake{fail: map[string]int{"GET " + oidcPath: 502}}
	err = ApplyOrg(ctx, oidcClient(t, f), "acme-org", oidcDiff(t, pf, []string{"tier"}, nil), pf)
	if !errors.Is(err, ErrPartial) || !strings.Contains(err.Error(), "reading them back") {
		t.Fatalf("read-back failure: %v", err)
	}
}

// ApplyOrg refuses, before any request, a diff planned with another plan
// file, a diff of a repo stack, and a malformed list; Apply (the repo
// step) refuses an org diff.
func TestApistepApplyOrg_Refusals(t *testing.T) {
	pf := planFile(t, "plan")
	ctx := context.Background()
	f := &oidcFake{}
	c := oidcClient(t, f)
	foreign := oidcDiff(t, pf, []string{"tier"}, nil)
	foreign.PlanSHA256 = strings.Repeat("0", 64)
	repoDiff := oidcDiff(t, pf, []string{"tier"}, nil)
	repoDiff.Repo = "demo"
	for name, d := range map[string]Diff{
		"foreign plan":   foreign,
		"repo diff":      repoDiff,
		"unsorted":       oidcDiff(t, pf, []string{"tier", "area"}, nil),
		"empty name":     oidcDiff(t, pf, []string{""}, nil),
		"add and delete": oidcDiff(t, pf, []string{"tier"}, []string{"Tier"}),
	} {
		if err := ApplyOrg(ctx, c, "acme-org", d, pf); err == nil || !strings.Contains(err.Error(), "run plan again") {
			t.Errorf("%s: err %v", name, err)
		}
	}
	d := oidcDiff(t, pf, []string{"tier"}, nil)
	d.Repo = "demo"
	if err := Apply(ctx, c, "acme-org", d, pf); err == nil || !strings.Contains(err.Error(), "run plan again") {
		t.Errorf("Apply with OIDC changes: %v", err)
	}
	if got := f.requests(); len(got) != 0 {
		t.Fatalf("requests sent: %q", got)
	}
}

func mustReadFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
