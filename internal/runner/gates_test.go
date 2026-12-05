package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/TohaUA/github-yaml/internal/apistep"
)

// shows writes the fake terraform's per-stack fixtures: <name>.json is what
// `show -json` prints for the stack's plan, <name>.txt what `show` prints.
func shows(t *testing.T, e *env, files map[string]string) {
	t.Helper()
	dir := filepath.Join(e.tmp, "shows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKE_TF_DIR", dir)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

const (
	// A create of the repository, nothing else; unmanaged empty.
	jsonCreateRepo = `{"format_version":"1.2","resource_changes":[{"address":"module.repository.github_repository.this","mode":"managed","type":"github_repository","name":"this","change":{"actions":["create"],"before":null,"after":{"name":"x"},"after_unknown":{"id":true}}}],"planned_values":{"outputs":{"unmanaged":{"value":[]}}}}`
	txtCreateRepo  = "Plan: 1 to add, 0 to change, 0 to destroy.\n"
	// A no-op import of the repository.
	jsonImportRepo = `{"format_version":"1.2","resource_changes":[{"address":"module.repository.github_repository.this","mode":"managed","type":"github_repository","name":"this","change":{"actions":["no-op"],"before":{"name":"a"},"after":{"name":"a"},"after_unknown":{},"importing":{"id":"a"}}}],"planned_values":{"outputs":{"unmanaged":{"value":%s}}}}`
	txtImportRepo  = "Plan: 1 to import, 0 to add, 0 to change, 0 to destroy.\n"
	// Only output changes.
	jsonOutputsOnly = `{"format_version":"1.2","resource_changes":[{"address":"module.repository.github_repository.this","mode":"managed","type":"github_repository","name":"this","change":{"actions":["no-op"],"before":{"name":"a"},"after":{"name":"a"},"after_unknown":{}}}],"output_changes":{"import_keys":{"actions":["update"]},"unmanaged":{"actions":["create"]}},"planned_values":{"outputs":{"unmanaged":{"value":[]}}}}`
	txtOutputsOnly  = "Changes to Outputs:\n  ~ import_keys = {}\n"
	// One in-place update of the repository.
	jsonUpdateRepo = `{"format_version":"1.2","resource_changes":[{"address":"module.repository.github_repository.this","mode":"managed","type":"github_repository","name":"this","change":{"actions":["update"],"before":{"name":"a","has_wiki":false},"after":{"name":"a","has_wiki":true},"after_unknown":{}}}],"planned_values":{"outputs":{"unmanaged":{"value":[]}}}}`
	txtUpdateRepo  = "Plan: 0 to add, 1 to change, 0 to destroy.\n"
)

func TestUnmanaged_FromOutput(t *testing.T) {
	got, err := Unmanaged([]byte(`{"resource_changes":[],"planned_values":{"outputs":{"unmanaged":{"value":["rulesets[b]"]}}}}`), RepoStack("a"))
	if err != nil || !slices.Equal(got, []string{"rulesets[b]"}) {
		t.Fatalf("Unmanaged = %q, %v", got, err)
	}
}

func TestUnmanaged_MissingOutputIsError(t *testing.T) {
	for _, js := range []string{
		`{"resource_changes":[]}`,
		`{"resource_changes":[],"planned_values":{"outputs":{"import_keys":{"value":{}}}}}`,
	} {
		if got, err := Unmanaged([]byte(js), RepoStack("a")); err == nil {
			t.Errorf("%s: Unmanaged = %q, nil error", js, got)
		}
	}
}

func TestUnmanaged_PlannedDeleteExcluded(t *testing.T) {
	js := `{"resource_changes":[{"address":"module.organization.github_membership.this[\"X\"]","mode":"managed","type":"github_membership","name":"this","change":{"actions":["delete"],"before":{},"after":null}}],
	"planned_values":{"outputs":{"unmanaged":{"value":["memberships[x]"]}}}}`
	got, err := Unmanaged([]byte(js), OrgStack())
	if err != nil || len(got) != 0 {
		t.Fatalf("Unmanaged = %q, %v", got, err)
	}
	// Repo keys compare exactly: a delete of another key leaves it.
	js = `{"resource_changes":[{"address":"module.repository.github_repository_ruleset.this[\"Main\"]","mode":"managed","type":"github_repository_ruleset","name":"this","change":{"actions":["delete"],"before":{},"after":null}}],
	"planned_values":{"outputs":{"unmanaged":{"value":["rulesets[main]","rulesets[Main]"]}}}}`
	got, err = Unmanaged([]byte(js), RepoStack("a"))
	if err != nil || !slices.Equal(got, []string{"rulesets[main]"}) {
		t.Fatalf("Unmanaged = %q, %v", got, err)
	}
}

func TestClassify_Changes(t *testing.T) {
	if got := planChanges([]byte(jsonOutputsOnly)); len(got) != 0 {
		t.Errorf("outputs-only: %q", got)
	}
	if got := planChanges([]byte(jsonUpdateRepo)); !slices.Equal(got, []string{"module.repository.github_repository.this (update)"}) {
		t.Errorf("update: %q", got)
	}
	if got := planChanges([]byte(strings.Replace(jsonImportRepo, "%s", "[]", 1))); !slices.Equal(got, []string{"module.repository.github_repository.this (import)"}) {
		t.Errorf("import: %q", got)
	}
	// The plan-time guards never count.
	guard := `{"resource_changes":[{"address":"terraform_data.schema","mode":"managed","type":"terraform_data","name":"schema","change":{"actions":["create"]}},{"address":"module.organization.terraform_data.guard","mode":"managed","type":"terraform_data","name":"guard","change":{"actions":["create"]}}]}`
	if got := planChanges([]byte(guard)); len(got) != 0 {
		t.Errorf("guards: %q", got)
	}
}

func TestCheckRequire(t *testing.T) {
	create := Result{AdoptClean: false, Offending: []string{"module.repository.github_repository.this (create)"},
		CreatesRepo: true, Changes: []string{"module.repository.github_repository.this (create)"}}
	createImport := create
	createImport.Changes = append(slices.Clone(create.Changes), "module.repository.github_repository_ruleset.this[\"main\"] (import)")
	for _, tc := range []struct {
		name, req string
		res       Result
		ok        bool
		reason    string
	}{
		{"adopt-clean clean", RequireAdoptClean, Result{AdoptClean: true, Changes: []string{"m.r (import)"}}, true, ""},
		{"adopt-clean unmanaged", RequireAdoptClean, Result{AdoptClean: true, Unmanaged: []string{"rulesets[z]"}}, false, "live-not-in-yaml=1"},
		{"adopt-clean creates repo", RequireAdoptClean, create, false, "CREATES REPOSITORY"},
		{"adopt-clean offending", RequireAdoptClean, Result{AdoptClean: false, Offending: []string{"a.b", "c.d"}}, false, "not adopt-clean (2 offending)"},
		{"adopt-clean all", RequireAdoptClean, Result{CreatesRepo: true, Unmanaged: []string{"x[y]"},
			Offending: []string{"module.repository.github_repository.this (create)", "a.b"}}, false, "CREATES REPOSITORY; live-not-in-yaml=1; not adopt-clean (1 offending)"},
		{"no-changes outputs only", RequireNoChanges, Result{AdoptClean: true}, true, ""},
		{"no-changes update", RequireNoChanges, Result{Changes: []string{"module.repository.github_repository.this (update)"}}, false, "1 resource changes"},
		{"no-changes unmanaged", RequireNoChanges, Result{AdoptClean: true, Unmanaged: []string{"a[b]", "c[d]"}}, false, "live-not-in-yaml=2"},
		{"no-changes creates repo", RequireNoChanges, create, false, "CREATES REPOSITORY"},
		{"creates-repo ok", RequireCreatesRepo, create, true, ""},
		{"creates-repo import", RequireCreatesRepo, createImport, false, "imports 1"},
		{"creates-repo none", RequireCreatesRepo, Result{AdoptClean: true}, false, "no repository create"},
		{"creates-repo delete", RequireCreatesRepo, Result{CreatesRepo: true, Changes: []string{"module.repository.github_repository.this (create)", "x.y (delete)"}}, false, "deletes 1"},
		{"creates-repo unmanaged", RequireCreatesRepo, Result{CreatesRepo: true, Unmanaged: []string{"a[b]"}, Changes: []string{"module.repository.github_repository.this (create)"}}, false, "live-not-in-yaml=1"},
	} {
		ok, reason := CheckRequire(tc.req, tc.res)
		if ok != tc.ok || reason != tc.reason {
			t.Errorf("%s: CheckRequire = %v %q, want %v %q", tc.name, ok, reason, tc.ok, tc.reason)
		}
	}
}

// The first v0.5.0 plan of an existing repository imports the Pages and
// alerts resources and changes nothing: adopt-clean, but not no-changes.
func TestCheckRequire_ImportsOnlyPlan(t *testing.T) {
	clean, offending := Classify(importsOnlyPlan(), StateOnly)
	res := Result{AdoptClean: clean, Offending: offending, Changes: planChanges(importsOnlyPlan())}
	if want := []string{pagesAddress + " (import)", alertsAddress + " (import)"}; !slices.Equal(res.Changes, want) {
		t.Fatalf("changes %q, want %q", res.Changes, want)
	}
	if ok, reason := CheckRequire(RequireNoChanges, res); ok || reason != "2 resource changes" {
		t.Errorf("no-changes = %v %q, want false %q", ok, reason, "2 resource changes")
	}
	if ok, reason := CheckRequire(RequireAdoptClean, res); !ok || reason != "" {
		t.Errorf("adopt-clean = %v %q, want true", ok, reason)
	}
}

func optRequire(req string) Options {
	o := DefaultOptions()
	o.Require = req
	return o
}

// A failed gate is never dropped when another stack fails: one stack's
// state lock (temporary) and another's failed gate make an error that is
// both, so the CLI exits 1, not 75.
func TestPlanAll_GateFailureKeptWithStackErrors(t *testing.T) {
	e := setup(t)
	shows(t, e, map[string]string{"b.json": jsonCreateRepo, "b.txt": txtCreateRepo})
	cfg := userTree(t, "a", "b")
	script(t, e, "plan", 1, "", lockOutputs()["plain"], 1)
	_, err := PlanAll(cfg, 1, optRequire(RequireAdoptClean))
	var ge *GateError
	var le *LockedError
	if !errors.As(err, &ge) || !errors.As(err, &le) {
		t.Fatalf("err %T %v, want a *GateError and a *LockedError", err, err)
	}
	if !slices.Equal(ge.Failed, []string{"repos/b"}) {
		t.Errorf("failed %q", ge.Failed)
	}
}

func TestRequire_CreatesRepository(t *testing.T) {
	e := setup(t)
	shows(t, e, map[string]string{"x.json": jsonCreateRepo, "x.txt": txtCreateRepo})
	cfg := userTree(t, "x")
	pf := filepath.Join(cfg.Dir, ".plans", "repos", "x.tfplan")
	sumPath := filepath.Join(cfg.Dir, SummaryFile)

	// (a) plan-all without a gate: the suffix is in summary.txt.
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got, want := withoutDigest(t, string(mustRead(t, sumPath))), "repos/x: Plan: 1 to add, 0 to change, 0 to destroy. CREATES REPOSITORY\n# retries: 0, waited: 0s\n"; got != want {
		t.Errorf("(a) summary.txt\n%q\nwant\n%q", got, want)
	}

	// (b) plan-all --require adopt-clean fails on it and keeps no plan.
	_, err := PlanAll(cfg, 1, optRequire(RequireAdoptClean))
	var ge *GateError
	if !errors.As(err, &ge) {
		t.Fatalf("(b) err %v, want *GateError", err)
	}
	if !strings.Contains(stderrText(), "repos/x: gate adopt-clean failed: CREATES REPOSITORY\n") {
		t.Errorf("(b) stderr %q", stderrText())
	}
	if exists(pf) {
		t.Error("(b) plan file kept after a failed gate")
	}
	if sum := string(mustRead(t, sumPath)); !slices.Contains(strings.Split(sum, "\n"), "repos/x: error: gate adopt-clean failed: CREATES REPOSITORY") {
		t.Errorf("(b) summary.txt\n%s", sum)
	}

	// (c) plan without a gate: the suffix is in the result, the plan kept.
	res, err := Plan(cfg, RepoStack("x"), DefaultOptions())
	if err != nil || res.Summary != "Plan: 1 to add, 0 to change, 0 to destroy. CREATES REPOSITORY" || !res.CreatesRepo {
		t.Errorf("(c) summary %q creates %v err %v", res.Summary, res.CreatesRepo, err)
	}
	if !exists(pf) {
		t.Fatal("(c) plan file not kept")
	}

	// (d) plan --require creates-repo passes.
	res, err = Plan(cfg, RepoStack("x"), optRequire(RequireCreatesRepo))
	if err != nil || !strings.HasSuffix(res.Summary, " CREATES REPOSITORY") || !exists(pf) {
		t.Errorf("(d) summary %q err %v plan kept %v", res.Summary, err, exists(pf))
	}

	// (e) plan --require adopt-clean fails inside Plan: no plan, the summary
	// line says so, and apply has nothing to apply.
	_, err = Plan(cfg, RepoStack("x"), optRequire(RequireAdoptClean))
	if !errors.As(err, &ge) {
		t.Fatalf("(e) err %v, want *GateError", err)
	}
	if exists(pf) {
		t.Error("(e) plan file kept after a failed gate")
	}
	if sum := string(mustRead(t, sumPath)); !slices.Contains(strings.Split(sum, "\n"), "repos/x: error: gate adopt-clean failed: CREATES REPOSITORY") {
		t.Errorf("(e) summary.txt\n%s", sum)
	}
	n := len(readCalls(t, e.tfLog))
	if err := Apply(cfg, RepoStack("x"), DefaultOptions()); err == nil || !strings.Contains(err.Error(), "repos/x: no saved plan at") {
		t.Fatalf("(e) apply: %v", err)
	}
	for _, c := range readCalls(t, e.tfLog)[n:] {
		if c.sub() == "apply" {
			t.Fatal("(e) terraform apply ran")
		}
	}
}

func TestRequireFailureLeavesNothingToApply(t *testing.T) {
	for _, tc := range []struct {
		name    string
		repos   []string
		wantErr bool
	}{
		{"b fails", []string{"a", "b"}, true},
		{"control: a only", []string{"a"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			shows(t, e, map[string]string{
				"a.json": strings.Replace(jsonImportRepo, "%s", "[]", 1), "a.txt": txtImportRepo,
				"b.json": strings.Replace(jsonImportRepo, "%s", `["rulesets[z]"]`, 1), "b.txt": txtImportRepo,
			})
			cfg := userTree(t, tc.repos...)
			_, err := PlanAll(cfg, 2, optRequire(RequireAdoptClean))
			var ge *GateError
			if tc.wantErr != errors.As(err, &ge) {
				t.Fatalf("plan-all err %v", err)
			}
			if !exists(filepath.Join(cfg.Dir, ".plans", "repos", "a.tfplan")) {
				t.Fatal("a's passing plan was removed")
			}
			n := len(readCalls(t, e.tfLog))
			err = ApplyAll(cfg, DefaultOptions())
			var applies []string
			for _, c := range readCalls(t, e.tfLog)[n:] {
				if c.sub() == "apply" {
					applies = append(applies, filepath.Base(c.args[len(c.args)-1]))
				}
			}
			if tc.wantErr {
				if exists(filepath.Join(cfg.Dir, ".plans", "repos", "b.tfplan")) {
					t.Error("b's plan kept after a failed gate")
				}
				if err == nil || !strings.Contains(err.Error(), "the last plan of repos/b failed") {
					t.Fatalf("apply-all err %v", err)
				}
				if len(applies) != 0 {
					t.Fatalf("applied %q", applies)
				}
				return
			}
			if err != nil || !slices.Equal(applies, []string{"a.tfplan"}) {
				t.Fatalf("control: apply-all err %v applied %q", err, applies)
			}
		})
	}
}

// A summary line longer than bufio.Scanner's 64 KiB token limit (a long
// error) does not stop apply-all reading early: the error line after it is
// seen, and nothing is applied.
func TestApplyAll_LongSummaryLine(t *testing.T) {
	e := setup(t)
	shows(t, e, map[string]string{"a.json": jsonCreateRepo, "a.txt": txtCreateRepo})
	cfg := userTree(t, "a", "b")
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	sum := "repos/a: Plan: 1 to add, 0 to change, 0 to destroy. CREATES REPOSITORY\n" +
		"repos/b: error: " + strings.Repeat("x", 70*1024) + "\n# retries: 0, waited: 0s\n"
	if err := os.WriteFile(filepath.Join(cfg.Dir, SummaryFile), []byte(sum), 0o644); err != nil {
		t.Fatal(err)
	}
	n := len(readCalls(t, e.tfLog))
	err := ApplyAll(cfg, DefaultOptions())
	if err == nil {
		t.Fatal("apply-all passed a summary with an error line")
	}
	for _, c := range readCalls(t, e.tfLog)[n:] {
		if c.sub() == "apply" {
			t.Fatalf("applied %v", c.args)
		}
	}
}

func TestPlanAllRequire_OutputsOnlyPasses(t *testing.T) {
	e := setup(t)
	shows(t, e, map[string]string{"a.json": jsonOutputsOnly, "a.txt": txtOutputsOnly, "b.json": jsonOutputsOnly, "b.txt": txtOutputsOnly})
	cfg := userTree(t, "a", "b")
	if _, err := PlanAll(cfg, 2, optRequire(RequireNoChanges)); err != nil {
		t.Fatal(err)
	}
}

func TestPlanAllRequire_ResourceUpdateFails(t *testing.T) {
	e := setup(t)
	shows(t, e, map[string]string{"a.json": jsonOutputsOnly, "a.txt": txtOutputsOnly, "b.json": jsonUpdateRepo, "b.txt": txtUpdateRepo})
	cfg := userTree(t, "a", "b")
	_, err := PlanAll(cfg, 2, optRequire(RequireNoChanges))
	var ge *GateError
	if !errors.As(err, &ge) || !slices.Equal(ge.Failed, []string{"repos/b"}) || ge.Require != RequireNoChanges {
		t.Fatalf("err %v (%+v)", err, ge)
	}
	if !strings.Contains(stderrText(), "repos/b: gate no-changes failed: 1 resource changes\n") {
		t.Errorf("stderr %q", stderrText())
	}
}

// orgDelete is an org plan that deletes <res>.this["x"] with x unmanaged.
func orgDelete(typ, section string) string {
	return `{"format_version":"1.2","resource_changes":[{"address":"module.organization.` + typ + `.this[\"x\"]","mode":"managed","type":"` + typ + `","name":"this","change":{"actions":["delete"],"before":{},"after":null}}],"planned_values":{"outputs":{"unmanaged":{"value":["` + section + `[x]"]}}}}`
}

func TestPlanOrg_RemovedMemberPlansDelete(t *testing.T) {
	for _, c := range []struct{ typ, section string }{
		{"github_membership", "memberships"},
		{"github_team", "teams"},
		{"github_actions_runner_group", "runner_groups"},
		{"github_organization_custom_properties", "custom_properties"},
		// The org root's rulesets section shares its name with the repo
		// root's; the org stack resolves it to the org ruleset address.
		{"github_organization_ruleset", "rulesets"},
	} {
		t.Run(c.section, func(t *testing.T) {
			e := setup(t)
			orgRoutes(e)
			shows(t, e, map[string]string{"org.json": orgDelete(c.typ, c.section), "org.txt": "Plan: 0 to add, 0 to change, 1 to destroy.\n"})
			cfg := tree(t, "org", "", orgFiles(nil))
			res, err := Plan(cfg, OrgStack(), DefaultOptions())
			if err != nil || len(res.Unmanaged) != 0 {
				t.Fatalf("res %+v err %v", res, err)
			}
			if !exists(filepath.Join(cfg.Dir, ".plans", "org.tfplan")) {
				t.Fatal("org plan not kept")
			}
		})
	}
}

func TestPlanOrg_UnlistedLiveMemberFails(t *testing.T) {
	for _, c := range []struct{ section, want string }{
		{"memberships", "live members not in org/members.yaml and not managed in state: x (members are authoritative: add them to members.yaml)"},
		{"teams", "live teams not in org/teams.yaml and not managed in state: x"},
		{"runner_groups", "live runner groups not in org/runner-groups.yaml and not managed in state: x"},
		{"custom_properties", "live custom properties not in org/custom-properties.yaml and not managed in state: x (custom properties are authoritative: add them to custom-properties.yaml)"},
		{"rulesets", "live org rulesets not in org/rulesets.yaml and not managed in state: x (org rulesets are authoritative: add them to rulesets.yaml)"},
	} {
		t.Run(c.section, func(t *testing.T) {
			e := setup(t)
			orgRoutes(e)
			shows(t, e, map[string]string{"org.json": `{"format_version":"1.2","resource_changes":[],"planned_values":{"outputs":{"unmanaged":{"value":["` + c.section + `[x]"]}}}}`})
			cfg := tree(t, "org", "", orgFiles(nil))
			_, err := Plan(cfg, OrgStack(), DefaultOptions())
			if err == nil || !strings.Contains(err.Error(), "org: "+c.want) {
				t.Fatalf("err %v", err)
			}
			if exists(filepath.Join(cfg.Dir, ".plans", "org.tfplan")) {
				t.Fatal("org plan kept")
			}
		})
	}
}

// The org module keys members, teams, team members and runner groups by the
// YAML spelling, so a key whose case alone changed plans a delete of the old
// instance (a membership revoked, a team deleted) and a create or import of
// the new one. The plan fails instead.
func TestPlanOrg_CaseOnlyKeyChangeFails(t *testing.T) {
	rc := func(typ, key, actions, importing string) string {
		return `{"address":"module.organization.` + typ + `.this[\"` + key + `\"]","mode":"managed","type":"` + typ +
			`","name":"this","change":{"actions":` + actions + `,"before":{},"after":{},"importing":` + importing + `}}`
	}
	for _, c := range []struct{ typ, file, newAction, importing string }{
		{"github_membership", "members.yaml", `["no-op"]`, `{"id":"acme-org:Alice"}`},
		{"github_team", "teams.yaml", `["create"]`, `null`},
		{"github_team_members", "teams.yaml", `["create"]`, `null`},
		{"github_actions_runner_group", "runner-groups.yaml", `["update"]`, `{"id":"7"}`},
		// GitHub compares property names case-insensitively (verified
		// against the GitHub REST API on 2026-12-05); a delete would also
		// clear the values on every repository.
		{"github_organization_custom_properties", "custom-properties.yaml", `["create"]`, `null`},
	} {
		t.Run(c.typ, func(t *testing.T) {
			e := setup(t)
			orgRoutes(e)
			js := `{"format_version":"1.2","resource_changes":[` + rc(c.typ, "Alice", `["delete"]`, `null`) + `,` +
				rc(c.typ, "alice", c.newAction, c.importing) + `],"planned_values":{"outputs":{"unmanaged":{"value":[]}}}}`
			shows(t, e, map[string]string{"org.json": js})
			cfg := tree(t, "org", "", orgFiles(nil))
			_, err := Plan(cfg, OrgStack(), DefaultOptions())
			want := "org/" + c.file + " changes the case of Alice to alice only"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err %v, want it to contain %q", err, want)
			}
			if exists(filepath.Join(cfg.Dir, ".plans", "org.tfplan")) {
				t.Fatal("org plan kept")
			}
		})
	}
}

