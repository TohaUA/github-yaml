package runner

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/TohaUA/github-yaml/internal/apistep"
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

// The --classify reasons (design §6 "Engine --classify"), in the order
// ClassifyStack reports them. Each is a fixed token: a reason never names a
// repository, a resource or a value.
const (
	ReasonDelete              = "delete"
	ReasonReplace             = "replace"
	ReasonForget              = "forget"
	ReasonLabelsShrink        = "labels-shrink"
	ReasonRulesetWeakened     = "ruleset-weakened"
	ReasonArchive             = "archive"
	ReasonVisibility          = "visibility"
	ReasonCollaboratorRemoved = "collaborator-removed"
	ReasonCommunityLoosened   = "community-loosened"
	ReasonSelf                = "self"
	// ReasonUnreadable is plan JSON that does not parse: never safe.
	ReasonUnreadable = "unreadable"
)

var reasonOrder = []string{
	ReasonDelete, ReasonReplace, ReasonForget, ReasonLabelsShrink, ReasonRulesetWeakened, ReasonArchive,
	ReasonVisibility, ReasonCollaboratorRemoved, ReasonCommunityLoosened, ReasonSelf,
}

// forkPRApprovalStrictness ranks the fork_pr_approval values, the REST enum
// of approval_policy (apistep package comment), from least to most strict:
// approval for first-time contributors new to GitHub, for every first-time
// contributor, for every external contributor. A move to a lower rank, or
// from or to a value missing here, loosens.
var forkPRApprovalStrictness = map[string]int{
	"first_time_contributors_new_to_github": 0,
	"first_time_contributors":               1,
	"all_external_contributors":             2,
}

