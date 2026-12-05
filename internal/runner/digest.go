package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/TohaUA/github-yaml/internal/apistep"
)

// ChangesFile is plan-all's content listing, relative to the config dir:
// one sorted line per resource change that is not a no-op and per planned
// API write (changeLines). The digest trailer of SummaryFile binds it.
var ChangesFile = filepath.Join(".plans", "changes.txt")

// volatileAttrs are, per resource type, the top-level attributes afterHash
// leaves out: every attribute the provider schema (integrations/github
// 6.13.0) marks computed and neither optional nor required, plus etag
// wherever it is computed. They change between two plans of unchanged
// configuration, so a digest over them would never repeat.
// TestVolatileAttrsMatchProviderSchema keeps the list equal to the schema.
var volatileAttrs = map[string][]string{
	"github_actions_runner_group":                     {"default", "etag", "id", "inherited", "runners_url", "selected_repositories_url"},
	"github_actions_variable":                         {"created_at", "repository_id", "updated_at"},
	"github_branch_default":                           {"etag", "repository_id"},
	"github_membership":                               {"etag"},
	"github_organization_ruleset":                     {"etag", "node_id", "ruleset_id"},
	"github_repository":                               {"etag", "full_name", "git_clone_url", "html_url", "http_clone_url", "node_id", "primary_language", "repo_id", "ssh_clone_url", "svn_url"},
	"github_repository_collaborators":                 {"invitation_ids", "owner_configured", "repository_id"},
	"github_repository_custom_property":               {"repository_id"},
	"github_repository_deploy_key":                    {"etag"},
	"github_repository_environment":                   {"repository_id"},
	"github_repository_environment_deployment_policy": {"policy_id", "repository_id"},
	"github_repository_pages":                         {"api_url", "build_status", "custom_404", "html_url", "repository_id"},
	"github_repository_ruleset":                       {"etag", "node_id", "ruleset_id"},
	"github_repository_vulnerability_alerts":          {"repository_id"},
	"github_team":                                     {"etag", "members_count", "node_id", "slug"},
}

// changeLines lists one stack's content lines, sorted (byte order):
//
//	<stack> <address> <create|update|delete|replace|import|forget|read> after=<64hex>
//	<stack> api:<key> <method> want=<64hex>
//
// The action is the change's single action, replace for a delete+create
// pair in either order, and import for a no-op that imports. Other no-ops
// are skipped, as are terraform_data.schema and terraform_data.guard (plan-
// time guards with no remote object, as in planChanges). want= is the hex
// sha256 of the canonical JSON of the API change's Want, so two different
// writes to one key give different lines. A custom property clear is
// api:custom_properties.<name> PATCH, its Want JSON null. Both hashes are whole: the digest
// binds the planned values only through these lines, so a shortened hash
// would be the strength of the approval.
func changeLines(stack string, planJSON []byte, api apistep.Diff) ([]string, error) {
	p, err := parsePlan(planJSON)
	if err != nil {
		return nil, fmt.Errorf("plan JSON: %w", err)
	}
	var out []string
	for _, rc := range p.ResourceChanges {
		if rc.Type == "terraform_data" && ignoredResources[rc.Name] {
			continue
		}
		act, ok := actionToken(rc)
		if !ok {
			continue
		}
		out = append(out, fmt.Sprintf("%s %s %s after=%s", stack, rc.Address, act, afterHash(rc)))
	}
	if api.Dependabot != nil {
		b, err := json.Marshal(api.Dependabot)
		if err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("%s api:dependabot sync want=%s", stack, hashHex(b)))
	}
	for _, ch := range api.Changes {
		b, err := json.Marshal(ch.Want)
		if err != nil {
			return nil, fmt.Errorf("API change %s: %w", ch.Key, err)
		}
		out = append(out, fmt.Sprintf("%s api:%s %s want=%s", stack, ch.Key, ch.Method, hashHex(b)))
	}
	for _, cl := range api.ClearProperties {
		out = append(out, fmt.Sprintf("%s api:custom_properties.%s PATCH want=%s", stack, cl.Name, hashHex([]byte("null"))))
	}
	if o := api.OIDCCustomProperties; o != nil {
		for _, n := range o.Add {
			out = append(out, fmt.Sprintf("%s api:oidc.custom_properties.%s POST want=%s", stack, n, hashHex([]byte("true"))))
		}
		for _, n := range o.Delete {
			out = append(out, fmt.Sprintf("%s api:oidc.custom_properties.%s DELETE want=%s", stack, n, hashHex([]byte("null"))))
		}
	}
	sort.Strings(out)
	return out, nil
}

