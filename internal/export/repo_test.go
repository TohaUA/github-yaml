package export

import (
	"encoding/json"

	"context"
	"github.com/TohaUA/github-yaml/internal/imports"
	"time"

	"github.com/TohaUA/github-yaml/internal/ghapi"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/ghapi/ghapitest"
	"gopkg.in/yaml.v3"
)

const header = "# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/v0.1.0/schema/repo.schema.json\n"

type repoCase struct {
	owner, kind, base string
}

var orgRepo = repoCase{"acme-org", "org", "repo_base"}

// exportRepo runs Repo against the fixture, checks the goldens and the
// schema, and returns the decoded outputs for case-specific assertions.
// The import IDs of the same fixtures are internal/imports' goldens.
func exportRepo(t *testing.T, tc string, rc repoCase) (doc map[string]any, unsupported []string, fake *ghapitest.Fake) {
	t.Helper()
	fake, c := newFake(t, loadRoutes(t, rc.base, tc))
	// A fixture holding org/custom-properties.yaml is an opted-in config
	// repo; any other has not opted in.
	_, err := os.Stat(filepath.Join("testdata", tc, "org", "custom-properties.yaml"))
	y, uns, err := Repo(c, rc.owner, rc.kind, "demo", err == nil)
	if err != nil {
		t.Fatalf("Repo: %v", err)
	}
	golden(t, tc, "repos/demo.yaml", y)
	golden(t, tc, "unsupported.txt", unsupportedText(uns))
	if !strings.HasPrefix(string(y), header) {
		t.Errorf("missing versioned $schema header:\n%s", y)
	}
	files := map[string][]byte{"repos/demo.yaml": y}
	// A fixture with custom property values holds the org file the values
	// are validated against (TestExportRepo_CustomProperties checks it is
	// the org export of the same API).
	if b, err := os.ReadFile(filepath.Join("testdata", tc, "org", "custom-properties.yaml")); err == nil {
		files["org/custom-properties.yaml"] = b
	}
	mustValidate(t, rc.owner, rc.kind, files)
	if err := yaml.Unmarshal(y, &doc); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join("testdata", tc, "imports")); !os.IsNotExist(err) {
		t.Errorf("testdata/%s/imports exists; import goldens live in internal/imports", tc)
	}
	return doc, uns, fake
}

func sub(t *testing.T, m map[string]any, path ...string) any {
	t.Helper()
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("%v: %v is not a map", path, cur)
		}
		v, ok := mm[p]
		if !ok {
			t.Fatalf("%v: key %q missing", path, p)
		}
		cur = v
	}
	return cur
}

func has(m map[string]any, path ...string) bool {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		if cur, ok = mm[p]; !ok {
			return false
		}
	}
	return true
}

func TestExportRepo_Plain(t *testing.T) {
	doc, _, _ := exportRepo(t, "plain", orgRepo)
	for _, k := range []string{
		"description", "homepage", "visibility", "archived", "is_template", "allow_forking", "template",
		"topics", "default_branch", "features", "merge", "security", "actions", "pages", "rulesets",
		"branch_protections", "access", "deploy_keys", "variables", "environments",
		"environment_branch_patterns", "runner_group",
	} {
		if !has(doc, k) {
			t.Errorf("top-level key %q not written", k)
		}
	}
	if has(doc, "labels") {
		t.Errorf("labels written for a repository with no live label: %v", doc["labels"])
	}
	if !has(doc, "community", "code_scanning_default_setup") {
		t.Errorf("community.code_scanning_default_setup not written: %v", doc["community"])
	}
	for _, k := range []string{"issues", "wiki", "projects", "discussions"} {
		if !has(doc, "features", k) {
			t.Errorf("features.%s not written", k)
		}
	}
	if has(doc, "features", "downloads") {
		t.Errorf("features.downloads written; it was removed in v0.5.0: %v", doc["features"])
	}
	for _, k := range []string{"merge_commit", "squash", "rebase", "auto_merge", "delete_branch_on_merge", "update_branch",
		"squash_title", "squash_message", "merge_title", "merge_message", "web_commit_signoff_required"} {
		if !has(doc, "merge", k) {
			t.Errorf("merge.%s not written", k)
		}
	}
	if sub(t, doc, "visibility") != "private" || sub(t, doc, "features", "wiki") != true {
		t.Errorf("visibility/wiki: %v", doc)
	}
	acc, _ := sub(t, doc, "access").(map[string]any)
	if c, ok := acc["collaborators"].(map[string]any); !ok || len(c) != 0 {
		t.Errorf("access.collaborators = %v, want {}", acc["collaborators"])
	}
	if c, ok := acc["teams"].(map[string]any); !ok || len(c) != 0 {
		t.Errorf("access.teams = %v, want {}", acc["teams"])
	}
}

