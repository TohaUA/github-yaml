package validate

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/TohaUA/github-yaml/internal/config"
	"github.com/TohaUA/github-yaml/internal/dependabot"
	"github.com/TohaUA/github-yaml/internal/repofile"
	"gopkg.in/yaml.v3"
)

// Semantic reports the rules a schema cannot express, over every
// repos/*.yaml read through repofile.Effective (defaults.yaml layered in):
//
//   - an effective visibility outside opts.Scope (repos.visibility) is an
//     error: private in a public config repo, public in a private one. Scope
//     all, or none given, allows both.
//
//   - two effective label names that differ only in case are an error
//     (repofile.Labels): GitHub treats label names case-insensitively.
//
//   - an archived repo file that sets labels is a warning: the root ignores
//     them (an archived repository is frozen).
//
//   - community (repofile.Community, effective): interaction_limit is
//     reserved and an error ("not supported yet"); fork_pr_approval and
//     pull_request_creation on a repository whose effective visibility is not
//     public are errors (they govern public repositories' outside
//     contributors); an archived repo file that sets community is a warning
//     (the engine ignores it).
//
//   - fork (repofile.CreateSources, effective): with template is an error
//     (both are create-only sources of the content); with an effective
//     visibility other than public is an error (a fork of a public
//     repository is public); in an archived repo file it is a warning (fork
//     is create-only and an archived repository is frozen).
//
//   - archived, fork and template are per repository: a value in
//     defaults.yaml other than null (or archived: false) is an error (the
//     root reads archived from the repo file only, so a defaults archived:
//     true archived every repository while defaults.yaml still applied).
//
//   - an archived repo file that sets security.vulnerability_alerts or
//     security.dependabot_security_updates is a warning: an archived
//     repository has no github_repository_vulnerability_alerts and no
//     github_repository_dependabot_security_updates (the module's counts
//     are 0; GitHub turns security updates off on archive, issue #41).
//
//   - an archived repo file that sets security.secret_scanning or
//     security.secret_scanning_push_protection is a warning per key: the
//     module leaves security_and_analysis out for an archived repository
//     (GitHub turns push protection off on archive, issue #47).
//
//   - the repository module's cross-field validations (moduleRuleProblems,
//     on repofile.Merged) are errors, so a file that passes validate does
//     not fail at plan.
//
//   - for an org config with org/teams.yaml, an effective access.teams key
//     (repofile.Merged) that teams.yaml does not list, ignoring case, is an
//     error: teams.yaml is authoritative, and the org stack applies before
//     the repo stacks, so the repo apply would fail on the missing team.
//
//   - custom_properties (repofile.Merged, against org/custom-properties.yaml):
//     a select value outside the property's allowed_values and a scalar for
//     a multi_select property are errors (customPropertyProblems). For a
//     kind user config repo, custom_properties in defaults.yaml and the file
//     org/custom-properties.yaml are errors (custom properties are org-only).
//
//   - org/rulesets.yaml (orgRulesetProblems): refused for a kind user config
//     repo; repositories takes exactly one of properties or names; a property
//     condition needs org/custom-properties.yaml and names only properties it
//     defines, once per include or exclude list, spelled exactly as it spells them, with values a select or
//     true_false property allows; required_checks needs a check.
//
//   - org/org.yaml oidc (oidcProblems): refused for a kind user config repo;
//     every custom_properties name is defined in org/custom-properties.yaml
//     (which must exist), spelled exactly as it spells it, and listed once
//     (ignoring case); a subject claim key is listed once, and a
//     repo_property_<name> key names a property custom_properties lists.
//
//   - dependabot/<n>.yaml (dependabotProblems) needs repos/<n>.yaml, matched
//     exactly: a name that differs only in case is an error naming the
//     repository file, and no match at all is an orphan error. A dependabot
//     that is not a directory, and dependabot/.yaml, are errors.
//
//   - a repository configured both in dependabot/<n>.yaml and in
//     dependabot-policy.yaml repositories.<n> is one error, on the override
//     file, whether or not repos/<n>.yaml selects an ecosystem.
//
//   - a non-empty dependabot-policy.yaml repositories is a warning: it is
//     deprecated since v0.8.0 in favour of dependabot/<n>.yaml.
//
// A file Effective cannot read is skipped; the schema check reports it.
//
// Two repos/ file names equal ignoring case (a case-sensitive filesystem)
// are an error on the later one (CaseCollisions).
func Semantic(dir string, opts Options) []Problem {
	probs := defaultsProblems(dir)
	kind := ownerKind(dir)
	probs = append(probs, userCustomPropertyProblems(dir, kind)...)
	probs = append(probs, orgRulesetProblems(dir, kind)...)
	probs = append(probs, oidcProblems(dir, kind)...)
	probs = append(probs, dependabotProblems(dir)...)
	entries, err := os.ReadDir(filepath.Join(dir, "repos"))
	if err != nil {
		return probs
	}
	var repos []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() {
			repos = append(repos, n)
		}
	}
	sort.Strings(repos)
	for _, c := range CaseCollisions(repos) {
		probs = append(probs, Problem{File: "repos/" + c[1] + ".yaml",
			Message: fmt.Sprintf("file name equals repos/%s.yaml ignoring case; GitHub repository names are case-insensitive, so both files name one repository", c[0])})
	}
	teams, teamsManaged := orgTeams(dir, kind)
	defs := customPropertyDefs(dir)
	for _, r := range repos {
		m, err := repofile.Effective(dir, r)
		if err != nil {
			continue
		}
		file := "repos/" + r + ".yaml"
		if !InScope(opts.Scope, m.Visibility) {
			probs = append(probs, Problem{File: file, Path: "/visibility",
				Message: fmt.Sprintf("effective visibility %s is outside this config repo's scope (repos.visibility: %s)", m.Visibility, opts.Scope)})
		}
		// Both places, and a dependabot that is not a directory, are
		// reported once, by dependabotProblems.
		if _, err := repofile.Dependabot(dir, r); err != nil && !errors.Is(err, dependabot.ErrBothPlaces) && !errors.Is(err, dependabot.ErrNotDir) {
			probs = append(probs, Problem{File: file, Path: "/dependabot", Message: err.Error()})
		}
		probs = append(probs, communityProblems(dir, r, file, m.Visibility)...)
		probs = append(probs, forkProblems(dir, r, file, m)...)
		probs = append(probs, moduleRuleProblems(dir, r, file, kind)...)
		if teamsManaged {
			probs = append(probs, accessTeamProblems(dir, r, file, teams)...)
		}
		if kind == "org" {
			probs = append(probs, customPropertyProblems(dir, r, file, defs)...)
		}
		if m.Archived {
			alerts, updates, scanning := archivedSecuritySet(dir, r)
			if alerts {
				probs = append(probs, Problem{File: file, Path: "/security/vulnerability_alerts", Warning: true,
					Message: "ignored: an archived repository's Dependabot alerts are not managed"})
			}
			if updates {
				probs = append(probs, Problem{File: file, Path: "/security/dependabot_security_updates", Warning: true,
					Message: "ignored: an archived repository's Dependabot security updates are not managed"})
			}
			for _, k := range scanning {
				probs = append(probs, Problem{File: file, Path: "/security/" + k, Warning: true,
					Message: "ignored: an archived repository's secret scanning settings are not managed"})
			}
		}
		names, _, ignored, err := repofile.Labels(dir, r)
		if err != nil {
			continue
		}
		if ignored {
			probs = append(probs, Problem{File: file, Path: "/labels", Warning: true,
				Message: "labels are ignored for an archived repository"})
		}
		if a, b, ok := caseClash(names); ok {
			probs = append(probs, Problem{File: file, Path: "/labels",
				Message: fmt.Sprintf("label names %s and %s differ only in case (GitHub treats label names case-insensitively); set the other spelling to null", a, b)})
		}
	}
	return probs
}

