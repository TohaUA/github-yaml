# Reads org/{org,members,teams,runner-groups,custom-properties,rulesets}.yaml and, from every
# repos/*.yaml, only runner_group and archived. A file that is empty or
# holds only comment lines means {}; anything else is decoded as is, without
# try(): a malformed file fails the run (var.config_dir names it first).
# teams.yaml, runner-groups.yaml and custom-properties.yaml may be absent
# ({}). custom-properties.yaml is authoritative only when present
# (custom_properties_present): an absent file leaves live definitions
# unchecked (imports.tf unmanaged). rulesets.yaml may be absent too, with
# the same rule (rulesets_present).
#
# Each file has its own locals: a map over the four files would need one
# value type, and the decoded documents differ in type.

locals {
  org_path           = "${var.config_dir}/org/org.yaml"
  members_path       = "${var.config_dir}/org/members.yaml"
  teams_path         = "${var.config_dir}/org/teams.yaml"
  runner_groups_path = "${var.config_dir}/org/runner-groups.yaml"
  # Also read by terraform/root/repo for each property's value_type.
  custom_properties_path = "${var.config_dir}/org/custom-properties.yaml"
  rulesets_path          = "${var.config_dir}/org/rulesets.yaml"

  org_text           = file(local.org_path)
  members_text       = file(local.members_path)
  teams_text         = fileexists(local.teams_path) ? file(local.teams_path) : ""
  runner_groups_text = fileexists(local.runner_groups_path) ? file(local.runner_groups_path) : ""

  custom_properties_present = fileexists(local.custom_properties_path)
  custom_properties_text    = local.custom_properties_present ? file(local.custom_properties_path) : ""

  rulesets_present = fileexists(local.rulesets_path)
  rulesets_text    = local.rulesets_present ? file(local.rulesets_path) : ""

  # defaults.yaml: only runner_group is read (layered below). Absent means {}.
  defaults_path = "${var.config_dir}/defaults.yaml"
  defaults_text = fileexists(local.defaults_path) ? file(local.defaults_path) : ""

  org_doc = yamldecode(trimspace(join("\n", [
    for l in split("\n", local.org_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.org_text)
  members = yamldecode(trimspace(join("\n", [
    for l in split("\n", local.members_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.members_text)
  teams = yamldecode(trimspace(join("\n", [
    for l in split("\n", local.teams_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.teams_text)
  runner_groups = yamldecode(trimspace(join("\n", [
    for l in split("\n", local.runner_groups_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.runner_groups_text)
  custom_properties = yamldecode(trimspace(join("\n", [
    for l in split("\n", local.custom_properties_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.custom_properties_text)
  rulesets = yamldecode(trimspace(join("\n", [
    for l in split("\n", local.rulesets_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.rulesets_text)
  defaults_doc = yamldecode(trimspace(join("\n", [
    for l in split("\n", local.defaults_text) : l if length(regexall("^\\s*#", l)) == 0
  ])) == "" ? "{}" : local.defaults_text)

  defaults_runner_group = lookup(local.defaults_doc, "runner_group", null)

  # merge(null) is {}: an absent or null section takes the module defaults.
  settings = merge(lookup(local.org_doc, "settings", null))
  actions  = merge(lookup(local.org_doc, "actions", null))
  # oidc: each key is opt-in (null when absent). subject_claims goes to the
  # module; custom_properties is applied by the engine's API step
  # (internal/apistep) and is read here only for the tests.
  oidc = {
    custom_properties = lookup(merge(lookup(local.org_doc, "oidc", null)), "custom_properties", null)
    subject_claims    = lookup(merge(lookup(local.org_doc, "oidc", null)), "subject_claims", null)
  }

  # repo name -> {runner_group, archived}. Only these two keys are read; the
  # repo stacks check the rest of each file. runner_group is layered as in
  # terraform/root/repo: a repo file without the key takes defaults.yaml's;
  # an explicit runner_group: null opts out; archived repos ignore defaults.
  repo_meta = {
    for f in fileset(var.config_dir, "repos/*.yaml") : trimsuffix(basename(f), ".yaml") => [
      for d in [yamldecode(trimspace(join("\n", [
        for l in split("\n", file("${var.config_dir}/${f}")) : l if length(regexall("^\\s*#", l)) == 0
        ])) == "" ? "{}" : file("${var.config_dir}/${f}"))] : {
        runner_group = (
          contains(keys(d), "runner_group") || lookup(d, "archived", false) == true
          ? lookup(d, "runner_group", null) : local.defaults_runner_group
        )
        archived = lookup(d, "archived", false) == true
      }
    ][0]
  }

  # Groups with visibility selected -> the non-archived repos that name them.
  runner_group_repos = {
    for name, g in local.runner_groups : name => sort([
      for r, m in local.repo_meta : r if m.runner_group == name && !m.archived
    ]) if lookup(g, "visibility", null) == "selected"
  }
}

# Repository IDs by name. A repository that does not exist yet (its repo
# stack has not been applied) has no repo_id; it is left out and the
# runner_group_references check warns.
data "github_repository" "runner_group" {
  for_each  = toset(flatten(values(local.runner_group_repos)))
  full_name = "${var.org}/${each.key}"
}

locals {
  runner_group_repository_ids = {
    for name, repos in local.runner_group_repos : name => [
      for r in repos : data.github_repository.runner_group[r].repo_id if data.github_repository.runner_group[r].repo_id != null
    ]
  }
}
