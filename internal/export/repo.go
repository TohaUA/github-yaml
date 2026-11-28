package export

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// Repository export: endpoint -> YAML key (provider v6.13.0 Read in
// parentheses where it decides the value).
//
//	GET /repos/{o}/{r}                         description, homepage, visibility, archived, is_template,
//	                                           allow_forking, topics, default_branch, features.*, merge.*,
//	                                           security.secret_scanning[_push_protection] (security_and_analysis)
//	GET .../vulnerability-alerts               security.vulnerability_alerts (204 = true, 404 = false)
//	GET .../automated-security-fixes           security.dependabot_security_updates (enabled; 404 = false)
//	GET .../actions/permissions                actions.enabled, actions.allowed
//	GET .../actions/permissions/selected-actions  actions.selected (only with allowed: selected)
//	GET .../actions/permissions/workflow       actions.default_token, actions.can_approve_prs
//	(has_pages)                                pages is always null (not managed); a live site is reported
//	GET .../rulesets?includes_parents=false    rulesets (+ GET .../rulesets/{id} each)
//	GraphQL repository.branchProtectionRules   branch_protections, keyed by rule pattern
//	GET .../collaborators?affiliation=direct   access.collaborators (role_name; read->pull, write->push)
//	GET .../invitations                        access.collaborators (pending; the provider reads them too)
//	GET .../teams                              access.teams (orgs only; permission)
//	GET .../keys                               deploy_keys (public key only)
//	GET .../actions/variables                  variables (non-secret by contract)
//	GET .../actions/secrets                    count only, reported as unsupported
//	GET .../environments                       environments (+ .../deployment-branch-policies for custom)
//	GET .../hooks                              count only, reported as unsupported
//	GET /orgs/{o}/actions/runner-groups        runner_group (orgs only; selected groups listing the repo)
//
// Archived repos omit what the provider never reads back for them:
// merge.*, features.downloads, allow_forking (and so
// merge.web_commit_signoff_required).

type repoExport struct {
	f                 fetcher
	owner, kind, repo string
	base              string
	imports           map[string]any
	uns               []string
}

func (e *repoExport) report(format string, args ...any) {
	e.uns = append(e.uns, fmt.Sprintf(format, args...))
}

// Repo exports one repository of owner (kind user|org) as repos/<repo>.yaml
// content, its imports/<repo>.json and the list of live settings the
// contract cannot express. It only reads (REST GET, read-only GraphQL).
func Repo(c *ghapi.Client, owner, kind, repo string) (yamlDoc, importsJSON []byte, unsupported []string, err error) {
	if kind != "user" && kind != "org" {
		return nil, nil, nil, fmt.Errorf("export: kind must be user or org, got %q", kind)
	}
	e := &repoExport{
		f:     fetcher{c: c, ctx: context.Background()},
		owner: owner, kind: kind, repo: repo,
		base:    "/repos/" + seg(owner) + "/" + seg(repo),
		imports: map[string]any{},
	}
	doc, err := e.build()
	if err != nil {
		return nil, nil, nil, err
	}
	return render("repo", doc), renderJSON(e.imports), e.uns, nil
}

// mapPermission turns read/write into the provider's pull/push
// (util_permissions.go getPermission); other roles pass through.
func mapPermission(p string) string {
	switch p {
	case "read":
		return "pull"
	case "write":
		return "push"
	}
	return p
}

// escapeIDPart is the provider's escapeIDPart (util.go): ":" -> "??".
func escapeIDPart(s string) string { return strings.ReplaceAll(s, ":", "??") }

func (e *repoExport) id(parts ...string) string {
	return strings.Join(append([]string{e.repo}, parts...), ":")
}

