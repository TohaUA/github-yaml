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
