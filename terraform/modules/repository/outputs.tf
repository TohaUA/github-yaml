output "repo_id" {
  description = "GitHub numeric ID of the repository."
  value       = github_repository.this.repo_id
}

output "node_id" {
  description = "GraphQL node ID of the repository."
  value       = github_repository.this.node_id
}

output "name" {
  description = "Repository name."
  value       = github_repository.this.name
}

output "archived" {
  description = "Whether the repository is archived."
  value       = github_repository.this.archived
}

output "dependabot_security_updates_managed" {
  description = "Whether the module manages github_repository_dependabot_security_updates (false while alerts and security updates are off and keep_security_updates is false; see security.tf)."
  value       = length(github_repository_dependabot_security_updates.this) == 1
}
