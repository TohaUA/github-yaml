package runner

import (
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
)

func TestMeter_PhasesAddUpAndWaitsMoveOut(t *testing.T) {
	e := setup(t)
	en := &engine{}
	s := RepoStack("a")
	m := en.startMeter(s)
	spend := func(d time.Duration) { e.clock.Sleep(t.Context(), d) }
	m.enter(phasePlan)
	spend(38 * time.Second)
	if err := m.wait(func() error { spend(time.Minute); return nil }); err != nil {
		t.Fatal(err)
	}
	m.enter(phaseShow)
	spend(8 * time.Second)
	m.enter(phaseOther)
	spend(400 * time.Millisecond) // rounds to 0s: left out
	m.enter(phaseOther)
	if got, want := m.usage(), "plan 38s, show 8s, wait 1m0s; 0 engine API calls"; got != want {
		t.Fatalf("usage %q, want %q", got, want)
	}
	if got, want := en.phaseTotals(&meter{times: phaseTimes{phasePreflight: 5 * time.Second}}, []Stack{s, RepoStack("never-started")}, 4), "phases: preflight 5s, plan 38s, show 8s, wait 1m0s; 0 engine API calls (stacks: 2, jobs: 4)"; got != want {
		t.Fatalf("totals %q, want %q", got, want)
	}
	if en.meter(OrgStack()) != nil {
		t.Fatal("a stack that is not planned has a meter")
	}
}

func TestPlanAll_PhaseLines(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a", "b")
	script(t, e, "plan", 1, "", lineREST502, 1)
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	// a's back-off is a wait, not plan time; b waited for nothing.
	if want := regexp.MustCompile(`stack repos/a: done \(No changes\.\) in 10s \[wait 10s; [1-9]\d* engine API calls?\]\n`); !want.MatchString(stderrText()) {
		t.Errorf("stderr lacks %s:\n%s", want, stderrText())
	}
	if want := regexp.MustCompile(`stack repos/b: done \(No changes\.\) in 0s \[[1-9]\d* engine API calls?\]\n`); !want.MatchString(stderrText()) {
		t.Errorf("stderr lacks %s:\n%s", want, stderrText())
	}
	if want := regexp.MustCompile(`(?m)^phases: wait 10s; \d+ engine API calls \(stacks: 2, jobs: 2\)\nAPI budget used: .*\nretries: 1, waited: `); !want.MatchString(stdoutText()) {
		t.Errorf("stdout lacks %s:\n%s", want, stdoutText())
	}
	if sum := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile))); strings.Contains(sum, "phases") || strings.Contains(sum, "API") {
		t.Errorf("summary.txt changed:\n%s", sum)
	}
}

func TestPlanAll_FailedStackHasPhases(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a", "b")
	script(t, e, "init", 1, "", lineREST502, 1)
	script(t, e, "init", 2, "", "Error: broken", 1)
	if _, err := PlanAll(cfg, 1, DefaultOptions()); err == nil {
		t.Fatal("no error")
	}
	if want := regexp.MustCompile(`stack repos/a: done \(error: .*\) in 10s \[wait 10s; \d+ engine API calls?\]\n`); !want.MatchString(stderrText()) {
		t.Errorf("stderr:\n%s", stderrText())
	}
	everyRequestCounted(t, e)
	if !strings.Contains(stdoutText(), "phases: wait 10s; ") || !strings.Contains(stdoutText(), "(stacks: 2, jobs: 1)") {
		t.Errorf("stdout:\n%s", stdoutText())
	}
}

// everyRequestCounted compares the `phases:` line of the one plan-all so far
// with what the fake GitHub got, less the first reading of the budget (the
// fake has no route for it, so there is no second one).
func everyRequestCounted(t *testing.T, e *env) {
	t.Helper()
	want := fmt.Sprintf(" %d engine API calls (stacks: ", len(e.gh.hitsCopy())-1)
	if !strings.Contains(stdoutText(), want) {
		t.Errorf("stdout lacks %q:\n%s", want, stdoutText())
	}
}

func TestPlanAll_CountsOrgAndBypassRequests(t *testing.T) {
	t.Run("org", func(t *testing.T) {
		e := setup(t)
		orgRoutes(e)
		e.gh.routes["/orgs/acme-org/actions/oidc/customization/properties/repo"] = `[]`
		cfg := tree(t, "org", "", orgFiles(map[string]string{"org/org.yaml": "@org protected_admins: [admin1]\noidc: {custom_properties: [tier]}\n"}))
		res, err := PlanAll(cfg, 1, DefaultOptions())
		if err != nil {
			t.Fatal(err)
		}
		if got := res[OrgStack()].APIChanges; len(got) != 1 {
			t.Fatalf("API changes %q: the org API step did not run", got)
		}
		everyRequestCounted(t, e)
	})
	t.Run("bypass", func(t *testing.T) {
		e := setup(t)
		e.gh.routes["/repos/jdoe/demo/rulesets/101"] = `{"id":101,"name":"main"}`
		script(t, e, "show", 1, "Plan: 0 to add, 1 to change, 0 to destroy.", "", 0)
		script(t, e, "show", 2, planDoc(t, []string{}, rulesetChange(repoRulesetAddr, "github_repository_ruleset", []string{"update"}, nil, nil, nil)), "", 0)
		script(t, e, "show", 3, "No changes. Your infrastructure matches the configuration.", "", 0)
		script(t, e, "show", 4, planDoc(t, nil), "", 0)
		if _, err := PlanAll(userTree(t, "demo"), 1, DefaultOptions()); err != nil {
			t.Fatal(err)
		}
		if len(rulesetHits(e)) != 1 {
			t.Fatalf("ruleset reads %q", rulesetHits(e))
		}
		everyRequestCounted(t, e)
	})
}

