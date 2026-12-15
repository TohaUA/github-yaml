package runner

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/apistep"
)

func planFixture(t *testing.T, name string) []byte {
	t.Helper()
	return mustRead(t, filepath.Join("testdata", "plans", name))
}

// noAPI is a repo stack's empty API diff.
func noAPI(repo string) apistep.Diff { return apistep.Diff{Repo: repo, Changes: []apistep.Change{}} }

func assertClass(t *testing.T, gotSafe bool, got []string, want ...string) {
	t.Helper()
	if gotSafe != (len(want) == 0) || !slices.Equal(got, want) {
		t.Fatalf("ClassifyStack = %v %q, want %v %q", gotSafe, got, len(want) == 0, want)
	}
}

func TestClassify_Delete(t *testing.T) {
	safe, r := ClassifyStack(planFixture(t, "classify_delete.json"), noAPI("demo"), nil)
	assertClass(t, safe, r, "delete")
}

func TestClassify_Replace(t *testing.T) {
	// Either order of the pair is a replace; the plan-time guard never counts.
	safe, r := ClassifyStack(planFixture(t, "classify_replace.json"), noAPI("demo"), nil)
	assertClass(t, safe, r, "replace")
}

func TestClassify_Forget(t *testing.T) {
	// Forgetting labels deletes none, so it is not a shrink.
	safe, r := ClassifyStack(planFixture(t, "classify_forget.json"), noAPI("demo"), nil)
	assertClass(t, safe, r, "forget")
}

func TestClassify_LabelsShrink(t *testing.T) {
	// "wontfix" goes, "help wanted" comes, "bug" changes in place: the set
	// shrank although the action is an update.
	safe, r := ClassifyStack(planFixture(t, "classify_labels_shrink.json"), noAPI("demo"), nil)
	assertClass(t, safe, r, "labels-shrink")

	// A destroy of the labels resource deletes every label it holds.
	del := `{"resource_changes":[{"address":"module.repository.github_issue_labels.this[0]","mode":"managed","type":"github_issue_labels","name":"this","change":{"actions":["delete"],"before":{"label":[{"name":"bug"}]},"after":null}}]}`
	safe, r = ClassifyStack([]byte(del), noAPI("demo"), nil)
	assertClass(t, safe, r, "delete", "labels-shrink")
}

func TestClassify_RulesetWeakened(t *testing.T) {
	safe, r := ClassifyStack(planFixture(t, "classify_ruleset_weakened.json"), noAPI("demo"), nil)
	assertClass(t, safe, r, "ruleset-weakened")

	for _, c := range []struct {
		name, actions, before, after string
		want                         []string
	}{
		{"active to disabled", `["update"]`, `{"enforcement":"active"}`, `{"enforcement":"disabled"}`, []string{"ruleset-weakened"}},
		{"removed", `["delete"]`, `{"enforcement":"active"}`, `null`, []string{"delete", "ruleset-weakened"}},
		{"replaced", `["delete","create"]`, `{"enforcement":"active"}`, `{"enforcement":"active"}`, []string{"replace", "ruleset-weakened"}},
		{"evaluate to active", `["update"]`, `{"enforcement":"evaluate"}`, `{"enforcement":"active"}`, nil},
		{"active stays", `["update"]`, `{"enforcement":"active","name":"a"}`, `{"enforcement":"active","name":"b"}`, nil},
	} {
		js := `{"resource_changes":[{"address":"module.repository.github_repository_ruleset.this[\"main\"]","mode":"managed","type":"github_repository_ruleset","name":"this","change":{"actions":` +
			c.actions + `,"before":` + c.before + `,"after":` + c.after + `}}]}`
		safe, r := ClassifyStack([]byte(js), noAPI("demo"), nil)
		if safe != (len(c.want) == 0) || !slices.Equal(r, c.want) {
			t.Errorf("%s: %v %q, want %q", c.name, safe, r, c.want)
		}
	}
}

func TestClassify_Archive(t *testing.T) {
	safe, r := ClassifyStack(planFixture(t, "classify_archive.json"), noAPI("demo"), nil)
	assertClass(t, safe, r, "archive")
}

func TestClassify_Visibility(t *testing.T) {
	safe, r := ClassifyStack(planFixture(t, "classify_visibility.json"), noAPI("demo"), nil)
	assertClass(t, safe, r, "visibility")
}

func TestClassify_CollaboratorRemoved(t *testing.T) {
	// other-user goes (a permission change of example-user is no removal).
	safe, r := ClassifyStack(planFixture(t, "classify_collaborator_removed.json"), noAPI("demo"), nil)
	assertClass(t, safe, r, "collaborator-removed")

	team := `{"resource_changes":[{"address":"module.repository.github_repository_collaborators.this[0]","mode":"managed","type":"github_repository_collaborators","name":"this","change":{"actions":["update"],"before":{"user":[],"team":[{"team_id":"core","permission":"push"}]},"after":{"user":[{"username":"example-user","permission":"push"}],"team":[]}}}]}`
	safe, r = ClassifyStack([]byte(team), noAPI("demo"), nil)
	assertClass(t, safe, r, "collaborator-removed")

	added := `{"resource_changes":[{"address":"module.repository.github_repository_collaborators.this[0]","mode":"managed","type":"github_repository_collaborators","name":"this","change":{"actions":["update"],"before":{"user":[],"team":[]},"after":{"user":[{"username":"example-user","permission":"push"}],"team":[]}}}]}`
	safe, r = ClassifyStack([]byte(added), noAPI("demo"), nil)
	assertClass(t, safe, r)
}

func TestClassify_CommunityLoosened(t *testing.T) {
	empty := []byte(`{"resource_changes":[]}`)
	for _, c := range []struct {
		key        string
		live, want any
		loosened   bool
	}{
		{apistep.KeyPullRequestCreation, "collaborators_only", "all", true},
		{apistep.KeyPullRequestCreation, "all", "collaborators_only", false},
		{apistep.KeyForkPRApproval, "all_external_contributors", "first_time_contributors", true},
		{apistep.KeyForkPRApproval, "first_time_contributors", "first_time_contributors_new_to_github", true},
		{apistep.KeyForkPRApproval, "first_time_contributors_new_to_github", "all_external_contributors", false},
		{apistep.KeyForkPRApproval, "first_time_contributors", "all_external_contributors", false},
		{apistep.KeyForkPRApproval, "some_future_value", "first_time_contributors", true},
		{apistep.KeyPrivateVulnerabilityReporting, true, false, true},
		{apistep.KeyPrivateVulnerabilityReporting, false, true, false},
		{apistep.KeyCodeScanningDefaultSetup, "configured", "not-configured", true},
		{apistep.KeyCodeScanningDefaultSetup, "not-configured", "configured", false},
		// A repository the plan creates: nothing to loosen.
		{apistep.KeyPullRequestCreation, nil, "all", false},
		{apistep.KeyPrivateVulnerabilityReporting, nil, false, false},
	} {
		d := apistep.Diff{Repo: "demo", Changes: []apistep.Change{{Key: c.key, Live: c.live, Want: c.want}}}
		safe, r := ClassifyStack(empty, d, nil)
		want := []string(nil)
		if c.loosened {
			want = []string{"community-loosened"}
		}
		if safe != !c.loosened || !slices.Equal(r, want) {
			t.Errorf("%s %v -> %v: %v %q, want %q", c.key, c.live, c.want, safe, r, want)
		}
	}
}

// classifyOne classifies a plan of one resource change.
func classifyOne(t *testing.T, typ, actions, before, after, afterUnknown string) (bool, []string) {
	t.Helper()
	js := `{"resource_changes":[{"address":"module.x.` + typ + `.this[\"k\"]","mode":"managed","type":"` + typ + `","name":"this","change":{"actions":` +
		actions + `,"before":` + before + `,"after":` + after + `,"after_unknown":` + afterUnknown + `}}]}`
	return ClassifyStack([]byte(js), noAPI("demo"), nil)
}

