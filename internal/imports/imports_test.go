package imports

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/ghapi/ghapitest"
)

var update = flag.Bool("update", false, "rewrite golden files")

// exportData is the exporter's fixture tree: its routes serve these tests,
// so the IDs are checked against the very API responses export reads.
const exportData = "../export/testdata"

// instantClock advances its time by every sleep and returns at once, so no
// retry or wait sleeps for real.
type instantClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *instantClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *instantClock) sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return nil
}

func newFake(t *testing.T, routes map[string]json.RawMessage) (*ghapitest.Fake, *ghapi.Client) {
	t.Helper()
	ck := &instantClock{t: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	return ghapitest.New(t, routes, ghapi.WithClock(ck.now, ck.sleep), ghapi.WithLogger(t.Logf))
}

func exportRoutes(t *testing.T, base, tc string) map[string]json.RawMessage {
	t.Helper()
	return ghapitest.LoadRoutes(t, filepath.Join(exportData, base), filepath.Join(exportData, tc))
}

// golden compares got with testdata/<tc>/<name>, or rewrites it with -update.
func golden(t *testing.T, tc, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", tc, name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("golden %s: %v (run with -update)", p, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from golden\n--- got ---\n%s\n--- want ---\n%s", p, got, want)
	}
}

func written(t *testing.T, m Map) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sub", "m.json")
	if err := Write(p, m); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// repoCases are the exporter fixture dirs that write repos/demo.yaml, with
// the owner, kind and base routes the export golden test uses for each.
var repoCases = map[string][3]string{
	"archived":            {"acme-org", "org", "repo_base"},
	"archived_children":   {"acme-org", "org", "repo_base"},
	"community":           {"acme-org", "org", "repo_base"},
	"custom_properties":   {"acme-org", "org", "repo_base"},
	"deployment_policies": {"acme-org", "org", "repo_base"},
	"empty":               {"acme-org", "org", "repo_base"},
	"fork":                {"acme-org", "org", "repo_base"},
	"fork_archived":       {"acme-org", "org", "repo_base"},
	"fork_private":        {"acme-org", "org", "repo_base"},
	"full":                {"acme-org", "org", "repo_base"},
	"labels":              {"acme-org", "org", "repo_base"},
	"pages":               {"acme-org", "org", "repo_base"},
	"plain":               {"acme-org", "org", "repo_base"},
	"ruleset_classic":     {"acme-org", "org", "repo_base"},
	"ruleset_tag":         {"acme-org", "org", "repo_base"},
	"sa_advanced":         {"acme-org", "org", "repo_base"},
	"sa_partial":          {"acme-org", "org", "repo_base"},
	"secret_scanning":     {"acme-org", "org", "repo_base"},
	"user":                {"jdoe", "user", "user_base"},
	"webhook":             {"acme-org", "org", "repo_base"},
	"wildcard_protection": {"acme-org", "org", "repo_base"},
}

var orgCases = []string{"org_actions_selected", "org_custom_properties", "org_members", "org_unmodeled"}

func TestRepo_Goldens(t *testing.T) {
	union := map[string]bool{}
	for tc, rc := range repoCases {
		t.Run(tc, func(t *testing.T) {
			_, c := newFake(t, exportRoutes(t, rc[2], tc))
			ids, found, err := Repo(context.Background(), c, rc[0], rc[1], "demo")
			if err != nil || !found {
				t.Fatalf("Repo: found=%v err=%v", found, err)
			}
			// The goldens are the opted-in map (org/custom-properties.yaml
			// exists): an org repository's values are added.
			if rc[1] == "org" {
				if _, err := RepoCustomPropertyImports(context.Background(), c, rc[0], "demo", ids); err != nil {
					t.Fatal(err)
				}
			}
			for k := range ids {
				union[k] = true
			}
			golden(t, tc, "demo.json", written(t, ids))
		})
	}
	want := []string{"actions_permissions", "branch_default", "branch_protections", "collaborators",
		"custom_properties", "dependabot_security_updates", "deploy_keys", "deployment_policies", "environments",
		"labels", "pages", "repository", "rulesets", "variables", "vulnerability_alerts", "workflow_permissions"}
	var got []string
	for k := range union {
		got = append(got, k)
	}
	sort.Strings(got)
	if !slices.Equal(got, want) {
		t.Errorf("top-level keys across the goldens = %v, want the 16 Import-map keys %v", got, want)
	}
}

