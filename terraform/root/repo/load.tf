# Effective config = module defaults <- defaults.yaml <- repos/<repo>.yaml
# (data contract "Merge rule"). Module defaults are applied by the module's
# optional() attributes; this file merges the two YAML files.

locals {
  repo_path     = "${var.config_dir}/repos/${var.repo}.yaml"
  defaults_path = "${var.config_dir}/defaults.yaml"

  repo_text     = file(local.repo_path)
  defaults_text = fileexists(local.defaults_path) ? file(local.defaults_path) : ""

  # A file that is empty or holds only comment lines means {}. Anything else
  # is decoded as is, without try(): a malformed file fails the run.
  repo_yaml = trimspace(join("\n", [
    for l in split("\n", local.repo_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.repo_text
  defaults_yaml = trimspace(join("\n", [
    for l in split("\n", local.defaults_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.defaults_text

  repo_doc          = yamldecode(local.repo_yaml)
  defaults_doc_full = yamldecode(local.defaults_yaml)

  # Archived repos are frozen: defaults.yaml is not applied at all.
  archived     = lookup(local.repo_doc, "archived", false) == true
  defaults_doc = { for k, v in local.defaults_doc_full : k => v if !local.archived }

  d = local.defaults_doc
  r = local.repo_doc

  # Merged one level deep.
  object_sections = ["features", "merge", "security", "actions", "pages"]
  # Merged by key; a repo entry replaces the defaults entry; null removes it.
  keyed_sections = [
    "rulesets", "branch_protections", "deploy_keys", "variables",
    "environments", "environment_branch_patterns", "labels",
    "custom_properties",
  ]
  # access: one level deep, its collaborators/teams maps merged by key.
  structured = concat(local.object_sections, local.keyed_sections, ["access"])

  # A section the repo file sets to null replaces the defaults section
  # (null for an object section or access, {} for a keyed collection).
  repo_nulls = [for k, v in local.r : k if v == null]

  # Scalars and lists (topics, include, template ...): later wins, whole value.
  plain = merge(
    { for k, v in local.d : k => v if !contains(local.structured, k) },
    { for k, v in local.r : k => v if !contains(local.structured, k) },
  )

  # null when the repo sets the section to null, or when neither file holds a
  # non-null object: merge(null, null) is {}, which the module would expand
  # into defaults (for pages: a planned Pages site).
  sections = {
    for k in local.object_sections :
    k => (
      contains(local.repo_nulls, k) || (lookup(local.d, k, null) == null && lookup(local.r, k, null) == null)
      ? null : merge(lookup(local.d, k, null), lookup(local.r, k, null))
    )
    if contains(keys(local.d), k) || contains(keys(local.r), k)
  }

  # labels, unlike the other keyed sections, is managed only while a non-null
  # labels map applies: the repo file's when it has the key, else defaults'.
  # labels: null (either file) leaves labels unmanaged rather than empty, and
  # an archived repository ignores its own labels too (frozen).
  labels_managed = !local.archived && (
    contains(keys(local.r), "labels") ? local.r.labels != null : lookup(local.d, "labels", null) != null
  )

  keyed = {
    for k in local.keyed_sections : k => {
      for ek, ev in merge(lookup(local.d, k, null), lookup(local.r, k, null)) :
      ek => ev if ev != null && !contains(local.repo_nulls, k)
    }
    if(contains(keys(local.d), k) || contains(keys(local.r), k)) && (k != "labels" || local.labels_managed)
  }

  # merge(null) is {}, so absent and null access both read as {} here.
  d_access = merge(lookup(local.d, "access", null))
  r_access = merge(lookup(local.r, "access", null))
  access_null = (
    contains(keys(local.r), "access") ? lookup(local.r, "access", null) == null : lookup(local.d, "access", null) == null
  )
  access = {
    for k in ["access"] : k => local.access_null ? null : {
      for sk in setunion(keys(local.d_access), keys(local.r_access)) : sk => {
        for ek, ev in merge(lookup(local.d_access, sk, null), lookup(local.r_access, sk, null)) :
        ek => ev if ev != null && !(contains(keys(local.r_access), sk) && lookup(local.r_access, sk, null) == null)
      }
    }
    if contains(keys(local.d), "access") || contains(keys(local.r), "access")
  }

  # custom_properties values become lists of strings, the module's type: a
  # scalar is one element, a boolean "true"/"false" (tostring). Whether a
  # list was given for a single-value property, or a scalar for multi_select,
  # is checked by `github-yaml validate` on the files; the module checks the
  # list length.
  custom_properties = {
    for k in ["custom_properties"] : k => {
      for name, v in local.keyed[k] : name => can(tostring(v)) ? [tostring(v)] : [for x in v : tostring(x)]
    }
    if contains(keys(local.keyed), k)
  }

  effective = merge(local.plain, local.sections, local.keyed, local.access, local.custom_properties, {
    for k in ["labels"] : k => merge(jsondecode(var.dependabot_labels_json), local.keyed[k]) if local.labels_managed
  })

  # The module's default; used by the visibility check.
  visibility = coalesce(lookup(local.effective, "visibility", null), "private")
}

# org/org.yaml settings.members_can_fork_private_repositories: false, for the
# module's allow_forking (allow_forking: false on a non-public repository of
# such an org was reported to fail with 422). Same blank/comment-only rule and
# no try() around the decode; `github-yaml validate` checks org.yaml against its
# schema before any plan. An absent file, settings or key does not forbid.
locals {
  org_path = "${var.config_dir}/org/org.yaml"
  org_text = var.owner_kind == "org" && fileexists(local.org_path) ? file(local.org_path) : ""
  org_yaml = trimspace(join("\n", [
    for l in split("\n", local.org_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.org_text
  org_settings = lookup(yamldecode(local.org_yaml), "settings", null)

  org_forbids_private_forking = local.org_settings == null ? false : lookup(local.org_settings, "members_can_fork_private_repositories", null) == false
}

# org/custom-properties.yaml: property name -> value_type, for the module's
# github_repository_custom_property (create needs the type). Read for an org
# owner only, as org.yaml above; absent means no property is defined.
locals {
  custom_properties_path = "${var.config_dir}/org/custom-properties.yaml"
  custom_properties_text = var.owner_kind == "org" && fileexists(local.custom_properties_path) ? file(local.custom_properties_path) : ""
  custom_properties_yaml = trimspace(join("\n", [
    for l in split("\n", local.custom_properties_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.custom_properties_text

  custom_property_types = { for name, p in yamldecode(local.custom_properties_yaml) : name => p.value_type }
}
