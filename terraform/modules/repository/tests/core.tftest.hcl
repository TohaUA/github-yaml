mock_provider "github" {}

variables {
  name       = "demo"
  owner_kind = "user"
}

run "defaults_produce_private_repo" {
  command = plan

  variables {
    config = {}
  }

  assert {
    condition     = github_repository.this.visibility == "private"
    error_message = "visibility must default to private"
  }
  assert {
    condition     = github_repository.this.archive_on_destroy == true
    error_message = "archive_on_destroy must always be true"
  }
  assert {
    condition     = github_repository.this.archived == false
    error_message = "archived must default to false"
  }
  assert {
    condition     = github_repository.this.is_template == false
    error_message = "is_template must default to false"
  }

  # features: README defaults table
  assert {
    condition     = github_repository.this.has_issues == true
    error_message = "features.issues must default to true"
  }
  assert {
    condition     = github_repository.this.has_wiki == true
    error_message = "features.wiki must default to true"
  }
  assert {
    condition     = github_repository.this.has_projects == true
    error_message = "features.projects must default to true"
  }
  assert {
    condition     = github_repository.this.has_discussions == false
    error_message = "features.discussions must default to false"
  }
  assert {
    condition     = github_repository.this.has_downloads == true
    error_message = "features.downloads must default to true"
  }

  # merge: README defaults table
  assert {
    condition     = github_repository.this.allow_merge_commit == true
    error_message = "merge.merge_commit must default to true"
  }
  assert {
    condition     = github_repository.this.allow_squash_merge == true
    error_message = "merge.squash must default to true"
  }
  assert {
    condition     = github_repository.this.allow_rebase_merge == true
    error_message = "merge.rebase must default to true"
  }
  assert {
    condition     = github_repository.this.allow_auto_merge == false
    error_message = "merge.auto_merge must default to false"
  }
  assert {
    condition     = github_repository.this.delete_branch_on_merge == false
    error_message = "merge.delete_branch_on_merge must default to false"
  }
  assert {
    condition     = github_repository.this.allow_update_branch == false
    error_message = "merge.update_branch must default to false"
  }
  assert {
    condition     = github_repository.this.squash_merge_commit_title == "COMMIT_OR_PR_TITLE"
    error_message = "merge.squash_title must default to COMMIT_OR_PR_TITLE"
  }
  assert {
    condition     = github_repository.this.squash_merge_commit_message == "COMMIT_MESSAGES"
    error_message = "merge.squash_message must default to COMMIT_MESSAGES"
  }
  assert {
    condition     = github_repository.this.merge_commit_title == "MERGE_MESSAGE"
    error_message = "merge.merge_title must default to MERGE_MESSAGE"
  }
  assert {
    condition     = github_repository.this.merge_commit_message == "PR_TITLE"
    error_message = "merge.merge_message must default to PR_TITLE"
  }
  assert {
    condition     = local.unread.web_commit_signoff_required == false
    error_message = "merge.web_commit_signoff_required must default to false"
  }

  assert {
    condition     = github_repository.this.vulnerability_alerts == false
    error_message = "security.vulnerability_alerts must default to false"
  }
  assert {
    condition     = length(github_repository.this.pages) == 0
    error_message = "pages must be absent by default"
  }
  assert {
    condition     = length(github_repository.this.security_and_analysis) == 0
    error_message = "security_and_analysis must be unmanaged by default"
  }
  assert {
    condition     = github_branch_default.this[0].branch == "main"
    error_message = "default_branch must default to main"
  }
}

run "public_must_be_explicit" {
  command = plan

  variables {
    config = { visibility = "public" }
  }

  assert {
    condition     = github_repository.this.visibility == "public"
    error_message = "explicit public must plan public"
  }
}