type looseCase struct {
	name, actions, before, after, unknown string
	unsafe                                bool
}

func checkLoose(t *testing.T, typ, reason string, cases []looseCase) {
	t.Helper()
	for _, c := range cases {
		if c.unknown == "" {
			c.unknown = "{}"
		}
		if c.actions == "" {
			c.actions = `["update"]`
		}
		safe, r := classifyOne(t, typ, c.actions, c.before, c.after, c.unknown)
		want := []string(nil)
		if c.unsafe {
			want = []string{reason}
		}
		if safe != !c.unsafe || !slices.Equal(r, want) {
			t.Errorf("%s: %v %q, want %q", c.name, safe, r, want)
		}
	}
}

func TestClassify_ProtectionWeakened(t *testing.T) {
	const base = `"pattern":"main","repository_id":"R","enforce_admins":true,"allows_deletions":false,"allows_force_pushes":false,` +
		`"required_linear_history":true,"require_signed_commits":true,"require_conversation_resolution":false,"lock_branch":false,"force_push_bypassers":[],"restrict_pushes":[]`
	const checks = `"required_status_checks":[{"strict":true,"contexts":["ci","lint"]}]`
	const reviews = `"required_pull_request_reviews":[{"required_approving_review_count":2,"dismiss_stale_reviews":true,"require_code_owner_reviews":true,"require_last_push_approval":true,"restrict_dismissals":false,"dismissal_restrictions":[],"pull_request_bypassers":[]}]`
	obj := func(parts ...string) string { return "{" + strings.Join(parts, ",") + "}" }
	before := obj(base, checks, reviews)
	sub := func(old, new string) string { return strings.Replace(before, old, new, 1) }
	checkLoose(t, "github_branch_protection", "protection-weakened", []looseCase{
		{name: "unchanged", before: before, after: before},
		{name: "enforce_admins off", before: before, after: sub(`"enforce_admins":true`, `"enforce_admins":false`), unsafe: true},
		{name: "force pushes on", before: before, after: sub(`"allows_force_pushes":false`, `"allows_force_pushes":true`), unsafe: true},
		{name: "deletions on", before: before, after: sub(`"allows_deletions":false`, `"allows_deletions":true`), unsafe: true},
		{name: "linear history off", before: before, after: sub(`"required_linear_history":true`, `"required_linear_history":false`), unsafe: true},
		{name: "signed commits off", before: before, after: sub(`"require_signed_commits":true`, `"require_signed_commits":false`), unsafe: true},
		{name: "approvals lowered", before: before, after: sub(`"required_approving_review_count":2`, `"required_approving_review_count":1`), unsafe: true},
		{name: "approvals raised", before: before, after: sub(`"required_approving_review_count":2`, `"required_approving_review_count":3`)},
		{name: "stale reviews off", before: before, after: sub(`"dismiss_stale_reviews":true`, `"dismiss_stale_reviews":false`), unsafe: true},
		{name: "code owners off", before: before, after: sub(`"require_code_owner_reviews":true`, `"require_code_owner_reviews":false`), unsafe: true},
		{name: "last push off", before: before, after: sub(`"require_last_push_approval":true`, `"require_last_push_approval":false`), unsafe: true},
		{name: "reviews removed", before: before, after: obj(base, checks, `"required_pull_request_reviews":[]`), unsafe: true},
		{name: "checks removed", before: before, after: obj(base, `"required_status_checks":[]`, reviews), unsafe: true},
		{name: "check context removed", before: before, after: sub(`"contexts":["ci","lint"]`, `"contexts":["ci"]`), unsafe: true},
		{name: "check context added", before: before, after: sub(`"contexts":["ci","lint"]`, `"contexts":["ci","lint","test"]`)},
		{name: "strict off", before: before, after: sub(`"strict":true`, `"strict":false`), unsafe: true},
		{name: "checks added", before: obj(base, `"required_status_checks":[]`, reviews), after: before},
		{name: "push restriction lifted", before: sub(`"restrict_pushes":[]`, `"restrict_pushes":[{"blocks_creations":true,"push_allowances":[]}]`), after: before, unsafe: true},
		{name: "bypasser added", before: before, after: sub(`"force_push_bypassers":[]`, `"force_push_bypassers":["/u"]`), unsafe: true},
		// nil and an empty list are the same: no bypassers either way.
		{name: "bypassers empty to null while tightening", before: before, after: strings.NewReplacer(`"force_push_bypassers":[]`, `"force_push_bypassers":null`, `"required_approving_review_count":2`, `"required_approving_review_count":3`).Replace(before)},
		{name: "bypassers null to empty", before: sub(`"force_push_bypassers":[]`, `"force_push_bypassers":null`), after: before},
		{name: "contexts empty to null", before: sub(`"contexts":["ci","lint"]`, `"contexts":[]`), after: sub(`"contexts":["ci","lint"]`, `"contexts":null`)},
		{name: "unknown after", before: before, after: before, unknown: `{"required_status_checks":true}`, unsafe: true},
		{name: "tightened everywhere", before: obj(strings.NewReplacer(`"enforce_admins":true`, `"enforce_admins":false`, `"allows_deletions":false`, `"allows_deletions":true`).Replace(base), checks, reviews), after: before},
	})
}

func TestClassify_RulesetRulesLoosened(t *testing.T) {
	const pr = `"pull_request":[{"required_approving_review_count":2,"dismiss_stale_reviews_on_push":true,"require_code_owner_review":true,"require_last_push_approval":true,"required_review_thread_resolution":true,"allowed_merge_methods":["squash"],"required_reviewers":[]}]`
	const rules = `"rules":[{"creation":true,"update":true,"update_allows_fetch_and_merge":false,"deletion":true,"non_fast_forward":true,"required_linear_history":true,"required_signatures":true,` +
		pr + `,"required_status_checks":[{"strict_required_status_checks_policy":true,"do_not_enforce_on_create":false,"required_check":[{"context":"ci","integration_id":0},{"context":"lint","integration_id":0}]}],` +
		`"merge_queue":[],"required_deployments":[]}]`
	const cond = `"conditions":[{"ref_name":[{"include":["~DEFAULT_BRANCH"],"exclude":[]}]}]`
	before := `{"name":"main","repository":"demo","target":"branch","enforcement":"active","etag":"e1","bypass_actors":[{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"pull_request"}],` + cond + "," + rules + "}"
	sub := func(s, old, new string) string { return strings.Replace(s, old, new, 1) }
	b := func(old, new string) string { return sub(before, old, new) }
	evaluate := b(`"enforcement":"active"`, `"enforcement":"evaluate"`)
	checkLoose(t, "github_repository_ruleset", "ruleset-weakened", []looseCase{
		{name: "unchanged but etag", before: before, after: b(`"etag":"e1"`, `"etag":"e2"`), unknown: `{"etag":true}`},
		{name: "deletion off", before: before, after: b(`"deletion":true`, `"deletion":false`), unsafe: true},
		{name: "non_fast_forward off", before: before, after: b(`"non_fast_forward":true`, `"non_fast_forward":false`), unsafe: true},
		{name: "fetch and merge on", before: before, after: b(`"update_allows_fetch_and_merge":false`, `"update_allows_fetch_and_merge":true`), unsafe: true},
		{name: "approvals lowered", before: before, after: b(`"required_approving_review_count":2`, `"required_approving_review_count":0`), unsafe: true},
		{name: "approvals raised", before: before, after: b(`"required_approving_review_count":2`, `"required_approving_review_count":3`)},
		{name: "thread resolution off", before: before, after: b(`"required_review_thread_resolution":true`, `"required_review_thread_resolution":false`), unsafe: true},
		{name: "pull_request removed", before: before, after: b(pr, `"pull_request":[]`), unsafe: true},
		// nil and an empty list are the same: no required reviewers either way.
		{name: "required reviewers empty to null while tightening", before: before, after: strings.NewReplacer(`"required_reviewers":[]`, `"required_reviewers":null`, `"required_approving_review_count":2`, `"required_approving_review_count":3`).Replace(before)},
		{name: "bypass actors empty to null", before: b(`{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"pull_request"}`, ``), after: b(`"bypass_actors":[{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"pull_request"}]`, `"bypass_actors":null`)},
		{name: "check removed", before: before, after: b(`,{"context":"lint","integration_id":0}`, ``), unsafe: true},
		{name: "check added", before: b(`,{"context":"lint","integration_id":0}`, ``), after: before},
		{name: "strict checks off", before: before, after: b(`"strict_required_status_checks_policy":true`, `"strict_required_status_checks_policy":false`), unsafe: true},
		{name: "merge method added", before: before, after: b(`"allowed_merge_methods":["squash"]`, `"allowed_merge_methods":["squash","merge"]`), unsafe: true},
		{name: "unmanaged rule dropped", before: b(`"merge_queue":[]`, `"merge_queue":[{"merge_method":"SQUASH"}]`), after: before, unsafe: true},
		{name: "bypass actor added", before: before, after: b(`"bypass_actors":[`, `"bypass_actors":[{"actor_id":1,"actor_type":"OrganizationAdmin","bypass_mode":"always"},`), unsafe: true},
		{name: "bypass mode widened", before: before, after: b(`"bypass_mode":"pull_request"`, `"bypass_mode":"always"`), unsafe: true},
		{name: "bypass actor removed", before: before, after: b(`{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"pull_request"}`, ``)},
		{name: "exclude added", before: before, after: b(`"exclude":[]`, `"exclude":["refs/heads/x"]`), unsafe: true},
		{name: "include dropped", before: before, after: b(`"include":["~DEFAULT_BRANCH"]`, `"include":[]`), unsafe: true},
		{name: "target changed", before: before, after: b(`"target":"branch"`, `"target":"tag"`), unsafe: true},
		{name: "unknown rules", before: before, after: before, unknown: `{"rules":[{"pull_request":true}]}`, unsafe: true},
		// Loosening rules of a ruleset that is not enforced changes nothing.
		{name: "not active", before: evaluate, after: sub(evaluate, `"deletion":true`, `"deletion":false`)},
		// Turning enforcement on while loosening rules is still a tightening.
		{name: "evaluate to active", before: evaluate, after: b(`"deletion":true`, `"deletion":false`)},
	})
}

