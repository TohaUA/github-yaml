mock_provider "github" {}

variables {
  name       = "demo"
  owner_kind = "user"
}

run "ruleset_maps_rules" {
  command = plan

  variables {
    config = {
      rulesets = {
        main = {
          bypass = [{ actor_type = "RepositoryRole", actor_id = 5, mode = "always" }]
          rules = {
            deletion     = true
            pull_request = { required_approvals = 1 }
            required_checks = {
              strict = true
              checks = [{ context = "ci" }]
            }
          }
        }
      }
    }
  }

  assert {
    condition     = github_repository_ruleset.this["main"].name == "main"
    error_message = "ruleset name must be the map key"
  }
  assert {
    condition     = github_repository_ruleset.this["main"].enforcement == "active"
    error_message = "enforcement must default to active"
  }
  assert {
    condition     = github_repository_ruleset.this["main"].target == "branch"
    error_message = "target must default to branch"
  }
  assert {
    condition     = github_repository_ruleset.this["main"].conditions[0].ref_name[0].include == tolist(["~DEFAULT_BRANCH"])
    error_message = "include must default to ~DEFAULT_BRANCH and map to conditions.ref_name"
  }
  assert {
    condition     = length(github_repository_ruleset.this["main"].conditions[0].ref_name[0].exclude) == 0
    error_message = "exclude must default to empty"
  }
  assert {
    condition     = github_repository_ruleset.this["main"].rules[0].pull_request[0].required_approving_review_count == 1
    error_message = "required_approvals must map to required_approving_review_count"
  }
  assert {
    condition     = github_repository_ruleset.this["main"].rules[0].deletion == true
    error_message = "deletion must pass through"
  }
  assert {
    condition     = [for c in github_repository_ruleset.this["main"].rules[0].required_status_checks[0].required_check : c.context] == ["ci"]
    error_message = "status check ci must be planned"
  }
  assert {
    condition     = github_repository_ruleset.this["main"].rules[0].required_status_checks[0].strict_required_status_checks_policy == true
    error_message = "required_checks.strict must map to strict_required_status_checks_policy"
  }
  assert {
    condition     = github_repository_ruleset.this["main"].bypass_actors[0].actor_type == "RepositoryRole" && github_repository_ruleset.this["main"].bypass_actors[0].actor_id == 5 && github_repository_ruleset.this["main"].bypass_actors[0].bypass_mode == "always"
    error_message = "bypass actors must pass through verbatim"
  }
}

run "ruleset_creation_and_update_rules" {
  command = plan

  variables {
    config = {
      rulesets = {
        release = {
          target  = "tag"
          include = ["refs/tags/v*"]
          rules   = { creation = true, update = true, update_allows_fetch_and_merge = true, deletion = true }
        }
        plain = {
          rules = { deletion = true }
        }
      }
    }
  }

  assert {
    condition     = github_repository_ruleset.this["release"].rules[0].creation == true && github_repository_ruleset.this["release"].rules[0].update == true
    error_message = "creation and update must be set from the variable"
  }
  assert {
    condition     = github_repository_ruleset.this["release"].rules[0].update_allows_fetch_and_merge == true
    error_message = "update_allows_fetch_and_merge must be set from the variable"
  }
  assert {
    condition     = github_repository_ruleset.this["release"].rules[0].deletion == true
    error_message = "deletion must stay set next to creation and update"
  }
  assert {
    condition     = github_repository_ruleset.this["plain"].rules[0].creation != true && github_repository_ruleset.this["plain"].rules[0].update != true
    error_message = "creation and update must stay unset when absent"
  }
}

run "ruleset_without_optional_rules" {
  command = plan

  variables {
    config = {
      rulesets = {
        tags = { target = "tag", enforcement = "evaluate", include = ["~ALL"], exclude = ["refs/tags/tmp-*"] }
      }
    }
  }

  assert {
    condition     = github_repository_ruleset.this["tags"].target == "tag" && github_repository_ruleset.this["tags"].enforcement == "evaluate"
    error_message = "target and enforcement must pass through"
  }
  assert {
    condition     = github_repository_ruleset.this["tags"].conditions[0].ref_name[0].exclude == tolist(["refs/tags/tmp-*"])
    error_message = "exclude must map to conditions.ref_name.exclude"
  }
  assert {
    condition     = length(github_repository_ruleset.this["tags"].rules[0].pull_request) == 0 && length(github_repository_ruleset.this["tags"].rules[0].required_status_checks) == 0
    error_message = "unset rule blocks must stay absent"
  }
  assert {
    condition     = length(github_repository_ruleset.this["tags"].bypass_actors) == 0
    error_message = "no bypass actors by default"
  }
}

