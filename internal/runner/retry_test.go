package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// Verbatim provider, Terraform and AWS SDK lines.
const (
	lineRateReset    = "Error: GET https://api.github.com/repos/o/r/rulesets: 403 API rate limit exceeded for user ID 1. [rate reset in 41m00s]"
	lineRateNoReset  = "Error: GET https://api.github.com/repos/o/r: 403 API rate limit exceeded for user ID 1. []"
	lineREST502      = "Error: GET https://api.github.com/repos/o/a: 502  []"
	lineS3SlowDown   = "operation error S3: GetObject, https response error StatusCode: 503, RequestID: r, HostID: h, api error SlowDown: Please reduce your request rate."
	lineWriteStarted = "module.repository.github_repository.this: Modifying... [id=a]"
	lineApply502     = "Error: PATCH https://api.github.com/repos/jdoe/a: 502  []"
	lineLockID       = "  ID:        3c2e7a1b-0000-0000-0000-000000000000"
	lineS3Lock412    = "operation error S3: PutObject, https response error StatusCode: 412, RequestID: r, HostID: h, api error PreconditionFailed: At least one of the pre-conditions you specified did not hold"
)

func TestRetryableMarkers(t *testing.T) {
	setup(t) // fake clock at 2026-11-28 12:00:00 UTC
	for _, tc := range []struct {
		line, op string
		want     string        // marker name, "" = no match
		wait     time.Duration // first wait of a rateLimit marker
	}{
		{lineRateReset, "plan", "rate limit", 41*time.Minute + 5*time.Second},
		{"Error: GET https://api.github.com/repos/o/r: 403 You have exceeded a secondary rate limit. []", "plan", "secondary rate limit", time.Minute},
		{"primary rate limit reached on request to https://api.github.com/repos/o/r with category: core. wait until 2026-11-28 12:41:07 +0000 UTC before sending more requests.", "plan", "primary rate limit", 41*time.Minute + 12*time.Second},
		{"primary rate limit reached on request to https://api.github.com/repos/o/r with category: core. wait until 2026-11-28 12:41:07.5 +0000 UTC m=+2461.000000001 before sending more requests.", "plan", "primary rate limit", 41*time.Minute + 12*time.Second + 500*time.Millisecond},
		{"Error: GET https://api.github.com/repos/o/r/rulesets: 502  []", "plan", "REST 5xx", 0},
		{`non-200 OK status code: 503 Service Unavailable body: ""`, "plan", "GraphQL 5xx", 0},
		{"read tcp 10.0.0.1:5000->140.82.1.1:443: read: connection reset by peer", "plan", "network", 0},
		{"net/http: TLS handshake timeout", "plan", "network", 0},
		{"dial tcp 140.82.1.1:443: i/o timeout", "plan", "network", 0},
		{"unexpected EOF", "plan", "network", 0},
		{"(Client.Timeout exceeded while awaiting headers)", "plan", "network", 0},
		{"dial tcp 10.0.0.2:9000: connect: connection refused", "plan", "network", 0},
		{lineS3SlowDown, "init", "S3 backend", 0},
		{"operation error S3: PutObject, https response error StatusCode: 500, RequestID: r, HostID: h, api error InternalError: x", "apply", "S3 backend", 0},
		{"Error: Failed to query available provider packages", "init", "provider install", 0},
		{"Error: Failed to query available provider packages", "plan", "", 0},
		{"Error: Failed to install provider", "init", "provider install", 0},
		{"Error: Error acquiring the state lock", "plan", "state lock", 0},
		{"on main.tf line 502:", "plan", "", 0},
		{"Error: GET https://api.github.com/repos/o/r: 404 Not Found []", "plan", "", 0},
		{"Error: GET https://api.github.com/repos/o/r: 403 Resource not accessible by integration []", "plan", "", 0},
		// A log-level line never counts, even when it quotes a marker.
		{"2026-11-28T12:00:00.000Z [WARN]  provider: API rate limit exceeded", "plan", "", 0},
	} {
		m, line, ok := matchMarker("Error: something\n"+tc.line+"\n", tc.op)
		if tc.want == "" {
			if ok {
				t.Errorf("%q (%s): matched %q, want no match", tc.line, tc.op, m.name)
			}
			continue
		}
		if !ok || m.name != tc.want {
			t.Errorf("%q (%s): got %q ok=%v, want %q", tc.line, tc.op, m.name, ok, tc.want)
			continue
		}
		if line != tc.line {
			t.Errorf("%q: matched line %q", tc.line, line)
		}
		if m.kind == rateLimit {
			if got := rateLimitWait(tc.line, 0); got != tc.wait {
				t.Errorf("%q: wait %s, want %s", tc.line, got, tc.wait)
			}
		}
	}
	// The fallback doubles to 15 min.
	var got []time.Duration
	for n := range 6 {
		got = append(got, rateLimitWait(lineRateNoReset, n))
	}
	if want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}; !slices.Equal(got, want) {
		t.Errorf("fallback waits %v, want %v", got, want)
	}
}

