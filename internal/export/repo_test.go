package export

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const header = "# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/v0.1.0/schema/repo.schema.json\n"

type repoCase struct {
	owner, kind, base string
}

var orgRepo = repoCase{"acme-org", "org", "repo_base"}

// exportRepo runs Repo against the fixture, checks the goldens and the
// schema, and returns the decoded outputs for case-specific assertions.
func exportRepo(t *testing.T, tc string, rc repoCase) (doc map[string]any, imports map[string]any, unsupported []string, fake *fakeGitHub) {
	t.Helper()
	fake, c := newFake(t, loadRoutes(t, rc.base, tc))
	y, imp, uns, err := Repo(c, rc.owner, rc.kind, "demo")
	if err != nil {
		t.Fatalf("Repo: %v", err)
	}
	golden(t, tc, "repos/demo.yaml", y)
	golden(t, tc, "imports/demo.json", imp)
	golden(t, tc, "unsupported.txt", unsupportedText(uns))
	if !strings.HasPrefix(string(y), header) {
		t.Errorf("missing versioned $schema header:\n%s", y)
	}
	mustValidate(t, rc.owner, rc.kind, map[string][]byte{"repos/demo.yaml": y})
	if err := yaml.Unmarshal(y, &doc); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(imp, &imports); err != nil {
		t.Fatal(err)
	}
	return doc, imports, uns, fake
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
	doc, imp, _, _ := exportRepo(t, "plain", orgRepo)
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
	for _, k := range []string{"issues", "wiki", "projects", "discussions", "downloads"} {
		if !has(doc, "features", k) {
			t.Errorf("features.%s not written", k)
		}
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
	if imp["repository"] != "demo" {
		t.Errorf("imports.repository = %v", imp["repository"])
	}
	if _, ok := imp["rulesets"]; ok {
		t.Errorf("imports has rulesets: %v", imp)
	}
}

func TestExportRepo_Archived(t *testing.T) {
	doc, imp, _, _ := exportRepo(t, "archived", orgRepo)
	if sub(t, doc, "archived") != true {
		t.Fatal("archived not true")
	}
	for _, k := range []string{"description", "visibility", "topics", "default_branch", "features"} {
		if !has(doc, k) {
			t.Errorf("%s missing", k)
		}
	}
	if imp["repository"] != "demo" {
		t.Errorf("imports.repository = %v", imp["repository"])
	}
	for k, v := range imp {
		if _, keyed := v.(map[string]any); keyed {
			t.Errorf("archived repo without children has keyed import %q", k)
		}
	}
}

func TestExportRepo_ArchivedOmitsUnread(t *testing.T) {
	doc, imp, _, _ := exportRepo(t, "archived_children", orgRepo)
	for _, p := range [][]string{{"merge"}, {"features", "downloads"}, {"allow_forking"}, {"merge", "web_commit_signoff_required"}} {
		if has(doc, p...) {
			t.Errorf("archived repo writes %v", p)
		}
	}
	if strings.Contains(mustYAML(t, doc), "web_commit_signoff_required") {
		t.Error("archived repo writes web_commit_signoff_required")
	}
	if sub(t, doc, "deploy_keys", "gitops-bot", "key") != "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeFakeFakeFakeFakeFakeFakeFakeFakeFake" {
		t.Errorf("deploy key not exported: %v", doc["deploy_keys"])
	}
	if sub(t, doc, "variables", "SOME_NAME") != "plain value" {
		t.Errorf("variable not exported: %v", doc["variables"])
	}
	if dk, _ := imp["deploy_keys"].(map[string]any); dk["gitops-bot"] != "demo:202" {
		t.Errorf("deploy key import: %v", imp["deploy_keys"])
	}
	if v, _ := imp["variables"].(map[string]any); v["SOME_NAME"] != "demo:SOME_NAME" {
		t.Errorf("variable import: %v", imp["variables"])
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
	doc, imp, _, _ := exportRepo(t, "ruleset_classic", orgRepo)
	if !has(doc, "rulesets", "main") || !has(doc, "branch_protections", "main") {
		t.Fatalf("ruleset or classic protection missing: %v / %v", doc["rulesets"], doc["branch_protections"])
	}
	if rs, _ := imp["rulesets"].(map[string]any); rs["main"] != "demo:101" {
		t.Errorf("ruleset import: %v", imp["rulesets"])
	}
	if bp, _ := imp["branch_protections"].(map[string]any); bp["main"] != "demo:main" {
		t.Errorf("classic import: %v", imp["branch_protections"])
	}
}

func TestExportRepo_WebhookReported(t *testing.T) {
	_, _, uns, _ := exportRepo(t, "webhook", orgRepo)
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
	doc, _, _, fake := exportRepo(t, "user", repoCase{"jdoe", "user", "user_base"})
	if got := fake.requested("/repos/jdoe/demo/teams"); len(got) != 0 {
		t.Errorf("teams requested for a user repo: %v", got)
	}
	if got := fake.requested("/orgs/"); len(got) != 0 {
		t.Errorf("org endpoints requested for a user repo: %v", got)
	}
	col, _ := sub(t, doc, "access", "collaborators").(map[string]any)
	if len(col) != 2 || col["user2"] != "push" || col["admin1"] != "push" {
		t.Errorf("user collaborators = %v, want user2 and admin1 (invitation) with push, owner skipped", col)
	}
}

func TestExportRepo_SecretScanning(t *testing.T) {
	doc, _, _, _ := exportRepo(t, "secret_scanning", orgRepo)
	if sub(t, doc, "security", "secret_scanning") != "enabled" || sub(t, doc, "security", "secret_scanning_push_protection") != "enabled" {
		t.Errorf("public repo security = %v", doc["security"])
	}
	doc, _, _, _ = exportRepo(t, "plain", orgRepo)
	if sub(t, doc, "security", "secret_scanning") != nil || sub(t, doc, "security", "secret_scanning_push_protection") != nil {
		t.Errorf("private repo without the feature: security = %v, want both null", doc["security"])
	}
}

func TestExportRepo_DeploymentPolicies(t *testing.T) {
	doc, imp, _, _ := exportRepo(t, "deployment_policies", orgRepo)
	if sub(t, doc, "environments", "production", "branch_policy") != "custom" {
		t.Errorf("production env = %v", doc["environments"])
	}
	pats, _ := sub(t, doc, "environment_branch_patterns", "production").([]any)
	if len(pats) != 1 || pats[0] != "main" {
		t.Errorf("patterns = %v", pats)
	}
	if dp, _ := imp["deployment_policies"].(map[string]any); dp["production/main"] != "demo:production:303" {
		t.Errorf("deployment_policies import: %v", imp["deployment_policies"])
	}
	if env, _ := imp["environments"].(map[string]any); env["production"] != "demo:production" || env["staging"] != "demo:staging" {
		t.Errorf("environments import: %v", imp["environments"])
	}
}

// TestExportRepo_Full covers a live Pages site (reported, not managed), the Actions allow-list, collaborators,
// invitations, teams, runner group membership and unmodeled rules.
func TestExportRepo_Full(t *testing.T) {
	doc, imp, uns, _ := exportRepo(t, "full", orgRepo)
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
	if imp["collaborators"] != "demo" {
		t.Errorf("imports = %v", imp)
	}
	for _, w := range []string{"pages: not managed (adopt via github_repository_pages later)", "actions secrets: 2", "ruleset main: rule creation", "branch protection release/1.x: required_conversation_resolution", "environment production: required_reviewers"} {
		if !contains(uns, w) {
			t.Errorf("unsupported %q lacks %q", uns, w)
		}
	}
}

// TestExportRepo_WildcardProtection: classic protection is exported by rule
// pattern (GraphQL), so a wildcard rule is one entry imported as
// <repo>:<pattern>; rules span two GraphQL pages.
func TestExportRepo_WildcardProtection(t *testing.T) {
	doc, imp, uns, _ := exportRepo(t, "wildcard_protection", orgRepo)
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
	bp, _ := imp["branch_protections"].(map[string]any)
	if len(bp) != 2 || bp["release/*"] != "demo:release/*" || bp["main"] != "demo:main" {
		t.Errorf("branch_protections import = %v", imp["branch_protections"])
	}
	for _, w := range []string{"branch protection main: push restrictions", "branch protection release/*: force push bypassers"} {
		if !contains(uns, w) {
			t.Errorf("unsupported %q lacks %q", uns, w)
		}
	}
}

func TestExportRepo_SecurityAdvancedSecurity(t *testing.T) {
	doc, _, uns, _ := exportRepo(t, "sa_advanced", orgRepo)
	if sub(t, doc, "security", "secret_scanning") != nil || sub(t, doc, "security", "secret_scanning_push_protection") != nil {
		t.Errorf("security = %v, want both null when GitHub returns advanced_security", doc["security"])
	}
	want := "security_and_analysis: not managed (GitHub returned advanced_security, secret_scanning, secret_scanning_push_protection)"
	if !contains(uns, want) {
		t.Errorf("unsupported %q lacks %q", uns, want)
	}
}

func TestExportRepo_SecurityPartial(t *testing.T) {
	doc, _, uns, _ := exportRepo(t, "sa_partial", orgRepo)
	if sub(t, doc, "security", "secret_scanning") != nil || sub(t, doc, "security", "secret_scanning_push_protection") != nil {
		t.Errorf("security = %v, want both null when only one key is returned", doc["security"])
	}
	if want := "security_and_analysis: not managed (GitHub returned secret_scanning)"; !contains(uns, want) {
		t.Errorf("unsupported %q lacks %q", uns, want)
	}
}

func TestExportRepo_EmptyRepository(t *testing.T) {
	_, _, uns, _ := exportRepo(t, "empty", orgRepo)
	if want := "empty repository: push a first commit before adopting"; !contains(uns, want) {
		t.Errorf("unsupported %q lacks %q", uns, want)
	}
	_, _, uns, _ = exportRepo(t, "plain", orgRepo)
	if contains(uns, "empty repository: push a first commit before adopting") {
		t.Error("a repository with commits is reported empty")
	}
}

func TestExportRepo_TransferredRedirect(t *testing.T) {
	_, c := newFake(t, loadRoutes(t, "repo_base", "transferred"))
	_, _, _, err := Repo(c, "acme-org", "org", "demo")
	if err == nil || !strings.Contains(err.Error(), "other-org/demo") {
		t.Fatalf("err = %v, want an error naming the new full_name other-org/demo", err)
	}
	// GitHub's owner login differs only in case: still the same owner.
	_, c = newFake(t, loadRoutes(t, "repo_base", "owner_case"))
	if _, _, _, err := Repo(c, "acme-org", "org", "demo"); err != nil {
		t.Errorf("owner compared case-sensitively: %v", err)
	}
}