// ClassifyStack decides whether a stack's plan (`tofu show -json`) and its
// API diff may be applied without review (--classify). safe is true when
// reasons is empty; reasons are fixed tokens in reasonOrder:
//
//   - delete, replace, forget: a managed resource planned ["delete"], a
//     delete+create pair (either order), or any action list with "forget";
//   - labels-shrink: github_issue_labels whose label names after the change
//     lack one it held before (an update, a delete or a replace; a forget
//     deletes none);
//   - ruleset-weakened: a github_repository_ruleset deleted or replaced, or
//     its enforcement going from active to evaluate or disabled;
//   - archive: github_repository archived turned on in an existing repository;
//   - visibility: github_repository visibility changing in an existing
//     repository;
//   - collaborator-removed: github_repository_collaborators losing a user
//     or team (by username or team_id; permission changes are not removals);
//   - community-loosened: an API change to pull_request_creation all,
//     fork_pr_approval less strict (forkPRApprovalStrictness),
//     private_vulnerability_reporting false or code_scanning_default_setup
//     not-configured, from a live value (a repository the plan creates has
//     none, so nothing loosens);
//   - self: anything at all planned (a resource change, an import or an API
//     change) for a repository whose name is in self, compared
//     case-insensitively. The stack's repository names are api.Repo and the
//     name of the plan's github_repository before and after the change (a
//     rename away from or onto a self name is self). self holds repository names of
//     the config's owner, without the owner. An org-stack change that
//     reaches a self repository only through a selected-repository list
//     (a runner group's selected repositories) is not self.
//
// terraform_data.schema and terraform_data.guard and data sources never
// count. Creates, imports and in-place updates not listed are safe.
// Unparseable plan JSON is unsafe with ReasonUnreadable.
func ClassifyStack(planJSON []byte, api apistep.Diff, self []string) (safe bool, reasons []string) {
	p, err := parsePlan(planJSON)
	if err != nil {
		return false, []string{ReasonUnreadable}
	}
	found := map[string]bool{}
	changed := false
	// names are the stack's repository names: api.Repo and the name of the
	// plan's github_repository before and after, so a rename away from or
	// onto a self name is self.
	var names []string
	if api.Repo != "" {
		names = append(names, api.Repo)
	}
	for _, rc := range p.ResourceChanges {
		if rc.Mode == "data" || (rc.Type == "terraform_data" && ignoredResources[rc.Name]) {
			continue
		}
		ch := rc.Change
		acts := ch.Actions
		if rc.Type == "github_repository" {
			for _, v := range []map[string]any{ch.After, ch.Before} {
				if n, ok := v["name"].(string); ok && n != "" {
					names = append(names, n)
				}
			}
		}
		if imp := ch.Importing; len(imp) > 0 && string(imp) != "null" {
			changed = true
		}
		if len(acts) == 0 || slices.Equal(acts, []string{"no-op"}) || slices.Equal(acts, []string{"read"}) {
			continue
		}
		changed = true
		deletes := slices.Contains(acts, "delete")
		switch {
		case slices.Contains(acts, "forget"):
			found[ReasonForget] = true
		case deletes && len(acts) == 1:
			found[ReasonDelete] = true
		case deletes:
			found[ReasonReplace] = true
		}
		updates := slices.Equal(acts, []string{"update"})
		switch rc.Type {
		case "github_issue_labels":
			if (deletes || updates) && lost(ch.Before, ch.After, ch.AfterUnknown, "label", "name") {
				found[ReasonLabelsShrink] = true
			}
		case "github_repository_ruleset":
			if deletes || (updates && ch.Before["enforcement"] == "active" &&
				(ch.After["enforcement"] == "evaluate" || ch.After["enforcement"] == "disabled")) {
				found[ReasonRulesetWeakened] = true
			}
		case "github_repository":
			if rc.Address != repositoryAddress || ch.Before == nil || ch.After == nil {
				break
			}
			if ch.Before["archived"] != true && ch.After["archived"] == true {
				found[ReasonArchive] = true
			}
			if !reflect.DeepEqual(ch.Before["visibility"], ch.After["visibility"]) || anyTrue(ch.AfterUnknown["visibility"]) {
				found[ReasonVisibility] = true
			}
		case "github_repository_collaborators":
			if (deletes || updates) && (lost(ch.Before, ch.After, ch.AfterUnknown, "user", "username") ||
				lost(ch.Before, ch.After, ch.AfterUnknown, "team", "team_id")) {
				found[ReasonCollaboratorRemoved] = true
			}
		}
	}
	for _, c := range api.Changes {
		changed = true
		if c.Live != nil && communityLoosened(c) {
			found[ReasonCommunityLoosened] = true
		}
	}
	isSelf := func(n string) bool {
		return slices.ContainsFunc(self, func(s string) bool { return strings.EqualFold(s, n) })
	}
	if changed && slices.ContainsFunc(names, isSelf) {
		found[ReasonSelf] = true
	}
	for _, r := range reasonOrder {
		if found[r] {
			reasons = append(reasons, r)
		}
	}
	return len(reasons) == 0, reasons
}

// lost reports whether the set block attribute attr (a list of objects)
// holds, before, an object whose key field is missing from it after. An
// unknown after value of attr loses everything before held.
func lost(before, after, afterUnknown map[string]any, attr, key string) bool {
	keys := func(m map[string]any) map[string]bool {
		out := map[string]bool{}
		items, _ := m[attr].([]any)
		for _, it := range items {
			if o, ok := it.(map[string]any); ok {
				out[fmt.Sprint(o[key])] = true
			}
		}
		return out
	}
	was := keys(before)
	if len(was) == 0 {
		return false
	}
	if u, ok := afterUnknown[attr].(bool); ok && u {
		return true
	}
	now := keys(after)
	for k := range was {
		if !now[k] {
			return true
		}
	}
	return false
}

// communityLoosened reports an API change that makes a community setting
// looser than its live value.
func communityLoosened(c apistep.Change) bool {
	switch c.Key {
	case apistep.KeyPullRequestCreation:
		return c.Want == "all"
	case apistep.KeyPrivateVulnerabilityReporting:
		return c.Want == false
	case apistep.KeyCodeScanningDefaultSetup:
		return c.Want == "not-configured"
	case apistep.KeyForkPRApproval:
		live, lok := c.Live.(string)
		want, wok := c.Want.(string)
		lr, lin := forkPRApprovalStrictness[live]
		wr, win := forkPRApprovalStrictness[want]
		return !lok || !wok || !lin || !win || wr < lr
	}
	// A key the step may manage later: unknown, so not safe.
	return true
}
