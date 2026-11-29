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
	js := `{"resource_changes":[` + strings.Join(parts, ",") + `]}`
	d := apistep.Diff{Repo: "cfg", Changes: []apistep.Change{{Key: apistep.KeyCodeScanningDefaultSetup, Live: "configured", Want: "not-configured"}}}
	safe, r := ClassifyStack([]byte(js), d, []string{"cfg"})
	assertClass(t, safe, r, "delete", "replace", "forget", "labels-shrink", "ruleset-weakened", "archive",
		"visibility", "collaborator-removed", "community-loosened", "self")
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