// repoOnlyKeys are the repo schema keys defaults.yaml must not set.
var repoOnlyKeys = []string{"archived", "fork", "template", "dependabot"}

// defaultsProblems is Semantic's defaults.yaml rule. archived: false and
// null change nothing, so they pass. An unreadable file is skipped.
func defaultsProblems(dir string) []Problem {
	b, err := os.ReadFile(filepath.Join(dir, "defaults.yaml"))
	if err != nil {
		return nil
	}
	var d map[string]any
	if yaml.Unmarshal(b, &d) != nil {
		return nil
	}
	var probs []Problem
	for _, k := range repoOnlyKeys {
		if v := d[k]; v != nil && v != false {
			probs = append(probs, Problem{File: "defaults.yaml", Path: "/" + k,
				Message: k + " is per repository and not allowed in defaults.yaml; set it in repos/<repo>.yaml"})
		}
	}
	return probs
}

// publicOnlyCommunity are the community keys that apply to public
// repositories only. fork_pr_approval and pull_request_creation govern
// public repositories' outside contributors. For private vulnerability
// reporting the GitHub docs say only that owners and administrators of
// public repositories can allow it; on 2026-11-29 GET
// /repos/{owner}/{repo}/private-vulnerability-reporting answered 404 Not
// Found for a private repository.
var publicOnlyCommunity = []string{"fork_pr_approval", "private_vulnerability_reporting", "pull_request_creation"}

