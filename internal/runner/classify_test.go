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
		`{"address":"module.organization.github_membership.this[\"u\"]","mode":"managed","type":"github_membership","name":"this","change":{"actions":["update"],"before":{"role":"member"},"after":{"role":"admin"}}}`)
	js := `{"resource_changes":[` + strings.Join(parts, ",") + `]}`
	d := apistep.Diff{Repo: "cfg", Changes: []apistep.Change{{Key: apistep.KeyCodeScanningDefaultSetup, Live: "configured", Want: "not-configured"}}}
	safe, r := ClassifyStack([]byte(js), d, []string{"cfg"})
	assertClass(t, safe, r, "delete", "replace", "forget", "labels-shrink", "ruleset-weakened", "protection-weakened", "archive",
		"visibility", "collaborator-removed", "permission-raised", "community-loosened", "self")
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
