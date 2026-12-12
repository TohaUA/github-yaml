package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/config"
)

// orgFiles is a valid org config whose YAML matches orgRoutes.
func orgFiles(extra map[string]string) map[string]string {
	f := map[string]string{
		"org/org.yaml":               "@org protected_admins: [admin1]\n",
		"org/members.yaml":           "@members admin1: admin\njdoe: member\n",
		"org/teams.yaml":             "@teams core:\n  name: Core\n",
		"org/runner-groups.yaml":     "@runner-groups ci:\n  visibility: all\n",
		"org/custom-properties.yaml": "@custom-properties tier:\n  value_type: string\n",
	}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

func orgRoutes(e *env) {
	e.gh.routes["/orgs/acme-org/members"] = `[{"login":"Admin1"},{"login":"jdoe"}]`
	e.gh.routes["/orgs/acme-org/teams"] = `[{"slug":"Core","name":"Core"}]`
	e.gh.routes["/orgs/acme-org/actions/runner-groups"] = `{"total_count":2,"runner_groups":[{"name":"Default","default":true},{"name":"CI"}]}`
	e.gh.routes["/orgs/acme-org"] = `{"login":"acme-org","id":1000001,"plan":{"name":"team","seats":10,"filled_seats":2}}`
	e.gh.routes["/orgs/acme-org/properties/schema"] = `[{"property_name":"tier","source_type":"organization","value_type":"string"},{"property_name":"cost_center","source_type":"enterprise","value_type":"string"}]`
	e.gh.routes["/graphql"] = graphQLEmpty // the org's import walk reads team members
}

func TestPlanRepoArgs(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	res, err := Plan(cfg, RepoStack("demo"), DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary != "No changes." || !res.AdoptClean {
		t.Fatalf("result %+v", res)
	}
	calls := readCalls(t, e.tfLog)
	extract := filepath.Join(e.tmp, "cache", "github-yaml", "(devel)-s3")
	chdir := "-chdir=" + filepath.Join(extract, "terraform", "root", "repo")
	planFile := filepath.Join(cfg.Dir, ".plans", "repos", "demo.tfplan")
	wantInit := []string{chdir, "init", "-input=false", "-reconfigure",
		"-backend-config=bucket=tf-state",
		"-backend-config=key=github/jdoe/repos/demo.tfstate",
		"-backend-config=region=main",
		`-backend-config=endpoints={s3="https://s3.example.test"}`,
		"-backend-config=use_path_style=true",
		"-backend-config=skip_region_validation=true",
		"-backend-config=skip_credentials_validation=true",
		"-backend-config=skip_requesting_account_id=true",
		"-backend-config=skip_metadata_api_check=true",
		"-backend-config=max_retries=10",
	}
	wantPlan := []string{chdir, "plan", "-input=false", "-lock-timeout=5m0s", "-out=" + planFile,
		"-var", "owner=jdoe", "-var", "owner_kind=user", "-var", "repo=demo", "-var", "config_dir=" + cfg.Dir,
		"-var", "imports_file=" + filepath.Join(cfg.Dir, ".plans", "imports", "repos", "demo.json")}
	var gotInit, gotPlan *call
	for i := range calls {
		switch calls[i].sub() {
		case "init":
			gotInit = &calls[i]
		case "plan":
			gotPlan = &calls[i]
		}
	}
	if gotInit == nil || !slices.Equal(gotInit.args, wantInit) {
		t.Fatalf("init argv\n got %q\nwant %q", gotInit, wantInit)
	}
	if gotPlan == nil || !slices.Equal(gotPlan.args, wantPlan) {
		t.Fatalf("plan argv\n got %q\nwant %q", gotPlan, wantPlan)
	}
	for _, c := range []*call{gotInit, gotPlan} {
		if got, want := c.env["TF_DATA_DIR"], filepath.Join(cfg.Dir, ".terraform-data", "repos", "demo"); got != want {
			t.Errorf("TF_DATA_DIR %q want %q", got, want)
		}
		if got, want := c.env["TF_PLUGIN_CACHE_DIR"], filepath.Join(e.tmp, "cache", "github-yaml", "plugins"); got != want {
			t.Errorf("TF_PLUGIN_CACHE_DIR %q want %q", got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(e.tmp, "cache", "github-yaml", "plugins")); err != nil {
		t.Errorf("plugin cache dir not created: %v", err)
	}
	if _, err := os.Stat(planFile); err != nil {
		t.Errorf("plan file: %v", err)
	}
	// show text and show -json of the same plan file
	var shows []string
	for _, c := range calls {
		if c.sub() == "show" {
			shows = append(shows, strings.Join(c.args[2:], " "))
		}
	}
	if !slices.Equal(shows, []string{"-no-color " + planFile, "-json " + planFile}) {
		t.Errorf("show calls %q", shows)
	}
}

func TestUserStackEnvHasNoAppVars(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	calls := readCalls(t, e.tfLog)
	if len(calls) == 0 {
		t.Fatal("no terraform calls")
	}
	for _, c := range calls {
		assertNoTFOverrides(t, c)
		if c.sub() == "version" {
			assertNoCredentials(t, c)
			continue
		}
		for _, k := range []string{"GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE", "GITHUB_OWNER", "GITHUB_ORGANIZATION"} {
			if v, ok := c.env[k]; ok {
				t.Errorf("%s: %s=%q leaked into a user stack", c.sub(), k, v)
			}
		}
		if c.env["GITHUB_TOKEN"] != "user-token" {
			t.Errorf("%s: GITHUB_TOKEN %q, want the user's token", c.sub(), c.env["GITHUB_TOKEN"])
		}
		if _, ok := c.env["GH_PATH"]; ok {
			t.Errorf("%s: GH_PATH set for a user stack", c.sub())
		}
	}
}

func TestOrgStackEnvHasNoUserToken(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	cfg := tree(t, "org", "", orgFiles(map[string]string{"repos/demo.yaml": "@repo description: d\n"}))
	if _, err := Plan(cfg, OrgStack(), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	calls := readCalls(t, e.tfLog)
	sawOrgPlan := false
	for _, c := range calls {
		assertNoTFOverrides(t, c)
		if c.sub() == "version" {
			assertNoCredentials(t, c)
			continue
		}
		if c.sub() == "plan" && slices.Contains(c.args, "org=acme-org") {
			sawOrgPlan = true
			if !strings.HasSuffix(c.args[0], filepath.Join("terraform", "root", "org")) {
				t.Errorf("org plan chdir %q", c.args[0])
			}
			if !slices.Contains(c.args, "config_dir="+cfg.Dir) || !slices.Contains(c.args, "-out="+filepath.Join(cfg.Dir, ".plans", "org.tfplan")) {
				t.Errorf("org plan argv %q", c.args)
			}
		}
		if c.sub() == "init" && slices.Contains(c.args, "-backend-config=key=github/acme-org/org.tfstate") &&
			c.env["TF_DATA_DIR"] != filepath.Join(cfg.Dir, ".terraform-data", "org") {
			t.Errorf("org TF_DATA_DIR %q", c.env["TF_DATA_DIR"])
		}
		for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GITHUB_OWNER", "GITHUB_ORGANIZATION"} {
			if v, ok := c.env[k]; ok {
				t.Errorf("%s: %s=%q present in an org-owned stack", c.sub(), k, v)
			}
		}
		if c.env["GH_PATH"] != "/nonexistent" {
			t.Errorf("%s: GH_PATH %q", c.sub(), c.env["GH_PATH"])
		}
		if c.env["GITHUB_APP_ID"] != "1" {
			t.Errorf("%s: App env must pass through for org stacks", c.sub())
		}
	}
	if !sawOrgPlan {
		t.Fatal("no org plan call")
	}
}

// assertNoCredentials: the version gate runs with no GitHub credentials.
// assertNoTFOverrides: TF_CLI_ARGS* and TF_WORKSPACE never reach terraform.
func assertNoTFOverrides(t *testing.T, c call) {
	t.Helper()
	for _, k := range []string{"TF_CLI_ARGS", "TF_CLI_ARGS_plan", "TF_WORKSPACE"} {
		if v, ok := c.env[k]; ok {
			t.Errorf("terraform %s: %s=%q present", c.sub(), k, v)
		}
	}
}

func assertNoCredentials(t *testing.T, c call) {
	t.Helper()
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GITHUB_OWNER", "GITHUB_ORGANIZATION", "GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE"} {
		if _, ok := c.env[k]; ok {
			t.Errorf("terraform version: %s present", k)
		}
	}
}

func TestClassify(t *testing.T) {
	base := StateOnly
	cases := []struct {
		fixture   string
		clean     bool
		offending []string
	}{
		{"import_clean.json", true, nil},
		{"has_wiki.json", false, []string{"module.repository.github_repository.this.has_wiki"}},
		{"create_delete.json", false, []string{
			`module.repository.github_actions_variable.this["OLD"] (delete)`,
			`module.repository.github_repository_deploy_key.this["ci"] (replace)`,
			`module.repository.github_repository_ruleset.this["main"] (create)`,
		}},
		{"archived.json", true, nil},
		{"vanished.json", false, []string{"module.repository.github_repository.this (create)"}},
	}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			clean, off := Classify(mustRead(t, filepath.Join("testdata", "plans", c.fixture)), base)
			if clean != c.clean || !slices.Equal(off, c.offending) {
				t.Fatalf("clean %v offending %q; want %v %q", clean, off, c.clean, c.offending)
			}
		})
	}

	t.Run("archived rule needs archived before and after", func(t *testing.T) {
		b := strings.Replace(string(mustRead(t, "testdata/plans/archived.json")), `"before": {"name": "old", "visibility": "private", "archived": true`, `"before": {"name": "old", "visibility": "private", "archived": false`, 1)
		clean, off := Classify([]byte(b), base)
		if clean || !slices.Contains(off, "module.repository.github_repository.this.allow_merge_commit") || !slices.Contains(off, "module.repository.github_repository.this.archived") {
			t.Fatalf("clean %v off %q", clean, off)
		}
	})
	t.Run("archived rule only on the repository resource", func(t *testing.T) {
		b := strings.Replace(string(mustRead(t, "testdata/plans/archived.json")), `"module.repository.github_repository.this"`, `"module.other.github_repository.this"`, 1)
		if clean, _ := Classify([]byte(b), base); clean {
			t.Fatal("archived allowlist applied outside module.repository.github_repository.this")
		}
	})
	t.Run("allowlist is the caller's", func(t *testing.T) {
		if clean, _ := Classify(mustRead(t, "testdata/plans/import_clean.json"), nil); clean {
			t.Fatal("archive_on_destroy must be offending with an empty allowlist")
		}
	})
	t.Run("after_unknown counts as differing", func(t *testing.T) {
		b := `{"resource_changes":[{"address":"github_x.y","type":"github_x","name":"y","change":{"actions":["update"],"before":{"etag":"a","id":"1"},"after":{"id":"1"},"after_unknown":{"etag":true}}}]}`
		clean, off := Classify([]byte(b), base)
		if clean || !slices.Equal(off, []string{"github_x.y.etag"}) {
			t.Fatalf("clean %v off %q", clean, off)
		}
	})
	// GitHub leaves security_and_analysis out of a private repository on a
	// plan without Advanced Security, and provider 6.13.0 reads
	// vulnerability_alerts only when it is there, so an import leaves it null
	// and the plan sets the value export read from the dedicated endpoint.
	unread := func(importing, before, after string) []byte {
		return []byte(`{"resource_changes":[{"address":"module.repository.github_repository.this","type":"github_repository","name":"this","change":{"actions":["update"],` +
			`"importing":` + importing + `,"before":{"name":"r"` + before + `},"after":{"name":"r","vulnerability_alerts":` + after + `},"after_unknown":{}}}]}`)
	}
	t.Run("unread vulnerability_alerts on import is clean", func(t *testing.T) {
		for _, c := range []struct{ before, after string }{{``, `false`}, {`,"vulnerability_alerts":null`, `false`}, {``, `true`}} {
			if clean, off := Classify(unread(`{"id":"r"}`, c.before, c.after), base); !clean {
				t.Errorf("before %q after %s: clean %v off %q", c.before, c.after, clean, off)
			}
		}
	})
	t.Run("vulnerability_alerts read and changed is offending", func(t *testing.T) {
		if clean, off := Classify(unread(`{"id":"r"}`, `,"vulnerability_alerts":false`, `true`), base); clean || !slices.Equal(off, []string{"module.repository.github_repository.this.vulnerability_alerts"}) {
			t.Fatalf("clean %v off %q", clean, off)
		}
	})
	t.Run("null vulnerability_alerts outside an import is offending", func(t *testing.T) {
		if clean, _ := Classify(unread(`null`, ``, `false`), base); clean {
			t.Fatal("an update that is not an import counted as clean")
		}
	})
	t.Run("invalid json is not clean", func(t *testing.T) {
		if clean, off := Classify([]byte("{"), base); clean || len(off) == 0 {
			t.Fatalf("clean %v off %q", clean, off)
		}
	})
}