// The rate-limit wait is taken in init: before a plan the gate would wait
// too, and hide a wait that is not counted here.
func TestPlan_RateLimitWaitIsNotInitTime(t *testing.T) {
	e := setup(t)
	script(t, e, "init", 1, "", lineRateReset, 1)
	if _, err := Plan(userTree(t, "a"), RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if want := "in 41m5s [wait 41m5s; "; !strings.Contains(stderrText(), want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderrText())
	}
}

func TestEngine_PlanWaitsOnGateAsWait(t *testing.T) {
	setup(t)
	en := testEngine(t, userTree(t, "a"), DefaultOptions())
	if err := en.tfGate.Block(now().Add(time.Minute), "test", "x"); err != nil {
		t.Fatal(err)
	}
	m := en.startMeter(RepoStack("a"))
	m.enter(phasePlan)
	if err := en.retryStack(RepoStack("a"), "plan", func() (string, error) { return "", nil }); err != nil {
		t.Fatal(err)
	}
	m.enter(phaseOther)
	if got := m.times.String(); got != "wait 1m0s" {
		t.Fatalf("phases %q", got)
	}
}

func TestPlan_ReplanIsItsOwnPhase(t *testing.T) {
	e := setup(t)
	e.gh.routes["/repos/jdoe/demo/rulesets/101"] = `{"id":101,"name":"main"}`
	// Every reading of the clock takes a second, so each phase that runs shows.
	base := now
	now = func() time.Time { e.clock.Sleep(t.Context(), time.Second); return base() }
	if _, _, err := bypassRun(t, e, RepoStack("demo"), DefaultOptions(),
		rulesetChange(repoRulesetAddr, "github_repository_ruleset", []string{"update"}, nil, nil, nil), planDoc(t, nil)); err != nil {
		t.Fatal(err)
	}
	if want := regexp.MustCompile(`\[lookup \w+, init \w+, state \w+, plan \w+, replan \w+, show \w+, (wait \w+, )?other \w+; \d+ engine API calls\]`); !want.MatchString(stderrText()) {
		t.Errorf("stderr lacks %s:\n%s", want, stderrText())
	}
}

func TestBudgetUse(t *testing.T) {
	const ok, unread, reset = "API budget used: about 41 of 5000", "API budget used: unknown (GitHub did not report it)", "API budget used: unknown (the hourly limit reset during the run)"
	for _, c := range []struct {
		name, kind, token string
		used              [2]int // -1: a 502
		run               time.Duration
		resets            bool // the second reading is of the next window
		want              string
	}{
		{"user", "user", "github_pat_x", [2]int{10, 51}, 0, false, ok},
		{"org, installation token", "org", "ghs_x", [2]int{10, 51}, 0, false, ok},
		{"org, personal token", "org", "github_pat_x", [2]int{10, 51}, 0, false, ok + " (the engine's token only; OpenTofu's App has its own)"},
		{"first reading fails", "user", "t", [2]int{-1, 51}, 0, false, unread},
		{"second reading fails", "user", "t", [2]int{10, -1}, 0, false, unread},
		{"window ended", "user", "t", [2]int{10, 51}, time.Hour, false, reset},
		{"window ended, local clock behind", "user", "t", [2]int{10, 51}, 0, true, reset},
		{"fresh window, floating reset", "user", "t", [2]int{0, 41}, 0, true, ok},
		{"counter went back", "user", "t", [2]int{51, 10}, 0, false, reset},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			n := 0
			resets := c.resets
			at := e.clock.Now().Add(30 * time.Minute).Unix()
			e.gh.handle = func(w http.ResponseWriter, _ *http.Request) bool {
				used := c.used[min(n, 1)]
				n++
				if used < 0 {
					w.WriteHeader(http.StatusBadGateway)
					return true
				}
				reset := at
				if resets && n > 1 {
					reset += 3600
				}
				fmt.Fprintf(w, `{"resources":{"core":{"limit":5000,"used":%d,"reset":%d}}}`, used, reset)
				return true
			}
			b := startBudgetUse(config.Config{Kind: c.kind}, ghapi.New(e.gh.srv.URL, c.token), DefaultOptions())
			e.clock.Sleep(t.Context(), c.run)
			if got := b.line(); got != c.want {
				t.Fatalf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}
