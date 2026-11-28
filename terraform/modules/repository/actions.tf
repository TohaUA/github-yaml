# Actions permissions. Import ID: "<repo>". The provider sends allowed_actions
# only when Actions is enabled and reads back none when disabled, so the
# module passes null then.
resource "github_actions_repository_permissions" "this" {
  count = 1

  repository      = github_repository.this.name
  enabled         = local.c.actions.enabled
  allowed_actions = local.c.actions.enabled ? local.c.actions.allowed : null
}

# GITHUB_TOKEN default permissions and PR approval. Import ID: "<repo>".
resource "github_workflow_repository_permissions" "this" {
  count = 1

  repository                       = github_repository.this.name
  default_workflow_permissions     = local.c.actions.default_token
  can_approve_pull_request_reviews = local.c.actions.can_approve_prs
}