func TestPlanReportsClassification(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/jdoe/demo/actions/runners"] = `{"total_count":0,"runners":[]}`
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo visibility: public\n"})
	t.Setenv("FAKE_TF_SHOW_JSON", filepath.Join(mustAbs(t, "testdata/plans"), "visibility.json"))
	res, err := Plan(cfg, RepoStack("demo"), DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if res.AdoptClean || !slices.Equal(res.Offending, []string{"module.repository.github_repository.this.visibility"}) {
		t.Fatalf("result %+v", res)
	}
	if !slices.Equal(res.VisibilityChanges, []string{"visibility of jdoe/demo changes from private to public"}) ||
		slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "visibility") }) {
		t.Fatalf("visibility changes %q, warnings %q", res.VisibilityChanges, res.Warnings)
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// After a successful `terraform plan`, any later failure removes the plan
// file, so apply has nothing to apply.
func TestPlanFailureAfterPlanLeavesNoPlanFile(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, envs := range map[string][2]string{
		"show text fails": {"FAKE_TF_SHOW_FAIL", "text"},
		"show json fails": {"FAKE_TF_SHOW_FAIL", "json"},
		"json unparsable": {"FAKE_TF_SHOW_JSON", bad},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
			e.seed(t, "github/jdoe/repos/demo.tfstate", stateWithRepo)
			t.Setenv(envs[0], envs[1])
			if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err == nil {
				t.Fatal("plan succeeded")
			}
			if _, err := os.Stat(filepath.Join(cfg.Dir, ".plans", "repos", "demo.tfplan")); !os.IsNotExist(err) {
				t.Fatalf("plan file left behind: %v", err)
			}
			if err := Apply(cfg, RepoStack("demo"), DefaultOptions()); err == nil || !strings.Contains(err.Error(), "run plan first") {
				t.Fatalf("apply: %v", err)
			}
			for _, c := range readCalls(t, e.tfLog) {
				if c.sub() == "apply" {
					t.Fatal("terraform apply ran")
				}
			}
		})
	}
}

// A live member in neither members.yaml nor state (the root's unmanaged
// output, not a planned delete) fails the org plan after terraform plan ran.
func TestPlanOrgFailsOnUnlistedMembers(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	e.gh.routes["/orgs/acme-org/members"] = `[{"login":"admin1"},{"login":"jdoe"},{"login":"x"}]`
	shows(t, e, map[string]string{"org.json": `{"format_version":"1.2","resource_changes":[],"planned_values":{"outputs":{"unmanaged":{"value":["memberships[x]"]}}}}`})
	cfg := tree(t, "org", "", orgFiles(nil))
	_, err := Plan(cfg, OrgStack(), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "org: live members not in org/members.yaml and not managed in state: x") {
		t.Fatalf("err %v", err)
	}
	if countSub(t, e, "plan") != 1 {
		t.Fatalf("terraform plan did not run once: %d", countSub(t, e, "plan"))
	}
	if exists(filepath.Join(cfg.Dir, ".plans", "org.tfplan")) {
		t.Fatal("org plan kept")
	}
}

// The gate execs `tofu version -json` (the fake testdata/bin/tofu, which
// prints {"terraform_version": …}, the field OpenTofu uses; spike "Version")
// and compares it with the roots' required_version floor.
func TestCheckTofuVersion_ReadsTofuJSON(t *testing.T) {
	e := setup(t)
	for v, ok := range map[string]bool{"1.12.12": false, "1.13.0": true, "1.13.9": true, "1.14.0-beta1": true, "0.15.0": false} {
		t.Setenv("FAKE_TF_VERSION", v)
		err := CheckTofuVersion()
		if (err == nil) != ok {
			t.Errorf("version %s: err %v", v, err)
		}
		if err != nil && (!strings.Contains(err.Error(), "does not satisfy") || !strings.Contains(err.Error(), ">= 1.13")) {
			t.Errorf("version %s: error does not name the constraint: %v", v, err)
		}
	}
	calls := readCalls(t, e.tfLog)
	if len(calls) == 0 {
		t.Fatal("tofu version was not run")
	}
	for _, c := range calls {
		if c.sub() != "version" {
			t.Errorf("unexpected tofu %s", c.sub())
		}
		assertNoCredentials(t, c)
	}
}

func TestPlanFailsEarlyOnOldTofu(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_TF_VERSION", "1.5.7")
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err == nil {
		t.Fatal("plan ran with tofu 1.5.7")
	}
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() != "version" {
			t.Fatalf("tofu %s ran after a failed version gate", c.sub())
		}
	}
}

func TestApplyRefusesWithoutPlan(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	err := Apply(cfg, RepoStack("demo"), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "plan") {
		t.Fatalf("err %v", err)
	}
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "apply" {
			t.Fatal("terraform apply ran without a saved plan")
		}
	}
}

func TestApplyUsesSavedPlanAndDeletesIt(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	planFile := filepath.Join(cfg.Dir, ".plans", "repos", "demo.tfplan")
	if err := Apply(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	var apply *call
	calls := readCalls(t, e.tfLog)
	for i := range calls {
		if calls[i].sub() == "apply" {
			apply = &calls[i]
		}
	}
	if apply == nil || apply.args[len(apply.args)-1] != planFile || !slices.Contains(apply.args, "-input=false") {
		t.Fatalf("apply call %+v", apply)
	}
	if apply.env["TF_DATA_DIR"] != filepath.Join(cfg.Dir, ".terraform-data", "repos", "demo") {
		t.Errorf("apply TF_DATA_DIR %q", apply.env["TF_DATA_DIR"])
	}
	if _, err := os.Stat(planFile); !os.IsNotExist(err) {
		t.Fatalf("plan file still there: %v", err)
	}
}

func TestApplyKeepsPlanOnFailure(t *testing.T) {
	setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_TF_APPLY_FAIL", "1")
	if err := Apply(cfg, RepoStack("demo"), DefaultOptions()); err == nil {
		t.Fatal("apply error swallowed")
	}
}

func TestPlanAllRunsReposThenOrg(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	conc := filepath.Join(e.tmp, "conc")
	t.Setenv("FAKE_TF_CONC_DIR", conc)
	files := orgFiles(nil)
	for _, r := range []string{"a", "b", "c", "d", "e"} {
		files["repos/"+r+".yaml"] = "@repo description: " + r + "\n"
	}
	cfg := tree(t, "org", "", files)
	res, err := PlanAll(cfg, 2, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 6 {
		t.Fatalf("results %v", res)
	}
	maxConc := 0
	for _, l := range strings.Fields(string(mustRead(t, filepath.Join(conc, "counts")))) {
		n, _ := strconv.Atoi(l)
		maxConc = max(maxConc, n)
	}
	if maxConc > 2 || maxConc < 1 {
		t.Fatalf("max concurrent plans %d, want 1..2", maxConc)
	}
	calls := readCalls(t, e.tfLog)
	firstOrg, lastRepo := -1, -1
	for i, c := range calls {
		dd := c.env["TF_DATA_DIR"]
		if strings.HasSuffix(dd, filepath.Join(".terraform-data", "org")) && firstOrg < 0 {
			firstOrg = i
		}
		if strings.Contains(dd, filepath.Join(".terraform-data", "repos")) {
			lastRepo = i
		}
	}
	if firstOrg < 0 || firstOrg < lastRepo {
		t.Fatalf("org ran at call %d, last repo call %d", firstOrg, lastRepo)
	}
	sum := withoutDigest(t, string(mustRead(t, filepath.Join(cfg.Dir, ".plans", "summary.txt"))))
	want := "repos/a: No changes.\nrepos/b: No changes.\nrepos/c: No changes.\nrepos/d: No changes.\nrepos/e: No changes.\norg: No changes.\n# retries: 0, waited: 0s\n"
	if sum != want {
		t.Fatalf("summary.txt\n%s\nwant\n%s", sum, want)
	}
}

func TestApplyAllAppliesOnlyChangedStacks(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	dir := filepath.Join(e.tmp, "shows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("stuff\nPlan: 0 to add, 1 to change, 0 to destroy.\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "org.txt"), []byte("Plan: 1 to import, 0 to add, 0 to change, 0 to destroy.\n"), 0o644)
	t.Setenv("FAKE_TF_DIR", dir)
	files := orgFiles(nil)
	for _, r := range []string{"a", "b"} {
		files["repos/"+r+".yaml"] = "@repo description: " + r + "\n"
	}
	cfg := tree(t, "org", "", files)
	if _, err := PlanAll(cfg, 4, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	var applied []string
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "apply" {
			applied = append(applied, filepath.Base(c.args[len(c.args)-1]))
		}
	}
	if !slices.Equal(applied, []string{"org.tfplan", "b.tfplan"}) {
		t.Fatalf("applied %q, want the org first, then b", applied)
	}
}

// A failed org apply stops apply-all before any repo stack: repo stacks
// reference what the org creates.
func TestApplyAllStopsWhenOrgApplyFails(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	dir := filepath.Join(e.tmp, "shows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("Plan: 0 to add, 1 to change, 0 to destroy.\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "org.txt"), []byte("Plan: 1 to add, 0 to change, 0 to destroy.\n"), 0o644)
	t.Setenv("FAKE_TF_DIR", dir)
	files := orgFiles(nil)
	for _, r := range []string{"a", "b"} {
		files["repos/"+r+".yaml"] = "@repo description: " + r + "\n"
	}
	cfg := tree(t, "org", "", files)
	if _, err := PlanAll(cfg, 4, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	script(t, e, "apply", 1, "", "Error: boom", 1)
	err := ApplyAll(cfg, DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "org: tofu apply") {
		t.Fatalf("err = %v, want the org apply's failure", err)
	}
	if got := applied(t, e); !slices.Equal(got, []string{"org.tfplan"}) {
		t.Fatalf("applied %q, want only the failed org.tfplan", got)
	}
}

func TestApplyAllRefusesAfterFailedPlanAll(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/a.yaml": "@repo description: a\n"})
	t.Setenv("FAKE_TF_PLAN_FAIL", "Error: boom")
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err == nil {
		t.Fatal("plan-all error swallowed")
	}
	if !strings.Contains(string(mustRead(t, filepath.Join(cfg.Dir, ".plans", "summary.txt"))), "repos/a: error:") {
		t.Fatal("summary lacks the error line")
	}
	if err := ApplyAll(cfg, DefaultOptions()); err == nil {
		t.Fatal("apply-all ran after a failed plan-all")
	}
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "apply" {
			t.Fatal("terraform apply ran")
		}
	}
}

