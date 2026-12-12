# Loading of org/*.yaml, the runner-group lookup from repos/*.yaml, the
# schema-derived key check and import filtering.
#
# The import blocks are not in this root: the engine generates them into the
# extracted root (imports.blocks.hcl -> imports_blocks.tf), because `tofu test`
# crashes on a root with import blocks (opentofu/opentofu#4776). These runs
# test the import filtering (output.import_keys, output.unmanaged); the
# blocks themselves are covered by TestExtract_WritesImportBlocks and
# TestExtract_ImportBlocksValidate (internal/runner) and by the OpenTofu spike
# (docs/opentofu-spike.md, S1 and S1b). The override_resource blocks stay so
# the runs keep working once the blocks move back.

mock_provider "github" {}

# imports_file is resolved by github-yaml plan; here a fixture file, {} for
# the runs that import nothing.
variables {
  org           = "acme-org"
  billing_email = "billing@example.test"
  imports_file  = "tests/fixtures/empty_imports.json"
}

run "comment_only_and_empty_files_mean_empty" {
  command = plan

  variables {
    config_dir = "tests/fixtures/comment_only"
  }

  assert {
    condition     = local.org_doc == {} && local.members == {} && local.teams == {} && local.runner_groups == {}
    error_message = "comment-only, empty and absent org files must all mean {}"
  }
  assert {
    condition     = local.defaults_doc == {}
    error_message = "a comment-only defaults.yaml must mean {}"
  }
  assert {
    condition     = local.custom_properties == {} && local.custom_properties_present == false
    error_message = "an absent custom-properties.yaml must mean {} and not present"
  }
  assert {
    condition     = local.rulesets == {} && local.rulesets_present == false
    error_message = "an absent rulesets.yaml must mean {} and not present"
  }
  assert {
    condition     = output.import_keys == {}
    error_message = "an empty import map must mean no imports"
  }
}

run "malformed_file_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/malformed"
  }

  expect_failures = [var.config_dir]
}

run "missing_members_file_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/missing_members"
  }

  expect_failures = [var.config_dir]
}

run "unknown_org_key_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_org"
  }

  expect_failures = [terraform_data.schema]
}

run "unknown_team_key_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_team"
  }

  expect_failures = [terraform_data.schema]
}

run "unknown_actions_selected_key_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_selected"
  }

  expect_failures = [terraform_data.schema]
}

run "unknown_runner_group_key_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_runner_group"
  }

  expect_failures = [terraform_data.schema]
}

run "unknown_custom_property_key_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_custom_property"
  }

  expect_failures = [terraform_data.schema]
}

# custom-properties.yaml defines tier (every key) and team (value_type only);
# the module gets both, and the omitted keys take the module defaults.
run "custom_properties_loaded" {
  command = plan

  variables {
    config_dir = "tests/fixtures/custom_properties"
  }

  assert {
    condition     = local.custom_properties_present && keys(local.custom_properties) == ["team", "tier"]
    error_message = "custom-properties.yaml must be read: ${jsonencode(local.custom_properties)}"
  }
  assert {
    condition     = jsonencode(module.organization.custom_property_names) == jsonencode(["team", "tier"])
    error_message = "the module must manage tier and team"
  }
}

run "comment_only_custom_properties_is_present_and_empty" {
  command = plan

  variables {
    config_dir = "tests/fixtures/custom_properties_empty"
  }

  assert {
    condition     = local.custom_properties_present && local.custom_properties == {}
    error_message = "a comment-only custom-properties.yaml is present and means {}"
  }
}

# Group ci is selected. Repos: a (ci), b (none), c (ci, archived),
# d (comment-only), e (open, a group that is visible to all).
run "runner_group_selected_from_repo_files" {
  command = plan

  variables {
    config_dir = "tests/fixtures/runner_groups"
  }

  override_data {
    target = data.github_repository.runner_group
    values = { repo_id = 101 }
  }

  assert {
    condition     = keys(data.github_repository.runner_group) == ["a"]
    error_message = "only the non-archived repo a that sets runner_group: ci may be looked up"
  }
  assert {
    condition     = data.github_repository.runner_group["a"].full_name == "acme-org/a"
    error_message = "the lookup must be by <org>/<repo>"
  }
  assert {
    condition     = local.runner_group_repository_ids == { ci = [101] }
    error_message = "the selected repository ids of ci must be [101]"
  }
}

