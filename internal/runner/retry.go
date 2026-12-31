package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// Options are the per-invocation knobs of Plan, PlanAll, Apply and ApplyAll.
type Options struct {
	Ctx         context.Context
	RetryBudget time.Duration // wall-clock time blocked on limits; 0 = fail fast
	MaxAttempts int           // attempts per tofu call on transient errors
	LockTimeout time.Duration // -lock-timeout of every plan and apply
	Require     string        // Plan/PlanAll gate: "", RequireAdoptClean, RequireNoChanges, RequireCreatesRepo (plan only)
	Log         string        // LogFull (default; "" too) or LogSummary
	// Classify (--classify on plan and plan-all) ends each stack's summary
	// in its class (ClassifyStack). It never removes a plan; ApplyAll never
	// reads it.
	Classify bool
	// Only (--only on plan-all) limits PlanAll to these stacks, named as
	// StackName gives them (repos/<r>, org). Empty plans every stack.
	Only []string
}

// The --log modes. Summary mode is for CI logs, public ones included
// (design "Decisions after plan drafting" 2): stack names, counts, class and
// gate results, never OpenTofu output or attribute values. A failed stack's
// error is one line (wrapStackErr), apply streams nothing from the child, and
// the CLI prints neither the show text nor per-object lines.
const (
	LogFull    = "full"
	LogSummary = "summary"
)

// LogMode is the --log mode of a run: LogSummary when flag asks for it, and
// always in a public-scope config repo under CI=true, whatever flag says
// (design "Decisions after plan drafting" 5); otherwise flag, LogFull when
// empty. The caller checks flag's value first (CheckLogFlag).
func LogMode(cfg config.Config, flag string) string {
	if flag == LogSummary || (cfg.Scope() == config.ScopePublic && os.Getenv("CI") == "true") {
		return LogSummary
	}
	if flag == "" {
		return LogFull
	}
	return flag
}

// CheckLogFlag refuses a --log value other than full or summary ("" is full).
func CheckLogFlag(flag string) error {
	switch flag {
	case "", LogFull, LogSummary:
		return nil
	}
	return fmt.Errorf("--log must be %s or %s, got %q", LogFull, LogSummary, flag)
}

func (o Options) summary() bool { return o.Log == LogSummary }

// The --require gates (gates.go).
const (
	RequireAdoptClean  = "adopt-clean"
	RequireNoChanges   = "no-changes"
	RequireCreatesRepo = "creates-repo"
)

// DefaultOptions are the CLI defaults.
func DefaultOptions() Options {
	return Options{Ctx: context.Background(), RetryBudget: ghapi.DefaultRetryBudget, MaxAttempts: 6, LockTimeout: 5 * time.Minute, Log: LogFull}
}

func (o Options) ctx() context.Context {
	if o.Ctx == nil {
		return context.Background()
	}
	return o.Ctx
}

// sleep is the runner's sleep (tests replace it, with now): every client,
// gate and stack-level wait the runner builds uses these two.
var sleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// newClient builds the GitHub client of one invocation (tests count calls).
var newClient = ghapi.NewFromEnv

// heartbeatEvery is how often a long-running tofu child is reported.
var heartbeatEvery = 2 * time.Minute

// stackMaxWait is the longest single stack-level rate-limit wait; it mirrors
// ghapi's defaultMaxWait.
const stackMaxWait = 65 * time.Minute

// clockNow and clockSleep read the clock seams at call time.
func clockNow() time.Time                                   { return now() }
func clockSleep(ctx context.Context, d time.Duration) error { return sleep(ctx, d) }

var logMu sync.Mutex

// logf writes `github-yaml: <line>` to Stderr at once. Waits, retries,
// progress and the exit-75 line go through it, never into a stack's buffer.
func logf(format string, args ...any) {
	logMu.Lock()
	defer logMu.Unlock()
	fmt.Fprint(Stderr, "github-yaml: "+fmt.Sprintf(format, args...)+"\n")
}

// Logf is logf for the CLI: it writes the exit-75 line the same way.
func Logf(format string, args ...any) { logf(format, args...) }

// stdWriter writes to Stdout or Stderr (read at write time) under logMu, so
// a streaming child never interleaves with a logf line.
type stdWriter struct{ err bool }

func (s stdWriter) Write(p []byte) (int, error) {
	logMu.Lock()
	defer logMu.Unlock()
	if s.err {
		return Stderr.Write(p)
	}
	return Stdout.Write(p)
}

// clientOpts are the options of an invocation's GitHub client: the clock
// seams, logf and extra; in summary also ghapi.WithShortPaths, so a wait or
// retry line names a request only by method and owner/repository (the rest
// of a path can name an environment, and a summary log can be public).
func (o Options) clientOpts(extra ...ghapi.Option) []ghapi.Option {
	opts := append([]ghapi.Option{ghapi.WithClock(clockNow, clockSleep), ghapi.WithLogger(logf)}, extra...)
	if o.summary() {
		opts = append(opts, ghapi.WithShortPaths())
	}
	return opts
}

