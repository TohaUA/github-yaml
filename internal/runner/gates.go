package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/TohaUA/github-yaml/internal/apistep"
	"github.com/TohaUA/github-yaml/internal/repofile"
)

// unmanagedAddresses pairs each keyed section of the roots' `unmanaged`
// output with its resource address prefix (the import blocks in
// terraform/root/*/imports.blocks.hcl). A section name may be in both roots
// (rulesets): unmanagedAddress picks the one of the stack's module.
var unmanagedAddresses = [][2]string{
	{"rulesets", "module.repository.github_repository_ruleset.this"},
	{"branch_protections", "module.repository.github_branch_protection.this"},
	{"deploy_keys", "module.repository.github_repository_deploy_key.this"},
	{"variables", "module.repository.github_actions_variable.this"},
	{"environments", "module.repository.github_repository_environment.this"},
	{"deployment_policies", "module.repository.github_repository_environment_deployment_policy.this"},
	{"memberships", "module.organization.github_membership.this"},
	{"teams", "module.organization.github_team.this"},
	{"runner_groups", "module.organization.github_actions_runner_group.this"},
	{"custom_properties", "module.organization.github_organization_custom_properties.this"},
	{"rulesets", "module.organization.github_organization_ruleset.this"},
}

// unmanagedAddress is section's address prefix in a stack of kind (org or
// repo): the entry under module.organization or module.repository.
func unmanagedAddress(kind, section string) (string, bool) {
	module := "module.repository."
	if kind == "org" {
		module = "module.organization."
	}
	for _, p := range unmanagedAddresses {
		if p[0] == section && strings.HasPrefix(p[1], module) {
			return p[1], true
		}
	}
	return "", false
}

// splitEntry splits `<section>[<key>]`.
func splitEntry(e string) (section, key string, ok bool) {
	i := strings.Index(e, "[")
	if i < 0 || !strings.HasSuffix(e, "]") {
		return "", "", false
	}
	return e[:i], e[i+1 : len(e)-1], true
}

// Unmanaged reads the root's `unmanaged` output from `tofu show -json`
// (planned_values.outputs.unmanaged.value) and removes every entry whose
// address the plan deletes: an object in state that the YAML dropped is
// managed, its delete is the change. Org keys compare case-insensitively (the
// org root imports them so), repo keys exactly. A missing output is an
// error, never an empty list: the root that publishes it is the only source.
func Unmanaged(showJSON []byte, s Stack) ([]string, error) {
	var p struct {
		ResourceChanges []resourceChange `json:"resource_changes"`
		PlannedValues   struct {
			Outputs map[string]struct {
				Value json.RawMessage `json:"value"`
			} `json:"outputs"`
		} `json:"planned_values"`
	}
	if err := json.Unmarshal(showJSON, &p); err != nil {
		return nil, fmt.Errorf("tofu show -json: %w", err)
	}
	out, ok := p.PlannedValues.Outputs["unmanaged"]
	if !ok {
		return nil, errors.New(`tofu show -json: the plan has no output "unmanaged" (the engine roots publish it; is the extracted engine tree stale?)`)
	}
	var entries []string
	if err := json.Unmarshal(out.Value, &entries); err != nil || entries == nil {
		return nil, fmt.Errorf(`tofu show -json: output "unmanaged" is not a list of strings: %s`, out.Value)
	}
	fold := s.Kind == "org"
	deleted := func(section, key string) bool {
		base, ok := unmanagedAddress(s.Kind, section)
		if !ok {
			return false
		}
		for _, rc := range p.ResourceChanges {
			if !slices.Contains(rc.Change.Actions, "delete") {
				continue
			}
			inner, ok := strings.CutPrefix(rc.Address, base+"[")
			if !ok || !strings.HasSuffix(inner, "]") {
				continue
			}
			var k string
			if json.Unmarshal([]byte(inner[:len(inner)-1]), &k) != nil {
				continue
			}
			if k == key || (fold && strings.EqualFold(k, key)) {
				return true
			}
		}
		return false
	}
	res := []string{}
	for _, e := range entries {
		if section, key, ok := splitEntry(e); ok && deleted(section, key) {
			continue
		}
		res = append(res, e)
	}
	sort.Strings(res)
	return res, nil
}