func TestExportRepo_Archived(t *testing.T) {
	doc, _, _ := exportRepo(t, "archived", orgRepo)
	if sub(t, doc, "archived") != true {
		t.Fatal("archived not true")
	}
	for _, k := range []string{"description", "visibility", "topics", "default_branch", "features"} {
		if !has(doc, k) {
			t.Errorf("%s missing", k)
		}
	}
	// The root ignores labels for an archived repository (frozen).
	if has(doc, "labels") {
		t.Errorf("archived repo writes labels: %v", doc["labels"])
	}
}

// Every live label is written under its name as GitHub returns it. The
// color is written as GitHub returns it too, case included: provider 6.13.0
// compares color strings exactly (resource_github_issue_labels.go), so a
// lowercased D73A4A would plan an in-place update on adoption. An empty
// or null description is omitted.
func TestExportRepo_Labels(t *testing.T) {
	doc, _, _ := exportRepo(t, "labels", orgRepo)
	labels, ok := doc["labels"].(map[string]any)
	if !ok || len(labels) != 6 {
		t.Fatalf("labels = %v, want the 6 live labels", doc["labels"])
	}
	want := map[string]map[string]any{
		"bug":              {"color": "D73A4A", "description": "Something isn't working"},
		"Good First Issue": {"color": "7057FF"},
		"dependencies":     {"color": "0366d6"},
		"CI":               {"color": "eDeDeD", "description": "Build and release"},
		// YAML would read these unquoted as numbers.
		"black":      {"color": "000000"},
		"float-like": {"color": "1E1000"},
	}
	for name, w := range want {
		got, ok := labels[name].(map[string]any)
		if !ok {
			t.Errorf("label %q missing: %v", name, labels)
			continue
		}
		if len(got) != len(w) {
			t.Errorf("label %q = %v, want %v", name, got, w)
		}
		for k, v := range w {
			if got[k] != v {
				t.Errorf("label %q %s = %v, want %v", name, k, got[k], v)
			}
		}
	}
}

func TestExportRepo_ArchivedOmitsUnread(t *testing.T) {
	doc, _, fake := exportRepo(t, "archived_children", orgRepo)
	for _, p := range [][]string{{"merge"}, {"features", "downloads"}, {"allow_forking"}, {"merge", "web_commit_signoff_required"}, {"security", "vulnerability_alerts"}, {"security", "dependabot_security_updates"}} {
		if has(doc, p...) {
			t.Errorf("archived repo writes %v", p)
		}
	}
	if strings.Contains(mustYAML(t, doc), "web_commit_signoff_required") {
		t.Error("archived repo writes web_commit_signoff_required")
	}
	// No github_repository_vulnerability_alerts exists for an archived
	// repository, so export does not read its alerts either.
	if req := fake.Requested("/repos/acme-org/demo/vulnerability-alerts"); len(req) != 0 {
		t.Errorf("archived repo read %q", req)
	}
	// Nor are security updates managed on an archived repository (GitHub
	// turns them off on archive; issue #41), so export does not read them.
	if req := fake.Requested("/repos/acme-org/demo/automated-security-fixes"); len(req) != 0 {
		t.Errorf("archived repo read %q", req)
	}
	// GitHub turns push protection off on archive and an archived
	// repository refuses changes, so the secret scanning settings it
	// returns are not managed (issue #47): both are written null.
	for _, k := range []string{"secret_scanning", "secret_scanning_push_protection"} {
		if v := sub(t, doc, "security", k); v != nil {
			t.Errorf("archived repo writes security.%s: %v", k, v)
		}
	}
	if sub(t, doc, "deploy_keys", "gitops-bot", "key") != "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeFakeFakeFakeFakeFakeFakeFakeFakeFake" {
		t.Errorf("deploy key not exported: %v", doc["deploy_keys"])
	}
	if sub(t, doc, "variables", "SOME_NAME") != "plain value" {
		t.Errorf("variable not exported: %v", doc["variables"])
	}
}

