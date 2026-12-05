# Organization-level custom property definitions (custom-properties.yaml).
# One PUT /orgs/{org}/properties/schema/{name} per definition; create and
# update are the same call. Deleting a definition clears that property's
# values on every repository.
#
# value_type cannot change on GitHub (verified against the GitHub REST API
# on 2026-12-05: a PUT with another value_type returns 422 "Unable to save
# '<name>'. Value type cannot be changed.", with and without repository
# values), but provider v6.13.0 plans it in place (it is not ForceNew in
# resource_github_organization_custom_properties.go), so such an update
# would fail at apply. The engine plans a type change as a replace instead:
# it passes -replace for every definition whose YAML value_type differs from
# the live one (typeChangeReplaces, internal/runner). The delete clears the
# property's values on every repository until the repo stacks set them
# again. A lifecycle replace_triggered_by is not used: creating its trigger
# counts as a change, so every definition being imported would be replaced.
#
# Every argument is set, so the YAML is complete:
#   - allowed_values is [] for the non-select types: Read sets it from the
#     API's allowed_values, which a non-select definition does not have.
#   - default_value is "" when unset: Create always sends default_value, ""
#     when the config has none, and Read stores "" when GitHub reports none
#     (DefaultValueString of null). A default needs required: true (the
#     variable's validation): GitHub refuses one on a definition that is not
#     required (verified against the GitHub REST API on 2026-12-05: 422
#     "Validation failed: Default value must be empty").
#   - description is "" when unset, for the same reason.
#   - values_editable_by is the exception: null when unset, so nothing is
#     sent (Create sends it only when set, d.GetOk) and, the argument being
#     Optional+Computed, the value in state (GitHub's) is kept. GitHub always
#     returns the field, org_actors for a definition created without it
#     (verified against the GitHub REST API on 2026-12-05).
#
# GitHub matches property names case-insensitively (verified against the
# GitHub REST API on 2026-12-05: GET /orgs/{org}/properties/schema/{NAME} in
# another case returns the property, spelled as created). Two names that
# differ only in case fail terraform_data.guard, and the engine refuses a
# YAML name that differs from the live one only in case (checkPropertyCase,
# internal/runner).
resource "github_organization_custom_properties" "this" {
  for_each = var.custom_properties

  property_name      = each.key
  value_type         = each.value.value_type
  allowed_values     = coalesce(each.value.allowed_values, [])
  required           = each.value.required
  default_value      = each.value.default_value == null ? "" : each.value.default_value
  description        = each.value.description
  values_editable_by = each.value.values_editable_by

  depends_on = [terraform_data.guard]
}
