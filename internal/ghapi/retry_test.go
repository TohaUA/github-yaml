package ghapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "ghp_test123"

// reply is one scripted answer of fakeRT: an HTTP response, or err.
type reply struct {
	status int
	header map[string]string
	body   string
	err    error
}

// fakeRT answers call i with steps[i]() (the last step repeats). Steps are
// funcs so a reset header can be computed from the fake time at serve time.
type fakeRT struct {
	mu    sync.Mutex
	steps []func() reply
	calls int
}

func (f *fakeRT) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	i := min(f.calls, len(f.steps)-1)
	f.calls++
	step := f.steps[i]
	f.mu.Unlock()
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		r.Body.Close()
	}
	s := step()
	if s.err != nil {
		return nil, s.err
	}
	h := http.Header{}
	for k, v := range s.header {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: s.status, Header: h, Body: io.NopCloser(strings.NewReader(s.body)), Request: r}, nil
}

func (f *fakeRT) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func rt(steps ...func() reply) *fakeRT { return &fakeRT{steps: steps} }

func fixed(r reply) func() reply { return func() reply { return r } }

func okJSON(body string) func() reply { return fixed(reply{status: 200, body: body}) }

// primaryIn answers a REST primary limit whose reset is d after now() at
// serve time.
func primaryIn(now func() time.Time, d time.Duration) func() reply {
	return func() reply {
		return reply{status: 403, body: `{"message":"API rate limit exceeded"}`, header: map[string]string{
			"X-RateLimit-Remaining": "0",
			"X-RateLimit-Reset":     strconv.FormatInt(now().Add(d).Unix(), 10),
		}}
	}
}

var secondary403 = fixed(reply{status: 403, body: `{"message":"You have exceeded a secondary rate limit."}`})

// logBuf collects log lines; safe for concurrent use.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) log(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.b, format+"\n", args...)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newTestClient(f *fakeRT, ck *clock, lb *logBuf, opts ...Option) *Client {
	base := []Option{
		WithHTTPClient(&http.Client{Transport: f}),
		WithClock(ck.Now, ck.Sleep),
		WithLogger(lb.log),
	}
	return New("https://api.example.test", testToken, append(base, opts...)...)
}

func newClock() *clock { return &clock{now: time.Unix(1_700_000_000, 0)} }

func wantSleeps(t *testing.T, ck *clock, want ...time.Duration) {
	t.Helper()
	if want == nil {
		want = []time.Duration{}
	}
	got := ck.slept
	if got == nil {
		got = []time.Duration{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sleeps %v, want %v", got, want)
	}
}

func TestRetry_PrimaryResetWaitedNotFailed(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(primaryIn(ck.Now, 40*time.Minute), okJSON(`[]`))
	if err := newTestClient(f, ck, lb).Get(context.Background(), "/repos/o/r/rulesets?per_page=100", nil); err != nil {
		t.Fatal(err)
	}
	wantSleeps(t, ck, 40*time.Minute+time.Second)
	if !strings.Contains(lb.String(), "rate limited (primary) on GET /repos/o/r/rulesets: waiting 40m1s") {
		t.Fatalf("log:\n%s", lb)
	}
	if !strings.Contains(lb.String(), "resumed GET /repos/o/r/rulesets after 40m1s") {
		t.Fatalf("no resumed line:\n%s", lb)
	}
}

func TestRetry_LogLineFormat(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(primaryIn(ck.Now, 40*time.Minute), okJSON(`[]`))
	if err := newTestClient(f, ck, lb).Get(context.Background(), "/repos/o/r/rulesets", nil); err != nil {
		t.Fatal(err)
	}
	until := ck.now.UTC().Format("15:04:05") // the instant clock now sits at the block's end
	want := "rate limited (primary) on GET /repos/o/r/rulesets: waiting 40m1s until " + until + "Z (retry 1, waited 0s so far)\n"
	if !strings.HasPrefix(lb.String(), want) {
		t.Fatalf("log:\n%s\nwant prefix:\n%s", lb, want)
	}
}

func TestRetry_SecondaryNoHeadersBacksOff(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(secondary403, secondary403, secondary403, okJSON(`{}`))
	if err := newTestClient(f, ck, lb).Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	wantSleeps(t, ck, time.Minute, 2*time.Minute, 4*time.Minute)
	if !strings.Contains(lb.String(), "rate limited (secondary) on GET /x") {
		t.Fatalf("log:\n%s", lb)
	}
}

func TestRetry_SecondaryCappedAt15m(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(secondary403, secondary403, secondary403, secondary403, secondary403, secondary403, okJSON(`{}`))
	if err := newTestClient(f, ck, lb).Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	wantSleeps(t, ck, time.Minute, 2*time.Minute, 4*time.Minute, 8*time.Minute, 15*time.Minute, 15*time.Minute)
}

func TestRetry_RetryAfter(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 429, header: map[string]string{"Retry-After": "7"}}), okJSON(`{}`))
	if err := newTestClient(f, ck, lb).Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	wantSleeps(t, ck, 7*time.Second)
	if !strings.Contains(lb.String(), "rate limited (retry-after) on GET /x: waiting 7s") {
		t.Fatalf("log:\n%s", lb)
	}
}

