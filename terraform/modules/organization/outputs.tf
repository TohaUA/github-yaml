output "membership_ids" {
  description = "login -> github_membership ID (<org>:<login>)."
  value       = { for k, m in github_membership.this : k => m.id }
}

output "team_ids" {
  description = "slug -> team ID."
  value       = { for k, t in github_team.this : k => t.id }
}

output "runner_group_ids" {
  description = "name -> runner group ID."
  value       = { for k, g in github_actions_runner_group.this : k => g.id }
}

output "custom_property_names" {
  description = "Names of the managed organization custom property definitions."
  value       = sort(keys(github_organization_custom_properties.this))
}

output "ruleset_names" {
  description = "Names of the managed organization rulesets."
  value       = sort(keys(github_organization_ruleset.this))
}
