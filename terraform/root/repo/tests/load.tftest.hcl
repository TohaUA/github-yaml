# Loading, merging, schema-derived key check and import filtering.
#
# The import blocks are not in this root: the engine generates them into the
# extracted root (imports.blocks.hcl -> imports_blocks.tf), because `tofu test`
# crashes on a root with import blocks (opentofu/opentofu#4776). These runs
# test the import filtering (output.import_keys, output.unmanaged); the
# blocks themselves are covered by TestExtract_WritesImportBlocks and
# TestExtract_ImportBlocksValidate (internal/runner) and by the OpenTofu spike
# (docs/opentofu-spike.md, S1 and S1b). The override_resource blocks stay so
# the runs keep working once the blocks move back.
#
# expect_failures cannot match message text; the wording of the schema errors
# is tested in Go (Task 6 validate).

mock_provider "github" {}

# imports_file is resolved by github-yaml plan; here a fixture file, {} for
# the runs that import nothing.
variables {
  owner        = "acme-org"
  owner_kind   = "user"
  repo         = "demo"
  imports_file = "tests/fixtures/empty_imports.json"
}

run "empty_repo_file_gives_defaults" {
  command = plan

  variables {
    repo       = "empty"
    config_dir = "tests/fixtures/empty"
  }

  assert {
    condition     = length(keys(local.effective)) == 0
    error_message = "an empty repo file with {} defaults must give an empty effective config"
  }
  assert {
    condition     = local.visibility == "private"
    error_message = "visibility must default to private"
  }
  assert {
    condition     = module.repository.name == "empty"
    error_message = "the repository must be named after var.repo"
  }
}

run "comment_only_file_gives_defaults" {
  command = plan

  variables {
    config_dir = "tests/fixtures/comment_only"
  }

  assert {
    condition     = length(keys(local.effective)) == 0
    error_message = "a comment-only repo file (and defaults file) must mean {}"
  }
  assert {
    condition     = local.visibility == "private"
    error_message = "visibility must default to private"
  }
}

# The decode itself has no try(): var.repo's validation fails first, and
# Terraform skips everything downstream of a failed variable.
run "malformed_file_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/malformed"
  }

  expect_failures = [var.repo]
}

run "missing_repo_file_fails" {
  command = plan

  variables {
    repo       = "absent"
    config_dir = "tests/fixtures/malformed"
  }

  expect_failures = [var.repo]
}

run "missing_defaults_file_ok" {
  command = plan

  variables {
    config_dir = "tests/fixtures/missing_defaults"
  }

  assert {
    condition     = local.effective.description == "no defaults here"
    error_message = "the repo file must load without a defaults.yaml"
  }
}

run "defaults_merge_one_level" {
  command = plan

  variables {
    config_dir = "tests/fixtures/merge"
  }

  assert {
    condition     = local.effective.features.wiki == true
    error_message = "repo features.wiki must win over defaults"
  }
  assert {
    condition     = local.effective.features.projects == false
    error_message = "defaults features.projects must survive a repo features section"
  }
  assert {
    condition     = local.effective.topics == ["from-defaults"]
    error_message = "a list the repo does not set must come from defaults"
  }
}

run "keyed_collection_null_removes" {
  command = plan

  variables {
    config_dir = "tests/fixtures/merge"
  }

  assert {
    condition     = keys(local.effective.variables) == ["A"]
    error_message = "variables.B: null must remove the defaults entry and keep A"
  }
}

run "unknown_top_level_key_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_top"
  }

  expect_failures = [terraform_data.schema]
}

run "unknown_nested_key_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_nested"
  }

  expect_failures = [terraform_data.schema]
}

# features.downloads was removed in v0.5.0: the schema refuses it like any
# unknown key (validate names it and upgrade deletes it).
run "features_downloads_is_unknown_key" {
  command = plan

  variables {
    config_dir = "tests/fixtures/downloads_removed"
  }

  expect_failures = [terraform_data.schema]
}

run "unknown_ruleset_rule_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_rule"
  }

  expect_failures = [terraform_data.schema]
}

run "unknown_key_in_array_item_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_bypass"
  }

  expect_failures = [terraform_data.schema]
}

run "unknown_key_in_defaults_fails" {
  command = plan

  variables {
    config_dir = "tests/fixtures/unknown_defaults"
  }

  expect_failures = [terraform_data.schema]
}

run "schema_key_added_is_accepted" {
  command = plan

  variables {
    config_dir  = "tests/fixtures/schema_added"
    schema_path = "tests/fixtures/schema_added/schema.json"
  }

  assert {
    condition     = local.effective.features.foo == true
    error_message = "a key added to the schema must pass the check"
  }
}