run "archived_module_passes_null_for_unread_attrs" {
  command = plan

  variables {
    config = {
      archived      = true
      allow_forking = true
      features      = { downloads = true, issues = false }
      merge = {
        merge_commit                = false
        squash                      = true
        rebase                      = false
        auto_merge                  = true
        delete_branch_on_merge      = true
        update_branch               = true
        squash_title                = "PR_TITLE"
        squash_message              = "PR_BODY"
        merge_title                 = "PR_TITLE"
        merge_message               = "PR_BODY"
        web_commit_signoff_required = true
      }
    }
  }

  assert {
    condition     = github_repository.this.archived == true
    error_message = "archived must plan true"
  }

  # What the module passes, not what the provider plans: the real provider
  # still plans its SDK Default for nine of these (see README.md, Archived
  # repositories), and the mock provider applies no defaults at all.
  assert {
    condition     = length(local.unread) == 13
    error_message = "the module must null exactly the 13 attributes the provider does not read back"
  }
  assert {
    condition     = local.unread.has_downloads == null
    error_message = "module must pass null for has_downloads on archived repos"
  }
  assert {
    condition     = local.unread.allow_merge_commit == null
    error_message = "module must pass null for allow_merge_commit on archived repos"
  }
  assert {
    condition     = local.unread.allow_squash_merge == null
    error_message = "module must pass null for allow_squash_merge on archived repos"
  }
  assert {
    condition     = local.unread.allow_rebase_merge == null
    error_message = "module must pass null for allow_rebase_merge on archived repos"
  }
  assert {
    condition     = local.unread.allow_auto_merge == null
    error_message = "module must pass null for allow_auto_merge on archived repos"
  }
  assert {
    condition     = local.unread.delete_branch_on_merge == null
    error_message = "module must pass null for delete_branch_on_merge on archived repos"
  }
  assert {
    condition     = local.unread.allow_update_branch == null
    error_message = "module must pass null for allow_update_branch on archived repos"
  }
  assert {
    condition     = local.unread.squash_merge_commit_title == null
    error_message = "module must pass null for squash_merge_commit_title on archived repos"
  }
  assert {
    condition     = local.unread.squash_merge_commit_message == null
    error_message = "module must pass null for squash_merge_commit_message on archived repos"
  }
  assert {
    condition     = local.unread.merge_commit_title == null
    error_message = "module must pass null for merge_commit_title on archived repos"
  }
  assert {
    condition     = local.unread.merge_commit_message == null
    error_message = "module must pass null for merge_commit_message on archived repos"
  }
  assert {
    condition     = local.unread.web_commit_signoff_required == null
    error_message = "module must pass null for web_commit_signoff_required on archived repos"
  }
  assert {
    condition     = local.unread.allow_forking == null
    error_message = "module must pass null for allow_forking on archived repos"
  }
  assert {
    condition     = github_repository.this.has_issues == false
    error_message = "attributes the provider reads back stay managed for archived repos"
  }
}

run "allow_forking_passed_through_when_not_archived" {
  command = plan

  variables {
    config = { allow_forking = false }
  }

  assert {
    condition     = local.unread.allow_forking == false
    error_message = "allow_forking must be passed through for non-archived repos"
  }
}

run "template_only_on_create" {
  command = plan

  variables {
    config = { template = { owner = "o", repo = "r" } }
  }

  assert {
    condition     = github_repository.this.template[0].repository == "r"
    error_message = "template repository must be set"
  }
  assert {
    condition     = github_repository.this.template[0].owner == "o"
    error_message = "template owner must be set"
  }
  assert {
    condition     = github_repository.this.template[0].include_all_branches == false
    error_message = "template include_all_branches must default to false"
  }
}

run "pages_and_secret_scanning" {
  command = plan

  variables {
    config = {
      pages    = { build_type = "legacy", source_branch = "gh-pages" }
      security = { secret_scanning = "enabled" }
    }
  }

  assert {
    condition     = github_repository.this.pages[0].build_type == "legacy"
    error_message = "pages build_type must pass through"
  }
  assert {
    condition     = github_repository.this.pages[0].source[0].branch == "gh-pages"
    error_message = "pages source branch must pass through"
  }
  assert {
    condition     = github_repository.this.security_and_analysis[0].secret_scanning[0].status == "enabled"
    error_message = "secret_scanning must pass through"
  }
  assert {
    condition     = length(github_repository.this.security_and_analysis[0].secret_scanning_push_protection) == 0
    error_message = "unset push protection must stay unmanaged"
  }
}

run "bad_visibility_rejected" {
  command = plan

  variables {
    config = { visibility = "internal" }
  }

  expect_failures = [var.config]
}

run "bad_merge_enum_rejected" {
  command = plan

  variables {
    config = { merge = { squash_title = "MERGE_MESSAGE" } }
  }

  expect_failures = [var.config]
}

run "legacy_pages_needs_source_branch" {
  command = plan

  variables {
    config = { pages = { build_type = "legacy" } }
  }

  expect_failures = [var.config]
}