# defaults.yaml sets runner_group: ci. a inherits it, b opts out with
# runner_group: null, c is archived (defaults ignored), d names other,
# e is comment-only (inherits ci).
run "runner_group_layered_from_defaults" {
  command = plan

  variables {
    config_dir = "tests/fixtures/runner_group_defaults"
  }

  override_data {
    target = data.github_repository.runner_group
    values = { repo_id = 7 }
  }

  assert {
    condition     = keys(local.runner_group_repos) == ["ci", "other"] && local.runner_group_repos.ci == tolist(["a", "e"]) && local.runner_group_repos.other == tolist(["d"])
    error_message = "defaults runner_group must apply to non-archived repos without their own key; null opts out"
  }
  assert {
    condition     = keys(data.github_repository.runner_group) == ["a", "d", "e"]
    error_message = "only a, d and e may be looked up"
  }
}

run "runner_group_unknown_reference_warns" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_group_ref"
  }

  expect_failures = [check.runner_group_references]
}

# Every key of the contract and every import key, plus stale import entries
# (gone, old) that must be dropped: a kept stale entry fails the plan with
# "Configuration for import target does not exist".
run "full_contract_imports_every_target" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/full"
    imports_file = "tests/fixtures/full/imports.json"
  }

  override_resource {
    target = module.organization.github_organization_settings.this
  }
  override_resource {
    target = module.organization.github_membership.this
  }
  override_resource {
    target = module.organization.github_team.this
  }
  override_resource {
    target = module.organization.github_team_members.this
  }
  override_resource {
    target = module.organization.github_actions_runner_group.this
  }
  override_resource {
    target = module.organization.github_actions_organization_permissions.this
  }
  override_data {
    target = data.github_repository.runner_group
    values = { repo_id = 555 }
  }

  assert {
    condition = output.import_keys == {
      settings            = "1000001"
      memberships         = { admin1 = "acme-org:admin1", user2 = "acme-org:user2" }
      teams               = { core = "2001", empty-team = "2002" }
      team_members        = { core = "core" }
      runner_groups       = { ci = "7" }
      actions_permissions = "acme-org"
    }
    error_message = "stale entries must be dropped, team_members kept only for teams with members, and case-variant entries (User2, Core) matched to the configured keys"
  }
  assert {
    condition     = jsonencode(output.unmanaged) == jsonencode(["memberships[gone]", "runner_groups[old]", "teams[old]"])
    error_message = "the stale entries must be reported as unmanaged: ${jsonencode(output.unmanaged)}"
  }
  assert {
    condition     = length(local.org_doc.settings) == 25
    error_message = "the full fixture must set all 25 settings"
  }
  assert {
    condition     = local.runner_group_repository_ids == { ci = [555] }
    error_message = "demo must be selected for ci"
  }
}

# custom-properties.yaml exists, so it is authoritative: tier is imported,
# legacy is reported, and Team (team in the YAML) is reported too, since
# the root compares property names exactly. GitHub matches them
# case-insensitively (verified against the GitHub REST API on 2026-12-05);
# the engine refuses such a pair before this root runs (checkPropertyCase),
# so this guards a root run without it.
run "custom_properties_imported_and_unlisted_reported" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/custom_properties"
    imports_file = "tests/fixtures/custom_properties/imports.json"
  }

  assert {
    condition     = jsonencode(output.import_keys) == jsonencode({ custom_properties = { tier = "tier" } })
    error_message = "only tier may be imported: ${jsonencode(output.import_keys)}"
  }
  assert {
    condition     = jsonencode(output.unmanaged) == jsonencode(["custom_properties[Team]", "custom_properties[legacy]"])
    error_message = "Team and legacy must be reported: ${jsonencode(output.unmanaged)}"
  }
}

# Without custom-properties.yaml the live definitions are neither imported
# nor reported.
run "custom_properties_absent_file_not_authoritative" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/comment_only"
    imports_file = "tests/fixtures/custom_properties/imports.json"
  }

  assert {
    condition     = length(lookup(output.import_keys, "custom_properties", {})) == 0
    error_message = "nothing may be imported without the file: ${jsonencode(output.import_keys)}"
  }
  # Not even an empty section: the output must stay as it was before custom
  # properties, or every config repo that has not opted in plans a one-time
  # output change.
  assert {
    condition     = !contains(keys(output.import_keys), "custom_properties")
    error_message = "import_keys must have no custom_properties key without the file: ${jsonencode(output.import_keys)}"
  }
  assert {
    condition     = length(output.unmanaged) == 0
    error_message = "nothing may be reported without the file: ${jsonencode(output.unmanaged)}"
  }
}

# A key the org-rulesets schema does not have fails the schema check at its
# depth: repositories.names.protect at depth 4, a required check's app at
# depth 5 (the deepest object in the org contract).
run "unknown_ruleset_key_depth_4_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_ruleset_deep"
  }

  expect_failures = [terraform_data.schema]
}

# A property condition takes only name and values (depth 4).
run "unknown_ruleset_property_key_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_ruleset_property"
  }

  expect_failures = [terraform_data.schema]
}

run "unknown_ruleset_key_depth_5_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_ruleset_check"
  }

  expect_failures = [terraform_data.schema]
}