run "classic_protection_from_pattern" {
  command = plan

  variables {
    config = {
      branch_protections = {
        main = {
          enforce_admins                = true
          required_status_checks        = { strict = true, contexts = ["ci"] }
          required_pull_request_reviews = { required_approving_review_count = 1 }
        }
      }
    }
  }

  assert {
    condition     = github_branch_protection.this["main"].pattern == "main"
    error_message = "pattern must be the map key"
  }
  assert {
    condition     = github_branch_protection.this["main"].enforce_admins == true
    error_message = "enforce_admins must pass through"
  }
  assert {
    condition     = github_branch_protection.this["main"].required_status_checks[0].contexts == toset(["ci"])
    error_message = "status check contexts must pass through"
  }
  assert {
    condition     = github_branch_protection.this["main"].required_pull_request_reviews[0].required_approving_review_count == 1
    error_message = "review count must pass through"
  }
}

run "no_children_by_default" {
  command = plan

  variables {
    config = {}
  }

  assert {
    condition     = length(github_repository_ruleset.this) == 0 && length(github_branch_protection.this) == 0
    error_message = "no rulesets or classic protections by default"
  }
  assert {
    condition     = length(github_repository_collaborators.this) == 0
    error_message = "access must be unmanaged by default"
  }
  assert {
    condition     = length(github_repository_deploy_key.this) == 0 && length(github_actions_variable.this) == 0
    error_message = "no deploy keys or variables by default"
  }
  assert {
    condition     = length(github_repository_environment.this) == 0 && length(github_repository_environment_deployment_policy.this) == 0
    error_message = "no environments by default"
  }
  # README defaults table
  assert {
    condition     = github_repository_dependabot_security_updates.this[0].enabled == false
    error_message = "security.dependabot_security_updates must default to false"
  }
  assert {
    condition     = github_actions_repository_permissions.this[0].enabled == true
    error_message = "actions.enabled must default to true"
  }
  assert {
    condition     = github_actions_repository_permissions.this[0].allowed_actions == "all"
    error_message = "actions.allowed must default to all"
  }
  assert {
    condition     = github_workflow_repository_permissions.this[0].default_workflow_permissions == "read"
    error_message = "actions.default_token must default to read"
  }
  assert {
    condition     = github_workflow_repository_permissions.this[0].can_approve_pull_request_reviews == false
    error_message = "actions.can_approve_prs must default to false"
  }
  assert {
    condition     = length(github_repository_pages.this) == 0
    error_message = "pages must be unmanaged by default"
  }
  assert {
    condition     = length(github_repository_vulnerability_alerts.this) == 1
    error_message = "a repository that is not archived manages its Dependabot alerts"
  }
}

run "actions_disabled_omits_allowed" {
  command = plan

  variables {
    config = { actions = { enabled = false, allowed = "local_only" } }
  }

  assert {
    condition     = github_actions_repository_permissions.this[0].enabled == false
    error_message = "actions.enabled must pass through"
  }
  assert {
    condition     = github_actions_repository_permissions.this[0].allowed_actions == null
    error_message = "allowed_actions must be null when Actions is disabled (the provider reads back none)"
  }
}

run "actions_selected_maps_allow_list" {
  command = plan

  variables {
    config = {
      actions = {
        allowed = "selected"
        selected = {
          github_owned_allowed = true
          verified_allowed     = true
          patterns_allowed     = ["acme-org/*"]
        }
      }
    }
  }

  assert {
    condition     = github_actions_repository_permissions.this[0].allowed_actions == "selected"
    error_message = "allowed_actions must be selected"
  }
  assert {
    condition     = github_actions_repository_permissions.this[0].allowed_actions_config[0].github_owned_allowed == true
    error_message = "selected.github_owned_allowed must map to allowed_actions_config"
  }
  assert {
    condition     = github_actions_repository_permissions.this[0].allowed_actions_config[0].verified_allowed == true
    error_message = "selected.verified_allowed must map to allowed_actions_config"
  }
  assert {
    condition     = github_actions_repository_permissions.this[0].allowed_actions_config[0].patterns_allowed == toset(["acme-org/*"])
    error_message = "selected.patterns_allowed must map to allowed_actions_config"
  }
}