func userTree(t *testing.T, repos ...string) (cfg config.Config) {
	t.Helper()
	files := map[string]string{}
	for _, r := range repos {
		files["repos/"+r+".yaml"] = "@repo description: " + r + "\n"
	}
	return tree(t, "user", "", files)
}

func countSub(t *testing.T, e *env, sub string) int {
	t.Helper()
	n := 0
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == sub {
			n++
		}
	}
	return n
}

func stderrText() string { return Stderr.(*strings.Builder).String() }
func stdoutText() string { return Stdout.(*strings.Builder).String() }

func TestPlan_RetriesOnRateLimitMarker(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	script(t, e, "plan", 1, "", lineRateReset, 1)
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if n := countSub(t, e, "plan"); n != 2 {
		t.Errorf("plan calls %d, want 2", n)
	}
	if n := countSub(t, e, "init"); n != 1 {
		t.Errorf("init calls %d, want 1", n)
	}
	if got := e.clock.sleeps(); !slices.Equal(got, []time.Duration{41*time.Minute + 5*time.Second}) {
		t.Errorf("sleeps %v", got)
	}
	if want := "stack repos/a: tofu plan hit rate limit; waiting 41m5s then retrying (retry 1)"; !strings.Contains(stderrText(), want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderrText())
	}
}

func TestPlan_RateLimitFallbackBackoff(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	for n := 1; n <= 3; n++ {
		script(t, e, "plan", n, "", lineRateNoReset, 1)
	}
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := e.clock.sleeps(); !slices.Equal(got, []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute}) {
		t.Errorf("sleeps %v", got)
	}
}

func TestPlan_RateLimitNotBoundByMaxAttempts(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	for n := 1; n <= 8; n++ {
		script(t, e, "plan", n, "", lineRateNoReset, 1)
	}
	opt := DefaultOptions()
	opt.MaxAttempts = 6
	if _, err := Plan(cfg, RepoStack("a"), opt); err != nil {
		t.Fatal(err)
	}
	if n := countSub(t, e, "plan"); n != 9 {
		t.Errorf("plan calls %d, want 9", n)
	}
}

func TestPlan_GivesUpAfterMaxAttempts(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	for n := 1; n <= 6; n++ {
		script(t, e, "plan", n, "", lineREST502, 1)
	}
	_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "failed after 6 attempts on REST 5xx") {
		t.Fatalf("err %v", err)
	}
	if n := countSub(t, e, "plan"); n != 6 {
		t.Errorf("plan calls %d, want 6", n)
	}
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 2 * time.Minute}
	if got := e.clock.sleeps(); !slices.Equal(got, want) {
		t.Errorf("sleeps %v, want %v", got, want)
	}
	if !strings.Contains(stderrText(), "stack repos/a: tofu plan hit REST 5xx; waiting 10s then retrying (attempt 1/6)") {
		t.Errorf("stderr:\n%s", stderrText())
	}
}

func TestPlan_RetriesInitOnS3SlowDown(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	script(t, e, "init", 1, "", lineS3SlowDown, 1)
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if n := countSub(t, e, "init"); n != 2 {
		t.Errorf("init calls %d, want 2", n)
	}
	if n := countSub(t, e, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}
}

func TestRetryBudgetZeroFailsFast(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	script(t, e, "plan", 1, "", lineRateNoReset, 1)
	opt := DefaultOptions()
	opt.RetryBudget = 0
	_, err := Plan(cfg, RepoStack("a"), opt)
	if err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("err %v", err)
	}
	if n := countSub(t, e, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}
	if got := e.clock.sleeps(); len(got) != 0 {
		t.Errorf("sleeps %v", got)
	}
	// A transient error is not retried either.
	e2 := setup(t)
	cfg = userTree(t, "a")
	script(t, e2, "plan", 1, "", lineREST502, 1)
	if _, err := Plan(cfg, RepoStack("a"), opt); err == nil {
		t.Fatal("502 with budget 0 did not fail")
	}
	if n := countSub(t, e2, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}
	if got := e2.clock.sleeps(); len(got) != 0 {
		t.Errorf("sleeps %v", got)
	}
}