// An org ruleset is judged as a repository ruleset (ruleset-weakened: a
// delete or replace, enforcement leaving active, a rule dropped or
// loosened, a bypass actor added), and its repository selection on its
// own: ruleset-narrowed when the selection may now leave out a repository
// it held (a property value or name pattern removed from include, one added
// to exclude, protected changed, the selector switched, a property
// condition added or removed), since that removes protection from it.
// Creating a ruleset, adding a rule and widening the selection are safe.
func TestClassify_OrgRuleset(t *testing.T) {
	const typ = "github_organization_ruleset"
	const pr = `"pull_request":[{"required_approving_review_count":1,"dismiss_stale_reviews_on_push":true,"require_code_owner_review":false,"require_last_push_approval":false,"required_review_thread_resolution":true,"allowed_merge_methods":["merge","squash","rebase"],"required_reviewers":[]}]`
	const rules = `"rules":[{"creation":false,"update":false,"deletion":true,"non_fast_forward":true,"required_linear_history":false,"required_signatures":false,` + pr + `,"required_status_checks":[],"required_workflows":[]}]`
	const props = `"repository_property":[{"include":[{"name":"tier","property_values":["prod","staging"],"source":"custom"}],"exclude":[{"name":"team","property_values":["sandbox"],"source":"custom"}]}]`
	const names = `"repository_name":[{"include":["api-*","web"],"exclude":["api-old"],"protected":false}]`
	cond := func(sel string) string {
		return `"conditions":[{"ref_name":[{"include":["~DEFAULT_BRANCH"],"exclude":[]}],"repository_id":[],` + sel + `}]`
	}
	ruleset := func(sel string) string {
		return `{"name":"prod","target":"branch","enforcement":"active","etag":"e1","node_id":"N","ruleset_id":101,"bypass_actors":[],` + cond(sel) + "," + rules + "}"
	}
	byProp, byName := ruleset(props), ruleset(names)
	sub := func(s, old, new string) string { return strings.Replace(s, old, new, 1) }
	p := func(old, new string) string { return sub(byProp, old, new) }
	n := func(old, new string) string { return sub(byName, old, new) }
	checkLoose(t, typ, "ruleset-weakened", []looseCase{
		{name: "create", actions: `["create"]`, before: `null`, after: byProp},
		{name: "unchanged but etag", before: byProp, after: p(`"etag":"e1"`, `"etag":"e2"`), unknown: `{"etag":true}`},
		{name: "active to evaluate", before: byProp, after: p(`"enforcement":"active"`, `"enforcement":"evaluate"`), unsafe: true},
		{name: "pull_request removed", before: byProp, after: p(pr, `"pull_request":[]`), unsafe: true},
		{name: "deletion off", before: byProp, after: p(`"deletion":true`, `"deletion":false`), unsafe: true},
		{name: "bypass actor added", before: byProp, after: p(`"bypass_actors":[]`, `"bypass_actors":[{"actor_id":0,"actor_type":"OrganizationAdmin","bypass_mode":"always"}]`), unsafe: true},
		{name: "rule added", before: byProp, after: p(`"required_signatures":false`, `"required_signatures":true`)},
		{name: "evaluate to active", before: p(`"enforcement":"active"`, `"enforcement":"evaluate"`), after: byProp},
	})
	checkLoose(t, typ, "ruleset-narrowed", []looseCase{
		{name: "property value added to include", before: byProp, after: p(`["prod","staging"]`, `["prod","staging","qa"]`)},
		{name: "property value removed from include", before: byProp, after: p(`["prod","staging"]`, `["prod"]`), unsafe: true},
		{name: "property value added to exclude", before: byProp, after: p(`["sandbox"]`, `["sandbox","legacy"]`), unsafe: true},
		{name: "property exclude condition added", before: p(`"exclude":[{"name":"team","property_values":["sandbox"],"source":"custom"}]`, `"exclude":[]`), after: byProp, unsafe: true},
		{name: "property value removed from exclude", before: byProp, after: p(`["sandbox"]`, `[]`)},
		{name: "property include condition added", before: byProp, after: p(`"include":[{"name":"tier"`, `"include":[{"name":"area","property_values":["x"],"source":"custom"},{"name":"tier"`), unsafe: true},
		{name: "name pattern added to include", before: byName, after: n(`["api-*","web"]`, `["api-*","web","docs"]`)},
		{name: "name pattern removed from include", before: byName, after: n(`["api-*","web"]`, `["api-*"]`), unsafe: true},
		{name: "name pattern added to exclude", before: byName, after: n(`["api-old"]`, `["api-old","web"]`), unsafe: true},
		{name: "name pattern removed from exclude", before: byName, after: n(`["api-old"]`, `[]`)},
		{name: "protected on", before: byName, after: n(`"protected":false`, `"protected":true`), unsafe: true},
		{name: "protected off", before: n(`"protected":false`, `"protected":true`), after: byName, unsafe: true},
		{name: "selector switched", before: byProp, after: byName, unsafe: true},
		// Narrowing a ruleset that is not enforced removes no protection.
		{name: "not active", before: p(`"enforcement":"active"`, `"enforcement":"evaluate"`), after: sub(p(`"enforcement":"active"`, `"enforcement":"evaluate"`), `["prod","staging"]`, `["prod"]`)},
	})
	// Property conditions are ordered lists (rulesets.yaml repositories.
	// properties.include and exclude, sent in YAML order): a pure reorder,
	// of the conditions or of one condition's values, selects the same
	// repositories and is safe; narrowing is still found in any position.
	const tierArea = `"include":[{"name":"tier","property_values":["prod","staging"],"source":"custom"},{"name":"area","property_values":["payments","core"],"source":"custom"}]`
	const areaTier = `"include":[{"name":"area","property_values":["core","payments"],"source":"custom"},{"name":"tier","property_values":["staging","prod"],"source":"custom"}]`
	const twoExcl = `"exclude":[{"name":"team","property_values":["sandbox"],"source":"custom"},{"name":"stage","property_values":["sunset"],"source":"custom"}]`
	const exclRev = `"exclude":[{"name":"stage","property_values":["sunset"],"source":"custom"},{"name":"team","property_values":["sandbox"],"source":"custom"}]`
	multi := p(`"include":[{"name":"tier","property_values":["prod","staging"],"source":"custom"}]`, tierArea)
	multi = sub(multi, `"exclude":[{"name":"team","property_values":["sandbox"],"source":"custom"}]`, twoExcl)
	m := func(old, new string) string { return sub(multi, old, new) }
	checkLoose(t, typ, "ruleset-narrowed", []looseCase{
		{name: "include conditions and values reordered", before: multi, after: m(tierArea, areaTier)},
		{name: "exclude conditions reordered", before: multi, after: m(twoExcl, exclRev)},
		{name: "value removed from the second include condition", before: multi, after: m(`["payments","core"]`, `["payments"]`), unsafe: true},
		{name: "value added to the second exclude condition", before: multi, after: m(`["sunset"]`, `["sunset","legacy"]`), unsafe: true},
		{name: "second include condition removed", before: multi, after: m(`,{"name":"area","property_values":["payments","core"],"source":"custom"}`, ``), unsafe: true},
	})
	checkLoose(t, typ, "ruleset-weakened", []looseCase{
		{name: "reorder loosens no rule", before: multi, after: m(tierArea, areaTier)},
	})
	// An unknown selection is narrowing, and an unknown conditions block is
	// loosening too (the strictness walk takes any unknown block so).
	safe, r := classifyOne(t, typ, `["update"]`, byProp, byProp, `{"conditions":[{"repository_property":true}]}`)
	assertClass(t, safe, r, "ruleset-weakened", "ruleset-narrowed")
	// Narrowing while loosening a rule reports both.
	safe, r = classifyOne(t, typ, `["update"]`, byProp, sub(p(`["prod","staging"]`, `["prod"]`), `"deletion":true`, `"deletion":false`), `{}`)
	assertClass(t, safe, r, "ruleset-weakened", "ruleset-narrowed")
	safe, r = classifyOne(t, typ, `["delete"]`, byProp, `null`, `{}`)
	assertClass(t, safe, r, "delete", "ruleset-weakened")
}

