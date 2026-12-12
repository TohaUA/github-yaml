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

output "custom_property_names" {
  description = "Property name -> property_type of each managed custom property value."
  value       = { for k, p in github_repository_custom_property.this : k => p.property_type }
}
