resource "github_actions_organization_permissions" "this" {
  enabled_repositories = var.actions.enabled_repositories
  allowed_actions      = var.actions.allowed_actions

  dynamic "allowed_actions_config" {
    for_each = var.actions.selected == null ? [] : [var.actions.selected]
    content {
      github_owned_allowed = allowed_actions_config.value.github_owned_allowed
      verified_allowed     = allowed_actions_config.value.verified_allowed
      patterns_allowed     = allowed_actions_config.value.patterns_allowed
    }
  }
}