func TestClassify_PermissionRaised(t *testing.T) {
	checkLoose(t, "github_membership", "permission-raised", []looseCase{
		{name: "member to admin", before: `{"username":"u","role":"member"}`, after: `{"username":"u","role":"admin"}`, unsafe: true},
		{name: "new admin", actions: `["create"]`, before: `null`, after: `{"username":"u","role":"admin"}`, unsafe: true},
		{name: "new member", actions: `["create"]`, before: `null`, after: `{"username":"u","role":"member"}`},
		{name: "admin to member", before: `{"username":"u","role":"admin"}`, after: `{"username":"u","role":"member"}`},
		{name: "unknown role", before: `{"username":"u","role":"member"}`, after: `{"username":"u"}`, unknown: `{"role":true}`, unsafe: true},
	})
	coll := func(user, team string) string {
		return `{"repository":"demo","user":[` + user + `],"team":[` + team + `]}`
	}
	u := func(name, perm string) string { return `{"username":"` + name + `","permission":"` + perm + `"}` }
	tm := func(id, perm string) string { return `{"team_id":"` + id + `","permission":"` + perm + `"}` }
	checkLoose(t, "github_repository_collaborators", "permission-raised", []looseCase{
		{name: "push to admin", before: coll(u("a", "push"), ""), after: coll(u("a", "admin"), ""), unsafe: true},
		{name: "triage to maintain", before: coll(u("a", "triage"), ""), after: coll(u("a", "maintain"), ""), unsafe: true},
		{name: "new maintainer", before: coll(u("a", "push"), ""), after: coll(u("a", "push")+","+u("b", "maintain"), ""), unsafe: true},
		{name: "team to admin", before: coll("", tm("1", "pull")), after: coll("", tm("1", "admin")), unsafe: true},
		{name: "pull to push", before: coll(u("a", "pull"), ""), after: coll(u("a", "push"), "")},
		{name: "new pusher", before: coll("", ""), after: coll(u("a", "push"), "")},
		{name: "admin to maintain", before: coll(u("a", "admin"), ""), after: coll(u("a", "maintain"), "")},
		{name: "custom role", before: coll(u("a", "push"), ""), after: coll(u("a", "release-manager"), ""), unsafe: true},
		{name: "new repo with admin", actions: `["create"]`, before: `null`, after: coll(u("a", "admin"), ""), unsafe: true},
	})
	tmem := func(members ...string) string {
		return `{"team_slug":"core","members":[` + strings.Join(members, ",") + `]}`
	}
	m := func(name, role string) string { return `{"username":"` + name + `","role":"` + role + `"}` }
	checkLoose(t, "github_team_members", "permission-raised", []looseCase{
		{name: "member to maintainer", before: tmem(m("a", "member")), after: tmem(m("a", "maintainer")), unsafe: true},
		{name: "new maintainer", before: tmem(), after: tmem(m("a", "maintainer")), unsafe: true},
		{name: "new member", before: tmem(), after: tmem(m("a", "member"))},
	})
}

// The strictness table covers exactly the REST enum the API step accepts.
func TestClassify_ForkPRApprovalOrderCoversEnum(t *testing.T) {
	got := slices.Sorted(maps.Keys(forkPRApprovalStrictness))
	want := slices.Sorted(slices.Values(apistep.ForkPRApprovalValues))
	if !slices.Equal(got, want) {
		t.Fatalf("strictness table keys %q, enum %q", got, want)
	}
}

func TestClassify_Self(t *testing.T) {
	self := []string{"cfg", "cfg-state"}
	safe, r := ClassifyStack(planFixture(t, "classify_self.json"), noAPI("cfg"), self)
	assertClass(t, safe, r, "self")
	// GitHub repository names compare case-insensitively.
	safe, r = ClassifyStack(planFixture(t, "classify_self.json"), noAPI("CFG-state"), self)
	assertClass(t, safe, r, "self")
	// The org stack (no repo) and other repos are not self.
	safe, r = ClassifyStack(planFixture(t, "classify_creates_imports.json"), noAPI("demo"), self)
	assertClass(t, safe, r)
	// Without an API repo the plan's repository name decides.
	safe, r = ClassifyStack(planFixture(t, "classify_self.json"), apistep.Diff{}, self)
	assertClass(t, safe, r, "self")
	// A self repo with nothing planned is safe.
	safe, r = ClassifyStack([]byte(`{"resource_changes":[]}`), noAPI("cfg"), self)
	assertClass(t, safe, r)
}

// Renaming a self repository away (api.Repo is the new name) or onto a self
// name is self: the repository's name before or after the change counts.
func TestClassify_SelfRename(t *testing.T) {
	self := []string{"cfg", "cfg-state"}
	rename := func(from, to string) []byte {
		return []byte(`{"resource_changes":[{"address":"module.repository.github_repository.this","mode":"managed","type":"github_repository","name":"this","change":{"actions":["update"],"before":{"name":"` +
			from + `","visibility":"private"},"after":{"name":"` + to + `","visibility":"private"}}}]}`)
	}
	safe, r := ClassifyStack(rename("CFG", "cfg-new"), noAPI("cfg-new"), self)
	assertClass(t, safe, r, "self")
	safe, r = ClassifyStack(rename("cfg-state", "state2"), noAPI("state2"), self)
	assertClass(t, safe, r, "self")
	safe, r = ClassifyStack(rename("old", "cfg"), noAPI("cfg"), self)
	assertClass(t, safe, r, "self")
	safe, r = ClassifyStack(rename("old", "new"), noAPI("new"), self)
	assertClass(t, safe, r)
}

