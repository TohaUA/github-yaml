package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	repoRulesetAddr = `module.repository.github_repository_ruleset.this["main"]`
	orgRulesetAddr  = `module.organization.github_organization_ruleset.this["prod"]`
	bypassWarn      = "bypass actors not compared: GitHub returns them only to a token with write access to the ruleset"
)

var jdoeActor = []any{map[string]any{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}}

// rulesetChange is one resource_changes entry: an update of a ruleset whose
// read-back has no bypass actors and whose config has jdoeActor, plus the
// extra attributes (nil values delete the key) of before and after, and
// unknown for after_unknown.
func rulesetChange(addr, typ string, actions []string, extraBefore, extraAfter, unknown map[string]any) map[string]any {
	attrs := func(bypass any, extra map[string]any) map[string]any {
		m := map[string]any{"name": "main", "target": "branch", "enforcement": "active", "etag": "e1",
			"node_id": "N1", "ruleset_id": 101, "bypass_actors": bypass,
			"rules": []any{map[string]any{"creation": true, "update": nil}}}
		for k, v := range extra {
			if v == nil {
				delete(m, k)
				continue
			}
			m[k] = v
		}
		return m
	}
	if unknown == nil {
		unknown = map[string]any{}
	}
	return map[string]any{"address": addr, "mode": "managed", "type": typ, "name": "this", "change": map[string]any{
		"actions": actions, "before": attrs([]any{}, extraBefore), "after": attrs(jdoeActor, extraAfter), "after_unknown": unknown}}
}

