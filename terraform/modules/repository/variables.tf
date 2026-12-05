variable "name" {
  description = "Repository name."
  type        = string
  nullable    = false

  validation {
    condition     = can(regex("^[-a-zA-Z0-9_.]{1,100}$", var.name))
    error_message = "name must be 1-100 characters of letters, digits, '-', '_' or '.'."
  }
}

variable "owner_kind" {
  description = "Whether the owner is a user account or an organisation: user | org."
  type        = string
  nullable    = false

  validation {
    condition     = contains(["user", "org"], var.owner_kind)
    error_message = "owner_kind must be user or org."
  }
}

# org/org.yaml settings.members_can_fork_private_repositories == false. When
# true, allow_forking: false is not sent for a non-public repository (see
# local.forking_forbidden_false in main.tf). Ignored for a user owner.
variable "org_forbids_private_forking" {
  description = "The owning organization forbids forking of private repositories."
  type        = bool
  default     = false
  nullable    = false
}

# Keep (or import) github_repository_dependabot_security_updates whatever
# the alerts say. The repo root sets it from the live import map: false for a
# repository the plan creates, and for a live one whose stack state holds the
# repository but not this resource (created while both were off). With
# security.vulnerability_alerts and security.dependabot_security_updates both
# off and this false, the resource is not managed (see security.tf).
variable "keep_security_updates" {
  description = "Keep or import github_repository_dependabot_security_updates whatever the alerts say (false: a repository created, or being created, with alerts and security updates off)."
  type        = bool
  default     = true
  nullable    = false
}