func mustYAML(t *testing.T, v any) string {
	t.Helper()
	b, err := yaml.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestExportRepo_RulesetAndClassic(t *testing.T) {
	doc, _, _ := exportRepo(t, "ruleset_classic", orgRepo)
	if !has(doc, "rulesets", "main") || !has(doc, "branch_protections", "main") {
		t.Fatalf("ruleset or classic protection missing: %v / %v", doc["rulesets"], doc["branch_protections"])
	}
}

func TestExportRepo_TagRulesetCreationUpdate(t *testing.T) {
	doc, uns, _ := exportRepo(t, "ruleset_tag", orgRepo)
	for _, u := range uns {
		if strings.Contains(u, "ruleset") {
			t.Errorf("unexpected unsupported line %q", u)
		}
	}
	rules, _ := sub(t, doc, "rulesets", "release-tags").(map[string]any)["rules"].(map[string]any)
	for _, k := range []string{"creation", "update", "deletion"} {
		if rules[k] != true {
			t.Errorf("rules.%s = %v, want true", k, rules[k])
		}
	}
	if rules["non_fast_forward"] != false {
		t.Errorf("rules.non_fast_forward = %v, want false", rules["non_fast_forward"])
	}
	if _, ok := rules["update_allows_fetch_and_merge"]; ok {
		t.Errorf("update_allows_fetch_and_merge exported although the rule does not set it")
	}
}

func TestExportRepo_UpdateAllowsFetchAndMerge(t *testing.T) {
	e := &repoExport{}
	rs := imports.Ruleset{Name: "r", Target: "branch", Enforcement: "active"}
	rs.Rules = append(rs.Rules, struct {
		Type       string                     `json:"type"`
		Parameters map[string]json.RawMessage `json:"parameters"`
	}{"update", map[string]json.RawMessage{"update_allows_fetch_and_merge": json.RawMessage("true")}})
	rules := e.ruleset(rs)
	var got any
	for _, f := range rules {
		if f.key == "rules" {
			for _, r := range f.val.(obj) {
				if r.key == "update_allows_fetch_and_merge" {
					got = r.val
				}
			}
		}
	}
	if got != true {
		t.Errorf("update_allows_fetch_and_merge = %v, want true", got)
	}
	if len(e.uns) != 0 {
		t.Errorf("unsupported = %q, want none", e.uns)
	}
}

// A required_status_checks rule without checks cannot be written (the
// provider requires one required_check), and dropping only the rule would
// make the next plan delete it from the live ruleset. The whole ruleset is
// left out (live, not in the YAML: never planned) and reported.
func TestExportRepo_RulesetEmptyChecksNotExported(t *testing.T) {
	_, c := newFake(t, map[string]json.RawMessage{
		"/repos/o/demo/rulesets?includes_parents=false": json.RawMessage(`[{"id":4,"name":"r","source_type":"Repository"}]`),
		"/repos/o/demo/rulesets/4": json.RawMessage(`{"id":4,"name":"r","target":"branch","enforcement":"active","source_type":"Repository",
			"rules":[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true,"required_status_checks":[]}}]}`),
	})
	e := &repoExport{f: fetcher{c: c, ctx: context.Background()}, owner: "o", repo: "demo"}
	out, err := e.rulesets()
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Errorf("rulesets = %v: a ruleset with an empty required_status_checks rule exported; the next plan would delete the rule", out)
	}
	want := "ruleset r: required_status_checks without checks is not modeled; not exported"
	if !slices.Equal(e.uns, []string{want}) {
		t.Errorf("unsupported = %q, want [%q]", e.uns, want)
	}
}

func TestExportRepo_WebhookReported(t *testing.T) {
	_, uns, _ := exportRepo(t, "webhook", orgRepo)
	if !contains(uns, "webhooks: 1") {
		t.Errorf("unsupported = %q, want webhooks: 1", uns)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want || strings.HasPrefix(s, want+" ") {
			return true
		}
	}
	return false
}

