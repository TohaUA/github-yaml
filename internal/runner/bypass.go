package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// GitHub's "Get a repository ruleset" (and the organization one) documents:
// "To prevent leaking sensitive information, the bypass_actors property is
// only returned if the user making the API request has write access to the
// ruleset." CI plans with a read-only App, so for a ruleset whose YAML
// declares bypass actors the provider (v6.13.0) reads bypass_actors back as
// empty, and every plan shows an update that adds them: classified
// unsafe(ruleset-weakened), never applied away (the write App changes
// nothing on GitHub), and back at the next plan, which fails the daily
// `plan-all --require no-changes` gate for ever.
//
// The engine cannot tell that update from a real one by the plan alone, so
// it asks GitHub whether the ruleset's bypass actors are readable to this
// token at all. If they are not, the plan is made again without that
// ruleset (-exclude) and the stack says so in a warning: what the read token
// cannot see is not compared, as `export` records what it cannot read as
// `unreadable` and never as a change. A ruleset that changes more than its
// bypass actors cannot be excluded (its other change would be dropped): it
// stays in the plan with the same warning, and --classify never calls its
// update safe while the ruleset is active (rulesetUpdateReason).

// bypassComputed are the attributes of a ruleset the provider computes: they
// may be unknown or differ on an update that changes nothing else, so they
// never make a change something other than a bypass-only one.
var bypassComputed = []string{"id", "etag", "node_id", "ruleset_id"}

// rulesetTypes are the resource types whose bypass_actors GitHub hides from
// a token without write access to the ruleset.
var rulesetTypes = []string{"github_repository_ruleset", "github_organization_ruleset"}

// bypassCandidate is a planned update that adds bypass actors to a ruleset
// read back without any.
type bypassCandidate struct {
	Address string
	Type    string
	// Name is the ruleset's name (the YAML key), for the warning.
	Name string
	// ID is the ruleset's id on GitHub (the provider's ruleset_id).
	ID int64
	// Other: another attribute differs too (otherDifference), so the
	// ruleset is never excluded from the plan.
	Other bool
}

// bypassCandidates lists the ruleset changes of p that may be an unreadable
// bypass_actors, in plan order: an update (and nothing else: a replace,
// create or delete is real) whose before has no bypass actors and whose after
// has some, and whose bypass_actors is known (an unknown one may be any
// change, so the plan stands). Other marks a candidate where another
// attribute differs too; a computed attribute that is unknown does not count
// (bypassComputed), any other unknown attribute does. Empty and null compare
// equal (emptyToNil), as in classification. A change without a known
// ruleset id cannot be checked and is no candidate.
func bypassCandidates(p planJSON) []bypassCandidate {
	var out []bypassCandidate
	for _, rc := range p.ResourceChanges {
		c := rc.Change
		if rc.Mode != "managed" || !slices.Contains(rulesetTypes, rc.Type) ||
			!slices.Equal(c.Actions, []string{"update"}) || c.Before == nil || c.After == nil {
			continue
		}
		// An import (with its update) is no candidate: excluding the address
		// would drop the import too, so the ruleset would never reach state
		// and every later plan would say nothing about it. Let it apply once
		// (a no-op on GitHub); the update-only plan after it is excluded.
		if len(c.Importing) > 0 && string(c.Importing) != "null" {
			continue
		}
		if emptyToNil(c.Before["bypass_actors"]) != nil || emptyToNil(c.After["bypass_actors"]) == nil ||
			anyTrue(c.AfterUnknown["bypass_actors"]) {
			continue
		}
		id, ok := c.Before["ruleset_id"].(float64)
		if !ok || id < 1 || id != float64(int64(id)) {
			continue
		}
		name, _ := c.After["name"].(string)
		out = append(out, bypassCandidate{Address: rc.Address, Type: rc.Type, Name: name, ID: int64(id),
			Other: otherDifference(c.Before, c.After, c.AfterUnknown)})
	}
	return out
}

