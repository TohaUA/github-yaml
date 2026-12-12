# Custom property values (orgs only), keyed by property name. Import ID:
# "<owner>:<repo>:<property>" (provider v6.13.0
# resource_github_repository_custom_property.go). property_name and
# property_type are ForceNew, so a type change in org/custom-properties.yaml
# replaces every value of that property (the org stack replaces the
# definition, which clears them: GitHub cannot change a type in place).
# Read drops the instance when the repository has no value; delete writes
# null.
#
# A value of a property removed from org/custom-properties.yaml is forgotten,
# not deleted (the org deletes the definition, which clears its values): the
# engine plans such a stack in a per-stack root copy that moves the instance
# to forgotten and removes it with destroy = false (internal/runner
# stackroot.go).
#
# Archived repositories are managed like any other: GitHub accepts property
# value writes on an archived repository (verified against the GitHub REST
# API on 2026-12-05).
resource "github_repository_custom_property" "this" {
  for_each = local.c.custom_properties

  repository     = github_repository.this.name
  property_name  = each.key
  property_type  = var.custom_property_types[each.key]
  property_value = each.value
}