// orgUnlisted fails the org stack for a live member, team, runner group,
// custom property definition or org ruleset that is in neither the YAML nor
// the state: what Unmanaged keeps after the planned deletes. Members are
// authoritative, and a team or group left out would be orphaned, so the
// stack fails with or without --require. Custom properties are listed by
// the root only while org/custom-properties.yaml exists (terraform/root/org
// imports.tf), and enterprise-level definitions never (internal/imports
// OrgCustomProperties). Org rulesets likewise only while org/rulesets.yaml
// exists, and push rulesets never (internal/imports OrgRulesets).
func orgUnlisted(unmanaged []string) error {
	type section struct{ key, what, file string }
	var parts []string
	for _, sec := range []section{
		{"memberships", "members", "members.yaml"},
		{"teams", "teams", "teams.yaml"},
		{"runner_groups", "runner groups", "runner-groups.yaml"},
		{"custom_properties", "custom properties", "custom-properties.yaml"},
		{"rulesets", "org rulesets", "rulesets.yaml"},
	} {
		var keys []string
		for _, e := range unmanaged {
			if s, k, ok := splitEntry(e); ok && s == sec.key {
				keys = append(keys, k)
			}
		}
		if len(keys) > 0 {
			parts = append(parts, fmt.Sprintf("live %s not in org/%s and not managed in state: %s (%s are authoritative: add them to %s)",
				sec.what, sec.file, strings.Join(sorted(keys), ", "), sec.what, sec.file))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return errors.New(strings.Join(parts, "; "))
}

// caseKeyedFiles are the org module's resources keyed by a YAML key that
// GitHub compares case-insensitively, with the file that holds the key.
var caseKeyedFiles = map[string]string{
	"module.organization.github_membership.this":           "members.yaml",
	"module.organization.github_team.this":                 "teams.yaml",
	"module.organization.github_team_members.this":         "teams.yaml",
	"module.organization.github_actions_runner_group.this": "runner-groups.yaml",
	// GitHub compares custom property names case-insensitively (verified
	// against the GitHub REST API on 2026-12-05); a case-only rename would
	// also delete the definition, clearing its values on every repository.
	"module.organization.github_organization_custom_properties.this": "custom-properties.yaml",
}

// caseOnlyRekeys fails an org plan that deletes an instance of a
// caseKeyedFiles resource while it plans another instance of the same
// resource whose key differs only in case: a YAML key whose spelling
// changed in case alone. The module keys instances by the YAML spelling
// (state addresses stay as they are), so the plan would revoke the
// membership, delete the team or its members, or the runner group, then
// create or import it again under the new key.
func caseOnlyRekeys(p planJSON) error {
	type inst struct{ base, key string }
	var deleted, other []inst
	for _, rc := range p.ResourceChanges {
		i := strings.LastIndex(rc.Address, "[")
		if i < 0 || !strings.HasSuffix(rc.Address, "]") {
			continue
		}
		base := rc.Address[:i]
		if _, ok := caseKeyedFiles[base]; !ok {
			continue
		}
		var key string
		if json.Unmarshal([]byte(rc.Address[i+1:len(rc.Address)-1]), &key) != nil {
			continue
		}
		if slices.Contains(rc.Change.Actions, "delete") && !slices.Contains(rc.Change.Actions, "create") {
			deleted = append(deleted, inst{base, key})
		} else {
			other = append(other, inst{base, key})
		}
	}
	var parts []string
	for _, d := range deleted {
		for _, o := range other {
			if o.base == d.base && o.key != d.key && strings.EqualFold(o.key, d.key) {
				parts = append(parts, fmt.Sprintf("org/%s changes the case of %s to %s only: the plan would delete %s[%q] and create it again; keep the spelling %s",
					caseKeyedFiles[d.base], d.key, o.key, d.base, d.key, d.key))
			}
		}
	}
	if len(parts) == 0 {
		return nil
	}
	sort.Strings(parts)
	return errors.New(strings.Join(parts, "; "))
}

// orgActionsAddress is the org module's Actions permissions resource.
const orgActionsAddress = "module.organization.github_actions_organization_permissions.this"

// orgActionsSelectedSwitch fails an org plan that creates or updates the
// Actions permissions on enabled_repositories selected without a repository
// list GitHub already holds: a switch to selected from another value, or
// selected whose enabled_repositories_config is empty. The module does not
// model the list (ignore_changes), and provider v6.13.0's update PUTs
// enabled_repositories selected first, then fails asking for
// enabled_repositories_config, leaving GitHub on selected with whatever list
// it holds (maybe none: Actions off in every repository). An org already on
// selected with repositories (adopted) is not refused.
func orgActionsSelectedSwitch(p planJSON) error {
	for _, rc := range p.ResourceChanges {
		if rc.Address != orgActionsAddress {
			continue
		}
		if !slices.Contains(rc.Change.Actions, "create") && !slices.Contains(rc.Change.Actions, "update") {
			continue
		}
		if rc.Change.After["enabled_repositories"] != "selected" {
			continue
		}
		if rc.Change.Before["enabled_repositories"] == "selected" && hasRepositoryIDs(rc.Change.After["enabled_repositories_config"]) {
			continue
		}
		return errors.New("org/org.yaml actions.enabled_repositories: switching org Actions to selected repositories is not supported from YAML; set it in GitHub, then re-export")
	}
	return nil
}

// hasRepositoryIDs reports an enabled_repositories_config value (a list of
// blocks) with at least one repository_ids entry.
func hasRepositoryIDs(v any) bool {
	blocks, _ := v.([]any)
	for _, b := range blocks {
		m, _ := b.(map[string]any)
		if ids, _ := m["repository_ids"].([]any); len(ids) > 0 {
			return true
		}
	}
	return false
}

// GateError is a --require gate that failed: Failed names the stacks (and
// "token" for the token gate) in plan order. It maps to exit 1.
type GateError struct {
	Require string
	Failed  []string
}

func (e *GateError) Error() string {
	return fmt.Sprintf("gate %s failed: %s", e.Require, strings.Join(e.Failed, ", "))
}

// stackGateError is one stack's failed gate: its text is the stack's summary
// line after `<stack>: error: `.
type stackGateError struct{ require, reason string }

func (e *stackGateError) Error() string {
	return fmt.Sprintf("gate %s failed: %s", e.require, e.reason)
}

// countExceptRepoCreate counts list without the repository's own create (or
// replace) when CreatesRepo already reports it, so one create is not counted
// twice in a gate's reason.
func countExceptRepoCreate(res Result, list []string) int {
	n := 0
	for _, c := range list {
		if res.CreatesRepo && (c == repositoryAddress+" (create)" || c == repositoryAddress+" (replace)") {
			continue
		}
		n++
	}
	return n
}

// CheckRequire decides gate req for one stack's result. reason joins the
// failed parts with "; " in a fixed order:
//
//   - adopt-clean: CREATES REPOSITORY; live-not-in-yaml=<n>; not adopt-clean
//     (<n> offending); <n> api changes;
//   - no-changes: CREATES REPOSITORY; live-not-in-yaml=<n>; <n> resource
//     changes (resource_changes only, so an outputs-only plan passes); <n>
//     api changes (the API step's planned writes, APIChanges);
//   - creates-repo: no repository create; imports <n>; deletes <n>;
//     live-not-in-yaml=<n>.
//
// The repository's own create, reported as CREATES REPOSITORY, is not counted
// again among the offending or changed resources.
func CheckRequire(req string, res Result) (ok bool, reason string) {
	var parts []string
	unmanaged := func() {
		if len(res.Unmanaged) > 0 {
			parts = append(parts, fmt.Sprintf("live-not-in-yaml=%d", len(res.Unmanaged)))
		}
	}
	switch req {
	case "":
		return true, ""
	case RequireAdoptClean:
		if res.CreatesRepo {
			parts = append(parts, "CREATES REPOSITORY")
		}
		unmanaged()
		if n := countExceptRepoCreate(res, res.Offending); !res.AdoptClean && n > 0 {
			parts = append(parts, fmt.Sprintf("not adopt-clean (%d offending)", n))
		}
		apiChanges(res, &parts)
	case RequireNoChanges:
		if res.CreatesRepo {
			parts = append(parts, "CREATES REPOSITORY")
		}
		unmanaged()
		if n := countExceptRepoCreate(res, res.Changes); n > 0 {
			parts = append(parts, fmt.Sprintf("%d resource changes", n))
		}
		apiChanges(res, &parts)
	case RequireCreatesRepo:
		if !res.CreatesRepo {
			parts = append(parts, "no repository create")
		}
		var imports, deletes int
		for _, c := range res.Changes {
			switch {
			case strings.HasSuffix(c, " (import)"):
				imports++
			case strings.HasSuffix(c, " (delete)"), strings.HasSuffix(c, " (replace)") && !strings.HasPrefix(c, repositoryAddress+" "):
				deletes++
			}
		}
		if imports > 0 {
			parts = append(parts, fmt.Sprintf("imports %d", imports))
		}
		if deletes > 0 {
			parts = append(parts, fmt.Sprintf("deletes %d", deletes))
		}
		unmanaged()
	default:
		return false, fmt.Sprintf("unknown gate %q", req)
	}
	return len(parts) == 0, strings.Join(parts, "; ")
}

// apiChanges adds the API step's change count to a gate's failed parts.
func apiChanges(res Result, parts *[]string) {
	if n := len(res.APIChanges); n > 0 {
		*parts = append(*parts, fmt.Sprintf("%d api changes", n))
	}
}

// tokenGateWithin is how close an expiry fails --require no-changes.
const tokenGateWithin = 14 * 24 * time.Hour

// expiryGate is the expiry gate of a no-changes run: it fails, with the
// expiry date, when the GitHub token expires within tokenGateWithin. Other
// gates, and a token without an expiry header, pass.
func expiryGate(req string, exp time.Time, known bool) (date string, failed bool) {
	if req != RequireNoChanges || !known || exp.Sub(now()) >= tokenGateWithin {
		return "", false
	}
	return exp.UTC().Format("2006-01-02"), true
}

// logExpiryGate prints the expiry gate's own Stderr line (no prefix).
func logExpiryGate(date string) {
	fmt.Fprintf(stdWriter{err: true}, "token expires %s; rotate it (README %q)\n", date, "PAT rotation")
}

// logStackGate prints a stack's failed gate on Stderr.
func logStackGate(s Stack, ge *stackGateError) {
	fmt.Fprintf(stdWriter{err: true}, "%s: %s\n", StackName(s), ge.Error())
}

// repositoryDestroyed fails a plan that deletes a github_repository, alone
// or as half of a replace (either order), in any stack. The repository
// module sets archive_on_destroy (terraform/modules/repository/main.tf), and
// provider v6.13.0's delete then archives the repository instead
// (resource_github_repository.go resourceGithubRepositoryDelete): a replace
// archives the existing repository, then fails to create one under the taken
// name, and a plain delete archives it behind the YAML's back. A plain
// delete cannot come from the YAML (the repo root always declares the
// resource), so it is a stale tree or a bug; it is refused all the same.
// The refusal names the repository and why the plan replaces it: the
// top-level attributes of change.replace_paths (fork, source_owner and
// source_repo force a new resource in v6.13.0's CustomizeDiff; the module
// lists them in ignore_changes, so a YAML edit alone does not plan that), a
// tainted instance, or the plan's action_reason. It is one line without quote
// characters, so --log summary prints all of it.
func repositoryDestroyed(p planJSON, owner string, s Stack) error {
	yaml := "the YAML"
	if s.Kind == "repo" {
		yaml = StackName(s) + ".yaml"
	}
	const retire = "; to retire a repository set archived: true; re-creating or deleting a repository is a manual owner action outside github-yaml"
	var parts []string
	for _, rc := range p.ResourceChanges {
		if rc.Mode == "data" || rc.Type != "github_repository" || !slices.Contains(rc.Change.Actions, "delete") {
			continue
		}
		name, _ := rc.Change.Before["name"].(string)
		if name == "" {
			name = rc.Address
		}
		repo := owner + "/" + name
		reason := ""
		if rc.ActionReason != "" {
			reason = " (action_reason " + rc.ActionReason + ")"
		}
		if !slices.Contains(rc.Change.Actions, "create") {
			parts = append(parts, fmt.Sprintf("the plan would delete repository %s%s; github-yaml never deletes a repository; with archive_on_destroy the delete archives it. Change %s back%s",
				repo, reason, yaml, retire))
			continue
		}
		var attrs []string
		for _, path := range rc.Change.ReplacePaths {
			if len(path) == 0 {
				continue
			}
			if a, ok := path[0].(string); ok && !slices.Contains(attrs, a) {
				attrs = append(attrs, a)
			}
		}
		const replace = "the plan would replace repository %s (delete, then create)"
		archives := fmt.Sprintf("with archive_on_destroy the delete archives %s and the create then fails on the taken name", repo)
		switch {
		case len(attrs) > 0:
			parts = append(parts, fmt.Sprintf(replace+" because %s cannot change in place; %s. Change %s back%s",
				repo, strings.Join(attrs, ", "), archives, yaml, retire))
		case rc.ActionReason == "replace_because_tainted":
			parts = append(parts, fmt.Sprintf(replace+" because the state marks it tainted (a create that failed part-way, or a manual taint); %s; "+
				"if GitHub has the repository (a create that failed part-way; check as the owner, since a token outside its selection gets 404), "+
				"add it to the selection of every fine-grained PAT that reads or writes it, then run github-yaml untaint --repo %s; "+
				"if GitHub does not have it, run github-yaml forget --repo %s --reason other --tainted-no-id",
				repo, archives, s.Repo, s.Repo))
		default:
			parts = append(parts, fmt.Sprintf(replace+"; the plan names no forcing attribute%s; %s. Change %s back%s",
				repo, reason, archives, yaml, retire))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return errors.New(strings.Join(parts, "; "))
}

// repoPropertyClears returns the live custom property values of a repo
// stack's repository that the API step clears (apistep.Diff
// ClearProperties), sorted by name: values of a property
// org/custom-properties.yaml defines that neither the repo file nor
// defaults.yaml sets and that the stack's state does not hold. Custom
// property values are authoritative and git is the source of truth; the
// root keeps only the names the effective config lists, so OpenTofu would
// leave such a value on GitHub unseen. A value the state holds is not
// cleared here: the YAML dropped it (removed from the repo file, nulled over
// defaults.yaml, or left behind by archiving), and the plan deletes it,
// which is unsafe(delete).
//
// GitHub cannot clear the value of a required property (it falls back to
// the default). A required property's live value equal to its default_value
// is accepted (whether GitHub reports a value the repository never set, the
// default, here is not verified live); any other fails the stack before
// tofu runs, naming the value to set in YAML. Whether a property is
// required is read from org/custom-properties.yaml, not from GitHub.
//
// live is the values resolveImports read (nil when the config repo has not
// opted in, or the repository does not exist): no second request. Only
// properties the file defines are considered: an enterprise-level
// property's value is not managed. A live name is matched to the file's
// names case-insensitively, as GitHub matches property names (verified
// against the GitHub REST API on 2026-12-05), so a value reported under
// another spelling of a defined property is not taken for an
// enterprise-level one; it is cleared under the name GitHub reported.
func (e *engine) repoPropertyClears(s Stack, live map[string][]string, st *tfState) ([]apistep.PropertyClear, error) {
	if len(live) == 0 {
		return nil, nil
	}
	defs, present, err := repofile.CustomProperties(e.dir)
	if err != nil || !present {
		return nil, err
	}
	keys, err := repofile.KeyedKeys(e.dir, s.Repo)
	if err != nil {
		return nil, err
	}
	inState := map[string]bool{}
	if st != nil {
		for _, r := range st.Resources {
			if r.Mode != "managed" || r.Module != "module.repository" || r.Type != "github_repository_custom_property" || r.Name != "this" {
				continue
			}
			for _, in := range r.Instances {
				if k, ok := in.IndexKey.(string); ok {
					inState[k] = true
				}
			}
		}
	}
	defLC := map[string]repofile.CustomProperty{}
	for n, d := range defs {
		defLC[strings.ToLower(n)] = d
	}
	var clears []apistep.PropertyClear
	var required []string
	for _, name := range slices.Sorted(maps.Keys(live)) {
		d, defined := defLC[strings.ToLower(name)]
		if !defined || inState[name] || slices.Contains(keys["custom_properties"], name) {
			continue
		}
		v := live[name]
		if d.DefaultValue != nil && len(v) == 1 && v[0] == *d.DefaultValue {
			continue
		}
		if !d.Required {
			clears = append(clears, apistep.PropertyClear{Name: name, Live: v})
			continue
		}
		val := v[0]
		if d.ValueType == "multi_select" || len(v) != 1 {
			val = "[" + strings.Join(v, ", ") + "]"
		}
		required = append(required, name+"="+val)
	}
	if len(required) > 0 {
		return nil, fmt.Errorf("repos/%s: live values of required custom properties not in the repo file or defaults.yaml: %s (GitHub cannot clear the value of a required property: set it in repos/%s.yaml or defaults.yaml)",
			s.Repo, strings.Join(required, ", "), s.Repo)
	}
	return clears, nil
}