func TestGoldens_CaseSet(t *testing.T) {
	dirs := func(root string, keep func(string) bool) []string {
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			if e.IsDir() && keep(filepath.Join(root, e.Name())) {
				out = append(out, e.Name())
			}
		}
		sort.Strings(out)
		return out
	}
	isDir := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.IsDir()
	}
	got := dirs("testdata", func(string) bool { return true })
	want := dirs(exportData, func(p string) bool { return isDir(filepath.Join(p, "repos")) || isDir(filepath.Join(p, "org")) })
	if !slices.Equal(got, want) {
		t.Errorf("imports goldens %v, want one per exporter fixture that writes repos/ or org/ %v", got, want)
	}
	if len(got) != 25 {
		t.Errorf("%d golden cases, want 25", len(got))
	}
	var tables []string
	for tc := range repoCases {
		tables = append(tables, tc)
	}
	tables = append(tables, orgCases...)
	sort.Strings(tables)
	if !slices.Equal(tables, got) {
		t.Errorf("test tables cover %v, goldens are %v", tables, got)
	}
}

func TestOrg_Goldens(t *testing.T) {
	for _, tc := range orgCases {
		t.Run(tc, func(t *testing.T) {
			_, c := newFake(t, exportRoutes(t, "org_base", tc))
			ids, err := Org(context.Background(), c, "acme-org")
			if err != nil {
				t.Fatal(err)
			}
			// The opted-in map, as for the repo goldens.
			types, err := OrgCustomPropertyImports(context.Background(), c, "acme-org", ids)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, tc, "org.json", written(t, ids))
			switch tc {
			case "org_custom_properties":
				// Organization-level definitions by name; the enterprise-level
				// cost_center is left out.
				want := map[string]any{"langs": "langs", "public_ok": "public_ok", "team": "team", "tier": "tier"}
				if cp, _ := ids["custom_properties"].(map[string]any); !maps.Equal(cp, want) {
					t.Errorf("custom_properties = %v, want %v", ids["custom_properties"], want)
				}
				wantTypes := map[string]string{"langs": "multi_select", "public_ok": "true_false", "team": "string", "tier": "single_select"}
				if !maps.Equal(types, wantTypes) {
					t.Errorf("types = %v, want %v", types, wantTypes)
				}
			case "org_unmodeled":
				if _, ok := ids["custom_properties"]; ok {
					t.Errorf("org_unmodeled: enterprise-level definition imported: %v", ids["custom_properties"])
				}
			}
			if tc != "org_members" {
				return
			}
			for _, k := range []string{"settings", "memberships", "teams", "team_members", "runner_groups", "actions_permissions"} {
				if _, ok := ids[k]; !ok {
					t.Errorf("org_members: section %s missing: %v", k, ids)
				}
			}
			// core's child team holds user2; team_members follows the
			// immediate members only, so core is imported for its own.
			if tm, _ := ids["team_members"].(map[string]any); tm["core"] != "core" {
				t.Errorf("team_members = %v", ids["team_members"])
			}
		})
	}
}

// minimal serves an empty repository o/<repo> for every section Repo reads.
func minimal(owner, repo string) map[string]json.RawMessage {
	b := "/repos/" + owner + "/" + repo
	return map[string]json.RawMessage{
		b:                                      json.RawMessage(`{"name":"` + repo + `","full_name":"` + owner + "/" + repo + `","owner":{"login":"` + owner + `"}}`),
		b + "/rulesets?includes_parents=false": json.RawMessage(`[]`),
		`graphql BranchProtectionRules {"cursor":null,"name":"` + repo + `","owner":"` + owner + `"}`: json.RawMessage(`{"repository":{"branchProtectionRules":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}}}`),
		b + "/keys":              json.RawMessage(`[]`),
		b + "/actions/variables": json.RawMessage(`{"total_count":0,"variables":[]}`),
		b + "/environments":      json.RawMessage(`{"total_count":0,"environments":[]}`),
		b + "/labels":            json.RawMessage(`[]`),
		// Read for an org repository only, when opted in.
		b + "/properties/values": json.RawMessage(`[]`),
	}
}

