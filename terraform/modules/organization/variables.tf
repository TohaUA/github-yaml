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
    condition     = contains(["all", "none", "selected"], var.actions.enabled_repositories)
    error_message = "actions.enabled_repositories must be all, none or selected."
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

variable "oidc" {
  description = "org.yaml oidc. Only subject_claims is the module's (null: the subject template is not managed); custom_properties is applied by the engine's API step."
  type = object({
    subject_claims = optional(list(string))
  })
  default  = {}
  nullable = false

  # Provider v6.13.0 requires at least one key (include_claim_keys
  # MinItems 1); GitHub's REST description asks for unique keys of
  # alphanumerics and underscores (oidc/update-oidc-custom-sub-template-for-org).
  validation {
    condition     = var.oidc.subject_claims == null || length(coalesce(var.oidc.subject_claims, [])) > 0
    error_message = "oidc.subject_claims needs at least one claim key."
  }
  validation {
    condition     = alltrue([for k in coalesce(var.oidc.subject_claims, []) : can(regex("^[A-Za-z0-9_]+$", k))])
    error_message = "oidc.subject_claims keys may contain only alphanumerics and underscores."
  }
  validation {
    condition     = length(distinct(coalesce(var.oidc.subject_claims, []))) == length(coalesce(var.oidc.subject_claims, []))
    error_message = "oidc.subject_claims lists a claim key more than once."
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

variable "custom_properties" {
  description = "custom-properties.yaml: property name -> definition (organization-level custom properties). The schema's rules are repeated here, since the root's schema walk checks keys only."
  type = map(object({
    value_type     = string
    allowed_values = optional(list(string))
    required       = optional(bool, false)
    default_value  = optional(string)
    # "" is what GitHub reports for a definition without a description, so
    # an exported file that omits it plans no change.
    description = optional(string, "")
    # null sends none: the provider argument is Optional+Computed, so the
    # value GitHub has is kept. GitHub always reports it, org_actors for a
    # definition created without it (verified against the GitHub REST API
    # on 2026-12-05), and export writes it; a module default would work as
    # well, but null is kept, as it is harmless.
    values_editable_by = optional(string)
  }))
  default  = {}
  nullable = false

  validation {
    condition     = alltrue([for p in values(var.custom_properties) : contains(["string", "single_select", "multi_select", "true_false", "url"], p.value_type)])
    error_message = "custom property value_type must be string, single_select, multi_select, true_false or url."
  }
  validation {
    condition     = alltrue([for p in values(var.custom_properties) : contains(["single_select", "multi_select"], p.value_type) == (length(coalesce(p.allowed_values, [])) > 0)])
    error_message = "custom property allowed_values is required for single_select and multi_select, and only allowed for them."
  }
  validation {
    condition     = alltrue([for p in values(var.custom_properties) : !p.required || p.default_value != null || contains(["true_false", "multi_select"], p.value_type)])
    error_message = "custom property default_value is required when required is true."
  }
  # GitHub refuses a default for a property that is not required (verified
  # against the GitHub REST API on 2026-12-05: 422 "Validation failed:
  # Default value must be empty").
  validation {
    condition     = alltrue([for p in values(var.custom_properties) : p.default_value == null || p.required])
    error_message = "custom property default_value is allowed only with required: true (GitHub refuses a default for a property that is not required: 422 \"Default value must be empty\")."
  }
  # Provider v6.13.0 reads a true_false or multi_select default back as ""
  # (go-github CustomProperty.DefaultValueString), so such a default would
  # plan an update on every run; and GitHub ties required to a default.
  # Lift both once the provider reads these defaults back.
  validation {
    condition     = alltrue([for p in values(var.custom_properties) : p.default_value == null || !contains(["true_false", "multi_select"], p.value_type)])
    error_message = "custom property default_value is not allowed for true_false or multi_select: provider integrations/github v6.13.0 reads such a default back as empty, so every plan would update it. For a true_false with a default, use single_select with allowed_values [\"true\", \"false\"]."
  }
  validation {
    condition     = alltrue([for p in values(var.custom_properties) : !p.required || !contains(["true_false", "multi_select"], p.value_type)])
    error_message = "custom property required is not allowed for true_false or multi_select, which cannot have the default_value GitHub needs for it. For a required true_false, use single_select with allowed_values [\"true\", \"false\"]."
  }
  validation {
    condition     = alltrue([for p in values(var.custom_properties) : p.default_value == null || !contains(["single_select", "multi_select"], p.value_type) || contains(coalesce(p.allowed_values, []), coalesce(p.default_value, "-"))])
    error_message = "custom property default_value must be one of allowed_values."
  }
  validation {
    condition     = alltrue([for p in values(var.custom_properties) : p.values_editable_by == null || contains(["org_actors", "org_and_repo_actors"], coalesce(p.values_editable_by, "-"))])
    error_message = "custom property values_editable_by must be org_actors or org_and_repo_actors."
  }
}

variable "rulesets" {
  description = "rulesets.yaml: ruleset name -> branch or tag organization ruleset. The schema's rules that the root's key walk cannot check are repeated here. Defaults match the YAML contract (and the repository module's rulesets)."
  type = map(object({
    target      = optional(string, "branch")
    enforcement = optional(string, "active")
    include     = optional(list(string), ["~DEFAULT_BRANCH"])
    exclude     = optional(list(string), [])
    bypass = optional(list(object({
      actor_type = string
      actor_id   = optional(number)
      mode       = optional(string)
    })), [])
    rules = optional(object({
      creation                = optional(bool)
      update                  = optional(bool)
      deletion                = optional(bool)
      non_fast_forward        = optional(bool)
      required_linear_history = optional(bool)
      required_signatures     = optional(bool)
      pull_request = optional(object({
        required_approvals = optional(number)
        dismiss_stale      = optional(bool)
        code_owner_review  = optional(bool)
        last_push_approval = optional(bool)
        resolve_threads    = optional(bool)
      }))
      required_checks = optional(object({
        strict = optional(bool)
        checks = optional(list(object({
          context        = string
          integration_id = optional(number)
        })))
      }))
    }), {})
    # Exactly one of properties or names (validation below). Property
    # conditions are ordered lists, sent in this order (rulesets.tf).
    repositories = object({
      properties = optional(object({
        include = list(object({ name = string, values = list(string) }))
        exclude = optional(list(object({ name = string, values = list(string) })), [])
      }))
      names = optional(object({
        include = list(string)
        exclude = optional(list(string), [])
        # false is what GitHub reports for a name condition that never set
        # it (provider v6.13.0 Read stores false for a missing value).
        protected = optional(bool, false)
      }))
    })
  }))
  default  = {}
  nullable = false

  validation {
    condition     = alltrue([for r in values(var.rulesets) : contains(["branch", "tag"], r.target)])
    error_message = "rulesets.*.target must be branch or tag (push rulesets are not managed)."
  }
  validation {
    condition     = alltrue([for r in values(var.rulesets) : contains(["active", "evaluate", "disabled"], r.enforcement)])
    error_message = "rulesets.*.enforcement must be active, evaluate or disabled."
  }
  validation {
    condition     = alltrue([for r in values(var.rulesets) : (r.repositories.properties == null) != (r.repositories.names == null)])
    error_message = "rulesets.*.repositories takes exactly one of properties or names."
  }
  validation {
    condition = alltrue(flatten([
      for r in values(var.rulesets) : [
        for side in ["include", "exclude"] :
        length(distinct([for c in r.repositories.properties[side] : c.name])) == length(r.repositories.properties[side])
      ] if r.repositories.properties != null
    ]))
    error_message = "rulesets.*.repositories.properties: a property is listed at most once in include and once in exclude."
  }
  validation {
    condition = alltrue([
      for r in values(var.rulesets) :
      r.rules.required_checks == null ? true : length(coalesce(r.rules.required_checks.checks, [])) > 0
    ])
    error_message = "rulesets.*.rules.required_checks needs at least one entry in checks."
  }
}