func TestRequireNoChanges_FailsOnExpiringToken(t *testing.T) {
	e := setup(t)
	e.gh.header["GitHub-Authentication-Token-Expiration"] = "2026-12-08 12:00:00 UTC"
	cfg := userTree(t, "a", "b")
	_, err := PlanAll(cfg, 2, optRequire(RequireNoChanges))
	var ge *GateError
	if !errors.As(err, &ge) || !slices.Equal(ge.Failed, []string{"token"}) {
		t.Fatalf("plan-all err %v (%+v)", err, ge)
	}
	if !strings.Contains(stderrText(), `token expires 2026-12-08; rotate it (README "PAT rotation")`) {
		t.Errorf("stderr %q", stderrText())
	}
	for _, l := range strings.Split(string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile))), "\n") {
		if _, rest, _ := strings.Cut(l, ": "); strings.HasPrefix(rest, "error:") {
			t.Errorf("summary line %q", l)
		}
	}
	for _, r := range []string{"a", "b"} {
		if !exists(filepath.Join(cfg.Dir, ".plans", "repos", r+".tfplan")) {
			t.Errorf("%s's plan removed", r)
		}
	}
	if _, err := Plan(cfg, RepoStack("a"), optRequire(RequireNoChanges)); !errors.As(err, &ge) || !slices.Equal(ge.Failed, []string{"token"}) {
		t.Fatalf("plan err %v", err)
	}
	if _, err := PlanAll(cfg, 2, optRequire(RequireAdoptClean)); err != nil {
		t.Fatalf("adopt-clean: %v", err)
	}
	if _, err := Plan(cfg, RepoStack("a"), optRequire(RequireAdoptClean)); err != nil {
		t.Fatalf("adopt-clean plan: %v", err)
	}
	delete(e.gh.header, "GitHub-Authentication-Token-Expiration")
	if _, err := PlanAll(cfg, 2, optRequire(RequireNoChanges)); err != nil {
		t.Fatalf("no header: %v", err)
	}
}

