locals {
  c        = var.config
  archived = var.config.archived

  # For archived repos the provider skips every update and does not read these
  # attributes back (resource_github_repository.go in v6.11.1; see README.md),
  # so they are left null rather than planned against an unread state.
  # Optional+Computed in the provider (web_commit_signoff_required since
  # 6.13.0), so a null plans as unknown; tests assert these locals instead.
  allow_forking               = local.archived ? null : local.c.allow_forking
  web_commit_signoff_required = local.archived ? null : local.c.merge.web_commit_signoff_required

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
  has_downloads   = local.archived ? null : local.c.features.downloads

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
  web_commit_signoff_required = local.web_commit_signoff_required
  allow_forking               = local.allow_forking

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
