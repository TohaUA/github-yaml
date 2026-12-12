// Package apistep is the stateless REST step for the repository settings
// provider integrations/github 6.13.0 has no resource for: the repo file's
// `community` section (docs/reference/config/repo.md#community). It runs
// next to the OpenTofu plan of a repo stack and keeps no state: Plan reads
// the live value of every key the effective config manages and records the
// writes that would make GitHub match, Save writes that diff next to the
// stack's .tfplan, and Apply, after the OpenTofu apply, sends the writes and
// reads every value back.
//
// Endpoints and enums are taken from GitHub's REST description,
// github/rest-api-description descriptions/api.github.com/api.github.com.json
// at d560905bbf50d79e40d6a006ce2e5834cfd86a31 (2026-11-26), read 2026-11-29,
// and the REST docs it links:
//
//   - fork_pr_approval: GET/PUT /repos/{o}/{r}/actions/permissions/fork-pr-contributor-approval,
//     field approval_policy, enum first_time_contributors_new_to_github |
//     first_time_contributors | all_external_contributors (schema
//     actions-fork-pr-contributor-approval);
//     https://docs.github.com/rest/actions/permissions#set-fork-pr-contributor-approval-permissions-for-a-repository
//   - private_vulnerability_reporting: GET /repos/{o}/{r}/private-vulnerability-reporting
//     ({"enabled": bool}), PUT enables and DELETE disables (204, no body);
//     https://docs.github.com/rest/repos/repos#enable-private-vulnerability-reporting-for-a-repository
//   - pull_request_creation: GET /repos/{o}/{r} field pull_request_creation_policy,
//     written with PATCH /repos/{o}/{r}, enum all | collaborators_only;
//     https://docs.github.com/rest/repos/repos#update-a-repository
//   - code_scanning_default_setup: GET/PATCH /repos/{o}/{r}/code-scanning/default-setup,
//     field state, enum configured | not-configured (only state is managed;
//     languages stay GitHub's choice);
//     https://docs.github.com/rest/code-scanning/code-scanning#update-a-code-scanning-default-setup-configuration
//
// It also clears custom property values (Diff.ClearProperties): a live value
// of a property org/custom-properties.yaml defines that the effective config
// does not set and the stack's state does not hold. The runner decides which
// (from the values its import resolution read); Apply sends one
// PATCH /repos/{o}/{r}/properties/values with {"properties":[{"property_name":
// <name>,"value":null}, ...]}, after reading GET
// /repos/{o}/{r}/properties/values to drop a value already gone and refuse
// one changed since plan, and reads the values back (a value equal to the
// property's default_value, GET /orgs/{org}/properties/schema, counts as
// cleared); https://docs.github.com/rest/repos/custom-properties#create-or-update-custom-property-values-for-a-repository
// ("Using a value of null for a custom property will remove or 'unset' the
// property value from the repository", docs read 2026-12-05; verified against
// the GitHub REST API on 2026-12-05: a null value clears it, and a request
// naming a property the organization does not define is refused whole, 422
// "Unexpected property '<name>'", leaving the other values unchanged).
//
// The org stack has a step too (oidc.go): org/org.yaml oidc.custom_properties,
// the organization's Actions OIDC custom property inclusion list, which the
// provider has no resource for. PlanOrg records a Diff without a Repo whose
// OIDCCustomProperties holds the inclusions to add and delete, and ApplyOrg
// sends POST /orgs/{org}/actions/oidc/customization/properties/repo and
// DELETE .../repo/{name}, then reads the list back. Apply refuses an org
// diff and ApplyOrg a repo one.
package apistep

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/dependabot"
	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
)

// The community keys the step manages, in the order Plan and Apply take them.
const (
	KeyForkPRApproval                = "fork_pr_approval"
	KeyPrivateVulnerabilityReporting = "private_vulnerability_reporting"
	KeyPullRequestCreation           = "pull_request_creation"
	KeyCodeScanningDefaultSetup      = "code_scanning_default_setup"
)

// Keys is every managed key in plan and apply order.
var Keys = []string{KeyForkPRApproval, KeyPrivateVulnerabilityReporting, KeyPullRequestCreation, KeyCodeScanningDefaultSetup}