func TestPlanValidatesFirst(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo features: {wikii: false}\n"})
	_, err := Plan(cfg, RepoStack("demo"), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "wikii") {
		t.Fatalf("err %v", err)
	}
	if calls := readCalls(t, e.tfLog); len(calls) != 0 {
		t.Fatalf("terraform ran %d times on an invalid tree", len(calls))
	}
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err == nil {
		t.Fatal("plan-all ran on an invalid tree")
	}
	if calls := readCalls(t, e.tfLog); len(calls) != 0 {
		t.Fatal("plan-all reached terraform")
	}
}

func TestPlanUnknownRepo(t *testing.T) {
	setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	if _, err := Plan(cfg, RepoStack("nope"), DefaultOptions()); err == nil {
		t.Fatal("planned a repo without a file")
	}
	if _, err := Plan(cfg, OrgStack(), DefaultOptions()); err == nil {
		t.Fatal("planned an org stack for a user config")
	}
}

func TestExtractIsIdempotent(t *testing.T) {
	setup(t)
	dir, err := Extract("v1.2.3", config.StateS3)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"terraform/root/repo/main.tf", "terraform/root/org/versions.tf", "terraform/root/repo/.terraform.lock.hcl", "schema/repo.schema.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	stray := filepath.Join(dir, "stray")
	if err := os.WriteFile(stray, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	dir2, err := Extract("v1.2.3", config.StateS3)
	if err != nil || dir2 != dir {
		t.Fatalf("second extract %q %v", dir2, err)
	}
	if _, err := os.Stat(stray); err != nil {
		t.Fatal("released version was re-extracted")
	}

	dev, err := Extract("(devel)", config.StateS3)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dev, "stray"), nil, 0o644)
	if _, err := Extract("(devel)", config.StateS3); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dev, "stray")); !os.IsNotExist(err) {
		t.Fatal("(devel) was not re-extracted")
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestRenameMovesFiles(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{
		"repos/old.yaml": "@repo description: d\n",
	})
	git(t, cfg.Dir, "init", "-q")
	git(t, cfg.Dir, "add", "-A")
	e.seed(t, "github/jdoe/repos/old.tfstate", stateWithRepo)
	now = func() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = time.Now })
	if err := Rename(cfg, "old", "new"); err != nil {
		t.Fatal(err)
	}
	var seq []string
	for _, c := range readCalls(t, e.tfLog) {
		switch c.sub() {
		case "init":
			for _, a := range c.args {
				if k, ok := strings.CutPrefix(a, "-backend-config=key="); ok {
					seq = append(seq, "init "+k)
				}
			}
		case "state":
			seq = append(seq, "state "+c.args[2])
		}
	}
	want := []string{
		"init github/jdoe/repos/old.tfstate", "state pull",
		"init github/jdoe/repos/new.tfstate", "state pull", "state push", "state pull",
		"state pull", "state push", "state pull", // empty the old key
	}
	if !slices.Equal(seq, want) {
		t.Fatalf("sequence %q\nwant %q", seq, want)
	}
	if got := string(mustRead(t, e.object("github/jdoe/repos/new.tfstate"))); got != stateWithRepo {
		t.Fatalf("new key holds %s", got)
	}
	assertEmptied(t, mustRead(t, e.object("github/jdoe/repos/old.tfstate")))
	if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", "new.yaml")); err != nil {
		t.Errorf("repos/new.yaml: %v", err)
	}
	for _, f := range []string{"repos/old.yaml"} {
		if _, err := os.Stat(filepath.Join(cfg.Dir, f)); !os.IsNotExist(err) {
			t.Errorf("%s still there", f)
		}
	}
	// The marker changes.Affected needs, staged with the moves.
	if got, want := string(mustRead(t, filepath.Join(cfg.Dir, "renamed", "old.yaml"))), "to: new\nrenamed_on: \"2026-11-28\"\n"; got != want {
		t.Fatalf("renamed/old.yaml\n%s\nwant\n%s", got, want)
	}
	cmd := exec.Command("git", "diff", "--cached", "--name-status", "-M", "HEAD")
	cmd.Dir = cfg.Dir
	out, err := cmd.Output()
	if err != nil {
		// no HEAD yet: list the index instead
		cmd = exec.Command("git", "ls-files", "--stage")
		cmd.Dir = cfg.Dir
		if out, err = cmd.Output(); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(string(out), "renamed/old.yaml") {
		t.Fatalf("marker not staged:\n%s", out)
	}
}

// stateWithForceNew is a state of repo a holding module.repository's Pages,
// alerts and Dependabot security updates (repository ForceNew), its labels,
// and an alerts instance outside module.repository.
const stateWithForceNew = `{"version":4,"terraform_version":"1.17.2","serial":3,"lineage":"lin-1","outputs":{},"resources":[` +
	`{"mode":"managed","type":"github_repository","name":"this","module":"module.repository","instances":[{"attributes":{"name":"a","repo_id":4242}}]},` +
	`{"mode":"managed","type":"github_repository_pages","name":"this","module":"module.repository","instances":[{"index_key":0,"attributes":{"id":"4242","repository":"a","build_type":"legacy"}}]},` +
	`{"mode":"managed","type":"github_repository_vulnerability_alerts","name":"this","module":"module.repository","instances":[{"index_key":0,"attributes":{"id":"4242","repository":"a","enabled":true}}]},` +
	`{"mode":"managed","type":"github_repository_dependabot_security_updates","name":"this","module":"module.repository","instances":[{"index_key":0,"attributes":{"id":"a","enabled":false,"repository":"a"}}]},` +
	`{"mode":"managed","type":"github_issue_labels","name":"this","module":"module.repository","instances":[{"index_key":0,"attributes":{"id":"a","repository":"a"}}]},` +
	`{"mode":"managed","type":"github_repository_vulnerability_alerts","name":"other","module":"module.other","instances":[{"attributes":{"repository":"a"}}]}]}`

// repositoryAttrs returns "<module> <type>.<name>=<repository>" for every
// instance of state that has a repository attribute.
func repositoryAttrs(t *testing.T, state []byte) []string {
	t.Helper()
	st, err := parseState(state)
	if err != nil || st == nil {
		t.Fatalf("parse %s: %v", state, err)
	}
	var out []string
	for _, r := range st.Resources {
		for _, in := range r.Instances {
			if v, ok := in.Attributes["repository"]; ok {
				out = append(out, r.Module+" "+r.Type+"."+r.Name+"="+v.(string))
			}
		}
	}
	return out
}

func TestRenameRepositoryAttr(t *testing.T) {
	cases := []struct {
		name, state string
		want        []string // nil: the input bytes come back
		wantState   string   // when set, the whole result as JSON
	}{
		{
			name:  "pages, alerts and security updates follow the rename; labels and other modules do not",
			state: stateWithForceNew,
			wantState: strings.Replace(strings.Replace(strings.Replace(stateWithForceNew,
				`"repository":"a","build_type"`, `"repository":"b","build_type"`, 1),
				`"repository":"a","enabled"`, `"repository":"b","enabled"`, 1),
				`"enabled":false,"repository":"a"`, `"enabled":false,"repository":"b"`, 1),
			want: []string{
				"module.repository github_repository_pages.this=b",
				"module.repository github_repository_vulnerability_alerts.this=b",
				"module.repository github_repository_dependabot_security_updates.this=b",
				"module.repository github_issue_labels.this=a",
				"module.other github_repository_vulnerability_alerts.other=a",
			},
		},
		{
			name:  "an instance already named b is untouched",
			state: strings.ReplaceAll(stateWithForceNew, `"repository":"a"`, `"repository":"b"`),
		},
		{name: "a state without either type", state: stateWithRepo},
		{
			name:  "a data source of either type",
			state: strings.Replace(stateWithForceNew, `{"mode":"managed","type":"github_repository_pages"`, `{"mode":"data","type":"github_repository_pages"`, 1),
			want: []string{
				"module.repository github_repository_pages.this=a",
				"module.repository github_repository_vulnerability_alerts.this=b",
				"module.repository github_repository_dependabot_security_updates.this=b",
				"module.repository github_issue_labels.this=a",
				"module.other github_repository_vulnerability_alerts.other=a",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := renameRepositoryAttr([]byte(tc.state), "a", "b")
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if string(got) != tc.state {
					t.Fatalf("changed a state with nothing to rewrite:\n%s", got)
				}
				return
			}
			if a := repositoryAttrs(t, got); !slices.Equal(a, tc.want) {
				t.Fatalf("repository attributes %q\nwant %q", a, tc.want)
			}
			before, _ := parseState([]byte(tc.state))
			after, _ := parseState(got)
			if after.Lineage != before.Lineage || after.Serial != before.Serial || len(after.Resources) != len(before.Resources) {
				t.Fatalf("lineage/serial/resources changed: %s/%d/%d, want %s/%d/%d",
					after.Lineage, after.Serial, len(after.Resources), before.Lineage, before.Serial, len(before.Resources))
			}
			// Everything but the rewritten attributes survives, numbers
			// included (repo_id is not turned into a float).
			if tc.wantState != "" && !jsonEqual(t, got, []byte(tc.wantState)) {
				t.Fatalf("state\n%s\nwant (as JSON)\n%s", got, tc.wantState)
			}
		})
	}
	if _, err := renameRepositoryAttr([]byte(`{"resources":`), "a", "b"); err == nil {
		t.Fatal("a state that is not JSON was accepted")
	}
}