func TestExportRepo_UserSkipsTeams(t *testing.T) {
	doc, _, fake := exportRepo(t, "user", repoCase{"jdoe", "user", "user_base"})
	if got := fake.Requested("/repos/jdoe/demo/teams"); len(got) != 0 {
		t.Errorf("teams requested for a user repo: %v", got)
	}
	if got := fake.Requested("/orgs/"); len(got) != 0 {
		t.Errorf("org endpoints requested for a user repo: %v", got)
	}
	col, _ := sub(t, doc, "access", "collaborators").(map[string]any)
	if len(col) != 2 || col["user2"] != "push" || col["admin1"] != "push" {
		t.Errorf("user collaborators = %v, want user2 and admin1 (invitation) with push, owner skipped", col)
	}
}

func TestExportRepo_SecretScanning(t *testing.T) {
	doc, _, _ := exportRepo(t, "secret_scanning", orgRepo)
	if sub(t, doc, "security", "secret_scanning") != "enabled" || sub(t, doc, "security", "secret_scanning_push_protection") != "enabled" {
		t.Errorf("public repo security = %v", doc["security"])
	}
	doc, _, _ = exportRepo(t, "plain", orgRepo)
	if sub(t, doc, "security", "secret_scanning") != nil || sub(t, doc, "security", "secret_scanning_push_protection") != nil {
		t.Errorf("private repo without the feature: security = %v, want both null", doc["security"])
	}
}

func TestExportRepo_DeploymentPolicies(t *testing.T) {
	doc, _, _ := exportRepo(t, "deployment_policies", orgRepo)
	if sub(t, doc, "environments", "production", "branch_policy") != "custom" {
		t.Errorf("production env = %v", doc["environments"])
	}
	pats, _ := sub(t, doc, "environment_branch_patterns", "production").([]any)
	if len(pats) != 1 || pats[0] != "main" {
		t.Errorf("patterns = %v", pats)
	}
}

// TestExportRepo_Full covers a live Pages site (reported, not managed), the Actions allow-list, collaborators,
// invitations, teams, runner group membership and unmodeled rules.
func TestExportRepo_Full(t *testing.T) {
	doc, uns, _ := exportRepo(t, "full", orgRepo)
	if sub(t, doc, "actions", "selected", "github_owned_allowed") != true {
		t.Errorf("actions = %v", doc["actions"])
	}
	if sub(t, doc, "pages") != nil {
		t.Errorf("pages = %v, want null (not managed) for a live site", doc["pages"])
	}
	if sub(t, doc, "access", "collaborators", "user2") != "push" || sub(t, doc, "access", "collaborators", "jdoe") != "pull" {
		t.Errorf("collaborators = %v", sub(t, doc, "access", "collaborators"))
	}
	if sub(t, doc, "access", "teams", "core") != "maintain" {
		t.Errorf("teams = %v", sub(t, doc, "access", "teams"))
	}
	if sub(t, doc, "runner_group") != "ci" {
		t.Errorf("runner_group = %v", doc["runner_group"])
	}
	for _, w := range []string{"pages: not managed (adopt via github_repository_pages later)", "actions secrets: 2", "ruleset main: rule required_deployments", "branch protection release/1.x: required_conversation_resolution", "environment production: required_reviewers"} {
		if !contains(uns, w) {
			t.Errorf("unsupported %q lacks %q", uns, w)
		}
	}
}

// TestExportRepo_Pages: a live Pages site is reported, never exported, so
// the root drops the pages import (internal/imports maps it) and the site
// stays unmanaged until the YAML sets pages.
func TestExportRepo_Pages(t *testing.T) {
	doc, uns, _ := exportRepo(t, "pages", orgRepo)
	if sub(t, doc, "pages") != nil {
		t.Errorf("pages = %v, want null (not managed) for a live site", doc["pages"])
	}
	if !contains(uns, "pages: not managed (adopt via github_repository_pages later)") {
		t.Errorf("unsupported %q lacks the pages line", uns)
	}
}

// TestExportRepo_WildcardProtection: classic protection is exported by rule
// pattern (GraphQL), so a wildcard rule is one entry imported as
// <repo>:<pattern>; rules span two GraphQL pages.
func TestExportRepo_WildcardProtection(t *testing.T) {
	doc, uns, _ := exportRepo(t, "wildcard_protection", orgRepo)
	if !has(doc, "branch_protections", "release/*") || !has(doc, "branch_protections", "main") {
		t.Fatalf("branch_protections = %v", doc["branch_protections"])
	}
	if sub(t, doc, "branch_protections", "release/*", "required_linear_history") != true {
		t.Errorf("release/* = %v", sub(t, doc, "branch_protections", "release/*"))
	}
	if sub(t, doc, "branch_protections", "main", "required_pull_request_reviews", "required_approving_review_count") != 2 {
		t.Errorf("main = %v", sub(t, doc, "branch_protections", "main"))
	}
	if has(doc, "branch_protections", "main", "required_status_checks") {
		t.Error("required_status_checks written for a rule without status checks (the provider reads none)")
	}
	for _, w := range []string{"branch protection main: push restrictions", "branch protection release/*: force push bypassers"} {
		if !contains(uns, w) {
			t.Errorf("unsupported %q lacks %q", uns, w)
		}
	}
}

