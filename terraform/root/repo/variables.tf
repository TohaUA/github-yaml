variable "owner" {
  description = "GitHub user or organisation that owns the repository."
  type        = string
  nullable    = false
}

variable "owner_kind" {
  description = "user | org."
  type        = string
  nullable    = false

  validation {
    condition     = contains(["user", "org"], var.owner_kind)
    error_message = "owner_kind must be user or org."
  }
}

variable "config_dir" {
  description = "Absolute path to the config repository (holds repos/ and defaults.yaml)."
  type        = string
  nullable    = false
}

# Resolved from live GitHub by `github-yaml plan`, never written by hand.
variable "imports_file" {
  description = "Path to the stack's import map (.plans/imports/repos/<repo>.json), resolved from live GitHub by github-yaml plan."
  type        = string
  nullable    = false

  validation {
    condition     = fileexists(var.imports_file)
    error_message = "imports_file does not exist; it is resolved from live GitHub by `github-yaml plan` (run task plan, never terraform directly)."
  }
}

# Validated here so a missing or malformed file stops the run before anything
# reads it. load.tf decodes without try(): this check only fails earlier and
# with the file name; it never turns a bad file into {}.
variable "repo" {
  description = "Repository name; repos/<repo>.yaml in config_dir."
  type        = string
  nullable    = false

  validation {
    condition     = can(regex("^[-a-zA-Z0-9_.]{1,100}$", var.repo))
    error_message = "repo must be 1-100 characters of letters, digits, '-', '_' or '.'."
  }

  validation {
    condition     = fileexists("${var.config_dir}/repos/${var.repo}.yaml")
    error_message = "repos/${var.repo}.yaml does not exist in config_dir."
  }

  # Same blank/comment-only rule as load.tf (a validation must read var.repo
  # itself, so it cannot use local.repo_yaml alone).
  validation {
    condition = can(yamldecode(
      trimspace(join("\n", [
        for l in split("\n", file("${var.config_dir}/repos/${var.repo}.yaml")) : l if length(regexall("^\\s*#", l)) == 0
      ])) == "" ? "{}" : file("${var.config_dir}/repos/${var.repo}.yaml")
    ))
    error_message = "repos/${var.repo}.yaml is missing or not valid YAML; run github-yaml validate for the position."
  }
}

# A variable default cannot reference path.module, so null means the schema
# shipped with the engine (local.schema_path in checks.tf).
variable "schema_path" {
  description = "Path to repo.schema.json. null = the engine's schema/repo.schema.json."
  type        = string
  default     = null
}

variable "dependabot_labels_json" {
  description = "Label definitions compiled from the selected Dependabot ecosystems by the engine."
  type        = string
  default     = "{}"
}