// jsonEqual compares two JSON documents by value, numbers as written.
func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var va, vb any
	for _, p := range []struct {
		raw []byte
		v   *any
	}{{a, &va}, {b, &vb}} {
		d := json.NewDecoder(bytes.NewReader(p.raw))
		d.UseNumber()
		if err := d.Decode(p.v); err != nil {
			t.Fatalf("decode %s: %v", p.raw, err)
		}
	}
	return reflect.DeepEqual(va, vb)
}

// A rename moves the state key, but the Pages, alerts and security updates resources
// read their repository from state and never refresh it (ForceNew): the
// copy at the new key names the new repository, so the next plan updates
// nothing there instead of replacing the site. The repository was renamed
// on GitHub first: GitHub answers to b with the state's repository ID.
func TestRename_RewritesForceNewRepositoryAttributes(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/jdoe/b"] = `{"id":4242,"name":"b","full_name":"jdoe/b","owner":{"login":"jdoe"}}`
	cfg := tree(t, "user", "", map[string]string{
		"repos/a.yaml": "@repo description: d\n",
	})
	git(t, cfg.Dir, "init", "-q")
	git(t, cfg.Dir, "add", "-A")
	e.seed(t, "github/jdoe/repos/a.tfstate", stateWithForceNew)
	if err := Rename(cfg, "a", "b"); err != nil {
		t.Fatal(err)
	}
	got := repositoryAttrs(t, mustRead(t, e.object("github/jdoe/repos/b.tfstate")))
	want := []string{
		"module.repository github_repository_pages.this=b",
		"module.repository github_repository_vulnerability_alerts.this=b",
		"module.repository github_repository_dependabot_security_updates.this=b",
		"module.repository github_issue_labels.this=a",
		"module.other github_repository_vulnerability_alerts.other=a",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pushed state at the new key: %q\nwant %q", got, want)
	}
	assertEmptied(t, mustRead(t, e.object("github/jdoe/repos/a.tfstate")))
}

// The rewritten Pages and alerts instances are refreshed by the name they
// hold, so the next plan works only once GitHub answers to the new name: a
// rename not yet made on GitHub (404), or a name that is another
// repository, is refused before any state is written.
func TestRename_ForceNewRefusesUntilRenamedOnGitHub(t *testing.T) {
	for name, c := range map[string]struct{ route, want string }{
		"not renamed on GitHub": {"", "rename it on GitHub first"},
		"another repository":    {`{"id":7,"name":"b","full_name":"jdoe/b","owner":{"login":"jdoe"}}`, "repository ID 7"},
		"another owner":         {`{"id":4242,"name":"b","full_name":"someone/b","owner":{"login":"someone"}}`, "resolves to someone/b"},
		// GitHub redirects a former name: jdoe/b answered by the repository
		// itself, still called a.
		"a former name": {`{"id":4242,"name":"a","full_name":"jdoe/a","owner":{"login":"jdoe"}}`, "GitHub still calls it jdoe/a"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			if c.route != "" {
				e.gh.routes["/repos/jdoe/b"] = c.route
			}
			cfg := tree(t, "user", "", map[string]string{
				"repos/a.yaml": "@repo description: d\n",
			})
			git(t, cfg.Dir, "init", "-q")
			git(t, cfg.Dir, "add", "-A")
			e.seed(t, "github/jdoe/repos/a.tfstate", stateWithForceNew)
			err := Rename(cfg, "a", "b")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			for _, call := range readCalls(t, e.tfLog) {
				if call.sub() == "state" && call.args[2] == "push" {
					t.Fatal("state pushed")
				}
			}
			if got := string(mustRead(t, e.object("github/jdoe/repos/a.tfstate"))); got != stateWithForceNew {
				t.Fatal("old key touched")
			}
			if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", "a.yaml")); err != nil {
				t.Errorf("repos/a.yaml moved: %v", err)
			}
		})
	}
}

// In git mode the copy and the emptied old key land in one state commit,
// pushed before Rename returns.
func TestRename_GitMode_CommitsBothKeys(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "old")
	r := gitMode(t, e, &cfg)
	git(t, cfg.Dir, "init", "-q")
	git(t, cfg.Dir, "add", "-A")
	r.push(t, map[string]string{"repos/old.tfstate": stateWithRepo})
	if err := Rename(cfg, "old", "new"); err != nil {
		t.Fatal(err)
	}
	if got := r.show(t, "repos/new.tfstate"); got != stateWithRepo {
		t.Fatalf("remote repos/new.tfstate = %q", got)
	}
	assertEmptied(t, []byte(r.show(t, "repos/old.tfstate")))
	if got := gitQ(t, r.bare, "show", "--name-only", "--format=", r.branch); got != "repos/new.tfstate\nrepos/old.tfstate" {
		t.Errorf("head commit files %q, want both keys", got)
	}
	if got := gitQ(t, r.bare, "rev-list", "--count", r.branch); got != "2" {
		t.Errorf("%s commits on the state branch, want 2 (the seed and one state commit)", got)
	}
	if got := gitQ(t, r.bare, "log", "-1", "--format=%s", r.branch); got != "state: repos/old, repos/new (jdoe/cfg@0123abc)" {
		t.Errorf("commit message %q", got)
	}
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() != "init" {
			continue
		}
		ok := false
		for _, k := range []string{"old", "new"} {
			ok = ok || slices.Contains(c.args, "-backend-config=path="+filepath.Join(mustAbs(t, cfg.Dir), ".state", "repos", k+".tfstate"))
		}
		if !ok {
			t.Errorf("init argv %q", c.args)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", "new.yaml")); err != nil {
		t.Errorf("repos/new.yaml: %v", err)
	}
}

// In git mode a case-only rename on a case-insensitive disk names one
// state file twice: it is refused with that reason before any state is read
// (sameStateFile stands in for such a disk), not with "already holds state".
func TestRename_GitMode_CaseOnlyOnCaseInsensitiveDisk(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "old")
	r := gitMode(t, e, &cfg)
	git(t, cfg.Dir, "init", "-q")
	git(t, cfg.Dir, "add", "-A")
	r.push(t, map[string]string{"repos/old.tfstate": stateWithRepo})
	old := sameStateFile
	sameStateFile = func(a, b string) bool { return strings.EqualFold(a, b) }
	t.Cleanup(func() { sameStateFile = old })
	err := Rename(cfg, "old", "Old")
	if err == nil || !strings.Contains(err.Error(), "case-only rename is not supported with state in git on this filesystem") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "init" || c.sub() == "state" {
			t.Errorf("tofu %q ran before the refusal", c.args)
		}
	}
	if got := r.show(t, "repos/old.tfstate"); got != stateWithRepo {
		t.Errorf("remote repos/old.tfstate = %q, want it untouched", got)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "renamed", "old.yaml")); !os.IsNotExist(err) {
		t.Errorf("rename marker written: %v", err)
	}
}

// sameStateFile is true only for two paths of one existing file.
func TestSameStateFile(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.tfstate")
	if err := os.WriteFile(a, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !sameStateFile(a, filepath.Join(dir, ".", "a.tfstate")) {
		t.Error("one file is not the same file")
	}
	if sameStateFile(a, filepath.Join(dir, "b.tfstate")) {
		t.Error("a missing file is the same file")
	}
	if sameStateFile(filepath.Join(dir, "b.tfstate"), filepath.Join(dir, "c.tfstate")) {
		t.Error("two missing files are the same file")
	}
}

func TestRenameRefuses(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{
		"repos/old.yaml": "@repo description: d\n",
		"repos/new.yaml": "@repo description: d\n",
	})
	if err := Rename(cfg, "old", "new"); err == nil {
		t.Fatal("rename onto an existing file")
	}
	if err := Rename(cfg, "missing", "other"); err == nil {
		t.Fatal("rename of a missing repo")
	}
	if len(readCalls(t, e.tfLog)) != 0 {
		t.Fatal("terraform ran")
	}
	// target key already holds state
	cfg = tree(t, "user", "", map[string]string{"repos/old.yaml": "@repo description: d\n"})
	e.seed(t, "github/jdoe/repos/old.tfstate", stateWithRepo)
	e.seed(t, "github/jdoe/repos/new.tfstate", strings.Replace(stateWithRepo, "lin-1", "lin-9", 1))
	if err := Rename(cfg, "old", "new"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("err %v", err)
	}
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "state" && c.args[2] == "push" {
			t.Fatal("pushed over existing state")
		}
	}
}

func TestSingleOpRun(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	opLog := filepath.Join(e.tmp, "op.log")
	afLog := filepath.Join(e.tmp, "afplay.log")
	t.Setenv("FAKE_OP_LOG", opLog)
	t.Setenv("FAKE_AFPLAY_LOG", afLog)
	t.Setenv("GITHUB_YAML_SOUND", "1")
	files := orgFiles(nil)
	for _, r := range []string{"a", "b", "c"} {
		files["repos/"+r+".yaml"] = "@repo description: " + r + "\n"
	}
	cfg := tree(t, "org", "", files)
	t.Setenv("RUNNER_TEST_AS_CLI", "1")
	oldArgs := reexecArgs
	reexecArgs = func() []string { return []string{"plan-all", cfg.Dir} }
	t.Cleanup(func() { reexecArgs = oldArgs })

	re, err := EnsureInOp(cfg, false)
	if err != nil || !re {
		t.Fatalf("EnsureInOp %v %v; stderr %s", re, err, Stderr)
	}
	ops := readCalls(t, opLog)
	if len(ops) != 1 {
		t.Fatalf("op ran %d times", len(ops))
	}
	self, _ := os.Executable()
	want := []string{"run", "--env-file=" + filepath.Join(cfg.Dir, "op.env"), "--", self, "plan-all", cfg.Dir}
	if !slices.Equal(ops[0].args, want) {
		t.Fatalf("op argv %q\nwant %q", ops[0].args, want)
	}
	plans := 0
	for _, c := range readCalls(t, e.tfLog) {
		if c.env["GITHUB_YAML_IN_OP"] != "1" {
			t.Errorf("terraform %s outside op", c.sub())
		}
		if c.sub() == "plan" {
			plans++
		}
	}
	if plans != 4 {
		t.Fatalf("%d plans, want 4", plans)
	}
	if got := strings.TrimSpace(string(mustRead(t, afLog))); got != "/System/Library/Sounds/Glass.aiff" {
		t.Fatalf("afplay args %q", got)
	}

	// Only GITHUB_YAML_IN_OP=1 counts as inside op.
	for _, v := range []string{"yes", "0", "true"} {
		t.Setenv("GITHUB_YAML_IN_OP", v)
		if re, err := EnsureInOp(cfg, false); !re || err != nil {
			t.Fatalf("GITHUB_YAML_IN_OP=%s: re-exec %v err %v", v, re, err)
		}
	}
	if n := len(readCalls(t, opLog)); n != 4 {
		t.Fatalf("op ran %d times, want 4", n)
	}

	// Already inside op: no re-exec.
	t.Setenv("GITHUB_YAML_IN_OP", "1")
	if re, err := EnsureInOp(cfg, false); re || err != nil {
		t.Fatalf("re-exec inside op: %v %v", re, err)
	}
	if len(readCalls(t, opLog)) != 4 {
		t.Fatal("op ran again")
	}
}