// invocationClient builds the one budget, GitHub gate and client of a Plan,
// PlanAll or Refresh invocation.
func invocationClient(opt Options) (*ghapi.Client, *ghapi.Budget, error) {
	budget := ghapi.NewBudget(opt.RetryBudget)
	gate := ghapi.NewGate(budget, clockNow, clockSleep, logf)
	gh, err := newClient(opt.clientOpts(ghapi.WithGate(gate))...)
	if err != nil {
		return nil, nil, fmt.Errorf("preflight: %w (a read token is needed for the GitHub checks)", err)
	}
	return gh, budget, nil
}

type markerKind int

const (
	rateLimit markerKind = iota
	transient
	lock
	decrypt
)

// marker is a retryable (or lock) error in tofu output.
type marker struct {
	name     string
	re       *regexp.Regexp
	kind     markerKind
	initOnly bool
}

func anyOf(texts ...string) *regexp.Regexp {
	q := make([]string, len(texts))
	for i, t := range texts {
		q[i] = regexp.QuoteMeta(t)
	}
	return regexp.MustCompile(strings.Join(q, "|"))
}

// retryableMarkers are matched against each output line in the formats their
// sources print: go-github errors `<METHOD> <URL>: <code> <msg> [...]`, the
// GraphQL client's `non-200 OK status code`, Go network errors, the AWS SDK's
// `operation error S3:` and OpenTofu's own messages (same text as Terraform's,
// checked in OpenTofu v1.13.9 source; docs/opentofu-spike.md "Error-marker
// wording").
var retryableMarkers = []marker{
	{name: "rate limit", re: anyOf("API rate limit exceeded"), kind: rateLimit},
	{name: "secondary rate limit", re: regexp.MustCompile(`(?i)secondary rate limit`), kind: rateLimit},
	{name: "primary rate limit", re: anyOf("primary rate limit reached"), kind: rateLimit},
	{name: "REST 5xx", re: regexp.MustCompile(`https?://\S+: 50[0234] `), kind: transient},
	{name: "GraphQL 5xx", re: regexp.MustCompile(`non-200 OK status code: 50[0234] `), kind: transient},
	{name: "network", re: anyOf("connection reset by peer", "TLS handshake timeout", "i/o timeout", "unexpected EOF", "Client.Timeout exceeded", "connection refused"), kind: transient},
	{name: "S3 backend", re: regexp.MustCompile(`operation error S3: .*(StatusCode: 50[0234]|api error SlowDown)|` + regexp.QuoteMeta("send request failed")), kind: transient},
	{name: "provider install", re: anyOf("Failed to query available provider packages", "Failed to install provider"), kind: transient, initOnly: true},
	{name: "state lock", re: anyOf("Error acquiring the state lock"), kind: lock},
	// Not retryable: a wrong state key (DecryptError). OpenTofu's plan wraps
	// it in a state-lock error, so it wins over the lock marker.
	{name: "state decryption", re: decryptFailRe, kind: decrypt},
}

var logLevelTag = regexp.MustCompile(`\[(WARN|INFO|DEBUG|TRACE)\]`)

// matchMarker finds the marker of a failed call's output. Lines carrying a
// log-level tag are skipped, so a provider WARN line quoting an earlier,
// already waited-out limit never makes a failure retryable. A decrypt
// failure wins over any other marker, then a state lock (neither is
// retried). It returns the marker and the trimmed line it matched.
func matchMarker(output, op string) (marker, string, bool) {
	var lines []string
	for _, l := range strings.Split(output, "\n") {
		if !logLevelTag.MatchString(l) {
			lines = append(lines, l)
		}
	}
	for _, kinds := range [][]markerKind{{decrypt}, {lock}, {rateLimit, transient}} {
		for _, l := range lines {
			for _, m := range retryableMarkers {
				if m.initOnly && op != "init" {
					continue
				}
				if (m.kind == kinds[0] || (len(kinds) > 1 && m.kind == kinds[1])) && m.re.MatchString(l) {
					return m, strings.TrimSpace(l), true
				}
			}
		}
	}
	return marker{}, "", false
}

var (
	rateResetRe = regexp.MustCompile(`\[rate reset in ([0-9hms]+)\]`)
	waitUntilRe = regexp.MustCompile(`wait until (.+?) before sending`)
	monoRe      = regexp.MustCompile(` m=[+-][0-9.]+$`)
	// lockIDRe is the `  ID:  <id>` line of Lock Info, alone on its line
	// after any diagnostic border (`│ `, ANSI codes) and indent, so the
	// `RequestID: r,` of an S3 error line ahead of it never matches.
	lockIDRe = regexp.MustCompile(`(?m)^(?:\x1b\[[0-9;]*m|│|[ \t])*ID:[ \t]+(\S+)[ \t]*$`)
)

