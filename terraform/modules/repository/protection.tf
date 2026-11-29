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

  # Not modeled (export reports each non-default value as unsupported): kept
  # as GitHub has them. They are optional and not computed in v6.13.0, so
  # without this every apply would plan them back to false or empty, which
  # unlocks a locked branch and drops push restrictions and bypassers.
  lifecycle {
    ignore_changes = [
      require_conversation_resolution,
      lock_branch,
      force_push_bypassers,
      restrict_pushes,
      required_pull_request_reviews[0].dismissal_restrictions,
      required_pull_request_reviews[0].restrict_dismissals,
      required_pull_request_reviews[0].pull_request_bypassers,
    ]
  }
}
