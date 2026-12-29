package runner

import (
	"sync"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// EnvDependabotToken names an optional token of its own for the Dependabot
// step: reading a repository's Dependabot file and labels at plan, and
// creating the missing labels, the proposal branch and the pull request at
// apply. Unset or empty, the invocation's token (GH_TOKEN, else
// GITHUB_TOKEN) does that work, as before. CI sets it to an installation
// token of the Dependabot read App (plan) or write App (apply) when
// ci.dependabot_apps is on (docs/dependabot.md). No OpenTofu child gets it.
const EnvDependabotToken = "GITHUB_YAML_DEPENDABOT_TOKEN" // secret-scan: allow

// dependabotGH is the Dependabot step's client of one invocation, built on
// first use (plan-all plans stacks concurrently).
type dependabotGH struct {
	once sync.Once
	c    *ghapi.Client
}

// dependabotClient is the client the Dependabot step reads and writes with:
// one built from EnvDependabotToken when that is set, else fallback (the
// client the step used before the variable existed, which may be nil). Its
// own client waits on fallback's gate, or on one of the invocation's budget
// when there is no fallback.
func (e *engine) dependabotClient(fallback *ghapi.Client) *ghapi.Client {
	e.depGH.once.Do(func() {
		var gate *ghapi.Gate
		if fallback != nil {
			gate = fallback.Gate()
		} else {
			gate = ghapi.NewGate(e.budget, clockNow, clockSleep, logf)
		}
		if c, ok := ghapi.NewFromEnvVar(EnvDependabotToken, e.opt.clientOpts(ghapi.WithGate(gate))...); ok {
			e.depGH.c = c
		}
	})
	if e.depGH.c != nil {
		return e.depGH.c
	}
	return fallback
}