run "stale_import_entry_ignored" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/stale_import"
    imports_file = "tests/fixtures/stale_import/imports.json"
  }

  override_resource {
    target = module.repository.github_repository.this
  }
  override_resource {
    target = module.repository.github_repository_ruleset.this
  }
  override_resource {
    target = module.repository.github_actions_variable.this
  }
  # Unmocked, the data source returns a random visibility.
  override_data {
    target = data.github_repository.live
    values = { visibility = "private" }
  }

  assert {
    condition     = keys(output.import_keys.rulesets) == ["main"]
    error_message = "the stale ruleset import entry old must be dropped"
  }
  assert {
    condition     = keys(output.import_keys.variables) == ["A"]
    error_message = "the stale variable import entry GONE must be dropped"
  }
  assert {
    condition     = !contains(keys(output.import_keys), "collaborators")
    error_message = "collaborators must not be imported while access is unmanaged"
  }
  assert {
    condition     = output.import_keys.repository == "demo"
    error_message = "the repository import must be kept"
  }
}

# No override_resource here: any import attempt would fail the run.
run "empty_imports_means_create" {
  command = plan

  variables {
    config_dir = "tests/fixtures/no_imports"
  }

  assert {
    condition     = output.import_keys == {}
    error_message = "an empty import map must mean no imports"
  }
  assert {
    condition     = length(data.github_repository.live) == 0
    error_message = "a new repository must not be looked up for the visibility check"
  }
}

run "archived_ignores_defaults" {
  command = plan

  variables {
    config_dir = "tests/fixtures/archived"
  }

  assert {
    condition     = length(lookup(local.effective, "rulesets", {})) == 0
    error_message = "an archived repo must not get defaults rulesets"
  }
  assert {
    condition     = length(lookup(local.effective, "variables", {})) == 0
    error_message = "an archived repo must not get defaults variables"
  }
  assert {
    condition     = !contains(keys(local.effective), "features")
    error_message = "an archived repo must not get any defaults section"
  }
  assert {
    condition     = module.repository.archived == true
    error_message = "the repo must plan archived"
  }
}

run "visibility_change_warns" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/visibility"
    imports_file = "tests/fixtures/visibility/imports.json"
  }

  override_resource {
    target = module.repository.github_repository.this
  }
  override_data {
    target = data.github_repository.live
    values = { visibility = "private" }
  }

  expect_failures = [check.visibility_unchanged]
}

run "visibility_unchanged_passes" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/visibility"
    imports_file = "tests/fixtures/visibility/imports.json"
  }

  override_resource {
    target = module.repository.github_repository.this
  }
  override_data {
    target = data.github_repository.live
    values = { visibility = "public" }
  }

  assert {
    condition     = length(data.github_repository.live) == 1
    error_message = "an imported repository must be looked up for the visibility check"
  }
}

# Every key of the data contract, as an org, with every import key: the real
# schema accepts it, the module accepts it, and every import target address
# exists (a wrong address fails the plan).
run "full_contract_org_imports_every_target" {
  command = plan

  variables {
    owner_kind   = "org"
    config_dir   = "tests/fixtures/full"
    imports_file = "tests/fixtures/full/imports.json"
  }

  override_resource {
    target = module.repository.github_repository.this
  }
  override_resource {
    target = module.repository.github_branch_default.this
  }
  override_resource {
    target = module.repository.github_repository_ruleset.this
  }
  override_resource {
    target = module.repository.github_branch_protection.this
  }
  override_resource {
    target = module.repository.github_repository_collaborators.this
  }
  override_resource {
    target = module.repository.github_repository_dependabot_security_updates.this
  }
  override_resource {
    target = module.repository.github_actions_repository_permissions.this
  }
  override_resource {
    target = module.repository.github_workflow_repository_permissions.this
  }
  override_resource {
    target = module.repository.github_repository_deploy_key.this
  }
  override_resource {
    target = module.repository.github_actions_variable.this
  }
  override_resource {
    target = module.repository.github_repository_environment.this
  }
  override_resource {
    target = module.repository.github_repository_environment_deployment_policy.this
  }
  override_resource {
    target = module.repository.github_repository_vulnerability_alerts.this
  }
  override_resource {
    target = module.repository.github_repository_pages.this
  }
  override_data {
    target = data.github_repository.live
    values = { visibility = "private" }
  }

  assert {
    condition = toset(keys(output.import_keys)) == toset([
      "repository", "branch_default", "rulesets", "branch_protections", "collaborators",
      "dependabot_security_updates", "actions_permissions", "workflow_permissions",
      "deploy_keys", "variables", "environments", "deployment_policies",
      "pages", "vulnerability_alerts",
    ])
    error_message = "every import key of the contract must be kept"
  }
  assert {
    condition     = output.import_keys.deployment_policies == { "production/main" = "demo:production:303" }
    error_message = "deployment policies must be keyed <env>/<pattern>"
  }
  assert {
    condition     = keys(local.effective.variables) == ["FROM_DEFAULTS", "SOME_NAME"]
    error_message = "defaults and repo variables must merge by key"
  }
  assert {
    condition     = local.effective.merge.delete_branch_on_merge == false && local.effective.features.wiki == true
    error_message = "repo values must win inside object sections"
  }
  assert {
    condition     = local.effective.actions.selected.patterns_allowed == ["acme-org/*"]
    error_message = "actions.selected must reach the effective config"
  }
}

