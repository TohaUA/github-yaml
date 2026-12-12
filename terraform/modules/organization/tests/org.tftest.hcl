mock_provider "github" {}

variables {
  billing_email    = "billing@example.test"
  protected_admins = ["admin1"]
  members = {
    admin1 = "admin"
    user2  = "member"
  }
}

run "protected_admin_removed_fails" {
  command = plan

  variables {
    members = { user2 = "member" }
  }

  expect_failures = [terraform_data.guard]
}

run "protected_admin_demoted_fails" {
  command = plan

  variables {
    members = {
      admin1 = "member"
      user2  = "member"
    }
  }

  expect_failures = [terraform_data.guard]
}

run "members_map_to_memberships" {
  command = plan

  assert {
    condition     = toset(keys(github_membership.this)) == toset(["admin1", "user2"])
    error_message = "one membership per login"
  }
  assert {
    condition     = github_membership.this["admin1"].role == "admin" && github_membership.this["user2"].role == "member"
    error_message = "role must come from members"
  }
  assert {
    condition     = github_membership.this["admin1"].username == "admin1"
    error_message = "username must be the login"
  }
  assert {
    condition     = alltrue([for m in github_membership.this : m.downgrade_on_destroy == false])
    error_message = "downgrade_on_destroy must always be false (members are authoritative)"
  }
}

# Seeds state with user2 as member.
run "seed_member" {
  command = apply
}

# One map keyed by login: a role change is an in-place update of the same
# instance. If the role were part of the instance key (or split admin/member
# maps), user2 would be destroyed and created under a new address, and this
# address or its carried-over id would not exist. role is not ForceNew in
# v6.13.0 resource_github_membership.go:33-39 (username is, line 29); mock
# providers never report RequiresReplace, so that part rests on the source.
run "role_change_is_in_place" {
  command = plan

  # OpenTofu does not allow run.<name> in an assert condition; the seeded
  # IDs come in through a run variable (docs/opentofu-spike.md, S3).
  variables {
    members = {
      admin1 = "admin"
      user2  = "admin"
    }
    seed_ids = run.seed_member.membership_ids
  }

  assert {
    condition     = github_membership.this["user2"].role == "admin"
    error_message = "user2 must plan as admin"
  }
  assert {
    condition     = github_membership.this["user2"].id == var.seed_ids["user2"]
    error_message = "the user2 membership must be updated in place, not replaced"
  }
  assert {
    condition     = github_membership.this["user2"].downgrade_on_destroy == false
    error_message = "downgrade_on_destroy must stay false"
  }
}

# State from seed_member holds admin1 and user2 (role_change_is_in_place only
# planned). Dropping the non-protected user2 from members removes its
# instance from the plan, and with downgrade_on_destroy = false the provider's
# delete calls RemoveOrgMembership (resource_github_membership.go:191-196).
run "removed_member_leaves_plan" {
  command = plan

  variables {
    members  = { admin1 = "admin" }
    seed_ids = run.seed_member.membership_ids
  }

  assert {
    condition     = keys(github_membership.this) == ["admin1"]
    error_message = "a login removed from members must not stay in the plan"
  }
  assert {
    condition     = github_membership.this["admin1"].id == var.seed_ids["admin1"]
    error_message = "the remaining membership must be kept in place"
  }
  assert {
    condition     = github_membership.this["admin1"].downgrade_on_destroy == false
    error_message = "removal must revoke the membership, not downgrade it"
  }
}

# State from seed_member holds user2. Instances are keyed by the YAML
# spelling, so User2 is a new address: the plan deletes user2 (revoking the
# membership) and creates User2. The engine fails such a plan
# (internal/runner caseOnlyRekeys) before it can be applied.
run "case_only_change_is_a_new_address" {
  command = plan

  variables {
    members = {
      admin1 = "admin"
      User2  = "member"
    }
  }

  assert {
    condition     = toset(keys(github_membership.this)) == toset(["admin1", "User2"])
    error_message = "members must stay keyed by the YAML spelling (existing state addresses)"
  }
}