func TestClassify_SelfIsAlwaysUnsafe(t *testing.T) {
	self := []string{"demo"}
	// Creates, imports and tightening are safe elsewhere, never on self.
	safe, r := ClassifyStack(planFixture(t, "classify_creates_imports.json"), noAPI("demo"), self)
	assertClass(t, safe, r, "self")
	// An import alone is a change.
	imp := strings.Replace(jsonImportRepo, "%s", "[]", 1)
	safe, r = ClassifyStack([]byte(imp), noAPI("a"), []string{"a"})
	assertClass(t, safe, r, "self")
	// So is an API-only change, even a tightening one.
	d := apistep.Diff{Repo: "demo", Changes: []apistep.Change{{Key: apistep.KeyPrivateVulnerabilityReporting, Live: false, Want: true}}}
	safe, r = ClassifyStack([]byte(`{"resource_changes":[]}`), d, self)
	assertClass(t, safe, r, "self")
	// Self comes last, after every other reason.
	safe, r = ClassifyStack(planFixture(t, "classify_archive.json"), noAPI("demo"), self)
	assertClass(t, safe, r, "archive", "self")
}

func TestClassify_CreatesAndImportsAreSafe(t *testing.T) {
	safe, r := ClassifyStack(planFixture(t, "classify_creates_imports.json"), noAPI("demo"), []string{"cfg"})
	assertClass(t, safe, r)
	safe, r = ClassifyStack([]byte(jsonCreateRepo), noAPI("x"), nil)
	assertClass(t, safe, r)
	// The API step on a repository the plan creates.
	d := apistep.Diff{Repo: "x", Changes: []apistep.Change{
		{Key: apistep.KeyPullRequestCreation, Want: "all"},
		{Key: apistep.KeyForkPRApproval, Want: "first_time_contributors_new_to_github"},
	}}
	safe, r = ClassifyStack([]byte(jsonCreateRepo), d, nil)
	assertClass(t, safe, r)
}

// Every reason at once comes in the fixed order.
func TestClassify_ReasonOrder(t *testing.T) {
	var parts []string
	for _, f := range []string{"classify_self.json", "classify_collaborator_removed.json", "classify_visibility.json",
		"classify_archive.json", "classify_ruleset_weakened.json", "classify_labels_shrink.json",
		"classify_forget.json", "classify_replace.json", "classify_delete.json"} {
		p, err := parsePlan(planFixture(t, f))
		if err != nil {
			t.Fatal(err)
		}
		for _, rc := range p.ResourceChanges {
			b, err := json.Marshal(rc)
			if err != nil {
				t.Fatal(err)
			}
			parts = append(parts, string(b))
		}
	}
	parts = append(parts,
		`{"address":"module.repository.github_branch_protection.this[\"main\"]","mode":"managed","type":"github_branch_protection","name":"this","change":{"actions":["update"],"before":{"enforce_admins":true},"after":{"enforce_admins":false}}}`,
		`{"address":"module.organization.github_membership.this[\"u\"]","mode":"managed","type":"github_membership","name":"this","change":{"actions":["update"],"before":{"role":"member"},"after":{"role":"admin"}}}`,
		resourceChangeJSON(alertsAddress, "github_repository_vulnerability_alerts", `["update"]`, `{"enabled":true}`, `{"enabled":false}`, `{}`, ""),
		resourceChangeJSON(customPropertyDefAddress, "github_organization_custom_properties", `["update"]`, `{"value_type":"string"}`, `{"value_type":"url"}`, `{}`, ""),
		resourceChangeJSON(`module.organization.github_organization_ruleset.this[\"prod\"]`, "github_organization_ruleset", `["update"]`,
			`{"enforcement":"active","conditions":[{"repository_name":[{"include":["a","b"],"exclude":[],"protected":false}]}]}`,
			`{"enforcement":"active","conditions":[{"repository_name":[{"include":["a"],"exclude":[],"protected":false}]}]}`, `{}`, ""),
		resourceChangeJSON(oidcSubjectAddress, oidcSubjectType, `["update"]`, `{"include_claim_keys":["repo"]}`, `{"include_claim_keys":["repo","context"]}`, `{}`, ""))
	js := `{"resource_changes":[` + strings.Join(parts, ",") + `]}`
	d := apistep.Diff{Repo: "cfg", Changes: []apistep.Change{{Key: apistep.KeyCodeScanningDefaultSetup, Live: "configured", Want: "not-configured"}},
		ClearProperties: []apistep.PropertyClear{{Name: "team", Live: []string{"infra"}}}}
	safe, r := ClassifyStack([]byte(js), d, []string{"cfg"})
	assertClass(t, safe, r, "delete", "replace", "forget", "labels-shrink", "ruleset-weakened", "ruleset-narrowed", "protection-weakened", "archive",
		"visibility", "collaborator-removed", "permission-raised", "community-loosened", "alerts-disabled", "property-changed",
		"property-cleared", "oidc-claims-changed", "self")
}

func TestClassify_UnparseableIsUnsafe(t *testing.T) {
	safe, r := ClassifyStack([]byte("{"), noAPI("demo"), nil)
	assertClass(t, safe, r, "unreadable")
}

// --classify marks each stack's summary; plan-all keeps every plan file,
// unsafe ones too, and apply-all applies them all (it never reads class=).
func TestPlanAll_ClassifyKeepsUnsafePlans(t *testing.T) {
	e := setup(t)
	shows(t, e, map[string]string{
		"a.json": string(planFixture(t, "classify_delete.json")), "a.txt": "Plan: 0 to add, 0 to change, 1 to destroy.\n",
		"b.json": jsonCreateRepo, "b.txt": txtCreateRepo,
	})
	cfg := userTree(t, "a", "b")
	opt := DefaultOptions()
	opt.Classify = true
	res, err := PlanAll(cfg, 2, opt)
	if err != nil {
		t.Fatal(err)
	}
	a, b := res[RepoStack("a")], res[RepoStack("b")]
	if a.Summary != "Plan: 0 to add, 0 to change, 1 to destroy. class=unsafe(delete)" || a.Safe || !slices.Equal(a.Unsafe, []string{"delete"}) {
		t.Fatalf("a: %+v", a)
	}
	if b.Summary != "Plan: 1 to add, 0 to change, 0 to destroy. CREATES REPOSITORY class=safe" || !b.Safe || len(b.Unsafe) != 0 {
		t.Fatalf("b: %+v", b)
	}
	sum := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile)))
	if !strings.Contains(sum, "repos/a: Plan: 0 to add, 0 to change, 1 to destroy. class=unsafe(delete)\n") ||
		!strings.Contains(sum, "class=safe\n") {
		t.Fatalf("summary:\n%s", sum)
	}
	for _, s := range []Stack{RepoStack("a"), RepoStack("b")} {
		for _, p := range []string{PlanFile(s), APIFile(s)} {
			if !exists(filepath.Join(cfg.Dir, p)) {
				t.Errorf("%s removed", p)
			}
		}
	}
	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	got := applied(t, e)
	slices.Sort(got)
	if !slices.Equal(got, []string{"a.tfplan", "b.tfplan"}) {
		t.Fatalf("applied %q", got)
	}
}

// Without --classify the summary carries no class.
func TestPlan_NoClassifyNoClass(t *testing.T) {
	e := setup(t)
	shows(t, e, map[string]string{"a.json": jsonUpdateRepo, "a.txt": txtUpdateRepo})
	cfg := userTree(t, "a")
	res, err := Plan(cfg, RepoStack("a"), DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Summary, "class=") {
		t.Fatalf("summary %q", res.Summary)
	}
}