run "actions_selected_defaults" {
  command = plan

  variables {
    config = { actions = { allowed = "selected", selected = { github_owned_allowed = false } } }
  }

  assert {
    condition     = github_actions_repository_permissions.this[0].allowed_actions_config[0].verified_allowed == false
    error_message = "selected.verified_allowed must default to false"
  }
  assert {
    condition     = length(github_actions_repository_permissions.this[0].allowed_actions_config[0].patterns_allowed) == 0
    error_message = "selected.patterns_allowed must default to empty"
  }
}

run "actions_selected_without_list_sends_none" {
  command = plan

  variables {
    config = { actions = { allowed = "selected" } }
  }

  assert {
    condition     = length(github_actions_repository_permissions.this[0].allowed_actions_config) == 0
    error_message = "no allow-list block without actions.selected"
  }
}

run "actions_selected_requires_allowed_selected" {
  command = plan

  variables {
    config = { actions = { allowed = "all", selected = { github_owned_allowed = true } } }
  }

  expect_failures = [var.config]
}

run "user_owner_rejects_teams" {
  command = plan

  variables {
    config = { access = { teams = { x = "push" } } }
  }

  expect_failures = [var.config]
}

run "null_access_is_unmanaged" {
  command = plan

  variables {
    config = { access = null }
  }

  assert {
    condition     = length(github_repository_collaborators.this) == 0
    error_message = "access = null must not manage collaborators"
  }
}

run "empty_access_is_authoritative" {
  command = plan

  variables {
    config = { access = { collaborators = {}, teams = {} } }
  }

  assert {
    condition     = length(github_repository_collaborators.this) == 1
    error_message = "access with empty maps must manage an empty collaborator set"
  }
  assert {
    condition     = length(github_repository_collaborators.this[0].user) == 0 && length(github_repository_collaborators.this[0].team) == 0
    error_message = "empty access must plan no users and no teams"
  }
}

run "org_access_has_teams" {
  command = plan

  variables {
    owner_kind = "org"
    config = {
      access = {
        collaborators = { jdoe = "maintain" }
        teams         = { maintainers = "push" }
      }
    }
  }

  assert {
    condition     = github_repository_collaborators.this[0].user == toset([{ username = "jdoe", permission = "maintain" }])
    error_message = "collaborators must map to user blocks"
  }
  assert {
    condition     = github_repository_collaborators.this[0].team == toset([{ team_id = "maintainers", permission = "push" }])
    error_message = "teams must map to team blocks for org owners"
  }
}