func TestSummary_TokenWarningComment(t *testing.T) {
	e := setup(t)
	e.gh.header["GitHub-Authentication-Token-Expiration"] = "2026-12-20 12:00:00 UTC"
	cfg := userTree(t, "a")
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	want := "repos/a: No changes.\n# warning: the GitHub token expires on 2026-12-20 (within 30 days)\n# retries: 0, waited: 0s\n"
	if got := withoutDigest(t, string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile)))); got != want {
		t.Fatalf("summary.txt\n%q\nwant\n%q", got, want)
	}
	// A later single-stack plan keeps both comment lines last (and drops
	// the digest trailer).
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile))); got != want {
		t.Fatalf("after plan: summary.txt\n%q\nwant\n%q", got, want)
	}
}

func TestRename_RewritesUnsupportedLines(t *testing.T) {
	for _, tc := range []struct{ to, want string }{
		{"b", "repos/b: x\nrepos/c: y\n"},
		{"z", "repos/c: y\nrepos/z: x\n"}, // sorted
	} {
		t.Run(tc.to, func(t *testing.T) {
			setup(t)
			cfg := tree(t, "user", "", map[string]string{"repos/a.yaml": "@repo description: d\n", "unsupported.txt": "repos/a: x\nrepos/c: y\n"})
			git(t, cfg.Dir, "init", "-q")
			git(t, cfg.Dir, "add", "-A")
			if err := Rename(cfg, "a", tc.to); err != nil {
				t.Fatal(err)
			}
			if got := string(mustRead(t, filepath.Join(cfg.Dir, "unsupported.txt"))); got != tc.want {
				t.Fatalf("unsupported.txt %q, want %q", got, tc.want)
			}
		})
	}
	setup(t)
	cfg := tree(t, "user", "", map[string]string{"repos/a.yaml": "@repo description: d\n"})
	git(t, cfg.Dir, "init", "-q")
	git(t, cfg.Dir, "add", "-A")
	if err := Rename(cfg, "a", "b"); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(cfg.Dir, "unsupported.txt")) {
		t.Fatal("rename created unsupported.txt")
	}
}

