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
		Actions      []string       `json:"actions"`
		Before       map[string]any `json:"before"`
		After        map[string]any `json:"after"`
		AfterUnknown map[string]any `json:"after_unknown"`
		// AfterSensitive mirrors After with true at every sensitive path
		// (or is false); afterHash redacts those paths.
		AfterSensitive any             `json:"after_sensitive"`
		Importing      json.RawMessage `json:"importing"`
		// ReplacePaths are the attribute paths that force a replace.
		ReplacePaths [][]any `json:"replace_paths"`
	} `json:"change"`
	// ActionReason is why the plan chose the action, such as
	// replace_because_tainted or delete_because_no_resource_config.
	ActionReason string `json:"action_reason"`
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
// true both before and after, plus vulnerability_alerts on repositoryAddress
// when an import left it null (unread by the provider). terraform_data.schema
// and terraform_data.guard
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
		importing := len(rc.Change.Importing) > 0 && string(rc.Change.Importing) != "null"
		for k := range keys {
			differs := anyTrue(rc.Change.AfterUnknown[k]) || !reflect.DeepEqual(rc.Change.Before[k], rc.Change.After[k])
			if differs && importing && rc.Address == repositoryAddress && k == "vulnerability_alerts" && rc.Change.Before[k] == nil {
				// Unread on import: provider 6.13.0 reads it only when the
				// repository has security_and_analysis, which GitHub leaves
				// out for a private repository without Advanced Security.
				// The YAML holds the value export read from
				// GET .../vulnerability-alerts, and apply sends that value.
				continue
			}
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

// The --classify reasons (docs/reference/plan-output.md#reasons), in the order
// ClassifyStack reports them. Each is a fixed token: a reason never names a
// repository, a resource or a value.
const (
	ReasonDelete              = "delete"
	ReasonReplace             = "replace"
	ReasonForget              = "forget"
	ReasonLabelsShrink        = "labels-shrink"
	ReasonRulesetWeakened     = "ruleset-weakened"
	ReasonRulesetNarrowed     = "ruleset-narrowed"
	ReasonProtectionWeakened  = "protection-weakened"
	ReasonArchive             = "archive"
	ReasonVisibility          = "visibility"
	ReasonCollaboratorRemoved = "collaborator-removed"
	ReasonPermissionRaised    = "permission-raised"
	ReasonCommunityLoosened   = "community-loosened"
	ReasonAlertsDisabled      = "alerts-disabled"
	ReasonPropertyChanged     = "property-changed"
	ReasonPropertyCleared     = "property-cleared"
	ReasonOIDCClaimsChanged   = "oidc-claims-changed"
	ReasonSelf                = "self"
	// ReasonUnreadable is plan JSON that does not parse: never safe.
	ReasonUnreadable = "unreadable"
)

// ReasonRulesetBypassUnreadable is an update of an active ruleset whose
// bypass actors this token cannot read and that changes more than them in
// a way not judged a loosening: never safe (classifyStack). It sits after
// ruleset-narrowed in reasonOrder.
const ReasonRulesetBypassUnreadable = "ruleset-bypass-unreadable"

var reasonOrder = []string{
	ReasonDelete, ReasonReplace, ReasonForget, ReasonLabelsShrink, ReasonRulesetWeakened, ReasonRulesetNarrowed, ReasonRulesetBypassUnreadable, ReasonProtectionWeakened,
	ReasonArchive, ReasonVisibility, ReasonCollaboratorRemoved, ReasonPermissionRaised, ReasonCommunityLoosened,
	ReasonAlertsDisabled, ReasonPropertyChanged, ReasonPropertyCleared, ReasonOIDCClaimsChanged, ReasonSelf,
}

// strictness says, for one object of a plan (a resource or a nested block),
// which changes loosen it. Keys in ignore never count; strict keys loosen
// when true turns into anything else, lax keys when they turn true; counts
// loosen when lowered; sets loosen when an item goes, laxSets when one
// comes; blocks (nested blocks of at most one item) loosen when removed or
// when their own strictness says so. Any other key that changes, and any
// counted key whose after value is unknown, loosens: a change not known to
// tighten is never taken for safe.
type strictness struct {
	ignore, strict, lax, counts, sets, laxSets []string
	blocks                                     map[string]strictness
}

// branchProtectionStrictness covers github_branch_protection (provider
// 6.13.0 schema).
var branchProtectionStrictness = strictness{
	ignore: []string{"id", "pattern", "repository_id"},
	strict: []string{"enforce_admins", "require_signed_commits", "required_linear_history", "require_conversation_resolution", "lock_branch"},
	lax:    []string{"allows_deletions", "allows_force_pushes"},
	blocks: map[string]strictness{
		"required_status_checks": {strict: []string{"strict"}, sets: []string{"contexts"}},
		"required_pull_request_reviews": {
			strict: []string{"dismiss_stale_reviews", "require_code_owner_reviews", "require_last_push_approval", "restrict_dismissals"},
			counts: []string{"required_approving_review_count"},
		},
	},
}

// rulesetStrictness covers github_repository_ruleset (provider 6.13.0
// schema); enforcement is judged on its own.
var rulesetStrictness = strictness{
	ignore:  []string{"id", "name", "repository", "etag", "node_id", "ruleset_id", "enforcement"},
	laxSets: []string{"bypass_actors"},
	blocks: map[string]strictness{
		"conditions": {blocks: map[string]strictness{
			"ref_name": {sets: []string{"include"}, laxSets: []string{"exclude"}},
		}},
		"rules": {
			strict: []string{"creation", "update", "deletion", "non_fast_forward", "required_linear_history", "required_signatures"},
			lax:    []string{"update_allows_fetch_and_merge"},
			blocks: map[string]strictness{
				"pull_request": {
					strict:  []string{"dismiss_stale_reviews_on_push", "require_code_owner_review", "require_last_push_approval", "required_review_thread_resolution"},
					counts:  []string{"required_approving_review_count"},
					laxSets: []string{"allowed_merge_methods"},
				},
				"required_status_checks": {
					strict: []string{"strict_required_status_checks_policy"},
					lax:    []string{"do_not_enforce_on_create"},
					sets:   []string{"required_check"},
				},
			},
		},
	},
}

// orgRulesetStrictness covers github_organization_ruleset (provider 6.13.0
// schema) as rulesetStrictness does a repository ruleset; the repository
// selection (repository_name, repository_property) is judged on its own
// (selectionNarrowed), and repository_id is out of the contract (any change
// to it loosens, as an unknown key does).
var orgRulesetStrictness = func() strictness {
	s := rulesetStrictness
	s.ignore = []string{"id", "name", "etag", "node_id", "ruleset_id", "enforcement"}
	s.blocks = map[string]strictness{
		"conditions": {
			ignore: []string{"repository_name", "repository_property"},
			blocks: rulesetStrictness.blocks["conditions"].blocks,
		},
		"rules": rulesetStrictness.blocks["rules"],
	}
	return s
}()

// selectionNarrowed reports whether an org ruleset's repository selection
// may leave out, after the change, a repository it held before: a name
// pattern or a property value leaving include, one coming to exclude,
// protected changing, the selector switching (a block coming or going), a
// property condition coming to include or leaving it, a source changing, or
// an unknown selection. Values of one property match any of them (GitHub's
// docs, github/docs@65078419f0c9041fbb2540a2d561b490af7d558c), so a value
// added to include widens; how GitHub combines several properties in
// include is not verified live, so adding or removing a whole property
// condition counts as narrowing.
func selectionNarrowed(before, after, afterUnknown map[string]any) bool {
	bc, ac, uc := firstObject(before["conditions"]), firstObject(after["conditions"]), firstObject(afterUnknown["conditions"])
	if anyTrue(afterUnknown["conditions"]) && uc == nil {
		return true
	}
	for _, k := range []string{"repository_name", "repository_property"} {
		if anyTrue(uc[k]) {
			return true
		}
		b, a := firstObject(bc[k]), firstObject(ac[k])
		switch {
		case b == nil && a == nil:
			continue
		case b == nil || a == nil:
			return true
		}
		if k == "repository_name" {
			if itemsLeaving(b["include"], a["include"]) || itemsLeaving(a["exclude"], b["exclude"]) ||
				b["protected"] != a["protected"] {
				return true
			}
			continue
		}
		bi, ai := propertyValues(b["include"]), propertyValues(a["include"])
		if len(bi) != len(ai) {
			return true
		}
		for name, vals := range bi {
			got, ok := ai[name]
			if !ok || itemsLeaving(vals, got) {
				return true
			}
		}
		be, ae := propertyValues(b["exclude"]), propertyValues(a["exclude"])
		for name, vals := range ae {
			if itemsLeaving(vals, be[name]) {
				return true
			}
		}
	}
	return false
}

// propertyValues maps a repository_property include or exclude list to its
// values by "<source>/<name>".
func propertyValues(v any) map[string]any {
	out := map[string]any{}
	items, _ := v.([]any)
	for _, it := range items {
		o, _ := it.(map[string]any)
		src, _ := o["source"].(string)
		name, _ := o["name"].(string)
		out[src+"/"+name] = o["property_values"]
	}
	return out
}

// loosened reports whether the change from before to after (afterUnknown
// marking unknown after values) loosens the object under s.
func (s strictness) loosened(before, after, afterUnknown map[string]any) bool {
	keys := map[string]bool{}
	for _, m := range []map[string]any{before, after, afterUnknown} {
		for k := range m {
			keys[k] = true
		}
	}
	for k := range keys {
		b, a := before[k], after[k]
		switch {
		case slices.Contains(s.ignore, k):
			continue
		case anyTrue(afterUnknown[k]):
			return true
		case slices.Contains(s.strict, k):
			if b == true && a != true {
				return true
			}
		case slices.Contains(s.lax, k):
			if b != true && a == true {
				return true
			}
		case slices.Contains(s.counts, k):
			bn, bok := b.(float64)
			an, aok := a.(float64)
			if bok && (!aok || an < bn) {
				return true
			}
		case slices.Contains(s.sets, k):
			if itemsLeaving(b, a) {
				return true
			}
		case slices.Contains(s.laxSets, k):
			if itemsLeaving(a, b) {
				return true
			}
		default:
			bs, ok := s.blocks[k]
			if !ok {
				if !reflect.DeepEqual(emptyToNil(b), emptyToNil(a)) {
					return true
				}
				continue
			}
			bo, ao, uo := firstObject(b), firstObject(a), firstObject(afterUnknown[k])
			if bo == nil {
				continue // a block added only adds restrictions
			}
			if ao == nil || bs.loosened(bo, ao, uo) {
				return true
			}
		}
	}
	return false
}

// emptyToNil normalises v for comparison: an empty list or object, at any
// depth, becomes nil, so null and [] (or {}) compare as equal.
func emptyToNil(v any) any {
	switch x := v.(type) {
	case []any:
		if len(x) == 0 {
			return nil
		}
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = emptyToNil(e)
		}
		return out
	case map[string]any:
		if len(x) == 0 {
			return nil
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = emptyToNil(e)
		}
		return out
	}
	return v
}