func TestEnsureInOpPropagatesExit(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_OP_LOG", filepath.Join(e.tmp, "op.log"))
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	oldArgs, oldExe := reexecArgs, reexecExe
	reexecExe = func() (string, error) { return "/bin/sh", nil }
	// The child clears the marker, as this package's init does in a real
	// child; otherwise its exit is op failing before the child (exit 2).
	reexecArgs = func() []string { return []string{"-c", `rm -f "$` + opMarkerEnv + `"; exit 7`} }
	t.Cleanup(func() { reexecArgs, reexecExe = oldArgs, oldExe })
	re, err := EnsureInOp(cfg, false)
	if !re || ExitCode(err) != 7 {
		t.Fatalf("re %v err %v code %d", re, err, ExitCode(err))
	}
	if _, err := os.Stat(filepath.Join(e.tmp, "afplay.log")); !os.IsNotExist(err) {
		t.Fatal("afplay ran without GITHUB_YAML_SOUND=1")
	}
	os.Remove(filepath.Join(cfg.Dir, "op.env"))
	if _, err := EnsureInOp(cfg, false); err == nil || !strings.Contains(err.Error(), "op.env") {
		t.Fatalf("missing env file: %v", err)
	}
}

// secretsCfg is a config whose env file op.env exists only when withEnvFile.
func secretsCfg(t *testing.T, kind, mode string, withEnvFile bool) config.Config {
	t.Helper()
	dir := t.TempDir()
	if withEnvFile {
		if err := os.WriteFile(filepath.Join(dir, "op.env"), []byte("GITHUB_TOKEN=op://Vault/item/field\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return config.Config{Owner: "example-user", Kind: kind, EnvFile: "op.env", State: config.State{Mode: mode}, Dir: dir}
}

// With no --secrets flag, only CI=true and an absent env file mean env mode.
func TestSecretsFromEnv_CIWithoutEnvFile(t *testing.T) {
	for _, tc := range []struct {
		ci      string
		envFile bool
		want    bool
	}{
		{"true", false, true},
		{"true", true, false},
		{"", false, false},
		{"1", false, false},
		{"TRUE", false, false},
	} {
		t.Setenv("CI", tc.ci)
		cfg := secretsCfg(t, "user", "", tc.envFile)
		got, err := SecretsFromEnv(cfg, "")
		if err != nil || got != tc.want {
			t.Errorf("CI=%q env file %v: got %v %v, want %v", tc.ci, tc.envFile, got, err, tc.want)
		}
	}
}

// An explicit --secrets value wins over CI and the env file; anything other
// than op or env is an error.
func TestSecretsFromEnv_FlagWins(t *testing.T) {
	t.Setenv("CI", "")
	if got, err := SecretsFromEnv(secretsCfg(t, "user", "", true), "env"); err != nil || !got {
		t.Fatalf("--secrets env with env file: %v %v", got, err)
	}
	t.Setenv("CI", "true")
	if got, err := SecretsFromEnv(secretsCfg(t, "user", "", false), "op"); err != nil || got {
		t.Fatalf("--secrets op in CI without env file: %v %v", got, err)
	}
	if _, err := SecretsFromEnv(secretsCfg(t, "user", "", false), "vault"); err == nil || !strings.Contains(err.Error(), "--secrets") {
		t.Fatalf("bad flag value: %v", err)
	}
}

// In env mode EnsureInOp never re-executes: the reexec hook is not called
// and op never runs, even with GITHUB_YAML_IN_OP unset and no env file.
func TestEnsureInOp_EnvModeNoExec(t *testing.T) {
	opLog := filepath.Join(t.TempDir(), "op.log")
	t.Setenv("FAKE_OP_LOG", opLog)
	t.Setenv("PATH", filepath.Join(mustAbs(t, "testdata"), "bin")+":/usr/bin:/bin")
	t.Setenv("GITHUB_YAML_IN_OP", "")
	oldExe, oldArgs := reexecExe, reexecArgs
	t.Cleanup(func() { reexecExe, reexecArgs = oldExe, oldArgs })
	reexecExe = func() (string, error) {
		t.Error("reexecExe called in env mode")
		return "", errors.New("no reexec")
	}
	reexecArgs = func() []string {
		t.Error("reexecArgs called in env mode")
		return nil
	}
	t.Setenv("GITHUB_TOKEN", "x")
	t.Setenv(EnvStateKey, testStateKey)
	t.Setenv("GITHUB_APP_ID", "1")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "1")
	t.Setenv("GITHUB_APP_PEM_FILE", "dummy")
	for _, cfg := range []config.Config{
		secretsCfg(t, "user", "", false),
		secretsCfg(t, "user", config.StateGit, false),
		secretsCfg(t, "org", config.StateS3, true),
	} {
		if re, err := EnsureInOp(cfg, true); re || err != nil {
			t.Fatalf("%s/%s: re %v err %v", cfg.Kind, cfg.StateMode(), re, err)
		}
	}
	if _, err := os.Stat(opLog); !os.IsNotExist(err) {
		t.Fatal("op ran in env mode")
	}
}

// A missing (or empty) variable is named in the error; no value ever is.
func TestEnsureInOp_EnvModeNamesMissingVar(t *testing.T) {
	const tokenValue, keyValue = "tok-value-must-not-leak", "k1:value-must-not-leak-0123456789"
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GITHUB_YAML_STATE_KEY", "GITHUB_APP_ID", "GITHUB_APP_INSTALLATION_ID", "GITHUB_APP_PEM_FILE"} {
		t.Setenv(k, "")
	}
	check := func(cfg config.Config, want string) {
		t.Helper()
		_, err := EnsureInOp(cfg, true)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s/%s: err %v, want it to name %s", cfg.Kind, cfg.StateMode(), err, want)
		}
		if strings.Contains(err.Error(), tokenValue) || strings.Contains(err.Error(), keyValue) {
			t.Fatalf("error echoes a value: %v", err)
		}
	}
	user := secretsCfg(t, "user", "", false)
	check(user, "GITHUB_TOKEN")
	t.Setenv("GH_TOKEN", tokenValue) // the engine exports only GITHUB_TOKEN for the provider and git
	check(user, "GITHUB_TOKEN")

	t.Setenv("GITHUB_TOKEN", tokenValue)
	t.Setenv(EnvStateKey, "")
	check(secretsCfg(t, "user", config.StateGit, false), "GITHUB_YAML_STATE_KEY")
	if _, err := EnsureInOp(user, true); err != nil {
		t.Fatalf("s3 mode needs no state key: %v", err)
	}

	org := secretsCfg(t, "org", "", false)
	check(org, "GITHUB_APP_ID") // a token does not stand in for the org's App
	t.Setenv("GITHUB_APP_ID", "1")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "1")
	check(org, "GITHUB_APP_PEM_FILE")
	t.Setenv("GITHUB_APP_PEM_FILE", "dummy")
	t.Setenv(EnvStateKey, keyValue)
	if _, err := EnsureInOp(secretsCfg(t, "org", config.StateGit, false), true); err != nil {
		t.Fatalf("complete org env: %v", err)
	}
}

func TestVanishedRepoBlocked(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	t.Setenv("FAKE_TF_SHOW_JSON", filepath.Join(mustAbs(t, "testdata/plans"), "vanished.json"))
	planFile := filepath.Join(cfg.Dir, ".plans", "repos", "demo.tfplan")

	// A new repository: state is empty, the create is fine.
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}

	key := "github/jdoe/repos/demo.tfstate"
	e.seed(t, key, stateWithRepo)
	_, err := Plan(cfg, RepoStack("demo"), DefaultOptions())
	want := "vanished: jdoe/demo exists in state but not on GitHub — investigate; use forget if it was transferred"
	var ve *VanishedError
	if !errors.As(err, &ve) || !strings.Contains(err.Error(), want) {
		t.Fatalf("err %v", err)
	}
	// The vanished error keeps the full Terraform output, like every stack error.
	if !strings.Contains(err.Error(), "fake plan output for demo") {
		t.Fatalf("vanished error dropped the Terraform log: %v", err)
	}
	if _, err := os.Stat(planFile); !os.IsNotExist(err) {
		t.Fatal("plan file kept for a vanished repo")
	}
	statePull := false
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "state" && c.args[2] == "pull" {
			statePull = true
			if c.env["TF_DATA_DIR"] != filepath.Join(cfg.Dir, ".terraform-data", "repos", "demo") {
				t.Errorf("state pull TF_DATA_DIR %q", c.env["TF_DATA_DIR"])
			}
		}
	}
	if !statePull {
		t.Fatal("state was not read")
	}

	// A state emptied by forget (no resources) or holding only data
	// sources counts as empty: the create is a new repository again.
	for _, st := range []string{stateEmptied, stateDataOnly} {
		e.seed(t, key, st)
		if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
			t.Fatalf("state %s: %v", st, err)
		}
	}
	e.seed(t, key, stateWithRepo)

	// A 404 anywhere in a failed plan is an ordinary plan error, never
	// "vanished" (provider 6.13.0's data.github_repository returns nulls,
	// not an error, for a missing repository), and it keeps the full log.
	t.Setenv("FAKE_TF_SHOW_JSON", "")
	t.Setenv("FAKE_TF_PLAN_FAIL", "Error: GET https://api.github.com/repos/jdoe/demo/actions/runners: 404 Not Found []\n\n  with data.github_repository.live[0],\n  on checks.tf line 197")
	for _, st := range []string{stateWithRepo, "", stateEmptied} {
		if st == "" {
			os.Remove(e.object(key))
		} else {
			e.seed(t, key, st)
		}
		_, err := Plan(cfg, RepoStack("demo"), DefaultOptions())
		if err == nil || errors.As(err, &ve) || strings.Contains(err.Error(), "vanished:") {
			t.Fatalf("state %q: %v", st, err)
		}
		if !strings.Contains(err.Error(), "on checks.tf line 197") {
			t.Fatalf("state %q: plan error dropped the Terraform log: %v", st, err)
		}
	}
}

func TestPublicRepoWithRunnersBlocked(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/jdoe/demo/actions/runners"] = `{"total_count":1,"runners":[{"id":1}]}`
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo visibility: public\n"})
	_, err := Plan(cfg, RepoStack("demo"), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "self-hosted runner") {
		t.Fatalf("err %v", err)
	}
	if len(readCalls(t, e.tfLog)) != 0 {
		t.Fatal("terraform ran")
	}
}