run "settings_map_with_billing_email" {
  command = plan

  variables {
    settings = {
      name                            = "Acme"
      default_repository_permission   = "none"
      members_can_create_repositories = false
      web_commit_signoff_required     = true
    }
  }

  assert {
    condition     = github_organization_settings.this.billing_email == "billing@example.test"
    error_message = "billing_email must come from var.billing_email"
  }
  assert {
    condition     = github_organization_settings.this.name == "Acme"
    error_message = "settings.name must map"
  }
  assert {
    condition     = github_organization_settings.this.default_repository_permission == "none"
    error_message = "settings.default_repository_permission must map"
  }
  assert {
    condition     = github_organization_settings.this.members_can_create_repositories == false
    error_message = "settings.members_can_create_repositories must map"
  }
  assert {
    condition     = github_organization_settings.this.web_commit_signoff_required == true
    error_message = "settings.web_commit_signoff_required must map"
  }
}

# Mock providers do not apply the SDK schema Default, so the planned value
# is the configured one: null means the module sends nothing and the real
# provider applies its Default.
run "absent_setting_is_null" {
  command = plan

  assert {
    condition     = github_organization_settings.this.default_repository_permission == null
    error_message = "an absent setting must not be set by the module"
  }
}

run "actions_default_all" {
  command = plan

  assert {
    condition     = github_actions_organization_permissions.this.enabled_repositories == "all"
    error_message = "enabled_repositories must default to all"
  }
  assert {
    condition     = github_actions_organization_permissions.this.allowed_actions == "all"
    error_message = "allowed_actions must default to all"
  }
  assert {
    condition     = length(github_actions_organization_permissions.this.allowed_actions_config) == 0
    error_message = "no allow-list without selected"
  }
}

run "actions_selected_maps_allow_list" {
  command = plan

  variables {
    actions = {
      allowed_actions = "selected"
      selected        = { github_owned_allowed = true, patterns_allowed = ["acme-org/*"] }
    }
  }

  assert {
    condition     = github_actions_organization_permissions.this.allowed_actions_config[0].github_owned_allowed == true
    error_message = "github_owned_allowed must map"
  }
  assert {
    condition     = github_actions_organization_permissions.this.allowed_actions_config[0].verified_allowed == false
    error_message = "verified_allowed must default to false"
  }
  assert {
    condition     = github_actions_organization_permissions.this.allowed_actions_config[0].patterns_allowed == toset(["acme-org/*"])
    error_message = "patterns_allowed must map"
  }
}

# With Actions disabled GitHub returns no allowed_actions and Read stores "",
# so the module's "all" default would plan a change on every run.
run "actions_none_sends_no_allowed_actions" {
  command = plan

  variables {
    actions = { enabled_repositories = "none" }
  }

  assert {
    condition     = github_actions_organization_permissions.this.enabled_repositories == "none"
    error_message = "enabled_repositories must map"
  }
  assert {
    condition     = github_actions_organization_permissions.this.allowed_actions == null
    error_message = "allowed_actions must be null when Actions is disabled"
  }
}

# selected is accepted; its repository list is not modeled and stays as
# GitHub has it (enabled_repositories_config in ignore_changes).
run "actions_selected_repositories_accepted" {
  command = plan

  variables {
    actions = { enabled_repositories = "selected" }
  }

  assert {
    condition     = github_actions_organization_permissions.this.enabled_repositories == "selected"
    error_message = "enabled_repositories selected must map"
  }
  assert {
    condition     = length(github_actions_organization_permissions.this.enabled_repositories_config) == 0
    error_message = "the module must not send a repository list"
  }
}

run "actions_selected_requires_allowed_selected" {
  command = plan

  variables {
    actions = {
      allowed_actions = "all"
      selected        = { github_owned_allowed = true }
    }
  }

  expect_failures = [var.actions]
}