func TestExportRepo_SecurityAdvancedSecurity(t *testing.T) {
	doc, uns, _ := exportRepo(t, "sa_advanced", orgRepo)
	if sub(t, doc, "security", "secret_scanning") != nil || sub(t, doc, "security", "secret_scanning_push_protection") != nil {
		t.Errorf("security = %v, want both null when GitHub returns advanced_security", doc["security"])
	}
	want := "security_and_analysis: not managed (GitHub returned advanced_security, secret_scanning, secret_scanning_push_protection)"
	if !contains(uns, want) {
		t.Errorf("unsupported %q lacks %q", uns, want)
	}
}

func TestExportRepo_SecurityPartial(t *testing.T) {
	doc, uns, _ := exportRepo(t, "sa_partial", orgRepo)
	if sub(t, doc, "security", "secret_scanning") != nil || sub(t, doc, "security", "secret_scanning_push_protection") != nil {
		t.Errorf("security = %v, want both null when only one key is returned", doc["security"])
	}
	if want := "security_and_analysis: not managed (GitHub returned secret_scanning)"; !contains(uns, want) {
		t.Errorf("unsupported %q lacks %q", uns, want)
	}
}

func TestExportRepo_EmptyRepository(t *testing.T) {
	_, uns, _ := exportRepo(t, "empty", orgRepo)
	if want := "empty repository: push a first commit before adopting"; !contains(uns, want) {
		t.Errorf("unsupported %q lacks %q", uns, want)
	}
	_, uns, _ = exportRepo(t, "plain", orgRepo)
	if contains(uns, "empty repository: push a first commit before adopting") {
		t.Error("a repository with commits is reported empty")
	}
}

// Empty decides as Repo does: no commits (HTTP 409) is empty, a size-0
// repository with a commit is not, and a size above 0 sends no commits probe.
func TestEmpty(t *testing.T) {
	for _, tc := range []struct {
		name  string
		want  bool
		probe int
	}{{"empty", true, 1}, {"tiny", false, 1}, {"plain", false, 0}} {
		fake, c := newFake(t, loadRoutes(t, "repo_base", tc.name))
		got, err := Empty(c, "acme-org", "demo")
		if err != nil || got != tc.want {
			t.Errorf("%s: Empty = %v, %v; want %v", tc.name, got, err, tc.want)
		}
		if n := len(fake.Requested("/repos/acme-org/demo/commits")); n != tc.probe {
			t.Errorf("%s: %d commits requests, want %d", tc.name, n, tc.probe)
		}
	}
}

func TestExportRepo_TransferredRedirect(t *testing.T) {
	_, c := newFake(t, loadRoutes(t, "repo_base", "transferred"))
	_, _, err := Repo(c, "acme-org", "org", "demo", false)
	if err == nil || !strings.Contains(err.Error(), "resolves to other-org/demo") {
		t.Fatalf("err = %v, want an error naming the new full_name other-org/demo", err)
	}
	// GitHub's owner login differs only in case: still the same owner.
	_, c = newFake(t, loadRoutes(t, "repo_base", "owner_case"))
	if _, _, err := Repo(c, "acme-org", "org", "demo", false); err != nil {
		t.Errorf("owner compared case-sensitively: %v", err)
	}
}

// Environment-level secrets and variables are counted (never read) and a
// ruleset's pull_request required_reviewers is reported; none is modeled.
func TestExportRepo_EnvSecretsAndRequiredReviewersReported(t *testing.T) {
	_, uns, _ := exportRepo(t, "full", orgRepo)
	for _, w := range []string{
		"environment production: secrets: 1 (values are never read; not managed)",
		"environment production: variables: 2 (not managed)",
		"ruleset main: pull_request required_reviewers: 1 (not modeled)",
	} {
		if !contains(uns, w) {
			t.Errorf("unsupported %q lacks %q", uns, w)
		}
	}
	// Environments with none report nothing.
	_, uns, _ = exportRepo(t, "deployment_policies", orgRepo)
	for _, u := range uns {
		if strings.Contains(u, "secrets:") || strings.Contains(u, "variables:") {
			t.Errorf("unexpected %q", u)
		}
	}
}