// A stack that fails after `terraform plan -out` already wrote its plan must
// not leave that plan for `apply --org` / `apply --repo`, which only check the
// file exists.
func TestPlanAll_StackErrorRemovesPlanFile(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	vanished := mustRead(t, filepath.Join(mustAbs(t, "testdata/plans"), "vanished.json"))
	shows(t, e, map[string]string{
		"org.json":      `{"format_version":"1.2","resource_changes":[],"planned_values":{"outputs":{"unmanaged":{"value":["memberships[x]"]}}}}`,
		"vanished.json": string(vanished),
	})
	cfg := tree(t, "org", "", orgFiles(map[string]string{
		"repos/vanished.yaml": "@repo description: v\n",
		"repos/good.yaml":     "@repo description: g\n",
	}))
	e.seed(t, "github/acme-org/repos/vanished.tfstate", stateWithRepo)

	if _, err := PlanAll(cfg, 2, DefaultOptions()); err == nil {
		t.Fatal("plan-all: want an error")
	}
	plans := filepath.Join(cfg.Dir, ".plans")
	for _, p := range []string{"org.tfplan", "repos/vanished.tfplan"} {
		if exists(filepath.Join(plans, p)) {
			t.Errorf("%s kept for a failed stack", p)
		}
	}
	if !exists(filepath.Join(plans, "repos", "good.tfplan")) {
		t.Error("the healthy stack's plan was removed")
	}
	lines := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile)))
	for _, p := range []string{"org: error:", "repos/vanished: error:"} {
		if !strings.Contains("\n"+lines, "\n"+p) {
			t.Errorf("summary lacks a %q line:\n%s", p, lines)
		}
	}

	before := countSub(t, e, "apply")
	for _, s := range []Stack{OrgStack(), RepoStack("vanished")} {
		err := Apply(cfg, s, DefaultOptions())
		if err == nil || !strings.Contains(err.Error(), "no saved plan") {
			t.Errorf("apply %s: err %v", StackName(s), err)
		}
	}
	if n := countSub(t, e, "apply"); n != before {
		t.Errorf("terraform apply ran %d times", n-before)
	}
}

