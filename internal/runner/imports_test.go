package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
)

// graphQLEmpty answers both GraphQL queries the import walk sends (branch
// protection rules of a repository, members of a team) with no nodes.
const graphQLEmpty = `{"data":{"repository":{"branchProtectionRules":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}},"organization":{"team":{"members":{"pageInfo":{"hasNextPage":false,"endCursor":""},"edges":[]}}}}}`

// liveRepo serves owner/repo as an existing repository with an empty list
// for every section endpoint imports.Repo reads. The repository carries
// allow_squash_merge, as GitHub sends it to a token with Contents read and
// write (Preflight refuses a repository without it).
func liveRepo(e *env, owner, repo string) {
	b := "/repos/" + owner + "/" + repo
	e.gh.routes[b] = `{"name":"` + repo + `","full_name":"` + owner + "/" + repo + `","owner":{"login":"` + owner + `"},"allow_squash_merge":true}`
	e.gh.routes[b+"/rulesets"] = `[]`
	e.gh.routes[b+"/keys"] = `[]`
	e.gh.routes[b+"/actions/variables"] = `{"total_count":0,"variables":[]}`
	e.gh.routes[b+"/environments"] = `{"total_count":0,"environments":[]}`
	e.gh.routes[b+"/labels"] = `[]`
	e.gh.routes[b+"/properties/values"] = `[]` // read for an org repository only
	e.gh.routes["/graphql"] = graphQLEmpty
}

// singletons is the import map of an existing repository with no keyed
// objects.
// singletons is the import map of a live repository liveRepo serves: not
// archived (so vulnerability_alerts is imported) and without a Pages site.
func singletons(repo string) imports.Map {
	m := imports.Map{}
	for _, k := range []string{"repository", "branch_default", "collaborators", "dependabot_security_updates", "actions_permissions", "workflow_permissions", "vulnerability_alerts"} {
		m[k] = repo
	}
	return m
}

func writtenMap(t *testing.T, m imports.Map) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), "m.json")
	if err := imports.Write(p, m); err != nil {
		t.Fatal(err)
	}
	return mustRead(t, p)
}

// planCall is the plan call of the stack whose TF_DATA_DIR ends in dd.
func planCalls(t *testing.T, e *env) []call {
	t.Helper()
	var out []call
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "plan" {
			out = append(out, c)
		}
	}
	return out
}

// varValue is the value of `-var <name>=<value>` in argv.
func varValue(args []string, name string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-var" {
			if v, ok := strings.CutPrefix(args[i+1], name+"="); ok {
				return v, true
			}
		}
	}
	return "", false
}

func TestPlan_ResolvesImportsBeforeInit(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	seq := readSeq(t, e.tfLog)
	firstInit, lastGH := -1, -1
	for i, l := range seq {
		if strings.HasPrefix(l, "TF init") && firstInit < 0 {
			firstInit = i
		}
		if strings.HasPrefix(l, "GH /repos/jdoe/a") {
			lastGH = i
		}
	}
	if lastGH < 0 || firstInit < 0 || lastGH > firstInit {
		t.Fatalf("GitHub reads must all come before the first init: %q", seq)
	}
	pc := planCalls(t, e)
	if len(pc) != 1 {
		t.Fatalf("plan calls %d", len(pc))
	}
	want := filepath.Join(cfg.Dir, ".plans", "imports", "repos", "a.json")
	if got, ok := varValue(pc[0].args, "imports_file"); !ok || got != want {
		t.Errorf("plan -var imports_file=%q, want %q", got, want)
	}
	if pc[0].env["IMPORTS_EXISTS"] != "1" {
		t.Errorf("imports file did not exist at plan time: %v", pc[0].env)
	}
	if got, w := mustRead(t, want), writtenMap(t, singletons("a")); string(got) != string(w) {
		t.Errorf("imports file\n%s\nwant\n%s", got, w)
	}
	if ImportsFile(RepoStack("a")) != filepath.Join(".plans", "imports", "repos", "a.json") || ImportsFile(OrgStack()) != filepath.Join(".plans", "imports", "org.json") {
		t.Errorf("ImportsFile = %q, %q", ImportsFile(RepoStack("a")), ImportsFile(OrgStack()))
	}
}