func (e *repoExport) build() (obj, error) {
	var r map[string]any
	if err := e.f.get(e.base, &r); err != nil {
		if status(err, http.StatusNotFound) {
			return nil, fmt.Errorf("export: repository %s/%s not found", e.owner, e.repo)
		}
		return nil, err
	}
	ownerLogin := ""
	if o, ok := r["owner"].(map[string]any); ok {
		ownerLogin, _ = o["login"].(string)
	}
	if !strings.EqualFold(ownerLogin, e.owner) {
		full, _ := r["full_name"].(string)
		return nil, fmt.Errorf("export: %s/%s resolves to %s (transferred or renamed?); it is not owned by %s", e.owner, e.repo, full, e.owner)
	}
	if name, _ := r["name"].(string); name != e.repo {
		return nil, fmt.Errorf("export: GitHub names the repository %q, not %q; use the exact name (it is also the file name)", name, e.repo)
	}
	vis, _ := r["visibility"].(string)
	if vis != "private" && vis != "public" {
		return nil, fmt.Errorf("export: %s has visibility %q; the contract supports private and public only", e.repo, vis)
	}
	archived := r["archived"] == true
	if size, _ := r["size"].(json.Number); size.String() == "0" || r["default_branch"] == nil || r["default_branch"] == "" {
		e.report("empty repository: push a first commit before adopting")
	}

	doc := obj{}
	doc.set("description", nullIfEmpty(r["description"]))
	doc.set("homepage", nullIfEmpty(r["homepage"]))
	doc.set("visibility", vis)
	doc.set("archived", archived)
	doc.set("is_template", r["is_template"] == true)
	if !archived {
		if v, ok := r["allow_forking"].(bool); ok {
			doc.set("allow_forking", v)
		} else {
			doc.set("allow_forking", nil)
		}
	}
	doc.set("template", nil) // create-only and in ignore_changes
	doc.set("topics", stringList(r["topics"]))
	db, _ := r["default_branch"].(string)
	doc.set("default_branch", db)

	features := obj{}
	for _, k := range [][2]string{{"issues", "has_issues"}, {"wiki", "has_wiki"}, {"projects", "has_projects"}, {"discussions", "has_discussions"}, {"downloads", "has_downloads"}} {
		if archived && k[0] == "downloads" {
			continue
		}
		e.boolField(&features, "features", k[0], r, k[1])
	}
	doc.set("features", features)

	if !archived {
		merge := obj{}
		for _, k := range [][2]string{
			{"merge_commit", "allow_merge_commit"}, {"squash", "allow_squash_merge"}, {"rebase", "allow_rebase_merge"},
			{"auto_merge", "allow_auto_merge"}, {"delete_branch_on_merge", "delete_branch_on_merge"},
			{"update_branch", "allow_update_branch"},
		} {
			e.boolField(&merge, "merge", k[0], r, k[1])
		}
		for _, k := range [][2]string{
			{"squash_title", "squash_merge_commit_title"}, {"squash_message", "squash_merge_commit_message"},
			{"merge_title", "merge_commit_title"}, {"merge_message", "merge_commit_message"},
		} {
			if s, ok := r[k[1]].(string); ok && s != "" {
				merge.set(k[0], s)
			} else {
				e.report("merge.%s: not returned for this token (%s)", k[0], k[1])
			}
		}
		e.boolField(&merge, "merge", "web_commit_signoff_required", r, "web_commit_signoff_required")
		doc.set("merge", merge)
	}

	sec, err := e.security(r)
	if err != nil {
		return nil, err
	}
	doc.set("security", sec)

	act, err := e.actions()
	if err != nil {
		return nil, err
	}
	doc.set("actions", act)

	// pages: null = not managed. The provider reads pages back only when
	// they are already in state (Read: GetHasPages() && pages configured),
	// and import does not put them there, so exporting a live site would
	// plan "+ pages".
	doc.set("pages", nil)
	if r["has_pages"] == true {
		e.report("pages: not managed (adopt via github_repository_pages later)")
	}

	steps := []struct {
		key string
		fn  func() (obj, error)
	}{
		{"rulesets", e.rulesets},
		{"branch_protections", e.branchProtections},
		{"access", e.access},
		{"deploy_keys", e.deployKeys},
		{"variables", e.variables},
	}
	for _, s := range steps {
		v, err := s.fn()
		if err != nil {
			return nil, err
		}
		doc.set(s.key, v)
	}
	envs, patterns, err := e.environments()
	if err != nil {
		return nil, err
	}
	doc.set("environments", envs)
	doc.set("environment_branch_patterns", patterns)

	rg, err := e.runnerGroup()
	if err != nil {
		return nil, err
	}
	doc.set("runner_group", rg)

	if err := e.secretsAndHooks(); err != nil {
		return nil, err
	}

	for _, k := range []string{"repository", "branch_default", "collaborators", "dependabot_security_updates", "actions_permissions", "workflow_permissions"} {
		e.imports[k] = e.repo
	}
	return doc, nil
}

