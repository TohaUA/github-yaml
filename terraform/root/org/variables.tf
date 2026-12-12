variable "org" {
  description = "GitHub organisation managed by this stack."
  type        = string
  nullable    = false
}

# org/org.yaml and org/members.yaml must exist; teams.yaml,
# runner-groups.yaml, custom-properties.yaml and rulesets.yaml are optional. Validated here so a missing or malformed
# file stops the run with its name before anything reads it. load.tf decodes
# without try(): this check only fails earlier; it never turns a bad file
# into {}. Same blank/comment-only rule as load.tf (a validation must read
# var.config_dir itself, so it cannot use the locals).
variable "config_dir" {
  description = "Absolute path to the config repository (holds org/ and repos/)."
  type        = string
  nullable    = false

  validation {
    condition     = fileexists("${var.config_dir}/org/org.yaml") && fileexists("${var.config_dir}/org/members.yaml")
    error_message = "org/org.yaml and org/members.yaml must exist in config_dir."
  }

  validation {
    condition = alltrue([
      for f in ["org.yaml", "members.yaml", "teams.yaml", "runner-groups.yaml", "custom-properties.yaml", "rulesets.yaml"] : can(yamldecode(
        trimspace(join("\n", [
          for l in split("\n", fileexists("${var.config_dir}/org/${f}") ? file("${var.config_dir}/org/${f}") : "") : l if length(regexall("^\\s*#", l)) == 0
        ])) == "" ? "{}" : file("${var.config_dir}/org/${f}")
      ))
    ])
    error_message = "A file in org/ is not valid YAML; run github-yaml validate for the position."
  }

  validation {
    condition = can(yamldecode(
      trimspace(join("\n", [
        for l in split("\n", fileexists("${var.config_dir}/defaults.yaml") ? file("${var.config_dir}/defaults.yaml") : "") : l if length(regexall("^\\s*#", l)) == 0
      ])) == "" ? "{}" : file("${var.config_dir}/defaults.yaml")
    ))
    error_message = "defaults.yaml is not valid YAML; run github-yaml validate for the position."
  }
}

# Resolved from live GitHub by `github-yaml plan`, never written by hand.
variable "imports_file" {
  description = "Path to the org stack's import map (.plans/imports/org.json), resolved from live GitHub by github-yaml plan."
  type        = string
  nullable    = false

  validation {
    condition     = fileexists(var.imports_file)
    error_message = "imports_file does not exist; it is resolved from live GitHub by `github-yaml plan` (run task plan, never terraform directly)."
  }
}

# Not a secret, but kept out of the config repo: TF_VAR_billing_email.
variable "billing_email" {
  description = "Billing email of the organisation (github_organization_settings requires it)."
  type        = string
  nullable    = false
}

# A variable default cannot reference path.module, so null means the schemas
# shipped with the engine (local.schema_dir in checks.tf).
variable "schema_dir" {
  description = "Directory holding org, members, teams, runner-groups, custom-properties and org-rulesets .schema.json. null = the engine's schema/."
  type        = string
  default     = null
}
