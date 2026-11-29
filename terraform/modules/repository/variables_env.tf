# Actions variables (non-secret), keyed by name. Import ID: "<repo>:<name>".
resource "github_actions_variable" "this" {
  for_each = local.c.variables

  repository    = github_repository.this.name
  variable_name = each.key
  value         = each.value
}

locals {
  # branch_policy -> deployment_branch_policy; none or unset = no block.
  branch_policy_block = {
    protected = { protected_branches = true, custom_branch_policies = false }
    custom    = { protected_branches = false, custom_branch_policies = true }
  }

  deployment_policies = merge([
    for env, patterns in local.c.environment_branch_patterns : {
      for p in patterns : "${env}/${p}" => { environment = env, pattern = p }
    }
  ]...)
}

# Environments, keyed by name. Import ID: "<repo>:<env>" (":" in the name
# escaped as "??").
resource "github_repository_environment" "this" {
  for_each = local.c.environments

  repository  = github_repository.this.name
  environment = each.key
  wait_timer  = each.value.wait_timer

  dynamic "deployment_branch_policy" {
    for_each = contains(keys(local.branch_policy_block), coalesce(each.value.branch_policy, "none")) ? [local.branch_policy_block[each.value.branch_policy]] : []
    content {
      protected_branches     = deployment_branch_policy.value.protected_branches
      custom_branch_policies = deployment_branch_policy.value.custom_branch_policies
    }
  }

  # Not modeled (export reports required reviewers and can_admins_bypass
  # false as unsupported): kept as GitHub has them. Without this, every apply
  # would plan reviewers away and can_admins_bypass back to the provider
  # default (true).
  lifecycle {
    ignore_changes = [reviewers, prevent_self_review, can_admins_bypass]
  }
}

# Branch patterns of custom-policy environments, keyed "<env>/<pattern>".
# Import ID: "<repo>:<env>:<policy_id>".
resource "github_repository_environment_deployment_policy" "this" {
  for_each = local.deployment_policies

  repository     = github_repository.this.name
  environment    = github_repository_environment.this[each.value.environment].environment
  branch_pattern = each.value.pattern
}