// rateLimitWait is the wait for a rate-limit failure: the go-github reset
// (`[rate reset in 41m00s]`) or the non-legacy client's `wait until <time>
// before sending`, plus 5 s. Without either, 60 s doubling per fallback
// (n = fallbacks so far for this call), capped at 15 min.
func rateLimitWait(output string, n int) time.Duration {
	if m := rateResetRe.FindStringSubmatch(output); m != nil {
		if d, err := time.ParseDuration(m[1]); err == nil {
			return d + 5*time.Second
		}
	}
	if m := waitUntilRe.FindStringSubmatch(output); m != nil {
		s := monoRe.ReplaceAllString(m[1], "")
		if t, err := time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", s); err == nil {
			return max(t.Sub(now()), 0) + 5*time.Second
		}
	}
	d := time.Minute
	for range n {
		d *= 2
		if d >= 15*time.Minute {
			return 15 * time.Minute
		}
	}
	return d
}

// transientWait is the stack-level backoff after failed attempt k (1-based):
// 10 s doubling, capped at 2 min.
func transientWait(k int) time.Duration {
	d := 10 * time.Second
	for i := 1; i < k; i++ {
		d *= 2
		if d >= 2*time.Minute {
			return 2 * time.Minute
		}
	}
	return d
}

// LockedError is a stack whose state lock is held. It is never retried.
type LockedError struct {
	Stack  Stack
	LockID string
	// GitState is state mode git: the lock is OpenTofu's OS file lock on
	// the local .state/ file, held only while the process that took it
	// runs, so it is never force-unlocked (config README "After exit 75").
	GitState bool
}

func (e *LockedError) Error() string {
	if e.GitState {
		return fmt.Sprintf(`%s: state locked by another run (lock ID %s); another github-yaml run on this machine holds the lock: wait for it to end and rerun the same command; never remove the lock by hand (config repo README "After exit 75")`,
			StackName(e.Stack), e.LockID)
	}
	return fmt.Sprintf(`%s: state locked by another run (lock ID %s); if no other run is active, the owner runs tofu force-unlock %s for this stack (config repo README "After exit 75")`,
		StackName(e.Stack), e.LockID, e.LockID)
}

// ApplyInterruptedError is an apply that failed on a retryable error after
// it had begun writing; its saved plan is deleted.
type ApplyInterruptedError struct {
	Stack  Stack
	Marker string
	Batch  bool // from ApplyAll
}

func (e *ApplyInterruptedError) Error() string {
	if e.Batch {
		return fmt.Sprintf("apply-all stopped mid-way in %s on %s; the stacks before it are applied. Run: task plan-all, then (owner go) task apply-all",
			StackName(e.Stack), e.Marker)
	}
	f := stackFlag(e.Stack)
	return fmt.Sprintf("apply of %s stopped mid-way on %s; GitHub may be partly changed. Run: task plan -- %s, then (owner go) task apply -- %s",
		StackName(e.Stack), e.Marker, f, f)
}

// stackFlag is the CLI flag that names s: --repo <name> or --org.
func stackFlag(s Stack) string {
	if s.Kind == "org" {
		return "--org"
	}
	return "--repo " + s.Repo
}

var writeStartedRe = regexp.MustCompile(`: (Creating|Modifying|Destroying|Importing)\.\.\.`)

// retryStack runs one tofu call (op: init, plan, apply or state) of
// stack s, retrying it on rate-limit and transient markers in its output.
// run returns that call's own stdout+stderr. Only the failed call is rerun.
func (e *engine) retryStack(s Stack, op string, run func() (string, error)) error {
	return e.retryStackApply(s, op, run, false)
}