// itemsLeaving reports whether the list from holds an item that to lacks
// (null counts as an empty list; items compare after emptyToNil).
func itemsLeaving(from, to any) bool {
	f, _ := from.([]any)
	t, _ := to.([]any)
	have := map[string]bool{}
	for _, x := range t {
		have[canonical(emptyToNil(x))] = true
	}
	for _, x := range f {
		if !have[canonical(emptyToNil(x))] {
			return true
		}
	}
	return false
}

func canonical(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// firstObject is the only item of a nested block (a JSON list of objects),
// or nil when it has none.
func firstObject(v any) map[string]any {
	items, _ := v.([]any)
	if len(items) == 0 {
		return nil
	}
	o, _ := items[0].(map[string]any)
	return o
}

// permissionRank ranks repository permissions; maintain and admin are the
// ranks whose grant is never safe.
var permissionRank = map[string]int{"pull": 0, "triage": 1, "push": 2, "maintain": 3, "admin": 4}

// raisedTo reports a permission grant of maintain or admin that the before
// value did not hold (none counts as lowest), or any change to a
// permission outside permissionRank (a custom role).
func raisedTo(before, after any) bool {
	a, _ := after.(string)
	ar, known := permissionRank[a]
	if !known {
		return a != "" && a != before
	}
	if ar < permissionRank["maintain"] {
		return false
	}
	b, _ := before.(string)
	br, ok := permissionRank[b]
	return !ok || br < ar
}

// grants maps a set block's items by key to their field value.
func grants(m map[string]any, attr, key, field string) map[string]any {
	out := map[string]any{}
	items, _ := m[attr].([]any)
	for _, it := range items {
		if o, ok := it.(map[string]any); ok {
			out[fmt.Sprint(o[key])] = o[field]
		}
	}
	return out
}

// permissionRaised reports a grant raised to an admin-like level: a
// github_membership role turning admin, a github_team_members member
// turning maintainer, or a github_repository_collaborators user or team
// raised to maintain or admin (raisedTo). Creates count (from no grant);
// an unknown after value counts.
func permissionRaised(rc resourceChange) bool {
	b, a, u := rc.Change.Before, rc.Change.After, rc.Change.AfterUnknown
	switch rc.Type {
	case "github_membership":
		return anyTrue(u["role"]) || (a["role"] == "admin" && b["role"] != "admin")
	case "github_team_members":
		if anyTrue(u["members"]) {
			return true
		}
		was := grants(b, "members", "username", "role")
		for name, role := range grants(a, "members", "username", "role") {
			if role == "maintainer" && was[name] != "maintainer" {
				return true
			}
		}
	case "github_repository_collaborators":
		for _, blk := range [][2]string{{"user", "username"}, {"team", "team_id"}} {
			if anyTrue(u[blk[0]]) {
				return true
			}
			was := grants(b, blk[0], blk[1], "permission")
			for k, p := range grants(a, blk[0], blk[1], "permission") {
				if raisedTo(was[k], p) {
					return true
				}
			}
		}
	}
	return false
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
//   - ruleset-weakened: a github_repository_ruleset or
//     github_organization_ruleset deleted or replaced, or its enforcement
//     going from active to evaluate or disabled, or, active before and
//     after, an update that loosens it (rulesetStrictness,
//     orgRulesetStrictness);
//   - ruleset-narrowed: an update of an active github_organization_ruleset
//     whose repository selection may now leave out a repository it held
//     (selectionNarrowed): it removes protection from that repository;
//   - ruleset-bypass-unreadable: only from classifyStack, for an update of
//     an active ruleset whose bypass actors GitHub hides from this token
//     (hiddenBypass) and whose other attributes do not loosen it: what the
//     update does to its bypass actors is unknown, so it is held;
//   - protection-weakened: an update that loosens a github_branch_protection
//     (branchProtectionStrictness);
//   - archive: github_repository archived turned on in an existing repository;
//   - visibility: github_repository visibility changing in an existing
//     repository;
//   - collaborator-removed: github_repository_collaborators losing a user
//     or team (by username or team_id; permission changes are not removals);
//   - permission-raised: a create or update raising a grant to an admin-like
//     level (permissionRaised);
//   - community-loosened: an API change to pull_request_creation all,
//     fork_pr_approval less strict (forkPRApprovalStrictness),
//     private_vulnerability_reporting false or code_scanning_default_setup
//     not-configured, from a live value (a repository the plan creates has
//     none, so nothing loosens);
//   - alerts-disabled: an update or replace of
//     github_repository_vulnerability_alerts whose enabled was true before
//     and is not true after, or is unknown after (an import with hidden
//     drift counts); or a create of it whose enabled is not true or is
//     unknown, unless the plan also creates the repository. Create calls
//     DisableVulnerabilityAlerts when enabled is false, and an existing
//     repository without the resource (one being unarchived, or archived on
//     GitHub only) may have alerts on;
//   - property-changed: an update of a github_organization_custom_properties
//     definition that changes (or leaves unknown) value_type, required,
//     default_value or values_editable_by, or that removes an
//     allowed_values entry: each can change or clear values on every
//     repository, or who may set them. Adding an allowed value, reordering
//     them and changing the description are safe. A value_type change is
//     normally planned as a replace (typeChangeReplaces), which is replace;
//     value_type is listed for a plan made without it. Also an update of a
//     github_repository_custom_property value, or a create of one unless the
//     plan also creates the repository: a value decides which org rulesets
//     select the repository and its repo_property_<name> OIDC claims;
//   - property-cleared: an API-step clear of a custom property value the
//     YAML does not set (api.ClearProperties): it removes data from the
//     repository;
//   - oidc-claims-changed: a create, update or delete of the organization's
//     OIDC subject template (github_actions_organization_oidc_subject_claim_customization_template,
//     any include_claim_keys change, a reorder too; a create replaces
//     GitHub's default sub for every repository of the org), or an org
//     API-step removal from the OIDC custom property inclusion list
//     (api.OIDCCustomProperties.Delete): cloud trust policies match on the
//     sub claim and on repo_property_<name> claims, so either can lock
//     workflows out. Forgetting the template (oidc.subject_claims removed)
//     is forget only: GitHub keeps it. Adding an inclusion is safe;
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
// count. Imports are safe, and so are creates and in-place updates that no
// reason above names. A create is not always safe: permission-raised names
// one that grants admin or maintain, so a new repository whose access grants
// either is held for review.
// Unparseable plan JSON is unsafe with ReasonUnreadable.
func ClassifyStack(planJSON []byte, api apistep.Diff, self []string) (safe bool, reasons []string) {
	return classifyStack(planJSON, api, self, nil)
}

// classifyStack is ClassifyStack with the addresses of the rulesets kept in
// the plan whose bypass actors GitHub does not return to this token
// (excludeUnreadableBypass): such a ruleset's before has no bypass actors
// whatever it holds, so they cannot be compared (rulesetUpdateReason).
func classifyStack(planJSON []byte, api apistep.Diff, self, hiddenBypass []string) (safe bool, reasons []string) {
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
	// A repository the plan creates has no alerts to turn off.
	createsRepository := slices.ContainsFunc(p.ResourceChanges, func(rc resourceChange) bool {
		return rc.Address == repositoryAddress && slices.Equal(rc.Change.Actions, []string{"create"})
	})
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
			if updates && ch.Before["enforcement"] == "active" && ch.After["enforcement"] == "active" {
				if r := rulesetUpdateReason(rulesetStrictness, rc, hiddenBypass); r != "" {
					found[r] = true
				}
			}
		case "github_organization_ruleset":
			if deletes || (updates && ch.Before["enforcement"] == "active" &&
				(ch.After["enforcement"] == "evaluate" || ch.After["enforcement"] == "disabled")) {
				found[ReasonRulesetWeakened] = true
			}
			if updates && ch.Before["enforcement"] == "active" && ch.After["enforcement"] == "active" {
				if r := rulesetUpdateReason(orgRulesetStrictness, rc, hiddenBypass); r != "" {
					found[r] = true
				}
			}
			if updates && ch.Before["enforcement"] == "active" && selectionNarrowed(ch.Before, ch.After, ch.AfterUnknown) {
				found[ReasonRulesetNarrowed] = true
			}
		case "github_branch_protection":
			if updates && branchProtectionStrictness.loosened(ch.Before, ch.After, ch.AfterUnknown) {
				found[ReasonProtectionWeakened] = true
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
		case "github_repository_vulnerability_alerts":
			// Turning alerts off is what deleting the resource does.
			if (updates || (deletes && len(acts) == 2)) &&
				((ch.Before["enabled"] == true && ch.After["enabled"] != true) || anyTrue(ch.AfterUnknown["enabled"])) {
				found[ReasonAlertsDisabled] = true
			}
			if slices.Equal(acts, []string{"create"}) && !createsRepository &&
				(ch.After["enabled"] != true || anyTrue(ch.AfterUnknown["enabled"])) {
				found[ReasonAlertsDisabled] = true
			}
		case "github_organization_custom_properties":
			if updates && propertyChanged(ch.Before, ch.After, ch.AfterUnknown) {
				found[ReasonPropertyChanged] = true
			}
		case "github_repository_custom_property":
			// A value decides which org rulesets select the repository and
			// its repo_property_<name> OIDC claims.
			if updates || (slices.Equal(acts, []string{"create"}) && !createsRepository) {
				found[ReasonPropertyChanged] = true
			}
		case "github_actions_organization_oidc_subject_claim_customization_template":
			// A forget (oidc.subject_claims removed: the stack root's
			// removed block) leaves GitHub's template as it is.
			if !slices.Contains(acts, "forget") {
				found[ReasonOIDCClaimsChanged] = true
			}
		case "github_repository_collaborators":
			if (deletes || updates) && (lost(ch.Before, ch.After, ch.AfterUnknown, "user", "username") ||
				lost(ch.Before, ch.After, ch.AfterUnknown, "team", "team_id")) {
				found[ReasonCollaboratorRemoved] = true
			}
		}
		if (updates || slices.Contains(acts, "create")) && permissionRaised(rc) {
			found[ReasonPermissionRaised] = true
		}
	}
	if api.Dependabot != nil {
		changed = true
	}
	if len(api.ClearProperties) > 0 {
		changed = true
		found[ReasonPropertyCleared] = true
	}
	if o := api.OIDCCustomProperties; o != nil && len(o.Add)+len(o.Delete) > 0 {
		changed = true
		if len(o.Delete) > 0 {
			found[ReasonOIDCClaimsChanged] = true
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

// rulesetUpdateReason is the reason an in-place update of a ruleset that is
// active before and after gets from s, or "" for none. A ruleset whose
// bypass actors GitHub hid from this token (its address in hidden, no
// bypass actors before, known ones after) is judged without them:
// ruleset-weakened when the rest loosens it, ruleset-bypass-unreadable
// otherwise, even when the rest only tightens it or changes what s ignores
// (a rename). The update writes the YAML's bypass actors, and what GitHub
// holds now is unknown, so it is never safe. A bypass list GitHub returned
// (a before with actors) and an unknown after are compared as usual.
func rulesetUpdateReason(s strictness, rc resourceChange, hidden []string) string {
	ch := rc.Change
	if !slices.Contains(hidden, rc.Address) || emptyToNil(ch.Before["bypass_actors"]) != nil ||
		emptyToNil(ch.After["bypass_actors"]) == nil || anyTrue(ch.AfterUnknown["bypass_actors"]) {
		if s.loosened(ch.Before, ch.After, ch.AfterUnknown) {
			return ReasonRulesetWeakened
		}
		return ""
	}
	without := func(m map[string]any) map[string]any {
		out := make(map[string]any, len(m))
		for k, v := range m {
			if k != "bypass_actors" {
				out[k] = v
			}
		}
		return out
	}
	if s.loosened(without(ch.Before), without(ch.After), ch.AfterUnknown) {
		return ReasonRulesetWeakened
	}
	return ReasonRulesetBypassUnreadable
}

// propertyChanged reports a custom property definition update that is not
// review-free (ClassifyStack's property-changed).
func propertyChanged(before, after, afterUnknown map[string]any) bool {
	for _, k := range []string{"value_type", "required", "default_value", "values_editable_by", "allowed_values"} {
		if anyTrue(afterUnknown[k]) {
			return true
		}
	}
	for _, k := range []string{"value_type", "required", "default_value", "values_editable_by"} {
		if !reflect.DeepEqual(before[k], after[k]) {
			return true
		}
	}
	was, _ := before["allowed_values"].([]any)
	now, _ := after["allowed_values"].([]any)
	for _, v := range was {
		if !slices.Contains(now, v) {
			return true
		}
	}
	return false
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
