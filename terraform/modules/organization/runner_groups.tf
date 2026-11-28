# The built-in Default group is rejected by terraform_data.guard (README).
resource "github_actions_runner_group" "this" {
  for_each = var.runner_groups

  name                       = each.key
  visibility                 = each.value.visibility
  allows_public_repositories = each.value.allows_public_repositories
  restricted_to_workflows    = each.value.restricted_to_workflows
  selected_workflows         = each.value.selected_workflows
  # The provider rejects selected_repository_ids unless visibility is selected.
  selected_repository_ids = each.value.visibility == "selected" ? lookup(var.runner_group_repository_ids, each.key, []) : null

  depends_on = [terraform_data.guard]
}