// actionsPermsChange is a github_actions_organization_permissions resource
// change as `tofu show -json` prints it: before and after are the provider's
// full attribute objects (v6.13.0 Read stores enabled_repositories_config as
// [] unless the live org is on selected with repositories).
func actionsPermsChange(actions, before, after string) string {
	return `{"address":"module.organization.github_actions_organization_permissions.this","mode":"managed",` +
		`"type":"github_actions_organization_permissions","name":"this","change":{"actions":` + actions +
		`,"before":` + before + `,"after":` + after + `,"importing":null}}`
}

func actionsPerms(enabled, config string) string {
	return `{"allowed_actions":"all","allowed_actions_config":[],"enabled_repositories":"` + enabled +
		`","enabled_repositories_config":` + config + `,"id":"acme-org","sha_pinning_required":false}`
}

// The provider's update PUTs enabled_repositories selected before it sends
// the repository list, and fails when the list is empty: GitHub is left on
// selected with whatever list it holds. The org plan refuses such a change.
func TestOrgActionsSelectedSwitch(t *testing.T) {
	const want = "switching org Actions to selected repositories is not supported from YAML; set it in GitHub, then re-export"
	withRepos := `[{"repository_ids":[101,202]}]`
	for _, c := range []struct {
		name, change string
		fail         bool
	}{
		{"all to selected", actionsPermsChange(`["update"]`, actionsPerms("all", `[]`), actionsPerms("selected", `[]`)), true},
		{"none to selected", actionsPermsChange(`["update"]`, actionsPerms("none", `[]`), actionsPerms("selected", `[]`)), true},
		{"create on selected", actionsPermsChange(`["create"]`, `null`, actionsPerms("selected", `[]`)), true},
		{"selected with empty list, other change", actionsPermsChange(`["update"]`,
			actionsPerms("selected", `[]`), strings.Replace(actionsPerms("selected", `[]`), `"allowed_actions":"all"`, `"allowed_actions":"local_only"`, 1)), true},
		{"selected with no repository_ids", actionsPermsChange(`["update"]`,
			actionsPerms("selected", `[{"repository_ids":[]}]`), strings.Replace(actionsPerms("selected", `[{"repository_ids":[]}]`), `"allowed_actions":"all"`, `"allowed_actions":"local_only"`, 1)), true},
		{"adopted selected, no-op", actionsPermsChange(`["no-op"]`, actionsPerms("selected", withRepos), actionsPerms("selected", withRepos)), false},
		{"adopted selected, other change", actionsPermsChange(`["update"]`,
			actionsPerms("selected", withRepos), strings.Replace(actionsPerms("selected", withRepos), `"allowed_actions":"all"`, `"allowed_actions":"local_only"`, 1)), false},
		{"selected to all", actionsPermsChange(`["update"]`, actionsPerms("selected", withRepos), actionsPerms("all", withRepos)), false},
		{"all to none", actionsPermsChange(`["update"]`, actionsPerms("all", `[]`), actionsPerms("none", `[]`)), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := parsePlan([]byte(`{"format_version":"1.2","resource_changes":[` + c.change + `]}`))
			if err != nil {
				t.Fatal(err)
			}
			err = orgActionsSelectedSwitch(p)
			if c.fail != (err != nil) || (err != nil && !strings.Contains(err.Error(), want)) {
				t.Fatalf("err %v, want failure %v", err, c.fail)
			}
		})
	}
}

// The refusal fails the org plan, so the stack's summary line carries it and
// no plan file is kept for apply.
func TestPlanOrg_ActionsSelectedSwitchFails(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	js := `{"format_version":"1.2","resource_changes":[` +
		actionsPermsChange(`["update"]`, actionsPerms("all", `[]`), actionsPerms("selected", `[]`)) +
		`],"planned_values":{"outputs":{"unmanaged":{"value":[]}}}}`
	shows(t, e, map[string]string{"org.json": js})
	cfg := tree(t, "org", "", orgFiles(nil))
	_, err := Plan(cfg, OrgStack(), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "switching org Actions to selected repositories is not supported from YAML") {
		t.Fatalf("err %v", err)
	}
	if exists(filepath.Join(cfg.Dir, ".plans", "org.tfplan")) {
		t.Fatal("org plan kept")
	}
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err == nil {
		t.Fatal("plan-all: want an error")
	}
	if s := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile))); !strings.Contains(s, "org: error: ") || !strings.Contains(s, "switching org Actions to selected") {
		t.Errorf("summary %q", s)
	}
}

