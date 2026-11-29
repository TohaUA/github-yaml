# Repository rulesets, keyed by name. Import ID: "<repo>:<ruleset_id>".
# Module defaults (a ruleset has no GitHub default; these match the YAML
# example): target branch, enforcement active, include ["~DEFAULT_BRANCH"],
# exclude []. Bypass actors pass through verbatim.
locals {
  # rules = null behaves like rules = {} (every rule unset).
  ruleset_rules = {
    for k, r in local.c.rulesets : k => r.rules != null ? r.rules : {
      creation                      = null
      update                        = null
      update_allows_fetch_and_merge = null
      deletion                      = null
      non_fast_forward              = null
      required_linear_history       = null
      required_signatures           = null
      pull_request                  = null
      required_checks               = null
    }
  }
}

resource "github_repository_ruleset" "this" {
  for_each = local.c.rulesets

  repository  = github_repository.this.name
  name        = each.key
  target      = coalesce(each.value.target, "branch")
  enforcement = coalesce(each.value.enforcement, "active")

  dynamic "bypass_actors" {
    for_each = coalesce(each.value.bypass, [])
    content {
      actor_type  = bypass_actors.value.actor_type
      actor_id    = bypass_actors.value.actor_id
      bypass_mode = bypass_actors.value.mode
    }
  }

  conditions {
    ref_name {
      include = coalesce(each.value.include, ["~DEFAULT_BRANCH"])
      exclude = coalesce(each.value.exclude, [])
    }
  }

  rules {
    creation                      = local.ruleset_rules[each.key].creation
    update                        = local.ruleset_rules[each.key].update
    update_allows_fetch_and_merge = local.ruleset_rules[each.key].update_allows_fetch_and_merge
    deletion                      = local.ruleset_rules[each.key].deletion
    non_fast_forward              = local.ruleset_rules[each.key].non_fast_forward
    required_linear_history       = local.ruleset_rules[each.key].required_linear_history
    required_signatures           = local.ruleset_rules[each.key].required_signatures

    dynamic "pull_request" {
      for_each = local.ruleset_rules[each.key].pull_request == null ? [] : [local.ruleset_rules[each.key].pull_request]
      content {
        required_approving_review_count   = pull_request.value.required_approvals
        dismiss_stale_reviews_on_push     = pull_request.value.dismiss_stale
        require_code_owner_review         = pull_request.value.code_owner_review
        require_last_push_approval        = pull_request.value.last_push_approval
        required_review_thread_resolution = pull_request.value.resolve_threads
      }
    }

    dynamic "required_status_checks" {
      for_each = local.ruleset_rules[each.key].required_checks == null ? [] : [local.ruleset_rules[each.key].required_checks]
      content {
        strict_required_status_checks_policy = required_status_checks.value.strict

        dynamic "required_check" {
          for_each = required_status_checks.value.checks
          content {
            context        = required_check.value.context
            integration_id = required_check.value.integration_id
          }
        }
      }
    }
  }

  # Rules and options the contract has no keys for (export reports each one
  # GitHub returns as not modeled): kept as GitHub has them. Every rule
  # block is optional in v6.13.0, so without this an apply would plan a
  # live merge queue, pattern or file rule, a reviewer rule or
  # do_not_enforce_on_create away.
  lifecycle {
    ignore_changes = [
      rules[0].branch_name_pattern,
      rules[0].tag_name_pattern,
      rules[0].commit_message_pattern,
      rules[0].commit_author_email_pattern,
      rules[0].committer_email_pattern,
      rules[0].copilot_code_review,
      rules[0].file_path_restriction,
      rules[0].file_extension_restriction,
      rules[0].max_file_size,
      rules[0].max_file_path_length,
      rules[0].merge_queue,
      rules[0].required_deployments,
      rules[0].required_code_scanning,
      rules[0].pull_request[0].required_reviewers,
      rules[0].required_status_checks[0].do_not_enforce_on_create,
    ]
  }
}
