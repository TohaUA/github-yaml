# GitHub logins are case-insensitive, so every comparison is on lower().
locals {
  # lower(login) -> roles; the grouping (...) keeps case-variant duplicates.
  members_lc = { for k, v in var.members : lower(k) => v... }

  member_case_duplicates = [for lk, roles in local.members_lc : lk if length(roles) > 1]
  # The org root re-keys case-variant live teams and runner groups to the
  # YAML key under lower(), so two YAML keys that differ only in case would
  # be ambiguous.
  team_slug_case_duplicates    = [for lk, slugs in { for k in keys(var.teams) : lower(k) => k... } : lk if length(slugs) > 1]
  runner_group_case_duplicates = [for lk, names in { for k in keys(var.runner_groups) : lower(k) => k... } : lk if length(names) > 1]
  # GitHub matches custom property names case-insensitively (verified
  # against the GitHub REST API on 2026-12-05), so two names that differ
  # only in case would be one property.
  custom_property_case_duplicates = [for lk, names in { for k in keys(var.custom_properties) : lower(k) => k... } : lk if length(names) > 1]
  # GitHub refuses an org ruleset name that differs from an existing one
  # only in case (verified against the GitHub REST API on 2026-12-05: 422
  # "Name must be unique"), so the second would fail at apply.
  ruleset_case_duplicates = [for lk, names in { for k in keys(var.rulesets) : lower(k) => k... } : lk if length(names) > 1]
  team_case_duplicates = flatten([
    for slug, t in var.teams : [
      for lk, roles in { for k, v in t.members : lower(k) => v... } : "${slug}: ${lk}" if length(roles) > 1
    ]
  ])

  protected_missing = [for a in var.protected_admins : a if !contains(keys(local.members_lc), lower(a))]
  protected_demoted = [for a in var.protected_admins : a if anytrue([for r in lookup(local.members_lc, lower(a), []) : r != "admin"])]
  # GitHub runner group names are case-insensitive.
  default_runner_group = [for n in keys(var.runner_groups) : n if lower(n) == "default"]
}

# Plan-time guard; nothing else is planned when it fails.
resource "terraform_data" "guard" {
  lifecycle {
    precondition {
      condition     = length(local.member_case_duplicates) == 0
      error_message = "members.yaml lists logins that differ only in case (GitHub logins are case-insensitive): ${join(", ", local.member_case_duplicates)}."
    }
    precondition {
      condition     = length(local.team_case_duplicates) == 0
      error_message = "teams.yaml team members differ only in case: ${join(", ", local.team_case_duplicates)}."
    }
    precondition {
      condition     = length(local.team_slug_case_duplicates) == 0
      error_message = "teams.yaml lists team slugs that differ only in case: ${join(", ", local.team_slug_case_duplicates)}."
    }
    precondition {
      condition     = length(local.runner_group_case_duplicates) == 0
      error_message = "runner-groups.yaml lists group names that differ only in case: ${join(", ", local.runner_group_case_duplicates)}."
    }
    precondition {
      condition     = length(local.custom_property_case_duplicates) == 0
      error_message = "custom-properties.yaml lists property names that differ only in case: ${join(", ", local.custom_property_case_duplicates)}."
    }
    precondition {
      condition     = length(local.ruleset_case_duplicates) == 0
      error_message = "rulesets.yaml lists ruleset names that differ only in case (GitHub requires org ruleset names to be unique ignoring case): ${join(", ", local.ruleset_case_duplicates)}."
    }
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
# update, not a remove + re-invite. Members are authoritative:
# downgrade_on_destroy = false, so removing a login revokes the membership
# (v6.13.0 resource_github_membership.go:191-196). Protected admins cannot be
# removed: terraform_data.guard fails the plan first.
resource "github_membership" "this" {
  for_each = var.members

  username             = each.key
  role                 = each.value
  downgrade_on_destroy = false

  depends_on = [terraform_data.guard]
}