// repoChange is a module.repository.github_repository.this resource change
// as `tofu show -json` prints it. replacePaths and actionReason are raw JSON
// (empty leaves them out), as OpenTofu writes them for a replace: change
// .replace_paths and the resource's action_reason.
func repoChange(actions, before, after, replacePaths, actionReason string) string {
	rc := `{"address":"module.repository.github_repository.this","mode":"managed","type":"github_repository","name":"this",` +
		`"change":{"actions":` + actions + `,"before":` + before + `,"after":` + after + `,"after_unknown":{}`
	if replacePaths != "" {
		rc += `,"replace_paths":` + replacePaths
	}
	rc += `}`
	if actionReason != "" {
		rc += `,"action_reason":"` + actionReason + `"`
	}
	return rc + `}`
}

func repoPlan(changes ...string) string {
	return `{"format_version":"1.2","resource_changes":[` + strings.Join(changes, ",") +
		`],"planned_values":{"outputs":{"unmanaged":{"value":[]}}}}`
}

const (
	repoBefore     = `{"name":"demo","archived":false,"fork":"false","source_owner":"","source_repo":"","archive_on_destroy":true}`
	repoAfterFork  = `{"name":"demo","archived":false,"fork":"true","source_owner":"upstream","source_repo":"demo","archive_on_destroy":true}`
	repoAfterTopic = `{"name":"demo","archived":false,"fork":"false","source_owner":"","source_repo":"","archive_on_destroy":true,"topics":["x"]}`
)

// archive_on_destroy turns the delete half of a replace into an archive, and
// the create half then fails on the taken name; a plain delete would
// archive the repository too. No plan that deletes a github_repository, alone
// or in a replace, is ever kept for apply.
func TestRepositoryDestroyed(t *testing.T) {
	const tail = "Change repos/demo.yaml back; to retire a repository set archived: true; re-creating or deleting a repository is a manual owner action outside github-yaml"
	for _, c := range []struct {
		name, change string
		want         []string // substrings of the error; nil: no error
	}{
		{"replace forced by fork attributes",
			repoChange(`["delete","create"]`, repoBefore, repoAfterFork, `[["fork"],["source_owner"],["source_repo"]]`, "replace_because_cannot_update"),
			[]string{"the plan would replace repository jdoe/demo (delete, then create) because fork, source_owner, source_repo cannot change in place;",
				"with archive_on_destroy the delete archives jdoe/demo and the create then fails on the taken name", tail}},
		{"create before destroy",
			repoChange(`["create","delete"]`, repoBefore, repoAfterFork, `[["fork"]]`, "replace_because_cannot_update"),
			[]string{"the plan would replace repository jdoe/demo (delete, then create) because fork cannot change in place;", tail}},
		{"nested replace path names its top attribute",
			repoChange(`["delete","create"]`, repoBefore, repoAfterFork, `[["template",0,"owner"]]`, "replace_because_cannot_update"),
			[]string{"because template cannot change in place;"}},
		{"tainted",
			repoChange(`["delete","create"]`, repoBefore, repoBefore, ``, "replace_because_tainted"),
			[]string{"the plan would replace repository jdoe/demo (delete, then create) because the state marks it tainted (a create that failed part-way, or a manual taint);",
				"with archive_on_destroy the delete archives jdoe/demo and the create then fails on the taken name; " +
					"if GitHub has the repository (a create that failed part-way; check as the owner, since a token outside its selection gets 404), " +
					"add it to the selection of every fine-grained PAT that reads or writes it, then run github-yaml untaint --repo demo; " +
					"if GitHub does not have it, run github-yaml forget --repo demo --reason other --tainted-no-id"}},
		{"replace with no forcing attribute",
			repoChange(`["delete","create"]`, repoBefore, repoBefore, ``, "replace_by_request"),
			[]string{"the plan would replace repository jdoe/demo (delete, then create); the plan names no forcing attribute (action_reason replace_by_request);", tail}},
		{"plain delete",
			repoChange(`["delete"]`, repoBefore, `null`, ``, "delete_because_no_resource_config"),
			[]string{"the plan would delete repository jdoe/demo (action_reason delete_because_no_resource_config); github-yaml never deletes a repository;", tail}},
		{"delete of an archived repository",
			repoChange(`["delete"]`, `{"name":"demo","archived":true}`, `null`, ``, ""),
			[]string{"the plan would delete repository jdoe/demo; github-yaml never deletes a repository;"}},
		{"in-place update", repoChange(`["update"]`, repoBefore, repoAfterTopic, ``, ""), nil},
		{"archive in place", repoChange(`["update"]`, repoBefore, strings.Replace(repoBefore, `"archived":false`, `"archived":true`, 1), ``, ""), nil},
		{"create", repoChange(`["create"]`, `null`, repoBefore, ``, ""), nil},
		{"forget", repoChange(`["forget"]`, repoBefore, `null`, ``, ""), nil},
		{"no-op", repoChange(`["no-op"]`, repoBefore, repoBefore, ``, ""), nil},
		{"replace of another resource", `{"address":"module.repository.github_repository_deploy_key.this[\"ci\"]","mode":"managed",` +
			`"type":"github_repository_deploy_key","name":"this","change":{"actions":["delete","create"],"before":{},"after":{}}}`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := parsePlan([]byte(repoPlan(c.change)))
			if err != nil {
				t.Fatal(err)
			}
			err = repositoryDestroyed(p, "jdoe", RepoStack("demo"))
			if c.want == nil {
				if err != nil {
					t.Fatalf("err %v, want none", err)
				}
				return
			}
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("err %q\nlacks %q", err, w)
				}
			}
			if strings.Contains(err.Error(), "clearing the taint is a manual owner action") {
				t.Errorf("err %q still calls clearing the taint a manual action", err)
			}
			// --log summary keeps a stack error's first line up to its first
			// quote character: the refusal is one line without quotes.
			if s := err.Error(); strings.ContainsAny(s, "\"`\n") {
				t.Errorf("err %q has a quote or a newline", s)
			}
		})
	}
}

