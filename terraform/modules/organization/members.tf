locals {
  protected_missing = [for a in var.protected_admins : a if !contains(keys(var.members), a)]
  protected_demoted = [for a in var.protected_admins : a if lookup(var.members, a, "admin") != "admin"]
  # GitHub runner group names are case-insensitive.
  default_runner_group = [for n in keys(var.runner_groups) : n if lower(n) == "default"]
}

# Plan-time guard; nothing else is planned when it fails.
resource "terraform_data" "guard" {
  lifecycle {
    precondition {
      condition     = length(local.protected_missing) == 0
      error_message = "Protected admins missing from members.yaml: ${join(", ", local.protected_missing)}."
    }
    precondition {
      condition     = length(local.protected_demoted) == 0
      error_message = "Protected admins must stay admin in members.yaml: ${join(", ", local.protected_demoted)}."
    }
    precondition {
      condition     = length(local.default_runner_group) == 0
      error_message = "runner-groups.yaml must not list the built-in Default group (${join(", ", local.default_runner_group)}); it is not managed."
    }
  }
}

# One instance per login, role as an attribute: a role change is an in-place
# update, not a remove + re-invite. downgrade_on_destroy: the provider's
# delete never removes a user. It downgrades an admin to member and leaves a
# member as is (v6.13.0 resource_github_membership.go:139-190). See the README.
resource "github_membership" "this" {
  for_each = var.members

  username             = each.key
  role                 = each.value
  downgrade_on_destroy = true

  depends_on = [terraform_data.guard]
}