// communityProblems is Semantic's community rules for one repo file.
func communityProblems(dir, repo, file, visibility string) []Problem {
	var probs []Problem
	if ignored, err := repofile.CommunityIgnored(dir, repo); err == nil && ignored {
		probs = append(probs, Problem{File: file, Path: "/community", Warning: true,
			Message: "community is ignored for an archived repository"})
	}
	c, ok, err := repofile.Community(dir, repo)
	if err != nil || !ok {
		return probs
	}
	if _, set := c["interaction_limit"]; set {
		probs = append(probs, Problem{File: file, Path: "/community/interaction_limit",
			Message: "community.interaction_limit is not supported yet (reserved)"})
	}
	if visibility != "public" {
		for _, k := range publicOnlyCommunity {
			if _, set := c[k]; set {
				// private_vulnerability_reporting was a warning in v0.2.x and
				// is an error since v0.3.0, like the other public-only keys.
				msg := fmt.Sprintf("community.%s applies to public repositories only; this repository's effective visibility is %s (set it to null here to opt out of defaults.yaml)", k, visibility)
				probs = append(probs, Problem{File: file, Path: "/community/" + k, Message: msg})
			}
		}
	}
	return probs
}

// forkProblems is Semantic's fork rules for one repo file.
func forkProblems(dir, repo, file string, m repofile.Meta) []Problem {
	fork, template, err := repofile.CreateSources(dir, repo)
	if err != nil || !fork {
		return nil
	}
	var probs []Problem
	if template {
		probs = append(probs, Problem{File: file, Path: "/fork",
			Message: "fork and template are both create-only sources of a repository's content; set only one"})
	}
	if m.Visibility != "public" {
		probs = append(probs, Problem{File: file, Path: "/fork",
			Message: fmt.Sprintf("a fork of a public repository is public; this repository's effective visibility is %s", m.Visibility)})
	}
	if m.Archived {
		probs = append(probs, Problem{File: file, Path: "/fork", Warning: true,
			Message: "fork is create-only and has no effect on an archived repository"})
	}
	return probs
}

// orgTeams returns the team slugs of dir/org/teams.yaml for an org config;
// managed is false for a user config and when the file is absent (teams are
// then unmanaged) or does not parse (the schema check reports it).
func orgTeams(dir, kind string) (slugs []string, managed bool) {
	if kind != "org" {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(dir, "org", "teams.yaml"))
	if err != nil {
		return nil, false
	}
	var t map[string]any
	if yaml.Unmarshal(b, &t) != nil {
		return nil, false
	}
	return sortedKeys(t), true
}