// The gate fails the stack's plan in Plan and plan-all, with or without
// --classify and --log summary (the CI flags): no plan file is kept, the
// summary line carries the whole refusal, apply finds no saved plan, and a
// replace is never reported as a vanished repository.
func TestPlan_RepositoryReplaceOrDeleteFails(t *testing.T) {
	for _, c := range []struct{ name, change, want string }{
		{"replace", repoChange(`["delete","create"]`, repoBefore, repoAfterFork, `[["fork"]]`, "replace_because_cannot_update"),
			"the plan would replace repository jdoe/demo (delete, then create) because fork cannot change in place;"},
		{"delete", repoChange(`["delete"]`, repoBefore, `null`, ``, "delete_because_no_resource_config"),
			"the plan would delete repository jdoe/demo (action_reason delete_because_no_resource_config);"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			shows(t, e, map[string]string{"demo.json": repoPlan(c.change)})
			cfg := tree(t, "user", "", map[string]string{
				"repos/demo.yaml": "@repo description: d\n",
				"repos/good.yaml": "@repo description: g\n",
			})
			e.seed(t, "github/jdoe/repos/demo.tfstate", stateWithRepo)
			plans := filepath.Join(cfg.Dir, ".plans")
			const end = "re-creating or deleting a repository is a manual owner action outside github-yaml"

			_, err := Plan(cfg, RepoStack("demo"), DefaultOptions())
			var ve *VanishedError
			if err == nil || errors.As(err, &ve) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("plan: err %v", err)
			}
			if exists(filepath.Join(plans, "repos", "demo.tfplan")) {
				t.Fatal("plan: plan file kept")
			}

			opt := DefaultOptions()
			opt.Classify, opt.Log = true, LogSummary
			if _, err := PlanAll(cfg, 2, opt); err == nil || !strings.Contains(err.Error(), end) {
				t.Fatalf("plan-all: err %v", err)
			}
			if exists(filepath.Join(plans, "repos", "demo.tfplan")) {
				t.Error("plan-all: plan file kept")
			}
			if !exists(filepath.Join(plans, "repos", "good.tfplan")) {
				t.Error("plan-all: the healthy stack's plan was removed")
			}
			sum := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile)))
			var line string
			for l := range strings.SplitSeq(sum, "\n") {
				if strings.HasPrefix(l, "repos/demo: ") {
					line = l
				}
			}
			if !strings.HasPrefix(line, "repos/demo: error: ") || !strings.Contains(line, c.want) || !strings.HasSuffix(line, end) {
				t.Errorf("summary line %q", line)
			}
			if err := Apply(cfg, RepoStack("demo"), DefaultOptions()); err == nil || !strings.Contains(err.Error(), "no saved plan") {
				t.Errorf("apply: err %v", err)
			}
			if err := ApplyAll(cfg, DefaultOptions()); err == nil {
				t.Error("apply-all after a failed plan-all: want an error")
			}
			if n := countSub(t, e, "apply"); n != 0 {
				t.Errorf("terraform apply ran %d times", n)
			}
		})
	}
}

// Custom property values are authoritative while org/custom-properties.yaml
// exists, and git is the source of truth: a live value of a property the
// file defines that neither the repo file nor defaults.yaml sets, and that
// the stack's state does not hold, is cleared by the API step (the plan
// records it in the API diff). A required property's value cannot be
// cleared on GitHub: one equal to its default_value passes (how GitHub
// reports such a value is not verified live), any other fails the plan
// before tofu runs. A value the YAML sets, an enterprise-level property's
// value and any value without the file are left alone.
func TestRepoPropertyClears(t *testing.T) {
	const defs = "@custom-properties tier:\n  value_type: single_select\n  allowed_values: [prod, internal]\n  required: true\n  default_value: internal\n" +
		"team:\n  value_type: string\n" +
		"langs:\n  value_type: multi_select\n  allowed_values: [go, dart]\n"
	// stateTeam is a repo stack whose state manages the value of team.
	stateTeam := strings.Replace(stateWithRepo, `"resources":[`,
		`"resources":[{"mode":"managed","type":"github_repository_custom_property","name":"this","module":"module.repository","instances":[{"index_key":"team","attributes":{"property_name":"team","property_value":["infra"]}}]},`, 1)
	for _, tc := range []struct {
		name, live, repoFile, defaults string
		noOrgFile                      bool
		state                          string
		clears                         []string
		wantErr                        string
	}{
		{name: "unlisted live values are cleared", live: `[{"property_name":"team","value":"infra"},{"property_name":"langs","value":["go","dart"]}]`,
			clears: []string{"langs", "team"}},
		{name: "required default-only value passes", live: `[{"property_name":"tier","value":"internal"}]`},
		{name: "required non-default unlisted value fails", live: `[{"property_name":"tier","value":"prod"},{"property_name":"team","value":"infra"}]`,
			wantErr: "repos/demo: live values of required custom properties not in the repo file or defaults.yaml: tier=prod (GitHub cannot clear the value of a required property: set it in repos/demo.yaml or defaults.yaml)"},
		{name: "value set in the repo file passes", live: `[{"property_name":"team","value":"infra"}]`, repoFile: "custom_properties: {team: core}\n"},
		{name: "value set in defaults passes", live: `[{"property_name":"team","value":"infra"}]`, defaults: "@repo custom_properties: {team: core}\n"},
		{name: "value nulled over defaults, not in state, is cleared", live: `[{"property_name":"team","value":"infra"}]`,
			repoFile: "custom_properties: {team: null}\n", defaults: "@repo custom_properties: {team: core}\n", clears: []string{"team"}},
		// An archived repository ignores defaults.yaml: a live value only
		// defaults.yaml sets is not in the effective YAML, and not in state,
		// so it is cleared.
		{name: "archived repo, value from defaults, not in state, is cleared", live: `[{"property_name":"team","value":"infra"}]`,
			repoFile: "archived: true\n", defaults: "@repo custom_properties: {team: infra}\n", clears: []string{"team"}},
		{name: "enterprise property passes", live: `[{"property_name":"cost_center","value":"cc-1"}]`},
		{name: "null value passes", live: `[{"property_name":"team","value":null}]`},
		{name: "no org file passes", live: `[{"property_name":"team","value":"infra"}]`, noOrgFile: true},
		// A value the state manages that the YAML no longer sets is the
		// planned delete (unsafe), not cleared again by the step: removed
		// from the repo file, nulled over defaults.yaml, or dropped by
		// archiving.
		{name: "value in state, removed from YAML is not cleared (plan deletes it)", live: `[{"property_name":"team","value":"infra"}]`, state: stateTeam},
		{name: "value in state, nulled over defaults is not cleared (plan deletes it)", live: `[{"property_name":"team","value":"infra"}]`, state: stateTeam,
			repoFile: "custom_properties: {team: null}\n", defaults: "@repo custom_properties: {team: core}\n"},
		{name: "value in state does not cover another unlisted value", live: `[{"property_name":"team","value":"infra"},{"property_name":"langs","value":["go"]}]`, state: stateTeam,
			clears: []string{"langs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			liveRepo(e, "acme-org", "demo")
			e.gh.routes["/repos/acme-org/demo/properties/values"] = tc.live
			files := orgFiles(map[string]string{
				"org/custom-properties.yaml": defs,
				"repos/demo.yaml":            "@repo description: d\n" + tc.repoFile,
			})
			if tc.defaults != "" {
				files["defaults.yaml"] = tc.defaults
			}
			if tc.noOrgFile {
				delete(files, "org/custom-properties.yaml")
			}
			if tc.state != "" {
				e.seed(t, "github/acme-org/repos/demo.tfstate", tc.state)
			}
			cfg := tree(t, "org", "", files)
			_, err := Plan(cfg, RepoStack("demo"), DefaultOptions())
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("plan err = %v, want %q", err, tc.wantErr)
				}
				if n := countSub(t, e, "plan"); n != 0 {
					t.Errorf("tofu plan ran %d times", n)
				}
				if exists(filepath.Join(cfg.Dir, APIFile(RepoStack("demo")))) {
					t.Error("API diff left after a failed plan")
				}
				return
			}
			if err != nil {
				t.Fatalf("plan: %v", err)
			}
			d, err := apistep.Load(filepath.Join(cfg.Dir, APIFile(RepoStack("demo"))))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, c := range d.ClearProperties {
				got = append(got, c.Name)
			}
			if !slices.Equal(got, tc.clears) {
				t.Fatalf("clears %q, want %q", got, tc.clears)
			}
		})
	}
}