// testEngine builds the engine Plan builds: one budget, one client on its
// gate, then prepare.
func testEngine(t *testing.T, cfg config.Config, opt Options) *engine {
	t.Helper()
	gh, budget, err := invocationClient(opt)
	if err != nil {
		t.Fatal(err)
	}
	e, err := prepare(cfg, opt, gh, budget)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestRunner_StackWaitSharesBudget(t *testing.T) {
	env := setup(t)
	orgRoutes(env)
	cfg := tree(t, "org", "", orgFiles(map[string]string{"repos/a.yaml": "@repo description: a\n"}))
	script(t, env, "plan", 1, "", lineRateNoReset, 1)
	opt := DefaultOptions()
	opt.RetryBudget = 2 * time.Hour
	e := testEngine(t, cfg, opt)
	if e.ghGate == e.tfGate {
		t.Fatal("org kind: ghGate and tfGate are the same gate")
	}
	if err := e.ghGate.Block(now().Add(time.Hour+59*time.Minute+30*time.Second), "test", "setup"); err != nil {
		t.Fatal(err)
	}
	_, err := e.planStack(RepoStack("a"), &bytes.Buffer{})
	var gu *ghapi.GiveUpError
	if !errors.As(err, &gu) || !errors.Is(err, ghapi.ErrBudgetSpent) {
		t.Fatalf("err %T %v, want a GiveUpError", err, err)
	}
	if !strings.Contains(err.Error(), "repos/a: tofu plan hit rate limit:") || !strings.Contains(err.Error(), "gave up after") {
		t.Errorf("err %v", err)
	}
	if n := countSub(t, env, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}
	// Import resolution waits out the ghGate block once (1h59m30s); the
	// terraform block that would follow exceeds the shared budget, so no
	// stack-level sleep is recorded.
	if got := env.clock.sleeps(); !slices.Equal(got, []time.Duration{time.Hour + 59*time.Minute + 30*time.Second}) {
		t.Errorf("sleeps %v, want [1h59m30s]", got)
	}
}

func TestPlan_StackWaitOverCapFails(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	script(t, e, "plan", 1, "", "Error: GET https://api.github.com/repos/o/r/rulesets: 403 API rate limit exceeded for user ID 1. [rate reset in 66m0s]", 1)
	opt := DefaultOptions()
	opt.RetryBudget = 3 * time.Hour
	_, err := Plan(cfg, RepoStack("a"), opt)
	if err == nil || !strings.Contains(err.Error(), "would wait 1h6m5s, limit 1h5m0s") || strings.Contains(err.Error(), "gave up after") {
		t.Fatalf("err %v", err)
	}
	if n := countSub(t, e, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}
	if got := e.clock.sleeps(); len(got) != 0 {
		t.Errorf("sleeps %v", got)
	}
}

func TestRetryStack_IgnoresProviderWarnLines(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	script(t, e, "plan", 1, "", "2026-11-28T12:00:00.000Z [WARN]  provider.terraform-provider-github_v6.13.0: GET https://api.github.com/repos/o/a: 403 API rate limit exceeded for user ID 1. []\nError: Unsupported argument", 1)
	_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "Unsupported argument") {
		t.Fatalf("err %v", err)
	}
	if n := countSub(t, e, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}
	if got := e.clock.sleeps(); len(got) != 0 {
		t.Errorf("sleeps %v", got)
	}
}