func TestRetry_RetryAfterZeroIsOneSecond(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 429, header: map[string]string{"Retry-After": "0"}}), okJSON(`{}`))
	if err := newTestClient(f, ck, lb).Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	wantSleeps(t, ck, time.Second)
}

func TestRetry_Bare429BacksOff(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	bare := fixed(reply{status: 429})
	f := rt(bare, bare, okJSON(`{}`))
	if err := newTestClient(f, ck, lb).Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	wantSleeps(t, ck, time.Minute, 2*time.Minute)
}

func TestRetry_5xxThenOK(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 502, body: "bad gateway"}), fixed(reply{status: 503}), okJSON(`{}`))
	if err := newTestClient(f, ck, lb).Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	if len(ck.slept) != 2 {
		t.Fatalf("sleeps %v, want 2", ck.slept)
	}
	if d := ck.slept[0]; d < 1600*time.Millisecond || d > 2400*time.Millisecond {
		t.Fatalf("first backoff %v, want 2s ±20%%", d)
	}
	if d := ck.slept[1]; d < 3200*time.Millisecond || d > 4800*time.Millisecond {
		t.Fatalf("second backoff %v, want 4s ±20%%", d)
	}
	for _, want := range []string{"transient error (5xx 502) on GET /x: retrying in", "(attempt 1/10)", "transient error (5xx 503)", "(attempt 2/10)"} {
		if !strings.Contains(lb.String(), want) {
			t.Fatalf("log lacks %q:\n%s", want, lb)
		}
	}
}

func TestRetry_5xxBackoffCappedAt2m(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 500}))
	_ = newTestClient(f, ck, lb).Get(context.Background(), "/x", nil)
	if len(ck.slept) != 9 {
		t.Fatalf("sleeps %v, want 9", ck.slept)
	}
	for _, d := range ck.slept {
		if d > 144*time.Second {
			t.Fatalf("backoff %v exceeds 2m +20%%", d)
		}
	}
	if d := ck.slept[len(ck.slept)-1]; d < 96*time.Second {
		t.Fatalf("last backoff %v, want the 2m cap ±20%%", d)
	}
}

func TestRetry_5xxMaxAttempts(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 502}))
	err := newTestClient(f, ck, lb).Get(context.Background(), "/x", nil)
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("err %v", err)
	}
	if f.Calls() != 10 || len(ck.slept) != 9 {
		t.Fatalf("calls %d sleeps %d, want 10 and 9", f.Calls(), len(ck.slept))
	}
}

func TestRetry_NetworkErrorThenOK(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{err: io.ErrUnexpectedEOF}), okJSON(`{}`))
	if err := newTestClient(f, ck, lb).Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	if f.Calls() != 2 {
		t.Fatalf("calls %d", f.Calls())
	}
	if !strings.Contains(lb.String(), "transient error (network)") {
		t.Fatalf("log:\n%s", lb)
	}
}

func TestRetry_PlainForbiddenNotRetried(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 403, body: `{"message":"Resource not accessible by integration"}`}))
	err := newTestClient(f, ck, lb).Get(context.Background(), "/x", nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 403 {
		t.Fatalf("err %v, want an *APIError 403", err)
	}
	if f.Calls() != 1 {
		t.Fatalf("calls %d", f.Calls())
	}
	wantSleeps(t, ck)
}