func (e *repoExport) boolField(o *obj, section, key string, r map[string]any, apiKey string) {
	if v, ok := r[apiKey].(bool); ok {
		o.set(key, v)
		return
	}
	e.report("%s.%s: not returned for this token (%s)", section, key, apiKey)
}

func nullIfEmpty(v any) any {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return nil
}

func stringList(v any) []string {
	out := []string{}
	if a, ok := v.([]any); ok {
		for _, x := range a {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func (e *repoExport) security(r map[string]any) (obj, error) {
	sec := obj{}
	err := e.f.c.Get(e.f.ctx, e.base+"/vulnerability-alerts", nil)
	switch {
	case err == nil:
		sec.set("vulnerability_alerts", true)
	case status(err, http.StatusNotFound):
		sec.set("vulnerability_alerts", false)
	default:
		return nil, err
	}
	var asf struct {
		Enabled bool `json:"enabled"`
	}
	if err := e.f.get(e.base+"/automated-security-fixes", &asf); err != nil && !status(err, http.StatusNotFound) {
		return nil, err
	}
	sec.set("dependabot_security_updates", asf.Enabled)
	// security_and_analysis is Optional+Computed in provider v6.13.0, and
	// its Read flattens advanced_security, secret_scanning and
	// secret_scanning_push_protection together. The two secret scanning
	// keys are managed only when GitHub returns both and no
	// advanced_security (which the contract cannot express); otherwise both
	// stay null (not managed) and the returned keys are reported.
	sa, _ := r["security_and_analysis"].(map[string]any)
	status := func(k string) (string, bool) {
		m, ok := sa[k].(map[string]any)
		if !ok {
			return "", false
		}
		s, ok := m["status"].(string)
		return s, ok && (s == "enabled" || s == "disabled")
	}
	ss, okSS := status("secret_scanning")
	pp, okPP := status("secret_scanning_push_protection")
	_, hasAS := sa["advanced_security"]
	if okSS && okPP && !hasAS {
		sec.set("secret_scanning", ss)
		sec.set("secret_scanning_push_protection", pp)
		return sec, nil
	}
	sec.set("secret_scanning", nil)
	sec.set("secret_scanning_push_protection", nil)
	if len(sa) > 0 {
		keys := make([]string, 0, len(sa))
		for k := range sa {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		e.report("security_and_analysis: not managed (GitHub returned %s)", strings.Join(keys, ", "))
	}
	return sec, nil
}

func (e *repoExport) actions() (obj, error) {
	var p struct {
		Enabled        bool   `json:"enabled"`
		AllowedActions string `json:"allowed_actions"`
	}
	if err := e.f.get(e.base+"/actions/permissions", &p); err != nil {
		return nil, err
	}
	var w struct {
		Default    string `json:"default_workflow_permissions"`
		CanApprove bool   `json:"can_approve_pull_request_reviews"`
	}
	if err := e.f.get(e.base+"/actions/permissions/workflow", &w); err != nil {
		return nil, err
	}
	a := obj{}
	a.set("enabled", p.Enabled)
	if p.Enabled && p.AllowedActions != "" {
		a.set("allowed", p.AllowedActions)
	}
	a.set("default_token", w.Default)
	a.set("can_approve_prs", w.CanApprove)
	var sel any
	if p.Enabled && p.AllowedActions == "selected" {
		s, err := selectedActions(e.f, e.base+"/actions/permissions/selected-actions")
		if err != nil {
			return nil, err
		}
		sel = s
	}
	a.set("selected", sel)
	return a, nil
}

// selectedActions reads an Actions allow-list (repo or org).
func selectedActions(f fetcher, path string) (obj, error) {
	var s struct {
		GitHubOwned bool     `json:"github_owned_allowed"`
		Verified    bool     `json:"verified_allowed"`
		Patterns    []string `json:"patterns_allowed"`
	}
	if err := f.get(path, &s); err != nil {
		return nil, err
	}
	if s.Patterns == nil {
		s.Patterns = []string{}
	}
	return obj{{"github_owned_allowed", s.GitHubOwned}, {"verified_allowed", s.Verified}, {"patterns_allowed", s.Patterns}}, nil
}

type ghRuleset struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Target       string `json:"target"`
	Enforcement  string `json:"enforcement"`
	SourceType   string `json:"source_type"`
	BypassActors []struct {
		ActorID    *int64 `json:"actor_id"`
		ActorType  string `json:"actor_type"`
		BypassMode string `json:"bypass_mode"`
	} `json:"bypass_actors"`
	Conditions map[string]json.RawMessage `json:"conditions"`
	Rules      []struct {
		Type       string                     `json:"type"`
		Parameters map[string]json.RawMessage `json:"parameters"`
	} `json:"rules"`
}

func (e *repoExport) rulesets() (obj, error) {
	all, err := list[ghRuleset](e.f, e.base+"/rulesets?includes_parents=false")
	if err != nil {
		return nil, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	out := obj{}
	ids := map[string]any{}
	for _, s := range all {
		if s.SourceType != "" && s.SourceType != "Repository" {
			continue // inherited from the org; the org export reports those
		}
		var rs ghRuleset
		if err := e.f.get(fmt.Sprintf("%s/rulesets/%d", e.base, s.ID), &rs); err != nil {
			return nil, err
		}
		if rs.Target != "branch" && rs.Target != "tag" {
			e.report("ruleset %s: target %s is not modeled; not exported", rs.Name, rs.Target)
			continue
		}
		out.set(rs.Name, e.ruleset(rs))
		ids[rs.Name] = e.id(strconv.FormatInt(rs.ID, 10))
	}
	if len(ids) > 0 {
		e.imports["rulesets"] = ids
	}
	return out, nil
}

func (e *repoExport) ruleset(rs ghRuleset) obj {
	o := obj{{"target", rs.Target}, {"enforcement", rs.Enforcement}}
	var ref struct {
		Include []string `json:"include"`
		Exclude []string `json:"exclude"`
	}
	for k, v := range rs.Conditions {
		if k == "ref_name" {
			_ = json.Unmarshal(v, &ref)
			continue
		}
		e.report("ruleset %s: condition %s is not modeled", rs.Name, k)
	}
	if ref.Include == nil {
		ref.Include = []string{}
	}
	if ref.Exclude == nil {
		ref.Exclude = []string{}
	}
	o.set("include", ref.Include)
	o.set("exclude", ref.Exclude)
	bypass := []obj{}
	for _, b := range rs.BypassActors {
		a := obj{{"actor_type", b.ActorType}}
		if b.ActorID != nil {
			a.set("actor_id", *b.ActorID)
		}
		a.set("mode", b.BypassMode)
		bypass = append(bypass, a)
	}
	o.set("bypass", bypass)

	flags := map[string]bool{}
	var pr, checks obj
	for _, rule := range rs.Rules {
		switch rule.Type {
		case "deletion", "non_fast_forward", "required_linear_history", "required_signatures":
			flags[rule.Type] = true
		case "pull_request":
			var p struct {
				Approvals      int  `json:"required_approving_review_count"`
				DismissStale   bool `json:"dismiss_stale_reviews_on_push"`
				CodeOwner      bool `json:"require_code_owner_review"`
				LastPush       bool `json:"require_last_push_approval"`
				ResolveThreads bool `json:"required_review_thread_resolution"`
			}
			_ = remarshal(rule.Parameters, &p)
			pr = obj{
				{"required_approvals", p.Approvals}, {"dismiss_stale", p.DismissStale},
				{"code_owner_review", p.CodeOwner}, {"last_push_approval", p.LastPush},
				{"resolve_threads", p.ResolveThreads},
			}
		case "required_status_checks":
			var p struct {
				Strict           bool `json:"strict_required_status_checks_policy"`
				DoNotEnforce     bool `json:"do_not_enforce_on_create"`
				RequiredStatuses []struct {
					Context       string `json:"context"`
					IntegrationID *int64 `json:"integration_id"`
				} `json:"required_status_checks"`
			}
			_ = remarshal(rule.Parameters, &p)
			if p.DoNotEnforce {
				e.report("ruleset %s: required_status_checks do_not_enforce_on_create is not modeled", rs.Name)
			}
			list := []obj{}
			for _, c := range p.RequiredStatuses {
				ch := obj{{"context", c.Context}}
				if c.IntegrationID != nil {
					ch.set("integration_id", *c.IntegrationID)
				}
				list = append(list, ch)
			}
			if len(list) == 0 {
				e.report("ruleset %s: required_status_checks without checks is not modeled", rs.Name)
				continue
			}
			checks = obj{{"strict", p.Strict}, {"checks", list}}
		default:
			e.report("ruleset %s: rule %s is not modeled", rs.Name, rule.Type)
		}
	}
	rules := obj{}
	for _, k := range []string{"deletion", "non_fast_forward", "required_linear_history", "required_signatures"} {
		rules.set(k, flags[k])
	}
	if pr != nil {
		rules.set("pull_request", pr)
	}
	if checks != nil {
		rules.set("required_checks", checks)
	}
	o.set("rules", rules)
	return o
}

func remarshal(m map[string]json.RawMessage, out any) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// branchProtectionQuery lists classic protection rules by pattern, with
// every field the provider's Read (resource_github_branch_protection.go,
// util_v4_branch_protection.go, v6.13.0) sets. Allowance lists are only
// counted: the contract does not model them.
const branchProtectionQuery = `query BranchProtectionRules($owner: String!, $name: String!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    branchProtectionRules(first: 100, after: $cursor) {
      pageInfo { hasNextPage endCursor }
      nodes {
        id pattern
        allowsDeletions allowsForcePushes blocksCreations dismissesStaleReviews isAdminEnforced lockBranch
        requiredApprovingReviewCount requiredStatusCheckContexts requireLastPushApproval
        requiresApprovingReviews requiresCodeOwnerReviews requiresCommitSignatures requiresConversationResolution
        requiresLinearHistory requiresStatusChecks requiresStrictStatusChecks restrictsPushes restrictsReviewDismissals
        pushAllowances(first: 1) { totalCount }
        reviewDismissalAllowances(first: 1) { totalCount }
        bypassPullRequestAllowances(first: 1) { totalCount }
        bypassForcePushAllowances(first: 1) { totalCount }
      }
    }
  }
}`

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type counted struct {
	TotalCount int `json:"totalCount"`
}

type ghProtectionRule struct {
	Pattern                        string   `json:"pattern"`
	AllowsDeletions                bool     `json:"allowsDeletions"`
	AllowsForcePushes              bool     `json:"allowsForcePushes"`
	BlocksCreations                bool     `json:"blocksCreations"`
	DismissesStaleReviews          bool     `json:"dismissesStaleReviews"`
	IsAdminEnforced                bool     `json:"isAdminEnforced"`
	LockBranch                     bool     `json:"lockBranch"`
	RequiredApprovingReviewCount   *int     `json:"requiredApprovingReviewCount"`
	RequiredStatusCheckContexts    []string `json:"requiredStatusCheckContexts"`
	RequireLastPushApproval        bool     `json:"requireLastPushApproval"`
	RequiresApprovingReviews       bool     `json:"requiresApprovingReviews"`
	RequiresCodeOwnerReviews       bool     `json:"requiresCodeOwnerReviews"`
	RequiresCommitSignatures       bool     `json:"requiresCommitSignatures"`
	RequiresConversationResolution bool     `json:"requiresConversationResolution"`
	RequiresLinearHistory          bool     `json:"requiresLinearHistory"`
	RequiresStatusChecks           bool     `json:"requiresStatusChecks"`
	RequiresStrictStatusChecks     bool     `json:"requiresStrictStatusChecks"`
	RestrictsPushes                bool     `json:"restrictsPushes"`
	RestrictsReviewDismissals      bool     `json:"restrictsReviewDismissals"`
	PushAllowances                 counted  `json:"pushAllowances"`
	ReviewDismissalAllowances      counted  `json:"reviewDismissalAllowances"`
	BypassPullRequestAllowances    counted  `json:"bypassPullRequestAllowances"`
	BypassForcePushAllowances      counted  `json:"bypassForcePushAllowances"`
}

// branchProtections exports classic protection keyed by rule pattern (so a
// wildcard rule such as release/* is one entry), mapped as the provider's
// Read sets each attribute:
//
//	enforce_admins          <- isAdminEnforced
//	require_signed_commits  <- requiresCommitSignatures
//	required_linear_history <- requiresLinearHistory
//	allows_deletions        <- allowsDeletions
//	allows_force_pushes     <- allowsForcePushes
//	required_status_checks  <- only when requiresStatusChecks: {strict <- requiresStrictStatusChecks, contexts <- requiredStatusCheckContexts}
//	required_pull_request_reviews <- only when requiresApprovingReviews: {required_approving_review_count,
//	                           dismiss_stale_reviews <- dismissesStaleReviews, require_code_owner_reviews, require_last_push_approval}
//
// The provider also reads require_conversation_resolution, lock_branch,
// restrict_pushes (with blocks_creations), review dismissal restrictions,
// pull request bypassers and force push bypassers; the contract has no keys
// for them, so a non-default value is reported.
func (e *repoExport) branchProtections() (obj, error) {
	var rules []ghProtectionRule
	vars := map[string]any{"owner": e.owner, "name": e.repo, "cursor": nil}
	for {
		var data struct {
			Repository *struct {
				BranchProtectionRules struct {
					PageInfo pageInfo           `json:"pageInfo"`
					Nodes    []ghProtectionRule `json:"nodes"`
				} `json:"branchProtectionRules"`
			} `json:"repository"`
		}
		if err := e.f.c.GraphQL(e.f.ctx, branchProtectionQuery, vars, &data); err != nil {
			return nil, err
		}
		if data.Repository == nil {
			return nil, fmt.Errorf("export: GraphQL found no repository %s/%s", e.owner, e.repo)
		}
		bpr := data.Repository.BranchProtectionRules
		rules = append(rules, bpr.Nodes...)
		if !bpr.PageInfo.HasNextPage {
			break
		}
		vars["cursor"] = bpr.PageInfo.EndCursor
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].Pattern < rules[j].Pattern })
	out := obj{}
	ids := map[string]any{}
	for _, r := range rules {
		bp := obj{
			{"enforce_admins", r.IsAdminEnforced},
			{"require_signed_commits", r.RequiresCommitSignatures},
			{"required_linear_history", r.RequiresLinearHistory},
			{"allows_deletions", r.AllowsDeletions},
			{"allows_force_pushes", r.AllowsForcePushes},
		}
		if r.RequiresStatusChecks {
			ctx := r.RequiredStatusCheckContexts
			if ctx == nil {
				ctx = []string{}
			}
			bp.set("required_status_checks", obj{{"strict", r.RequiresStrictStatusChecks}, {"contexts", ctx}})
		}
		if r.RequiresApprovingReviews {
			n := 0
			if r.RequiredApprovingReviewCount != nil {
				n = *r.RequiredApprovingReviewCount
			}
			bp.set("required_pull_request_reviews", obj{
				{"required_approving_review_count", n},
				{"dismiss_stale_reviews", r.DismissesStaleReviews},
				{"require_code_owner_reviews", r.RequiresCodeOwnerReviews},
				{"require_last_push_approval", r.RequireLastPushApproval},
			})
			if r.RestrictsReviewDismissals || r.ReviewDismissalAllowances.TotalCount > 0 {
				e.report("branch protection %s: review dismissal restrictions are not modeled", r.Pattern)
			}
			if r.BypassPullRequestAllowances.TotalCount > 0 {
				e.report("branch protection %s: pull request bypassers are not modeled", r.Pattern)
			}
		}
		if r.RequiresConversationResolution {
			e.report("branch protection %s: required_conversation_resolution is not modeled", r.Pattern)
		}
		if r.LockBranch {
			e.report("branch protection %s: lock_branch is not modeled", r.Pattern)
		}
		if r.RestrictsPushes {
			e.report("branch protection %s: push restrictions are not modeled", r.Pattern)
		}
		if !r.AllowsForcePushes && r.BypassForcePushAllowances.TotalCount > 0 {
			e.report("branch protection %s: force push bypassers are not modeled", r.Pattern)
		}
		out.set(r.Pattern, bp)
		ids[r.Pattern] = e.id(r.Pattern)
	}
	if len(ids) > 0 {
		e.imports["branch_protections"] = ids
	}
	return out, nil
}

func (e *repoExport) access() (obj, error) {
	type collaborator struct {
		Login    string `json:"login"`
		RoleName string `json:"role_name"`
	}
	direct, err := list[collaborator](e.f, e.base+"/collaborators?affiliation=direct")
	if err != nil {
		return nil, err
	}
	type invitation struct {
		Invitee struct {
			Login string `json:"login"`
		} `json:"invitee"`
		Permissions string `json:"permissions"`
	}
	invites, err := list[invitation](e.f, e.base+"/invitations")
	if err != nil {
		return nil, err
	}
	users := map[string]string{}
	add := func(login, perm string) {
		if login == "" {
			return
		}
		if e.kind == "user" {
			if strings.EqualFold(login, e.owner) {
				return // the provider ignores the owner of a personal repo
			}
			perm = "push" // the provider requires push for personal repos
		}
		users[login] = mapPermission(perm)
	}
	for _, c := range direct {
		add(c.Login, c.RoleName)
	}
	for _, i := range invites {
		add(i.Invitee.Login, i.Permissions)
	}
	teams := map[string]string{}
	if e.kind == "org" {
		type team struct {
			Slug       string `json:"slug"`
			Permission string `json:"permission"`
		}
		ts, err := list[team](e.f, e.base+"/teams")
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			teams[t.Slug] = mapPermission(t.Permission)
		}
	}
	return obj{{"collaborators", sortedObj(users, caseless)}, {"teams", sortedObj(teams, nil)}}, nil
}

func (e *repoExport) deployKeys() (obj, error) {
	type key struct {
		ID       int64  `json:"id"`
		Title    string `json:"title"`
		Key      string `json:"key"`
		ReadOnly bool   `json:"read_only"`
	}
	keys, err := list[key](e.f, e.base+"/keys")
	if err != nil {
		return nil, err
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].ID < keys[j].ID })
	byTitle := map[string]obj{}
	ids := map[string]any{}
	for _, k := range keys {
		if _, dup := byTitle[k.Title]; dup {
			e.report("deploy key %q: title used by more than one key; only the oldest (id %v) is exported", k.Title, ids[k.Title])
			continue
		}
		byTitle[k.Title] = obj{{"key", k.Key}, {"read_only", k.ReadOnly}}
		ids[k.Title] = e.id(strconv.FormatInt(k.ID, 10))
	}
	if len(ids) > 0 {
		e.imports["deploy_keys"] = ids
	}
	return sortedObj(byTitle, nil), nil
}

