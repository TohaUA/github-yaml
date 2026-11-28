# Import resolution at plan time for the org stack: github-yaml plan writes
# .plans/imports/org.json and passes it as var.imports_file. Logins, team
# slugs and runner group names match case-insensitively and are re-keyed to
# the YAML spelling; every other live member, team or runner group is
# reported in output.unmanaged.
#
# Mock providers execute import blocks, so every run overrides each target
# its imports file actually imports (see load.tftest.hcl).

mock_provider "github" {}

variables {
  org           = "acme-org"
  billing_email = "billing@example.test"
  config_dir    = "tests/fixtures/case_variants"
}

run "member_case_variant_is_imported" {
  command = plan

  variables {
    imports_file = "tests/fixtures/case_variants/member_case.json"
  }

  override_resource {
    target = module.organization.github_membership.this
  }

  assert {
    condition     = output.import_keys.memberships.jdoe == "acme-org:JDoe"
    error_message = "the live member JDoe must be imported as the YAML login jdoe"
  }
  assert {
    condition     = jsonencode(output.unmanaged) == jsonencode([])
    error_message = "nothing may be unmanaged: ${jsonencode(output.unmanaged)}"
  }
}

run "unlisted_live_member_is_unmanaged" {
  command = plan

  variables {
    imports_file = "tests/fixtures/case_variants/member_extra.json"
  }

  override_resource {
    target = module.organization.github_membership.this
  }

  assert {
    condition     = jsonencode(output.unmanaged) == jsonencode(["memberships[extra]"])
    error_message = "the live member extra must be unmanaged: ${jsonencode(output.unmanaged)}"
  }
}

# visibility: all, so data.github_repository.runner_group is not instantiated.
run "runner_group_case_variant_is_imported" {
  command = plan

  variables {
    imports_file = "tests/fixtures/case_variants/runner_group_case.json"
  }

  override_resource {
    target = module.organization.github_actions_runner_group.this
  }

  assert {
    condition     = output.import_keys.runner_groups.linux == "7"
    error_message = "the live runner group Linux must be imported as the YAML group linux"
  }
  assert {
    condition     = jsonencode(output.unmanaged) == jsonencode([])
    error_message = "nothing may be unmanaged: ${jsonencode(output.unmanaged)}"
  }
}

run "team_case_variant_is_imported" {
  command = plan

  variables {
    imports_file = "tests/fixtures/case_variants/team_case.json"
  }

  override_resource {
    target = module.organization.github_team.this
  }

  assert {
    condition     = output.import_keys.teams.Platform == "9"
    error_message = "the live team platform must be imported as the YAML team Platform"
  }
  assert {
    condition     = jsonencode(output.unmanaged) == jsonencode([])
    error_message = "nothing may be unmanaged: ${jsonencode(output.unmanaged)}"
  }
}

run "missing_imports_file_fails" {
  command = plan

  variables {
    imports_file = "tests/fixtures/none.json"
  }

  expect_failures = [var.imports_file]
}