run "teams_and_team_members" {
  command = plan

  variables {
    teams = {
      core = {
        name    = "Core"
        members = { admin1 = "maintainer", user2 = "member" }
      }
      core-ops = {
        name        = "Core Ops"
        description = "nested"
        parent      = "core"
      }
      lonely = {
        name                 = "Lonely"
        privacy              = "closed"
        notification_setting = "notifications_disabled"
      }
    }
  }

  assert {
    condition     = toset(keys(github_team.this)) == toset(["core", "core-ops", "lonely"])
    error_message = "one team per slug"
  }
  assert {
    condition     = github_team.this["core"].name == "Core" && github_team.this["core"].privacy == "secret"
    error_message = "a top-level team defaults to secret"
  }
  assert {
    condition     = github_team.this["core-ops"].parent_team_id == "core" && github_team.this["core-ops"].privacy == "closed"
    error_message = "a nested team takes the parent slug and defaults to closed"
  }
  assert {
    condition     = github_team.this["core"].parent_team_id == null
    error_message = "a top-level team has no parent"
  }
  assert {
    condition     = github_team.this["core"].notification_setting == "notifications_enabled"
    error_message = "notification_setting must default to the provider default notifications_enabled"
  }
  assert {
    condition     = github_team.this["lonely"].notification_setting == "notifications_disabled"
    error_message = "notification_setting must map"
  }
  assert {
    condition     = keys(github_team_members.this) == ["core"]
    error_message = "team members are managed only for teams that list members"
  }
  assert {
    condition = github_team_members.this["core"].members == toset([
      { username = "admin1", role = "maintainer" },
      { username = "user2", role = "member" },
    ])
    error_message = "team members must map login -> role"
  }
}

run "runner_groups_map" {
  command = plan

  variables {
    runner_groups = {
      ci = {
        visibility         = "selected"
        selected_workflows = ["acme-org/demo/.github/workflows/ci.yml@refs/heads/main"]
      }
      open = { visibility = "all" }
    }
    runner_group_repository_ids = { ci = [101, 102] }
  }

  assert {
    condition     = github_actions_runner_group.this["ci"].selected_repository_ids == toset([101, 102])
    error_message = "selected repository ids must map"
  }
  assert {
    condition     = github_actions_runner_group.this["ci"].name == "ci" && github_actions_runner_group.this["ci"].visibility == "selected"
    error_message = "name and visibility must map"
  }
  assert {
    condition     = github_actions_runner_group.this["open"].selected_repository_ids == null
    error_message = "a group that is not selected must send no repository ids"
  }
  assert {
    condition     = github_actions_runner_group.this["open"].allows_public_repositories == false && github_actions_runner_group.this["open"].restricted_to_workflows == false
    error_message = "allows_public_repositories and restricted_to_workflows default to false"
  }
}

run "default_runner_group_rejected" {
  command = plan

  variables {
    runner_groups = { Default = { visibility = "all" } }
  }

  expect_failures = [terraform_data.guard]
}

run "bad_notification_setting_rejected" {
  command = plan

  variables {
    teams = { core = { name = "Core", notification_setting = "off" } }
  }

  expect_failures = [var.teams]
}

# Read fills allowed_actions_config when the org uses selected, so selected
# without the allow-list would plan it away.
run "actions_allowed_selected_requires_list" {
  command = plan

  variables {
    actions = { allowed_actions = "selected" }
  }

  expect_failures = [var.actions]
}

# GitHub logins are case-insensitive: two keys that differ only in case would
# be two memberships of one user.
run "member_case_duplicate_fails" {
  command = plan

  variables {
    members = {
      admin1 = "admin"
      Admin1 = "member"
      user2  = "member"
    }
  }

  expect_failures = [terraform_data.guard]
}

