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

// Diff is one repo stack's planned writes and the SHA-256 (hex) of the
// .tfplan it was planned with.
type Diff struct {
	Repo       string           `json:"repo"`
	PlanSHA256 string           `json:"plan_sha256"`
	Changes    []Change         `json:"changes"`
	Dependabot *dependabot.Plan `json:"dependabot,omitempty"`
}

func (d Diff) HasChanges() bool { return len(d.Changes) > 0 || d.Dependabot != nil }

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
		return fmt.Errorf("apistep: repos/%s: the saved API diff was not planned with %s; run plan again", d.Repo, filepath.Base(planFile))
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
// change is a known key's write on d's own repository of owner. It then
// sends the writes in order and reads every value back. A failure on the
// first write is returned as it is (GitHub is unchanged by the step); a
// failed later write, or a value read back that differs from the wanted
// one, wraps ErrPartial.
func Apply(ctx context.Context, c *ghapi.Client, owner string, d Diff, planFile string) error {
	if err := d.Matches(planFile); err != nil {
		return err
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
	for i, ch := range d.Changes {
		// The request is rebuilt from the key and the wanted value; the
		// saved one was only checked against it.
		s, _ := settingOf(ch.Key)
		m, p, b := s.write(base, ch.Want)
		if err := c.Do(ctx, m, p, b, nil); err != nil {
			if i == 0 {
				return fmt.Errorf("apistep: community.%s: %w", ch.Key, err)
			}
			return fmt.Errorf("%w: community.%s: %w", ErrPartial, ch.Key, err)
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
	return nil
}