func (e *repoExport) variables() (obj, error) {
	type variable struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	vars, err := wrapped[variable](e.f, e.base+"/actions/variables", "variables")
	if err != nil {
		return nil, err
	}
	vals := map[string]string{}
	ids := map[string]any{}
	for _, v := range vars {
		vals[v.Name] = v.Value
		ids[v.Name] = e.id(v.Name)
	}
	if len(ids) > 0 {
		e.imports["variables"] = ids
	}
	return sortedObj(vals, nil), nil
}

func (e *repoExport) environments() (envs, patterns obj, err error) {
	type env struct {
		Name            string `json:"name"`
		CanAdminsBypass *bool  `json:"can_admins_bypass"`
		ProtectionRules []struct {
			Type      string `json:"type"`
			WaitTimer *int   `json:"wait_timer"`
		} `json:"protection_rules"`
		DeploymentBranchPolicy *struct {
			Protected bool `json:"protected_branches"`
			Custom    bool `json:"custom_branch_policies"`
		} `json:"deployment_branch_policy"`
	}
	list, err := wrapped[env](e.f, e.base+"/environments", "environments")
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	envs, patterns = obj{}, obj{}
	envIDs, policyIDs := map[string]any{}, map[string]any{}
	for _, en := range list {
		wait := 0
		for _, r := range en.ProtectionRules {
			switch r.Type {
			case "wait_timer":
				if r.WaitTimer != nil {
					wait = *r.WaitTimer
				}
			case "branch_policy":
			default:
				e.report("environment %s: %s is not modeled", en.Name, r.Type)
			}
		}
		if en.CanAdminsBypass != nil && !*en.CanAdminsBypass {
			e.report("environment %s: can_admins_bypass false is not modeled", en.Name)
		}
		policy := "none"
		if p := en.DeploymentBranchPolicy; p != nil {
			switch {
			case p.Protected:
				policy = "protected"
			case p.Custom:
				policy = "custom"
			}
		}
		envs.set(en.Name, obj{{"wait_timer", wait}, {"branch_policy", policy}})
		envIDs[en.Name] = e.id(escapeIDPart(en.Name))
		if policy != "custom" {
			continue
		}
		type bp struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
			Type string `json:"type"`
		}
		pols, err := wrapped[bp](e.f, e.base+"/environments/"+seg(en.Name)+"/deployment-branch-policies", "branch_policies")
		if err != nil {
			return nil, nil, err
		}
		var pats []string
		for _, p := range pols {
			if p.Type != "" && p.Type != "branch" {
				e.report("environment %s: %s deployment policy %q is not modeled", en.Name, p.Type, p.Name)
				continue
			}
			pats = append(pats, p.Name)
			policyIDs[en.Name+"/"+p.Name] = e.id(escapeIDPart(en.Name), strconv.FormatInt(p.ID, 10))
		}
		if len(pats) == 0 {
			e.report("environment %s: custom branch policy without branch patterns cannot be expressed", en.Name)
			continue
		}
		sort.Strings(pats)
		patterns.set(en.Name, pats)
	}
	if len(envIDs) > 0 {
		e.imports["environments"] = envIDs
	}
	if len(policyIDs) > 0 {
		e.imports["deployment_policies"] = policyIDs
	}
	return envs, patterns, nil
}

