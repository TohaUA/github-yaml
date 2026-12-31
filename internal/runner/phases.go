package runner

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// phase is a part of planning one stack that is timed on its own.
type phase int

const (
	phasePreflight phase = iota // plan-all's checks before any stack, one stack at a time
	phaseLookup                 // the engine's own GitHub reads
	phaseInit                   // tofu init
	phaseState                  // tofu state pull
	phasePlan                   // tofu plan
	phaseReplan                 // the second plan, with its shows (excludeUnreadableBypass)
	phaseShow                   // tofu show
	phaseWait                   // rate-limit waits and retry back-off, in any phase
	phaseOther                  // the rest
	phaseCount
)

var phaseNames = [phaseCount]string{"preflight", "lookup", "init", "state", "plan", "replan", "show", "wait", "other"}

// phaseTimes is the time spent in each phase.
type phaseTimes [phaseCount]time.Duration

// String is `lookup 6s, init 9s, …`, without the phases that round to 0s;
// "" when all do.
func (p phaseTimes) String() string {
	var out []string
	for i, d := range p {
		if d = d.Round(time.Second); d > 0 {
			out = append(out, phaseNames[i]+" "+d.String())
		}
	}
	return strings.Join(out, ", ")
}

// meter times the phases of one stack's plan and counts the engine's GitHub
// requests for it. The stack's goroutine alone uses it. A nil meter (a
// stack that is not being planned, such as an apply) measures nothing.
type meter struct {
	api     ghapi.Usage
	times   phaseTimes
	current phase
	since   time.Time
	waited  time.Duration // api.Waited() at since
}

// startMeter begins stack s's meter, in phaseOther.
func (e *engine) startMeter(s Stack) *meter {
	m := &meter{current: phaseOther, since: now()}
	e.meters.Store(s, m)
	return m
}

// meter is stack s's meter, nil when s is not being planned.
func (e *engine) meter(s Stack) *meter {
	m, _ := e.meters.Load(s)
	mt, _ := m.(*meter)
	return mt
}

// stackCtx is the invocation's context, counting in stack s's meter.
func (e *engine) stackCtx(s Stack) context.Context {
	if m := e.meter(s); m != nil {
		return ghapi.WithUsage(e.opt.ctx(), &m.api)
	}
	return e.opt.ctx()
}

// enter ends the current phase and begins p. Waits during the ended phase go
// to phaseWait instead.
func (m *meter) enter(p phase) {
	if m == nil {
		return
	}
	t, w := now(), m.api.Waited()
	wait := w - m.waited
	m.times[phaseWait] += wait
	m.times[m.current] += max(t.Sub(m.since)-wait, 0)
	m.current, m.since, m.waited = p, t, w
}

// wait runs f and counts the time it takes as waiting.
func (m *meter) wait(f func() error) error {
	if m == nil {
		return f()
	}
	start := now()
	err := f()
	m.api.AddWait(now().Sub(start))
	return err
}

// usage is `<phases>; <n> engine API calls`.
func (m *meter) usage() string { return usageText(m.times, m.api.Requests()) }

func usageText(p phaseTimes, calls int64) string {
	unit := "calls"
	if calls == 1 {
		unit = "call"
	}
	text := fmt.Sprintf("%d engine API %s", calls, unit)
	if t := p.String(); t != "" {
		text = t + "; " + text
	}
	return text
}

// phaseTotals is plan-all's `phases: …` line: pre, the preflight's meter,
// and the sum over stacks, so more
// than the wall-clock time when stacks were planned in parallel. A failed
// stack counts too.
func (e *engine) phaseTotals(pre *meter, stacks []Stack, jobs int) string {
	sum, calls := pre.times, pre.api.Requests()
	for _, s := range stacks {
		m := e.meter(s)
		if m == nil {
			continue
		}
		for i, d := range m.times {
			sum[i] += d
		}
		calls += m.api.Requests()
	}
	return fmt.Sprintf("phases: %s (stacks: %d, jobs: %d)", usageText(sum, calls), len(stacks), jobs)
}

// budgetUse measures how much of the token's hourly REST budget a run uses:
// GitHub's own counter, read before and after it.
type budgetUse struct {
	gh    *ghapi.Client
	ctx   context.Context
	start ghapi.Rate
	err   error
	// engineOnly: OpenTofu's requests are on another budget. In an org the
	// provider uses the org's App (childEnv), so only an installation token
	// shares its budget with it.
	engineOnly bool
}

// startBudgetUse takes the first reading. A failed one never fails the run.
func startBudgetUse(cfg config.Config, gh *ghapi.Client, opt Options) *budgetUse {
	b := &budgetUse{gh: gh, ctx: opt.ctx(), engineOnly: cfg.Kind == "org" && !gh.InstallationToken()}
	b.start, b.err = gh.RateLimit(b.ctx)
	return b
}

// line takes the second reading and is `API budget used: about <n> of
// <limit>`: about, because anything else on the same budget counts too. It
// says unknown when a reading failed or the hourly window ended in between.
func (b *budgetUse) line() string {
	const label = "API budget used: "
	if b.err != nil {
		return label + "unknown (GitHub did not report it)"
	}
	end, err := b.gh.RateLimit(b.ctx)
	if err != nil {
		return label + "unknown (GitHub did not report it)"
	}
	// A fresh window (nothing used yet) has no fixed reset time, so only a
	// used one's can be compared; a minute allows for GitHub's regions.
	moved := b.start.Used > 0 && end.Reset.After(b.start.Reset.Add(time.Minute))
	if moved || !now().Before(b.start.Reset) || end.Used < b.start.Used {
		return label + "unknown (the hourly limit reset during the run)"
	}
	text := fmt.Sprintf("%sabout %d of %d", label, end.Used-b.start.Used, end.Limit)
	if b.engineOnly {
		text += " (the engine's token only; OpenTofu's App has its own)"
	}
	return text
}