// planDoc is `tofu show -json` of a plan with the resource changes and, when
// unmanaged is not nil, the root output.
func planDoc(t *testing.T, unmanaged []string, changes ...map[string]any) string {
	t.Helper()
	doc := map[string]any{"format_version": "1.2", "resource_changes": changes}
	if changes == nil {
		doc["resource_changes"] = []any{}
	}
	outs := map[string]any{"ids": map[string]any{"value": map[string]any{}}}
	if unmanaged != nil {
		outs["unmanaged"] = map[string]any{"value": unmanaged}
	}
	doc["planned_values"] = map[string]any{"outputs": outs}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func parse(t *testing.T, js string) planJSON {
	t.Helper()
	p, err := parsePlan([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBypassCandidates(t *testing.T) {
	const repoT, orgT = "github_repository_ruleset", "github_organization_ruleset"
	upd := []string{"update"}
	type m = map[string]any
	for _, c := range []struct {
		name                   string
		typ                    string
		actions                []string
		before, after, unknown m
		want                   bool
		other                  bool
	}{
		{"bypass-only update", repoT, upd, nil, nil, nil, true, false},
		{"org ruleset", orgT, upd, nil, nil, nil, true, false},
		{"before null", repoT, upd, m{"bypass_actors": nil}, nil, nil, true, false},
		{"computed attributes differ or are unknown", repoT, upd, nil, m{"etag": "e2", "node_id": "N2", "id": "x"}, m{"etag": true, "id": true}, true, false},
		{"empty and null compare equal", repoT, upd, m{"rules": []any{}}, m{"rules": nil}, nil, true, false},
		{"another attribute differs", repoT, upd, nil, m{"enforcement": "evaluate"}, nil, true, true},
		{"nested attribute differs", repoT, upd, nil, m{"rules": []any{m{"creation": false}}}, nil, true, true},
		{"another attribute unknown", repoT, upd, nil, nil, m{"rules": true}, true, true},
		{"renamed", repoT, upd, m{"name": "old"}, nil, nil, true, true},
		{"bypass unknown", repoT, upd, nil, nil, m{"bypass_actors": true}, false, false},
		{"readable bypass already set", repoT, upd, m{"bypass_actors": jdoeActor}, nil, nil, false, false},
		{"bypass removed", repoT, upd, m{"bypass_actors": jdoeActor}, m{"bypass_actors": []any{}}, nil, false, false},
		{"no ruleset id", repoT, upd, m{"ruleset_id": nil}, nil, nil, false, false},
		{"replace", repoT, []string{"delete", "create"}, nil, nil, nil, false, false},
		{"create", repoT, []string{"create"}, nil, nil, nil, false, false},
		{"no-op", repoT, []string{"no-op"}, nil, nil, nil, false, false},
		{"other type", "github_branch_protection", upd, nil, nil, nil, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := bypassCandidates(parse(t, planDoc(t, nil, rulesetChange("a.b.this[\"main\"]", c.typ, c.actions, c.before, c.after, c.unknown))))
			if c.want != (len(got) == 1) {
				t.Fatalf("candidates %+v, want one: %v", got, c.want)
			}
			if c.want && (got[0].ID != 101 || got[0].Name != "main" || got[0].Type != c.typ || got[0].Other != c.other) {
				t.Fatalf("candidate %+v", got[0])
			}
		})
	}
	t.Run("import with update is no candidate", func(t *testing.T) {
		ch := rulesetChange("x", repoT, upd, nil, nil, nil)
		ch["change"].(map[string]any)["importing"] = map[string]any{"id": "demo:101"}
		if got := bypassCandidates(parse(t, planDoc(t, nil, ch))); len(got) != 0 {
			t.Fatalf("%+v", got)
		}
		ch["change"].(map[string]any)["importing"] = nil
		if got := bypassCandidates(parse(t, planDoc(t, nil, ch))); len(got) != 1 {
			t.Fatalf("null importing: %+v", got)
		}
	})
	t.Run("data source and other resources are skipped", func(t *testing.T) {
		ch := rulesetChange("x", repoT, upd, nil, nil, nil)
		ch["mode"] = "data"
		if got := bypassCandidates(parse(t, planDoc(t, nil, ch))); len(got) != 0 {
			t.Fatalf("%+v", got)
		}
	})
}

func TestKeepOutput(t *testing.T) {
	first := planDoc(t, []string{"rulesets[x]"})
	for name, c := range map[string]struct{ final, want string }{
		"missing output is copied": {`{"resource_changes":[],"planned_values":{"outputs":{"ids":{"value":{}}}}}`, `["rulesets[x]"]`},
		"no planned_values":        {`{"resource_changes":[]}`, `["rulesets[x]"]`},
		"present output is kept":   {planDoc(t, []string{"rulesets[y]"}), `["rulesets[y]"]`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := keepOutput([]byte(c.final), []byte(first), "unmanaged")
			if err != nil {
				t.Fatal(err)
			}
			u, err := Unmanaged(got, RepoStack("demo"))
			if err != nil {
				t.Fatal(err)
			}
			if b, _ := json.Marshal(u); string(b) != c.want {
				t.Fatalf("unmanaged %s, want %s", b, c.want)
			}
		})
	}
	if _, err := keepOutput([]byte("{"), []byte(first), "unmanaged"); err == nil {
		t.Fatal("unparsable plan accepted")
	}
}

// bypassRun plans a stack whose first plan is the bypass-only update change
// and whose second (when the engine makes one) is second: the fake tofu
// answers show call n of the plan with the scripted text and JSON.
func bypassRun(t *testing.T, e *env, s Stack, opt Options, change map[string]any, second string) (Result, string, error) {
	t.Helper()
	kind, files := "user", map[string]string{"repos/demo.yaml": "@repo description: d\n"}
	if s.Kind == "org" {
		orgRoutes(e)
		kind, files = "org", orgFiles(nil)
	}
	cfg := tree(t, kind, "", files)
	script(t, e, "show", 1, "Plan: 0 to add, 1 to change, 0 to destroy.", "", 0)
	script(t, e, "show", 2, planDoc(t, []string{}, change), "", 0)
	script(t, e, "show", 3, "No changes. Your infrastructure matches the configuration.", "", 0)
	script(t, e, "show", 4, second, "", 0)
	res, err := Plan(cfg, s, opt)
	return res, cfg.Dir, err
}

// planCalls are the arguments of each plan call.
func bypassPlanCalls(t *testing.T, e *env) [][]string {
	t.Helper()
	var out [][]string
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "plan" {
			out = append(out, c.args)
		}
	}
	return out
}

func rulesetHits(e *env) []string {
	var out []string
	for _, h := range e.gh.hitsCopy() {
		if strings.Contains(h, "/rulesets/") {
			out = append(out, h)
		}
	}
	return out
}

func TestPlan_UnreadableBypassIsExcluded(t *testing.T) {
	for _, c := range []struct {
		name, addr, typ, get string
		stack                Stack
	}{
		{"repository ruleset", repoRulesetAddr, "github_repository_ruleset", "/repos/jdoe/demo/rulesets/101", RepoStack("demo")},
		{"organization ruleset", orgRulesetAddr, "github_organization_ruleset", "/orgs/acme-org/rulesets/101", OrgStack()},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			// What a token without write access gets: no bypass_actors key.
			e.gh.routes[c.get] = `{"id":101,"name":"main","current_user_can_bypass":"never"}`
			opt := optRequire(RequireNoChanges)
			opt.Classify = true
			// The second plan lists no `unmanaged` output (planDoc with nil).
			res, dir, err := bypassRun(t, e, c.stack, opt, rulesetChange(c.addr, c.typ, []string{"update"}, nil, nil, nil), planDoc(t, nil))
			if err != nil {
				t.Fatalf("no-changes gate failed: %v", err)
			}
			if res.Summary != "No changes. class=safe" || len(res.Changes) != 0 || !res.Safe || len(res.Unmanaged) != 0 {
				t.Fatalf("result %+v", res)
			}
			if !slices.Contains(res.Warnings, "rulesets[main]: "+bypassWarn) {
				t.Fatalf("warnings %q", res.Warnings)
			}
			if hits := rulesetHits(e); !slices.Equal(hits, []string{c.get}) {
				t.Fatalf("ruleset reads %q", hits)
			}
			plans := bypassPlanCalls(t, e)
			if len(plans) != 2 || slices.ContainsFunc(plans[0], func(a string) bool { return strings.HasPrefix(a, "-exclude") }) ||
				!slices.Contains(plans[1], "-exclude="+c.addr) || len(plans[1]) != len(plans[0])+1 {
				t.Fatalf("plan calls %q", plans)
			}
			if !exists(filepath.Join(dir, PlanFile(c.stack))) {
				t.Fatal("plan file not kept")
			}
			// The warning is no part of the summary line the digest hashes.
			if strings.Contains(res.Summary, "bypass") {
				t.Fatalf("summary %q", res.Summary)
			}
		})
	}
}

