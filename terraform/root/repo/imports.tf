# var.imports_file (resolved from live GitHub by `github-yaml plan` into
# .plans/imports/repos/<repo>.json) maps resources of an existing repository
# to their import IDs. {} for a repository GitHub does not have: nothing is
# imported, the repository is created. Only entries whose key exists in the
# effective config are kept: an import into a target that is not configured
# fails with "Configuration for import target does not exist". Keys compare
# exactly (environment, ruleset and deploy key names are case-sensitive;
# variable names are uppercase by schema). Every live object of a keyed
# section the filter drops is listed in output.unmanaged; a dropped
# collaborators entry (access: null), labels entry (labels unmanaged),
# pages entry (pages: null), or vulnerability_alerts or
# dependabot_security_updates entry (archived) is not.

locals {
  imports_raw = jsondecode(file(var.imports_file))

  # Always one instance in the module.
  import_single = ["repository", "branch_default", "dependabot_security_updates", "actions_permissions", "workflow_permissions"]

  # Instance keys the module creates, per keyed import entry.
  import_instance_keys = {
    rulesets           = keys(lookup(local.effective, "rulesets", {}))
    branch_protections = keys(lookup(local.effective, "branch_protections", {}))
    deploy_keys        = keys(lookup(local.effective, "deploy_keys", {}))
    variables          = keys(lookup(local.effective, "variables", {}))
    environments       = keys(lookup(local.effective, "environments", {}))
    deployment_policies = flatten([
      for env, patterns in lookup(local.effective, "environment_branch_patterns", {}) : [for p in patterns : "${env}/${p}"]
    ])
    # ID <owner>:<repo>:<property>, built by internal/imports.
    custom_properties = keys(lookup(local.effective, "custom_properties", {}))
  }

  # Keyed sections whose live objects the YAML does not declare are not
  # listed in unmanaged: a live custom property value the YAML does not set
  # is cleared by the engine's API step (repoPropertyClears,
  # internal/runner), which accepts a required property's default.
  unmanaged_exempt = ["custom_properties"]

  import_keys = merge(
    # Dependabot security updates: an archived repository has no security
    # updates resource (modules/repository/security.tf, issue #41).
    { for k in local.import_single : k => local.imports_raw[k] if contains(keys(local.imports_raw), k) && !(k == "dependabot_security_updates" && local.archived) },
    # access = null leaves collaborators unmanaged (no instance).
    { for k in ["collaborators"] : k => local.imports_raw[k] if contains(keys(local.imports_raw), k) && lookup(local.effective, "access", null) != null },
    # labels: imported only while the effective config manages labels.
    { for k in ["labels"] : k => local.imports_raw[k] if contains(keys(local.imports_raw), k) && lookup(local.effective, "labels", null) != null },
    # Dependabot alerts: an archived repository has no alerts resource.
    { for k in ["vulnerability_alerts"] : k => local.imports_raw[k] if contains(keys(local.imports_raw), k) && !local.archived },
    # pages = null leaves Pages unmanaged (no instance).
    { for k in ["pages"] : k => local.imports_raw[k] if contains(keys(local.imports_raw), k) && lookup(local.effective, "pages", null) != null },
    # custom_properties is left out when nothing of it is imported: it is
    # opt-in (org/custom-properties.yaml), and a config repo that has not
    # opted in must keep the output it had before.
    {
      for k, wanted in local.import_instance_keys : k => {
        for name, id in local.imports_raw[k] : name => id if contains(wanted, name)
        } if contains(keys(local.imports_raw), k) && (
        k != "custom_properties" || length(setintersection(keys(local.imports_raw[k]), wanted)) > 0
      )
    },
  )

  # github_repository_dependabot_security_updates has an import entry: the
  # repository is live and the stack's state holds the resource or holds no
  # repository (adoption). The engine leaves the entry out when the state
  # holds the repository but not this resource (created while alerts and
  # security updates were both off), and GitHub has none for a new
  # repository. Without it the module leaves the resource unmanaged while
  # both are off (modules/repository/security.tf).
  keep_security_updates = contains(keys(local.import_keys), "dependabot_security_updates")

  # 0/1 maps for the singular targets.
  import_one = { for k in concat(local.import_single, ["collaborators", "labels", "pages", "vulnerability_alerts"]) : k => { for id in compact([lookup(local.import_keys, k, "")]) : k => id } }

  # GitHub creates the environment github-pages, with a deployment branch
  # policy per Pages source branch, whenever Pages is on. Undeclared, it is
  # GitHub's, not drift; declared, it is managed like any environment.
  pages_env_declared = contains(local.import_instance_keys.environments, "github-pages")

  # Live objects of the keyed sections that the YAML does not declare.
  unmanaged = sort(flatten([
    for k in setsubtract(keys(local.import_instance_keys), local.unmanaged_exempt) : [
      for name in keys(lookup(local.imports_raw, k, {})) : "${k}[${name}]"
      if !contains(keys(lookup(local.import_keys, k, {})), name) && (
        local.pages_env_declared ||
        !(k == "environments" && name == "github-pages") &&
        !(k == "deployment_policies" && startswith(name, "github-pages/"))
      )
    ]
  ]))
}

output "import_keys" {
  description = "Import map after filtering to the effective config (debug). It changes whenever resolution finds a newly created object; gates ignore output changes."
  value       = local.import_keys
}

output "unmanaged" {
  description = "Sorted <section>[<key>] of every live object of a keyed section (rulesets, branch_protections, deploy_keys, variables, environments, deployment_policies) that the YAML does not declare."
  value       = local.unmanaged
}

# The import blocks that use these locals live in imports.blocks.hcl, which
# the engine writes into the extracted root as imports_blocks.tf (Extract,
# internal/runner). `tofu test` crashes on a root with import blocks
# (opentofu/opentofu#4776), so the embedded root holds none.