run "team_member_case_duplicate_fails" {
  command = plan

  variables {
    teams = { core = { name = "Core", members = { jdoe = "member", JDoe = "maintainer" } } }
  }

  expect_failures = [terraform_data.guard]
}

run "protected_admin_matches_case_insensitively" {
  command = plan

  variables {
    protected_admins = ["Admin1"]
  }

  assert {
    condition     = github_membership.this["admin1"].role == "admin"
    error_message = "protected Admin1 must match members.yaml admin1"
  }
}

run "protected_admin_case_variant_demoted_fails" {
  command = plan

  variables {
    protected_admins = ["Admin1"]
    members = {
      admin1 = "member"
      user2  = "member"
    }
  }

  expect_failures = [terraform_data.guard]
}

# The org root re-keys a case-variant live team or runner group to the one
# YAML key that matches it under lower(); two YAML keys that differ only in
# case would make that ambiguous, so the guard rejects them.
run "team_slug_case_duplicates_rejected" {
  command = plan

  variables {
    teams = {
      platform = { name = "platform" }
      Platform = { name = "Platform" }
    }
  }

  expect_failures = [terraform_data.guard]
}

run "runner_group_case_duplicates_rejected" {
  command = plan

  variables {
    runner_groups = {
      linux = { visibility = "all" }
      Linux = { visibility = "all" }
    }
  }

  expect_failures = [terraform_data.guard]
}

run "custom_properties_map" {
  command = plan

  variables {
    custom_properties = {
      tier = {
        value_type         = "single_select"
        allowed_values     = ["prod", "staging", "internal"]
        required           = true
        default_value      = "internal"
        description        = "Deployment tier"
        values_editable_by = "org_and_repo_actors"
      }
      team = { value_type = "string" }
    }
  }

  assert {
    condition     = toset(keys(github_organization_custom_properties.this)) == toset(["team", "tier"])
    error_message = "one definition per property"
  }
  assert {
    condition = (
      github_organization_custom_properties.this["tier"].property_name == "tier" &&
      github_organization_custom_properties.this["tier"].value_type == "single_select" &&
      github_organization_custom_properties.this["tier"].allowed_values == tolist(["prod", "staging", "internal"]) &&
      github_organization_custom_properties.this["tier"].required == true &&
      github_organization_custom_properties.this["tier"].default_value == "internal" &&
      github_organization_custom_properties.this["tier"].description == "Deployment tier" &&
      github_organization_custom_properties.this["tier"].values_editable_by == "org_and_repo_actors"
    )
    error_message = "tier sets every argument from YAML"
  }
  # Omitted arguments are sent as export writes them: what GitHub reports
  # for a definition that never set them (adoption plans imports only).
  assert {
    condition = (
      github_organization_custom_properties.this["team"].value_type == "string" &&
      length(github_organization_custom_properties.this["team"].allowed_values) == 0 &&
      github_organization_custom_properties.this["team"].required == false &&
      github_organization_custom_properties.this["team"].default_value == "" &&
      github_organization_custom_properties.this["team"].description == ""
    )
    error_message = "team sets every argument, with the omitted ones at their unset values"
  }
}

# values_editable_by omitted is sent as null: the provider argument is
# Optional+Computed, so the value in state (GitHub's) is kept, here the
# overridden computed value (an override of a configured value is refused,
# so with a module default this run fails). Read may store "" when GitHub
# omits the field, which a module default (org_actors) would plan to change.
# A values_editable_by in the YAML is sent (custom_properties_map).
run "custom_property_values_editable_by_omitted_keeps_live" {
  command = plan

  variables {
    custom_properties = { team = { value_type = "string" } }
  }

  override_resource {
    target = github_organization_custom_properties.this
    values = { values_editable_by = "live-value" }
  }

  assert {
    condition     = github_organization_custom_properties.this["team"].values_editable_by == "live-value"
    error_message = "an omitted values_editable_by must be left to the provider, not set to org_actors"
  }
}