// GitHub's size is in KB: a tiny repository with commits reports 0. No
// golden: the case only differs from plain by size and the commits probe.
func TestExportRepo_SizeZeroWithCommitsIsNotEmpty(t *testing.T) {
	fake, c := newFake(t, loadRoutes(t, "repo_base", "tiny"))
	y, uns, err := Repo(c, "acme-org", "org", "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	if contains(uns, "empty repository: push a first commit before adopting") {
		t.Errorf("a repository with a commit is reported empty: %q", uns)
	}
	if len(uns) != 0 {
		t.Errorf("unsupported = %q, want none", uns)
	}
	if !strings.Contains(string(y), "default_branch: main") {
		t.Errorf("not exported normally:\n%s", y)
	}
	mustValidate(t, "acme-org", "org", map[string][]byte{"repos/demo.yaml": y})
	if got := fake.Requested("/repos/acme-org/demo/commits"); len(got) != 1 {
		t.Errorf("commits requests = %v, want exactly one", got)
	}
}

func TestExportRepo_CommitsProbeErrorIsSurfaced(t *testing.T) {
	_, c := ghapitest.New(t, loadRoutes(t, "repo_base", "empty_error"),
		ghapi.WithClock(time.Now, func(context.Context, time.Duration) error { return nil }), ghapi.WithLogger(t.Logf))
	_, _, err := Repo(c, "acme-org", "org", "demo", false)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v, want the HTTP 500 from the commits probe", err)
	}
}

// community is written from live values. A public repository has all four
// keys read: an endpoint answering 403 or 404 (plan or permission) becomes
// an unsupported line and is not written. A private repository reads only
// the keys that apply to it (fork_pr_approval and pull_request_creation
// govern public repositories' outside contributors, and private
// vulnerability reporting exists for public repositories only); with none
// readable, no community key is written. An archived repository reads none.
func TestExportRepo_Community(t *testing.T) {
	doc, uns, fake := exportRepo(t, "community", orgRepo)
	want := map[string]any{
		"fork_pr_approval":                "all_external_contributors",
		"private_vulnerability_reporting": true,
		"pull_request_creation":           "collaborators_only",
	}
	got, ok := doc["community"].(map[string]any)
	if !ok || len(got) != len(want) {
		t.Fatalf("community = %v, want %v", doc["community"], want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("community.%s = %v, want %v", k, got[k], v)
		}
	}
	line := "community.code_scanning_default_setup: not readable with this token (HTTP 404 Not Found)"
	if !slices.Contains(uns, line) {
		t.Errorf("unsupported %q lacks %q", uns, line)
	}
	if req := fake.Requested("/repos/acme-org/demo/code-scanning/"); len(req) != 1 {
		t.Errorf("code scanning requests %q", req)
	}

	// A private repository: only the code scanning state is read.
	doc, _, fake = exportRepo(t, "plain", orgRepo)
	if c, ok := doc["community"].(map[string]any); !ok || len(c) != 1 || c["code_scanning_default_setup"] != "not-configured" {
		t.Errorf("private repo community = %v, want only code_scanning_default_setup: not-configured", doc["community"])
	}
	for _, p := range []string{"/repos/acme-org/demo/actions/permissions/fork-pr-contributor-approval", "/repos/acme-org/demo/private-vulnerability-reporting"} {
		if req := fake.Requested(p); len(req) != 0 {
			t.Errorf("private repo read %q", req)
		}
	}

	// An archived repository is frozen: nothing is read.
	doc, _, fake = exportRepo(t, "archived", orgRepo)
	if has(doc, "community") || len(fake.Requested("/repos/acme-org/demo/code-scanning/")) != 0 {
		t.Errorf("archived repo: community %v, requests %q", doc["community"], fake.Requested("/repos/acme-org/demo/code-scanning/"))
	}
}

