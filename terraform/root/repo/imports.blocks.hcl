# Import blocks of terraform/root/repo, kept out of the .tf files: OpenTofu
# 1.13 `tofu test` crashes on a root that contains an import block
# (opentofu/opentofu#4776). The engine's Extract writes this file into the
# extracted root as imports_blocks.tf, so every plan and apply has them.
# Covered by TestExtract_WritesImportBlocks and
# TestExtract_ImportBlocksValidate (internal/runner). The locals they use are
# in imports.tf. Move them back once a release >= .opentofu-version fixes
# #4776.

import {
  for_each = local.import_one.repository
  to       = module.repository.github_repository.this
  id       = each.value
}

import {
  for_each = local.import_one.branch_default
  to       = module.repository.github_branch_default.this[0]
  id       = each.value
}

import {
  for_each = local.import_one.collaborators
  to       = module.repository.github_repository_collaborators.this[0]
  id       = each.value
}

import {
  for_each = local.import_one.labels
  to       = module.repository.github_issue_labels.this[0]
  id       = each.value
}

import {
  for_each = local.import_one.vulnerability_alerts
  to       = module.repository.github_repository_vulnerability_alerts.this[0]
  id       = each.value
}

import {
  for_each = local.import_one.pages
  to       = module.repository.github_repository_pages.this[0]
  id       = each.value
}

import {
  for_each = local.import_one.dependabot_security_updates
  to       = module.repository.github_repository_dependabot_security_updates.this[0]
  id       = each.value
}

import {
  for_each = local.import_one.actions_permissions
  to       = module.repository.github_actions_repository_permissions.this[0]
  id       = each.value
}

import {
  for_each = local.import_one.workflow_permissions
  to       = module.repository.github_workflow_repository_permissions.this[0]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "rulesets", {})
  to       = module.repository.github_repository_ruleset.this[each.key]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "branch_protections", {})
  to       = module.repository.github_branch_protection.this[each.key]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "deploy_keys", {})
  to       = module.repository.github_repository_deploy_key.this[each.key]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "variables", {})
  to       = module.repository.github_actions_variable.this[each.key]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "environments", {})
  to       = module.repository.github_repository_environment.this[each.key]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "deployment_policies", {})
  to       = module.repository.github_repository_environment_deployment_policy.this[each.key]
  id       = each.value
}

import {
  for_each = lookup(local.import_keys, "custom_properties", {})
  to       = module.repository.github_repository_custom_property.this[each.key]
  id       = each.value
}