run "custom_property_case_duplicates_rejected" {
  command = plan

  variables {
    custom_properties = {
      tier = { value_type = "string" }
      Tier = { value_type = "string" }
    }
  }

  expect_failures = [terraform_data.guard]
}

run "custom_property_value_type_unknown_rejected" {
  command = plan

  variables {
    custom_properties = { tier = { value_type = "text" } }
  }

  expect_failures = [var.custom_properties]
}

run "custom_property_select_needs_allowed_values" {
  command = plan

  variables {
    custom_properties = { tier = { value_type = "single_select" } }
  }

  expect_failures = [var.custom_properties]
}

run "custom_property_allowed_values_only_for_select" {
  command = plan

  variables {
    custom_properties = { team = { value_type = "string", allowed_values = ["a"] } }
  }

  expect_failures = [var.custom_properties]
}

run "custom_property_required_needs_default" {
  command = plan

  variables {
    custom_properties = { team = { value_type = "string", required = true } }
  }

  expect_failures = [var.custom_properties]
}

# GitHub refuses a default_value on a definition that is not required (422
# "Validation failed: Default value must be empty", verified against the
# GitHub REST API on 2026-12-05).
run "custom_property_default_without_required_rejected" {
  command = plan

  variables {
    custom_properties = { team = { value_type = "string", default_value = "core" } }
  }

  expect_failures = [var.custom_properties]
}

run "custom_property_default_with_required_false_rejected" {
  command = plan

  variables {
    custom_properties = { tier = { value_type = "single_select", allowed_values = ["prod"], required = false, default_value = "prod" } }
  }

  expect_failures = [var.custom_properties]
}

run "custom_property_default_outside_allowed_values_rejected" {
  command = plan

  variables {
    custom_properties = { tier = { value_type = "single_select", allowed_values = ["prod"], required = true, default_value = "dev" } }
  }

  expect_failures = [var.custom_properties]
}

run "custom_property_true_false_default_rejected" {
  command = plan

  variables {
    custom_properties = { ok = { value_type = "true_false", default_value = "yes" } }
  }

  expect_failures = [var.custom_properties]
}

# A true_false or multi_select default is refused, even a well-formed one:
# provider v6.13.0 reads it back as "" (go-github DefaultValueString), so it
# would plan an update on every run.
run "custom_property_true_false_valid_default_rejected" {
  command = plan

  variables {
    custom_properties = { ok = { value_type = "true_false", default_value = "false" } }
  }

  expect_failures = [var.custom_properties]
}

run "custom_property_multi_select_default_rejected" {
  command = plan

  variables {
    custom_properties = { langs = { value_type = "multi_select", allowed_values = ["go", "dart"], default_value = "go" } }
  }

  expect_failures = [var.custom_properties]
}

run "custom_property_true_false_required_rejected" {
  command = plan

  variables {
    custom_properties = { ok = { value_type = "true_false", required = true } }
  }

  expect_failures = [var.custom_properties]
}

run "custom_property_multi_select_required_rejected" {
  command = plan

  variables {
    custom_properties = { langs = { value_type = "multi_select", allowed_values = ["go"], required = true } }
  }

  expect_failures = [var.custom_properties]
}

# The workaround for a true_false with a default: single_select with
# allowed_values ["true", "false"]. true_false and multi_select without a
# default send "", which the provider reads back unchanged.
run "custom_property_no_default_types" {
  command = plan

  variables {
    custom_properties = {
      ok        = { value_type = "single_select", allowed_values = ["true", "false"], required = true, default_value = "false" }
      public_ok = { value_type = "true_false" }
      langs     = { value_type = "multi_select", allowed_values = ["go", "dart"] }
    }
  }

  assert {
    condition = (
      github_organization_custom_properties.this["ok"].default_value == "false" &&
      github_organization_custom_properties.this["public_ok"].default_value == "" &&
      github_organization_custom_properties.this["public_ok"].required == false &&
      github_organization_custom_properties.this["langs"].default_value == ""
    )
    error_message = "single_select true/false keeps its default; true_false and multi_select send none"
  }
}