// A live fork exports fork: {owner, repo, sync: off} from the parent the
// repository GET already returns (no further request); sync stays off until
// the owner sets it. A non-fork and an archived fork export no fork key: an
// archived repository is frozen, and fork is create-only.
func TestExportRepo_Fork(t *testing.T) {
	doc, uns, fake := exportRepo(t, "fork", orgRepo)
	got, ok := doc["fork"].(map[string]any)
	if !ok || len(got) != 3 || got["owner"] != "example-user" || got["repo"] != "widget" || got["sync"] != "off" {
		t.Fatalf("fork = %v, want {owner: example-user, repo: widget, sync: off}", doc["fork"])
	}
	if doc["template"] != nil {
		t.Errorf("template = %v, want null", doc["template"])
	}
	if len(uns) != 0 {
		t.Errorf("unsupported %q, want none", uns)
	}
	if req := fake.Requested("/repos/example-user/"); len(req) != 0 {
		t.Errorf("parent requests %q, want none", req)
	}

	doc, _, _ = exportRepo(t, "plain", orgRepo)
	if has(doc, "fork") {
		t.Errorf("non-fork exports fork = %v", doc["fork"])
	}
	doc, _, _ = exportRepo(t, "fork_archived", orgRepo)
	if has(doc, "fork") {
		t.Errorf("archived fork exports fork = %v", doc["fork"])
	}
}

// A private fork exports no fork key (validate refuses fork unless the
// effective visibility is public) and reports one unsupported line: the
// fork source of a non-public fork is not managed. exportRepo validates the
// exported file, so a written fork key fails there too.
func TestExportRepo_PrivateFork(t *testing.T) {
	doc, uns, _ := exportRepo(t, "fork_private", orgRepo)
	if has(doc, "fork") {
		t.Errorf("private fork exports fork = %v", doc["fork"])
	}
	want := []string{"fork: the fork source of a non-public fork is not managed (fork applies to public repositories only)"}
	if !slices.Equal(uns, want) {
		t.Errorf("unsupported %q, want %q", uns, want)
	}
}

// The org stack derives each selected runner group's repositories from
// repos/*.yaml runner_group, so a runner group listing the token cannot
// read (403/404) fails the export: writing no runner_group would plan the
// repository's removal from its group.
func TestExportRepo_RunnerGroupUnreadableFails(t *testing.T) {
	for _, tc := range []struct{ path, status string }{
		{"/orgs/acme-org/actions/runner-groups", "403"},
		{"/orgs/acme-org/actions/runner-groups", "404"},
		{"/orgs/acme-org/actions/runner-groups/7/repositories", "403"},
		{"/orgs/acme-org/actions/runner-groups/7/repositories", "404"},
	} {
		routes := loadRoutes(t, "repo_base", "full")
		routes[tc.path] = json.RawMessage(`{"$status":` + tc.status + `}`)
		_, c := newFake(t, routes)
		y, uns, err := Repo(c, "acme-org", "org", "demo", false)
		if err == nil || !strings.Contains(err.Error(), "runner") || !strings.Contains(err.Error(), tc.status) {
			t.Errorf("%s %s: err %v, want a hard error; file:\n%s\nunsupported %q", tc.path, tc.status, err, y, uns)
			continue
		}
		// The endpoint needs admin:org on a classic PAT or OAuth token
		// (read:org is not enough), or the "Self-hosted runners" org read
		// permission on a fine-grained token or GitHub App.
		for _, want := range []string{"admin:org", "Self-hosted runners"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s %s: err %q does not name %q", tc.path, tc.status, err, want)
			}
		}
	}
}

// yaml.v3 leaves "<<" plain, and a plain "<<" key is a merge key, which
// validate refuses. A label named "<<" (or a label description or a
// variable value "<<") is exported quoted, so the file validates and reads
// back as the string.
func TestExportRepo_MergeKeyStringsQuoted(t *testing.T) {
	routes := loadRoutes(t, "repo_base", "full")
	routes["/repos/acme-org/demo/labels"] = json.RawMessage(`[{"id":1,"name":"<<","color":"ededed","description":"<<"}]`)
	routes["/repos/acme-org/demo/actions/variables"] = json.RawMessage(`{"total_count":1,"variables":[{"name":"MERGE","value":"<<"}]}`)
	_, c := newFake(t, routes)
	y, _, err := Repo(c, "acme-org", "org", "demo", false)
	if err != nil {
		t.Fatalf("Repo: %v", err)
	}
	mustValidate(t, "acme-org", "org", map[string][]byte{"repos/demo.yaml": y})
	var doc struct {
		Labels    map[string]map[string]string `yaml:"labels"`
		Variables map[string]string            `yaml:"variables"`
	}
	if err := yaml.Unmarshal(y, &doc); err != nil {
		t.Fatalf("%v\n%s", err, y)
	}
	if doc.Labels["<<"]["description"] != "<<" || doc.Variables["MERGE"] != "<<" {
		t.Errorf("labels %v variables %v; file:\n%s", doc.Labels, doc.Variables, y)
	}
}

