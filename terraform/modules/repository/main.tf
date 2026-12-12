locals {
  c        = var.config
  archived = var.config.archived

  # The 12 attributes the module sets that the provider never reads back for
  # an archived repo (resource_github_repository.go v6.13.0 Read, lines
  # 848-862; has_downloads, the 13th there, is not managed). The module
  # passes null for all of them when archived. The provider still plans its SDK
  # Default for nine of them (allow_merge_commit, allow_squash_merge,
  # allow_rebase_merge, allow_auto_merge, delete_branch_on_merge,
  # squash_merge_commit_title, squash_merge_commit_message, merge_commit_title,
  # merge_commit_message), so a real plan shows those defaults, not null. That
  # is harmless: Update returns early for archived repos (lines 925-928), and
  # the engine's Classify allowlist treats those nine as state-only. Tests assert
  # these locals, i.e. what the module passes, not what the provider plans.
  unread = {
    allow_merge_commit          = local.archived ? null : local.c.merge.merge_commit
    allow_squash_merge          = local.archived ? null : local.c.merge.squash
    allow_rebase_merge          = local.archived ? null : local.c.merge.rebase
    allow_auto_merge            = local.archived ? null : local.c.merge.auto_merge
    delete_branch_on_merge      = local.archived ? null : local.c.merge.delete_branch_on_merge
    allow_update_branch         = local.archived ? null : local.c.merge.update_branch
    squash_merge_commit_title   = local.archived ? null : local.c.merge.squash_title
    squash_merge_commit_message = local.archived ? null : local.c.merge.squash_message
    merge_commit_title          = local.archived ? null : local.c.merge.merge_title
    merge_commit_message        = local.archived ? null : local.c.merge.merge_message
    web_commit_signoff_required = local.archived ? null : local.c.merge.web_commit_signoff_required
    allow_forking               = local.archived || local.forking_forbidden_false ? null : local.c.allow_forking
  }

  # allow_forking: false on a non-public repository of an organization that
  # forbids private forking is not sent: it was reported to fail with 422 (on
  # create, after the repository exists, which would leave it tainted), and
  # the org policy governs forking there. Optional+Computed, so null keeps the
  # state's value and an existing repository plans no change. true is still
  # sent and shown.
  forking_forbidden_false = (
    var.owner_kind == "org" && var.org_forbids_private_forking &&
    local.c.visibility != "public" && local.c.allow_forking == false
  )

  # Not managed for an archived repository (issue #47): GitHub turns push
  # protection off on archive and the provider's Update returns early for an
  # archived repository, so a block would plan the same update on every run.
  # security_and_analysis is Optional+Computed, so no block keeps the state's
  # value and plans no change.
  security_and_analysis = (
    local.archived ||
    (local.c.security.secret_scanning == null && local.c.security.secret_scanning_push_protection == null)
  ) ? [] : [local.c.security]
}

resource "github_repository" "this" {
  name         = var.name
  description  = local.c.description
  homepage_url = local.c.homepage
  visibility   = local.c.visibility
  archived     = local.archived
  is_template  = local.c.is_template
  topics       = local.c.topics

  has_issues      = local.c.features.issues
  has_wiki        = local.c.features.wiki
  has_projects    = local.c.features.projects
  has_discussions = local.c.features.discussions

  allow_merge_commit          = local.unread.allow_merge_commit
  allow_squash_merge          = local.unread.allow_squash_merge
  allow_rebase_merge          = local.unread.allow_rebase_merge
  allow_auto_merge            = local.unread.allow_auto_merge
  delete_branch_on_merge      = local.unread.delete_branch_on_merge
  allow_update_branch         = local.unread.allow_update_branch
  squash_merge_commit_title   = local.unread.squash_merge_commit_title
  squash_merge_commit_message = local.unread.squash_merge_commit_message
  merge_commit_title          = local.unread.merge_commit_title
  merge_commit_message        = local.unread.merge_commit_message
  web_commit_signoff_required = local.unread.web_commit_signoff_required
  allow_forking               = local.unread.allow_forking

  # A new repo needs a commit before github_branch_default can point at a
  # branch; a template or a fork supplies its own. Create-only, see
  # ignore_changes.
  auto_init = local.c.template == null && local.c.fork == null ? true : null

  # Fork on create (provider 6.13.0: Create forks when fork == "true"; Read
  # sets fork "false" and empty sources for a non-fork). Null when config has
  # no fork, never "false": the attributes are Optional+Computed, so null
  # keeps the state's values.
  fork         = local.c.fork == null ? null : "true"
  source_owner = local.c.fork == null ? null : local.c.fork.owner
  source_repo  = local.c.fork == null ? null : local.c.fork.repo

  # Never delete a repository: destroy archives it instead.
  archive_on_destroy = true

  dynamic "template" {
    for_each = local.c.template == null ? [] : [local.c.template]
    content {
      owner                = template.value.owner
      repository           = template.value.repo
      include_all_branches = template.value.include_all_branches
    }
  }

  dynamic "security_and_analysis" {
    for_each = local.security_and_analysis
    content {
      dynamic "secret_scanning" {
        for_each = security_and_analysis.value.secret_scanning == null ? [] : [security_and_analysis.value.secret_scanning]
        content {
          status = secret_scanning.value
        }
      }
      dynamic "secret_scanning_push_protection" {
        for_each = security_and_analysis.value.secret_scanning_push_protection == null ? [] : [security_and_analysis.value.secret_scanning_push_protection]
        content {
          status = secret_scanning_push_protection.value
        }
      }
    }
  }

  lifecycle {
    # All only matter when the repository is created; GitHub reports the
    # template back and never reports auto_init, so neither may plan a change.
    # fork, source_owner and source_repo replace the repository when they
    # change from a non-empty value (provider 6.13.0
    # ForceNewIfChange(valueChangedButNotEmpty)), so a detach (live fork
    # "false") or a renamed parent must never reach the plan.
    # pages and has_downloads are deprecated in provider 6.13.0 and no longer
    # set. Both are Optional and not Computed, so without ignore_changes a
    # state that holds them would plan "- pages" (Update calls DisablePages
    # and deletes the site) or "has_downloads: true -> null". Pages live on
    # github_repository_pages (pages.tf) and Dependabot alerts on
    # github_repository_vulnerability_alerts (vulnerability_alerts.tf).
    ignore_changes = [template, auto_init, fork, source_owner, source_repo, pages, has_downloads]
  }
}

resource "github_branch_default" "this" {
  count = local.c.default_branch == null ? 0 : 1

  repository = github_repository.this.name
  branch     = local.c.default_branch
}