// repos.self adds self repositories that are neither this config repo nor
// its state repository (another config repo and its state repository,
// managed from here), compared case-insensitively.
func TestPlan_ClassifySelfFromConfig(t *testing.T) {
	for _, c := range []struct {
		name   string
		self   []string
		unsafe bool
	}{
		{"listed", []string{"other", "A"}, true},
		{"not listed", []string{"other"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			t.Setenv("GITHUB_REPOSITORY", "jdoe/cfg")
			t.Setenv("GITHUB_YAML_STATE_REPO", "")
			shows(t, e, map[string]string{"a.json": jsonUpdateRepo, "a.txt": txtUpdateRepo})
			cfg := userTree(t, "a")
			cfg.Repos.Self = c.self
			opt := DefaultOptions()
			opt.Classify = true
			res, err := Plan(cfg, RepoStack("a"), opt)
			if err != nil {
				t.Fatal(err)
			}
			want := txtUpdateRepo[:len(txtUpdateRepo)-1] + " class=safe"
			if c.unsafe {
				want = txtUpdateRepo[:len(txtUpdateRepo)-1] + " class=unsafe(self)"
			}
			if res.Summary != want {
				t.Fatalf("summary %q, want %q", res.Summary, want)
			}
		})
	}
}

// self comes from GITHUB_REPOSITORY and GITHUB_YAML_STATE_REPO, for the
// config's owner only; the reason never names the repository.
func TestPlan_ClassifySelfFromEnv(t *testing.T) {
	for _, c := range []struct {
		name, cfgRepo, stateRepo string
		unsafe                   bool
	}{
		{"config repo", "jdoe/a", "", true},
		{"state repo", "jdoe/other", "JDoe/a", true},
		{"another owner", "acme-org/a", "acme-org/a", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			t.Setenv("GITHUB_REPOSITORY", c.cfgRepo)
			t.Setenv("GITHUB_YAML_STATE_REPO", c.stateRepo)
			shows(t, e, map[string]string{"a.json": jsonUpdateRepo, "a.txt": txtUpdateRepo})
			cfg := userTree(t, "a")
			opt := DefaultOptions()
			opt.Classify = true
			res, err := Plan(cfg, RepoStack("a"), opt)
			if err != nil {
				t.Fatal(err)
			}
			want := txtUpdateRepo[:len(txtUpdateRepo)-1] + " class=safe"
			if c.unsafe {
				want = txtUpdateRepo[:len(txtUpdateRepo)-1] + " class=unsafe(self)"
			}
			if res.Summary != want {
				t.Fatalf("summary %q, want %q", res.Summary, want)
			}
		})
	}
}

// Addresses of the resources that v0.5.0 moved off github_repository.
const (
	pagesAddress  = "module.repository.github_repository_pages.this[0]"
	alertsAddress = "module.repository.github_repository_vulnerability_alerts.this[0]"
)

// resourceChangeJSON is one resource change of the plan JSON; importing is
// the raw importing value or "" for none.
func resourceChangeJSON(address, typ, actions, before, after, afterUnknown, importing string) string {
	js := `{"address":"` + address + `","mode":"managed","type":"` + typ + `","name":"this","change":{"actions":` +
		actions + `,"before":` + before + `,"after":` + after + `,"after_unknown":` + afterUnknown
	if importing != "" {
		js += `,"importing":` + importing
	}
	return js + `}}`
}

func planOf(changes ...string) []byte {
	return []byte(`{"resource_changes":[` + strings.Join(changes, ",") + `]}`)
}

// movedResources are the Pages and alerts resources, each with a plausible
// object of provider 6.13.0.
var movedResources = []struct{ address, typ, object string }{
	{pagesAddress, "github_repository_pages", `{"repository":"demo","build_type":"legacy","cname":null,"source":[{"branch":"gh-pages","path":"/"}]}`},
	{alertsAddress, "github_repository_vulnerability_alerts", `{"repository":"demo","enabled":true}`},
}

func TestClassify_NewResourceDeleteIsUnsafe(t *testing.T) {
	for _, m := range movedResources {
		safe, r := ClassifyStack(planOf(resourceChangeJSON(m.address, m.typ, `["delete"]`, m.object, `null`, `{}`, "")), noAPI("demo"), nil)
		t.Run(m.typ, func(t *testing.T) { assertClass(t, safe, r, "delete") })
	}
}

func TestClassify_NewResourceReplaceIsUnsafe(t *testing.T) {
	for _, m := range movedResources {
		for _, acts := range []string{`["delete","create"]`, `["create","delete"]`} {
			safe, r := ClassifyStack(planOf(resourceChangeJSON(m.address, m.typ, acts, m.object, m.object, `{}`, "")), noAPI("demo"), nil)
			t.Run(m.typ+acts, func(t *testing.T) { assertClass(t, safe, r, "replace") })
		}
	}
}

func TestClassify_NewResourceForgetIsUnsafe(t *testing.T) {
	for _, m := range movedResources {
		safe, r := ClassifyStack(planOf(resourceChangeJSON(m.address, m.typ, `["forget"]`, m.object, `null`, `{}`, "")), noAPI("demo"), nil)
		t.Run(m.typ, func(t *testing.T) { assertClass(t, safe, r, "forget") })
	}
}

// importsOnlyPlan is the first v0.5.0 plan of an existing repository whose
// YAML matches GitHub: a no-op import of both moved resources.
func importsOnlyPlan() []byte {
	var parts []string
	for _, m := range movedResources {
		parts = append(parts, resourceChangeJSON(m.address, m.typ, `["no-op"]`, m.object, m.object, `{}`, `{"id":"demo"}`))
	}
	return planOf(parts...)
}

func TestClassify_NewResourceImportsAreSafe(t *testing.T) {
	safe, r := ClassifyStack(importsOnlyPlan(), noAPI("demo"), nil)
	assertClass(t, safe, r)
	// An import is a change: on a self repository it is held.
	safe, r = ClassifyStack(importsOnlyPlan(), noAPI("demo"), []string{"demo"})
	assertClass(t, safe, r, "self")
}

// A new repository has no alerts to turn off: the create of its alerts
// resource is safe whatever enabled holds, with the repository's own create
// in the same plan.
func TestClassify_AlertsCreateWithNewRepository(t *testing.T) {
	repo := resourceChangeJSON(repositoryAddress, "github_repository", `["create"]`, `null`, `{"name":"demo","archived":false,"visibility":"public"}`, `{}`, "")
	for _, after := range []string{`{"repository":"demo","enabled":false}`, `{"repository":"demo"}`} {
		safe, r := ClassifyStack(planOf(repo, resourceChangeJSON(alertsAddress, "github_repository_vulnerability_alerts", `["create"]`, `null`, after, `{"enabled":true}`, "")), noAPI("demo"), nil)
		assertClass(t, safe, r)
	}
	// Unarchiving updates the repository; the create of alerts off is held.
	unarchive := resourceChangeJSON(repositoryAddress, "github_repository", `["update"]`, `{"name":"demo","archived":true,"visibility":"public"}`, `{"name":"demo","archived":false,"visibility":"public"}`, `{}`, "")
	safe, r := ClassifyStack(planOf(unarchive, resourceChangeJSON(alertsAddress, "github_repository_vulnerability_alerts", `["create"]`, `null`, `{"repository":"demo","enabled":false}`, `{}`, "")), noAPI("demo"), nil)
	assertClass(t, safe, r, "alerts-disabled")
}