// otherDifference reports whether any attribute but bypass_actors and the
// computed ones differs between before and after, or is unknown in after.
func otherDifference(before, after, afterUnknown map[string]any) bool {
	keys := map[string]bool{}
	for _, m := range []map[string]any{before, after, afterUnknown} {
		for k := range m {
			keys[k] = true
		}
	}
	for k := range keys {
		if k == "bypass_actors" || slices.Contains(bypassComputed, k) {
			continue
		}
		if anyTrue(afterUnknown[k]) || !reflect.DeepEqual(emptyToNil(before[k]), emptyToNil(after[k])) {
			return true
		}
	}
	return false
}

// unreadableBypass returns the candidates whose bypass_actors GitHub does not
// return to this invocation's token: GET the ruleset (the repository's for a
// repo stack, the organization's for the org stack) and look for the key. A
// key that is there, even as [], means the token can read it, so the plan's
// update is real and stays. A ruleset that is gone (404) is left alone too:
// the plan stands and says what it says. Any other error fails the stack, as
// the other GitHub reads of a plan do; without a client nothing is excluded.
// It makes one request per candidate and none without one.
func (e *engine) unreadableBypass(s Stack, cands []bypassCandidate) ([]bypassCandidate, error) {
	if e.gh == nil {
		return nil, nil
	}
	var out []bypassCandidate
	for _, c := range cands {
		path := fmt.Sprintf("/orgs/%s/rulesets/%d", e.cfg.Owner, c.ID)
		if c.Type == "github_repository_ruleset" {
			path = fmt.Sprintf("/repos/%s/%s/rulesets/%d", e.cfg.Owner, s.Repo, c.ID)
		}
		var rs map[string]json.RawMessage
		err := e.gh.Get(e.stackCtx(s), path, &rs)
		var ae *ghapi.APIError
		switch {
		case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
			continue
		case err != nil:
			return nil, fmt.Errorf("runner: reading %s to check its bypass actors: %w", c.Address, err)
		}
		if _, readable := rs["bypass_actors"]; !readable {
			out = append(out, c)
		}
	}
	return out, nil
}

// bypassWarning is the warning for a ruleset whose bypass actors are not
// compared (excluded, or kept in the plan). It names the ruleset
// (a key of the YAML, as the preflight warnings name the file) and no value.
func bypassWarning(c bypassCandidate) string {
	return fmt.Sprintf("rulesets[%s]: bypass actors not compared: GitHub returns them only to a token with write access to the ruleset", c.Name)
}