func TestRetry_401NotRetried(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 401, body: `{"message":"Bad credentials"}`}))
	err := newTestClient(f, ck, lb).Get(context.Background(), "/x", nil)
	if err == nil || !strings.Contains(err.Error(), "token rejected") {
		t.Fatalf("err %v", err)
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 401 {
		t.Fatalf("err %v must still unwrap to an *APIError 401", err)
	}
	if f.Calls() != 1 {
		t.Fatalf("calls %d", f.Calls())
	}
	wantSleeps(t, ck)
}

func TestRetry_BudgetExhausted(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(primaryIn(ck.Now, 40*time.Minute), primaryIn(ck.Now, 30*time.Minute), okJSON(`[]`))
	g := NewGate(NewBudget(time.Hour), ck.Now, ck.Sleep, lb.log)
	err := newTestClient(f, ck, lb, WithGate(g)).Get(context.Background(), "/repos/o/r/rulesets", nil)
	wantSleeps(t, ck, 40*time.Minute+time.Second)
	if f.Calls() != 2 {
		t.Fatalf("calls %d", f.Calls())
	}
	if err == nil || !strings.Contains(err.Error(), "gave up after 1 retries, waited 40m1s") || !strings.Contains(err.Error(), "/repos/o/r/rulesets") {
		t.Fatalf("err %v", err)
	}
	var gu *GiveUpError
	if !errors.As(err, &gu) || !errors.Is(err, ErrBudgetSpent) || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err %v is not a *GiveUpError / ErrBudgetSpent", err)
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 403 {
		t.Fatalf("err %v must unwrap to the API error", err)
	}
}

func TestRetry_SingleWaitOverCap(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(primaryIn(ck.Now, 66*time.Minute), okJSON(`{}`))
	g := NewGate(NewBudget(3*time.Hour), ck.Now, ck.Sleep, lb.log)
	err := newTestClient(f, ck, lb, WithGate(g)).Get(context.Background(), "/x", nil)
	if err == nil || !strings.Contains(err.Error(), "would wait") || !strings.Contains(err.Error(), "limit 1h5m0s") || strings.Contains(err.Error(), "gave up after") {
		t.Fatalf("err %v", err)
	}
	var ae *APIError
	if !errors.Is(err, ErrRateLimited) || errors.Is(err, ErrBudgetSpent) || !errors.As(err, &ae) || ae.Status != 403 {
		t.Fatalf("err %v: want ErrRateLimited (not ErrBudgetSpent) wrapping the 403", err)
	}
	if f.Calls() != 1 {
		t.Fatalf("calls %d", f.Calls())
	}
	wantSleeps(t, ck)
}

func TestRetry_RateLimitBoundedByBudget(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 429, header: map[string]string{"Retry-After": "1"}}))
	g := NewGate(NewBudget(10*time.Second), ck.Now, ck.Sleep, lb.log)
	err := newTestClient(f, ck, lb, WithGate(g)).Get(context.Background(), "/x", nil)
	want := make([]time.Duration, 10)
	for i := range want {
		want[i] = time.Second
	}
	wantSleeps(t, ck, want...)
	if f.Calls() != 11 {
		t.Fatalf("calls %d, want 11", f.Calls())
	}
	if err == nil || !strings.Contains(err.Error(), "gave up after 10 retries, waited 10s") {
		t.Fatalf("err %v", err)
	}
}

func TestRetry_BudgetZeroFailsFast(t *testing.T) {
	for _, r := range []reply{
		{status: 429, header: map[string]string{"Retry-After": "1"}},
		{status: 502},
	} {
		ck, lb := newClock(), &logBuf{}
		f := rt(fixed(r), okJSON(`{}`))
		g := NewGate(NewBudget(0), ck.Now, ck.Sleep, lb.log)
		if err := newTestClient(f, ck, lb, WithGate(g)).Get(context.Background(), "/x", nil); err == nil {
			t.Fatalf("%d: want an error", r.status)
		}
		if f.Calls() != 1 {
			t.Fatalf("%d: calls %d", r.status, f.Calls())
		}
		wantSleeps(t, ck)
	}
}