// countClients replaces newClient with a wrapper that counts its calls.
func countClients(t *testing.T) *int {
	t.Helper()
	n := new(int)
	old := newClient
	newClient = func(opts ...ghapi.Option) (*ghapi.Client, error) {
		*n++
		return ghapi.NewFromEnv(opts...)
	}
	t.Cleanup(func() { newClient = old })
	return n
}

func TestPlanAll_ResolvesImportsPerStack(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	e.gh.routes["/orgs/acme-org/teams"] = `[{"id":7001,"slug":"Core","name":"Core"}]`
	e.gh.routes["/orgs/acme-org/actions/runner-groups"] = `{"total_count":2,"runner_groups":[{"id":1,"name":"Default","default":true},{"id":11,"name":"CI"}]}`
	files := orgFiles(nil)
	for _, r := range []string{"a", "b", "c"} {
		liveRepo(e, "acme-org", r)
		files["repos/"+r+".yaml"] = "@repo description: " + r + "\n"
	}
	cfg := tree(t, "org", "", files)
	n := countClients(t)
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if *n != 1 {
		t.Errorf("PlanAll built %d GitHub clients, want 1 shared by preflight and every job", *n)
	}
	got := map[string]bool{}
	for _, c := range planCalls(t, e) {
		f, ok := varValue(c.args, "imports_file")
		if !ok || c.env["IMPORTS_EXISTS"] != "1" {
			t.Errorf("plan call without an existing imports file: %q %v", c.args, c.env)
		}
		got[f] = true
	}
	for _, s := range []Stack{RepoStack("a"), RepoStack("b"), RepoStack("c"), OrgStack()} {
		if !got[filepath.Join(cfg.Dir, ImportsFile(s))] {
			t.Errorf("no plan call with the imports file of %s: %v", StackName(s), got)
		}
	}
	if len(got) != 4 {
		t.Errorf("imports files %v, want 4 distinct", got)
	}
	// Each file holds the live objects, not just {}: every repo exists, and
	// the org has members, a team and a runner group (orgRoutes).
	for _, r := range []string{"a", "b", "c"} {
		if f, w := mustRead(t, filepath.Join(cfg.Dir, ImportsFile(RepoStack(r)))), writtenMap(t, singletons(r)); string(f) != string(w) {
			t.Errorf("repos/%s imports file\n%s\nwant\n%s", r, f, w)
		}
	}
	wantOrg := imports.Map{
		"settings":            "1000001",
		"actions_permissions": "acme-org",
		"memberships":         map[string]any{"Admin1": "acme-org:Admin1", "jdoe": "acme-org:jdoe"},
		"teams":               map[string]any{"Core": "7001"},
		"runner_groups":       map[string]any{"CI": "11"},
		"custom_properties":   map[string]any{"tier": "tier"},
	}
	if f, w := mustRead(t, filepath.Join(cfg.Dir, ImportsFile(OrgStack()))), writtenMap(t, wantOrg); string(f) != string(w) {
		t.Errorf("org imports file\n%s\nwant\n%s", f, w)
	}

	for name, run := range map[string]func() error{
		"Plan":    func() error { _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); return err },
		"Refresh": func() error { _, err := Refresh(cfg, RepoStack("a"), DefaultOptions()); return err },
	} {
		*n = 0
		if err := run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if *n != 1 {
			t.Errorf("%s built %d GitHub clients, want 1", name, *n)
		}
	}
}

func hasTF(seq []string, sub string) bool {
	return slices.ContainsFunc(seq, func(l string) bool { return l == "TF "+sub || strings.HasPrefix(l, "TF "+sub+" ") })
}

