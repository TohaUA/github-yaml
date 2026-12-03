# allow_forking when the organization forbids forking of private
# repositories (org/org.yaml settings.members_can_fork_private_repositories:
# false). Provider 6.13.0 sends allow_forking for a non-public repository on
# create (resourceGithubRepositoryObject, sent by the Edit that Create ends
# with) and on every change; that was reported to fail with 422 when the org
# forbids private forking. On create the repository already exists by then, so
# it would be left tainted. The module passes null instead of false there:
# allow_forking is Optional+Computed, so null sends nothing and keeps the
# state's value.
#
# Own file: the seed run below applies, and runs in one file share state.

mock_provider "github" {}

variables {
  name       = "demo"
  owner_kind = "org"
}

run "forbidden_private_forking_not_sent_on_create" {
  command = plan

  variables {
    config                      = { visibility = "private", allow_forking = false }
    org_forbids_private_forking = true
  }

  assert {
    condition     = local.unread.allow_forking == null
    error_message = "allow_forking: false must not be sent for a private repo when the org forbids private forking"
  }
}

# The org policy covers non-public repositories only, and the provider never
# sends allow_forking for a public one.
run "public_repo_unaffected_by_policy" {
  command = plan

  variables {
    config                      = { visibility = "public", allow_forking = false }
    org_forbids_private_forking = true
  }

  assert {
    condition     = local.unread.allow_forking == false
    error_message = "allow_forking must be passed through for a public repo"
  }
}

# true contradicts the policy; it is passed through so the plan still shows
# it, not silently dropped.
run "allow_forking_true_still_passed" {
  command = plan

  variables {
    config                      = { visibility = "private", allow_forking = true }
    org_forbids_private_forking = true
  }

  assert {
    condition     = local.unread.allow_forking == true
    error_message = "allow_forking: true must be passed through"
  }
}

run "policy_ignored_for_user_owner" {
  command = plan

  variables {
    owner_kind                  = "user"
    config                      = { visibility = "private", allow_forking = false }
    org_forbids_private_forking = true
  }

  assert {
    condition     = local.unread.allow_forking == false
    error_message = "a user-owned repo has no org policy; allow_forking must be passed through"
  }
}

run "policy_unset_passes_through" {
  command = plan

  variables {
    config = { visibility = "private", allow_forking = false }
  }

  assert {
    condition     = local.unread.allow_forking == false
    error_message = "without the org policy, allow_forking must be passed through (v0.4.2 behaviour)"
  }
}

# An existing repository managed by v0.4.2: state holds allow_forking = false.
# With the policy known, the module passes null, and the planned value is the
# state's, so the attribute plans no change.
run "existing_repo_seed" {
  command = apply

  variables {
    config = { visibility = "private", allow_forking = false }
  }

  assert {
    condition     = github_repository.this.allow_forking == false
    error_message = "seed must hold allow_forking = false in state"
  }
}

run "existing_repo_plans_no_allow_forking_change" {
  command = plan

  variables {
    config                      = { visibility = "private", allow_forking = false }
    org_forbids_private_forking = true
  }

  assert {
    condition     = local.unread.allow_forking == null
    error_message = "module must pass null for allow_forking under the policy"
  }
  assert {
    condition     = github_repository.this.allow_forking == false
    error_message = "allow_forking must keep the state's value (no change)"
  }
}