type viewer struct {
	Viewer struct{ Login string } `json:"viewer"`
}

func TestRetry_GraphQLPrimary200(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(func() reply {
		return reply{status: 200, body: `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for user ID 1."}]}`, header: map[string]string{
			"X-RateLimit-Remaining": "0",
			"X-RateLimit-Reset":     strconv.FormatInt(ck.Now().Add(5*time.Minute).Unix(), 10),
		}}
	}, okJSON(`{"data":{"viewer":{"login":"jdoe"}}}`))
	var out viewer
	if err := newTestClient(f, ck, lb).GraphQL(context.Background(), "{ viewer { login } }", nil, &out); err != nil {
		t.Fatal(err)
	}
	wantSleeps(t, ck, 5*time.Minute+time.Second)
	if out.Viewer.Login != "jdoe" {
		t.Fatalf("out %+v", out)
	}
	if !strings.Contains(lb.String(), "rate limited (primary) on POST /graphql") {
		t.Fatalf("log:\n%s", lb)
	}
}

func TestRetry_GraphQLRateLimitedTypeWithoutHeaders(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(okJSON(`{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`), okJSON(`{"data":{}}`))
	if err := newTestClient(f, ck, lb).GraphQL(context.Background(), "{ viewer { login } }", nil, nil); err != nil {
		t.Fatal(err)
	}
	wantSleeps(t, ck, time.Minute)
}

func TestRetry_GraphQLSecondary403(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(secondary403, okJSON(`{"data":{"viewer":{"login":"jdoe"}}}`))
	var out viewer
	if err := newTestClient(f, ck, lb).GraphQL(context.Background(), "{ viewer { login } }", nil, &out); err != nil {
		t.Fatal(err)
	}
	wantSleeps(t, ck, time.Minute)
	if out.Viewer.Login != "jdoe" {
		t.Fatalf("out %+v", out)
	}
}

func TestRetry_GraphQLSecondaryErrorsEntry(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(okJSON(`{"errors":[{"message":"You have exceeded a secondary rate limit."}]}`), okJSON(`{"data":{}}`))
	if err := newTestClient(f, ck, lb).GraphQL(context.Background(), "{ viewer { login } }", nil, nil); err != nil {
		t.Fatal(err)
	}
	wantSleeps(t, ck, time.Minute)
}

func TestRetry_GraphQLLastQuotaSuccessNotRetried(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 200, body: `{"data":{"viewer":{"login":"jdoe"}}}`, header: map[string]string{
		"X-RateLimit-Remaining": "0",
		"X-RateLimit-Reset":     strconv.FormatInt(ck.Now().Add(time.Hour).Unix(), 10),
	}}))
	var out viewer
	if err := newTestClient(f, ck, lb).GraphQL(context.Background(), "{ viewer { login } }", nil, &out); err != nil {
		t.Fatal(err)
	}
	if f.Calls() != 1 || out.Viewer.Login != "jdoe" {
		t.Fatalf("calls %d out %+v", f.Calls(), out)
	}
	wantSleeps(t, ck)
}

func TestRetry_GraphQLPlainErrorNotRetried(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	f := rt(okJSON(`{"errors":[{"type":"NOT_FOUND","message":"x"}]}`))
	err := newTestClient(f, ck, lb).GraphQL(context.Background(), "{ viewer { login } }", nil, nil)
	var ge *GraphQLError
	if !errors.As(err, &ge) {
		t.Fatalf("err %v, want a *GraphQLError", err)
	}
	if f.Calls() != 1 {
		t.Fatalf("calls %d", f.Calls())
	}
	wantSleeps(t, ck)
}

