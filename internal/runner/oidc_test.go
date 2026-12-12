package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/TohaUA/github-yaml/internal/apistep"
	"github.com/TohaUA/github-yaml/internal/repofile"
)

const (
	oidcInclusions = "/orgs/acme-org/actions/oidc/customization/properties/repo"
	oidcSubject    = "/orgs/acme-org/actions/oidc/customization/sub"
)

// oidcOrgFake answers acme-org's OIDC endpoints as GitHub does (verified
// against the GitHub REST API on 2026-12-05): the inclusion list (GET,
// POST, DELETE; names matched case-insensitively) and the subject template
// (GET; 404 when there is none). writes lists "<METHOD> <name>".
type oidcOrgFake struct {
	mu       sync.Mutex
	included []string
	subject  []string // nil: no custom template (404)
	writes   []string
	// failDelete answers a DELETE with this status instead.
	failDelete int
}

func (f *oidcOrgFake) install(e *env) {
	e.gh.mu.Lock()
	defer e.gh.mu.Unlock()
	e.gh.handle = func(w http.ResponseWriter, r *http.Request) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		idx := func(n string) int {
			return slices.IndexFunc(f.included, func(x string) bool { return strings.EqualFold(x, n) })
		}
		switch {
		case r.URL.Path == oidcSubject && r.Method == http.MethodGet:
			if f.subject == nil {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"No Actions OIDC custom sub claim template found for the organization"}`)
				return true
			}
			b, _ := json.Marshal(map[string]any{"include_claim_keys": f.subject, "use_immutable_subject": false})
			w.Write(b)
		case r.URL.Path == oidcInclusions && r.Method == http.MethodGet:
			out := []map[string]string{}
			for _, n := range f.included {
				out = append(out, map[string]string{"custom_property_name": n, "inclusion_source": "organization"})
			}
			b, _ := json.Marshal(out)
			w.Write(b)
		case r.URL.Path == oidcInclusions && r.Method == http.MethodPost:
			var body struct {
				Name string `json:"custom_property_name"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			if idx(body.Name) >= 0 {
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprint(w, `{"message":"Validation failed: Custom property name has already been taken"}`)
				return true
			}
			f.included = append(f.included, body.Name)
			f.writes = append(f.writes, "POST "+body.Name)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"custom_property_name":%q,"inclusion_source":"organization"}`, body.Name)
		case strings.HasPrefix(r.URL.Path, oidcInclusions+"/") && r.Method == http.MethodDelete:
			name := strings.TrimPrefix(r.URL.Path, oidcInclusions+"/")
			if f.failDelete != 0 {
				w.WriteHeader(f.failDelete)
				fmt.Fprint(w, `{"message":"scripted failure"}`)
				return true
			}
			i := idx(name)
			if i < 0 {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprintf(w, `{"message":"Property '%s' not found"}`, name)
				return true
			}
			f.included = slices.Delete(f.included, i, i+1)
			f.writes = append(f.writes, "DELETE "+name)
			w.WriteHeader(http.StatusNoContent)
		default:
			return false
		}
		return true
	}
}

func oidcOrgTree(t *testing.T, oidc string) map[string]string {
	t.Helper()
	return orgFiles(map[string]string{
		"org/org.yaml":               "@org protected_admins: [admin1]\n" + oidc,
		"org/custom-properties.yaml": "@custom-properties tier:\n  value_type: string\narea:\n  value_type: string\n",
	})
}

// An org config repo without oidc never asks GitHub for its OIDC settings,
// and its plan saves no API diff: the org stack makes the same calls and
// writes the same files as before.
func TestPlan_OrgWithoutOIDCReadsNothing(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	cfg := tree(t, "org", "", orgFiles(nil))
	if _, err := Plan(cfg, OrgStack(), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	for _, h := range e.gh.hitsCopy() {
		if strings.Contains(h, "/oidc/") {
			t.Errorf("OIDC endpoint read: %s", h)
		}
	}
	if exists(filepath.Join(cfg.Dir, APIFile(OrgStack()))) {
		t.Error("an org plan without oidc saved an API diff")
	}
	if err := Apply(cfg, OrgStack(), DefaultOptions()); err != nil {
		t.Fatalf("apply without an API diff: %v", err)
	}
}

// oidc.subject_claims opts the org stack in to the subject template: the
// live template is imported (ID: the org login); without one (404) nothing
// is imported and the module creates it.
func TestPlan_OrgOIDCSubjectImport(t *testing.T) {
	for _, c := range []struct {
		name string
		live []string
		want bool
	}{{"live template", []string{"repo", "context"}, true}, {"no template", nil, false}} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			orgRoutes(e)
			f := &oidcOrgFake{subject: c.live}
			f.install(e)
			cfg := tree(t, "org", "", oidcOrgTree(t, "oidc:\n  subject_claims: [repo, context]\n"))
			if _, err := Plan(cfg, OrgStack(), DefaultOptions()); err != nil {
				t.Fatal(err)
			}
			var ids map[string]any
			if err := json.Unmarshal(mustRead(t, filepath.Join(cfg.Dir, ImportsFile(OrgStack()))), &ids); err != nil {
				t.Fatal(err)
			}
			if got, ok := ids["oidc_subject_claims"]; ok != c.want || (ok && got != "acme-org") {
				t.Fatalf("imports %v, want oidc_subject_claims=%v", ids, c.want)
			}
			// subject_claims alone does not read the inclusion list.
			for _, h := range e.gh.hitsCopy() {
				if strings.Contains(h, "/properties/repo") {
					t.Errorf("inclusion list read: %s", h)
				}
			}
		})
	}
}

// oidc.custom_properties: the org plan reads the inclusion list after the
// OpenTofu plan and saves the diff next to org.tfplan, bound to its hash;
// the change is in the plan text, the summary, changes.txt and the
// classification (a removal is unsafe). apply-all applies the org stack
// although its OpenTofu plan says "No changes.", writes after the OpenTofu
// apply (adds, then deletes) and removes the plan files.
func TestPlanAll_OrgOIDCInclusionsApplied(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	f := &oidcOrgFake{included: []string{"legacy", "Area"}}
	f.install(e)
	cfg := tree(t, "org", "", oidcOrgTree(t, "oidc:\n  custom_properties: [tier, area]\n"))
	opt := DefaultOptions()
	opt.Classify = true
	res, err := PlanAll(cfg, 1, opt)
	if err != nil {
		t.Fatal(err)
	}
	r := res[OrgStack()]
	if r.Summary != "No changes. api-changes=2 class=unsafe(oidc-claims-changed)" ||
		!slices.Equal(r.APIChanges, []string{"oidc.custom_properties.tier", "oidc.custom_properties.legacy"}) || r.AdoptClean {
		t.Fatalf("org result %+v", r)
	}
	if !strings.Contains(r.Text, "\nAPI step (applied after OpenTofu):\n  + oidc.custom_properties.tier\n  - oidc.custom_properties.legacy\n") {
		t.Errorf("plan text lacks the API changes:\n%s", r.Text)
	}
	d, err := apistep.Load(filepath.Join(cfg.Dir, APIFile(OrgStack())))
	if err != nil || d.Repo != "" || d.OIDCCustomProperties == nil ||
		!slices.Equal(d.OIDCCustomProperties.Add, []string{"tier"}) || !slices.Equal(d.OIDCCustomProperties.Delete, []string{"legacy"}) {
		t.Fatalf("saved diff %+v %v", d, err)
	}
	if sum, _ := apistep.FileSHA256(filepath.Join(cfg.Dir, PlanFile(OrgStack()))); d.PlanSHA256 != sum {
		t.Fatalf("diff hash %q, plan hash %q", d.PlanSHA256, sum)
	}
	changes := string(mustRead(t, filepath.Join(cfg.Dir, ChangesFile)))
	for _, l := range []string{
		"org api:oidc.custom_properties.tier POST want=" + hashHex([]byte("true")) + "\n",
		"org api:oidc.custom_properties.legacy DELETE want=" + hashHex([]byte("null")) + "\n",
	} {
		if !strings.Contains(changes, l) {
			t.Errorf("changes.txt lacks %q:\n%s", l, changes)
		}
	}

	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := applied(t, e); !slices.Equal(got, []string{"org.tfplan"}) {
		t.Fatalf("applied %q, want org.tfplan", got)
	}
	if !slices.Equal(f.writes, []string{"POST tier", "DELETE legacy"}) {
		t.Fatalf("writes %q", f.writes)
	}
	for _, p := range []string{PlanFile(OrgStack()), APIFile(OrgStack())} {
		if exists(filepath.Join(cfg.Dir, p)) {
			t.Errorf("%s left after apply", p)
		}
	}
	seq := readSeq(t, e.tfLog)
	tfApply, write := -1, -1
	for i, l := range seq {
		if strings.HasPrefix(l, "TF apply") {
			tfApply = i
		}
		if l == "GH "+oidcInclusions+"/legacy" {
			write = i
		}
	}
	if tfApply < 0 || write < tfApply {
		t.Fatalf("sequence %q: the API step must follow tofu apply", seq)
	}
}

// A single-stack apply --org runs the API step too; a live list equal to
// the YAML (case ignored) plans no API change and saves an empty diff.
func TestApply_OrgOIDCInclusions(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	f := &oidcOrgFake{}
	f.install(e)
	cfg := tree(t, "org", "", oidcOrgTree(t, "oidc:\n  custom_properties: [tier]\n"))
	res, err := Plan(cfg, OrgStack(), DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary != "No changes. api-changes=1" {
		t.Fatalf("summary %q", res.Summary)
	}
	if err := Apply(cfg, OrgStack(), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.writes, []string{"POST tier"}) {
		t.Fatalf("writes %q", f.writes)
	}

	f.included = []string{"TIER"}
	res, err = Plan(cfg, OrgStack(), DefaultOptions())
	if err != nil || res.Summary != "No changes." || len(res.APIChanges) != 0 {
		t.Fatalf("equal list: %+v %v", res, err)
	}
	if d, err := apistep.Load(filepath.Join(cfg.Dir, APIFile(OrgStack()))); err != nil || d.HasChanges() {
		t.Fatalf("saved diff %+v %v", d, err)
	}
}

// A live inclusion whose property definition is gone (GitHub keeps it:
// verified against the GitHub REST API on 2026-12-05) is not in the YAML,
// so it is planned as a delete, not refused.
func TestPlan_OrgOIDCDanglingInclusionIsDeleted(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	f := &oidcOrgFake{included: []string{"tier", "removed_prop"}}
	f.install(e)
	cfg := tree(t, "org", "", oidcOrgTree(t, "oidc:\n  custom_properties: [tier]\n"))
	res, err := Plan(cfg, OrgStack(), DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.APIChanges, []string{"oidc.custom_properties.removed_prop"}) {
		t.Fatalf("api changes %q", res.APIChanges)
	}
}

// An organization inclusion whose property is an enterprise-level
// definition (orgRoutes: cost_center) is not dangling: it is never planned
// for delete.
func TestPlan_OrgOIDCEnterpriseDefinedInclusionKept(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	f := &oidcOrgFake{included: []string{"tier", "cost_center", "removed_prop"}}
	f.install(e)
	cfg := tree(t, "org", "", oidcOrgTree(t, "oidc:\n  custom_properties: [tier]\n"))
	res, err := Plan(cfg, OrgStack(), DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.APIChanges, []string{"oidc.custom_properties.removed_prop"}) {
		t.Fatalf("api changes %q", res.APIChanges)
	}
}

// apply refuses an opted-in org stack whose API diff is missing, planned
// with another plan file, or overtaken by the YAML, before any OpenTofu
// apply.
func TestApply_OrgOIDCRefusals(t *testing.T) {
	for _, c := range []struct {
		name   string
		mutate func(t *testing.T, dir string)
		want   string
	}{
		{"missing", func(t *testing.T, dir string) {
			if err := removeFile(filepath.Join(dir, APIFile(OrgStack()))); err != nil {
				t.Fatal(err)
			}
		}, "no saved API diff"},
		{"foreign", func(t *testing.T, dir string) {
			p := filepath.Join(dir, APIFile(OrgStack()))
			d, err := apistep.Load(p)
			if err != nil {
				t.Fatal(err)
			}
			d.PlanSHA256 = strings.Repeat("0", 64)
			if err := apistep.Save(p, d); err != nil {
				t.Fatal(err)
			}
		}, "run plan again"},
		{"yaml dropped an add", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "org", "org.yaml"), fmt.Sprintf(hdr, "org")+"protected_admins: [admin1]\noidc:\n  custom_properties: []\n")
		}, "oidc.custom_properties changed since plan; run plan again"},
		{"yaml opted out", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "org", "org.yaml"), fmt.Sprintf(hdr, "org")+"protected_admins: [admin1]\n")
		}, "oidc.custom_properties changed since plan; run plan again"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			orgRoutes(e)
			f := &oidcOrgFake{}
			f.install(e)
			cfg := tree(t, "org", "", oidcOrgTree(t, "oidc:\n  custom_properties: [tier]\n"))
			if _, err := Plan(cfg, OrgStack(), DefaultOptions()); err != nil {
				t.Fatal(err)
			}
			c.mutate(t, cfg.Dir)
			err := Apply(cfg, OrgStack(), DefaultOptions())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			if got := applied(t, e); len(got) != 0 {
				t.Fatalf("applied %q", got)
			}
			if len(f.writes) != 0 {
				t.Fatalf("writes %q", f.writes)
			}
		})
	}
}

// A write that fails after the first one is an interrupted apply (exit 75);
// the plan files are gone.
func TestApply_OrgOIDCFailureIsInterrupted(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	f := &oidcOrgFake{included: []string{"legacy"}}
	f.install(e)
	cfg := tree(t, "org", "", oidcOrgTree(t, "oidc:\n  custom_properties: [tier]\n"))
	if _, err := Plan(cfg, OrgStack(), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	f.failDelete = http.StatusInternalServerError
	err := Apply(cfg, OrgStack(), DefaultOptions())
	var ai *ApplyInterruptedError
	if !errors.As(err, &ai) || ai.Stack != OrgStack() {
		t.Fatalf("err %v, want *ApplyInterruptedError", err)
	}
	for _, p := range []string{PlanFile(OrgStack()), APIFile(OrgStack())} {
		if exists(filepath.Join(cfg.Dir, p)) {
			t.Errorf("%s left after an interrupted API step", p)
		}
	}
}

// A refresh-only plan of an opted-in org stack saves an empty API diff, so
// its apply is not refused.
func TestRefresh_OrgOIDCSavesEmptyDiff(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	f := &oidcOrgFake{included: []string{"legacy"}}
	f.install(e)
	cfg := tree(t, "org", "", oidcOrgTree(t, "oidc:\n  custom_properties: [tier]\n"))
	if _, err := Refresh(cfg, OrgStack(), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	d, err := apistep.Load(filepath.Join(cfg.Dir, APIFile(OrgStack())))
	if err != nil || d.HasChanges() {
		t.Fatalf("refresh diff %+v %v", d, err)
	}
	if err := Apply(cfg, OrgStack(), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if len(f.writes) != 0 {
		t.Fatalf("a refresh apply wrote %q", f.writes)
	}
}

// A repo stack's refresh never reads org.yaml oidc: an oidc value that does
// not parse fails no repo stack. (validate refuses such a file before any
// stack runs, so the engine's refreshStack is driven directly, with the
// file broken after prepare.)
func TestRefresh_RepoStackIgnoresOrgOIDC(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	liveRepo(e, "acme-org", "a")
	cfg := tree(t, "org", "", orgFiles(map[string]string{"repos/a.yaml": "@repo description: a\n"}))
	opt := DefaultOptions()
	gh, budget, err := invocationClient(opt)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := prepare(cfg, opt, gh, budget)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(cfg.Dir, "org", "org.yaml"), fmt.Sprintf(hdr, "org")+"protected_admins: [admin1]\noidc:\n  custom_properties: {not: a list}\n")
	if _, err := repofile.OrgOIDC(cfg.Dir); err == nil {
		t.Fatal("the broken org.yaml parses; the test proves nothing")
	}
	var log bytes.Buffer
	if _, err := eng.refreshStack(RepoStack("a"), &log); err != nil {
		t.Fatalf("repo refresh read org.yaml oidc: %v", err)
	}
	if d, err := apistep.Load(filepath.Join(cfg.Dir, APIFile(RepoStack("a")))); err != nil || d.HasChanges() || d.Repo != "a" {
		t.Fatalf("repo refresh diff %+v %v", d, err)
	}
}

func removeFile(p string) error { return os.Remove(p) }

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