run "custom_property_values_editable_by_rejected" {
  command = plan

  variables {
    custom_properties = { team = { value_type = "string", values_editable_by = "everyone" } }
  }

  expect_failures = [var.custom_properties]
}

# Organization rulesets (rulesets.yaml). A property selection is sent as a
# repository_property condition (source custom), each property name as
# written (validate refuses one spelled otherwise than custom-properties.yaml:
# GitHub matches a condition's property name exactly, verified against the
# GitHub REST API on 2026-12-05); the defaults match the YAML contract:
# target branch, enforcement active, include ["~DEFAULT_BRANCH"],
# exclude [], no bypass.
run "ruleset_property_selection" {
  command = plan

  variables {
    custom_properties = {
      tier = { value_type = "single_select", allowed_values = ["prod", "internal"] }
      team = { value_type = "string" }
    }
    rulesets = {
      prod = {
        repositories = { properties = { include = [{ name = "tier", values = ["prod"] }], exclude = [{ name = "team", values = ["sandbox"] }] } }
        bypass       = [{ actor_type = "OrganizationAdmin", mode = "always" }, { actor_type = "Team", actor_id = 42, mode = "pull_request" }]
        rules = {
          deletion        = true
          pull_request    = { required_approvals = 1 }
          required_checks = { strict = true, checks = [{ context = "ci" }] }
        }
      }
    }
  }

  assert {
    condition     = toset(keys(github_organization_ruleset.this)) == toset(["prod"])
    error_message = "one ruleset per key"
  }
  assert {
    condition = (
      github_organization_ruleset.this["prod"].name == "prod" &&
      github_organization_ruleset.this["prod"].target == "branch" &&
      github_organization_ruleset.this["prod"].enforcement == "active" &&
      github_organization_ruleset.this["prod"].conditions[0].ref_name[0].include == tolist(["~DEFAULT_BRANCH"]) &&
      length(github_organization_ruleset.this["prod"].conditions[0].ref_name[0].exclude) == 0 &&
      length(github_organization_ruleset.this["prod"].conditions[0].repository_name) == 0
    )
    error_message = "defaults: target branch, enforcement active, include [~DEFAULT_BRANCH], exclude [], no name condition"
  }
  assert {
    condition = (
      jsonencode(github_organization_ruleset.this["prod"].conditions[0].repository_property[0].include) == jsonencode([{ name = "tier", property_values = ["prod"], source = "custom" }]) &&
      jsonencode(github_organization_ruleset.this["prod"].conditions[0].repository_property[0].exclude) == jsonencode([{ name = "team", property_values = ["sandbox"], source = "custom" }])
    )
    error_message = "property conditions as written, source custom: ${jsonencode(github_organization_ruleset.this["prod"].conditions[0].repository_property)}"
  }
  assert {
    condition = (
      length(github_organization_ruleset.this["prod"].bypass_actors) == 2 &&
      github_organization_ruleset.this["prod"].bypass_actors[0].actor_type == "OrganizationAdmin" &&
      github_organization_ruleset.this["prod"].bypass_actors[0].actor_id == null &&
      github_organization_ruleset.this["prod"].bypass_actors[0].bypass_mode == "always" &&
      github_organization_ruleset.this["prod"].bypass_actors[1].actor_id == 42 &&
      github_organization_ruleset.this["prod"].bypass_actors[1].bypass_mode == "pull_request"
    )
    error_message = "bypass actors pass through, actor_id null for OrganizationAdmin"
  }
  assert {
    condition = (
      github_organization_ruleset.this["prod"].rules[0].deletion == true &&
      github_organization_ruleset.this["prod"].rules[0].creation == null &&
      github_organization_ruleset.this["prod"].rules[0].pull_request[0].required_approving_review_count == 1 &&
      github_organization_ruleset.this["prod"].rules[0].required_status_checks[0].strict_required_status_checks_policy == true &&
      length(github_organization_ruleset.this["prod"].rules[0].required_status_checks[0].required_check) == 1
    )
    error_message = "rules map as in the repository module"
  }
}

