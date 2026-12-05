# Organization rulesets (rulesets.yaml), branch and tag targets, keyed by
# name. Import ID: the ruleset ID (numeric). Push rulesets are not managed.
# The body mirrors the repository module's rulesets.tf, with the org
# resource's rule set (provider v6.13.0 github_organization_ruleset.rules
# has no update_allows_fetch_and_merge, merge_queue or required_deployments:
# a live ruleset with one of those is never imported, see
# internal/imports OrgRulesets)
# and one repository condition: repository_property (source custom) or
# repository_name. Defaults (variables.tf): target branch, enforcement
# active, include ["~DEFAULT_BRANCH"], exclude []. Bypass actors pass
# through verbatim; an actor without an ID (OrganizationAdmin) sends null,
# which the provider sends as no ID and reads back as 0, a value its
# bypass_actors diff treats as unchanged.
#
# GitHub requires org ruleset names to be unique ignoring case (verified
# against the GitHub REST API on 2026-12-05: creating "GHYAML-PROBE" next to
# "ghyaml-probe" returned 422 "Name must be unique"): two names that differ
# only in case fail terraform_data.guard, and the engine refuses a name that
# differs from a live one only in case before the root runs.
locals {
  # A condition's property name is sent as written: GitHub matches it
  # exactly (verified against the GitHub REST API on 2026-12-05: "PROJECT"
  # for a property defined as "project" returned 422 "Invalid property
  # 'PROJECT' with source 'custom'"), and validate refuses one spelled
  # otherwise than custom-properties.yaml.
  # rules = {} behaves like every rule unset.
  ruleset_property_conditions = {
    for k, r in var.rulesets : k => {
      for side in ["include", "exclude"] : side => [
        for c in r.repositories.properties[side] : {
          name            = c.name
          property_values = c.values
          source          = "custom"
        }
      ]
    } if r.repositories.properties != null
  }
}

resource "github_organization_ruleset" "this" {
  for_each = var.rulesets

  name        = each.key
  target      = each.value.target
  enforcement = each.value.enforcement

  dynamic "bypass_actors" {
    for_each = each.value.bypass
    content {
      actor_type  = bypass_actors.value.actor_type
      actor_id    = bypass_actors.value.actor_id
      bypass_mode = bypass_actors.value.mode
    }
  }

  conditions {
    ref_name {
      include = each.value.include
      exclude = each.value.exclude
    }

    # Sent in YAML order, conditions and property_values both, never
    # sorted: provider v6.13.0 stores them as ordered lists. Verified
    # against the GitHub REST API on 2026-12-05: GitHub returned
    # property_values in the order sent (["libs","kits"] read back as
    # ["libs","kits"]) and the include conditions as sent. Export writes
    # GitHub's order, so adoption plans no reorder; a YAML list in another
    # order than GitHub's plans one.
    dynamic "repository_property" {
      for_each = each.value.repositories.properties == null ? [] : [local.ruleset_property_conditions[each.key]]
      content {
        include = repository_property.value.include
        exclude = repository_property.value.exclude
      }
    }

    dynamic "repository_name" {
      for_each = each.value.repositories.names == null ? [] : [each.value.repositories.names]
      content {
        include   = repository_name.value.include
        exclude   = repository_name.value.exclude
        protected = repository_name.value.protected
      }
    }
  }

  rules {
    creation                = each.value.rules.creation
    update                  = each.value.rules.update
    deletion                = each.value.rules.deletion
    non_fast_forward        = each.value.rules.non_fast_forward
    required_linear_history = each.value.rules.required_linear_history
    required_signatures     = each.value.rules.required_signatures

    dynamic "pull_request" {
      for_each = each.value.rules.pull_request == null ? [] : [each.value.rules.pull_request]
      content {
        required_approving_review_count   = pull_request.value.required_approvals
        dismiss_stale_reviews_on_push     = pull_request.value.dismiss_stale
        require_code_owner_review         = pull_request.value.code_owner_review
        require_last_push_approval        = pull_request.value.last_push_approval
        required_review_thread_resolution = pull_request.value.resolve_threads
      }
    }

    dynamic "required_status_checks" {
      for_each = each.value.rules.required_checks == null ? [] : [each.value.rules.required_checks]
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
  # GitHub returns as not managed): kept as GitHub has them. Every rule
  # block is optional in v6.13.0, so without this an apply would plan a
  # live pattern or file rule, a reviewer, code scanning, Copilot review or
  # required workflows rule, or do_not_enforce_on_create away.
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
      rules[0].required_code_scanning,
      rules[0].required_workflows,
      rules[0].pull_request[0].required_reviewers,
      rules[0].required_status_checks[0].do_not_enforce_on_create,
    ]
  }

  # A property condition names a definition this module may be creating in
  # the same apply.
  depends_on = [terraform_data.guard, github_organization_custom_properties.this]
}
