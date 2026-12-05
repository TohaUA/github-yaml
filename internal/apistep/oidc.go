package apistep

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/TohaUA/github-yaml/internal/ghapi"
	"github.com/TohaUA/github-yaml/internal/imports"
)

// The org stack's REST step: org.yaml oidc.custom_properties, the
// organization's Actions OIDC custom property inclusion list, which provider
// integrations/github 6.13.0 has no resource for (upstream
// integrations/terraform-provider-github#3320, #3355). It is the repo
// step's mechanism on the org stack: PlanOrg reads the live list after the
// OpenTofu plan, the runner saves the diff next to the org .tfplan bound to
// its hash, and ApplyOrg, after the OpenTofu apply, sends the writes and
// reads the list back. An org diff is a Diff with Repo "" that holds only
// OIDCCustomProperties: the plan text, changes.txt, the digest and the
// classification take it as they take a repo diff.
//
// Endpoints (GitHub's REST description,
// github/rest-api-description@b92256ce46b5b43d8b43e016c9a8158167a23b0a,
// oidc/list|create|delete-oidc-custom-property-inclusion-for-org):
// GET /orgs/{org}/actions/oidc/customization/properties/repo, POST to it
// with {"custom_property_name": <name>}, DELETE <it>/{custom_property_name}.
// Verified against the GitHub REST API on 2026-12-05: names are matched
// case-insensitively (a POST of a name already included, in any case,
// returns 422 "Validation failed: Custom property name has already been
// taken"); a POST of a property that does not exist returns 404 "Custom
// property '<name>' does not exist"; a DELETE of a name not included
// returns 404 "Property '<name>' not found"; and deleting a property's
// definition does not remove its inclusion, which stays listed and is
// deleted like any other.

// OIDCInclusion is the org stack's planned changes to the inclusion list:
// names to include (Add, the YAML's spelling) and to remove (Delete,
// GitHub's spelling), each sorted. Enterprise-level inclusions are never
// in it.
type OIDCInclusion struct {
	Add    []string `json:"add,omitempty"`
	Delete []string `json:"delete,omitempty"`
}

func (o *OIDCInclusion) hasChanges() bool {
	return o != nil && len(o.Add)+len(o.Delete) > 0
}

func containsFold(list []string, name string) bool {
	return slices.ContainsFunc(list, func(n string) bool { return strings.EqualFold(n, name) })
}

// PlanOrg reads the organization's inclusion list and returns the org diff
// that makes it want (oidc.custom_properties): a name included in another
// case is no change, a name the enterprise includes counts as included
// (its token claim is there already) and is never deleted, and an
// organization inclusion want does not list is deleted, also when its
// property no longer exists anywhere (a dangling inclusion), but not when
// its property is an enterprise-level definition (GET
// /orgs/{org}/properties/schema lists it with source_type "enterprise",
// read only when there is a delete to plan): that one is left as it is.
// OIDCCustomProperties is nil when nothing differs. PlanSHA256 is left for
// the caller.
func PlanOrg(ctx context.Context, c *ghapi.Client, owner string, want []string) (Diff, error) {
	d := Diff{Changes: []Change{}}
	live, enterprise, err := imports.OrgOIDCInclusions(ctx, c, owner)
	if err != nil {
		return d, fmt.Errorf("apistep: oidc.custom_properties: %w", err)
	}
	o := &OIDCInclusion{}
	for _, w := range want {
		if !containsFold(live, w) && !containsFold(enterprise, w) && !containsFold(o.Add, w) {
			o.Add = append(o.Add, w)
		}
	}
	for _, l := range live {
		if !containsFold(want, l) {
			o.Delete = append(o.Delete, l)
		}
	}
	if len(o.Delete) > 0 {
		// An organization inclusion of an enterprise-level definition is
		// not the YAML's to remove (validate admits only names that
		// org/custom-properties.yaml defines): it is left as it is.
		_, enterpriseDefs, err := imports.OrgCustomProperties(ctx, c, owner)
		if err != nil {
			return d, fmt.Errorf("apistep: oidc.custom_properties: %w", err)
		}
		o.Delete = slices.DeleteFunc(o.Delete, func(n string) bool { return containsFold(enterpriseDefs, n) })
	}
	slices.Sort(o.Add)
	slices.Sort(o.Delete)
	if o.hasChanges() {
		d.OIDCCustomProperties = o
	}
	return d, nil
}