run "deploy_keys_and_variables" {
  command = plan

  variables {
    config = {
      deploy_keys = { "ci-bot" = { key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeKeyForTestsOnly", read_only = false } }
      variables   = { SOME_NAME = "value" }
    }
  }

  assert {
    condition     = github_repository_deploy_key.this["ci-bot"].title == "ci-bot" && github_repository_deploy_key.this["ci-bot"].read_only == false
    error_message = "deploy key title and read_only must pass through"
  }
  assert {
    condition     = github_actions_variable.this["SOME_NAME"].variable_name == "SOME_NAME" && github_actions_variable.this["SOME_NAME"].value == "value"
    error_message = "variables must map name and value"
  }
}

run "environments_map_branch_policy" {
  command = plan

  variables {
    config = {
      environments = {
        production = { wait_timer = 30, branch_policy = "custom" }
        staging    = { branch_policy = "protected" }
        preview    = { branch_policy = "none" }
        dev        = {}
      }
      environment_branch_patterns = { production = ["main", "release/*"] }
    }
  }

  assert {
    condition     = github_repository_environment.this["production"].wait_timer == 30
    error_message = "wait_timer must pass through"
  }
  assert {
    condition     = github_repository_environment.this["production"].deployment_branch_policy[0].custom_branch_policies == true && github_repository_environment.this["production"].deployment_branch_policy[0].protected_branches == false
    error_message = "custom must map to custom_branch_policies"
  }
  assert {
    condition     = github_repository_environment.this["staging"].deployment_branch_policy[0].protected_branches == true && github_repository_environment.this["staging"].deployment_branch_policy[0].custom_branch_policies == false
    error_message = "protected must map to protected_branches"
  }
  assert {
    condition     = length(github_repository_environment.this["preview"].deployment_branch_policy) == 0 && length(github_repository_environment.this["dev"].deployment_branch_policy) == 0
    error_message = "none or unset must plan no deployment_branch_policy block"
  }
  assert {
    condition     = keys(github_repository_environment_deployment_policy.this) == ["production/main", "production/release/*"]
    error_message = "deployment policy keys must be <env>/<pattern>"
  }
  assert {
    condition     = github_repository_environment_deployment_policy.this["production/release/*"].branch_pattern == "release/*" && github_repository_environment_deployment_policy.this["production/release/*"].environment == "production"
    error_message = "deployment policy must carry environment and branch_pattern"
  }
}

run "custom_branch_policy_requires_patterns" {
  command = plan

  variables {
    config = { environments = { production = { branch_policy = "custom" } } }
  }

  expect_failures = [var.config]
}

run "branch_patterns_only_with_custom_policy" {
  command = plan

  variables {
    config = {
      environments                = { production = { branch_policy = "protected" } }
      environment_branch_patterns = { production = ["main"] }
    }
  }

  expect_failures = [var.config]
}

run "bad_branch_policy_rejected" {
  command = plan

  variables {
    config = { environments = { production = { branch_policy = "all" } } }
  }

  expect_failures = [var.config]
}

# The next two runs share the module state: the first applies (with mocks),
# the second archives the repo and must keep every child.
run "archiving_keeps_children_setup" {
  command = apply

  variables {
    config = {
      archived    = false
      rulesets    = { main = { rules = { deletion = true } } }
      deploy_keys = { "ci-bot" = { key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeKeyForTestsOnly" } }
      variables   = { SOME_NAME = "value" }
      access      = { collaborators = { jdoe = "push" } }
      pages       = { build_type = "legacy", source_branch = "gh-pages" }
    }
  }

  assert {
    condition     = length(github_repository_ruleset.this) == 1 && length(github_repository_collaborators.this) == 1
    error_message = "setup must create the children"
  }
  assert {
    condition     = length(github_repository_vulnerability_alerts.this) == 1
    error_message = "setup must create the alerts resource"
  }
}

run "archiving_keeps_children" {
  command = plan

  variables {
    config = {
      archived    = true
      rulesets    = { main = { rules = { deletion = true } } }
      deploy_keys = { "ci-bot" = { key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeKeyForTestsOnly" } }
      variables   = { SOME_NAME = "value" }
      access      = { collaborators = { jdoe = "push" } }
      pages       = { build_type = "legacy", source_branch = "gh-pages" }
    }
  }

  assert {
    condition     = github_repository.this.archived == true
    error_message = "the repo must plan archived"
  }
  assert {
    condition     = length(github_repository_ruleset.this) == 1
    error_message = "archiving must keep the ruleset"
  }
  assert {
    condition     = length(github_repository_deploy_key.this) == 1
    error_message = "archiving must keep the deploy key"
  }
  assert {
    condition     = length(github_actions_variable.this) == 1
    error_message = "archiving must keep the variable"
  }
  assert {
    condition     = length(github_repository_collaborators.this) == 1
    error_message = "archiving must keep access"
  }
  assert {
    condition     = length(github_actions_repository_permissions.this) == 1 && length(github_workflow_repository_permissions.this) == 1
    error_message = "archiving must keep Actions settings"
  }
  assert {
    condition     = length(github_repository_pages.this) == 1
    error_message = "archiving must keep pages"
  }
  # The module alone plans these deletes. The engine never runs that plan: it
  # plans the archive as a forget in a stack root (internal/runner
  # stackroot.go), never as a delete, so alerts and security updates stay
  # as they are on GitHub (which turns security updates off on archive,
  # issue #41).
  assert {
    condition     = length(github_repository_vulnerability_alerts.this) == 0
    error_message = "an archived repository has no alerts resource"
  }
  assert {
    condition     = length(github_repository_dependabot_security_updates.this) == 0
    error_message = "an archived repository has no security updates resource"
  }
}

# labels absent (null): not managed, no resource.
run "labels_absent_unmanaged" {
  command = plan

  variables {
    config = {}
  }

  assert {
    condition     = length(github_issue_labels.this) == 0
    error_message = "labels must not be managed without a labels key"
  }
}

# One authoritative github_issue_labels per repository, one label block per
# map entry, the name taken from the key as written.
run "labels_map_to_blocks" {
  command = plan

  variables {
    config = {
      labels = {
        bug     = { color = "d73a4a", description = "Something is not working" }
        Feature = { color = "A2EEEF" }
      }
    }
  }

  assert {
    condition     = length(github_issue_labels.this) == 1
    error_message = "labels must be one resource"
  }
  assert {
    condition     = github_issue_labels.this[0].repository == "demo"
    error_message = "labels must belong to the repository"
  }
  assert {
    condition     = jsonencode(sort([for l in github_issue_labels.this[0].label : l.name])) == jsonencode(["Feature", "bug"])
    error_message = "every map entry must be a label block named after its key"
  }
  assert {
    condition     = one([for l in github_issue_labels.this[0].label : l.color if l.name == "Feature"]) == "A2EEEF"
    error_message = "the color must pass through unchanged"
  }
  assert {
    condition     = one([for l in github_issue_labels.this[0].label : l.description if l.name == "bug"]) == "Something is not working"
    error_message = "the description must pass through"
  }
}

# An empty map is managed and empty: apply deletes every live label.
run "labels_empty_is_authoritative" {
  command = plan

  variables {
    config = { labels = {} }
  }

  assert {
    condition     = length(github_issue_labels.this) == 1 && length(github_issue_labels.this[0].label) == 0
    error_message = "labels: {} must plan one resource with no label"
  }
}

run "labels_bad_color_rejected" {
  command = plan

  variables {
    config = { labels = { bug = { color = "#d73a4a" } } }
  }

  expect_failures = [var.config]
}

# The root normalises every value to a list (a scalar is one element, a
# boolean "true"/"false"); property_type comes from custom_property_types.
run "custom_properties_values" {
  command = plan

  variables {
    owner_kind = "org"
    config = {
      custom_properties = {
        tier      = ["prod"]
        languages = ["go", "dart"]
        public_ok = ["false"]
      }
    }
    custom_property_types = {
      tier      = "single_select"
      languages = "multi_select"
      public_ok = "true_false"
      unused    = "string"
    }
  }

  assert {
    condition     = toset(keys(github_repository_custom_property.this)) == toset(["languages", "public_ok", "tier"])
    error_message = "one value resource per property set in the config"
  }
  assert {
    condition = (
      github_repository_custom_property.this["tier"].repository == "demo" &&
      github_repository_custom_property.this["tier"].property_name == "tier" &&
      github_repository_custom_property.this["tier"].property_type == "single_select" &&
      github_repository_custom_property.this["tier"].property_value == toset(["prod"])
    )
    error_message = "tier must be a single_select with the value prod"
  }
  assert {
    condition = (
      github_repository_custom_property.this["languages"].property_type == "multi_select" &&
      github_repository_custom_property.this["languages"].property_value == toset(["dart", "go"])
    )
    error_message = "languages must be a multi_select with both values"
  }
  assert {
    condition     = github_repository_custom_property.this["public_ok"].property_value == toset(["false"])
    error_message = "a true_false value is the string false"
  }
}

run "custom_properties_none_by_default" {
  command = plan

  variables {
    config = {}
  }

  assert {
    condition     = length(github_repository_custom_property.this) == 0
    error_message = "no custom_properties, no value resources"
  }
}

run "custom_properties_user_refused" {
  command = plan

  variables {
    owner_kind            = "user"
    config                = { custom_properties = { tier = ["prod"] } }
    custom_property_types = { tier = "single_select" }
  }

  expect_failures = [var.config]
}

run "custom_properties_undefined_refused" {
  command = plan

  variables {
    owner_kind = "org"
    config     = { custom_properties = { tier = ["prod"] } }
  }

  expect_failures = [var.config]
}

run "custom_properties_several_values_for_single_refused" {
  command = plan

  variables {
    owner_kind            = "org"
    config                = { custom_properties = { tier = ["prod", "staging"] } }
    custom_property_types = { tier = "single_select" }
  }

  expect_failures = [var.config]
}

run "custom_properties_true_false_refused" {
  command = plan

  variables {
    owner_kind            = "org"
    config                = { custom_properties = { public_ok = ["yes"] } }
    custom_property_types = { public_ok = "true_false" }
  }

  expect_failures = [var.config]
}