func TestPlan_ReadableBypassKeepsTheChange(t *testing.T) {
	for _, body := range []string{`{"id":101,"bypass_actors":[]}`, `{"id":101,"bypass_actors":null}`} {
		e := setup(t)
		e.gh.routes["/repos/jdoe/demo/rulesets/101"] = body
		opt := DefaultOptions()
		opt.Classify = true
		res, _, err := bypassRun(t, e, RepoStack("demo"), opt, rulesetChange(repoRulesetAddr, "github_repository_ruleset", []string{"update"}, nil, nil, nil), "unused")
		if err != nil {
			t.Fatal(err)
		}
		if n := len(bypassPlanCalls(t, e)); n != 1 {
			t.Fatalf("%s: %d plan calls, want 1", body, n)
		}
		if !strings.HasPrefix(res.Summary, "Plan: 0 to add, 1 to change") || !slices.Equal(res.Unsafe, []string{ReasonRulesetWeakened}) ||
			len(res.Warnings) != 0 || !slices.Equal(res.Changes, []string{repoRulesetAddr + " (update)"}) {
			t.Fatalf("%s: result %+v", body, res)
		}
	}
}

// A ruleset that changes more than its bypass actors is never excluded:
// that would drop its other change. With its bypass actors unreadable it
// stays in the plan with the warning, and lowering its enforcement is still
// ruleset-weakened.
func TestPlan_BypassWithAnotherChangeIsNotExcluded(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/jdoe/demo/rulesets/101"] = `{"id":101}`
	ch := rulesetChange(repoRulesetAddr, "github_repository_ruleset", []string{"update"}, nil, map[string]any{"enforcement": "evaluate"}, nil)
	opt := DefaultOptions()
	opt.Classify = true
	res, _, err := bypassRun(t, e, RepoStack("demo"), opt, ch, "unused")
	if err != nil {
		t.Fatal(err)
	}
	if hits := rulesetHits(e); !slices.Equal(hits, []string{"/repos/jdoe/demo/rulesets/101"}) {
		t.Fatalf("ruleset reads %q", hits)
	}
	if n := len(bypassPlanCalls(t, e)); n != 1 || len(res.Changes) != 1 ||
		!slices.Equal(res.Warnings, []string{"rulesets[main]: " + bypassWarn}) || !slices.Equal(res.Unsafe, []string{ReasonRulesetWeakened}) {
		t.Fatalf("plan calls %d, result %+v", n, res)
	}
}

