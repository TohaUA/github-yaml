# Authoritative collaborators and teams. access = null: not managed (no
# resource). access = {} or empty maps: managed and empty. Team blocks only for
# org owners (var.config validation rejects teams for user owners).
# Import ID: "<repo>".
resource "github_repository_collaborators" "this" {
  count = local.c.access == null ? 0 : 1

  repository = github_repository.this.name

  dynamic "user" {
    for_each = coalesce(local.c.access.collaborators, {})
    content {
      username   = user.key
      permission = user.value
    }
  }

  dynamic "team" {
    for_each = var.owner_kind == "org" ? coalesce(local.c.access.teams, {}) : {}
    content {
      team_id    = team.key
      permission = team.value
    }
  }
}
