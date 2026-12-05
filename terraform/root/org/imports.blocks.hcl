# Import blocks of terraform/root/org, kept out of the .tf files: OpenTofu
# 1.13 `tofu test` crashes on a root that contains an import block
# (opentofu/opentofu#4776). The engine's Extract writes this file into the
# extracted root as imports_blocks.tf, so every plan and apply has them.
# Covered by TestExtract_WritesImportBlocks and
# TestExtract_ImportBlocksValidate (internal/runner). The locals they use are
# in imports.tf. Move them back once a release >= .opentofu-version fixes
# #4776.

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

import {
  for_each = lookup(local.import_keys, "custom_properties", {})
  to       = module.organization.github_organization_custom_properties.this[each.key]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "rulesets", {})
  to       = module.organization.github_organization_ruleset.this[each.key]
  id       = each.value
}

import {
  for_each = local.import_oidc_subject
  to       = module.organization.github_actions_organization_oidc_subject_claim_customization_template.this[0]
  id       = each.value
}