// Turning alerts off has the effect of destroying the resource, so it is
// never applied unreviewed, not even as hidden drift in an import.
func TestClassify_AlertsDisabled(t *testing.T) {
	on, off := `{"repository":"demo","enabled":true}`, `{"repository":"demo","enabled":false}`
	for _, c := range []struct {
		name, actions, before, after, unknown, importing string
		want                                             []string
	}{
		{"true to false", `["update"]`, on, off, `{}`, "", []string{"alerts-disabled"}},
		{"false to true", `["update"]`, off, on, `{}`, "", nil},
		{"false stays", `["update"]`, off, `{"repository":"demo","enabled":false,"repository_id":1}`, `{}`, "", nil},
		{"import with hidden drift", `["update"]`, on, off, `{}`, `{"id":"demo"}`, []string{"alerts-disabled"}},
		{"import without drift", `["no-op"]`, on, on, `{}`, `{"id":"demo"}`, nil},
		{"unknown after", `["update"]`, on, `{"repository":"demo"}`, `{"enabled":true}`, "", []string{"alerts-disabled"}},
		{"unknown after from off", `["update"]`, off, `{"repository":"demo"}`, `{"enabled":true}`, "", []string{"alerts-disabled"}},
		// A create turns alerts off on a repository whose alerts may be on
		// (unarchiving one whose resource was forgotten; a repo archived on
		// GitHub that the YAML never archived). Create calls
		// DisableVulnerabilityAlerts when enabled is false.
		{"create off", `["create"]`, `null`, off, `{}`, "", []string{"alerts-disabled"}},
		{"create unknown", `["create"]`, `null`, `{"repository":"demo"}`, `{"enabled":true}`, "", []string{"alerts-disabled"}},
		{"create on", `["create"]`, `null`, on, `{}`, "", nil},
		{"replace", `["delete","create"]`, on, off, `{}`, "", []string{"replace", "alerts-disabled"}},
		{"delete", `["delete"]`, on, `null`, `{}`, "", []string{"delete"}},
		{"forget", `["forget"]`, on, `null`, `{}`, "", []string{"forget"}},
	} {
		safe, r := ClassifyStack(planOf(resourceChangeJSON(alertsAddress, "github_repository_vulnerability_alerts", c.actions, c.before, c.after, c.unknown, c.importing)), noAPI("demo"), nil)
		if safe != (len(c.want) == 0) || !slices.Equal(r, c.want) {
			t.Errorf("%s: %v %q, want %q", c.name, safe, r, c.want)
		}
	}
}

// customPropertyDefAddress is one org custom property definition.
const customPropertyDefAddress = `module.organization.github_organization_custom_properties.this[\"tier\"]`

