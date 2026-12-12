package export

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/TohaUA/github-yaml/internal/apistep"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
)

// Repository export: endpoint -> YAML key (provider v6.13.0 Read in
// parentheses where it decides the value).
//
//	GET /repos/{o}/{r}                         description, homepage, visibility, archived, is_template,
//	                                           allow_forking, topics, default_branch, features.*, merge.*,
//	                                           fork (parent.owner.login, parent.name; public, non-archived repos only),
//	                                           security.secret_scanning[_push_protection] (security_and_analysis)
//	GET .../vulnerability-alerts               security.vulnerability_alerts (204 = true, 404 = false;
//	                                           not for an archived repo)
//	GET .../automated-security-fixes           security.dependabot_security_updates (enabled; 404 = false;
//	                                           not for an archived repo)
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
//	GET .../labels                             labels (only when the repository has one; not for an archived repo)
//	GET .../actions/permissions/fork-pr-contributor-approval  community.fork_pr_approval (public repos only)
//	GET .../private-vulnerability-reporting    community.private_vulnerability_reporting (public repos only: 404 on a private repo, observed 2026-11-29)
//	(pull_request_creation_policy)             community.pull_request_creation (public repos only)
//	GET .../code-scanning/default-setup        community.code_scanning_default_setup (state)
//	                                           (community: never for an archived repo; 403/404 = unsupported)
//	GET .../actions/secrets                    count only, reported as unsupported
//	GET .../environments                       environments (+ .../deployment-branch-policies for custom)
//	GET .../environments/{e}/secrets|variables counts only, reported as unsupported
//	GET .../hooks                              count only, reported as unsupported
//	GET /orgs/{o}/actions/runner-groups        runner_group (orgs only; selected groups listing the repo;
//	                                           403/404 fails the export)
//	GET .../properties/values                  custom_properties (orgs only, opted in: Repo's props):
//	GET /orgs/{o}/properties/schema            the values, then, when there is one, which properties
//	                                           are the organization's, their type and default
//	                                           (403/404 fails the export)
//
// Archived repos omit what the provider never reads back for them:
// merge.*, allow_forking (and so merge.web_commit_signoff_required), and
// security.vulnerability_alerts and security.dependabot_security_updates,
// which have no resource on an archived repository; its
// security.secret_scanning* are written null (issue #47).
//
// The repository lookup and its identity check, and the endpoint walk of
// the keyed sections (rulesets, branch protections, deploy keys, variables,
// environments with their deployment policies) with their skip rules, are
// internal/imports': the import map `plan` resolves comes from the same
// walk.

type repoExport struct {
	f                 fetcher
	owner, kind, repo string
	base              string
	props             bool // opted in to custom properties (org/custom-properties.yaml exists)
	uns               []string
}

func (e *repoExport) report(format string, args ...any) {
	e.uns = append(e.uns, fmt.Sprintf(format, args...))
}