run "ruleset_name_selection" {
  command = plan

  variables {
    rulesets = {
      tags = {
        target       = "tag"
        enforcement  = "evaluate"
        include      = ["~ALL"]
        repositories = { names = { include = ["~ALL"], exclude = ["sandbox-*"], protected = true } }
        rules        = { deletion = true }
      }
      plain = { repositories = { names = { include = ["api"] } } }
    }
  }

  assert {
    condition = (
      github_organization_ruleset.this["tags"].target == "tag" &&
      github_organization_ruleset.this["tags"].enforcement == "evaluate" &&
      github_organization_ruleset.this["tags"].conditions[0].repository_name[0].include == tolist(["~ALL"]) &&
      github_organization_ruleset.this["tags"].conditions[0].repository_name[0].exclude == tolist(["sandbox-*"]) &&
      github_organization_ruleset.this["tags"].conditions[0].repository_name[0].protected == true &&
      length(github_organization_ruleset.this["tags"].conditions[0].repository_property) == 0
    )
    error_message = "a name selection is a repository_name condition"
  }
  # exclude [] and protected false are what GitHub reports for a name
  # condition that never set them (adoption plans imports only).
  assert {
    condition = (
      length(github_organization_ruleset.this["plain"].conditions[0].repository_name[0].exclude) == 0 &&
      github_organization_ruleset.this["plain"].conditions[0].repository_name[0].protected == false &&
      length(github_organization_ruleset.this["plain"].bypass_actors) == 0
    )
    error_message = "name selection defaults: exclude [], protected false, no bypass"
  }
}

# GitHub refuses a second org ruleset whose name differs only in case
# (verified against the GitHub REST API on 2026-12-05: 422 "Name must be
# unique"), so two such names fail the guard before anything is planned.
run "ruleset_name_case_duplicates_rejected" {
  command = plan

  variables {
    rulesets = {
      prod = { repositories = { names = { include = ["~ALL"] } } }
      Prod = { repositories = { names = { include = ["~ALL"] } } }
    }
  }

  expect_failures = [terraform_data.guard]
}

# A property condition is sent as written, not re-cased to the definition's
# spelling (validate refuses a case variant before the module runs).
run "ruleset_property_name_sent_as_written" {
  command = plan

  variables {
    custom_properties = { tier = { value_type = "string" } }
    rulesets = {
      prod = { repositories = { properties = { include = [{ name = "TIER", values = ["prod"] }] } } }
    }
  }

  assert {
    condition     = github_organization_ruleset.this["prod"].conditions[0].repository_property[0].include[0].name == "TIER"
    error_message = "the condition must keep its own spelling: ${jsonencode(github_organization_ruleset.this["prod"].conditions[0].repository_property)}"
  }
}

# Property conditions and their values are sent in YAML order, not sorted:
# GitHub keeps the order sent (verified against the GitHub REST API on
# 2026-12-05) and export writes GitHub's order, so an adopted ruleset whose
# conditions are not in name order plans no reorder.
run "ruleset_property_order_as_written" {
  command = plan

  variables {
    rulesets = {
      prod = {
        repositories = {
          properties = {
            include = [{ name = "tier", values = ["prod"] }, { name = "area", values = ["payments", "core"] }]
            exclude = [{ name = "stage", values = ["sunset"] }, { name = "owner", values = ["b", "a"] }]
          }
        }
      }
    }
  }

  assert {
    condition = (
      jsonencode(github_organization_ruleset.this["prod"].conditions[0].repository_property[0].include) == jsonencode([
        { name = "tier", property_values = ["prod"], source = "custom" },
        { name = "area", property_values = ["payments", "core"], source = "custom" },
      ]) &&
      jsonencode(github_organization_ruleset.this["prod"].conditions[0].repository_property[0].exclude) == jsonencode([
        { name = "stage", property_values = ["sunset"], source = "custom" },
        { name = "owner", property_values = ["b", "a"], source = "custom" },
      ])
    )
    error_message = "property conditions in YAML order: ${jsonencode(github_organization_ruleset.this["prod"].conditions[0].repository_property)}"
  }
}