func TestPublicRepoRunnerGroup(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	for _, r := range []string{"a", "b", "c", "d"} {
		e.gh.routes["/repos/acme-org/"+r+"/actions/runners"] = `{"total_count":0,"runners":[]}`
	}
	cfg := tree(t, "org", "", orgFiles(map[string]string{
		"defaults.yaml": "@repo runner_group: ci\nvisibility: public\n",
		"repos/a.yaml":  "@repo description: inherits both\n",
		"repos/b.yaml":  "@repo runner_group: null\n",
		"repos/c.yaml":  "@repo visibility: private\n",
		"repos/d.yaml":  "@repo archived: true\nvisibility: public\n",
	}))
	stacks := []Stack{RepoStack("a"), RepoStack("b"), RepoStack("c"), RepoStack("d")}
	_, err := Preflight(testClient(e), cfg, stacks)
	if err == nil {
		t.Fatal("public repo a with runner_group passed")
	}
	msg := err.Error()
	if !strings.Contains(msg, "acme-org/a") || !strings.Contains(msg, "runner_group ci") {
		t.Fatalf("err %v", err)
	}
	for _, r := range []string{"acme-org/b", "acme-org/c", "acme-org/d"} {
		if strings.Contains(msg, r) {
			t.Errorf("%s flagged: %v", r, err)
		}
	}
}

// Preflight no longer fails on live teams or runner groups missing from
// YAML; the org plan does, from the unmanaged output, once terraform ran.
func TestPreflightUnlistedTeams(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	e.gh.routes["/orgs/acme-org/teams"] = `[{"slug":"core"},{"slug":"ghost-team"}]`
	e.gh.routes["/orgs/acme-org/actions/runner-groups"] = `{"total_count":3,"runner_groups":[{"name":"Default","default":true},{"name":"ci"},{"name":"stray-group"}]}`
	cfg := tree(t, "org", "", orgFiles(nil))
	if _, err := Preflight(testClient(e), cfg, []Stack{OrgStack()}); err != nil {
		t.Fatalf("preflight: %v", err)
	}
	shows(t, e, map[string]string{"org.json": `{"format_version":"1.2","resource_changes":[],"planned_values":{"outputs":{"unmanaged":{"value":["runner_groups[stray-group]","teams[ghost-team]"]}}}}`})
	_, err := Plan(cfg, OrgStack(), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "live teams not in org/teams.yaml and not managed in state: ghost-team") ||
		!strings.Contains(err.Error(), "live runner groups not in org/runner-groups.yaml and not managed in state: stray-group") {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), "Default") || strings.Contains(err.Error(), "core") {
		t.Fatalf("listed a known name: %v", err)
	}
	if countSub(t, e, "plan") != 1 {
		t.Fatalf("terraform plan did not run once")
	}
}

func TestPreflightSeatWarning(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	e.gh.routes["/orgs/acme-org"] = `{"plan":{"name":"team","seats":2,"filled_seats":2}}`
	cfg := tree(t, "org", "", orgFiles(map[string]string{
		"org/members.yaml": "@members admin1: admin\njdoe: member\nnewbie: member\n",
	}))
	warns, err := Preflight(testClient(e), cfg, []Stack{OrgStack()})
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "paid seat") || !strings.Contains(warns[0], "newbie") {
		t.Fatalf("warnings %q", warns)
	}
	// Within the seats: no warning.
	e.gh.routes["/orgs/acme-org"] = `{"plan":{"name":"team","seats":3,"filled_seats":2}}`
	if warns, err := Preflight(testClient(e), cfg, []Stack{OrgStack()}); err != nil || len(warns) != 0 {
		t.Fatalf("warnings %q err %v", warns, err)
	}
}

func TestPreflightTokenExpiry(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	fixNow(t, "2026-11-28T10:00:00Z")
	e.gh.header["GitHub-Authentication-Token-Expiration"] = "2026-12-10 10:00:00 UTC"
	cfg := tree(t, "org", "", orgFiles(nil))
	warns, err := Preflight(testClient(e), cfg, []Stack{OrgStack()})
	if err != nil || len(warns) != 1 || !strings.Contains(warns[0], "2026-12-10") {
		t.Fatalf("warnings %q err %v", warns, err)
	}
	e.gh.header["GitHub-Authentication-Token-Expiration"] = "2027-03-10 10:00:00 UTC"
	if warns, err := Preflight(testClient(e), cfg, []Stack{OrgStack()}); err != nil || len(warns) != 0 {
		t.Fatalf("warnings %q err %v", warns, err)
	}
}

// applied lists the plan files terraform apply ran on, in order.
func applied(t *testing.T, e *env) []string {
	t.Helper()
	var out []string
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "apply" {
			out = append(out, filepath.Base(c.args[len(c.args)-1]))
		}
	}
	return out
}

// A single `plan --repo a` after plan-all rewrites a's summary line, and
// apply-all decides from the plan files themselves, so a stack plan-all saw
// as "No changes." but re-planned with changes is applied.
func TestApplyAllDecidesFromPlanFiles(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	dir := filepath.Join(e.tmp, "shows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_TF_DIR", dir)
	files := orgFiles(nil)
	for _, r := range []string{"a", "b"} {
		files["repos/"+r+".yaml"] = "@repo description: " + r + "\n"
	}
	cfg := tree(t, "org", "", files)
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	sumPath := filepath.Join(cfg.Dir, ".plans", "summary.txt")
	if got := withoutDigest(t, string(mustRead(t, sumPath))); got != "repos/a: No changes.\nrepos/b: No changes.\norg: No changes.\n# retries: 0, waited: 0s\n" {
		t.Fatalf("summary after plan-all:\n%s", got)
	}

	// a changes after plan-all; only a is planned again.
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("Plan: 0 to add, 1 to change, 0 to destroy.\n"), 0o644)
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got, want := string(mustRead(t, sumPath)), "repos/a: Plan: 0 to add, 1 to change, 0 to destroy.\nrepos/b: No changes.\norg: No changes.\n# retries: 0, waited: 0s\n"; got != want {
		t.Fatalf("summary after plan --repo a:\n%s\nwant\n%s", got, want)
	}
	// Even a summary that still says "No changes." for a cannot hide a's
	// saved plan: apply-all reads the plan files. Without the no-changes
	// records of b and org (TestApplyAllSkipsRecordedNoChangeStacks covers
	// them), it shows every plan file.
	os.WriteFile(sumPath, []byte("repos/a: No changes.\nrepos/b: No changes.\norg: No changes.\n"), 0o644)
	for _, s := range []Stack{RepoStack("b"), OrgStack()} {
		if err := os.Remove(filepath.Join(cfg.Dir, NoChangesFile(s))); err != nil {
			t.Fatal(err)
		}
	}
	n := len(readCalls(t, e.tfLog))
	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := applied(t, e); !slices.Equal(got, []string{"a.tfplan"}) {
		t.Fatalf("applied %q, want only a.tfplan", got)
	}
	// apply-all showed every attempted stack's plan file, with its own env.
	shown := map[string]string{}
	for _, c := range readCalls(t, e.tfLog)[n:] {
		if c.sub() == "show" && !slices.Contains(c.args, "-json") {
			shown[filepath.Base(c.args[len(c.args)-1])] = c.env["TF_DATA_DIR"]
		}
	}
	for _, s := range []Stack{RepoStack("a"), RepoStack("b"), OrgStack()} {
		dd := filepath.Join(cfg.Dir, ".terraform-data", "org")
		if s.Kind == "repo" {
			dd = filepath.Join(cfg.Dir, ".terraform-data", "repos", s.Repo)
		}
		if got := shown[filepath.Base(PlanFile(s))]; got != dd {
			t.Errorf("show of %s: TF_DATA_DIR %q, want %q", PlanFile(s), got, dd)
		}
	}
}