# rulesets.yaml has a property-selected and a name-selected ruleset; the
# module gets both.
run "rulesets_loaded" {
  command = plan

  variables {
    config_dir = "tests/fixtures/rulesets"
  }

  assert {
    condition     = local.rulesets_present && keys(local.rulesets) == ["prod-main", "tags"]
    error_message = "rulesets.yaml must be read: ${jsonencode(local.rulesets)}"
  }
  assert {
    condition     = jsonencode(module.organization.ruleset_names) == jsonencode(["prod-main", "tags"])
    error_message = "the module must manage prod-main and tags"
  }
  # Property conditions reach the module in YAML order (tier before area,
  # payments before core); the module sends them so
  # (terraform/modules/organization ruleset_property_order_as_written).
  assert {
    condition = jsonencode(local.rulesets["prod-main"].repositories.properties.include) == jsonencode([
      { name = "tier", values = ["prod"] },
      { name = "area", values = ["payments", "core"] },
    ])
    error_message = "property conditions in YAML order: ${jsonencode(local.rulesets["prod-main"].repositories.properties)}"
  }
}

# rulesets.yaml exists, so it is authoritative: prod-main is imported,
# legacy is reported, and Tags (tags in the YAML) is reported too: ruleset
# names are compared exactly, so a case variant is not imported over. (The
# engine refuses such a variant before this root runs: GitHub requires org
# ruleset names to be unique ignoring case, verified against the GitHub REST
# API on 2026-12-05.)
run "rulesets_imported_and_unlisted_reported" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/rulesets"
    imports_file = "tests/fixtures/rulesets/imports.json"
  }

  assert {
    condition     = jsonencode(output.import_keys) == jsonencode({ rulesets = { "prod-main" = "101" } })
    error_message = "only prod-main may be imported: ${jsonencode(output.import_keys)}"
  }
  assert {
    condition     = jsonencode(output.unmanaged) == jsonencode(["rulesets[Tags]", "rulesets[legacy]"])
    error_message = "Tags and legacy must be reported: ${jsonencode(output.unmanaged)}"
  }
}

# Without rulesets.yaml the live rulesets are neither imported nor reported,
# and import_keys has no rulesets key (the output stays as it was).
run "rulesets_absent_file_not_authoritative" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/comment_only"
    imports_file = "tests/fixtures/rulesets/imports.json"
  }

  assert {
    condition     = !contains(keys(output.import_keys), "rulesets")
    error_message = "import_keys must have no rulesets key without the file: ${jsonencode(output.import_keys)}"
  }
  assert {
    condition     = length(output.unmanaged) == 0
    error_message = "nothing may be reported without the file: ${jsonencode(output.unmanaged)}"
  }
}

# org.yaml oidc: subject_claims reaches the module (in order);
# custom_properties is the engine's API step and stays out of the module.
run "oidc_loaded" {
  command = plan

  variables {
    config_dir = "tests/fixtures/oidc"
  }

  assert {
    condition     = jsonencode(module.organization.oidc_subject_claims) == jsonencode(["repo", "context", "repo_property_tier"])
    error_message = "oidc.subject_claims must reach the module in order: ${jsonencode(module.organization.oidc_subject_claims)}"
  }
  assert {
    condition     = local.oidc.custom_properties == ["tier"]
    error_message = "oidc.custom_properties must be read: ${jsonencode(local.oidc)}"
  }
}

run "oidc_absent_manages_no_template" {
  command = plan

  variables {
    config_dir = "tests/fixtures/comment_only"
  }

  assert {
    condition     = module.organization.oidc_subject_claims == null
    error_message = "without oidc.subject_claims no template may be managed"
  }
}

# The live template is imported (import ID: the org login, provider v6.13.0
# ImportStatePassthroughContext; Read ignores the ID) while
# oidc.subject_claims is set.
run "oidc_subject_template_imported" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/oidc"
    imports_file = "tests/fixtures/oidc/imports.json"
  }

  assert {
    condition     = jsonencode(output.import_keys) == jsonencode({ oidc_subject_claims = "acme-org" })
    error_message = "the subject template must be imported: ${jsonencode(output.import_keys)}"
  }
}

# Without oidc.subject_claims the template is not imported, and import_keys
# has no such key (the output stays as it was).
run "oidc_subject_template_not_imported_without_the_key" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/comment_only"
    imports_file = "tests/fixtures/oidc/imports.json"
  }

  assert {
    condition     = !contains(keys(output.import_keys), "oidc_subject_claims")
    error_message = "import_keys must have no oidc_subject_claims key without the YAML key: ${jsonencode(output.import_keys)}"
  }
}

run "unknown_oidc_key_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_oidc"
  }

  expect_failures = [terraform_data.schema]
}