// A ruleset that is gone keeps the plan as it is; any other failure to read
// it fails the stack, and no plan file is left for apply.
func TestPlan_BypassCheckFailures(t *testing.T) {
	ch := rulesetChange(repoRulesetAddr, "github_repository_ruleset", []string{"update"}, nil, nil, nil)
	t.Run("not found keeps the plan", func(t *testing.T) {
		e := setup(t) // no route: 404
		res, _, err := bypassRun(t, e, RepoStack("demo"), DefaultOptions(), ch, "unused")
		if err != nil || len(bypassPlanCalls(t, e)) != 1 || len(res.Changes) != 1 || len(res.Warnings) != 0 {
			t.Fatalf("err %v result %+v", err, res)
		}
	})
	t.Run("forbidden fails the stack", func(t *testing.T) {
		e := setup(t)
		e.gh.fail["/repos/jdoe/demo/rulesets/101"] = ghFail{Status: 403, Body: `{"message":"Resource not accessible by integration"}`}
		_, dir, err := bypassRun(t, e, RepoStack("demo"), DefaultOptions(), ch, "unused")
		if err == nil || !strings.Contains(err.Error(), "to check its bypass actors") || len(bypassPlanCalls(t, e)) != 1 {
			t.Fatalf("err %v", err)
		}
		if exists(filepath.Join(dir, PlanFile(RepoStack("demo")))) {
			t.Fatal("plan file left behind a failed check")
		}
	})
}

// The second plan is never trusted blindly: a change still planned on the
// excluded address fails the stack and removes the plan file.
func TestPlan_ExcludedRulesetStillChangedFails(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/jdoe/demo/rulesets/101"] = `{"id":101}`
	ch := rulesetChange(repoRulesetAddr, "github_repository_ruleset", []string{"update"}, nil, nil, nil)
	_, dir, err := bypassRun(t, e, RepoStack("demo"), DefaultOptions(), ch, planDoc(t, []string{}, ch))
	if err == nil || !strings.Contains(err.Error(), "still changes it") {
		t.Fatalf("err %v", err)
	}
	if n := len(bypassPlanCalls(t, e)); n != 2 {
		t.Fatalf("%d plan calls, want 2 (never a third)", n)
	}
	if exists(filepath.Join(dir, PlanFile(RepoStack("demo")))) {
		t.Fatal("plan file kept")
	}
}

// A ruleset imported in this plan is left alone: no GitHub read, one plan.
func TestPlan_ImportedRulesetIsNotExcluded(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/jdoe/demo/rulesets/101"] = `{"id":101}`
	ch := rulesetChange(repoRulesetAddr, "github_repository_ruleset", []string{"update"}, nil, nil, nil)
	ch["change"].(map[string]any)["importing"] = map[string]any{"id": "demo:101"}
	res, _, err := bypassRun(t, e, RepoStack("demo"), DefaultOptions(), ch, "unused")
	if err != nil {
		t.Fatal(err)
	}
	if hits := rulesetHits(e); len(hits) != 0 || len(bypassPlanCalls(t, e)) != 1 || len(res.Warnings) != 0 {
		t.Fatalf("hits %q, plans %d, warnings %q", hits, len(bypassPlanCalls(t, e)), res.Warnings)
	}
}

