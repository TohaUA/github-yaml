# Absent keys are null and take the provider default. prevent_destroy: the
# provider's delete does not remove anything, it PATCHes the organization
# with billing_email = "email@example.com" (v6.13.0
# resource_github_organization_settings.go:519-554).
resource "github_organization_settings" "this" {
  billing_email = var.billing_email

  advanced_security_enabled_for_new_repositories               = var.settings.advanced_security_enabled_for_new_repositories
  blog                                                         = var.settings.blog
  company                                                      = var.settings.company
  default_repository_permission                                = var.settings.default_repository_permission
  dependabot_alerts_enabled_for_new_repositories               = var.settings.dependabot_alerts_enabled_for_new_repositories
  dependabot_security_updates_enabled_for_new_repositories     = var.settings.dependabot_security_updates_enabled_for_new_repositories
  dependency_graph_enabled_for_new_repositories                = var.settings.dependency_graph_enabled_for_new_repositories
  description                                                  = var.settings.description
  email                                                        = var.settings.email
  has_organization_projects                                    = var.settings.has_organization_projects
  has_repository_projects                                      = var.settings.has_repository_projects
  location                                                     = var.settings.location
  members_can_create_internal_repositories                     = var.settings.members_can_create_internal_repositories
  members_can_create_pages                                     = var.settings.members_can_create_pages
  members_can_create_private_pages                             = var.settings.members_can_create_private_pages
  members_can_create_private_repositories                      = var.settings.members_can_create_private_repositories
  members_can_create_public_pages                              = var.settings.members_can_create_public_pages
  members_can_create_public_repositories                       = var.settings.members_can_create_public_repositories
  members_can_create_repositories                              = var.settings.members_can_create_repositories
  members_can_fork_private_repositories                        = var.settings.members_can_fork_private_repositories
  name                                                         = var.settings.name
  secret_scanning_enabled_for_new_repositories                 = var.settings.secret_scanning_enabled_for_new_repositories
  secret_scanning_push_protection_enabled_for_new_repositories = var.settings.secret_scanning_push_protection_enabled_for_new_repositories
  twitter_username                                             = var.settings.twitter_username
  web_commit_signoff_required                                  = var.settings.web_commit_signoff_required

  lifecycle {
    prevent_destroy = true
  }
}