// checkOrg refuses a diff that is not an org diff, or whose lists are not
// the planned ones (sorted, without empty or repeated names, no name both
// added and deleted).
func checkOrg(d Diff) error {
	if d.Repo != "" || len(d.Changes) > 0 || len(d.ClearProperties) > 0 || d.Dependabot != nil {
		return errors.New("apistep: org: the saved API diff is not the org stack's; run plan again")
	}
	o := d.OIDCCustomProperties
	if o == nil {
		return nil
	}
	for _, list := range [][]string{o.Add, o.Delete} {
		for i, n := range list {
			if n == "" || (i > 0 && list[i-1] >= n) {
				return errors.New("apistep: org: the saved API diff's oidc.custom_properties lists are not the planned ones; run plan again")
			}
		}
	}
	for _, n := range o.Add {
		if containsFold(o.Delete, n) {
			return errors.New("apistep: org: the saved API diff's oidc.custom_properties lists are not the planned ones; run plan again")
		}
	}
	return nil
}

// ApplyOrg refuses d unless planFile is the plan it was planned with and it
// is a well-formed org diff, then sends the adds (POST) and the deletes
// (DELETE), in order, and reads the list back once. A failure on the first
// write is returned as it is (GitHub is unchanged by the step); a failed
// later write, a failed read-back after a write, or a name the read-back
// shows not changed, wraps ErrPartial.
//
// A 422 on a POST (the name is included already) and a 404 on a DELETE (it
// is not included) are not failed at once: the change was made since plan
// by someone else. They are done when the read-back agrees; otherwise that
// error is returned, as a first or later write.
func ApplyOrg(ctx context.Context, c *ghapi.Client, owner string, d Diff, planFile string) error {
	if err := d.Matches(planFile); err != nil {
		return err
	}
	if err := checkOrg(d); err != nil {
		return err
	}
	o := d.OIDCCustomProperties
	if !o.hasChanges() {
		return nil
	}
	path := imports.OIDCInclusionsPath(owner)
	writes := 0
	failed := func(what string, err error) error {
		if writes == 0 {
			return fmt.Errorf("apistep: %s: %w", what, err)
		}
		return fmt.Errorf("%w: %s: %w", ErrPartial, what, err)
	}
	tolerated := map[string]error{}
	for _, n := range o.Add {
		err := c.Do(ctx, http.MethodPost, path, map[string]any{"custom_property_name": n}, nil)
		switch {
		case err == nil:
			writes++
		case imports.IsStatus(err, http.StatusUnprocessableEntity):
			tolerated[n] = err
		default:
			return failed("oidc.custom_properties."+n, err)
		}
	}
	for _, n := range o.Delete {
		err := c.Do(ctx, http.MethodDelete, path+"/"+url.PathEscape(n), nil, nil)
		switch {
		case err == nil:
			writes++
		case imports.IsStatus(err, http.StatusNotFound):
			tolerated[n] = err
		default:
			return failed("oidc.custom_properties."+n, err)
		}
	}
	live, _, err := imports.OrgOIDCInclusions(ctx, c, owner)
	if err != nil {
		if writes == 0 {
			for _, n := range append(slices.Clone(o.Add), o.Delete...) {
				if e, ok := tolerated[n]; ok {
					return failed("oidc.custom_properties."+n, e)
				}
			}
		}
		return failed("oidc.custom_properties: reading them back", err)
	}
	var notTaken []string
	check := func(n string, wantIncluded bool) error {
		if containsFold(live, n) == wantIncluded {
			return nil
		}
		if e, ok := tolerated[n]; ok {
			return failed("oidc.custom_properties."+n, e)
		}
		notTaken = append(notTaken, "oidc.custom_properties."+n)
		return nil
	}
	for _, n := range o.Add {
		if err := check(n, true); err != nil {
			return err
		}
	}
	for _, n := range o.Delete {
		if err := check(n, false); err != nil {
			return err
		}
	}
	if len(notTaken) > 0 {
		return fmt.Errorf("%w: %s did not take: GitHub still reports the old inclusion list", ErrPartial, strings.Join(notTaken, ", "))
	}
	return nil
}