# A property listed twice in include (or in exclude) is refused, as validate
# refuses it.
run "ruleset_property_duplicate_rejected" {
  command = plan

  variables {
    rulesets = { main = { repositories = { properties = { include = [{ name = "tier", values = ["prod"] }, { name = "tier", values = ["internal"] }] } } } }
  }

  expect_failures = [var.rulesets]
}

run "ruleset_property_duplicate_in_exclude_rejected" {
  command = plan

  variables {
    rulesets = { main = { repositories = { properties = { include = [{ name = "tier", values = ["prod"] }], exclude = [{ name = "team", values = ["a"] }, { name = "team", values = ["b"] }] } } } }
  }

  expect_failures = [var.rulesets]
}

run "ruleset_both_selectors_rejected" {
  command = plan

  variables {
    rulesets = { main = { repositories = { names = { include = ["a"] }, properties = { include = [{ name = "tier", values = ["prod"] }] } } } }
  }

  expect_failures = [var.rulesets]
}

run "ruleset_no_selector_rejected" {
  command = plan

  variables {
    rulesets = { main = { repositories = {} } }
  }

  expect_failures = [var.rulesets]
}

run "ruleset_push_target_rejected" {
  command = plan

  variables {
    rulesets = { main = { target = "push", repositories = { names = { include = ["a"] } } } }
  }

  expect_failures = [var.rulesets]
}

run "ruleset_enforcement_rejected" {
  command = plan

  variables {
    rulesets = { main = { enforcement = "on", repositories = { names = { include = ["a"] } } } }
  }

  expect_failures = [var.rulesets]
}

run "ruleset_required_checks_without_checks_rejected" {
  command = plan

  variables {
    rulesets = { main = { repositories = { names = { include = ["a"] } }, rules = { required_checks = { strict = true } } } }
  }

  expect_failures = [var.rulesets]
}

# oidc.subject_claims: one template while the key is set, none without it
# (the org's template is then not managed). oidc.custom_properties is the
# engine's API step, not the module's: the variable has no such attribute.
run "oidc_subject_claims_absent_manages_no_template" {
  command = plan

  assert {
    condition     = length(github_actions_organization_oidc_subject_claim_customization_template.this) == 0
    error_message = "no oidc.subject_claims must manage no subject template"
  }
}

run "oidc_subject_claims_set_the_template" {
  command = plan

  variables {
    oidc = { subject_claims = ["repo", "context", "repo_property_tier"] }
  }

  assert {
    condition     = length(github_actions_organization_oidc_subject_claim_customization_template.this) == 1
    error_message = "oidc.subject_claims must manage the subject template"
  }
  assert {
    condition     = github_actions_organization_oidc_subject_claim_customization_template.this[0].include_claim_keys == tolist(["repo", "context", "repo_property_tier"])
    error_message = "include_claim_keys must be oidc.subject_claims, in order"
  }
}

run "oidc_subject_claims_empty_fails" {
  command = plan

  variables {
    oidc = { subject_claims = [] }
  }

  expect_failures = [var.oidc]
}

run "oidc_subject_claims_charset_fails" {
  command = plan

  variables {
    oidc = { subject_claims = ["repo", "job-workflow-ref"] }
  }

  expect_failures = [var.oidc]
}

run "oidc_subject_claims_duplicate_fails" {
  command = plan

  variables {
    oidc = { subject_claims = ["repo", "repo"] }
  }

  expect_failures = [var.oidc]
}