// TestImportsRepo_Labels: github_issue_labels is one object per repository,
// imported under the repository name only when the repository has a label
// (the root keeps it only while the effective config manages labels).
func TestImportsRepo_Labels(t *testing.T) {
	routes := minimal("o", "demo")
	_, c := newFake(t, routes)
	ids, _, err := Repo(context.Background(), c, "o", "user", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ids["labels"]; ok {
		t.Errorf("labels = %v for a repository with no label, want absent", ids["labels"])
	}
	routes["/repos/o/demo/labels"] = json.RawMessage(`[{"name":"bug","color":"d73a4a","description":""}]`)
	_, c = newFake(t, routes)
	if ids, _, err = Repo(context.Background(), c, "o", "user", "demo"); err != nil {
		t.Fatal(err)
	}
	if ids["labels"] != "demo" {
		t.Errorf("labels = %v, want the repository name", ids["labels"])
	}
	routes["/repos/o/demo/labels"] = json.RawMessage(`{"$status":403}`)
	_, c = newFake(t, routes)
	if ids, _, err = Repo(context.Background(), c, "o", "user", "demo"); err == nil || !strings.Contains(err.Error(), "imports: labels:") || ids != nil {
		t.Errorf("ids=%v err=%v, want nil ids and an error naming labels", ids, err)
	}
	// An archived repository's labels are never managed: not read, not
	// imported.
	routes["/repos/o/demo"] = json.RawMessage(`{"name":"demo","full_name":"o/demo","owner":{"login":"o"},"archived":true}`)
	f, c := newFake(t, routes)
	if ids, _, err = Repo(context.Background(), c, "o", "user", "demo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := ids["labels"]; ok || len(f.Requested("/repos/o/demo/labels")) != 0 {
		t.Errorf("archived: labels = %v, requests %v; want neither", ids["labels"], f.Requested("/repos/o/demo/labels"))
	}
}

// TestRepo_ArchivedHasNoAlertsImport: an archived repository's Dependabot
// alerts are never managed (the module has no instance), so the map has no
// vulnerability_alerts key; the repository itself is still imported.
func TestRepo_ArchivedHasNoAlertsImport(t *testing.T) {
	rc := repoCases["archived"]
	_, c := newFake(t, exportRoutes(t, rc[2], "archived"))
	ids, found, err := Repo(context.Background(), c, rc[0], rc[1], "demo")
	if err != nil || !found {
		t.Fatalf("Repo: found=%v err=%v", found, err)
	}
	if _, ok := ids["vulnerability_alerts"]; ok {
		t.Errorf("archived: vulnerability_alerts = %v, want absent", ids["vulnerability_alerts"])
	}
	if ids["repository"] != "demo" {
		t.Errorf("archived: repository = %v, want demo", ids["repository"])
	}
}

// TestRepo_AlertsAndPagesSingletons: vulnerability_alerts maps to the
// repository name for a repository that is not archived, and pages only
// when GET /repos reports has_pages: true. Neither costs an API call.
func TestRepo_AlertsAndPagesSingletons(t *testing.T) {
	routes := minimal("o", "demo")
	f, c := newFake(t, routes)
	ids, _, err := Repo(context.Background(), c, "o", "user", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if ids["vulnerability_alerts"] != "demo" {
		t.Errorf("vulnerability_alerts = %v, want the repository name", ids["vulnerability_alerts"])
	}
	if _, ok := ids["pages"]; ok {
		t.Errorf("pages = %v without has_pages, want absent", ids["pages"])
	}
	for _, p := range []string{"/repos/o/demo/vulnerability-alerts", "/repos/o/demo/pages"} {
		if n := len(f.Requested(p)); n != 0 {
			t.Errorf("GET %s requested %d times, want none", p, n)
		}
	}
	routes["/repos/o/demo"] = json.RawMessage(`{"name":"demo","full_name":"o/demo","owner":{"login":"o"},"has_pages":true}`)
	_, c = newFake(t, routes)
	if ids, _, err = Repo(context.Background(), c, "o", "user", "demo"); err != nil {
		t.Fatal(err)
	}
	if ids["pages"] != "demo" {
		t.Errorf("pages = %v with has_pages, want the repository name", ids["pages"])
	}
}

func TestRepo_NotFound(t *testing.T) {
	_, c := newFake(t, map[string]json.RawMessage{"/repos/o/demo": json.RawMessage(`{"$status":404}`)})
	ids, found, err := Repo(context.Background(), c, "o", "org", "demo")
	if err != nil || found || len(ids) != 0 {
		t.Fatalf("ids=%v found=%v err=%v, want an empty map, not found, no error", ids, found, err)
	}
}

func TestRepo_APIErrorIsError(t *testing.T) {
	t.Run("403", func(t *testing.T) {
		routes := minimal("o", "demo")
		routes["/repos/o/demo/rulesets?includes_parents=false"] = json.RawMessage(`{"$status":403,"$message":"Resource not accessible by integration"}`)
		f, c := newFake(t, routes)
		ids, _, err := Repo(context.Background(), c, "o", "org", "demo")
		if err == nil || !strings.Contains(err.Error(), "rulesets") || ids != nil {
			t.Fatalf("ids=%v err=%v, want nil ids and an error naming rulesets", ids, err)
		}
		if n := len(f.Requested("/repos/o/demo/rulesets")); n != 1 {
			t.Errorf("%d requests to /rulesets, want 1 (a plain 403 is not retried)", n)
		}
	})
	t.Run("502", func(t *testing.T) {
		routes := minimal("o", "demo")
		routes["/repos/o/demo/environments"] = json.RawMessage(`{"$status":502}`)
		f, c := newFake(t, routes)
		ids, _, err := Repo(context.Background(), c, "o", "org", "demo")
		if err == nil || !strings.Contains(err.Error(), "environments") || ids != nil {
			t.Fatalf("ids=%v err=%v, want nil ids and an error naming environments", ids, err)
		}
		if n := len(f.Requested("/repos/o/demo/environments")); n != 10 {
			t.Errorf("%d GETs of /environments, want 10", n)
		}
	})
}

func TestRepo_UserKindNoTeams(t *testing.T) {
	f, c := newFake(t, minimal("o", "demo"))
	if _, _, err := Repo(context.Background(), c, "o", "user", "demo"); err != nil {
		t.Fatal(err)
	}
	if got := f.Requested("/repos/o/demo/teams"); len(got) != 0 {
		t.Errorf("teams requested for kind user: %v", got)
	}
}

func TestRepo_RedirectedRenameIsError(t *testing.T) {
	routes := minimal("o", "B")
	routes["/repos/o/A"] = json.RawMessage(`{"$redirect":"/repos/o/B"}`)
	f, c := newFake(t, routes)
	ids, found, err := Repo(context.Background(), c, "o", "org", "A")
	if err == nil || !strings.Contains(err.Error(), "resolves to o/B") || found || ids != nil {
		t.Fatalf("ids=%v found=%v err=%v, want an error containing 'resolves to o/B'", ids, found, err)
	}
	if !strings.Contains(err.Error(), "use task rename or task forget") {
		t.Errorf("err = %v, want the rename/forget hint", err)
	}
	if got := f.Requested("/repos/o/"); !slices.Equal(got, []string{"GET /repos/o/A", "GET /repos/o/B"}) {
		t.Errorf("requests = %v, want only the repository lookup and its redirect target", got)
	}
}

// HideNonPublic drops the resolved name only when GitHub does not report
// that repository public (visibility, else the private flag).
func TestHideNonPublic(t *testing.T) {
	for _, tc := range []struct {
		body string
		hide bool
	}{
		{`{"name":"B","full_name":"o/B","owner":{"login":"o"},"visibility":"private","private":true}`, true},
		{`{"name":"B","full_name":"o/B","owner":{"login":"o"},"private":true}`, true},
		{`{"name":"B","full_name":"o/B","owner":{"login":"o"}}`, true},
		{`{"name":"B","full_name":"o/B","owner":{"login":"o"},"visibility":"public","private":false}`, false},
		{`{"name":"B","full_name":"o/B","owner":{"login":"o"},"private":false}`, false},
	} {
		_, c := newFake(t, map[string]json.RawMessage{
			"/repos/o/A": json.RawMessage(`{"$redirect":"/repos/o/B"}`),
			"/repos/o/B": json.RawMessage(tc.body),
		})
		_, _, err := LookupRepo(context.Background(), c, "o", "A")
		msg := fmt.Errorf("wrapped: %w", err)
		got := HideNonPublic(msg).Error()
		if tc.hide != !strings.Contains(got, "o/B") || (tc.hide && !strings.Contains(got, "resolves to a repository that is not public; use task rename or task forget")) {
			t.Errorf("%s: %q (hide=%v)", tc.body, got, tc.hide)
		}
	}
}

func TestRepo_TransferredIsError(t *testing.T) {
	_, c := newFake(t, exportRoutes(t, "repo_base", "transferred"))
	_, _, err := Repo(context.Background(), c, "acme-org", "org", "demo")
	if err == nil || !strings.Contains(err.Error(), "resolves to") || !strings.Contains(err.Error(), "use task rename or task forget") {
		t.Fatalf("err = %v, want 'resolves to … use task rename or task forget'", err)
	}
}

func TestRepo_CaseMismatchIsError(t *testing.T) {
	routes := minimal("o", "Madlibs")
	routes["/repos/o/madlibs"] = routes["/repos/o/Madlibs"]
	_, c := newFake(t, routes)
	_, _, err := Repo(context.Background(), c, "o", "user", "madlibs")
	if err == nil || !strings.Contains(err.Error(), "resolves to o/Madlibs; use the exact name") {
		t.Fatalf("err = %v, want 'resolves to o/Madlibs; use the exact name'", err)
	}
	// The owner login may differ in case: still the same owner.
	_, c = newFake(t, exportRoutes(t, "repo_base", "owner_case"))
	if _, _, err := LookupRepo(context.Background(), c, "acme-org", "demo"); err != nil {
		t.Errorf("owner compared case-sensitively: %v", err)
	}
}

func TestRepo_SkipRules(t *testing.T) {
	routes := minimal("o", "demo")
	routes["/repos/o/demo/rulesets?includes_parents=false"] = json.RawMessage(`[
		{"id":1,"name":"push-rs","source_type":"Repository"},
		{"id":2,"name":"org-rs","source_type":"Organization"},
		{"id":3,"name":"main","source_type":"Repository"}]`)
	routes["/repos/o/demo/rulesets/1"] = json.RawMessage(`{"id":1,"name":"push-rs","target":"push","source_type":"Repository"}`)
	routes["/repos/o/demo/rulesets/3"] = json.RawMessage(`{"id":3,"name":"main","target":"branch","source_type":"Repository"}`)
	routes["/repos/o/demo/keys"] = json.RawMessage(`[{"id":6,"title":"bot","key":"k2"},{"id":5,"title":"bot","key":"k1"}]`)
	routes["/repos/o/demo/environments"] = json.RawMessage(`{"total_count":1,"environments":[
		{"name":"prod","deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}]}`)
	routes["/repos/o/demo/environments/prod/deployment-branch-policies"] = json.RawMessage(`{"total_count":2,"branch_policies":[
		{"id":7,"name":"main","type":"branch"},{"id":8,"name":"v*","type":"tag"}]}`)
	_, c := newFake(t, routes)
	ids, _, err := Repo(context.Background(), c, "o", "org", "demo")
	if err != nil {
		t.Fatal(err)
	}
	check := func(section string, want map[string]any) {
		t.Helper()
		got, _ := json.Marshal(ids[section])
		w, _ := json.Marshal(want)
		if string(got) != string(w) {
			t.Errorf("%s = %s, want %s", section, got, w)
		}
	}
	check("rulesets", map[string]any{"main": "demo:3"})
	check("deploy_keys", map[string]any{"bot": "demo:5"})
	check("deployment_policies", map[string]any{"prod/main": "demo:prod:7"})
	check("environments", map[string]any{"prod": "demo:prod"})
}

// A ruleset whose required_status_checks rule has no checks is not
// exported (the provider requires a check, and leaving the rule out would
// plan it away), so it is not imported either: in the import map the root's
// unmanaged output would list it on every plan.
func TestRepo_RulesetEmptyChecksSkipped(t *testing.T) {
	routes := minimal("o", "demo")
	routes["/repos/o/demo/rulesets?includes_parents=false"] = json.RawMessage(`[
		{"id":4,"name":"checks","source_type":"Repository"},
		{"id":3,"name":"main","source_type":"Repository"}]`)
	routes["/repos/o/demo/rulesets/4"] = json.RawMessage(`{"id":4,"name":"checks","target":"branch","enforcement":"active","source_type":"Repository",
		"rules":[{"type":"deletion"},{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true,"required_status_checks":[]}}]}`)
	routes["/repos/o/demo/rulesets/3"] = json.RawMessage(`{"id":3,"name":"main","target":"branch","enforcement":"active","source_type":"Repository",
		"rules":[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"ci"}]}}]}`)
	_, c := newFake(t, routes)
	ids, _, err := Repo(context.Background(), c, "o", "org", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(ids["rulesets"]); string(got) != `{"main":"demo:3"}` {
		t.Errorf("rulesets = %s, want only main", got)
	}
	rs, err := Rulesets(context.Background(), c, "o", "demo")
	if err != nil {
		t.Fatal(err)
	}
	want := "ruleset checks: required_status_checks without checks is not modeled; not exported"
	var found bool
	for _, r := range rs {
		switch r.Name {
		case "checks":
			found = true
			if !r.Skip || r.Unsupported != want {
				t.Errorf("checks: Skip=%v Unsupported=%q, want Skip and %q", r.Skip, r.Unsupported, want)
			}
		case "main":
			if r.Skip {
				t.Errorf("main skipped: %q", r.Unsupported)
			}
		}
	}
	if !found {
		t.Error("checks not returned by Rulesets")
	}
}

func TestOrg_DefaultRunnerGroupExcluded(t *testing.T) {
	routes := ghapitest.LoadRoutes(t, filepath.Join(exportData, "org_base"))
	routes["/orgs/acme-org/members?role=admin"] = json.RawMessage(`[]`)
	routes["/orgs/acme-org/members?role=member"] = json.RawMessage(`[]`)
	routes["/orgs/acme-org/teams"] = json.RawMessage(`[]`)
	routes["/orgs/acme-org/actions/runner-groups"] = json.RawMessage(`{"total_count":2,"runner_groups":[
		{"id":1,"name":"Default","default":true,"visibility":"all"},
		{"id":7,"name":"ci","default":false,"visibility":"all"}]}`)
	_, c := newFake(t, routes)
	ids, err := Org(context.Background(), c, "acme-org")
	if err != nil {
		t.Fatal(err)
	}
	if rg, _ := ids["runner_groups"].(map[string]any); len(rg) != 1 || rg["ci"] != "7" {
		t.Errorf("runner_groups = %v, want only ci (Default excluded)", ids["runner_groups"])
	}
}

func TestWrite_Deterministic(t *testing.T) {
	m := Map{"rulesets": map[string]any{"b": "r:2", "a": "r:1"}, "repository": "r"}
	a, b := written(t, m), written(t, m)
	if !bytes.Equal(a, b) {
		t.Errorf("two writes differ:\n%s\n%s", a, b)
	}
	want := "{\n  \"repository\": \"r\",\n  \"rulesets\": {\n    \"a\": \"r:1\",\n    \"b\": \"r:2\"\n  }\n}\n"
	if string(a) != want {
		t.Errorf("got %q, want %q", a, want)
	}
	for _, empty := range []Map{{}, nil} {
		if got := written(t, empty); string(got) != "{}\n" {
			t.Errorf("empty map wrote %q, want {}\\n", got)
		}
	}
}

// Custom property values (kind org only, opted in): every non-null live
// value is keyed by property name with the import ID
// <owner>:<repo>:<property>, and the values read are returned for the
// runner's gate; the root keeps the names the YAML lists. A user repository
// is not read.
func TestImportsRepo_CustomProperties(t *testing.T) {
	routes := minimal("acme-org", "demo")
	routes["/repos/acme-org/demo/properties/values"] = json.RawMessage(`[{"property_name":"tier","value":"prod"},{"property_name":"langs","value":["go","dart"]},{"property_name":"team","value":null}]`)
	resolve := func(c *ghapi.Client, owner, kind string) (Map, map[string][]string, error) {
		ids, _, err := Repo(context.Background(), c, owner, kind, "demo")
		if err != nil || kind != "org" {
			return ids, nil, err
		}
		vals, err := RepoCustomPropertyImports(context.Background(), c, owner, "demo", ids)
		if err != nil {
			return nil, nil, err
		}
		return ids, vals, nil
	}
	_, c := newFake(t, routes)
	ids, vals, err := resolve(c, "acme-org", "org")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"tier": "acme-org:demo:tier", "langs": "acme-org:demo:langs"}
	if cp, _ := ids["custom_properties"].(map[string]any); !maps.Equal(cp, want) {
		t.Errorf("custom_properties = %v, want %v", ids["custom_properties"], want)
	}
	if len(vals) != 2 || !slices.Equal(vals["tier"], []string{"prod"}) || !slices.Equal(vals["langs"], []string{"go", "dart"}) {
		t.Errorf("values = %v, want tier [prod] and langs [go dart]", vals)
	}

	// Archived repositories are imported like any other (GitHub accepts
	// property value writes on them, verified against the GitHub REST API
	// on 2026-12-05).
	routes["/repos/acme-org/demo"] = json.RawMessage(`{"name":"demo","full_name":"acme-org/demo","owner":{"login":"acme-org"},"archived":true}`)
	_, c = newFake(t, routes)
	if ids, _, err = resolve(c, "acme-org", "org"); err != nil {
		t.Fatal(err)
	}
	if cp, _ := ids["custom_properties"].(map[string]any); !maps.Equal(cp, want) {
		t.Errorf("archived: custom_properties = %v, want %v", ids["custom_properties"], want)
	}

	routes["/repos/acme-org/demo/properties/values"] = json.RawMessage(`{"$status":403}`)
	_, c = newFake(t, routes)
	if ids, _, err = resolve(c, "acme-org", "org"); err == nil || !strings.Contains(err.Error(), "imports: custom_properties:") || ids != nil {
		t.Errorf("ids=%v err=%v, want nil ids and an error naming custom_properties", ids, err)
	}

	// kind user: the endpoint is org-only and is not read.
	user := minimal("jdoe", "demo")
	f, c := newFake(t, user)
	if ids, _, err = resolve(c, "jdoe", "user"); err != nil {
		t.Fatal(err)
	}
	if _, ok := ids["custom_properties"]; ok {
		t.Errorf("user repository has custom_properties: %v", ids["custom_properties"])
	}
	if got := f.Requested("/repos/jdoe/demo/properties"); len(got) != 0 {
		t.Errorf("user repository read %v", got)
	}
}

// An empty list value is unset, like null: a multi_select with no value
// left is not a value to import, keep or clear.
func TestCustomPropertyValues_EmptyListIsUnset(t *testing.T) {
	routes := minimal("acme-org", "demo")
	routes["/repos/acme-org/demo/properties/values"] = json.RawMessage(`[{"property_name":"langs","value":[]},{"property_name":"team","value":null},{"property_name":"tier","value":"prod"}]`)
	_, c := newFake(t, routes)
	vals, err := CustomPropertyValues(context.Background(), c, "acme-org", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) != 1 || !slices.Equal(vals["tier"], []string{"prod"}) {
		t.Fatalf("values = %v, want only tier [prod]", vals)
	}
}

// Custom properties are opt-in (org/custom-properties.yaml): the import walk
// itself reads neither /orgs/{o}/properties/schema (which needs the
// organization "Custom properties" permission) nor
// /repos/{o}/{r}/properties/values, and its map has no custom_properties
// section, so a config repo that has not opted in resolves the same map, with
// the same requests, as before custom properties existed. The runner adds
// the section with OrgCustomPropertyImports / RepoCustomPropertyImports
// when the config repo has opted in.
func TestImports_CustomPropertiesNotReadByTheWalk(t *testing.T) {
	f, c := newFake(t, exportRoutes(t, "org_base", "org_custom_properties"))
	ids, err := Org(context.Background(), c, "acme-org")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Requested("/orgs/acme-org/properties"); len(got) != 0 {
		t.Errorf("Org read %v", got)
	}
	if _, ok := ids["custom_properties"]; ok {
		t.Errorf("Org: custom_properties = %v", ids["custom_properties"])
	}

	routes := minimal("acme-org", "demo")
	routes["/repos/acme-org/demo/properties/values"] = json.RawMessage(`[{"property_name":"tier","value":"prod"}]`)
	f, c = newFake(t, routes)
	if ids, _, err = Repo(context.Background(), c, "acme-org", "org", "demo"); err != nil {
		t.Fatal(err)
	}
	if got := f.Requested("/repos/acme-org/demo/properties"); len(got) != 0 {
		t.Errorf("Repo read %v", got)
	}
	if _, ok := ids["custom_properties"]; ok {
		t.Errorf("Repo: custom_properties = %v", ids["custom_properties"])
	}
}