// Repo exports one repository of owner (kind user|org) as repos/<repo>.yaml
// content and the list of live settings the contract cannot express. props
// is whether the config repo has opted in to custom properties
// (org/custom-properties.yaml exists): only then are the repository's
// values read and written. It only reads (REST GET, read-only GraphQL).
func Repo(c *ghapi.Client, owner, kind, repo string, props bool) (yamlDoc []byte, unsupported []string, err error) {
	if kind != "user" && kind != "org" {
		return nil, nil, fmt.Errorf("export: kind must be user or org, got %q", kind)
	}
	e := &repoExport{
		f:     fetcher{c: c, ctx: context.Background()},
		owner: owner, kind: kind, repo: repo,
		base:  "/repos/" + seg(owner) + "/" + seg(repo),
		props: props,
	}
	doc, err := e.build()
	if err != nil {
		return nil, nil, err
	}
	return render("repo", doc), e.uns, nil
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

// EmptyRepository is the unsupported line Repo reports for a repository with
// no commits; the export command skips such a repository (it cannot be
// adopted until it has a first commit).
const EmptyRepository = "empty repository: push a first commit before adopting"

// Empty reports whether owner/repo has no commits, as Repo decides it. A
// repository GitHub does not have is not empty; a rename, transfer or case
// variant is imports.LookupRepo's error.
func Empty(c *ghapi.Client, owner, repo string) (bool, error) {
	e := &repoExport{
		f:     fetcher{c: c, ctx: context.Background()},
		owner: owner, repo: repo,
		base: "/repos/" + seg(owner) + "/" + seg(repo),
	}
	r, found, err := imports.LookupRepo(e.f.ctx, c, owner, repo)
	if err != nil || !found {
		return false, err
	}
	return e.empty(r)
}

// empty reports whether the repository has no commits. A missing
// default_branch is empty. GitHub's size is in KB, so a tiny repository with
// commits reports 0; only then are the commits asked: HTTP 409 "Git
// Repository is empty" is empty, 200 is not, any other error is returned.
func (e *repoExport) empty(r map[string]any) (bool, error) {
	if db, _ := r["default_branch"].(string); db == "" {
		return true, nil
	}
	if size, _ := r["size"].(json.Number); size.String() != "0" {
		return false, nil
	}
	var commits []json.RawMessage
	err := e.f.get(e.base+"/commits?per_page=1", &commits)
	switch {
	case err == nil:
		return len(commits) == 0, nil
	case status(err, http.StatusConflict):
		return true, nil
	}
	return false, fmt.Errorf("export: checking %s/%s for commits: %w", e.owner, e.repo, err)
}

func (e *repoExport) build() (obj, error) {
	// imports.LookupRepo refuses a rename, a transfer and a case-variant name.
	r, found, err := imports.LookupRepo(e.f.ctx, e.f.c, e.owner, e.repo)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("export: repository %s/%s not found", e.owner, e.repo)
	}
	vis, _ := r["visibility"].(string)
	if vis != "private" && vis != "public" {
		return nil, fmt.Errorf("export: %s has visibility %q; the contract supports private and public only", e.repo, vis)
	}
	archived := r["archived"] == true
	empty, err := e.empty(r)
	if err != nil {
		return nil, err
	}
	if empty {
		e.report("%s", EmptyRepository)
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
	// fork is create-only too (in ignore_changes); export records the parent
	// the repository GET returns, sync off until the owner sets it. Not for
	// an archived repository, which is frozen (validate warns on it), and
	// only for a public one: validate refuses fork unless the effective
	// visibility is public, so a non-public fork's source is reported instead.
	if r["fork"] == true && !archived && vis != "public" {
		e.report("fork: the fork source of a non-public fork is not managed (fork applies to public repositories only)")
	}
	if r["fork"] == true && !archived && vis == "public" {
		parent, _ := r["parent"].(map[string]any)
		pOwner, _ := parent["owner"].(map[string]any)
		login, _ := pOwner["login"].(string)
		name, _ := parent["name"].(string)
		if login == "" || name == "" {
			return nil, fmt.Errorf("export: %s is a fork, but GET /repos/%s/%s returned no parent owner and name", e.repo, e.owner, e.repo)
		}
		fork := obj{}
		fork.set("owner", login)
		fork.set("repo", name)
		fork.set("sync", "off")
		doc.set("fork", fork)
	}
	doc.set("topics", stringList(r["topics"]))
	db, _ := r["default_branch"].(string)
	doc.set("default_branch", db)

	features := obj{}
	for _, k := range [][2]string{{"issues", "has_issues"}, {"wiki", "has_wiki"}, {"projects", "has_projects"}, {"discussions", "has_discussions"}} {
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

	sec, err := e.security(r, archived)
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

	if !archived {
		labels, err := e.labels()
		if err != nil {
			return nil, err
		}
		if len(labels) > 0 {
			doc.set("labels", labels)
		}
		comm, err := e.community(r, vis)
		if err != nil {
			return nil, err
		}
		if len(comm) > 0 {
			doc.set("community", comm)
		}
	}

	rg, err := e.runnerGroup()
	if err != nil {
		return nil, err
	}
	doc.set("runner_group", rg)

	cp, err := e.customProperties()
	if err != nil {
		return nil, err
	}
	if len(cp) > 0 {
		doc.set("custom_properties", cp)
	}

	if err := e.secretsAndHooks(); err != nil {
		return nil, err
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

// security reads the security section. An archived repository has no
// github_repository_vulnerability_alerts (provider v6.13.0 refuses to create
// one) and no github_repository_dependabot_security_updates (GitHub turns
// them off on archive, issue #41), so neither is read nor written for one.
func (e *repoExport) security(r map[string]any, archived bool) (obj, error) {
	sec := obj{}
	if !archived {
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
	}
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
	// An archived repository's are not managed at all (issue #47: GitHub
	// turns push protection off on archive and the module leaves
	// security_and_analysis out), so both are null and nothing is reported.
	if archived {
		sec.set("secret_scanning", nil)
		sec.set("secret_scanning_push_protection", nil)
		return sec, nil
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

func (e *repoExport) rulesets() (obj, error) {
	all, err := imports.Rulesets(e.f.ctx, e.f.c, e.owner, e.repo)
	if err != nil {
		return nil, err
	}
	out := obj{}
	for _, rs := range all {
		if rs.Skip {
			e.report("%s", rs.Unsupported)
			continue
		}
		out.set(rs.Name, e.ruleset(rs))
	}
	return out, nil
}

// ruleset maps one ruleset. A ruleset the contract cannot hold without
// losing a rule (a required_status_checks rule with no checks) arrives with
// Skip set from imports.Rulesets and is reported, not mapped.
func (e *repoExport) ruleset(rs imports.Ruleset) obj {
	o := obj{{"target", rs.Target}, {"enforcement", rs.Enforcement}}
	for k := range rs.Conditions {
		if k != "ref_name" {
			e.report("ruleset %s: condition %s is not modeled", rs.Name, k)
		}
	}
	include, exclude := rulesetRefs(rs)
	o.set("include", include)
	o.set("exclude", exclude)
	o.set("bypass", rulesetBypass(rs))
	rules, unmodeled := rulesetRules(rs, true)
	for _, u := range unmodeled {
		switch {
		case u.param == "":
			e.report("ruleset %s: rule %s is not modeled", rs.Name, u.rule)
		case u.count > 0:
			e.report("ruleset %s: %s %s: %d (not modeled)", rs.Name, u.rule, u.param, u.count)
		default:
			e.report("ruleset %s: %s %s is not modeled", rs.Name, u.rule, u.param)
		}
	}
	o.set("rules", rules)
	return o
}

// rulesetRefs is the ref_name condition's include and exclude, [] when
// unset.
func rulesetRefs(rs imports.Ruleset) (include, exclude []string) {
	var ref struct {
		Include []string `json:"include"`
		Exclude []string `json:"exclude"`
	}
	_ = json.Unmarshal(rs.Conditions["ref_name"], &ref)
	if ref.Include == nil {
		ref.Include = []string{}
	}
	if ref.Exclude == nil {
		ref.Exclude = []string{}
	}
	return ref.Include, ref.Exclude
}

// rulesetBypass is the bypass actors as GitHub lists them; an actor without
// an ID (OrganizationAdmin, DeployKey) has no actor_id.
func rulesetBypass(rs imports.Ruleset) []obj {
	bypass := []obj{}
	for _, b := range rs.BypassActors {
		a := obj{{"actor_type", b.ActorType}}
		if b.ActorID != nil {
			a.set("actor_id", *b.ActorID)
		}
		a.set("mode", b.BypassMode)
		bypass = append(bypass, a)
	}
	return bypass
}

// unmodeledRule is a part of a live ruleset the contract has no key for: a
// whole rule (param "") or one parameter of a modeled rule, with a count
// where the parameter is a list.
type unmodeledRule struct {
	rule, param string
	count       int
}

// rulesetRules maps a ruleset's rules to the contract's rules key, as the
// repository and organization modules send them, and lists the parts it
// cannot hold. fetchAndMerge: the contract has update_allows_fetch_and_merge
// (repository rulesets only).
func rulesetRules(rs imports.Ruleset, fetchAndMerge bool) (obj, []unmodeledRule) {
	var unmodeled []unmodeledRule
	flags := map[string]bool{}
	updateFetchAndMerge := false
	var pr, checks obj
	for _, rule := range rs.Rules {
		switch rule.Type {
		case "creation", "deletion", "non_fast_forward", "required_linear_history", "required_signatures":
			flags[rule.Type] = true
		case "update":
			flags[rule.Type] = true
			var p struct {
				FetchAndMerge bool `json:"update_allows_fetch_and_merge"`
			}
			_ = remarshal(rule.Parameters, &p)
			updateFetchAndMerge = p.FetchAndMerge
		case "pull_request":
			var p struct {
				Approvals      int  `json:"required_approving_review_count"`
				DismissStale   bool `json:"dismiss_stale_reviews_on_push"`
				CodeOwner      bool `json:"require_code_owner_review"`
				LastPush       bool `json:"require_last_push_approval"`
				ResolveThreads bool `json:"required_review_thread_resolution"`
				// Counted, never read: the contract has no reviewer rules.
				Reviewers []json.RawMessage `json:"required_reviewers"`
			}
			_ = remarshal(rule.Parameters, &p)
			if n := len(p.Reviewers); n > 0 {
				unmodeled = append(unmodeled, unmodeledRule{"pull_request", "required_reviewers", n})
			}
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
				unmodeled = append(unmodeled, unmodeledRule{"required_status_checks", "do_not_enforce_on_create", 0})
			}
			list := []obj{}
			for _, c := range p.RequiredStatuses {
				ch := obj{{"context", c.Context}}
				if c.IntegrationID != nil {
					ch.set("integration_id", *c.IntegrationID)
				}
				list = append(list, ch)
			}
			checks = obj{{"strict", p.Strict}, {"checks", list}}
		default:
			unmodeled = append(unmodeled, unmodeledRule{rule.Type, "", 0})
		}
	}
	rules := obj{}
	for _, k := range []string{"creation", "update", "deletion", "non_fast_forward", "required_linear_history", "required_signatures"} {
		rules.set(k, flags[k])
	}
	if fetchAndMerge && updateFetchAndMerge {
		rules.set("update_allows_fetch_and_merge", true)
	}
	if pr != nil {
		rules.set("pull_request", pr)
	}
	if checks != nil {
		rules.set("required_checks", checks)
	}
	return rules, unmodeled
}

func remarshal(m map[string]json.RawMessage, out any) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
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
	rules, err := imports.BranchProtections(e.f.ctx, e.f.c, e.owner, e.repo)
	if err != nil {
		return nil, err
	}
	out := obj{}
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
	keys, err := imports.DeployKeys(e.f.ctx, e.f.c, e.owner, e.repo)
	if err != nil {
		return nil, err
	}
	byTitle := map[string]obj{}
	for _, k := range keys {
		if k.Skip {
			e.report("%s", k.Unsupported)
			continue
		}
		byTitle[k.Title] = obj{{"key", k.Key}, {"read_only", k.ReadOnly}}
	}
	return sortedObj(byTitle, nil), nil
}

func (e *repoExport) variables() (obj, error) {
	vars, err := imports.Variables(e.f.ctx, e.f.c, e.owner, e.repo)
	if err != nil {
		return nil, err
	}
	vals := map[string]string{}
	for _, v := range vars {
		vals[v.Name] = v.Value
	}
	return sortedObj(vals, nil), nil
}

// labels is every live label under its name as GitHub returns it. The
// color is written as GitHub returns it as well, case included, without a
// leading '#': provider 6.13.0 compares colors exactly
// (resource_github_issue_labels.go), so changing the case would plan an
// update on adoption. An empty description is omitted. A repository with no
// label gets no labels key: labels stay unmanaged and adoption stays
// import-only.
func (e *repoExport) labels() (obj, error) {
	list, err := imports.Labels(e.f.ctx, e.f.c, e.owner, e.repo)
	if err != nil {
		return nil, err
	}
	byName := map[string]obj{}
	for _, l := range list {
		o := obj{{"color", strings.TrimPrefix(l.Color, "#")}}
		if l.Description != "" {
			o.set("description", l.Description)
		}
		byName[l.Name] = o
	}
	return sortedObj(byName, caseless), nil
}

// community is the API step's settings (internal/apistep) as GitHub
// reports them, in schema order. fork_pr_approval and pull_request_creation
// govern public repositories' outside contributors. For private
// vulnerability reporting the GitHub docs say only that owners and
// administrators of public repositories can allow it, and on 2026-11-29
// GET /repos/{owner}/{repo}/private-vulnerability-reporting answered 404
// Not Found for a private repository. Validate refuses all three on a
// repository whose effective visibility is not public (the third since
// v0.3.0; v0.2.x only warned), so a private
// repository reads only the code scanning default setup state. An endpoint
// that answers 403 or 404 (plan or token) is reported as unsupported and its
// key is not written; so is a value outside the contract's enum.
func (e *repoExport) community(r map[string]any, vis string) (obj, error) {
	o := obj{}
	read := func(key, path, field string, valid func(any) bool) error {
		var m map[string]any
		if err := e.f.get(path, &m); err != nil {
			if optional(err) {
				e.report("%s", unreadable("community."+key, err))
				return nil
			}
			return fmt.Errorf("export: community.%s: %w", key, err)
		}
		e.communityValue(&o, key, m[field], field, valid)
		return nil
	}
	oneOf := func(values []string) func(any) bool {
		return func(v any) bool { s, ok := v.(string); return ok && slices.Contains(values, s) }
	}
	if vis == "public" {
		if err := read(apistep.KeyForkPRApproval, e.base+"/actions/permissions/fork-pr-contributor-approval", "approval_policy", oneOf(apistep.ForkPRApprovalValues)); err != nil {
			return nil, err
		}
		if err := read(apistep.KeyPrivateVulnerabilityReporting, e.base+"/private-vulnerability-reporting", "enabled", func(v any) bool { _, ok := v.(bool); return ok }); err != nil {
			return nil, err
		}
		e.communityValue(&o, apistep.KeyPullRequestCreation, r["pull_request_creation_policy"], "pull_request_creation_policy", oneOf(apistep.PullRequestCreationValues))
	}
	if err := read(apistep.KeyCodeScanningDefaultSetup, e.base+"/code-scanning/default-setup", "state", oneOf(apistep.CodeScanningValues)); err != nil {
		return nil, err
	}
	return o, nil
}

// communityValue sets community.<key> to v, or reports why it cannot.
func (e *repoExport) communityValue(o *obj, key string, v any, field string, valid func(any) bool) {
	switch {
	case v == nil:
		e.report("community.%s: not returned for this token (%s)", key, field)
	case !valid(v):
		e.report("community.%s: live value of %s is outside the contract", key, field)
	default:
		o.set(key, v)
	}
}

func (e *repoExport) environments() (envs, patterns obj, err error) {
	list, err := imports.Environments(e.f.ctx, e.f.c, e.owner, e.repo)
	if err != nil {
		return nil, nil, err
	}
	envs, patterns = obj{}, obj{}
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
		if err := e.environmentCounts(en.Name); err != nil {
			return nil, nil, err
		}
		envs.set(en.Name, obj{{"wait_timer", wait}, {"branch_policy", en.BranchPolicy}})
		if en.BranchPolicy != "custom" {
			continue
		}
		var pats []string
		for _, p := range en.Policies {
			if p.Skip {
				e.report("%s", p.Unsupported)
				continue
			}
			pats = append(pats, p.Name)
		}
		if len(pats) == 0 {
			e.report("environment %s: custom branch policy without branch patterns cannot be expressed", en.Name)
			continue
		}
		sort.Strings(pats)
		patterns.set(en.Name, pats)
	}
	return envs, patterns, nil
}

// environmentCounts reports an environment's own secrets (count only;
// values are never read) and variables, neither of which is modeled.
func (e *repoExport) environmentCounts(env string) error {
	for _, k := range []struct{ what, note string }{
		{"secrets", "values are never read; not managed"},
		{"variables", "not managed"},
	} {
		n, err := e.f.count(e.base + "/environments/" + seg(env) + "/" + k.what)
		switch {
		case err == nil && n > 0:
			e.report("environment %s: %s: %d (%s)", env, k.what, n, k.note)
		case err != nil && optional(err):
			e.report("%s", unreadable("environment "+env+" "+k.what, err))
		case err != nil:
			return err
		}
	}
	return nil
}

// runnerGroup finds the org runner group with visibility selected that
// lists this repo: the org stack derives each such group's repositories
// from repos/*.yaml runner_group, so leaving it out would plan the repo's
// removal from the group. For the same reason a listing the token cannot
// read (403/404) is an error, never an unsupported line: a file without the
// group would remove the repo from it at the next org apply.
func (e *repoExport) runnerGroup() (any, error) {
	if e.kind != "org" {
		return nil, nil
	}
	hard := func(err error) error {
		return fmt.Errorf("runner_group: %w (the org stack derives each selected runner group's repositories from runner_group, so the export token must read the org's runner groups, which needs admin:org on a classic PAT or OAuth token, not just read:org, or the organization \"Self-hosted runners\" read permission on a fine-grained token or GitHub App)", err)
	}
	groups, err := wrapped[imports.RunnerGroup](e.f, "/orgs/"+seg(e.owner)+"/actions/runner-groups", "runner_groups")
	if err != nil {
		return nil, hard(err)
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
			return nil, hard(fmt.Errorf("runner group %s repositories: %w", g.Name, err))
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

// customProperties, opted in, writes the repository's values of
// organization-level custom properties: a multi_select as a list, any other
// type as one string. Not opted in (or kind user) it reads nothing. The
// values are read first (GET .../properties/values needs only Metadata
// read); the org's definitions (the organization "Custom properties"
// permission) only when there is a value. A value equal to the property's
// default_value is left out: the repo plan accepts a live value that is
// only the default (repoPropertyClears), and how GitHub reports a value
// the repository never set is not verified live. An enterprise-level
// property's value is reported, not written (its definition is not
// managed). A token that cannot read the values or the definitions
// (403/404) fails the export, naming the repository and the permission:
// opted in, values are authoritative, and an export that wrote none would
// make the next repo plan clear every live value the YAML does not set.
func (e *repoExport) customProperties() (obj, error) {
	if e.kind != "org" || !e.props {
		return nil, nil
	}
	hard := func(what, perm string, err error) error {
		return fmt.Errorf("export: %s/%s: %s (the config repo has opted in to custom properties, org/custom-properties.yaml exists, so the export must read them, or the next plan would clear every live value; the token needs %s)",
			e.owner, e.repo, unreadable(what, err), perm)
	}
	vals, err := imports.CustomPropertyValues(e.f.ctx, e.f.c, e.owner, e.repo)
	if err != nil {
		if optional(err) {
			return nil, hard("custom_properties", `the repository "Custom properties" read or Metadata read permission on a fine-grained token or GitHub App`, err)
		}
		return nil, err
	}
	if len(vals) == 0 {
		return nil, nil
	}
	defs, _, err := imports.OrgCustomProperties(e.f.ctx, e.f.c, e.owner)
	if err != nil {
		if optional(err) {
			return nil, hard("custom_properties (org definitions)", `the organization "Custom properties" read permission on a fine-grained token or GitHub App`, err)
		}
		return nil, err
	}
	byName := map[string]imports.CustomPropertyDef{}
	for _, d := range defs {
		byName[d.Name] = d
	}
	out := obj{}
	for _, name := range slices.Sorted(maps.Keys(vals)) {
		v := vals[name]
		d, ok := byName[name]
		if !ok {
			e.report("custom property %s: enterprise-level; its value is not managed", name)
			continue
		}
		if d.ValueType == "multi_select" {
			out.set(name, v)
			continue
		}
		if len(v) != 1 {
			return nil, fmt.Errorf("export: custom property %s: %d values for a %s property", name, len(v), d.ValueType)
		}
		if d.DefaultValue != nil && v[0] == *d.DefaultValue {
			continue
		}
		out.set(name, v[0])
	}
	return out, nil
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
