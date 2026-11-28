# imports/org.json (written by `github-yaml export`) maps existing org
# resources to their import IDs. Absent file: nothing is imported. Keyed
# entries are kept only for instances the module creates: an import into a
# target that is not configured fails with "Configuration for import target
# does not exist".
#
# Import IDs (provider v6.13.0):
#   settings            organization ID (numeric)
#   memberships         <org>:<login>
#   teams               team ID or team name
#   team_members        team slug or team ID
#   runner_groups       runner group ID (numeric)
#   actions_permissions organization name

locals {
  imports_path = "${var.config_dir}/imports/org.json"
  imports_raw  = jsondecode(fileexists(local.imports_path) ? file(local.imports_path) : "{}")

  # Always one instance in the module.
  import_single = ["settings", "actions_permissions"]

  import_instance_keys = {
    memberships   = keys(local.members)
    teams         = keys(local.teams)
    team_members  = [for slug, t in local.teams : slug if length(merge(lookup(t, "members", null))) > 0]
    runner_groups = keys(local.runner_groups)
  }

  # Logins and slugs are case-insensitive on GitHub: an entry for these keys
  # matches its configured key whatever the case, and is re-keyed to it
  # (lower(key) -> configured keys; [0] because the module guard rejects
  # case-variant duplicates anyway).
  import_case_insensitive = ["memberships", "team_members"]
  import_wanted_lc = {
    for k, wanted in local.import_instance_keys : k => { for w in wanted : lower(w) => w... }
  }

  import_keys = merge(
    { for k in local.import_single : k => local.imports_raw[k] if contains(keys(local.imports_raw), k) },
    {
      for k, wanted in local.import_instance_keys : k => {
        for name, id in local.imports_raw[k] : name => id if contains(wanted, name)
      } if contains(keys(local.imports_raw), k) && !contains(local.import_case_insensitive, k)
    },
    {
      for k in local.import_case_insensitive : k => {
        for name, id in local.imports_raw[k] : local.import_wanted_lc[k][lower(name)][0] => id
        if contains(keys(local.import_wanted_lc[k]), lower(name))
      } if contains(keys(local.imports_raw), k)
    },
  )

  # 0/1 maps for the singular targets.
  import_one = { for k in local.import_single : k => { for id in compact([lookup(local.import_keys, k, "")]) : k => id } }
}

output "import_keys" {
  description = "Import map after filtering to the effective config (debug)."
  value       = local.import_keys
}

import {
  for_each = local.import_one.settings
  to       = module.organization.github_organization_settings.this
  id       = each.value
}

import {
  for_each = local.import_one.actions_permissions
  to       = module.organization.github_actions_organization_permissions.this
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "memberships", {})
  to       = module.organization.github_membership.this[each.key]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "teams", {})
  to       = module.organization.github_team.this[each.key]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "team_members", {})
  to       = module.organization.github_team_members.this[each.key]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "runner_groups", {})
  to       = module.organization.github_actions_runner_group.this[each.key]
  id       = each.value
}