func TestPlan_ImportErrorFailsStack(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	e.gh.fail["/repos/jdoe/a/rulesets"] = ghFail{Status: 403, Body: `{"message":"Resource not accessible by integration"}`}
	cfg := userTree(t, "a")
	_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "imports:") || !strings.Contains(err.Error(), "rulesets") {
		t.Fatalf("err = %v, want an imports error naming rulesets", err)
	}
	if seq := readSeq(t, e.tfLog); hasTF(seq, "init") || hasTF(seq, "plan") {
		t.Errorf("terraform ran after a failed resolution: %q", seq)
	}
}

func TestPlanAll_ImportErrorFailsOnlyThatStack(t *testing.T) {
	e := setup(t)
	for _, r := range []string{"a", "b", "c"} {
		liveRepo(e, "jdoe", r)
	}
	e.gh.fail["/repos/jdoe/b/rulesets"] = ghFail{Status: 403, Body: `{"message":"Resource not accessible by integration"}`}
	cfg := userTree(t, "a", "b", "c")
	res, err := PlanAll(cfg, 2, DefaultOptions())
	if err == nil {
		t.Fatal("PlanAll succeeded with a failed resolution")
	}
	sum := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile)))
	if !strings.Contains(sum, "repos/b: error: repos/b: imports: ") {
		t.Errorf("summary.txt:\n%s", sum)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, PlanFile(RepoStack("b")))); !os.IsNotExist(err) {
		t.Errorf("repos/b has a plan file: %v", err)
	}
	for _, r := range []string{"a", "c"} {
		if _, ok := res[RepoStack(r)]; !ok {
			t.Errorf("repos/%s not planned", r)
		}
		if _, err := os.Stat(filepath.Join(cfg.Dir, PlanFile(RepoStack(r)))); err != nil {
			t.Errorf("repos/%s plan file: %v", r, err)
		}
	}
}

func TestPlan_RenamedRepoFailsStack(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "b")
	e.gh.redirect["/repos/jdoe/a"] = "/repos/jdoe/b"
	cfg := userTree(t, "a")
	_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "resolves to jdoe/b") {
		t.Fatalf("err = %v, want 'resolves to jdoe/b'", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, ImportsFile(RepoStack("a")))); !os.IsNotExist(err) {
		t.Errorf("imports file written for a renamed repo: %v", err)
	}
	if seq := readSeq(t, e.tfLog); hasTF(seq, "init") {
		t.Errorf("terraform init ran: %q", seq)
	}
}

// Every exact-match section (rulesets, deploy_keys, environments) refuses a
// YAML key that differs from a live one only in case, before Terraform runs.
func TestPlan_CaseVariantFailsStack(t *testing.T) {
	for _, tc := range []struct {
		section, yaml, want string
		routes              map[string]string
	}{
		{"environments", "environments:\n  prod: {}\n", "environments 'prod' differs only in case from live 'Prod'",
			map[string]string{"/repos/jdoe/a/environments": `{"total_count":1,"environments":[{"name":"Prod"}]}`}},
		{"rulesets", "rulesets:\n  main: {}\n", "rulesets 'main' differs only in case from live 'Main'",
			map[string]string{
				"/repos/jdoe/a/rulesets":     `[{"id":303,"name":"Main","source_type":"Repository"}]`,
				"/repos/jdoe/a/rulesets/303": `{"id":303,"name":"Main","target":"branch","source_type":"Repository"}`,
			}},
		{"deploy_keys", "deploy_keys:\n  bot: {key: \"ssh-ed25519 AAAA\"}\n", "deploy_keys 'bot' differs only in case from live 'Bot'",
			map[string]string{"/repos/jdoe/a/keys": `[{"id":404,"title":"Bot","key":"ssh-ed25519 AAAA","read_only":true}]`}},
	} {
		t.Run(tc.section, func(t *testing.T) {
			e := setup(t)
			liveRepo(e, "jdoe", "a")
			for p, b := range tc.routes {
				e.gh.routes[p] = b
			}
			cfg := tree(t, "user", "", map[string]string{"repos/a.yaml": "@repo " + tc.yaml})
			_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
			want := "repos/a: imports: " + tc.want + "; use the live spelling"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
			if n := strings.Count(err.Error(), "repos/a: "); n != 1 {
				t.Errorf("stack prefix occurs %d times: %v", n, err)
			}
			if seq := readSeq(t, e.tfLog); hasTF(seq, "init") {
				t.Errorf("terraform init ran: %q", seq)
			}
		})
	}
}

