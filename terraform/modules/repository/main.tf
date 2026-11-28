locals {
  c        = var.config
  archived = var.config.archived

  # Attributes the provider never reads back for an archived repo
  # (resource_github_repository.go v6.11.1 lines 838-852). The module passes
  # null for all of them when archived. The provider still plans its SDK
  # Default for nine of them (allow_merge_commit, allow_squash_merge,
  # allow_rebase_merge, allow_auto_merge, delete_branch_on_merge,
  # squash_merge_commit_title, squash_merge_commit_message, merge_commit_title,
  # merge_commit_message), so a real plan shows those defaults, not null. That
  # is harmless: Update returns early for archived repos (lines 914-917), and
  # the engine's Classify allowlist treats those nine as state-only. Tests assert
  # these locals, i.e. what the module passes, not what the provider plans.
  unread = {
    has_downloads               = local.archived ? null : local.c.features.downloads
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
    allow_forking               = local.archived ? null : local.c.allow_forking
  }

  security_and_analysis = (
    local.c.security.secret_scanning == null && local.c.security.secret_scanning_push_protection == null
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
  has_downloads   = local.unread.has_downloads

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

  vulnerability_alerts = local.c.security.vulnerability_alerts

  # A new repo needs a commit before github_branch_default can point at a
  # branch; a template supplies its own. Create-only, see ignore_changes.
  auto_init = local.c.template == null ? true : null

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

  dynamic "pages" {
    for_each = local.c.pages == null ? [] : [local.c.pages]
    content {
      build_type = pages.value.build_type
      cname      = pages.value.cname

      dynamic "source" {
        for_each = pages.value.source_branch == null ? [] : [pages.value]
        content {
          branch = source.value.source_branch
          path   = source.value.source_path
        }
      }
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
    # Both only matter when the repository is created; GitHub reports the
    # template back and never reports auto_init, so neither may plan a change.
    ignore_changes = [template, auto_init]
  }
}

resource "github_branch_default" "this" {
  count = local.c.default_branch == null ? 0 : 1

  repository = github_repository.this.name
  branch     = local.c.default_branch
}
