package imports

import (
	"context"
	"fmt"
	"net/http"
	"sort"

	"github.com/TohaUA/github-yaml/internal/ghapi"
)

// Actions OIDC claims of an organization (org.yaml oidc), opt-in per key:
// the runner and export read them only while org/org.yaml sets the key (or,
// for export, while adopting). Endpoints, from GitHub's REST description
// (github/rest-api-description@b92256ce46b5b43d8b43e016c9a8158167a23b0a):
//
//   - GET /orgs/{org}/actions/oidc/customization/properties/repo
//     (oidc/list-oidc-custom-property-inclusions-for-org): a JSON array, not
//     paginated, of {"custom_property_name", "inclusion_source":
//     "organization" | "enterprise"}; [] when nothing is included (both
//     verified against the GitHub REST API on 2026-12-05);
//   - GET /orgs/{org}/actions/oidc/customization/sub
//     (oidc/get-oidc-custom-sub-template-for-org): {"include_claim_keys":
//     [...], "use_immutable_subject": bool}; 404 "No Actions OIDC custom sub
//     claim template found for the organization" when the org has no custom
//     template (verified against the GitHub REST API on 2026-12-05).
//
// GitHub's permission data (github/docs@65078419f0c9041fbb2540a2d561b490af7d558c,
// src/github-apps/data/fpt-2022-11-28) lists organization Administration
// read for both GETs, and write for the POST, DELETE and PUT; not verified
// live.

// OIDCInclusionsPath is the organization's OIDC custom property inclusion
// list (GET, POST; DELETE <path>/<name>).
func OIDCInclusionsPath(org string) string {
	return "/orgs/" + seg(org) + "/actions/oidc/customization/properties/repo"
}

// OIDCSubjectPath is the organization's OIDC subject claim template.
func OIDCSubjectPath(org string) string {
	return "/orgs/" + seg(org) + "/actions/oidc/customization/sub"
}

// OrgOIDCInclusions reads the organization's OIDC custom property
// inclusion list: the names included by the organization (names, sorted,
// never nil) and those included by its enterprise (enterprise, sorted),
// which github-yaml does not manage. An inclusion without inclusion_source
// is taken as the organization's (the field is required in the REST
// description, so not expected).
func OrgOIDCInclusions(ctx context.Context, c *ghapi.Client, org string) (names, enterprise []string, err error) {
	var raw []struct {
		Name   string `json:"custom_property_name"`
		Source string `json:"inclusion_source"`
	}
	if err := GetJSON(ctx, c, OIDCInclusionsPath(org), &raw); err != nil {
		return nil, nil, err
	}
	names = []string{}
	for _, r := range raw {
		if r.Source == "enterprise" {
			enterprise = append(enterprise, r.Name)
			continue
		}
		names = append(names, r.Name)
	}
	sort.Strings(names)
	sort.Strings(enterprise)
	return names, enterprise, nil
}

// OrgOIDCSubject reads the organization's OIDC subject claim template:
// its claim keys in GitHub's order, and found false (keys nil) when the org
// has none (404).
func OrgOIDCSubject(ctx context.Context, c *ghapi.Client, org string) (keys []string, found bool, err error) {
	var t struct {
		IncludeClaimKeys []string `json:"include_claim_keys"`
	}
	if err := GetJSON(ctx, c, OIDCSubjectPath(org), &t); err != nil {
		if IsStatus(err, http.StatusNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if t.IncludeClaimKeys == nil {
		t.IncludeClaimKeys = []string{}
	}
	return t.IncludeClaimKeys, true, nil
}

// OrgOIDCSubjectImport adds oidc_subject_claims to an org import map from
// Org when the organization has a custom subject template: import ID the
// org login (provider v6.13.0
// github_actions_organization_oidc_subject_claim_customization_template
// imports with ImportStatePassthroughContext, and its Read ignores the ID
// and reads the provider's organization). The runner calls it only while
// org/org.yaml sets oidc.subject_claims. Without a template nothing is
// added and the module creates one. An error names the section and leaves
// ids unchanged.
func OrgOIDCSubjectImport(ctx context.Context, c *ghapi.Client, org string, ids Map) (keys []string, found bool, err error) {
	keys, found, err = OrgOIDCSubject(ctx, c, org)
	if err != nil {
		return nil, false, fmt.Errorf("imports: oidc_subject_claims: %w", err)
	}
	if found {
		ids["oidc_subject_claims"] = org
	}
	return keys, found, nil
}