# The effective repo object (module defaults <- defaults.yaml <- repo file),
# shaped like repos/<repo>.yaml. Defaults here are GitHub's defaults for a new
# repository, except visibility; see README.md for the table and its sources.
#
# Attributes from rulesets onwards are typed now and used by the child
# resources added in Task 3.
variable "config" {
  description = "Effective repository configuration (see README.md)."
  nullable    = false
  type = object({
    description    = optional(string)
    homepage       = optional(string)
    visibility     = optional(string, "private")
    archived       = optional(bool, false)
    is_template    = optional(bool, false)
    allow_forking  = optional(bool)
    topics         = optional(list(string), [])
    default_branch = optional(string, "main")

    template = optional(object({
      owner                = string
      repo                 = string
      include_all_branches = optional(bool, false)
    }))

    # Create-only, like template. sync is stored and validated now; nothing
    # reads it until the fork-sync command exists.
    fork = optional(object({
      owner = string
      repo  = string
      sync  = optional(string, "off")
    }))

    features = optional(object({
      issues      = optional(bool, true)
      wiki        = optional(bool, true)
      projects    = optional(bool, true)
      discussions = optional(bool, false)
    }), {})

    merge = optional(object({
      merge_commit                = optional(bool, true)
      squash                      = optional(bool, true)
      rebase                      = optional(bool, true)
      auto_merge                  = optional(bool, false)
      delete_branch_on_merge      = optional(bool, false)
      update_branch               = optional(bool, false)
      squash_title                = optional(string, "COMMIT_OR_PR_TITLE")
      squash_message              = optional(string, "COMMIT_MESSAGES")
      merge_title                 = optional(string, "MERGE_MESSAGE")
      merge_message               = optional(string, "PR_TITLE")
      web_commit_signoff_required = optional(bool, false)
    }), {})

    security = optional(object({
      vulnerability_alerts            = optional(bool, false)
      dependabot_security_updates     = optional(bool, false)
      secret_scanning                 = optional(string)
      secret_scanning_push_protection = optional(string)
    }), {})

    actions = optional(object({
      enabled         = optional(bool, true)
      allowed         = optional(string, "all")
      default_token   = optional(string, "read")
      can_approve_prs = optional(bool, false)
      # Allow-list for allowed = "selected"; null = no allow-list sent.
      selected = optional(object({
        github_owned_allowed = bool
        verified_allowed     = optional(bool, false)
        patterns_allowed     = optional(list(string), [])
      }))
    }), {})

    pages = optional(object({
      build_type    = optional(string, "workflow")
      source_branch = optional(string)
      source_path   = optional(string)
      cname         = optional(string)
    }))

    # --- Task 3 (child resources) ---

    rulesets = optional(map(object({
      target      = optional(string)
      enforcement = optional(string)
      include     = optional(list(string))
      exclude     = optional(list(string))
      bypass = optional(list(object({
        actor_type = string
        actor_id   = optional(number)
        mode       = optional(string)
      })))
      rules = optional(object({
        creation                      = optional(bool)
        update                        = optional(bool)
        update_allows_fetch_and_merge = optional(bool)
        deletion                      = optional(bool)
        non_fast_forward              = optional(bool)
        required_linear_history       = optional(bool)
        required_signatures           = optional(bool)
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
      }))
    })), {})

    branch_protections = optional(map(object({
      enforce_admins          = optional(bool)
      require_signed_commits  = optional(bool)
      required_linear_history = optional(bool)
      allows_deletions        = optional(bool)
      allows_force_pushes     = optional(bool)
      required_status_checks = optional(object({
        strict   = optional(bool)
        contexts = optional(list(string))
      }))
      required_pull_request_reviews = optional(object({
        required_approving_review_count = optional(number)
        dismiss_stale_reviews           = optional(bool)
        require_code_owner_reviews      = optional(bool)
        require_last_push_approval      = optional(bool)
      }))
    })), {})

    # null = not managed; {} sub-maps = authoritative empty.
    access = optional(object({
      collaborators = optional(map(string))
      teams         = optional(map(string))
    }))

    deploy_keys = optional(map(object({
      key       = string
      read_only = optional(bool)
    })), {})

    variables = optional(map(string), {})

    environments = optional(map(object({
      wait_timer    = optional(number)
      branch_policy = optional(string)
    })), {})

    environment_branch_patterns = optional(map(list(string)), {})

    # null = not managed (no resource); {} = managed and empty.
    labels = optional(map(object({
      color       = string
      description = optional(string)
    })))

    runner_group = optional(string)

    # Orgs only. Property name -> value(s). The root normalises the YAML
    # value to a list: a scalar is one element, a boolean "true"/"false".
    custom_properties = optional(map(list(string)), {})
  })

  validation {
    condition     = contains(["private", "public"], var.config.visibility)
    error_message = "visibility must be private or public."
  }

  validation {
    condition     = contains(["PR_TITLE", "COMMIT_OR_PR_TITLE"], var.config.merge.squash_title)
    error_message = "merge.squash_title must be PR_TITLE or COMMIT_OR_PR_TITLE."
  }

  validation {
    condition     = contains(["PR_BODY", "COMMIT_MESSAGES", "BLANK"], var.config.merge.squash_message)
    error_message = "merge.squash_message must be PR_BODY, COMMIT_MESSAGES or BLANK."
  }

  validation {
    condition     = contains(["PR_TITLE", "MERGE_MESSAGE"], var.config.merge.merge_title)
    error_message = "merge.merge_title must be PR_TITLE or MERGE_MESSAGE."
  }

  validation {
    condition     = contains(["PR_BODY", "PR_TITLE", "BLANK"], var.config.merge.merge_message)
    error_message = "merge.merge_message must be PR_BODY, PR_TITLE or BLANK."
  }

  validation {
    condition = alltrue([
      for s in [var.config.security.secret_scanning, var.config.security.secret_scanning_push_protection] :
      s == null ? true : contains(["enabled", "disabled"], s)
    ])
    error_message = "security.secret_scanning and security.secret_scanning_push_protection must be enabled, disabled or null."
  }

  validation {
    condition     = contains(["all", "local_only", "selected"], var.config.actions.allowed)
    error_message = "actions.allowed must be all, local_only or selected."
  }

  validation {
    condition     = var.config.actions.selected == null || var.config.actions.allowed == "selected"
    error_message = "actions.selected is only allowed with actions.allowed: selected."
  }

  validation {
    condition     = contains(["read", "write"], var.config.actions.default_token)
    error_message = "actions.default_token must be read or write."
  }

  validation {
    condition     = var.config.pages == null ? true : contains(["legacy", "workflow"], var.config.pages.build_type)
    error_message = "pages.build_type must be legacy or workflow."
  }

  validation {
    condition     = var.config.pages == null ? true : (var.config.pages.build_type != "legacy" || var.config.pages.source_branch != null)
    error_message = "pages.source_branch is required when pages.build_type is legacy."
  }

  # github_repository_pages refuses a source block for a workflow build
  # (CustomizeDiff), and workflow is the default: name it before the plan.
  validation {
    condition     = var.config.pages == null ? true : (var.config.pages.build_type != "workflow" || var.config.pages.source_branch == null)
    error_message = "pages.source_branch is only allowed when pages.build_type is legacy."
  }

  # --- Task 3 (child resources) ---

  validation {
    condition = alltrue([
      for r in values(var.config.rulesets) : r.target == null ? true : contains(["branch", "tag"], r.target)
    ])
    error_message = "rulesets.*.target must be branch or tag."
  }

  validation {
    condition = alltrue([
      for r in values(var.config.rulesets) :
      r.rules == null ? true : (r.rules.required_checks == null ? true : length(coalesce(r.rules.required_checks.checks, [])) > 0)
    ])
    error_message = "rulesets.*.rules.required_checks needs at least one entry in checks."
  }

  # Cross-variable reference: needs Terraform >= 1.9 (versions.tf).
  validation {
    condition = var.owner_kind == "org" || var.config.access == null ? true : (
      length(coalesce(var.config.access.teams, {})) == 0
    )
    error_message = "access.teams is only allowed for org owners."
  }

  validation {
    condition = alltrue([
      for e in values(var.config.environments) :
      e.branch_policy == null ? true : contains(["protected", "custom", "none"], e.branch_policy)
    ])
    error_message = "environments.*.branch_policy must be protected, custom or none."
  }

  validation {
    condition = alltrue([
      for name, e in var.config.environments :
      e.branch_policy != "custom" ? true : length(lookup(var.config.environment_branch_patterns, name, [])) > 0
    ])
    error_message = "an environment with branch_policy custom needs at least one pattern in environment_branch_patterns."
  }

  validation {
    condition = alltrue([
      for name, patterns in var.config.environment_branch_patterns :
      contains(keys(var.config.environments), name) ? var.config.environments[name].branch_policy == "custom" : false
    ])
    error_message = "environment_branch_patterns is only allowed for environments with branch_policy custom."
  }

  validation {
    condition = var.config.labels == null ? true : alltrue([
      for l in values(var.config.labels) : can(regex("^[0-9a-fA-F]{6}$", l.color))
    ])
    error_message = "labels.*.color must be six hex digits without the leading #."
  }

  # --- custom properties (orgs only) ---

  validation {
    condition     = var.owner_kind == "org" || length(var.config.custom_properties) == 0
    error_message = "custom_properties is only allowed for org owners."
  }

  # var.custom_property_types holds every property org/custom-properties.yaml
  # defines; github_repository_custom_property needs the type to create.
  # Names are compared exactly: GitHub matches them case-insensitively, but
  # provider v6.13.0 reads a value back by the exact name.
  validation {
    condition     = var.owner_kind != "org" || alltrue([for k in keys(var.config.custom_properties) : contains(keys(var.custom_property_types), k)])
    error_message = "custom_properties names a property not defined in org/custom-properties.yaml (spell it as there, case included)."
  }

  validation {
    condition = alltrue([
      for k, v in var.config.custom_properties :
      length(v) == 1 || lookup(var.custom_property_types, k, "multi_select") == "multi_select"
    ])
    error_message = "custom_properties takes one value for a property that is not multi_select."
  }

  validation {
    condition = alltrue([
      for k, v in var.config.custom_properties :
      lookup(var.custom_property_types, k, "") != "true_false" || alltrue([for x in v : contains(["true", "false"], x)])
    ])
    error_message = "custom_properties takes true or false for a true_false property."
  }
}

# Property name -> value_type, from org/custom-properties.yaml (the repo root
# reads it for an org owner; {} for a user).
variable "custom_property_types" {
  description = "Custom property name -> value_type (string, single_select, multi_select, true_false, url), from org/custom-properties.yaml."
  type        = map(string)
  default     = {}
  nullable    = false
}