// excludeUnreadableBypass is the plan's second step: when a change of js is a
// bypass-only update that GitHub does not let this token read back, it plans
// again with -exclude for each such ruleset (planArgs are the first plan's
// arguments, retried like it; the plan file is overwritten), shows the new
// plan and returns its text and JSON, with a warning per ruleset in res. It
// never plans more than once more. A candidate that changes more (Other)
// and whose bypass actors are unreadable stays in the plan: its address goes
// to res.hiddenBypass, for --classify, with the same warning. Without
// candidates to exclude it returns text and js as they were.
//
// An excluded resource is absent from the new plan's resource_changes. A
// resource_changes entry that still changes one means the plan did not do
// what was asked, and fails the stack rather than hide a change.
func (e *engine) excludeUnreadableBypass(s Stack, chdir, dd string, planArgs []string, text string, js []byte, res *Result, log *bytes.Buffer) (string, []byte, error) {
	pc, err := parsePlan(js)
	if err != nil {
		return text, js, nil // the caller reports the unparsable plan
	}
	cands := bypassCandidates(pc)
	if len(cands) == 0 {
		return text, js, nil
	}
	mt := e.meter(s)
	mt.enter(phaseLookup)
	all, err := e.unreadableBypass(s, cands)
	mt.enter(phaseOther)
	if err != nil {
		return text, js, err
	}
	name := StackName(s)
	var unread []bypassCandidate
	for _, c := range all {
		if !c.Other {
			unread = append(unread, c)
			continue
		}
		res.hiddenBypass = append(res.hiddenBypass, c.Address)
		res.Warnings = append(res.Warnings, bypassWarning(c))
		logf("stack %s: %s kept in the plan: its bypass actors are not readable with this token and are not compared", name, c.Address)
	}
	if len(unread) == 0 {
		return text, js, nil
	}
	mt.enter(phaseReplan)
	defer mt.enter(phaseOther)
	args := slices.Clone(planArgs)
	for _, c := range unread {
		args = append(args, "-exclude="+c.Address)
	}
	if err := e.retryStack(s, "plan", func() (string, error) {
		return e.tfCall(name, chdir, dd, log, log, args...)
	}); err != nil {
		return text, js, err
	}
	pf := e.planFile(s)
	t, err := e.tfOut(chdir, dd, log, "show", "-no-color", pf)
	if err != nil {
		return text, js, err
	}
	j, err := e.tfOut(chdir, dd, log, "show", "-json", pf)
	if err != nil {
		return text, js, err
	}
	npc, err := parsePlan(j)
	if err != nil {
		return text, js, fmt.Errorf("tofu show -json: %w", err)
	}
	for _, c := range unread {
		for _, rc := range npc.ResourceChanges {
			if rc.Address == c.Address && !slices.Equal(rc.Change.Actions, []string{"no-op"}) {
				return text, js, fmt.Errorf("runner: the plan with %s excluded still changes it (%s)", c.Address, strings.Join(rc.Change.Actions, ","))
			}
		}
		res.Warnings = append(res.Warnings, bypassWarning(c))
		logf("stack %s: %s excluded from the plan: its bypass actors are not readable with this token", name, c.Address)
	}
	if j, err = keepOutput(j, js, "unmanaged"); err != nil {
		return text, js, err
	}
	return string(t), j, nil
}

// keepOutput returns final with the planned value of root output name taken
// from first when final lacks it. A plan made with -exclude (or -target)
// lists only the root outputs that the excluded part touches in
// planned_values.outputs; `unmanaged` comes from the YAML and the imports
// file alone, not from a resource, so the first plan's value is the one.
func keepOutput(final, first []byte, name string) ([]byte, error) {
	var f, o map[string]json.RawMessage
	if err := json.Unmarshal(final, &f); err != nil {
		return nil, fmt.Errorf("tofu show -json: %w", err)
	}
	outputs := func(m map[string]json.RawMessage) (map[string]json.RawMessage, error) {
		var pv map[string]json.RawMessage
		if raw, ok := m["planned_values"]; ok {
			if err := json.Unmarshal(raw, &pv); err != nil {
				return nil, err
			}
		}
		var out map[string]json.RawMessage
		if raw, ok := pv["outputs"]; ok {
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	fo, err := outputs(f)
	if err != nil {
		return nil, fmt.Errorf("tofu show -json: %w", err)
	}
	if _, ok := fo[name]; ok {
		return final, nil
	}
	if err := json.Unmarshal(first, &o); err != nil {
		return nil, fmt.Errorf("tofu show -json: %w", err)
	}
	oo, err := outputs(o)
	if err != nil {
		return nil, fmt.Errorf("tofu show -json: %w", err)
	}
	v, ok := oo[name]
	if !ok {
		return final, nil // Unmanaged reports the missing output
	}
	if fo == nil {
		fo = map[string]json.RawMessage{}
	}
	fo[name] = v
	var pv map[string]json.RawMessage
	if raw, ok := f["planned_values"]; ok {
		if err := json.Unmarshal(raw, &pv); err != nil {
			return nil, fmt.Errorf("tofu show -json: %w", err)
		}
	}
	if pv == nil {
		pv = map[string]json.RawMessage{}
	}
	if pv["outputs"], err = json.Marshal(fo); err != nil {
		return nil, err
	}
	if f["planned_values"], err = json.Marshal(pv); err != nil {
		return nil, err
	}
	return json.Marshal(f)
}