// accessTeamProblems is Semantic's org/teams.yaml rule for one repo file: an
// effective access.teams key (repofile.Merged, so an archived repository
// ignores defaults.yaml) that teams lists under no spelling is an error.
// teams.yaml is authoritative, so the team would not exist when the repo
// stack applies; slugs are case-insensitive.
func accessTeamProblems(dir, repo, file string, teams []string) []Problem {
	m, err := repofile.Merged(dir, repo)
	if err != nil {
		return nil
	}
	access, _ := m["access"].(map[string]any)
	granted, _ := access["teams"].(map[string]any)
	var probs []Problem
	for _, slug := range sortedKeys(granted) {
		if !slices.ContainsFunc(teams, func(t string) bool { return strings.EqualFold(t, slug) }) {
			probs = append(probs, Problem{File: file, Path: ptr("/access/teams", slug),
				Message: "access.teams." + slug + ": team not in org/teams.yaml (teams are authoritative; add it there or remove it here)"})
		}
	}
	return probs
}

// archivedSecuritySet reports a non-null security.vulnerability_alerts and
// security.dependabot_security_updates, and the secret scanning keys set
// non-null (in schema order), in the effective config of an archived
// repository, which is its own file only (repofile.Merged ignores
// defaults.yaml for an archived repository).
func archivedSecuritySet(dir, repo string) (alerts, updates bool, scanning []string) {
	m, err := repofile.Merged(dir, repo)
	if err != nil {
		return false, false, nil
	}
	sec, _ := m["security"].(map[string]any)
	for _, k := range []string{"secret_scanning", "secret_scanning_push_protection"} {
		if sec[k] != nil {
			scanning = append(scanning, k)
		}
	}
	return sec["vulnerability_alerts"] != nil, sec["dependabot_security_updates"] != nil, scanning
}

// caseClash returns the first two of the sorted names that are equal when
// case is ignored.
func caseClash(names []string) (a, b string, ok bool) {
	seen := map[string]string{}
	for _, n := range names {
		k := strings.ToLower(n)
		if first, dup := seen[k]; dup {
			return first, n, true
		}
		seen[k] = n
	}
	return "", "", false
}

// LiveVisibility is a repository's visibility as GitHub reports it: the
// visibility field, else public or private from the private flag, else "".
func LiveVisibility(visibility string, private *bool) string {
	if visibility != "" || private == nil {
		return visibility
	}
	if *private {
		return "private"
	}
	return "public"
}

// CaseCollisions returns, in names order, each name that equals an earlier
// one ignoring case, paired with the first such name: {first, later}.
func CaseCollisions(names []string) [][2]string {
	first := map[string]string{}
	var out [][2]string
	for _, n := range names {
		k := strings.ToLower(n)
		if f, ok := first[k]; ok {
			out = append(out, [2]string{f, n})
			continue
		}
		first[k] = n
	}
	return out
}

// InScope reports whether a repository of visibility vis (public, private
// or internal) belongs to scope (repos.visibility): public takes only
// public, private everything else, and all (or "") everything.
func InScope(scope, vis string) bool {
	switch scope {
	case config.ScopePublic:
		return vis == "public"
	case config.ScopePrivate:
		return vis != "public"
	}
	return true
}

// userCustomPropertyProblems refuses custom properties for a kind user
// config repo: GitHub's custom property endpoints are org-only. A repo file
// that sets or inherits custom_properties is reported by moduleRuleProblems;
// this covers defaults.yaml itself and org/custom-properties.yaml.
func userCustomPropertyProblems(dir, kind string) []Problem {
	if kind != "user" {
		return nil
	}
	var probs []Problem
	if b, err := os.ReadFile(filepath.Join(dir, "defaults.yaml")); err == nil {
		var d map[string]any
		if yaml.Unmarshal(b, &d) == nil {
			if cp, _ := d["custom_properties"].(map[string]any); len(cp) > 0 {
				probs = append(probs, Problem{File: "defaults.yaml", Path: "/custom_properties",
					Message: "custom_properties is only allowed for org owners."})
			}
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "org", "custom-properties.yaml")); err == nil {
		probs = append(probs, Problem{File: "org/custom-properties.yaml", Message: "custom properties are only allowed for org owners"})
	}
	return probs
}