// The clears reuse the values the import resolution read: one GET of
// /repos/{o}/{r}/properties/values per repo plan, also when a live value is
// a candidate to look at.
func TestRepoPropertyClears_ReadsValuesOnce(t *testing.T) {
	e := setup(t)
	liveRepo(e, "acme-org", "demo")
	orgRoutes(e)
	e.gh.routes["/repos/acme-org/demo/properties/values"] = `[{"property_name":"tier","value":"x"}]`
	cfg := tree(t, "org", "", orgFiles(map[string]string{
		"org/custom-properties.yaml": "@custom-properties tier:\n  value_type: string\n  required: true\n  default_value: x\n",
		"repos/demo.yaml":            "@repo description: d\n",
	}))
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatalf("plan: %v", err)
	}
	var n int
	for _, h := range e.gh.hitsCopy() {
		if h == "/repos/acme-org/demo/properties/values" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("properties/values read %d times, want 1: %q", n, e.gh.hitsCopy())
	}
}

// Custom properties are opt-in: without org/custom-properties.yaml no plan
// asks GitHub for definitions or values (the organization "Custom
// properties" permission is needed only by a config repo that opts in), and
// no imports file gains a custom_properties section.
func TestPlan_CustomPropertiesNotOptedInReadsNothing(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	liveRepo(e, "acme-org", "demo")
	e.gh.routes["/repos/acme-org/demo/properties/values"] = `[{"property_name":"tier","value":"x"}]`
	files := orgFiles(map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	delete(files, "org/custom-properties.yaml")
	cfg := tree(t, "org", "", files)
	for _, s := range []Stack{OrgStack(), RepoStack("demo")} {
		if _, err := Plan(cfg, s, DefaultOptions()); err != nil {
			t.Fatalf("plan %s: %v", StackName(s), err)
		}
		if f := string(mustRead(t, filepath.Join(cfg.Dir, ImportsFile(s)))); strings.Contains(f, "custom_properties") {
			t.Errorf("%s imports file has custom_properties:\n%s", StackName(s), f)
		}
	}
	for _, h := range e.gh.hitsCopy() {
		if strings.Contains(h, "/properties/") {
			t.Errorf("GitHub asked for %s without org/custom-properties.yaml", h)
		}
	}
}

// GitHub compares property names case-insensitively (verified against the
// GitHub REST API on 2026-12-05): a live value reported under another
// spelling of a defined property is that property's value, not an
// enterprise-level one, so an unlisted one is cleared, under the name
// GitHub reported.
func TestRepoPropertyClears_CaseVariantLiveName(t *testing.T) {
	e := setup(t)
	liveRepo(e, "acme-org", "demo")
	e.gh.routes["/repos/acme-org/demo/properties/values"] = `[{"property_name":"TIER","value":"infra"}]`
	cfg := tree(t, "org", "", orgFiles(map[string]string{"repos/demo.yaml": "@repo description: d\n"}))
	if _, err := Plan(cfg, RepoStack("demo"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	d, err := apistep.Load(filepath.Join(cfg.Dir, APIFile(RepoStack("demo"))))
	if err != nil {
		t.Fatal(err)
	}
	if want := []apistep.PropertyClear{{Name: "TIER", Live: []string{"infra"}}}; !reflect.DeepEqual(d.ClearProperties, want) {
		t.Fatalf("clears %+v, want %+v", d.ClearProperties, want)
	}
}

// Org rulesets are opt-in: without org/rulesets.yaml no plan asks GitHub
// for org rulesets (GitHub's permission data lists organization
// Administration write even for reading them), and the org imports file
// has no rulesets section.
func TestPlan_OrgRulesetsNotOptedInReadsNothing(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	e.gh.routes["/orgs/acme-org/rulesets"] = `[{"id":101,"name":"prod-main","target":"branch","source_type":"Organization"}]`
	cfg := tree(t, "org", "", orgFiles(nil))
	if _, err := Plan(cfg, OrgStack(), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if f := string(mustRead(t, filepath.Join(cfg.Dir, ImportsFile(OrgStack())))); strings.Contains(f, "rulesets") {
		t.Errorf("imports file has rulesets:\n%s", f)
	}
	for _, h := range e.gh.hitsCopy() {
		if strings.Contains(h, "/rulesets") {
			t.Errorf("GitHub asked for %s without org/rulesets.yaml", h)
		}
	}
}

// Opted in, the org imports file maps each branch or tag org ruleset's
// name to its ID; a push ruleset is neither read in full nor imported (so
// the root never lists it as unlisted).
func TestPlan_OrgRulesetsOptedInImports(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	e.gh.routes["/orgs/acme-org/rulesets"] = `[{"id":101,"name":"prod-main","target":"branch","source_type":"Organization"},{"id":103,"name":"no-big-files","target":"push","source_type":"Organization"}]`
	e.gh.routes["/orgs/acme-org/rulesets/101"] = `{"id":101,"name":"prod-main","target":"branch","source_type":"Organization","enforcement":"active","conditions":{"ref_name":{"include":["~DEFAULT_BRANCH"],"exclude":[]},"repository_name":{"include":["~ALL"],"exclude":[]}},"rules":[{"type":"deletion"}]}`
	cfg := tree(t, "org", "", orgFiles(map[string]string{
		"org/rulesets.yaml": "@org-rulesets prod-main:\n  rules: {deletion: true}\n  repositories:\n    names: {include: [\"~ALL\"]}\n",
	}))
	if _, err := Plan(cfg, OrgStack(), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	var ids map[string]any
	if err := json.Unmarshal(mustRead(t, filepath.Join(cfg.Dir, ImportsFile(OrgStack()))), &ids); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ids["rulesets"]); got != "map[prod-main:101]" {
		t.Errorf("rulesets = %s, want prod-main only", got)
	}
	for _, h := range e.gh.hitsCopy() {
		if strings.Contains(h, "/rulesets/103") {
			t.Errorf("push ruleset read: %s", h)
		}
	}
}