// apply-all opens (tofu init, then show) only the stacks whose saved plan
// may have changes. plan-all records, next to a plan file whose show said
// "No changes.", that file's SHA-256 (NoChangesFile); apply-all skips such a
// stack without any OpenTofu call while the plan file still has that hash.
// An outputs-only plan has changes and is applied; a plan file rewritten
// after plan-all is shown again, whatever its record says.
func TestApplyAllSkipsRecordedNoChangeStacks(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	dir := filepath.Join(e.tmp, "shows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("Changes to Outputs:\n  ~ import_keys = {}\n"), 0o644)
	t.Setenv("FAKE_TF_DIR", dir)
	files := orgFiles(nil)
	for _, r := range []string{"a", "b", "c"} {
		files["repos/"+r+".yaml"] = "@repo description: " + r + "\n"
	}
	cfg := tree(t, "org", "", files)
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	for _, s := range []Stack{RepoStack("a"), RepoStack("b"), RepoStack("c"), OrgStack()} {
		_, err := os.Stat(filepath.Join(cfg.Dir, NoChangesFile(s)))
		if want := s != RepoStack("b"); (err == nil) != want {
			t.Errorf("%s: no-changes record exists = %v, want %v", NoChangesFile(s), err == nil, want)
		}
	}
	// opened lists the stacks (by TF_DATA_DIR base) of every init and
	// show call after the first n calls.
	opened := func(n int) []string {
		var out []string
		for _, c := range readCalls(t, e.tfLog)[n:] {
			if c.sub() == "init" || c.sub() == "show" {
				out = append(out, c.sub()+" "+filepath.Base(c.env["TF_DATA_DIR"]))
			}
		}
		return out
	}
	n := len(readCalls(t, e.tfLog))
	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got, want := opened(n), []string{"init b", "show b", "init b"}; !slices.Equal(got, want) {
		t.Errorf("apply-all opened %q, want only b (init, show, then apply's init)", got)
	}
	if got := applied(t, e); !slices.Equal(got, []string{"b.tfplan"}) {
		t.Fatalf("applied %q, want the outputs-only b.tfplan", got)
	}

	// Plan again; then the org plan file is replaced after plan-all (its
	// record still names the old hash; a repo stack's saved API diff would
	// refuse a replaced plan anyway): apply-all shows it and applies it.
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	pf := filepath.Join(cfg.Dir, PlanFile(OrgStack()))
	if err := os.WriteFile(pf, []byte("fakeplan org\nPlan: 0 to add, 1 to change, 0 to destroy.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	n = len(readCalls(t, e.tfLog))
	before := len(applied(t, e))
	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := applied(t, e)[before:]; !slices.Equal(got, []string{"org.tfplan", "b.tfplan"}) {
		t.Fatalf("applied %q, want the rewritten org.tfplan, then b.tfplan", got)
	}
	for _, o := range opened(n) {
		if strings.HasSuffix(o, " a") || strings.HasSuffix(o, " c") {
			t.Errorf("apply-all opened %q, a stack with a valid no-changes record", o)
		}
	}
}

// A failed single plan marks its line as an error (apply-all refuses); a
// later successful one clears it.
func TestPlanRewritesSummaryLine(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{
		"repos/a.yaml": "@repo description: a\n",
		"repos/b.yaml": "@repo description: b\n",
	})
	sumPath := filepath.Join(cfg.Dir, ".plans", "summary.txt")
	// No summary yet: a single plan does not invent one.
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sumPath); !os.IsNotExist(err) {
		t.Fatalf("plan --repo wrote a summary without plan-all: %v", err)
	}
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_TF_PLAN_FAIL", "Error: boom")
	if _, err := Plan(cfg, RepoStack("b"), DefaultOptions()); err == nil {
		t.Fatal("plan error swallowed")
	}
	if got := string(mustRead(t, sumPath)); !strings.HasPrefix(got, "repos/a: No changes.\nrepos/b: error: ") || !strings.HasSuffix(got, "\n# retries: 0, waited: 0s\n") || strings.Count(got, "\n") != 3 {
		t.Fatalf("summary after failed plan --repo b:\n%s", got)
	}
	if err := ApplyAll(cfg, DefaultOptions()); err == nil {
		t.Fatal("apply-all ran over a failed plan")
	}
	t.Setenv("FAKE_TF_PLAN_FAIL", "")
	os.Unsetenv("FAKE_TF_PLAN_FAIL")
	if _, err := Plan(cfg, RepoStack("b"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := string(mustRead(t, sumPath)); got != "repos/a: No changes.\nrepos/b: No changes.\n# retries: 0, waited: 0s\n" {
		t.Fatalf("summary after plan --repo b:\n%s", got)
	}
	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := applied(t, e); len(got) != 0 {
		t.Fatalf("applied %q with no changes", got)
	}
}

// A stack plan-all attempted whose plan file is gone makes apply-all refuse.
func TestApplyAllRefusesMissingPlanFile(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{
		"repos/a.yaml": "@repo description: a\n",
		"repos/b.yaml": "@repo description: b\n",
	})
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(cfg.Dir, PlanFile(RepoStack("b")))); err != nil {
		t.Fatal(err)
	}
	if err := ApplyAll(cfg, DefaultOptions()); err == nil || !strings.Contains(err.Error(), "repos/b") {
		t.Fatalf("apply-all: %v", err)
	}
	if got := applied(t, e); len(got) != 0 {
		t.Fatalf("applied %q", got)
	}
}

// Concurrent extractions of one version (two CLI processes) never remove or
// half-replace a complete tree another one already returned.
func TestExtractConcurrent(t *testing.T) {
	for _, version := range []string{"v9.9.9", "(devel)"} {
		t.Run(version, func(t *testing.T) {
			setup(t)
			const n = 16
			var (
				wg      sync.WaitGroup
				mu      sync.Mutex
				dirs    = map[string]bool{}
				errs    []error
				missing atomic.Int64
				done    = make(chan struct{})
				ready   = make(chan string, n)
			)
			// Once any call has returned, its tree must stay complete.
			go func() {
				dir := <-ready
				for {
					select {
					case <-done:
						return
					default:
					}
					for _, f := range []string{extractedMarker, "terraform/root/repo/main.tf", "schema/repo.schema.json"} {
						if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
							missing.Add(1)
						}
					}
				}
			}()
			start := make(chan struct{})
			for range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					dir, err := Extract(version, config.StateS3)
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						errs = append(errs, err)
						return
					}
					dirs[dir] = true
					select {
					case ready <- dir:
					default:
					}
				}()
			}
			close(start)
			wg.Wait()
			close(done)
			if len(errs) > 0 {
				t.Fatalf("extract errors: %v", errs)
			}
			if len(dirs) != 1 {
				t.Fatalf("dirs %v", dirs)
			}
			if m := missing.Load(); m > 0 {
				t.Fatalf("a returned tree lost files %d times while others extracted", m)
			}
			// No temporary or displaced trees are left behind.
			entries, _ := os.ReadDir(filepath.Dir(slices.Collect(maps.Keys(dirs))[0]))
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".") {
					t.Errorf("left behind %s", e.Name())
				}
			}
		})
	}
}

// The embedded roots hold no backend.tf; Extract writes one per state mode,
// into a cache dir of its own, so a git-mode and an s3-mode config repo on
// one machine never share an extracted root.
func TestExtract_WritesBackendPerMode(t *testing.T) {
	setup(t)
	for _, kind := range []string{"repo", "org"} {
		if _, err := os.Stat(filepath.Join("..", "..", "terraform", "root", kind, "backend.tf")); !os.IsNotExist(err) {
			t.Errorf("terraform/root/%s/backend.tf is committed (err %v); Extract generates it", kind, err)
		}
	}
	dirs := map[string]string{}
	for mode, backend := range map[string]string{config.StateGit: "local", config.StateS3: "s3"} {
		dir, err := Extract("v1.2.3", mode)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		dirs[mode] = dir
		for _, kind := range []string{"repo", "org"} {
			b, err := os.ReadFile(filepath.Join(dir, "terraform", "root", kind, "backend.tf"))
			if err != nil {
				t.Fatalf("%s %s: %v", mode, kind, err)
			}
			if want := "terraform {\n  backend \"" + backend + "\" {}\n}\n"; string(b) != want {
				t.Errorf("%s %s backend.tf:\n%s\nwant:\n%s", mode, kind, b, want)
			}
		}
	}
	if dirs[config.StateGit] == dirs[config.StateS3] {
		t.Fatalf("both modes extracted to %s", dirs[config.StateGit])
	}
	if _, err := Extract("v1.2.3", "gcs"); err == nil {
		t.Fatal("unknown mode extracted")
	}
}

type fakeStore string

func (s fakeStore) File(key string) string                                { return filepath.Join(string(s), key) }
func (s fakeStore) BlobID(string) (string, error)                         { return "", nil }
func (s fakeStore) StateKeys() ([]string, error)                          { return nil, nil }
func (s fakeStore) CommitAndPush(context.Context, string, []string) error { return nil }
func (s fakeStore) Unpushed(context.Context) (bool, error)                { return false, nil }

// In git mode init points the local backend at the state file in the clone,
// and no S3 flag is passed.
func TestInitArgs_GitModeUsesPath(t *testing.T) {
	cfg := config.Config{Owner: "acme-org", Kind: "org", State: config.State{Mode: config.StateGit}}
	e := &engine{cfg: cfg, store: fakeStore("/cfg/.state")}
	if k := e.key(RepoStack("demo")); k != "repos/demo.tfstate" {
		t.Errorf("repo key %q", k)
	}
	if k := e.key(OrgStack()); k != "org.tfstate" {
		t.Errorf("org key %q", k)
	}
	got := e.initArgs(e.key(RepoStack("demo")))
	want := []string{"init", "-input=false", "-reconfigure", "-backend-config=path=/cfg/.state/repos/demo.tfstate"}
	if !slices.Equal(got, want) {
		t.Fatalf("argv %q, want %q", got, want)
	}

	// s3 keeps its key_prefix and its flags.
	s3 := &engine{cfg: config.Config{Backend: config.Backend{Bucket: "b", KeyPrefix: "github/acme-org/"}}}
	if k := s3.key(RepoStack("demo")); k != "github/acme-org/repos/demo.tfstate" {
		t.Errorf("s3 key %q", k)
	}
	if args := s3.initArgs("k"); !slices.Contains(args, "-backend-config=bucket=b") || slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "path=") }) {
		t.Errorf("s3 argv %q", args)
	}
}

// LogMode is summary when asked for, and always in a public-scope config
// repo under CI=true, whatever the flag says; otherwise the flag, full by
// default.
func TestLogSummary_ForcedInPublicScopeCI(t *testing.T) {
	public := config.Config{Repos: config.Repos{Visibility: config.ScopePublic}}
	private := config.Config{Repos: config.Repos{Visibility: config.ScopePrivate}}
	for _, tc := range []struct {
		name string
		cfg  config.Config
		ci   string
		flag string
		want string
	}{
		{"default", config.Config{}, "", "", LogFull},
		{"flag summary", config.Config{}, "", LogSummary, LogSummary},
		{"flag full", private, "true", LogFull, LogFull},
		{"private CI default", private, "true", "", LogFull},
		{"public local full", public, "", LogFull, LogFull},
		{"public CI not true", public, "1", LogFull, LogFull},
		{"public CI full forced", public, "true", LogFull, LogSummary},
		{"public CI default forced", public, "true", "", LogSummary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CI", tc.ci)
			if got := LogMode(tc.cfg, tc.flag); got != tc.want {
				t.Fatalf("LogMode = %q, want %q", got, tc.want)
			}
		})
	}
}

// In summary mode apply streams nothing from the child: no plan body, no
// provider WARN text; only the provider's own rate-limit wait is logged.
// A failed apply's error carries no OpenTofu output either.
func TestLogSummary_ApplyStreamsNothing(t *testing.T) {
	body := "  # module.repository.github_actions_variable.this[\"X\"] will be created\n  + resource \"github_actions_variable\" \"this\" {\n      + value = \"PLAN-BODY-MARKER\"\n    }"
	warn := "2026-11-28T12:00:00.000Z [WARN]  provider.terraform-provider-github: WARN-VALUE-MARKER\n" +
		"2026-11-28T12:00:00.000Z [WARN]  provider.terraform-provider-github: Rate limit 5000 reached, sleeping for 1s before retrying"
	for _, mode := range []string{LogFull, LogSummary} {
		t.Run(mode, func(t *testing.T) {
			e := setup(t)
			cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
			opt := DefaultOptions()
			opt.Log = mode
			if _, err := Plan(cfg, RepoStack("demo"), opt); err != nil {
				t.Fatal(err)
			}
			script(t, e, "apply", 1, body, warn, 0)
			if err := Apply(cfg, RepoStack("demo"), opt); err != nil {
				t.Fatal(err)
			}
			out := Stdout.(*strings.Builder).String() + Stderr.(*strings.Builder).String()
			if !strings.Contains(out, "provider waiting on GitHub: Rate limit 5000 reached") {
				t.Errorf("wait line not logged:\n%s", out)
			}
			leaked := strings.Contains(out, "PLAN-BODY-MARKER") || strings.Contains(out, "WARN-VALUE-MARKER") || strings.Contains(out, `resource "github_actions_variable"`)
			if mode == LogFull && !leaked {
				t.Fatalf("full mode streamed nothing (the test cannot fail):\n%s", out)
			}
			if mode == LogSummary && leaked {
				t.Fatalf("summary mode streamed child output:\n%s", out)
			}

			// A failed apply: the error names the stack, never the output.
			if _, err := Plan(cfg, RepoStack("demo"), opt); err != nil {
				t.Fatal(err)
			}
			script(t, e, "apply", 2, body, "Error: PLAN-BODY-MARKER failed", 1)
			err := Apply(cfg, RepoStack("demo"), opt)
			if err == nil || !strings.Contains(err.Error(), "repos/demo") {
				t.Fatalf("apply error %v", err)
			}
			if mode == LogSummary {
				all := err.Error() + Stdout.(*strings.Builder).String() + Stderr.(*strings.Builder).String()
				if strings.Contains(all, "PLAN-BODY-MARKER") {
					t.Fatalf("summary apply failure leaked output:\n%s", all)
				}
			}
		})
	}
}