// customPropertyProblems checks the effective custom_properties of repo
// against the definitions of org/custom-properties.yaml: a multi_select
// value must be a list, and a select value must be one of allowed_values.
// An undefined property, a list for a single-value property and a
// true_false value are moduleRuleProblems' (the module checks them too).
func customPropertyProblems(dir, repo, file string, defs map[string]customPropertyDef) []Problem {
	m, err := repofile.Merged(dir, repo)
	if err != nil {
		return nil
	}
	cps, _ := m["custom_properties"].(map[string]any)
	var probs []Problem
	for _, name := range sortedKeys(cps) {
		d, ok := defs[name]
		if !ok {
			continue
		}
		path := ptr("/custom_properties", name)
		var values []string
		switch v := cps[name].(type) {
		case []any:
			for _, x := range v {
				if s, ok := x.(string); ok {
					values = append(values, s)
				}
			}
		case string:
			if d.ValueType == "multi_select" {
				probs = append(probs, Problem{File: file, Path: path,
					Message: fmt.Sprintf("custom_properties.%s: multi_select takes a list", name)})
				continue
			}
			values = []string{v}
		}
		if d.ValueType != "single_select" && d.ValueType != "multi_select" {
			continue
		}
		for _, v := range values {
			if !slices.Contains(d.AllowedValues, v) {
				probs = append(probs, Problem{File: file, Path: path,
					Message: fmt.Sprintf("custom_properties.%s: %s is not one of %s", name, v, strings.Join(d.AllowedValues, ", "))})
			}
		}
	}
	return probs
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// orgRulesetProblems checks org/rulesets.yaml beyond its schema: the file is
// org-only; repositories takes exactly one of properties or names (the
// schema has no oneOf the Terraform roots' key walk could read); a property
// condition needs org/custom-properties.yaml and may name only properties it
// defines, each at most once in include and once in exclude (the lists are
// ordered, so the schema cannot key them by name), spelled as the file
// spells them (GitHub matches a condition's
// property name exactly: verified against the GitHub REST API on 2026-12-05,
// a condition naming "PROJECT" for a property defined as "project" returned
// 422 "Invalid property 'PROJECT' with source 'custom'"; a name that differs
// only in case is refused with the file's spelling), with only allowed_values for a
// select property and true or false for a true_false one (string and url
// take any value); and required_checks needs a check (provider v6.13.0
// requires one required_check). An absent or unreadable file is skipped; the
// schema check reports a malformed one.
func orgRulesetProblems(dir, kind string) []Problem {
	const file = "org/rulesets.yaml"
	b, err := os.ReadFile(filepath.Join(dir, "org", "rulesets.yaml"))
	if err != nil {
		return nil
	}
	if kind == "user" {
		return []Problem{{File: file, Message: "org rulesets are only allowed for org owners"}}
	}
	var doc map[string]struct {
		Repositories map[string]any `yaml:"repositories"`
		Rules        struct {
			RequiredChecks *struct {
				Checks []any `yaml:"checks"`
			} `yaml:"required_checks"`
		} `yaml:"rules"`
	}
	if yaml.Unmarshal(b, &doc) != nil {
		return nil
	}
	_, statErr := os.Stat(filepath.Join(dir, "org", "custom-properties.yaml"))
	hasDefs := statErr == nil
	defs := customPropertyDefs(dir)
	defNames := slices.Sorted(maps.Keys(defs))
	var probs []Problem
	add := func(path, msg string) { probs = append(probs, Problem{File: file, Path: path, Message: msg}) }
	for _, name := range slices.Sorted(maps.Keys(doc)) {
		rs := doc[name]
		base := ptr("", name)
		if rc := rs.Rules.RequiredChecks; rc != nil && len(rc.Checks) == 0 {
			add(base+"/rules/required_checks", "rules.required_checks needs at least one entry in checks")
		}
		_, byProp := rs.Repositories["properties"]
		_, byName := rs.Repositories["names"]
		if rs.Repositories == nil || len(rs.Repositories) > btoi(byProp)+btoi(byName) {
			continue // missing or an unknown key: the schema reports it
		}
		if byProp == byName {
			add(base+"/repositories", "repositories takes exactly one of properties or names")
			continue
		}
		if !byProp {
			continue
		}
		if !hasDefs {
			add(base+"/repositories/properties", "a property condition needs org/custom-properties.yaml, which defines the properties it names")
			continue
		}
		sel, _ := rs.Repositories["properties"].(map[string]any)
		for _, side := range []string{"include", "exclude"} {
			conds, _ := sel[side].([]any)
			seen := map[string]bool{}
			for i, c := range conds {
				cond, _ := c.(map[string]any)
				prop, ok := cond["name"].(string)
				if !ok {
					continue // the schema reports it
				}
				path := fmt.Sprintf("%s/repositories/properties/%s/%d", base, side, i)
				if seen[prop] {
					add(path+"/name", prop+" is listed more than once in "+side)
					continue
				}
				seen[prop] = true
				d, ok := defs[prop]
				if !ok {
					if i := slices.IndexFunc(defNames, func(n string) bool { return strings.EqualFold(n, prop) }); i >= 0 {
						add(path+"/name", prop+" differs only in case from "+defNames[i]+"; spell it as in org/custom-properties.yaml")
					} else {
						add(path+"/name", prop+" is not defined in org/custom-properties.yaml")
					}
					continue
				}
				allowed := d.AllowedValues
				switch d.ValueType {
				case "true_false":
					allowed = []string{"true", "false"}
				case "single_select", "multi_select":
				default:
					continue
				}
				values, _ := cond["values"].([]any)
				for _, v := range values {
					if s, ok := v.(string); ok && !slices.Contains(allowed, s) {
						add(path+"/values", fmt.Sprintf("%s is not one of %s", s, strings.Join(allowed, ", ")))
					}
				}
			}
		}
	}
	return probs
}

// oidcProblems checks org/org.yaml's oidc section beyond its schema (the
// schema checks the claim key characters and that subject_claims is not
// empty). It is org-only. Every oidc.custom_properties name must be defined
// in org/custom-properties.yaml, spelled as the file spells it, and listed
// once: GitHub matches inclusion names case-insensitively (verified against
// the GitHub REST API on 2026-12-05: including a name already included in
// another case returned 422 "Custom property name has already been
// taken"), so a name repeated in another case is a repeat too. A subject
// claim key is listed once (GitHub's REST description asks for unique keys),
// and a repo_property_<name> key must name a property custom_properties
// includes: GitHub puts only included properties in the token, so the claim
// would never have a value. A property the enterprise includes is in the
// token too, but validate reads no GitHub state and cannot know it, so such
// a key is refused as well (not supported yet; the message says so). An
// absent section, or an unreadable file, is
// skipped (the schema check reports a malformed one).
func oidcProblems(dir, kind string) []Problem {
	const file = "org/org.yaml"
	o, err := repofile.OrgOIDC(dir)
	if err != nil || (!o.CustomPropertiesSet && !o.SubjectClaimsSet) {
		return nil
	}
	if kind == "user" {
		return []Problem{{File: file, Path: "/oidc", Message: "oidc is only allowed for org owners"}}
	}
	var probs []Problem
	add := func(path, msg string) { probs = append(probs, Problem{File: file, Path: path, Message: msg}) }
	if o.CustomPropertiesSet {
		_, statErr := os.Stat(filepath.Join(dir, "org", "custom-properties.yaml"))
		defs := customPropertyDefs(dir)
		defNames := slices.Sorted(maps.Keys(defs))
		switch {
		case statErr != nil && len(o.CustomProperties) > 0:
			add("/oidc/custom_properties", "oidc.custom_properties needs org/custom-properties.yaml, which defines the properties it names")
		case statErr == nil:
			for i, name := range o.CustomProperties {
				path := fmt.Sprintf("/oidc/custom_properties/%d", i)
				if name == "" {
					continue // the schema reports it
				}
				if slices.ContainsFunc(o.CustomProperties[:i], func(n string) bool { return strings.EqualFold(n, name) }) {
					add(path, name+" is listed more than once")
					continue
				}
				if _, ok := defs[name]; ok {
					continue
				}
				if j := slices.IndexFunc(defNames, func(n string) bool { return strings.EqualFold(n, name) }); j >= 0 {
					add(path, name+" differs only in case from "+defNames[j]+"; spell it as in org/custom-properties.yaml")
				} else {
					add(path, name+" is not defined in org/custom-properties.yaml")
				}
			}
		}
	}
	for i, key := range o.SubjectClaims {
		path := fmt.Sprintf("/oidc/subject_claims/%d", i)
		if slices.Contains(o.SubjectClaims[:i], key) {
			add(path, key+" is listed more than once")
			continue
		}
		if prop, ok := strings.CutPrefix(key, "repo_property_"); ok && !slices.Contains(o.CustomProperties, prop) {
			add(path, key+" names "+prop+", which oidc.custom_properties does not include; properties included at the enterprise level are not supported in subject_claims yet")
		}
	}
	return probs
}

// dependabotProblems checks the dependabot/ folder against repos/ and
// dependabot-policy.yaml: the repositories deprecation warning, then orphan
// overrides, then repositories configured in both places. Names match
// exactly, as the renderer reads them (dependabot.OverrideFile).
func dependabotProblems(dir string) []Problem {
	var probs []Problem
	legacy, err := dependabot.LegacyRepositories(dir)
	if err == nil && len(legacy) > 0 { // unreadable: the schema check reports it
		probs = append(probs, Problem{File: "dependabot-policy.yaml", Path: "/repositories", Warning: true,
			Message: "repositories is deprecated since v0.8.0 and will be removed in a later release; move each entry to dependabot/<repo>.yaml, or run github-yaml upgrade"})
	}
	names, err := dependabot.OverrideNames(dir)
	if err != nil { // dependabot.ErrNotDir, or an unreadable folder
		return append(probs, Problem{File: dependabot.OverrideDir,
			Message: strings.TrimPrefix(err.Error(), dependabot.OverrideDir+": ")})
	}
	if fi, err := os.Stat(filepath.Join(dir, dependabot.OverrideDir, ".yaml")); err == nil && !fi.IsDir() {
		probs = append(probs, Problem{File: dependabot.OverrideDir + "/.yaml",
			Message: "the file name names no repository; rename it to dependabot/<repo>.yaml"})
	}
	var repos []string
	entries, _ := os.ReadDir(filepath.Join(dir, "repos")) // missing: every override is an orphan
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() {
			repos = append(repos, n)
		}
	}
	for _, n := range names {
		if slices.Contains(repos, n) {
			continue
		}
		file := dependabot.OverrideDir + "/" + n + ".yaml"
		msg := fmt.Sprintf("no repos/%s.yaml: a Dependabot override needs its repository file; delete it, or add repos/%s.yaml", n, n)
		for _, r := range repos {
			if strings.EqualFold(r, n) {
				msg = fmt.Sprintf("file name differs only in case from repos/%s.yaml; rename it to dependabot/%s.yaml", r, r)
				break
			}
		}
		probs = append(probs, Problem{File: file, Message: msg})
	}
	for _, n := range names {
		if slices.Contains(legacy, n) {
			probs = append(probs, Problem{File: dependabot.OverrideDir + "/" + n + ".yaml", Message: dependabot.BothPlacesMessage(n)})
		}
	}
	return probs
}