// planFixtureChange is the one resource_changes entry of a provider-made plan
// under testdata/plans, edited by f when f is not nil.
func planFixtureChange(t *testing.T, name string, f func(before, after map[string]any)) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "plans", name))
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		ResourceChanges []map[string]any `json:"resource_changes"`
	}
	if err := json.Unmarshal(b, &p); err != nil || len(p.ResourceChanges) != 1 {
		t.Fatalf("%s: %v, %d changes", name, err, len(p.ResourceChanges))
	}
	ch := p.ResourceChanges[0]
	if f != nil {
		c := ch["change"].(map[string]any)
		f(c["before"].(map[string]any), c["after"].(map[string]any))
	}
	return ch
}

// approvals sets required_approving_review_count of the ruleset's
// pull_request rule.
func approvals(m map[string]any, n float64) {
	rules := m["rules"].([]any)[0].(map[string]any)
	rules["pull_request"].([]any)[0].(map[string]any)["required_approving_review_count"] = n
}

// Plans the provider made (testdata/plans/bypass_hidden_*.json: provider
// v6.13.0, OpenTofu 1.13.11, from a state whose bypass_actors is [] as a
// read-only token reads it back, owner data replaced): _tightened raises
// required approvals 0 -> 1, _unchanged changes only the bypass actors.
// Both add two bypass actors the token cannot see.
//
// A ruleset whose bypass actors the token cannot read and that also changes
// something else stays in the plan (excluding it would drop the other
// change), with the warning. Its bypass actors cannot be compared, so the
// plan is never safe: ruleset-weakened when the rest loosens, otherwise
// ruleset-bypass-unreadable (held for review), whether the rest tightens
// or is neutral (undoing a rename made on GitHub; a new key in the YAML is a
// delete and a create instead).
func TestPlan_UnreadableBypassWithAnotherChange(t *testing.T) {
	const get = "/repos/jdoe/demo/rulesets/101"
	const hidden, readable = `{"id":101,"name":"main"}`, `{"id":101,"name":"main","bypass_actors":[]}`
	loosen := func(before, after map[string]any) { approvals(before, 1); approvals(after, 0) }
	rename := func(before, _ map[string]any) { before["name"] = "old" }
	for _, c := range []struct {
		name    string
		fixture string
		edit    func(before, after map[string]any)
		route   string
		unsafe  []string
		warning bool
	}{
		{"tightened, bypass unreadable", "bypass_hidden_tightened.json", nil, hidden, []string{ReasonRulesetBypassUnreadable}, true},
		{"renamed, bypass unreadable", "bypass_hidden_unchanged.json", rename, hidden, []string{ReasonRulesetBypassUnreadable}, true},
		{"loosened, bypass unreadable", "bypass_hidden_tightened.json", loosen, hidden, []string{ReasonRulesetWeakened}, true},
		// A token that reads the bypass actors back as [] sees a real
		// widening: none before, two after.
		{"tightened, bypass readable", "bypass_hidden_tightened.json", nil, readable, []string{ReasonRulesetWeakened}, false},
		{"renamed, bypass readable", "bypass_hidden_unchanged.json", rename, readable, []string{ReasonRulesetWeakened}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.gh.routes[get] = c.route
			opt := DefaultOptions()
			opt.Classify = true
			res, _, err := bypassRun(t, e, RepoStack("demo"), opt, planFixtureChange(t, c.fixture, c.edit), "unused")
			if err != nil {
				t.Fatal(err)
			}
			if hits := rulesetHits(e); !slices.Equal(hits, []string{get}) {
				t.Fatalf("ruleset reads %q", hits)
			}
			if n := len(bypassPlanCalls(t, e)); n != 1 {
				t.Fatalf("%d plan calls, want 1: the ruleset is never excluded", n)
			}
			if !slices.Equal(res.Changes, []string{repoRulesetAddr + " (update)"}) {
				t.Fatalf("changes %q", res.Changes)
			}
			if res.Safe || !slices.Equal(res.Unsafe, c.unsafe) || !strings.HasSuffix(res.Summary, " class=unsafe("+strings.Join(c.unsafe, ",")+")") {
				t.Fatalf("safe %v unsafe %q summary %q, want %q", res.Safe, res.Unsafe, res.Summary, c.unsafe)
			}
			if got := slices.Contains(res.Warnings, "rulesets[main]: "+bypassWarn); got != c.warning {
				t.Fatalf("warnings %q, want the bypass warning: %v", res.Warnings, c.warning)
			}
		})
	}
	// The bypass-only plan from the same provider run is still excluded.
	t.Run("bypass only, unreadable", func(t *testing.T) {
		e := setup(t)
		e.gh.routes[get] = hidden
		opt := DefaultOptions()
		opt.Classify = true
		res, _, err := bypassRun(t, e, RepoStack("demo"), opt, planFixtureChange(t, "bypass_hidden_unchanged.json", nil), planDoc(t, nil))
		if err != nil {
			t.Fatal(err)
		}
		plans := bypassPlanCalls(t, e)
		if len(plans) != 2 || !slices.Contains(plans[1], "-exclude="+repoRulesetAddr) || !res.Safe || len(res.Changes) != 0 ||
			!slices.Contains(res.Warnings, "rulesets[main]: "+bypassWarn) {
			t.Fatalf("plan calls %q, result %+v", plans, res)
		}
	})
}