// retryStackApply is retryStack; with isApply, a retryable error after any
// write line deletes the stack's plan and returns *ApplyInterruptedError.
func (e *engine) retryStackApply(s Stack, op string, run func() (string, error), isApply bool) error {
	ctx := e.opt.ctx()
	name := StackName(s)
	mt := e.meter(s)
	maxAttempts := max(e.opt.MaxAttempts, 1)
	var rateRetries, fallbacks, failures int
	for {
		if op == "plan" || op == "apply" {
			if err := mt.wait(func() error { return e.tfGate.Wait(ctx) }); err != nil {
				return err
			}
		}
		out, err := run()
		if err == nil {
			return nil
		}
		m, line, ok := matchMarker(out, op)
		if !ok {
			return err
		}
		if m.kind == decrypt {
			de := &DecryptError{Stack: s, KeyID: e.keyID}
			if g := decryptFailRe.FindStringSubmatch(line); g != nil {
				de.Reason = g[1] + ": " + strings.TrimSpace(g[2])
			}
			return de
		}
		if m.kind == lock {
			var id string
			if g := lockIDRe.FindStringSubmatch(out); g != nil {
				id = g[1]
			}
			return &LockedError{Stack: s, LockID: id, GitState: e.cfg.StateMode() == config.StateGit}
		}
		if isApply && writeStartedRe.MatchString(out) {
			removePlanFiles(e.dir, s)
			return &ApplyInterruptedError{Stack: s, Marker: m.name}
		}
		hit := fmt.Sprintf("%s: tofu %s hit %s: %s", name, op, m.name, line)
		switch m.kind {
		case rateLimit:
			if !rateResetRe.MatchString(out) && !waitUntilRe.MatchString(out) {
				fallbacks++
			}
			wait := rateLimitWait(out, max(fallbacks-1, 0))
			if wait > stackMaxWait {
				return fmt.Errorf("%s (rate limited; would wait %s, limit %s)", hit, wait.Round(time.Second), stackMaxWait)
			}
			if err := e.tfGate.Block(now().Add(wait), tofuBin, "stack "+name); err != nil {
				if errors.Is(err, ghapi.ErrBudgetSpent) {
					r, w := e.budget.Stats()
					return &ghapi.GiveUpError{Err: errors.New(hit), Retries: r, Waited: w}
				}
				return err
			}
			rateRetries++
			logf("stack %s: tofu %s hit %s; waiting %s then retrying (retry %d)", name, op, m.name, wait.Round(time.Second), rateRetries)
			if err := mt.wait(func() error { return e.tfGate.Wait(ctx) }); err != nil {
				return err
			}
		case transient:
			failures++
			if failures >= maxAttempts {
				return fmt.Errorf("%s: tofu %s failed after %d attempts on %s: %s", name, op, maxAttempts, m.name, line)
			}
			if !e.budget.CountRetry() {
				return fmt.Errorf("%s (not retried: --retry-budget 0)", hit)
			}
			d := transientWait(failures)
			logf("stack %s: tofu %s hit %s; waiting %s then retrying (attempt %d/%d)", name, op, m.name, d.Round(time.Second), failures, maxAttempts)
			if err := mt.wait(func() error { return sleep(ctx, d) }); err != nil {
				return err
			}
		}
	}
}

// callOut captures one tofu call's stdout and stderr together; its
// sinks serialize the two copier goroutines exec starts.
type callOut struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *callOut) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

type sink struct {
	c   *callOut
	dst io.Writer
}

func (s sink) Write(p []byte) (int, error) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	s.c.buf.Write(p)
	return s.dst.Write(p)
}

var providerWaitRe = regexp.MustCompile(`Rate limit \d+ reached, sleeping for .*? before retrying|Abuse detection mechanism triggered, sleeping for .*? before retrying`)

// providerWarnWriter passes every byte to w unchanged and, for each complete
// line holding the legacy client's own wait message, logs `stack <name>:
// provider waiting on GitHub: <text>`: only the matched wait text, never the
// rest of the line, so in summary mode (where w is a stack's buffer or
// io.Discard, never the terminal) the wait lines are all of the provider's
// WARN output that is printed. A trailing partial line is held until its
// newline or Close. It touches no gate.
type providerWarnWriter struct {
	w       io.Writer
	stack   string
	partial []byte
}

func (p *providerWarnWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.partial = append(p.partial, b[:n]...)
	for {
		i := bytes.IndexByte(p.partial, '\n')
		if i < 0 {
			break
		}
		p.forward(p.partial[:i])
		p.partial = p.partial[i+1:]
	}
	return n, err
}

// Close forwards a held partial line; call it when the child has exited.
func (p *providerWarnWriter) Close() error {
	if len(p.partial) > 0 {
		p.forward(p.partial)
		p.partial = nil
	}
	return nil
}

func (p *providerWarnWriter) forward(line []byte) {
	if m := providerWaitRe.Find(line); m != nil {
		if p.stack == "" {
			logf("provider waiting on GitHub: %s", m)
			return
		}
		logf("stack %s: provider waiting on GitHub: %s", p.stack, m)
	}
}

// heartbeat logs, every heartbeatEvery of real time until stop is closed,
// that the stack's tofu op is still running.
func heartbeat(stack, op string, stop <-chan struct{}) {
	start := time.Now()
	t := time.NewTicker(heartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			logf("stack %s: tofu %s still running after %s (the provider may be waiting out a GitHub rate limit)",
				stack, op, time.Since(start).Round(time.Second))
		}
	}
}