# defaults.yaml pages: null, repo file silent: no Pages (merge(null, null)
# would be {} and the module would plan a workflow Pages block).
run "null_object_section_in_defaults_stays_null" {
  command = plan

  variables {
    config_dir = "tests/fixtures/null_sections_defaults"
  }

  assert {
    condition     = contains(keys(local.effective), "pages") && local.effective.pages == null
    error_message = "defaults pages: null with no repo pages must give effective pages = null"
  }
  assert {
    condition     = contains(keys(local.effective), "access") && local.effective.access == null
    error_message = "defaults access: null with no repo access must give effective access = null"
  }
}

# labels is a keyed section: a repo entry replaces the defaults entry (bug),
# a null entry removes one (wontfix), a new entry is added (Feature).
run "labels_merge_by_key" {
  command = plan

  variables {
    config_dir = "tests/fixtures/labels"
  }

  assert {
    condition     = jsonencode(sort(keys(local.effective.labels))) == jsonencode(["Feature", "bug"])
    error_message = "labels must merge by key: ${jsonencode(local.effective.labels)}"
  }
  assert {
    condition     = local.effective.labels.bug.color == "B60205" && lookup(local.effective.labels.bug, "description", null) == null
    error_message = "the repo entry bug must replace the defaults entry whole"
  }
  assert {
    condition     = local.effective.labels.Feature.description == "New feature"
    error_message = "a repo-only entry must be kept"
  }
}

run "labels_from_defaults" {
  command = plan

  variables {
    repo       = "inherits"
    config_dir = "tests/fixtures/labels"
  }

  assert {
    condition     = jsonencode(sort(keys(local.effective.labels))) == jsonencode(["bug", "wontfix"])
    error_message = "a repo file without labels must get the defaults labels"
  }
}

# labels: null in the repo file leaves labels unmanaged (not an empty,
# authoritative set), and so does defaults labels: null with the repo silent.
run "labels_null_unmanaged" {
  command = plan

  variables {
    repo       = "off"
    config_dir = "tests/fixtures/labels"
  }

  assert {
    condition     = !contains(keys(local.effective), "labels")
    error_message = "labels: null in the repo file must leave labels unmanaged"
  }
}

run "labels_null_defaults_unmanaged" {
  command = plan

  variables {
    config_dir = "tests/fixtures/labels_null_defaults"
  }

  assert {
    condition     = !contains(keys(local.effective), "labels")
    error_message = "defaults labels: null with a silent repo file must leave labels unmanaged"
  }
}

# An archived repository is frozen: its own labels are ignored too.
run "labels_archived_ignored" {
  command = plan

  variables {
    repo       = "frozen"
    config_dir = "tests/fixtures/labels"
  }

  assert {
    condition     = !contains(keys(local.effective), "labels")
    error_message = "an archived repo must not manage labels"
  }
}

run "labels_absent_unmanaged" {
  command = plan

  variables {
    config_dir = "tests/fixtures/merge"
  }

  assert {
    condition     = !contains(keys(local.effective), "labels")
    error_message = "no labels key in either file must leave labels unmanaged"
  }
}

# org/org.yaml settings.members_can_fork_private_repositories: false reaches
# the module, which then does not send allow_forking: false (reported to fail
# with 422; see modules/repository/tests/forking.tftest.hcl).
run "org_forbidding_private_forking_reaches_module" {
  command = plan

  variables {
    owner_kind = "org"
    config_dir = "tests/fixtures/forking_forbidden"
  }

  assert {
    condition     = local.org_forbids_private_forking == true
    error_message = "members_can_fork_private_repositories: false must reach the module"
  }
}

run "org_allowing_private_forking" {
  command = plan

  variables {
    owner_kind = "org"
    config_dir = "tests/fixtures/forking_allowed"
  }

  assert {
    condition     = local.org_forbids_private_forking == false
    error_message = "members_can_fork_private_repositories: true must not forbid"
  }
}

run "org_settings_without_forking_key" {
  command = plan

  variables {
    owner_kind = "org"
    config_dir = "tests/fixtures/forking_unset"
  }

  assert {
    condition     = local.org_forbids_private_forking == false
    error_message = "an org.yaml without the setting must not forbid"
  }
}