func TestRetry_LogHasNoSecrets(t *testing.T) {
	ck, lb := newClock(), &logBuf{}
	leak := `{"message":"You have exceeded a secondary rate limit. ` + testToken + ` Authorization"}`
	c := newTestClient(rt(
		primaryIn(ck.Now, time.Minute),
		fixed(reply{status: 403, body: leak}),
		fixed(reply{status: 502, body: leak}),
		okJSON(`{}`),
	), ck, lb)
	if err := c.Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	c = newTestClient(rt(
		okJSON(`{"errors":[{"type":"RATE_LIMITED","message":"`+testToken+` Authorization"}]}`),
		okJSON(`{"data":{}}`),
	), ck, lb)
	if err := c.GraphQL(context.Background(), "{ viewer { login } }", nil, nil); err != nil {
		t.Fatal(err)
	}
	log := lb.String()
	if !strings.Contains(log, "rate limited (primary)") || !strings.Contains(log, "rate limited (secondary)") || !strings.Contains(log, "transient error (5xx 502)") {
		t.Fatalf("scenarios did not run:\n%s", log)
	}
	if strings.Contains(log, testToken) || strings.Contains(log, "Authorization") {
		t.Fatalf("log leaks:\n%s", log)
	}
}

func TestRealSleepHonoursCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	err := realSleep(ctx, time.Hour)
	if !errors.Is(err, context.Canceled) || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
}

func TestGiveUpErrorText(t *testing.T) {
	base := errors.New("boom")
	err := &GiveUpError{Err: base, Retries: 3, Waited: 90 * time.Second}
	if err.Error() != "boom (gave up after 3 retries, waited 1m30s)" {
		t.Fatalf("%q", err.Error())
	}
	if !errors.Is(err, ErrBudgetSpent) || !errors.Is(err, base) {
		t.Fatal("Is/Unwrap")
	}
}

// WithShortPaths names a request in wait and retry lines, and in a network
// error, by its method and the path cut after the owner and repository (or
// the org or user): the rest of a path can name an environment, a branch or
// a hook, and a public run log must not carry it.
func TestRetry_ShortPathsHideAttributeSegments(t *testing.T) {
	const p = "/repos/o/r/environments/sentinel-env/variables?per_page=100"
	ck, lb2 := newClock(), &logBuf{}
	f := rt(fixed(reply{status: 502}), fixed(reply{err: io.ErrUnexpectedEOF}), primaryIn(ck.Now, time.Minute), okJSON(`{}`))
	if err := newTestClient(f, ck, lb2, WithShortPaths()).Get(context.Background(), p, nil); err != nil {
		t.Fatal(err)
	}
	log := lb2.String()
	for _, want := range []string{"transient error (5xx 502) on GET /repos/o/r/[...]:", "transient error (network) on GET /repos/o/r/[...]:",
		"rate limited (primary) on GET /repos/o/r/[...]:", "resumed GET /repos/o/r/[...] after"} {
		if !strings.Contains(log, want) {
			t.Errorf("no %q in log:\n%s", want, log)
		}
	}
	if strings.Contains(log, "sentinel") {
		t.Errorf("log names the environment:\n%s", log)
	}

	// The error after the last network retry is built from the same text.
	ck, lb2 = newClock(), &logBuf{}
	err := newTestClient(rt(fixed(reply{err: io.ErrUnexpectedEOF})), ck, lb2, WithShortPaths()).Get(context.Background(), p, nil)
	if err == nil || !strings.Contains(err.Error(), "GET /repos/o/r/[...]") || strings.Contains(err.Error()+lb2.String(), "sentinel") {
		t.Fatalf("err %v, log:\n%s", err, lb2)
	}

	// Without the option the full path is logged, as before.
	ck, lb2 = newClock(), &logBuf{}
	if err := newTestClient(rt(fixed(reply{status: 502}), okJSON(`{}`)), ck, lb2).Get(context.Background(), p, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lb2.String(), "on GET /repos/o/r/environments/sentinel-env/variables:") {
		t.Fatalf("the test cannot fail: default log:\n%s", lb2)
	}
}

func TestShortPath(t *testing.T) {
	for in, want := range map[string]string{
		"/repos/o/r":                  "/repos/o/r",
		"/repos/o/r/":                 "/repos/o/r/[...]",
		"/repos/o/r/environments/e/x": "/repos/o/r/[...]",
		"/orgs/o":                     "/orgs/o",
		"/orgs/o/teams/t/members":     "/orgs/o/[...]",
		"/users/u/repos":              "/users/u/[...]",
		"/user/repos":                 "/user/[...]",
		"/graphql":                    "/graphql",
		"/":                           "/",
		"":                            "",
	} {
		if got := shortPath(in); got != want {
			t.Errorf("shortPath(%q) = %q, want %q", in, got, want)
		}
	}
}