// A definition update that can change or clear repository values, or who
// may set them, is held for review: value_type, required, default_value,
// values_editable_by, or an allowed value removed. Adding an allowed value,
// a description change and a create are safe.
func TestClassify_PropertyChanged(t *testing.T) {
	def := func(over string) string {
		m := map[string]any{"property_name": "tier", "value_type": "single_select", "required": false, "default_value": "",
			"description": "", "allowed_values": []any{"prod", "internal"}, "values_editable_by": "org_actors"}
		if over != "" {
			var o map[string]any
			if err := json.Unmarshal([]byte(over), &o); err != nil {
				t.Fatal(err)
			}
			maps.Copy(m, o)
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, c := range []struct {
		name, actions, before, after, unknown string
		want                                  []string
	}{
		{"value_type", `["update"]`, def(""), def(`{"value_type":"multi_select"}`), `{}`, []string{"property-changed"}},
		{"required", `["update"]`, def(""), def(`{"required":true,"default_value":"prod"}`), `{}`, []string{"property-changed"}},
		{"default_value", `["update"]`, def(`{"default_value":"prod"}`), def(`{"default_value":"internal"}`), `{}`, []string{"property-changed"}},
		{"values_editable_by", `["update"]`, def(""), def(`{"values_editable_by":"org_and_repo_actors"}`), `{}`, []string{"property-changed"}},
		{"allowed value removed", `["update"]`, def(""), def(`{"allowed_values":["prod"]}`), `{}`, []string{"property-changed"}},
		{"allowed value renamed", `["update"]`, def(""), def(`{"allowed_values":["prod","staging"]}`), `{}`, []string{"property-changed"}},
		{"unknown default", `["update"]`, def(""), def(""), `{"default_value":true}`, []string{"property-changed"}},
		{"allowed value added", `["update"]`, def(""), def(`{"allowed_values":["prod","internal","staging"]}`), `{}`, nil},
		{"allowed values reordered", `["update"]`, def(""), def(`{"allowed_values":["internal","prod"]}`), `{}`, nil},
		{"description only", `["update"]`, def(""), def(`{"description":"Deploy tier"}`), `{}`, nil},
		// values_editable_by null in config (YAML omits it): the provider
		// (Optional+Computed) keeps the state value; only an explicit change
		// is property-changed. GitHub always returns the field (org_actors
		// for a definition created without it; verified against the GitHub
		// REST API on 2026-12-05), so "" in state is not expected; the cases
		// stay, as they cost nothing.
		{"values_editable_by kept from state", `["update"]`, def(""), def(`{"description":"Deploy tier"}`), `{}`, nil},
		{"values_editable_by empty kept from state", `["update"]`, def(`{"values_editable_by":""}`), def(`{"values_editable_by":"","description":"Deploy tier"}`), `{}`, nil},
		{"values_editable_by set over empty", `["update"]`, def(`{"values_editable_by":""}`), def(""), `{}`, []string{"property-changed"}},
		{"create", `["create"]`, `null`, def(""), `{}`, nil},
		{"delete", `["delete"]`, def(""), `null`, `{}`, []string{"delete"}},
		// A value_type change is planned as a replace (the engine passes
		// -replace, typeChangeReplaces): the delete clears the property's
		// values on every repository.
		{"value_type replaced", `["delete","create"]`, def(""), def(`{"value_type":"string","allowed_values":[]}`), `{}`, []string{"replace"}},
	} {
		safe, r := ClassifyStack(planOf(resourceChangeJSON(customPropertyDefAddress, "github_organization_custom_properties", c.actions, c.before, c.after, c.unknown, "")), apistep.Diff{}, nil)
		if safe != (len(c.want) == 0) || !slices.Equal(r, c.want) {
			t.Errorf("%s: %v %q, want %q", c.name, safe, r, c.want)
		}
	}
}

// A repository's custom property value decides which org rulesets select it
// and which repo_property_<name> OIDC claims its workflows get, so changing
// it on an existing repository is property-changed: a value update, or a
// value created for a repository the plan does not create (a defaults.yaml
// value reaching every repository counts). Setting a value on a repository
// the plan creates, and importing a value unchanged, are safe; a delete is
// delete.
func TestClassify_PropertyValueChanged(t *testing.T) {
	const addr = `module.repository.github_repository_custom_property.this[\"tier\"]` // JSON-escaped
	val := func(v string) string {
		return `{"repository":"demo","property_name":"tier","property_type":"single_select","property_value":["` + v + `"]}`
	}
	newRepo := resourceChangeJSON(repositoryAddress, "github_repository", `["create"]`, `null`, `{"name":"demo","archived":false,"visibility":"private"}`, `{}`, "")
	for _, c := range []struct {
		name    string
		changes []string
		want    []string
	}{
		{"update", []string{resourceChangeJSON(addr, "github_repository_custom_property", `["update"]`, val("production"), val("internal"), `{}`, "")}, []string{"property-changed"}},
		{"create on an existing repository", []string{resourceChangeJSON(addr, "github_repository_custom_property", `["create"]`, `null`, val("production"), `{}`, "")}, []string{"property-changed"}},
		{"create with the repository", []string{newRepo, resourceChangeJSON(addr, "github_repository_custom_property", `["create"]`, `null`, val("production"), `{}`, "")}, nil},
		{"import unchanged", []string{resourceChangeJSON(addr, "github_repository_custom_property", `["no-op"]`, val("production"), val("production"), `{}`, `{"id":"acme-org:demo:tier"}`)}, nil},
		{"delete", []string{resourceChangeJSON(addr, "github_repository_custom_property", `["delete"]`, val("production"), `null`, `{}`, "")}, []string{"delete"}},
	} {
		safe, r := ClassifyStack(planOf(c.changes...), apistep.Diff{}, nil)
		if safe != (len(c.want) == 0) || !slices.Equal(r, c.want) {
			t.Errorf("%s: %v %q, want %q", c.name, safe, r, c.want)
		}
	}
}

// Clearing a custom property value (the API step's clears) removes data
// from a repository: unsafe, property-cleared. It is a change for self too.
func TestClassify_PropertyCleared(t *testing.T) {
	d := apistep.Diff{Repo: "demo", Changes: []apistep.Change{},
		ClearProperties: []apistep.PropertyClear{{Name: "team", Live: []string{"infra"}}}}
	safe, r := ClassifyStack([]byte(`{"resource_changes":[]}`), d, nil)
	assertClass(t, safe, r, "property-cleared")
	safe, r = ClassifyStack([]byte(`{"resource_changes":[]}`), d, []string{"demo"})
	assertClass(t, safe, r, "property-cleared", "self")
}

const (
	oidcSubjectType    = "github_actions_organization_oidc_subject_claim_customization_template"
	oidcSubjectAddress = "module.organization." + oidcSubjectType + ".this[0]"
)

// The OIDC claims cloud trust policies match on: removing a property from
// the inclusion list (the org API step's deletes) and any create, update or
// delete of the subject template are unsafe(oidc-claims-changed) (a create
// replaces GitHub's default sub for every repository); adding a property
// and importing the template unchanged are safe.
func TestClassify_OIDCClaimsChanged(t *testing.T) {
	empty := []byte(`{"resource_changes":[]}`)
	org := func(add, del []string) apistep.Diff {
		return apistep.Diff{Changes: []apistep.Change{}, OIDCCustomProperties: &apistep.OIDCInclusion{Add: add, Delete: del}}
	}
	safe, r := ClassifyStack(empty, org([]string{"tier"}, nil), nil)
	assertClass(t, safe, r)
	safe, r = ClassifyStack(empty, org(nil, []string{"legacy"}), nil)
	assertClass(t, safe, r, "oidc-claims-changed")
	safe, r = ClassifyStack(empty, org([]string{"tier"}, []string{"legacy"}), nil)
	assertClass(t, safe, r, "oidc-claims-changed")

	keys := func(k ...string) string {
		b, _ := json.Marshal(map[string]any{"include_claim_keys": k})
		return string(b)
	}
	for _, c := range []struct {
		name, actions, before, after string
		importing                    string
		want                         []string
	}{
		{"create", `["create"]`, "null", keys("repo", "context"), "", []string{"oidc-claims-changed"}},
		{"import unchanged", `["no-op"]`, keys("repo"), keys("repo"), `{"id":"acme-org"}`, nil},
		{"update", `["update"]`, keys("repo", "context"), keys("repo", "repo_property_tier"), "", []string{"oidc-claims-changed"}},
		{"reorder", `["update"]`, keys("repo", "context"), keys("context", "repo"), "", []string{"oidc-claims-changed"}},
		{"import and update", `["update"]`, keys("repo"), keys("repo", "context"), `{"id":"acme-org"}`, []string{"oidc-claims-changed"}},
		{"delete", `["delete"]`, keys("repo"), "null", "", []string{"delete", "oidc-claims-changed"}},
		// oidc.subject_claims removed: the stack root forgets the template,
		// and GitHub keeps it.
		{"forget", `["forget"]`, keys("repo"), "null", "", []string{"forget"}},
	} {
		safe, r := ClassifyStack(planOf(resourceChangeJSON(oidcSubjectAddress, oidcSubjectType, c.actions, c.before, c.after, `{}`, c.importing)), apistep.Diff{}, nil)
		if safe != (len(c.want) == 0) || !slices.Equal(r, c.want) {
			t.Errorf("%s: %v %q, want %q", c.name, safe, r, c.want)
		}
	}
}

// classifyStack judges a ruleset in hiddenBypass (bypass actors GitHub did
// not return: before has none, after has some) without its bypass actors,
// and never calls it safe: ruleset-weakened when the rest loosens, else
// ruleset-bypass-unreadable. A bypass list that was read (a before with
// actors), an unknown after bypass_actors, and an address not in
// hiddenBypass are compared as usual.
func TestClassify_HiddenBypass(t *testing.T) {
	type m = map[string]any
	const weak, held, narrowed = ReasonRulesetWeakened, ReasonRulesetBypassUnreadable, ReasonRulesetNarrowed
	hidden := []string{repoRulesetAddr}
	fixture := func(name string, f func(b, a map[string]any)) func(t *testing.T) map[string]any {
		return func(t *testing.T) map[string]any { return planFixtureChange(t, name, f) }
	}
	tightened := fixture("bypass_hidden_tightened.json", nil)
	orgTightened := func(extraBefore, extraAfter m) func(t *testing.T) map[string]any {
		return func(t *testing.T) map[string]any {
			b, a := m{"rules": []any{m{"creation": false}}}, m{"rules": []any{m{"creation": true}}}
			for k, v := range extraBefore {
				b[k] = v
			}
			for k, v := range extraAfter {
				a[k] = v
			}
			return rulesetChange(orgRulesetAddr, "github_organization_ruleset", []string{"update"}, b, a, nil)
		}
	}
	sel := func(include ...any) m {
		return m{"conditions": []any{m{"repository_name": []any{m{"include": include, "exclude": []any{}, "protected": false}}}}}
	}
	for _, c := range []struct {
		name   string
		change func(t *testing.T) map[string]any
		hidden []string
		want   []string
	}{
		{"tightened, hidden", tightened, hidden, []string{held}},
		{"tightened, not hidden", tightened, nil, []string{weak}},
		{"tightened, another address hidden", tightened, []string{orgRulesetAddr}, []string{weak}},
		{"renamed, hidden", fixture("bypass_hidden_unchanged.json", func(b, _ map[string]any) { b["name"] = "old" }), hidden, []string{held}},
		{"loosened, hidden", fixture("bypass_hidden_tightened.json", func(b, a map[string]any) { approvals(b, 1); approvals(a, 0) }), hidden, []string{weak}},
		{"rule turned off, hidden", fixture("bypass_hidden_tightened.json", func(_, a map[string]any) {
			a["rules"].([]any)[0].(map[string]any)["deletion"] = false
		}), hidden, []string{weak}},
		{"enforcement lowered, hidden", fixture("bypass_hidden_tightened.json", func(_, a map[string]any) { a["enforcement"] = "evaluate" }), hidden, []string{weak}},
		// Inactive before or after: neither a visible nor a hidden bypass
		// change is judged (as today for a visible one).
		{"disabled, hidden", fixture("bypass_hidden_tightened.json", func(b, a map[string]any) {
			b["enforcement"], a["enforcement"] = "disabled", "disabled"
		}), hidden, nil},
		// A before with bypass actors was read: the widening is compared.
		{"visible bypass widened, hidden", fixture("bypass_hidden_tightened.json", func(b, a map[string]any) {
			b["bypass_actors"] = a["bypass_actors"].([]any)[:1]
		}), hidden, []string{weak}},
		{"bypass unknown, hidden", func(t *testing.T) map[string]any {
			ch := tightened(t)
			ch["change"].(map[string]any)["after_unknown"] = m{"bypass_actors": true}
			return ch
		}, hidden, []string{weak}},
		{"org ruleset tightened, hidden", orgTightened(nil, nil), []string{orgRulesetAddr}, []string{held}},
		{"org ruleset tightened, not hidden", orgTightened(nil, nil), nil, []string{weak}},
		{"org ruleset narrowed, hidden", orgTightened(sel("a", "b"), sel("a")), []string{orgRulesetAddr}, []string{narrowed, held}},
	} {
		t.Run(c.name, func(t *testing.T) {
			safe, reasons := classifyStack([]byte(planDoc(t, []string{}, c.change(t))), apistep.Diff{Repo: "demo"}, nil, c.hidden)
			if safe != (len(c.want) == 0) || !slices.Equal(reasons, c.want) {
				t.Fatalf("safe %v reasons %q, want %q", safe, reasons, c.want)
			}
		})
	}
	// ClassifyStack hides nothing: the provider plan stays ruleset-weakened.
	if safe, reasons := ClassifyStack([]byte(planDoc(t, []string{}, tightened(t))), apistep.Diff{Repo: "demo"}, nil); safe || !slices.Equal(reasons, []string{weak}) {
		t.Fatalf("ClassifyStack: safe %v reasons %q", safe, reasons)
	}
}