run "org_without_org_yaml" {
  command = plan

  variables {
    owner_kind = "org"
    repo       = "empty"
    config_dir = "tests/fixtures/empty"
  }

  assert {
    condition     = local.org_forbids_private_forking == false
    error_message = "a config without org/org.yaml must not forbid"
  }
}

run "user_owner_ignores_org_yaml" {
  command = plan

  variables {
    owner_kind = "user"
    config_dir = "tests/fixtures/forking_forbidden"
  }

  assert {
    condition     = local.org_forbids_private_forking == false
    error_message = "a user owner has no org policy"
  }
}

run "dependabot_labels_join_authoritative_map" {
  command = plan
  variables {
    config_dir             = "tests/fixtures/labels"
    dependabot_labels_json = "{\"dependencies\":{\"color\":\"0366d6\"},\"bug\":{\"color\":\"000000\"}}"
  }
  assert {
    condition     = local.effective.labels["dependencies"].color == "0366d6" && local.effective.labels["bug"].color == "B60205"
    error_message = "configured labels win and generated labels join the authoritative map"
  }
}

# custom_properties merge by key: defaults.yaml sets team and tier, demo
# overrides tier, drops team with null and adds languages and public_ok.
# Every value reaches the module as a list (a boolean as "true"/"false"),
# with its type from org/custom-properties.yaml.
run "custom_properties_merge_and_normalise" {
  command = plan

  variables {
    owner_kind   = "org"
    config_dir   = "tests/fixtures/custom_properties"
    imports_file = "tests/fixtures/custom_properties/imports.json"
  }

  override_resource {
    target = module.repository.github_repository.this
  }
  override_resource {
    target = module.repository.github_repository_custom_property.this
  }
  override_data {
    target = data.github_repository.live
    values = { visibility = "private" }
  }

  assert {
    condition     = jsonencode(local.effective.custom_properties) == jsonencode({ languages = ["go"], public_ok = ["false"], tier = ["prod"] })
    error_message = "custom_properties must merge by key, drop nulls and normalise to lists: ${jsonencode(local.effective.custom_properties)}"
  }
  assert {
    condition     = local.custom_property_types == { languages = "multi_select", public_ok = "true_false", team = "string", tier = "single_select" }
    error_message = "the types must come from org/custom-properties.yaml"
  }
  assert {
    condition     = toset(keys(module.repository.custom_property_names)) == toset(["languages", "public_ok", "tier"])
    error_message = "the module must manage the three effective values"
  }
  assert {
    condition     = jsonencode(output.import_keys.custom_properties) == jsonencode({ tier = "acme-org:demo:tier" })
    error_message = "only tier is in the YAML and live: ${jsonencode(output.import_keys)}"
  }
  # Live values the YAML does not set are checked by the engine
  # (repoUnlistedProperties), which knows each property's default.
  assert {
    condition     = length([for e in output.unmanaged : e if startswith(e, "custom_properties[")]) == 0
    error_message = "custom_properties must not be reported in unmanaged: ${jsonencode(output.unmanaged)}"
  }
}

run "custom_properties_inherited_from_defaults" {
  command = plan

  variables {
    owner_kind = "org"
    repo       = "inherit"
    config_dir = "tests/fixtures/custom_properties"
  }

  assert {
    condition     = jsonencode(local.effective.custom_properties) == jsonencode({ team = ["platform"], tier = ["internal"] })
    error_message = "defaults.yaml values must apply: ${jsonencode(local.effective.custom_properties)}"
  }
}

# A user owner never reads org/custom-properties.yaml (the module refuses
# custom_properties for a user; validate names the files first).
run "user_owner_reads_no_custom_property_types" {
  command = plan

  variables {
    owner_kind = "user"
    repo       = "empty"
    config_dir = "tests/fixtures/custom_properties_user"
  }

  assert {
    condition     = local.custom_property_types == {}
    error_message = "a user owner must not read org/custom-properties.yaml"
  }
}

# A repository whose effective config sets no custom property gets no
# custom_properties key in import_keys, even when the import map has live
# values: the output stays as it was before custom properties, so a config
# repo that has not opted in plans no output change.
run "custom_properties_absent_no_import_keys_entry" {
  command = plan

  variables {
    owner_kind   = "org"
    repo         = "empty"
    config_dir   = "tests/fixtures/empty"
    imports_file = "tests/fixtures/custom_properties/imports.json"
  }

  override_resource {
    target = module.repository.github_repository.this
  }
  override_data {
    target = data.github_repository.live
    values = { visibility = "private" }
  }

  assert {
    condition     = !contains(keys(output.import_keys), "custom_properties")
    error_message = "import_keys must have no custom_properties key: ${jsonencode(output.import_keys)}"
  }
}