// Two rulesets with unreadable bypass actors in one plan: only the one whose
// bypass actors are all that differs is excluded, and the other's change
// stays in the second plan and is held.
func TestPlan_UnreadableBypassMixed(t *testing.T) {
	const otherAddr = `module.repository.github_repository_ruleset.this["release"]`
	e := setup(t)
	e.gh.routes["/repos/jdoe/demo/rulesets/101"] = `{"id":101,"name":"main"}`
	e.gh.routes["/repos/jdoe/demo/rulesets/102"] = `{"id":102,"name":"release"}`
	only := planFixtureChange(t, "bypass_hidden_unchanged.json", nil)
	other := planFixtureChange(t, "bypass_hidden_tightened.json", func(before, after map[string]any) {
		for _, m := range []map[string]any{before, after} {
			m["name"], m["ruleset_id"] = "release", 102
		}
	})
	other["address"], other["index"] = otherAddr, "release"
	cfg := tree(t, "user", "", map[string]string{"repos/demo.yaml": "@repo description: d\n"})
	script(t, e, "show", 1, "Plan: 0 to add, 2 to change, 0 to destroy.", "", 0)
	script(t, e, "show", 2, planDoc(t, []string{}, only, other), "", 0)
	script(t, e, "show", 3, "Plan: 0 to add, 1 to change, 0 to destroy.", "", 0)
	script(t, e, "show", 4, planDoc(t, nil, other), "", 0)
	opt := DefaultOptions()
	opt.Classify = true
	res, err := Plan(cfg, RepoStack("demo"), opt)
	if err != nil {
		t.Fatal(err)
	}
	plans := bypassPlanCalls(t, e)
	if len(plans) != 2 || len(plans[1]) != len(plans[0])+1 || !slices.Contains(plans[1], "-exclude="+repoRulesetAddr) {
		t.Fatalf("plan calls %q, want a second one that excludes only %s", plans, repoRulesetAddr)
	}
	for _, n := range []string{"main", "release"} {
		if !slices.Contains(res.Warnings, "rulesets["+n+"]: "+bypassWarn) {
			t.Errorf("warnings %q lack %s", res.Warnings, n)
		}
	}
	if !slices.Equal(res.Changes, []string{otherAddr + " (update)"}) || res.Safe || !slices.Equal(res.Unsafe, []string{ReasonRulesetBypassUnreadable}) {
		t.Fatalf("result %+v", res)
	}
}
