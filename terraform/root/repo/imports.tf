# var.imports_file (resolved from live GitHub by `github-yaml plan` into
# .plans/imports/repos/<repo>.json) maps resources of an existing repository
# to their import IDs. {} for a repository GitHub does not have: nothing is
# imported, the repository is created. Only entries whose key exists in the
# effective config are kept: an import into a target that is not configured
# fails with "Configuration for import target does not exist". Keys compare
# exactly (environment, ruleset and deploy key names are case-sensitive;
# variable names are uppercase by schema). Every live object of a keyed
# section the filter drops is listed in output.unmanaged; a dropped
# collaborators entry (access: null) is not.

locals {
  imports_raw = jsondecode(file(var.imports_file))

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

  # Live objects of the keyed sections that the YAML does not declare.
  unmanaged = sort(flatten([
    for k in keys(local.import_instance_keys) : [
      for name in keys(lookup(local.imports_raw, k, {})) : "${k}[${name}]"
      if !contains(keys(lookup(local.import_keys, k, {})), name)
    ]
  ]))
}

output "import_keys" {
  description = "Import map after filtering to the effective config (debug). It changes whenever resolution finds a newly created object; gates ignore output changes."
  value       = local.import_keys
}

output "unmanaged" {
  description = "Sorted <section>[<key>] of every live object of a keyed section (rulesets, branch_protections, deploy_keys, variables, environments, deployment_policies) that the YAML does not declare."
  value       = local.unmanaged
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
