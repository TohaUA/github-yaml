# With Actions disabled (enabled_repositories none) GitHub returns no
# allowed_actions and Read stores "", so the module passes null then, as the
# repository module does (modules/repository/actions.tf).
resource "github_actions_organization_permissions" "this" {
  enabled_repositories = var.actions.enabled_repositories
  allowed_actions      = var.actions.enabled_repositories == "none" ? null : var.actions.allowed_actions

  dynamic "allowed_actions_config" {
    for_each = var.actions.selected == null ? [] : [var.actions.selected]
    content {
      github_owned_allowed = allowed_actions_config.value.github_owned_allowed
      verified_allowed     = allowed_actions_config.value.verified_allowed
      patterns_allowed     = allowed_actions_config.value.patterns_allowed
    }
  }

  # The repository list of enabled_repositories selected is not modeled
  # (export reports it): Read fills it from the live org and the provider's
  # update sends the planned list, which ignore_changes keeps as GitHub has
  # it (v6.13.0 resource_github_actions_organization_permissions.go).
  lifecycle {
    ignore_changes = [enabled_repositories_config]
  }
}