// Enums of the string keys (REST description, see the package comment).
var (
	ForkPRApprovalValues      = []string{"first_time_contributors_new_to_github", "first_time_contributors", "all_external_contributors"}
	PullRequestCreationValues = []string{"all", "collaborators_only"}
	CodeScanningValues        = []string{"configured", "not-configured"}
)

// ErrPartial is an apply that failed after GitHub was written to: a write
// after the first one failed, or a value read back did not match. The runner
// maps it to its interrupted-apply error (exit 75).
var ErrPartial = errors.New("apistep: stopped after writing to GitHub")

// Change is one write: the key, the live value Plan read (nil when the
// repository did not exist yet), the wanted value, and the request that sets
// it (Body nil for none).
type Change struct {
	Key    string `json:"key"`
	Live   any    `json:"live"`
	Want   any    `json:"want"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Body   any    `json:"body,omitempty"`
}

// PropertyClear is one custom property value the step clears: the property
// name as GitHub reported it, and the live value Plan saw (a single value as
// a one-element list), for the plan text only.
type PropertyClear struct {
	Name string   `json:"name"`
	Live []string `json:"live"`
}

// Diff is one repo stack's planned writes and the SHA-256 (hex) of the
// .tfplan it was planned with. ClearProperties are sorted by name.
type Diff struct {
	Repo            string           `json:"repo"`
	PlanSHA256      string           `json:"plan_sha256"`
	Changes         []Change         `json:"changes"`
	ClearProperties []PropertyClear  `json:"clear_properties,omitempty"`
	Dependabot      *dependabot.Plan `json:"dependabot,omitempty"`
	// OIDCCustomProperties is the org stack's only change (oidc.go): an org
	// diff has Repo "" and nothing else. Nil when the list needs no change.
	OIDCCustomProperties *OIDCInclusion `json:"oidc_custom_properties,omitempty"`
}

func (d Diff) HasChanges() bool {
	return len(d.Changes) > 0 || len(d.ClearProperties) > 0 || d.Dependabot != nil || d.OIDCCustomProperties.hasChanges()
}

// stack names d's stack in messages: repos/<repo>, or org for an org diff.
func (d Diff) stack() string {
	if d.Repo == "" {
		return "org"
	}
	return "repos/" + d.Repo
}

// clearRequest is the one write that clears every name of d.ClearProperties.
func clearRequest(base string, clears []PropertyClear) (method, path string, body any) {
	props := make([]map[string]any, len(clears))
	for i, c := range clears {
		props[i] = map[string]any{"property_name": c.Name, "value": nil}
	}
	return http.MethodPatch, base + "/properties/values", map[string]any{"properties": props}
}

// liveValue is the value GitHub reports for name, matched
// case-insensitively, as GitHub matches property names; ok false when
// there is none.
func liveValue(live map[string][]string, name string) (v []string, ok bool) {
	for n, v := range live {
		if strings.EqualFold(n, name) {
			return v, true
		}
	}
	return nil, false
}

// pendingClears reads the repository's values once, before any write of
// the step, and returns the clears still to send: a name with no value (null
// or an empty list) is already cleared and left out; a name whose value
// differs from the one Plan saw is refused, as the approval did not cover
// clearing it.
func pendingClears(ctx context.Context, c *ghapi.Client, owner, repo string, clears []PropertyClear) ([]PropertyClear, error) {
	live, err := imports.CustomPropertyValues(ctx, c, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("apistep: custom_properties: reading them before the clear: %w", err)
	}
	var out []PropertyClear
	for _, cl := range clears {
		v, ok := liveValue(live, cl.Name)
		if !ok {
			continue
		}
		if !slices.Equal(v, cl.Live) {
			return nil, fmt.Errorf("apistep: repos/%s: custom_properties.%s: the value changed since plan; run plan again", repo, cl.Name)
		}
		out = append(out, cl)
	}
	return out, nil
}

// stillSet are the names of clears that GitHub still reports a value for.
// GitHub matches property names case-insensitively, so the read-back does.
// A value left that equals the property's default_value is cleared: GitHub
// falls back to a required property's default instead of clearing it. The
// defaults are GitHub's (GET /orgs/{org}/properties/schema, read only when
// a value is left), not org/custom-properties.yaml's: the file allows a
// default only on a required property, whose value the plan never clears,
// so it is GitHub's definition, not yet the file's, that has one.
func stillSet(ctx context.Context, c *ghapi.Client, owner, repo string, clears []PropertyClear) ([]string, error) {
	live, err := imports.CustomPropertyValues(ctx, c, owner, repo)
	if err != nil {
		return nil, err
	}
	var left []string
	for _, cl := range clears {
		if _, ok := liveValue(live, cl.Name); ok {
			left = append(left, cl.Name)
		}
	}
	if len(left) == 0 {
		return nil, nil
	}
	defs, _, err := imports.OrgCustomProperties(ctx, c, owner)
	if err != nil {
		return nil, fmt.Errorf("reading the property definitions for their defaults: %w", err)
	}
	var out []string
	for _, name := range left {
		v, _ := liveValue(live, name)
		isDefault := false
		for _, d := range defs {
			if strings.EqualFold(d.Name, name) {
				isDefault = (d.DefaultValue != nil && slices.Equal(v, []string{*d.DefaultValue})) ||
					(d.DefaultValues != nil && slices.Equal(v, d.DefaultValues))
				break
			}
		}
		if !isDefault {
			out = append(out, name)
		}
	}
	return out, nil
}

// setting is how one key is read and written.
type setting struct {
	key   string
	valid func(v any) bool
	read  func(ctx context.Context, c *ghapi.Client, base string) (any, error)
	write func(base string, want any) (method, path string, body any)
}

// same compares two live or wanted values, which are strings or bools; any
// other value (an unexpected JSON object) is never equal.
func same(a, b any) bool {
	switch a.(type) {
	case string, bool:
		return a == b
	}
	return false
}

func oneOf(values []string) func(any) bool {
	return func(v any) bool { s, ok := v.(string); return ok && slices.Contains(values, s) }
}

func isBool(v any) bool { _, ok := v.(bool); return ok }

// readField GETs path and returns its string or bool field name.
func readField(ctx context.Context, c *ghapi.Client, path, name string) (any, error) {
	var m map[string]any
	if err := c.Get(ctx, path, &m); err != nil {
		return nil, err
	}
	v, ok := m[name]
	if !ok {
		return nil, fmt.Errorf("GET %s: no %s in the response", path, name)
	}
	return v, nil
}

var settings = []setting{
	{
		key:   KeyForkPRApproval,
		valid: oneOf(ForkPRApprovalValues),
		read: func(ctx context.Context, c *ghapi.Client, base string) (any, error) {
			return readField(ctx, c, base+"/actions/permissions/fork-pr-contributor-approval", "approval_policy")
		},
		write: func(base string, want any) (string, string, any) {
			return http.MethodPut, base + "/actions/permissions/fork-pr-contributor-approval", map[string]any{"approval_policy": want}
		},
	},
	{
		key:   KeyPrivateVulnerabilityReporting,
		valid: isBool,
		read: func(ctx context.Context, c *ghapi.Client, base string) (any, error) {
			return readField(ctx, c, base+"/private-vulnerability-reporting", "enabled")
		},
		write: func(base string, want any) (string, string, any) {
			if want == true {
				return http.MethodPut, base + "/private-vulnerability-reporting", nil
			}
			return http.MethodDelete, base + "/private-vulnerability-reporting", nil
		},
	},
	{
		key:   KeyPullRequestCreation,
		valid: oneOf(PullRequestCreationValues),
		read: func(ctx context.Context, c *ghapi.Client, base string) (any, error) {
			return readField(ctx, c, base, "pull_request_creation_policy")
		},
		write: func(base string, want any) (string, string, any) {
			return http.MethodPatch, base, map[string]any{"pull_request_creation_policy": want}
		},
	},
	{
		key:   KeyCodeScanningDefaultSetup,
		valid: oneOf(CodeScanningValues),
		read: func(ctx context.Context, c *ghapi.Client, base string) (any, error) {
			return readField(ctx, c, base+"/code-scanning/default-setup", "state")
		},
		write: func(base string, want any) (string, string, any) {
			return http.MethodPatch, base + "/code-scanning/default-setup", map[string]any{"state": want}
		},
	},
}

func settingOf(key string) (setting, bool) {
	for _, s := range settings {
		if s.key == key {
			return s, true
		}
	}
	return setting{}, false
}

func repoBase(owner, repo string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

// check refuses a key the step does not manage and a value outside its
// type or enum. A nil value is never passed (nil = unmanaged).
func check(want map[string]any) error {
	for k, v := range want {
		s, ok := settingOf(k)
		if !ok {
			return fmt.Errorf("apistep: community.%s is not supported", k)
		}
		if !s.valid(v) {
			return fmt.Errorf("apistep: community.%s: invalid value", k)
		}
	}
	return nil
}

// Plan reads the live value of each key present in want, and only those,
// and returns the writes that would set every differing one, in Keys order.
// PlanSHA256 is left for the caller, which knows the plan file.
func Plan(ctx context.Context, c *ghapi.Client, owner, repo string, want map[string]any) (Diff, error) {
	d := Diff{Repo: repo, Changes: []Change{}}
	if err := check(want); err != nil {
		return d, err
	}
	base := repoBase(owner, repo)
	for _, s := range settings {
		w, ok := want[s.key]
		if !ok {
			continue
		}
		live, err := s.read(ctx, c, base)
		if err != nil {
			return d, fmt.Errorf("apistep: community.%s: %w", s.key, err)
		}
		if same(live, w) {
			continue
		}
		m, p, b := s.write(base, w)
		d.Changes = append(d.Changes, Change{Key: s.key, Live: live, Want: w, Method: m, Path: p, Body: b})
	}
	return d, nil
}

// PlanCreate is Plan for a repository the OpenTofu plan creates: nothing can
// be read yet, so every key in want is a change (Live nil).
func PlanCreate(owner, repo string, want map[string]any) (Diff, error) {
	d := Diff{Repo: repo, Changes: []Change{}}
	if err := check(want); err != nil {
		return d, err
	}
	base := repoBase(owner, repo)
	for _, s := range settings {
		if w, ok := want[s.key]; ok {
			m, p, b := s.write(base, w)
			d.Changes = append(d.Changes, Change{Key: s.key, Want: w, Method: m, Path: p, Body: b})
		}
	}
	return d, nil
}

// FileSHA256 is the hex SHA-256 of the file at path.
func FileSHA256(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("apistep: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Matches fails unless planFile is the plan file d was planned with.
func (d Diff) Matches(planFile string) error {
	sum, err := FileSHA256(planFile)
	if err != nil {
		return err
	}
	if d.PlanSHA256 == "" || sum != d.PlanSHA256 {
		return fmt.Errorf("apistep: %s: the saved API diff was not planned with %s; run plan again", d.stack(), filepath.Base(planFile))
	}
	return nil
}

// Save writes d as JSON to path (its directory created).
func Save(path string, d Diff) error {
	if d.Changes == nil {
		d.Changes = []Change{}
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return fmt.Errorf("apistep: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("apistep: %w", err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("apistep: %w", err)
	}
	return nil
}

// Load reads a diff Save wrote. Unknown fields are refused.
func Load(path string) (Diff, error) {
	var d Diff
	b, err := os.ReadFile(path)
	if err != nil {
		return d, fmt.Errorf("apistep: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, fmt.Errorf("apistep: %s: %w", filepath.Base(path), err)
	}
	return d, nil
}

// Apply refuses d unless planFile is the plan it was planned with and every
// change is a known key's write on d's own repository of owner (and the
// clear list is sorted, without empty or repeated names). It then sends the
// writes in order, the community ones and then the one clearing request,
// and reads every value back. A failure on the first write is returned as
// it is (GitHub is unchanged by the step); a failed later write, or a value
// read back that differs from the wanted one, wraps ErrPartial.
//
// With clears, it first reads the repository's values (one GET, before any
// write of the step): a name with no value left is done and not sent; a
// value that differs from the one Plan saw refuses the whole step, a plain
// error telling to plan again. The read-back counts a value equal to the
// property's default_value on GitHub as cleared (stillSet).
//
// A clear GitHub refuses with 422 is not failed at once: a property deleted
// since the plan (the org stack applied first, or someone deleted it)
// makes GitHub refuse the whole request, 422 "Unexpected property"
// (verified against the GitHub REST API on 2026-12-05), and
// deleting a definition removes its values anyway. The read-back decides:
// when none of the names has a value left the clear is done; otherwise the
// 422 is returned, as a first or later write.
func Apply(ctx context.Context, c *ghapi.Client, owner string, d Diff, planFile string) error {
	if err := d.Matches(planFile); err != nil {
		return err
	}
	if d.Repo == "" || d.OIDCCustomProperties != nil {
		return fmt.Errorf("apistep: %s: the saved API diff is not a repo stack's; run plan again", d.stack())
	}
	base := repoBase(owner, d.Repo)
	for _, ch := range d.Changes {
		s, ok := settingOf(ch.Key)
		if !ok || !s.valid(ch.Want) {
			return fmt.Errorf("apistep: repos/%s: the saved API diff holds an unknown change %q", d.Repo, ch.Key)
		}
		m, p, _ := s.write(base, ch.Want)
		if ch.Method != m || ch.Path != p || !strings.HasPrefix(ch.Path, base) {
			return fmt.Errorf("apistep: repos/%s: the saved API diff's %s write is not the one this step sends; run plan again", d.Repo, ch.Key)
		}
	}
	for i, cl := range d.ClearProperties {
		if cl.Name == "" || (i > 0 && d.ClearProperties[i-1].Name >= cl.Name) {
			return fmt.Errorf("apistep: repos/%s: the saved API diff's custom property clears are not the planned list; run plan again", d.Repo)
		}
	}
	// The values are read before any write of the step, so a refusal
	// leaves GitHub unchanged.
	clears := d.ClearProperties
	if len(clears) > 0 {
		var err error
		if clears, err = pendingClears(ctx, c, owner, d.Repo, clears); err != nil {
			return err
		}
	}
	// failed wraps a write's error: plain for the first write, ErrPartial
	// after one.
	writes := 0
	failed := func(what string, err error) error {
		if writes == 0 {
			return fmt.Errorf("apistep: %s: %w", what, err)
		}
		return fmt.Errorf("%w: %s: %w", ErrPartial, what, err)
	}
	for _, ch := range d.Changes {
		// The request is rebuilt from the key and the wanted value; the
		// saved one was only checked against it.
		s, _ := settingOf(ch.Key)
		m, p, b := s.write(base, ch.Want)
		if err := c.Do(ctx, m, p, b, nil); err != nil {
			return failed("community."+ch.Key, err)
		}
		writes++
	}
	var clearErr error
	if len(clears) > 0 {
		m, p, b := clearRequest(base, clears)
		if err := c.Do(ctx, m, p, b, nil); err != nil {
			var ae *ghapi.APIError
			if !errors.As(err, &ae) || ae.Status != http.StatusUnprocessableEntity {
				return failed("custom_properties", err)
			}
			clearErr = err
		} else {
			writes++
		}
	}
	for _, ch := range d.Changes {
		s, _ := settingOf(ch.Key)
		live, err := s.read(ctx, c, base)
		if err != nil {
			return fmt.Errorf("%w: community.%s: reading it back: %w", ErrPartial, ch.Key, err)
		}
		if !same(live, ch.Want) {
			return fmt.Errorf("%w: community.%s did not take: GitHub still reports another value", ErrPartial, ch.Key)
		}
	}
	if len(clears) > 0 {
		left, err := stillSet(ctx, c, owner, d.Repo, clears)
		switch {
		case err != nil && clearErr != nil:
			return failed("custom_properties", clearErr)
		case err != nil:
			return fmt.Errorf("%w: custom_properties: reading them back: %w", ErrPartial, err)
		case len(left) > 0 && clearErr != nil:
			return failed("custom_properties", clearErr)
		case len(left) > 0:
			names := make([]string, len(left))
			for i, n := range left {
				names[i] = "custom_properties." + n
			}
			return fmt.Errorf("%w: %s not cleared: GitHub still reports a value", ErrPartial, strings.Join(names, ", "))
		}
	}
	return nil
}
