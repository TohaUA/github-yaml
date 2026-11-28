# Import resolution at plan time: github-yaml plan writes the live import map
# to .plans/imports/repos/<repo>.json and passes it as var.imports_file. The
# root imports only what the YAML declares, and reports every other live
# object of a keyed section in output.unmanaged.
#
# Mock providers execute import blocks, so every run overrides each target
# its imports file actually imports (see load.tftest.hcl).

mock_provider "github" {}

variables {
  owner      = "acme-org"
  owner_kind = "user"
  repo       = "x"
}

# A hand-written repos/x.yaml for a repository that exists on GitHub: the
# repository is imported, not created. The live ruleset main is not in the
# YAML, so it is unmanaged; collaborators (a singleton, with access unset)
# never appear there.
run "hand_written_yaml_imports_repo" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/hand_written"
    imports_file = "tests/fixtures/hand_written/imports.json"
  }

  override_resource {
    target = module.repository.github_repository.this
  }
  override_data {
    target = data.github_repository.live
    values = { visibility = "private" }
  }

  assert {
    condition     = output.import_keys.repository == "x"
    error_message = "the live repository must be imported"
  }
  assert {
    condition     = length(lookup(output.import_keys, "rulesets", {})) == 0
    error_message = "a live ruleset the YAML does not declare must not be imported"
  }
  assert {
    condition     = !contains(keys(output.import_keys), "collaborators")
    error_message = "collaborators must not be imported while access is unset"
  }
  assert {
    condition     = jsonencode(output.unmanaged) == jsonencode(["rulesets[main]"])
    error_message = "unmanaged must list exactly the live ruleset main: ${jsonencode(output.unmanaged)}"
  }
}

# A ruleset added to YAML under a name that already exists on GitHub is
# imported, never created a second time.
run "yaml_ruleset_already_live_is_imported" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/ruleset_live"
    imports_file = "tests/fixtures/hand_written/imports.json"
  }

  override_resource {
    target = module.repository.github_repository.this
  }
  override_resource {
    target = module.repository.github_repository_ruleset.this
  }
  override_data {
    target = data.github_repository.live
    values = { visibility = "private" }
  }

  assert {
    condition     = output.import_keys.rulesets.main == "x:1"
    error_message = "the declared ruleset main must be imported with its live ID"
  }
  assert {
    condition     = jsonencode(output.unmanaged) == jsonencode([])
    error_message = "nothing may be unmanaged: ${jsonencode(output.unmanaged)}"
  }
}

# Environment names compare exactly: prod in YAML never meets live Prod, so
# Prod is unmanaged (and the runner's case guard fails the stack first).
run "case_variant_environment_is_unmanaged" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/env_case"
    imports_file = "tests/fixtures/env_case/imports.json"
  }

  assert {
    condition     = jsonencode(output.unmanaged) == jsonencode(["environments[Prod]"])
    error_message = "the live environment Prod must be unmanaged: ${jsonencode(output.unmanaged)}"
  }
}

run "missing_imports_file_fails" {
  command = plan

  variables {
    config_dir   = "tests/fixtures/hand_written"
    imports_file = "tests/fixtures/none.json"
  }

  expect_failures = [var.imports_file]
}