func TestPlan_RepoNotFoundPlansWithEmptyMap(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := string(mustRead(t, filepath.Join(cfg.Dir, ImportsFile(RepoStack("a"))))); got != "{}\n" {
		t.Errorf("imports file %q, want {}\\n", got)
	}
	if n := countSub(t, e, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}
}

// stateWith is a repo stack state holding one instance of a
// module.repository resource.
func stateWith(typ, indexKey, attrs string) string {
	return `{"version":4,"terraform_version":"1.17.2","serial":5,"lineage":"lin-r","outputs":{},"resources":[` +
		`{"mode":"managed","type":"github_repository","name":"this","module":"module.repository","instances":[{"attributes":{"name":"a","repo_id":4242}}]},` +
		`{"mode":"managed","type":"` + typ + `","name":"this","module":"module.repository","instances":[{"index_key":"` + indexKey + `","attributes":` + attrs + `}]}]}`
}

func liveRuleset(e *env, id string) {
	e.gh.routes["/repos/jdoe/a/rulesets"] = `[{"id":` + id + `,"name":"main","source_type":"Repository"}]`
	e.gh.routes["/repos/jdoe/a/rulesets/"+id] = `{"id":` + id + `,"name":"main","target":"branch","source_type":"Repository"}`
}

func TestPlan_RecreatedRulesetFailsWithRefreshHint(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	liveRuleset(e, "202")
	e.seed(t, "github/jdoe/repos/a.tfstate", stateWith("github_repository_ruleset", "main", `{"ruleset_id":101,"name":"main"}`))
	cfg := userTree(t, "a")
	_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
	var re *RecreatedError
	if !errors.As(err, &re) {
		t.Fatalf("err %T %v, want a RecreatedError", err, err)
	}
	want := "rulesets[main] was recreated on GitHub (state 101, live 202); run: task refresh -- --repo a, then (owner go) task apply -- --repo a"
	if re.Error() != want {
		t.Errorf("error\n %q\nwant\n %q", re.Error(), want)
	}
	if countSub(t, e, "plan") != 0 {
		t.Error("terraform plan ran for a recreated object")
	}
}

func TestPlan_RecreatedDeployKeyFailsWithRefreshHint(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	e.gh.routes["/repos/jdoe/a/keys"] = `[{"id":6,"title":"bot","key":"ssh-ed25519 AAAA","read_only":true}]`
	e.seed(t, "github/jdoe/repos/a.tfstate", stateWith("github_repository_deploy_key", "bot", `{"id":"a:5","title":"bot"}`))
	cfg := userTree(t, "a")
	_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
	var re *RecreatedError
	if !errors.As(err, &re) {
		t.Fatalf("err %T %v, want a RecreatedError", err, err)
	}
	if re.Section != "deploy_keys" || re.Key != "bot" || re.StateID != "a:5" || re.LiveID != "a:6" {
		t.Errorf("RecreatedError %+v", re)
	}
	if countSub(t, e, "plan") != 0 {
		t.Error("terraform plan ran for a recreated object")
	}
}

