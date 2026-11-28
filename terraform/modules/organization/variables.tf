variable "billing_email" {
  description = "Billing email (github_organization_settings requires it); the root takes it from TF_VAR_billing_email."
  type        = string
  nullable    = false
}

variable "protected_admins" {
  description = "Logins that must stay in members as admin (org.yaml protected_admins)."
  type        = list(string)
  default     = []
  nullable    = false
}

# Every argument of github_organization_settings except billing_email, keys
# verbatim (schema/org.schema.json $defs.settings). null = provider default.
variable "settings" {
  description = "org.yaml settings."
  type = object({
    advanced_security_enabled_for_new_repositories               = optional(bool)
    blog                                                         = optional(string)
    company                                                      = optional(string)
    default_repository_permission                                = optional(string)
    dependabot_alerts_enabled_for_new_repositories               = optional(bool)
    dependabot_security_updates_enabled_for_new_repositories     = optional(bool)
    dependency_graph_enabled_for_new_repositories                = optional(bool)
    description                                                  = optional(string)
    email                                                        = optional(string)
    has_organization_projects                                    = optional(bool)
    has_repository_projects                                      = optional(bool)
    location                                                     = optional(string)
    members_can_create_internal_repositories                     = optional(bool)
    members_can_create_pages                                     = optional(bool)
    members_can_create_private_pages                             = optional(bool)
    members_can_create_private_repositories                      = optional(bool)
    members_can_create_public_pages                              = optional(bool)
    members_can_create_public_repositories                       = optional(bool)
    members_can_create_repositories                              = optional(bool)
    members_can_fork_private_repositories                        = optional(bool)
    name                                                         = optional(string)
    secret_scanning_enabled_for_new_repositories                 = optional(bool)
    secret_scanning_push_protection_enabled_for_new_repositories = optional(bool)
    twitter_username                                             = optional(string)
    web_commit_signoff_required                                  = optional(bool)
  })
  default  = {}
  nullable = false
}

variable "actions" {
  description = "org.yaml actions (github_actions_organization_permissions)."
  type = object({
    enabled_repositories = optional(string, "all")
    allowed_actions      = optional(string, "all")
    selected = optional(object({
      github_owned_allowed = bool
      verified_allowed     = optional(bool, false)
      patterns_allowed     = optional(list(string), [])
    }))
  })
  default  = {}
  nullable = false

  validation {
    condition     = contains(["all", "none"], var.actions.enabled_repositories)
    error_message = "actions.enabled_repositories must be all or none (selected needs a repository list the contract does not have)."
  }
  validation {
    condition     = contains(["all", "local_only", "selected"], var.actions.allowed_actions)
    error_message = "actions.allowed_actions must be all, local_only or selected."
  }
  validation {
    condition     = var.actions.selected == null || var.actions.allowed_actions == "selected"
    error_message = "actions.selected is only allowed with actions.allowed_actions = selected."
  }
  # Read fills allowed_actions_config from the live org, so selected without
  # the allow-list would plan it away.
  validation {
    condition     = var.actions.allowed_actions != "selected" || var.actions.selected != null
    error_message = "actions.allowed_actions = selected needs actions.selected (github_owned_allowed, verified_allowed, patterns_allowed)."
  }
}

variable "members" {
  description = "members.yaml: login -> admin | member. Authoritative."
  type        = map(string)
  default     = {}
  nullable    = false

  validation {
    condition     = alltrue([for r in values(var.members) : contains(["admin", "member"], r)])
    error_message = "members roles must be admin or member."
  }
}

variable "teams" {
  description = "teams.yaml: slug -> team."
  type = map(object({
    name        = string
    description = optional(string)
    privacy     = optional(string)
    parent      = optional(string)
    # The provider's Default; Read sets the live value, so it is modelled.
    notification_setting = optional(string, "notifications_enabled")
    members              = optional(map(string), {})
  }))
  default  = {}
  nullable = false

  validation {
    condition     = alltrue([for t in values(var.teams) : t.privacy == null || contains(["closed", "secret"], coalesce(t.privacy, "secret"))])
    error_message = "teams privacy must be closed or secret."
  }
  validation {
    condition     = alltrue(flatten([for t in values(var.teams) : [for r in values(t.members) : contains(["member", "maintainer"], r)]]))
    error_message = "team member roles must be member or maintainer."
  }
  validation {
    condition     = alltrue([for t in values(var.teams) : contains(["notifications_enabled", "notifications_disabled"], t.notification_setting)])
    error_message = "teams notification_setting must be notifications_enabled or notifications_disabled."
  }
}

variable "runner_groups" {
  description = "runner-groups.yaml: name -> group. The built-in Default group is rejected (README)."
  type = map(object({
    visibility                 = string
    allows_public_repositories = optional(bool, false)
    restricted_to_workflows    = optional(bool, false)
    selected_workflows         = optional(list(string), [])
  }))
  default  = {}
  nullable = false

  validation {
    condition     = alltrue([for g in values(var.runner_groups) : contains(["all", "selected", "private"], g.visibility)])
    error_message = "runner group visibility must be all, selected or private."
  }
}

variable "runner_group_repository_ids" {
  description = "Group name -> repository IDs allowed to use it; applied only to groups with visibility selected. The root derives it from repos/*.yaml runner_group."
  type        = map(list(number))
  default     = {}
  nullable    = false
}