// actionToken is a change's token in changeLines; false for a no-op that
// does not import (or no action at all).
func actionToken(rc resourceChange) (string, bool) {
	acts := rc.Change.Actions
	switch {
	case len(acts) == 2 && slices.Contains(acts, "delete") && slices.Contains(acts, "create"):
		return "replace", true
	case len(acts) == 0, slices.Equal(acts, []string{"no-op"}):
		if imp := rc.Change.Importing; len(imp) > 0 && string(imp) != "null" {
			return "import", true
		}
		return "", false
	default:
		return strings.Join(acts, "+"), true
	}
}

// afterHash is the hex sha256 of change.after made canonical: every path after_sensitive marks true becomes "(sensitive)",
// every path after_unknown marks true is dropped (an object key is removed;
// a list item becomes null, so the items after it keep their positions), at
// any depth through objects and lists; then the top-level volatileAttrs of
// the type are dropped, and encoding/json writes the result with sorted
// keys. rc is not modified.
func afterHash(rc resourceChange) string {
	var after any
	if rc.Change.After != nil {
		after = rc.Change.After
	}
	var unknown any
	if rc.Change.AfterUnknown != nil {
		unknown = rc.Change.AfterUnknown
	}
	v := canonicalAfter(after, rc.Change.AfterSensitive, unknown)
	if m, ok := v.(map[string]any); ok {
		for _, k := range volatileAttrs[rc.Type] {
			delete(m, k)
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		// Values decoded from JSON always marshal again.
		b = []byte(fmt.Sprint(v))
	}
	return hashHex(b)
}

// canonicalAfter copies v, replacing the paths sensitive marks true with
// "(sensitive)" and dropping the paths unknown marks true. An unknown path
// is dropped even when it is also sensitive.
func canonicalAfter(v, sensitive, unknown any) any {
	if unknown == true {
		return nil
	}
	if sensitive == true {
		return "(sensitive)"
	}
	switch t := v.(type) {
	case map[string]any:
		sm, _ := sensitive.(map[string]any)
		um, _ := unknown.(map[string]any)
		out := make(map[string]any, len(t))
		for k, x := range t {
			if um[k] == true {
				continue
			}
			out[k] = canonicalAfter(x, sm[k], um[k])
		}
		return out
	case []any:
		sl, _ := sensitive.([]any)
		ul, _ := unknown.([]any)
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = canonicalAfter(x, at(sl, i), at(ul, i))
		}
		return out
	default:
		return v
	}
}

func at(l []any, i int) any {
	if i < len(l) {
		return l[i]
	}
	return nil
}

// hashHex is the hex sha256 of b, all 64 digits.
func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// PlanDigest is the hex sha256 of nonComment(summary) + "\n" + changes +
// "\n" + the canonical JSON of blobs (sorted keys; nil is {}).
// nonComment(summary) is the summary's non-empty lines that do not start
// with "#", each ending in "\n", so the # retries:, # warning: and
// # digest: lines never change it.
func PlanDigest(summary, changes []byte, blobs map[string]string) string {
	h := sha256.New()
	for _, l := range strings.Split(string(summary), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		h.Write([]byte(l + "\n"))
	}
	h.Write([]byte("\n"))
	h.Write(changes)
	h.Write([]byte("\n"))
	if blobs == nil {
		blobs = map[string]string{}
	}
	b, _ := json.Marshal(blobs) // a map[string]string always marshals
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// digestTrailerPrefix starts the last line of summary.txt as plan-all writes
// it: `# digest: sha256:<64hex>`.
const digestTrailerPrefix = "# digest: "
