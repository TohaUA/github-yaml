# imports/<repo>.json (written by `github-yaml export`) maps resources of an
# existing repository to their import IDs. Absent file: nothing is imported,
# the repository is created. Only entries whose key exists in the effective
# config are kept: an import into a target that is not configured fails with
# "Configuration for import target does not exist".

locals {
  imports_path = "${var.config_dir}/imports/${var.repo}.json"
  imports_raw  = jsondecode(fileexists(local.imports_path) ? file(local.imports_path) : "{}")

  # Always one instance in the module.
  import_single = ["repository", "branch_default", "dependabot_security_updates", "actions_permissions", "workflow_permissions"]

  # Instance keys the module creates, per keyed import entry.
  import_instance_keys = {
    rulesets           = keys(lookup(local.effective, "rulesets", {}))
    branch_protections = keys(lookup(local.effective, "branch_protections", {}))
    deploy_keys        = keys(lookup(local.effective, "deploy_keys", {}))
    variables          = keys(lookup(local.effective, "variables", {}))
    environments       = keys(lookup(local.effective, "environments", {}))
    deployment_policies = flatten([
      for env, patterns in lookup(local.effective, "environment_branch_patterns", {}) : [for p in patterns : "${env}/${p}"]
    ])
  }

  import_keys = merge(
    { for k in local.import_single : k => local.imports_raw[k] if contains(keys(local.imports_raw), k) },
    # access = null leaves collaborators unmanaged (no instance).
    { for k in ["collaborators"] : k => local.imports_raw[k] if contains(keys(local.imports_raw), k) && lookup(local.effective, "access", null) != null },
    {
      for k, wanted in local.import_instance_keys : k => {
        for name, id in local.imports_raw[k] : name => id if contains(wanted, name)
      } if contains(keys(local.imports_raw), k)
    },
  )

  # 0/1 maps for the singular targets.
  import_one = { for k in concat(local.import_single, ["collaborators"]) : k => { for id in compact([lookup(local.import_keys, k, "")]) : k => id } }
}

output "import_keys" {
  description = "Import map after filtering to the effective config (debug)."
  value       = local.import_keys
}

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