// In summary mode a failed stack's error is one line: the stack and the
// first error line, cut at any quoted text, with no OpenTofu output; it
// still unwraps to the runner's typed errors.
func TestLogSummary_WrapStackErr(t *testing.T) {
	var log bytes.Buffer
	log.WriteString("resource \"github_actions_variable\" \"this\" {\n PLAN-BODY-MARKER\n}\n")
	s := RepoStack("demo")
	full := wrapStackErr(s, errors.New("tofu plan: exit status 1"), &log, false)
	if !strings.Contains(full.Error(), "PLAN-BODY-MARKER") {
		t.Fatalf("full mode dropped the log: %v", full)
	}
	sum := wrapStackErr(s, errors.New("tofu plan: exit status 1"), &log, true)
	if sum.Error() != "repos/demo: tofu plan: exit status 1" {
		t.Fatalf("summary error %q", sum)
	}
	cut := wrapStackErr(s, errors.New("bad value \"PLAN-BODY-MARKER\" in x\nmore PLAN-BODY-MARKER"), &log, true)
	if strings.Contains(cut.Error(), "PLAN-BODY-MARKER") || !strings.HasPrefix(cut.Error(), "repos/demo: bad value") || strings.Contains(cut.Error(), "\n") {
		t.Fatalf("summary error not cut: %q", cut)
	}
	le := &LockedError{Stack: s, LockID: "id1"}
	var got *LockedError
	if w := wrapStackErr(s, le, &log, true); !errors.As(w, &got) || w.Error() != le.Error() {
		t.Fatalf("locked error lost: %v", w)
	}
}

// plan-all --only plans just the named stacks: the summary, the tofu calls
// and the preflight requests cover them alone. A name with no stack fails
// before anything runs.
func TestPlanAll_Only(t *testing.T) {
	e := setup(t)
	files := map[string]string{}
	for _, r := range []string{"a", "b", "c"} {
		files["repos/"+r+".yaml"] = "@repo description: " + r + "\n"
	}
	cfg := tree(t, "user", "", files)
	opt := DefaultOptions()
	opt.Only = []string{"repos/b"}
	res, err := PlanAll(cfg, 2, opt)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("results %v", res)
	}
	if _, ok := res[RepoStack("b")]; !ok {
		t.Fatalf("results %v, want repos/b", res)
	}
	for _, c := range readCalls(t, e.tfLog) {
		if dd := c.env["TF_DATA_DIR"]; dd != "" && !strings.HasSuffix(dd, filepath.Join(".terraform-data", "repos", "b")) {
			t.Errorf("tofu ran for %s", dd)
		}
	}
	sum := withoutDigest(t, string(mustRead(t, filepath.Join(cfg.Dir, ".plans", "summary.txt"))))
	if want := "repos/b: No changes.\n# retries: 0, waited: 0s\n"; sum != want {
		t.Fatalf("summary.txt\n%s\nwant\n%s", sum, want)
	}
	hits := e.gh.hitsCopy()
	if !slices.Contains(hits, "/repos/jdoe/b") {
		t.Errorf("preflight did not check repos/b: %q", hits)
	}
	for _, h := range hits {
		if strings.HasPrefix(h, "/repos/jdoe/a") || strings.HasPrefix(h, "/repos/jdoe/c") {
			t.Errorf("preflight checked a stack outside --only: %s", h)
		}
	}
}

func TestPlanAll_OnlyUnknownStack(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/a.yaml": "@repo description: a\n"})
	for _, tc := range []struct{ only, want string }{
		{"repos/zz", "--only: repos/zz has no repos/zz.yaml"},
		{"org", "--only: org has no stack in a user config"},
	} {
		opt := DefaultOptions()
		opt.Only = []string{"repos/a", tc.only}
		_, err := PlanAll(cfg, 1, opt)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("--only %s: error %v, want %q", tc.only, err, tc.want)
		}
	}
	if calls := readCalls(t, e.tfLog); len(calls) != 0 {
		t.Errorf("tofu ran: %v", calls)
	}
	if hits := e.gh.hitsCopy(); len(hits) != 0 {
		t.Errorf("GitHub was called: %q", hits)
	}
}

// stagedNameStatus is `git diff --cached --name-status` in dir (against the
// empty tree before the first commit).
func stagedNameStatus(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "diff", "--cached", "--name-status", "-M")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git diff --cached: %v", err)
	}
	return string(out)
}

func TestRename_MovesDependabotOverride(t *testing.T) {
	const override = "@dependabot-repo ecosystems: {}\n"
	t.Run("with an override", func(t *testing.T) {
		e := setup(t)
		cfg := tree(t, "user", "", map[string]string{
			"repos/old.yaml":      "@repo description: d\n",
			"dependabot/old.yaml": override,
		})
		git(t, cfg.Dir, "init", "-q")
		git(t, cfg.Dir, "add", "-A")
		gitCommit(t, cfg.Dir)
		e.seed(t, "github/jdoe/repos/old.tfstate", stateWithRepo)
		before := mustRead(t, filepath.Join(cfg.Dir, "dependabot", "old.yaml"))
		if err := Rename(cfg, "old", "new"); err != nil {
			t.Fatal(err)
		}
		if got := mustRead(t, filepath.Join(cfg.Dir, "dependabot", "new.yaml")); !bytes.Equal(got, before) {
			t.Fatalf("dependabot/new.yaml\n%s\nwant\n%s", got, before)
		}
		if _, err := os.Stat(filepath.Join(cfg.Dir, "dependabot", "old.yaml")); !os.IsNotExist(err) {
			t.Errorf("dependabot/old.yaml still there: %v", err)
		}
		if out := stagedNameStatus(t, cfg.Dir); !strings.Contains(out, "R100\tdependabot/old.yaml\tdependabot/new.yaml\n") {
			t.Fatalf("dependabot/old.yaml -> dependabot/new.yaml not staged as a rename:\n%s", out)
		}
	})
	t.Run("without one", func(t *testing.T) {
		e := setup(t)
		cfg := tree(t, "user", "", map[string]string{"repos/old.yaml": "@repo description: d\n"})
		git(t, cfg.Dir, "init", "-q")
		git(t, cfg.Dir, "add", "-A")
		e.seed(t, "github/jdoe/repos/old.tfstate", stateWithRepo)
		if err := Rename(cfg, "old", "new"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(cfg.Dir, "dependabot")); !os.IsNotExist(err) {
			t.Errorf("dependabot/ created: %v", err)
		}
	})
}

func TestRename_RefusesDependabotConflicts(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"override for the new name": {map[string]string{
			"dependabot/new.yaml": "@dependabot-repo ecosystems: {}\n",
		}, "dependabot/new.yaml already exists"},
		"legacy entry for the old name": {map[string]string{
			"dependabot-policy.yaml": "@dependabot-policy repositories:\n  old:\n    labels: [deps]\n",
		}, "run github-yaml upgrade"},
		"stale legacy entry for the new name": {map[string]string{
			"dependabot-policy.yaml": "@dependabot-policy repositories:\n  new:\n    labels: [deps]\n",
		}, "repositories.new exists"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			tc.files["repos/old.yaml"] = "@repo description: d\n"
			cfg := tree(t, "user", "", tc.files)
			e.seed(t, "github/jdoe/repos/old.tfstate", stateWithRepo)
			err := Rename(cfg, "old", "new")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			if n := len(readCalls(t, e.tfLog)); n != 0 {
				t.Fatalf("terraform ran %d times", n)
			}
		})
	}
}

// gitCommit commits the index in dir as a synthetic author.
func gitCommit(t *testing.T, dir string) {
	t.Helper()
	git(t, dir, "-c", "user.name=example-user", "-c", "user.email=example-user@example.test", "commit", "-q", "--no-gpg-sign", "-m", "init")
}

// An untracked override would make the git mv after the state copy fail,
// leaving a half-moved rename; Rename refuses it before touching anything.
func TestRename_RefusesUntrackedDependabotOverride(t *testing.T) {
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{
		"repos/old.yaml":      "@repo description: d\n",
		"dependabot/old.yaml": "@dependabot-repo ecosystems: {}\n",
	})
	git(t, cfg.Dir, "init", "-q")
	git(t, cfg.Dir, "add", "--", "repos", "github-yaml.yaml", "op.env")
	gitCommit(t, cfg.Dir)
	e.seed(t, "github/jdoe/repos/old.tfstate", stateWithRepo)
	err := Rename(cfg, "old", "new")
	if err == nil || !strings.Contains(err.Error(), "dependabot/old.yaml is not tracked by git; git add it first") {
		t.Fatalf("err %v", err)
	}
	if n := len(readCalls(t, e.tfLog)); n != 0 {
		t.Fatalf("terraform ran %d times", n)
	}
	if got := string(mustRead(t, e.object("github/jdoe/repos/old.tfstate"))); got != stateWithRepo {
		t.Fatalf("old state changed:\n%s", got)
	}
	if _, err := os.Stat(e.object("github/jdoe/repos/new.tfstate")); !os.IsNotExist(err) {
		t.Fatalf("new state written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "repos", "old.yaml")); err != nil {
		t.Fatalf("repos/old.yaml moved: %v", err)
	}
	if out := stagedNameStatus(t, cfg.Dir); out != "" {
		t.Fatalf("index changed:\n%s", out)
	}
}

// On a case-sensitive disk an orphan dependabot/Demo.yaml next to
// dependabot/demo.yaml is a different file: a case-only rename onto it is
// refused before the state copy.
func TestRename_RefusesCaseOnlyDependabotCollision(t *testing.T) {
	probe := t.TempDir()
	if err := os.WriteFile(filepath.Join(probe, "a"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(probe, "A")); err == nil {
		t.Skip("case-insensitive filesystem: dependabot/Demo.yaml and dependabot/demo.yaml cannot both exist")
	}
	e := setup(t)
	cfg := tree(t, "user", "", map[string]string{
		"repos/demo.yaml":      "@repo description: d\n",
		"dependabot/demo.yaml": "@dependabot-repo ecosystems: {}\n",
		"dependabot/Demo.yaml": "@dependabot-repo labels: [deps]\n",
	})
	e.seed(t, "github/jdoe/repos/demo.tfstate", stateWithRepo)
	err := Rename(cfg, "demo", "Demo")
	if err == nil || !strings.Contains(err.Error(), "dependabot/Demo.yaml already exists") {
		t.Fatalf("err %v", err)
	}
	if n := len(readCalls(t, e.tfLog)); n != 0 {
		t.Fatalf("terraform ran %d times", n)
	}
}
