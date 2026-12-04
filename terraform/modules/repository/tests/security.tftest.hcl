# Dependabot security updates on a repository the plan creates. Provider
# 6.13.0 Create of github_repository_dependabot_security_updates calls
# DELETE /repos/{owner}/{repo}/automated-security-fixes for enabled = false
# (resource_github_repository_dependabot_security_updates.go). That was
# reported to fail with 422 while vulnerability alerts are off, so a new
# repository with both off failed its first apply. The module does not
# create the resource then (keep_security_updates false: the repo root sets
# it for a repository being created, and for one created that way, whose
# state lacks the resource); an existing repository whose state holds it
# keeps it (keep_security_updates true), so its state and plan do not
# change.

mock_provider "github" {}

variables {
  name       = "demo"
  owner_kind = "user"
}

run "new_repo_alerts_off_not_managed" {
  command = plan

  variables {
    keep_security_updates = false
    config                = { security = { vulnerability_alerts = false, dependabot_security_updates = false } }
  }

  assert {
    condition     = length(github_repository_dependabot_security_updates.this) == 0
    error_message = "a new repository with alerts and security updates off must not send automated-security-fixes"
  }
}

run "new_repo_defaults_not_managed" {
  command = plan

  variables {
    keep_security_updates = false
    config                = {}
  }

  assert {
    condition     = length(github_repository_dependabot_security_updates.this) == 0
    error_message = "a new repository with the security defaults (both off) must not send automated-security-fixes"
  }
}

# An archived repository's vulnerability_alerts is ignored (schema, validate
# warns): it has no alerts resource. So it must not decide whether security
# updates are created either; only dependabot_security_updates does.
run "archived_repo_ignores_alerts" {
  command = plan

  variables {
    keep_security_updates = false
    config                = { archived = true, security = { vulnerability_alerts = true, dependabot_security_updates = false } }
  }

  assert {
    condition     = length(github_repository_dependabot_security_updates.this) == 0
    error_message = "an archived repository's ignored vulnerability_alerts must not create github_repository_dependabot_security_updates"
  }
}

# GitHub turns Dependabot security updates off when a repository is
# archived, and an archived repository refuses the change a managed
# resource would plan (issue #41). So an archived repository has no
# github_repository_dependabot_security_updates, whatever the YAML says and
# whether or not the state held one (the stack root forgets that one).
run "archived_repo_security_updates_not_managed" {
  command = plan

  variables {
    keep_security_updates = true
    config                = { archived = true, security = { vulnerability_alerts = true, dependabot_security_updates = true } }
  }

  assert {
    condition     = length(github_repository_dependabot_security_updates.this) == 0
    error_message = "an archived repository must not manage github_repository_dependabot_security_updates"
  }
  assert {
    condition     = output.dependabot_security_updates_managed == false
    error_message = "dependabot_security_updates_managed must be false for an archived repository"
  }
}

run "new_repo_alerts_on_managed" {
  command = plan

  variables {
    keep_security_updates = false
    config                = { security = { vulnerability_alerts = true } }
  }

  assert {
    condition     = length(github_repository_dependabot_security_updates.this) == 1 && github_repository_dependabot_security_updates.this[0].enabled == false
    error_message = "a new repository with alerts on must manage security updates (false)"
  }
}

run "new_repo_updates_on_managed" {
  command = plan

  variables {
    keep_security_updates = false
    config                = { security = { vulnerability_alerts = true, dependabot_security_updates = true } }
  }

  assert {
    condition     = length(github_repository_dependabot_security_updates.this) == 1 && github_repository_dependabot_security_updates.this[0].enabled == true
    error_message = "a new repository with security updates on must manage them"
  }
}

# An existing repository (imported or created earlier) keeps the resource
# whatever the alerts say: dropping it would plan a destroy, which sends the
# same DELETE.
run "existing_repo_alerts_off_kept" {
  command = apply

  variables {
    keep_security_updates = true
    config                = { security = { vulnerability_alerts = false, dependabot_security_updates = false } }
  }

  assert {
    condition     = length(github_repository_dependabot_security_updates.this) == 1 && github_repository_dependabot_security_updates.this[0].enabled == false
    error_message = "an existing repository with alerts off must keep the resource"
  }
}

# An existing repository that turns alerts and security updates off: the
# resource in state (applied with both on) stays and is updated in place,
# never dropped from the plan.
run "existing_repo_updates_on_applied" {
  command = apply

  variables {
    keep_security_updates = true
    config                = { security = { vulnerability_alerts = true, dependabot_security_updates = true } }
  }

  assert {
    condition     = length(github_repository_dependabot_security_updates.this) == 1 && github_repository_dependabot_security_updates.this[0].enabled == true
    error_message = "an existing repository with security updates on must manage them"
  }
}

run "existing_repo_turns_alerts_off_kept" {
  command = plan

  variables {
    keep_security_updates = true
    config                = { security = { vulnerability_alerts = false, dependabot_security_updates = false } }
  }

  assert {
    condition     = length(github_repository_dependabot_security_updates.this) == 1 && github_repository_dependabot_security_updates.this[0].enabled == false
    error_message = "turning alerts and security updates off on an existing repository must update the resource in state, not drop it"
  }
}