// runnerGroup finds the org runner group with visibility selected that
// lists this repo: the org stack derives each such group's repositories
// from repos/*.yaml runner_group, so leaving it out would plan the repo's
// removal from the group.
func (e *repoExport) runnerGroup() (any, error) {
	if e.kind != "org" {
		return nil, nil
	}
	groups, err := wrapped[ghRunnerGroup](e.f, "/orgs/"+seg(e.owner)+"/actions/runner-groups", "runner_groups")
	if err != nil {
		if optional(err) {
			e.report("%s", unreadable("runner_group", err))
			return nil, nil
		}
		return nil, err
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	var in []string
	for _, g := range groups {
		if g.Default || g.Visibility != "selected" {
			continue
		}
		type repo struct {
			Name string `json:"name"`
		}
		repos, err := wrapped[repo](e.f, fmt.Sprintf("/orgs/%s/actions/runner-groups/%d/repositories", seg(e.owner), g.ID), "repositories")
		if err != nil {
			if optional(err) {
				e.report("%s", unreadable("runner group "+g.Name+" repositories", err))
				continue
			}
			return nil, err
		}
		for _, r := range repos {
			if strings.EqualFold(r.Name, e.repo) {
				in = append(in, g.Name)
				break
			}
		}
	}
	switch len(in) {
	case 0:
		return nil, nil
	case 1:
		return in[0], nil
	}
	e.report("runner_group: the repo is in several selected runner groups (%s); only %s is exported", strings.Join(in, ", "), in[0])
	return in[0], nil
}

func (e *repoExport) secretsAndHooks() error {
	n, err := e.f.count(e.base + "/actions/secrets")
	switch {
	case err == nil && n > 0:
		e.report("actions secrets: %d (values are never read; not managed)", n)
	case err != nil && optional(err):
		e.report("%s", unreadable("actions secrets", err))
	case err != nil:
		return err
	}
	hooks, err := list[json.RawMessage](e.f, e.base+"/hooks")
	switch {
	case err == nil && len(hooks) > 0:
		e.report("webhooks: %d (not managed)", len(hooks))
	case err != nil && optional(err):
		e.report("%s", unreadable("webhooks", err))
	case err != nil:
		return err
	}
	return nil
}
