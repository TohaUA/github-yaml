# var.imports_file (resolved from live GitHub by `github-yaml plan` into
# .plans/imports/org.json) maps existing org resources to their import IDs.
# Keyed entries are kept only for instances the module creates: an import
# into a target that is not configured fails with "Configuration for import
# target does not exist". Every live member, team or runner group the YAML
# does not declare is listed in output.unmanaged, and every live
# organization-level custom property definition while
# org/custom-properties.yaml exists, and every live branch or tag organization
# ruleset while org/rulesets.yaml exists (absent, a file is not
# authoritative; push rulesets are never resolved).
#
# Import IDs (provider v6.13.0):
#   settings            organization ID (numeric)
#   memberships         <org>:<login>
#   teams               team ID or team slug
#   team_members        team slug or team ID
#   runner_groups       runner group ID (numeric)
#   custom_properties   property name
#   rulesets            ruleset ID (numeric)
#   actions_permissions organization name
#   oidc_subject_claims organization name (ImportStatePassthroughContext;
#                       Read ignores the ID and reads the provider's org)

locals {
  imports_raw = jsondecode(file(var.imports_file))

  # Always one instance in the module.
  import_single = ["settings", "actions_permissions"]

  import_instance_keys = {
    memberships       = keys(local.members)
    teams             = keys(local.teams)
    team_members      = [for slug, t in local.teams : slug if length(merge(lookup(t, "members", null))) > 0]
    runner_groups     = keys(local.runner_groups)
    custom_properties = keys(local.custom_properties)
    rulesets          = keys(local.rulesets)
  }

  # Logins and slugs are case-insensitive on GitHub, and a team's or runner
  # group's name updates in place: an entry for these keys matches its
  # configured key whatever the case, and is re-keyed to it (lower(key) ->
  # configured keys). [0] is safe because the module guard
  # (modules/organization/members.tf) rejects YAML keys that differ only in
  # case for member logins (memberships), team slugs (teams and team_members)
  # and runner group names (runner_groups). Two live names that differ only in case would give a
  # duplicate key here, and Terraform fails the plan.
  import_case_insensitive = ["memberships", "team_members", "teams", "runner_groups"]
  import_wanted_lc = {
    for k, wanted in local.import_instance_keys : k => { for w in wanted : lower(w) => w... }
  }

  # Sections whose entry is left out of import_keys when nothing of it is
  # imported: custom_properties and rulesets are opt-in
  # (custom-properties.yaml, rulesets.yaml), and a config repo that has not
  # opted in must keep the output it had before.
  import_omit_empty = ["custom_properties", "rulesets"]

  import_keys = merge(
    { for k in local.import_single : k => local.imports_raw[k] if contains(keys(local.imports_raw), k) },
    {
      for k, wanted in local.import_instance_keys : k => {
        for name, id in local.imports_raw[k] : name => id if contains(wanted, name)
        } if contains(keys(local.imports_raw), k) && !contains(local.import_case_insensitive, k) && (
        !contains(local.import_omit_empty, k) || length(setintersection(keys(local.imports_raw[k]), wanted)) > 0
      )
    },
    { for k, id in local.import_oidc_subject : "oidc_subject_claims" => id },
    {
      for k in local.import_case_insensitive : k => {
        for name, id in local.imports_raw[k] : local.import_wanted_lc[k][lower(name)][0] => id
        if contains(keys(local.import_wanted_lc[k]), lower(name))
      } if contains(keys(local.imports_raw), k)
    },
  )

  # 0/1 maps for the singular targets.
  import_one = { for k in local.import_single : k => { for id in compact([lookup(local.import_keys, k, "")]) : k => id } }

  # The org's OIDC subject template: imported only while org.yaml sets
  # oidc.subject_claims (the module has an instance only then). The engine
  # resolves the entry only then too, and only when GitHub has a custom
  # template (GET .../oidc/customization/sub answers 404 without one,
  # verified against the GitHub REST API on 2026-12-05).
  import_oidc_subject = {
    for id in compact([lookup(local.imports_raw, "oidc_subject_claims", "")]) : "this" => id
    if local.oidc.subject_claims != null
  }

  # Live members, teams and runner groups that the YAML does not declare,
  # compared on lower(), and, while custom-properties.yaml exists, live
  # custom property definitions, compared exactly, as the import above
  # matches them. GitHub matches property names case-insensitively (verified
  # against the GitHub REST API on 2026-12-05), but the engine refuses a
  # YAML name that differs from a live one only in case before this root
  # runs (checkPropertyCase, internal/runner): repository values must be
  # spelled as GitHub has the name, since provider v6.13.0 reads them back
  # by the exact name. A live name the import does not match must not pass
  # unreported. Rulesets likewise, while rulesets.yaml exists, compared
  # exactly. GitHub requires org ruleset names to be unique ignoring case
  # (verified against the GitHub REST API on 2026-12-05: 422 "Name must be
  # unique"), and the engine refuses a YAML name that differs from a live one
  # only in case before this root runs (resolveImports, internal/runner);
  # here such a live name is reported, never imported over.
  # team_members never appears: a team without a members key leaves its
  # membership unmanaged by design.
  unmanaged = sort(concat(
    flatten([
      for k in ["memberships", "teams", "runner_groups"] : [
        for name in keys(lookup(local.imports_raw, k, {})) : "${k}[${name}]"
        if !contains(keys(local.import_wanted_lc[k]), lower(name))
      ]
    ]),
    [
      for name in keys(lookup(local.imports_raw, "custom_properties", {})) : "custom_properties[${name}]"
      if local.custom_properties_present && !contains(local.import_instance_keys.custom_properties, name)
    ],
    [
      for name in keys(lookup(local.imports_raw, "rulesets", {})) : "rulesets[${name}]"
      if local.rulesets_present && !contains(local.import_instance_keys.rulesets, name)
    ],
  ))
}

output "import_keys" {
  description = "Import map after filtering to the effective config (debug). It changes whenever resolution finds a newly created object; gates ignore output changes."
  value       = local.import_keys
}

output "unmanaged" {
  description = "Sorted <section>[<key>] of every live member, team, runner group, (while custom-properties.yaml exists) custom property definition or (while rulesets.yaml exists) branch or tag organization ruleset that the YAML does not declare (compared case-insensitively; custom property and ruleset names exactly)."
  value       = local.unmanaged
}

# The import blocks that use these locals live in imports.blocks.hcl, which
# the engine writes into the extracted root as imports_blocks.tf (Extract,
# internal/runner). `tofu test` crashes on a root with import blocks
# (opentofu/opentofu#4776), so the embedded root holds none.
