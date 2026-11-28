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
}