// In an org tree tfGate is separate from the gate GitHub reads wait on, so a
// block on tfGate alone holds only the terraform start: the import reads run
// first without a wait, and plan starts after the one 10m sleep.
func TestEngine_TfStartWaitsOnGate(t *testing.T) {
	env := setup(t)
	orgRoutes(env)
	cfg := tree(t, "org", "", orgFiles(map[string]string{"repos/b.yaml": "@repo description: b\n"}))
	e := testEngine(t, cfg, DefaultOptions())
	if e.tfGate == e.ghGate {
		t.Fatal("org: tfGate == ghGate")
	}
	if err := e.tfGate.Block(now().Add(10*time.Minute), "test", "setup"); err != nil {
		t.Fatal(err)
	}
	plansAtSleep, ghAtSleep := -1, -1
	env.clock.onSleep = func(time.Duration) {
		plansAtSleep = countSub(t, env, "plan")
		ghAtSleep = len(env.gh.hitsCopy())
	}
	if _, err := e.planStack(RepoStack("b"), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := env.clock.sleeps(); !slices.Equal(got, []time.Duration{10 * time.Minute}) {
		t.Errorf("sleeps %v, want one 10m wait before terraform plan", got)
	}
	if plansAtSleep != 0 {
		t.Errorf("%d plan calls before the wait, want 0", plansAtSleep)
	}
	if ghAtSleep <= 0 {
		t.Errorf("%d GitHub reads before the wait; import resolution must not wait on tfGate", ghAtSleep)
	}
	if n := countSub(t, env, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}
}

// Apply's engine has no GitHub client, so only tfGate can hold it: a block on
// it delays terraform apply.
func TestEngine_ApplyStartWaitsOnGate(t *testing.T) {
	env := setup(t)
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	e, err := prepare(cfg, DefaultOptions(), nil, ghapi.NewBudget(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.tfGate.Block(now().Add(10*time.Minute), "test", "setup"); err != nil {
		t.Fatal(err)
	}
	appliesAtSleep := -1
	env.clock.onSleep = func(time.Duration) { appliesAtSleep = countSub(t, env, "apply") }
	if err := e.apply(RepoStack("a")); err != nil {
		t.Fatal(err)
	}
	if got := env.clock.sleeps(); !slices.Equal(got, []time.Duration{10 * time.Minute}) {
		t.Errorf("sleeps %v, want one 10m wait before terraform apply", got)
	}
	if appliesAtSleep != 0 {
		t.Errorf("%d apply calls before the wait, want 0", appliesAtSleep)
	}
	if n := countSub(t, env, "apply"); n != 1 {
		t.Errorf("apply calls %d, want 1", n)
	}
}

func TestGates_UserSharedOrgSeparate(t *testing.T) {
	env := setup(t)
	orgRoutes(env)
	for _, kind := range []string{"user", "org"} {
		var cfg config.Config
		if kind == "user" {
			cfg = userTree(t, "a")
		} else {
			cfg = tree(t, "org", "", orgFiles(nil))
		}
		e := testEngine(t, cfg, DefaultOptions())
		if e.gh.Gate() != e.ghGate {
			t.Errorf("%s: gh.Gate() != ghGate", kind)
		}
		if e.tfGate.Budget() != e.budget {
			t.Errorf("%s: tfGate charges another budget", kind)
		}
		if kind == "user" && e.tfGate != e.ghGate {
			t.Errorf("user: tfGate != ghGate")
		}
		if kind == "org" && (e.tfGate == e.ghGate || e.ghGate.Budget() != e.budget) {
			t.Errorf("org: tfGate == ghGate, or ghGate charges another budget")
		}
	}
}

func TestApply_UserKindHasTfGate(t *testing.T) {
	env := setup(t)
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	script(t, env, "apply", 1, "", lineApply502, 1)
	if err := Apply(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if n := countSub(t, env, "apply"); n != 2 {
		t.Errorf("apply calls %d, want 2", n)
	}
	if got := env.clock.sleeps(); !slices.Equal(got, []time.Duration{10 * time.Second}) {
		t.Errorf("sleeps %v", got)
	}
	e, err := prepare(cfg, DefaultOptions(), nil, ghapi.NewBudget(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if e.tfGate == nil || e.ghGate != nil {
		t.Errorf("Apply engine: tfGate %v ghGate %v", e.tfGate, e.ghGate)
	}
}

func TestPlanAll_FirstStackAlone(t *testing.T) {
	env := setup(t)
	cfg := userTree(t, "a", "b", "c")
	if _, err := PlanAll(cfg, 3, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	dd := func(r string) string { return filepath.Join(cfg.Dir, ".terraform-data", "repos", r) }
	seq := readSeq(t, env.tfLog)
	lastA, firstOther := -1, -1
	for i, s := range seq {
		if strings.HasSuffix(s, " "+dd("a")) {
			lastA = i
		}
		if firstOther < 0 && (s == "TF init "+dd("b") || s == "TF init "+dd("c")) {
			firstOther = i
		}
	}
	if lastA < 0 || firstOther < 0 || lastA > firstOther {
		t.Fatalf("repos/a's last call at %d, first init of b/c at %d:\n%s", lastA, firstOther, strings.Join(seq, "\n"))
	}
}

func TestPlanAll_SummaryHasRetriesLine(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	script(t, e, "plan", 1, "", lineRateReset, 1)
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	sum := withoutDigest(t, string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile))))
	if !strings.HasSuffix(sum, "\n# retries: 1, waited: 41m5s\n") || !strings.HasPrefix(sum, "repos/a: No changes.\n") {
		t.Errorf("summary:\n%s", sum)
	}
	if !strings.Contains(stdoutText(), "retries: 1, waited: 41m5s") {
		t.Errorf("stdout:\n%s", stdoutText())
	}
}

func TestApplyAll_IgnoresCommentLines(t *testing.T) {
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
	script(t, e, "plan", 1, "", lineRateReset, 1)
	if _, err := PlanAll(cfg, 4, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if sum := string(mustRead(t, filepath.Join(cfg.Dir, SummaryFile))); !strings.Contains(sum, "\n# retries: 1,") {
		t.Fatalf("no # line in summary:\n%s", sum)
	}
	if err := ApplyAll(cfg, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := applied(t, e); !slices.Equal(got, []string{"org.tfplan", "b.tfplan"}) {
		t.Fatalf("applied %q, want the org first, then b", got)
	}
}

func TestUpdateSummary_KeepsCommentLinesLast(t *testing.T) {
	setup(t)
	cfg := userTree(t, "a", "b", "c")
	sumPath := filepath.Join(cfg.Dir, SummaryFile)
	if err := os.MkdirAll(filepath.Dir(sumPath), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(sumPath, []byte("repos/a: No changes.\nrepos/b: No changes.\n# retries: 0, waited: 0s\n"), 0o644)
	if _, err := Plan(cfg, RepoStack("c"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got, want := string(mustRead(t, sumPath)), "repos/a: No changes.\nrepos/b: No changes.\nrepos/c: No changes.\n# retries: 0, waited: 0s\n"; got != want {
		t.Fatalf("summary\n%s\nwant\n%s", got, want)
	}
	// Replacing an existing entry keeps the # line last too.
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if got := string(mustRead(t, sumPath)); !strings.HasSuffix(got, "repos/c: No changes.\n# retries: 0, waited: 0s\n") {
		t.Fatalf("summary\n%s", got)
	}
}

func TestPlanAll_ProgressLinesOnStderr(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a", "b")
	script(t, e, "plan", 2, "", lineREST502, 1) // the first of b's plans (a runs alone first)
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{"a", "b"} {
		for _, want := range []string{"github-yaml: stack repos/" + r + ": started\n", "github-yaml: stack repos/" + r + ": done (No changes.) in "} {
			if !strings.Contains(stderrText(), want) {
				t.Errorf("stderr lacks %q:\n%s", want, stderrText())
			}
		}
	}
	if !strings.Contains(stderrText(), "stack repos/b: tofu plan hit REST 5xx; waiting 10s then retrying (attempt 1/6)") {
		t.Errorf("no retry line:\n%s", stderrText())
	}
}

func TestPlan_HeartbeatWhileChildRuns(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	old := heartbeatEvery
	heartbeatEvery = 50 * time.Millisecond
	t.Cleanup(func() { heartbeatEvery = old })
	dir := filepath.Join(e.tmp, "tfscript")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_TF_SCRIPT_DIR", dir)
	os.WriteFile(filepath.Join(dir, "plan.1.sleep"), []byte("0.3\n"), 0o644)
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if want := "stack repos/a: tofu plan still running after"; !strings.Contains(stderrText(), want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderrText())
	}
}

func TestPlan_ForwardsProviderRateLimitWarn(t *testing.T) {
	// Both texts checked against github/transport.go:98,109 of provider v6.13.0.
	for _, tc := range []struct{ raw, want string }{
		{
			"2026-11-28T12:00:00.000Z [WARN]  provider.terraform-provider-github_v6.13.0: [WARN] Rate limit 5000 reached, sleeping for 41m0s (until 2026-11-28 12:41:00 +0000 UTC) before retrying: tf_provider_addr=registry.terraform.io/integrations/github",
			"stack repos/a: provider waiting on GitHub: Rate limit 5000 reached, sleeping for 41m0s (until 2026-11-28 12:41:00 +0000 UTC) before retrying\n",
		},
		{
			"2026-11-28T12:00:00.000Z [WARN]  provider.terraform-provider-github_v6.13.0: [WARN] Abuse detection mechanism triggered, sleeping for 1m0s before retrying: tf_provider_addr=registry.terraform.io/integrations/github",
			"stack repos/a: provider waiting on GitHub: Abuse detection mechanism triggered, sleeping for 1m0s before retrying\n",
		},
	} {
		e := setup(t)
		cfg := userTree(t, "a")
		dir := filepath.Join(e.tmp, "tfscript")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKE_TF_SCRIPT_DIR", dir)
		os.WriteFile(filepath.Join(dir, "plan.1.err"), []byte(tc.raw+"\n"), 0o644)
		if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stderrText(), tc.want) {
			t.Errorf("stderr lacks %q:\n%s", tc.want, stderrText())
		}
	}
}

func TestProviderWarnWriter_PartialLines(t *testing.T) {
	setup(t)
	var dst strings.Builder
	w := &providerWarnWriter{w: &dst, stack: "repos/a"}
	in := "x\nRate limit 5000 reached, sleeping for 1s (until t) bef"
	w.Write([]byte(in))
	if strings.Contains(stderrText(), "provider waiting") {
		t.Fatal("forwarded a partial line")
	}
	w.Write([]byte("ore retrying"))
	w.Close()
	if dst.String() != in+"ore retrying" {
		t.Errorf("bytes changed: %q", dst.String())
	}
	if !strings.Contains(stderrText(), "stack repos/a: provider waiting on GitHub: Rate limit 5000 reached, sleeping for 1s (until t) before retrying\n") {
		t.Errorf("stderr:\n%s", stderrText())
	}
}

func TestApply_NoRetryAfterWritesStarted(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	script(t, e, "apply", 1, lineWriteStarted, lineApply502, 1)
	err := Apply(cfg, RepoStack("a"), DefaultOptions())
	var ai *ApplyInterruptedError
	if !errors.As(err, &ai) || ai.Stack != RepoStack("a") || ai.Batch {
		t.Fatalf("err %T %v", err, err)
	}
	if want := "apply of repos/a stopped mid-way on REST 5xx; GitHub may be partly changed. Run: task plan -- --repo a, then (owner go) task apply -- --repo a"; err.Error() != want {
		t.Errorf("err\n%s\nwant\n%s", err, want)
	}
	if n := countSub(t, e, "apply"); n != 1 {
		t.Errorf("apply calls %d, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, PlanFile(RepoStack("a")))); !os.IsNotExist(err) {
		t.Errorf("plan file kept after a partial apply: %v", err)
	}
	if got := e.clock.sleeps(); len(got) != 0 {
		t.Errorf("sleeps %v", got)
	}
}

func TestApply_RetriesBeforeWrites(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	script(t, e, "apply", 1, "", lineApply502, 1)
	if err := Apply(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	var applies [][]string
	for _, c := range readCalls(t, e.tfLog) {
		if c.sub() == "apply" {
			applies = append(applies, c.args)
		}
	}
	if len(applies) != 2 || !slices.Equal(applies[0], applies[1]) {
		t.Fatalf("apply calls %q", applies)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, PlanFile(RepoStack("a")))); !os.IsNotExist(err) {
		t.Errorf("plan file kept after success: %v", err)
	}
}

func TestApplyAll_InterruptedSaysPlanAll(t *testing.T) {
	e := setup(t)
	dir := filepath.Join(e.tmp, "shows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{"a", "b"} {
		os.WriteFile(filepath.Join(dir, r+".txt"), []byte("Plan: 0 to add, 1 to change, 0 to destroy.\n"), 0o644)
	}
	t.Setenv("FAKE_TF_DIR", dir)
	cfg := userTree(t, "a", "b")
	if _, err := PlanAll(cfg, 2, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	script(t, e, "apply", 2, lineWriteStarted, lineApply502, 1)
	err := ApplyAll(cfg, DefaultOptions())
	var ai *ApplyInterruptedError
	if !errors.As(err, &ai) || !ai.Batch {
		t.Fatalf("err %T %v", err, err)
	}
	if want := "apply-all stopped mid-way in repos/b on REST 5xx; the stacks before it are applied. Run: task plan-all, then (owner go) task apply-all"; err.Error() != want {
		t.Errorf("err\n%s\nwant\n%s", err, want)
	}
}

// lockBody is the body of Terraform's state-lock diagnostic under S3-native
// locking (statemgr.LockError: the failed conditional PutObject first, then
// Lock Info). The SDK line carries `RequestID: r,` ahead of the lock's ID.
var lockBody = []string{
	"Error: Error acquiring the state lock",
	"",
	"Error message: " + lineS3Lock412,
	"Lock Info:",
	lineLockID,
	"  Path:      tf-state/github/jdoe/repos/a.tfstate",
	"  Operation: OperationTypePlan",
	"  Info:      ",
}

// lockOutputs are lockBody as `-no-color` prints it, and as plan and apply
// print it (red `│ ` border with ANSI codes; checked against terraform
// v1.17.2 output on 2026-11-28).
func lockOutputs() map[string]string {
	bordered := []string{"\x1b[31m╷\x1b[0m\x1b[0m"}
	for _, l := range lockBody {
		bordered = append(bordered, "\x1b[31m│\x1b[0m \x1b[0m"+l)
	}
	bordered = append(bordered, "\x1b[31m╵\x1b[0m\x1b[0m")
	return map[string]string{
		"plain":    strings.Join(lockBody, "\n"),
		"bordered": strings.Join(bordered, "\n"),
	}
}

func TestLockErrorNotRetried(t *testing.T) {
	for name, lockOut := range lockOutputs() {
		t.Run(name, func(t *testing.T) { testLockErrorNotRetried(t, lockOut) })
	}
}

func testLockErrorNotRetried(t *testing.T, lockOut string) {
	const id = "3c2e7a1b-0000-0000-0000-000000000000"

	e := setup(t)
	cfg := userTree(t, "a")
	script(t, e, "plan", 1, "", lockOut, 1)
	_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
	var le *LockedError
	if !errors.As(err, &le) || le.LockID != id || le.Stack != RepoStack("a") {
		t.Fatalf("plan: err %T %v", err, err)
	}
	if !strings.Contains(err.Error(), "tofu force-unlock "+id) {
		t.Errorf("plan: err %v", err)
	}
	if n := countSub(t, e, "plan"); n != 1 {
		t.Errorf("plan calls %d, want 1", n)
	}

	e = setup(t)
	cfg = userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	script(t, e, "apply", 1, "", lockOut, 1)
	err = Apply(cfg, RepoStack("a"), DefaultOptions())
	if !errors.As(err, &le) || le.LockID != id {
		t.Fatalf("apply: err %T %v", err, err)
	}
	if !strings.Contains(err.Error(), "tofu force-unlock "+id) {
		t.Errorf("apply: err %v", err)
	}
	if n := countSub(t, e, "apply"); n != 1 {
		t.Errorf("apply calls %d, want 1", n)
	}
	if got := e.clock.sleeps(); len(got) != 0 {
		t.Errorf("sleeps %v", got)
	}
}

func TestInitArgsLockfile(t *testing.T) {
	setup(t)
	cfg := userTree(t, "a")
	for _, lock := range []bool{false, true} {
		c := cfg
		c.Backend.Lock = lock
		args := (&engine{cfg: c}).initArgs("k")
		has := slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "use_lockfile") })
		if has != lock {
			t.Errorf("lock=%v: argv %q", lock, args)
		}
		if lock && !slices.Contains(args, "-backend-config=use_lockfile=true") {
			t.Errorf("lock=true: argv %q", args)
		}
		if !slices.Contains(args, "-backend-config=max_retries=10") {
			t.Errorf("lock=%v: no max_retries: %q", lock, args)
		}
	}
}

func TestPlanArgsHaveLockTimeout(t *testing.T) {
	for _, tc := range []struct {
		timeout time.Duration
		want    string
	}{{0, "-lock-timeout=5m0s"}, {5 * time.Second, "-lock-timeout=5s"}} {
		e := setup(t)
		cfg := userTree(t, "a")
		opt := DefaultOptions()
		if tc.timeout != 0 {
			opt.LockTimeout = tc.timeout
		}
		if _, err := Plan(cfg, RepoStack("a"), opt); err != nil {
			t.Fatal(err)
		}
		if err := Apply(cfg, RepoStack("a"), opt); err != nil {
			t.Fatal(err)
		}
		for _, c := range readCalls(t, e.tfLog) {
			if (c.sub() == "plan" || c.sub() == "apply") && !slices.Contains(c.args, tc.want) {
				t.Errorf("%s argv %q lacks %s", c.sub(), c.args, tc.want)
			}
		}
	}
}

// Positive control (see the commit message): with the GITHUB_LEGACY_CLIENT
// drop entry removed from childEnv, this fails with
// call.env["GITHUB_LEGACY_CLIENT"] == "false".
func TestEnvScrubsLegacyClient(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	ucfg := userTree(t, "a")
	if _, err := Plan(ucfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	ocfg := tree(t, "org", "", orgFiles(nil))
	if _, err := Plan(ocfg, OrgStack(), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, c := range readCalls(t, e.tfLog) {
		switch c.sub() {
		case "init", "plan", "show":
			seen++
			if v, ok := c.env["GITHUB_LEGACY_CLIENT"]; ok {
				t.Errorf("%s: GITHUB_LEGACY_CLIENT=%q reached terraform", c.sub(), v)
			}
			if c.env["TF_PLUGIN_CACHE_DIR"] == "" {
				t.Errorf("%s: no TF_PLUGIN_CACHE_DIR", c.sub())
			}
		}
	}
	if seen < 8 {
		t.Fatalf("only %d init/plan/show calls", seen)
	}
}

func TestChildEnvSetsProviderWarnLog(t *testing.T) {
	e := setup(t)
	cfg := userTree(t, "a")
	if _, err := Plan(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if err := Apply(cfg, RepoStack("a"), DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	subs := map[string]bool{}
	for _, c := range readCalls(t, e.tfLog) {
		switch c.sub() {
		case "init", "plan", "apply":
			subs[c.sub()] = true
			if c.env["TF_LOG_PROVIDER"] != "WARN" {
				t.Errorf("%s: TF_LOG_PROVIDER=%q", c.sub(), c.env["TF_LOG_PROVIDER"])
			}
		}
	}
	if len(subs) != 3 {
		t.Fatalf("calls seen: %v", subs)
	}
}

func TestPreflight_PrintsTokenExpiryInfo(t *testing.T) {
	e := setup(t)
	orgRoutes(e)
	cfg := tree(t, "org", "", orgFiles(nil))
	e.gh.header["GitHub-Authentication-Token-Expiration"] = "2026-12-08 10:00:00 UTC"
	c := ghapi.New(e.gh.srv.URL, "ghp_test123")
	if _, err := Preflight(c, cfg, []Stack{OrgStack()}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderrText(), "github-yaml: info: token expires: 2026-12-08\n") {
		t.Errorf("stderr:\n%s", stderrText())
	}
	delete(e.gh.header, "GitHub-Authentication-Token-Expiration")
	Stderr.(*strings.Builder).Reset()
	if _, err := Preflight(ghapi.New(e.gh.srv.URL, "ghp_test123"), cfg, []Stack{OrgStack()}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderrText(), "github-yaml: info: token expiry: not reported\n") {
		t.Errorf("stderr:\n%s", stderrText())
	}
	if strings.Contains(stderrText(), "ghp_test123") || strings.Contains(stderrText(), "Authorization") {
		t.Errorf("stderr leaks the token:\n%s", stderrText())
	}
}

func TestExitErrorTypes(t *testing.T) {
	if got := (&LockedError{Stack: OrgStack(), LockID: "x"}).Error(); got != `org: state locked by another run (lock ID x); if no other run is active, the owner runs tofu force-unlock x for this stack (config repo README "After exit 75")` {
		t.Errorf("LockedError: %s", got)
	}
	if got := (&ApplyInterruptedError{Stack: OrgStack(), Marker: "network"}).Error(); got != "apply of org stopped mid-way on network; GitHub may be partly changed. Run: task plan -- --org, then (owner go) task apply -- --org" {
		t.Errorf("ApplyInterruptedError: %s", got)
	}
	if stackFlag(RepoStack("x")) != "--repo x" || stackFlag(OrgStack()) != "--org" {
		t.Error("stackFlag")
	}
}

// A user-kind config with only private repos sends one GET of each repo in
// the per-stack checks (the merge-settings check, in every scope); its
// response, even a 404, carries the expiry, so no probe follows. When the
// per-stack checks send nothing, Preflight learns the expiry with one
// /rate_limit probe.
func TestPreflight_TokenExpiryUserPrivateOnly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stacks []Stack
		want   []string
	}{
		{"repo stack", []Stack{RepoStack("a")}, []string{"/repos/jdoe/a"}},
		{"no stack checks", nil, []string{"/rate_limit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.gh.routes["/rate_limit"] = `{"resources":{}}`
			cfg := userTree(t, "a") // repos default to private
			e.gh.header["GitHub-Authentication-Token-Expiration"] = "2026-12-08 10:00:00 UTC"
			warnings, err := Preflight(ghapi.New(e.gh.srv.URL, "ghp_test123"), cfg, tc.stacks)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(stderrText(), "github-yaml: info: token expires: 2026-12-08\n") {
				t.Errorf("stderr:\n%s", stderrText())
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0], "expires on 2026-12-08 (within 30 days)") {
				t.Errorf("warnings %q", warnings)
			}
			if hits := e.gh.hitsCopy(); !slices.Equal(hits, tc.want) {
				t.Errorf("hits %q, want %q", hits, tc.want)
			}
		})
	}
}

// In state mode git the lock is an OS file lock held only while another
// local run is active, and the config README's git-mode runbook says never
// to remove it by hand: the message must not offer tofu force-unlock. S3
// mode keeps force-unlock. Both name "After exit 75".
func TestLockedError_ModeAware(t *testing.T) {
	git := (&LockedError{Stack: RepoStack("a"), LockID: "x", GitState: true}).Error()
	if want := `repos/a: state locked by another run (lock ID x); another github-yaml run on this machine holds the lock: wait for it to end and rerun the same command; never remove the lock by hand (config repo README "After exit 75")`; git != want {
		t.Errorf("git mode:\n got %s\nwant %s", git, want)
	}
	if strings.Contains(git, "force-unlock") {
		t.Errorf("git mode offers force-unlock: %s", git)
	}
	s3 := (&LockedError{Stack: RepoStack("a"), LockID: "x"}).Error()
	if !strings.Contains(s3, "tofu force-unlock x") || !strings.Contains(s3, `"After exit 75"`) {
		t.Errorf("s3 mode: %s", s3)
	}
}

// A held lock in a git-mode run is reported in the git-mode wording.
func TestLockErrorGitModeRun(t *testing.T) {
	const id = "3c2e7a1b-0000-0000-0000-000000000000"
	e := setup(t)
	cfg := userTree(t, "a")
	gitMode(t, e, &cfg)
	script(t, e, "plan", 1, "", lockOutputs()["plain"], 1)
	_, err := Plan(cfg, RepoStack("a"), DefaultOptions())
	var le *LockedError
	if !errors.As(err, &le) || !le.GitState || le.LockID != id {
		t.Fatalf("plan: err %T %v", err, err)
	}
	if strings.Contains(err.Error(), "force-unlock") || !strings.Contains(err.Error(), "never remove the lock by hand") {
		t.Errorf("plan: err %v", err)
	}
}

// In summary (a public run log), the GitHub clients of plan and apply name a
// request in their wait and retry lines only by method and owner/repository
// (ghapi.WithShortPaths): the rest of a path can name an environment. In
// full they log the whole path, as before.
func TestRunnerClients_ShortPathsInSummary(t *testing.T) {
	const p = "/repos/o/r/environments/sentinel-env/variables"
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if hits++; hits%2 == 1 { // every first try is limited once
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("GITHUB_API_URL", srv.URL)
	clock := time.Unix(1_700_000_000, 0)
	oldNow, oldSleep, oldStderr := now, sleep, Stderr
	now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	sleep = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(d)
		return nil
	}
	var buf bytes.Buffer
	Stderr = &buf
	t.Cleanup(func() { now, sleep, Stderr = oldNow, oldSleep, oldStderr })

	for _, log := range []string{LogFull, LogSummary} {
		buf.Reset()
		opt := Options{Log: log, RetryBudget: time.Hour}
		gh, budget, err := invocationClient(opt)
		if err != nil {
			t.Fatal(err)
		}
		if err := gh.Get(context.Background(), p, nil); err != nil {
			t.Fatalf("%s: plan client: %v", log, err)
		}
		e := &engine{cfg: config.Config{Owner: "o", Kind: "org"}, opt: opt, budget: budget}
		api, err := e.apiClient()
		if err != nil {
			t.Fatal(err)
		}
		if err := api.Get(context.Background(), p, nil); err != nil {
			t.Fatalf("%s: API step client: %v", log, err)
		}
		out := buf.String()
		if n := strings.Count(out, "rate limited (retry-after) on GET "); n != 2 {
			t.Fatalf("%s: want two wait lines, got %d:\n%s", log, n, out)
		}
		switch log {
		case LogFull:
			if strings.Count(out, "on GET "+p+":") != 2 {
				t.Errorf("full: the whole path is not logged:\n%s", out)
			}
		case LogSummary:
			if strings.Count(out, "on GET /repos/o/r/[...]:") != 2 || strings.Contains(out, "sentinel") {
				t.Errorf("summary: a path beyond the repository is logged:\n%s", out)
			}
		}
	}
}