// Values of organization-level properties are exported: a multi_select as a
// list, the others as one string. A value equal to the property's default
// is left out (how GitHub reports a default-only value is not verified
// live), as is an enterprise-level property's value, which is reported.
// The fixture's org/custom-properties.yaml is the org export of the same
// definitions.
func TestExportRepo_CustomProperties(t *testing.T) {
	doc, uns, _ := exportRepo(t, "custom_properties", orgRepo)
	cp, _ := sub(t, doc, "custom_properties").(map[string]any)
	want := map[string]any{"langs": []any{"go", "dart"}, "team": "core", "public_ok": "false"}
	if len(cp) != len(want) {
		t.Fatalf("custom_properties = %v, want %v", cp, want)
	}
	for k, v := range want {
		if !slices.Equal(fmtList(cp[k]), fmtList(v)) {
			t.Errorf("custom_properties.%s = %v, want %v", k, cp[k], v)
		}
	}
	if w := "custom property cost_center: enterprise-level; its value is not managed"; !contains(uns, w) {
		t.Errorf("unsupported %q lacks %q", uns, w)
	}

	_, c := newFake(t, loadRoutes(t, "org_base", "org_members", "custom_properties"))
	out, _, err := Org(c, "acme-org", []string{"Admin1"}, PropertiesOn, PropertiesOff)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "custom_properties", "org/custom-properties.yaml", out["org/custom-properties.yaml"])
}

// Opted in, a token that cannot read the repository's values or the org's
// definitions fails the export, naming the repository and the permission:
// an export without the values would make the next plan clear every live
// value. Not opted in, nothing is read and the export succeeds.
func TestExportRepo_CustomPropertiesUnreadableFailsOptedIn(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		want       []string
	}{
		{"values", "/repos/acme-org/demo/properties/values", []string{"acme-org/demo", "custom_properties", "HTTP 403", `repository "Custom properties" read`, "Metadata read"}},
		{"definitions", "/orgs/acme-org/properties/schema", []string{"acme-org/demo", "custom_properties", "HTTP 403", `organization "Custom properties" read`}},
	} {
		routes := loadRoutes(t, "repo_base", "custom_properties")
		routes[tc.path] = json.RawMessage(`{"$status":403}`)
		_, c := newFake(t, routes)
		y, _, err := Repo(c, "acme-org", "org", "demo", true)
		if err == nil || y != nil {
			t.Errorf("%s unreadable, opted in: err %v, wrote %d bytes; want an error and nothing written", tc.name, err, len(y))
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s unreadable: err %q lacks %q", tc.name, err, w)
			}
		}

		fake, c := newFake(t, routes)
		if _, _, err := Repo(c, "acme-org", "org", "demo", false); err != nil {
			t.Errorf("%s unreadable, not opted in: %v", tc.name, err)
		}
		if got := fake.Requested("/repos/acme-org/demo/properties"); len(got) != 0 {
			t.Errorf("not opted in: read %v", got)
		}
	}
}

// fmtList is v as a list of strings: a list's elements, or v itself.
func fmtList(v any) []string {
	if l, ok := v.([]any); ok {
		out := make([]string, len(l))
		for i, x := range l {
			out[i], _ = x.(string)
		}
		return out
	}
	s, _ := v.(string)
	return []string{s}
}

// A user repository has no custom properties (the endpoints are org-only):
// nothing is read, nothing is written.
func TestExportRepo_UserReadsNoCustomProperties(t *testing.T) {
	doc, _, fake := exportRepo(t, "user", repoCase{"jdoe", "user", "user_base"})
	if has(doc, "custom_properties") {
		t.Errorf("user repository exports custom_properties: %v", doc["custom_properties"])
	}
	if got := fake.Requested("/repos/jdoe/demo/properties"); len(got) != 0 {
		t.Errorf("user repository read %v", got)
	}
}
