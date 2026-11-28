package runner

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
)

// repositoryAddress is the repository resource in terraform/root/repo.
const repositoryAddress = "module.repository.github_repository.this"

// archivedStateOnly are the merge attributes the provider plans from its
// SDK Default on an archived repository although Update returns early for
// it, so nothing is sent (terraform/modules/repository/README.md).
var archivedStateOnly = []string{
	"allow_merge_commit", "allow_squash_merge", "allow_rebase_merge", "allow_auto_merge",
	"delete_branch_on_merge", "squash_merge_commit_title", "squash_merge_commit_message",
	"merge_commit_title", "merge_commit_message",
}

// ignoredResources are plan-time guards with no remote object.
var ignoredResources = map[string]bool{"schema": true, "guard": true}

type planJSON struct {
	ResourceChanges []resourceChange `json:"resource_changes"`
}

type resourceChange struct {
	Address string `json:"address"`
	Mode    string `json:"mode"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Change  struct {
		Actions      []string        `json:"actions"`
		Before       map[string]any  `json:"before"`
		After        map[string]any  `json:"after"`
		AfterUnknown map[string]any  `json:"after_unknown"`
		Importing    json.RawMessage `json:"importing"`
	} `json:"change"`
}

func parsePlan(b []byte) (planJSON, error) {
	var p planJSON
	err := json.Unmarshal(b, &p)
	return p, err
}

// createsRepository reports a planned create (or replace) of the repository.
func (p planJSON) createsRepository() bool {
	for _, rc := range p.ResourceChanges {
		if rc.Address == repositoryAddress && slices.Contains(rc.Change.Actions, "create") {
			return true
		}
	}
	return false
}

// visibilityWarnings flags a visibility change of an existing repository.
func visibilityWarnings(p planJSON, owner, repo string) []string {
	var w []string
	for _, rc := range p.ResourceChanges {
		if rc.Address != repositoryAddress || rc.Change.Before == nil || rc.Change.After == nil {
			continue
		}
		b, a := rc.Change.Before["visibility"], rc.Change.After["visibility"]
		if !reflect.DeepEqual(b, a) {
			w = append(w, fmt.Sprintf("visibility of %s/%s changes from %v to %v", owner, repo, b, a))
		}
	}
	return w
}

// Classify decides whether a plan (`terraform show -json <planfile>`) is
// adopt-clean: nothing but imports and in-place updates of state-only
// attributes. offending lists what is not, sorted:
//
//   - a create, delete, replace or forget of any resource is reported as
//     "<address> (create|delete|replace|forget)";
//   - an update reports every top-level attribute whose before and after
//     differ (an after_unknown attribute counts as differing) and that is not
//     state-only, as "<address>.<attr>".
//
// State-only attributes are those in allowlist (callers pass StateOnly) on
// any resource, plus archivedStateOnly on repositoryAddress when archived is
// true both before and after. terraform_data.schema and terraform_data.guard
// (in any module) are ignored in any action; data reads and no-ops,
// including no-op imports, are clean. Unparseable input is not clean.
func Classify(planJSON []byte, allowlist []string) (clean bool, offending []string) {
	p, err := parsePlan(planJSON)
	if err != nil {
		return false, []string{"plan JSON: " + err.Error()}
	}
	for _, rc := range p.ResourceChanges {
		if rc.Type == "terraform_data" && ignoredResources[rc.Name] {
			continue
		}
		acts := rc.Change.Actions
		switch {
		case len(acts) == 0, slices.Equal(acts, []string{"no-op"}), slices.Equal(acts, []string{"read"}):
			continue
		case len(acts) == 2:
			offending = append(offending, rc.Address+" (replace)")
			continue
		case slices.Equal(acts, []string{"update"}):
		default:
			offending = append(offending, rc.Address+" ("+acts[0]+")")
			continue
		}
		allowed := func(attr string) bool { return slices.Contains(allowlist, attr) }
		if rc.Address == repositoryAddress && rc.Change.Before["archived"] == true && rc.Change.After["archived"] == true {
			allowed = func(attr string) bool {
				return slices.Contains(allowlist, attr) || slices.Contains(archivedStateOnly, attr)
			}
		}
		keys := map[string]bool{}
		for k := range rc.Change.Before {
			keys[k] = true
		}
		for k := range rc.Change.After {
			keys[k] = true
		}
		for k := range rc.Change.AfterUnknown {
			keys[k] = true
		}
		for k := range keys {
			differs := anyTrue(rc.Change.AfterUnknown[k]) || !reflect.DeepEqual(rc.Change.Before[k], rc.Change.After[k])
			if differs && !allowed(k) {
				offending = append(offending, rc.Address+"."+k)
			}
		}
	}
	sort.Strings(offending)
	return len(offending) == 0, offending
}

// anyTrue reports whether an after_unknown value marks anything unknown.
func anyTrue(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case []any:
		return slices.ContainsFunc(t, anyTrue)
	case map[string]any:
		for _, x := range t {
			if anyTrue(x) {
				return true
			}
		}
	}
	return false
}

// planChanges lists a plan's resource changes, sorted: `<address> (<action>)`
// for every change whose actions are not ["no-op"] or ["read"] (action is
// the single action, or replace for a delete+create pair), plus `<address>
// (import)` for every change with importing set. terraform_data.schema and
// terraform_data.guard are left out; output_changes are never read.
// Unparseable input yields one entry, so a gate never passes on it.
func planChanges(planJSON []byte) []string {
	p, err := parsePlan(planJSON)
	if err != nil {
		return []string{"plan JSON: " + err.Error()}
	}
	var out []string
	for _, rc := range p.ResourceChanges {
		if rc.Type == "terraform_data" && ignoredResources[rc.Name] {
			continue
		}
		if imp := rc.Change.Importing; len(imp) > 0 && string(imp) != "null" {
			out = append(out, rc.Address+" (import)")
		}
		acts := rc.Change.Actions
		switch {
		case len(acts) == 0, slices.Equal(acts, []string{"no-op"}), slices.Equal(acts, []string{"read"}):
		case len(acts) == 2:
			out = append(out, rc.Address+" (replace)")
		default:
			out = append(out, rc.Address+" ("+acts[0]+")")
		}
	}
	sort.Strings(out)
	return out
}