// A repo renamed on GitHub and moved with `task rename --from a --to b`
// keeps deploy key ID a:5 in state (the provider's Read parses the repo
// from the ID and the GET follows GitHub's redirect), while the import map
// for b says b:5. The key was not recreated: only the number is compared.
func TestPlan_RenamedRepoDeployKeyIsNotRecreated(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "b")
	e.gh.routes["/repos/jdoe/b/keys"] = `[{"id":5,"title":"bot","key":"ssh-ed25519 AAAA","read_only":true}]`
	e.seed(t, "github/jdoe/repos/b.tfstate", stateWith("github_repository_deploy_key", "bot", `{"id":"a:5","title":"bot"}`))
	cfg := userTree(t, "b")
	if _, err := Plan(cfg, RepoStack("b"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if countSub(t, e, "plan") != 1 {
		t.Error("plan did not run")
	}
}

func TestPlan_SameIDsPass(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	liveRuleset(e, "101")
	e.seed(t, "github/jdoe/repos/a.tfstate", stateWith("github_repository_ruleset", "main", `{"ruleset_id":101,"name":"main"}`))
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if countSub(t, e, "plan") != 1 {
		t.Error("plan did not run")
	}
}

// repoState is a repo stack state holding module.repository's
// github_repository.this and, when withUpdates, its
// github_repository_dependabot_security_updates.this[0].
func repoState(withUpdates bool) string {
	res := `{"mode":"managed","type":"github_repository","name":"this","module":"module.repository","instances":[{"attributes":{"name":"a","repo_id":4242}}]}`
	if withUpdates {
		res += `,{"mode":"managed","type":"github_repository_dependabot_security_updates","name":"this","module":"module.repository","instances":[{"index_key":0,"attributes":{"id":"a","repository":"a","enabled":false}}]}`
	}
	return `{"version":4,"terraform_version":"1.13.9","serial":3,"lineage":"lin-r","outputs":{},"resources":[` + res + `]}`
}

// A repository created while vulnerability alerts and security updates
// were both off has no github_repository_dependabot_security_updates in its
// state (terraform/modules/repository/security.tf). The plan after the
// create must not import it: the import map written for the plan leaves it
// out, so the module keeps it unmanaged and the plan stays "No changes.".
func TestPlan_SecurityUpdatesNotInStateNotImported(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	e.seed(t, "github/jdoe/repos/a.tfstate", repoState(false))
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	want := singletons("a")
	delete(want, "dependabot_security_updates")
	if got, w := mustRead(t, filepath.Join(cfg.Dir, ImportsFile(RepoStack("a")))), writtenMap(t, want); string(got) != string(w) {
		t.Errorf("imports file\n%s\nwant\n%s", got, w)
	}
	if n := countSub(t, e, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}
}

// A state that holds the resource (every repository applied before v0.4.3,
// or one with alerts or security updates on) keeps its import entry, so the
// module keeps the resource: no destroy, no change.
func TestPlan_SecurityUpdatesInStateKeepImport(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	e.seed(t, "github/jdoe/repos/a.tfstate", repoState(true))
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got, w := mustRead(t, filepath.Join(cfg.Dir, ImportsFile(RepoStack("a")))), writtenMap(t, singletons("a")); string(got) != string(w) {
		t.Errorf("imports file\n%s\nwant\n%s", got, w)
	}
}

func TestPlan_RetriesStatePullOnS3SlowDown(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	liveRuleset(e, "101")
	e.seed(t, "github/jdoe/repos/a.tfstate", stateWith("github_repository_ruleset", "main", `{"ruleset_id":101,"name":"main"}`))
	script(t, e, "state", 1, "", lineS3SlowDown, 1)
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if n := countSub(t, e, "state"); n != 2 {
		t.Errorf("state calls %d, want 2", n)
	}
	if n := countSub(t, e, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}
}

func TestRefresh_PlansRefreshOnly(t *testing.T) {
	e := setup(t)
	liveRepo(e, "jdoe", "a")
	cfg := userTree(t, "a")
	sum := filepath.Join(cfg.Dir, SummaryFile)
	if err := os.MkdirAll(filepath.Dir(sum), 0o755); err != nil {
		t.Fatal(err)
	}
	before := "repos/a: error: repos/a: rulesets[main] was recreated on GitHub\n# retries: 0, waited: 0s\n"
	if err := os.WriteFile(sum, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	js := filepath.Join(e.tmp, "drift.json")
	if err := os.WriteFile(js, []byte(`{"format_version":"1.2","resource_drift":[{"address":"x"},{"address":"y"}],"resource_changes":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_TF_SHOW_JSON", js)
	res, err := Refresh(cfg, RepoStack("a"), DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	pc := planCalls(t, e)
	if len(pc) != 1 {
		t.Fatalf("plan calls %d", len(pc))
	}
	args := pc[0].args
	if !slices.Contains(args, "-refresh-only") || !slices.Contains(args, "-out="+filepath.Join(cfg.Dir, PlanFile(RepoStack("a")))) {
		t.Errorf("refresh argv %q", args)
	}
	if f, ok := varValue(args, "imports_file"); !ok || f != filepath.Join(cfg.Dir, ImportsFile(RepoStack("a"))) {
		t.Errorf("refresh imports_file %q", f)
	}
	if got := string(mustRead(t, sum)); got != before {
		t.Errorf("summary.txt changed:\n%s", got)
	}
	if res.Summary != "Refresh-only: 2 changed outside OpenTofu" {
		t.Errorf("Summary %q", res.Summary)
	}
	if countSub(t, e, "state") != 0 {
		t.Error("refresh ran the recreated-object guard")
	}
}

// GitHub compares custom property names case-insensitively (verified
// against the GitHub REST API on 2026-12-05), but provider v6.13.0 matches
// a repository's value by the exact name and its property_name is ForceNew:
// a YAML name that differs from the live one only in case is refused before
// Terraform runs, for a definition (org stack) and for a value (repo stack).
func TestPlan_CustomPropertyCaseVariantFailsStack(t *testing.T) {
	t.Run("definition", func(t *testing.T) {
		e := setup(t)
		orgRoutes(e)
		e.gh.routes["/orgs/acme-org/properties/schema"] = `[{"property_name":"Tier","source_type":"organization","value_type":"string"}]`
		cfg := tree(t, "org", "", orgFiles(nil))
		_, err := Plan(cfg, OrgStack(), DefaultOptions())
		want := "org: imports: custom_properties 'tier' differs only in case from live 'Tier'; use the live spelling"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
		if seq := readSeq(t, e.tfLog); hasTF(seq, "init") {
			t.Errorf("terraform init ran: %q", seq)
		}
	})
	t.Run("value", func(t *testing.T) {
		e := setup(t)
		liveRepo(e, "acme-org", "demo")
		e.gh.routes["/repos/acme-org/demo/properties/values"] = `[{"property_name":"Tier","value":"x"}]`
		cfg := tree(t, "org", "", orgFiles(map[string]string{"repos/demo.yaml": "@repo custom_properties: {tier: x}\n"}))
		_, err := Plan(cfg, RepoStack("demo"), DefaultOptions())
		want := "repos/demo: imports: custom_properties 'tier' differs only in case from live 'Tier'; use the live spelling"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
		if seq := readSeq(t, e.tfLog); hasTF(seq, "init") {
			t.Errorf("terraform init ran: %q", seq)
		}
	})
}

// GitHub refuses to change a definition's value_type (422 "Value type
// cannot be changed", verified against the GitHub REST API on 2026-12-05),
// and provider v6.13.0 plans the change in place. The org plan asks for a
// replace of every definition whose YAML value_type differs from the live
// one (-replace), and of no other.
func TestPlan_CustomPropertyTypeChangeReplaces(t *testing.T) {
	const addr = `-replace=module.organization.github_organization_custom_properties.this["tier"]`
	for name, tc := range map[string]struct {
		live string
		want bool
	}{
		"type changed":  {`[{"property_name":"tier","source_type":"organization","value_type":"single_select","allowed_values":["a"]}]`, true},
		"type the same": {`[{"property_name":"tier","source_type":"organization","value_type":"string"}]`, false},
		"not live":      {`[]`, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			orgRoutes(e)
			e.gh.routes["/orgs/acme-org/properties/schema"] = tc.live
			cfg := tree(t, "org", "", orgFiles(nil))
			if _, err := Plan(cfg, OrgStack(), DefaultOptions()); err != nil {
				t.Fatal(err)
			}
			calls := planCalls(t, e)
			if len(calls) != 1 {
				t.Fatalf("%d plan calls, want 1", len(calls))
			}
			var replaces []string
			for _, a := range calls[0].args {
				if strings.HasPrefix(a, "-replace=") {
					replaces = append(replaces, a)
				}
			}
			if got := slices.Equal(replaces, []string{addr}); got != tc.want || (!tc.want && len(replaces) > 0) {
				t.Errorf("replace args %q, want %v", replaces, tc.want)
			}
		})
	}
}

// GitHub requires org ruleset names to be unique ignoring case (verified
// against the GitHub REST API on 2026-12-05: 422 "Name must be unique"),
// and the org root matches them exactly: an org/rulesets.yaml name that
// differs from a live one only in case is refused before Terraform runs, as
// a custom property definition is.
func TestPlan_OrgRulesetCaseVariantFailsStack(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	e.gh.routes["/orgs/acme-org/rulesets"] = `[{"id":202,"name":"Prod","target":"branch","source_type":"Organization"}]`
	e.gh.routes["/orgs/acme-org/rulesets/202"] = `{"id":202,"name":"Prod","target":"branch","source_type":"Organization","conditions":{"ref_name":{"include":[],"exclude":[]},"repository_name":{"include":["~ALL"],"exclude":[]}},"rules":[]}`
	cfg := tree(t, "org", "", orgFiles(map[string]string{
		"org/rulesets.yaml": "@org-rulesets prod:\n  repositories:\n    names: {include: [\"~ALL\"]}\n",
	}))
	_, err := Plan(cfg, OrgStack(), DefaultOptions())
	want := "org: imports: rulesets 'prod' differs only in case from live 'Prod'; use the live spelling"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if seq := readSeq(t, e.tfLog); hasTF(seq, "init") {
		t.Errorf("terraform init ran: %q", seq)
	}
}

// An org ruleset deleted and re-created on GitHub under the same name (a
// new ruleset ID) fails the org plan as a repository ruleset does: the
// provider would read the state ID as gone and plan a second ruleset of
// that name.
func TestPlan_RecreatedOrgRulesetFailsWithRefreshHint(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	e.gh.routes["/orgs/acme-org/rulesets"] = `[{"id":202,"name":"prod","target":"branch","source_type":"Organization"}]`
	e.gh.routes["/orgs/acme-org/rulesets/202"] = `{"id":202,"name":"prod","target":"branch","source_type":"Organization","conditions":{"ref_name":{"include":[],"exclude":[]},"repository_name":{"include":["~ALL"],"exclude":[]}},"rules":[]}`
	e.seed(t, "github/acme-org/org.tfstate", `{"version":4,"terraform_version":"1.17.2","serial":5,"lineage":"lin-o","outputs":{},"resources":[`+
		`{"mode":"managed","type":"github_organization_ruleset","name":"this","module":"module.organization","instances":[{"index_key":"prod","attributes":{"ruleset_id":101,"name":"prod"}}]}]}`)
	cfg := tree(t, "org", "", orgFiles(map[string]string{
		"org/rulesets.yaml": "@org-rulesets prod:\n  repositories:\n    names: {include: [\"~ALL\"]}\n",
	}))
	_, err := Plan(cfg, OrgStack(), DefaultOptions())
	var re *RecreatedError
	if !errors.As(err, &re) {
		t.Fatalf("err %T %v, want a RecreatedError", err, err)
	}
	want := "rulesets[prod] was recreated on GitHub (state 101, live 202); run: task refresh -- --org, then (owner go) task apply -- --org"
	if re.Error() != want {
		t.Errorf("error\n %q\nwant\n %q", re.Error(), want)
	}
	if countSub(t, e, "plan") != 0 {
		t.Error("terraform plan ran for a recreated object")
	}
}

// A YAML org ruleset name equal, ignoring case, to a live org ruleset that
// is not in the import map (a push or enterprise-level ruleset, or one
// github-yaml cannot manage) fails the org plan before Terraform runs:
// GitHub requires names to be unique ignoring case, so the create would
// fail at apply, and the live ruleset must not be imported over.
func TestPlan_OrgRulesetNameOfUnmanagedLiveFailsStack(t *testing.T) {
	names := `"conditions":{"ref_name":{"include":[],"exclude":[]},"repository_name":{"include":["~ALL"],"exclude":[]}}`
	for _, c := range []struct{ yamlName, want string }{
		{"push-guard", "rulesets 'push-guard': a live org ruleset 'Push-Guard' exists that github-yaml does not manage (a push ruleset); rename this one or remove that one on GitHub"},
		{"ent", "rulesets 'ent': a live org ruleset 'ent' exists that github-yaml does not manage (an enterprise-level ruleset); rename this one or remove that one on GitHub"},
		{"MQ", "rulesets 'MQ': a live org ruleset 'mq' exists that github-yaml does not manage (merge_queue: provider v6.13.0 cannot keep it); rename this one or remove that one on GitHub"},
	} {
		t.Run(c.yamlName, func(t *testing.T) {
			e := setup(t)
			orgRoutes(e)
			e.gh.routes["/orgs/acme-org/rulesets"] = `[{"id":301,"name":"Push-Guard","target":"push","source_type":"Organization"},` +
				`{"id":302,"name":"ent","target":"branch","source_type":"Enterprise"},{"id":303,"name":"mq","target":"branch","source_type":"Organization"}]`
			e.gh.routes["/orgs/acme-org/rulesets/303"] = `{"id":303,"name":"mq","target":"branch","source_type":"Organization",` + names + `,"rules":[{"type":"merge_queue","parameters":{}}]}`
			cfg := tree(t, "org", "", orgFiles(map[string]string{
				"org/rulesets.yaml": "@org-rulesets " + c.yamlName + ":\n  repositories:\n    names: {include: [\"~ALL\"]}\n",
			}))
			_, err := Plan(cfg, OrgStack(), DefaultOptions())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if seq := readSeq(t, e.tfLog); hasTF(seq, "init") {
				t.Errorf("terraform init ran: %q", seq)
			}
		})
	}
}

// org/rulesets.yaml belongs to the org stack: a repo stack's import
// resolution never reads it (a file it cannot read does not fail the repo
// stack).
func TestResolveImports_RepoStackIgnoresOrgRulesets(t *testing.T) {
	e := setup(t)
	dir := t.TempDir()
	// A directory where the file should be: reading it fails.
	if err := os.MkdirAll(filepath.Join(dir, "org", "rulesets.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "repos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "repos", "demo.yaml"), []byte("description: d\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	eng := &engine{cfg: config.Config{Owner: "acme-org", Kind: "org"}, dir: dir, gh: testClient(e)}
	if _, _, _, err := eng.resolveImports(RepoStack("demo")); err != nil {
		t.Fatalf("repo stack: %v", err)
	}
	if _, _, _, err := eng.resolveImports(OrgStack()); err == nil || !strings.Contains(err.Error(), "rulesets.yaml") {
		t.Errorf("org stack: err = %v, want the read error", err)
	}
}
