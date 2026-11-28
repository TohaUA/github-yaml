# Classic branch protection, keyed by pattern (adoption only; new rules belong
# in rulesets). Import ID: "<repo>:<pattern>". repository_id is the node ID
# because the importer stores the node ID and the attribute is ForceNew.
resource "github_branch_protection" "this" {
  for_each = local.c.branch_protections

  repository_id           = github_repository.this.node_id
  pattern                 = each.key
  enforce_admins          = each.value.enforce_admins
  require_signed_commits  = each.value.require_signed_commits
  required_linear_history = each.value.required_linear_history
  allows_deletions        = each.value.allows_deletions
  allows_force_pushes     = each.value.allows_force_pushes

  dynamic "required_status_checks" {
    for_each = each.value.required_status_checks == null ? [] : [each.value.required_status_checks]
    content {
      strict   = required_status_checks.value.strict
      contexts = required_status_checks.value.contexts
    }
  }

  dynamic "required_pull_request_reviews" {
    for_each = each.value.required_pull_request_reviews == null ? [] : [each.value.required_pull_request_reviews]
    content {
      required_approving_review_count = required_pull_request_reviews.value.required_approving_review_count
      dismiss_stale_reviews           = required_pull_request_reviews.value.dismiss_stale_reviews
      require_code_owner_reviews      = required_pull_request_reviews.value.require_code_owner_reviews
      require_last_push_approval      = required_pull_request_reviews.value.require_last_push_approval
    }
  }
}
