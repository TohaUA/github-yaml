# org.yaml oidc.subject_claims: the organization's Actions OIDC subject
# (sub) claim template. One PUT /orgs/{org}/actions/oidc/customization/sub
# with include_claim_keys, in order; create and update are the same call.
# Opt-in: without the key there is no instance, and the template GitHub has
# is neither read nor changed. Provider v6.13.0 deletes the instance by
# setting the template to ["repo", "context"]
# (resource_github_actions_organization_oidc_subject_claim_customization_template.go
# Delete), so the engine never plans that delete: when the key is removed,
# the org stack plans in a copy of the root without this file (and without
# the oidc_subject_claims output) whose removed block forgets the resource
# (internal/runner/stackroot.go). Cloud trust policies match on sub, so the
# engine classifies any create, update or delete of it as
# unsafe(oidc-claims-changed).
#
# oidc.custom_properties (the custom property inclusion list) is not here:
# provider v6.13.0 has no resource for it, and the engine's REST step
# applies it after OpenTofu (internal/apistep).
resource "github_actions_organization_oidc_subject_claim_customization_template" "this" {
  count = var.oidc.subject_claims == null ? 0 : 1

  include_claim_keys = var.oidc.subject_claims
}
