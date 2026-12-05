# Schema-derived key check, as in terraform/root/repo/checks.tf. Terraform
# drops object attributes that the module's variable types do not declare,
# so a typo would otherwise vanish silently. Allowed keys come from
# schema/{org,members,teams,runner-groups,custom-properties,org-rulesets}.schema.json; only "properties",
# "additionalProperties" (a schema = map of values), "items" and "$ref" into
# that file's own "$defs" are read. Types and enums are left to the module's
# types and validations and to `github-yaml validate`.
#
# Breadth-first, one local per depth. Each entry is {file, path, value,
# defs, node}. Depth 5 is the deepest object in the contract
# (rulesets.yaml <name>.rules.required_checks.checks[*]); the other files
# stop at depth 2 (org.yaml actions.selected; teams.<slug>.members is a map
# of enums).

locals {
  schema_dir = coalesce(var.schema_dir, "${path.module}/../../../schema")
  schemas = {
    org               = jsondecode(file("${local.schema_dir}/org.schema.json"))
    members           = jsondecode(file("${local.schema_dir}/members.schema.json"))
    teams             = jsondecode(file("${local.schema_dir}/teams.schema.json"))
    runner_groups     = jsondecode(file("${local.schema_dir}/runner-groups.schema.json"))
    custom_properties = jsondecode(file("${local.schema_dir}/custom-properties.schema.json"))
    rulesets          = jsondecode(file("${local.schema_dir}/org-rulesets.schema.json"))
  }

  schema_l0 = [
    { file = "org/org.yaml", path = "", value = local.org_doc, node = local.schemas.org, defs = lookup(local.schemas.org, "$defs", {}) },
    { file = "org/members.yaml", path = "", value = local.members, node = local.schemas.members, defs = lookup(local.schemas.members, "$defs", {}) },
    { file = "org/teams.yaml", path = "", value = local.teams, node = local.schemas.teams, defs = lookup(local.schemas.teams, "$defs", {}) },
    { file = "org/runner-groups.yaml", path = "", value = local.runner_groups, node = local.schemas.runner_groups, defs = lookup(local.schemas.runner_groups, "$defs", {}) },
    { file = "org/custom-properties.yaml", path = "", value = local.custom_properties, node = local.schemas.custom_properties, defs = lookup(local.schemas.custom_properties, "$defs", {}) },
    { file = "org/rulesets.yaml", path = "", value = local.rulesets, node = local.schemas.rulesets, defs = lookup(local.schemas.rulesets, "$defs", {}) },
  ]

  schema_l1 = concat(
    flatten([for e in local.schema_l0 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k], defs = e.defs
        node = merge(e.node.properties[k], lookup(e.defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l0 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k], defs = e.defs
        node = merge(e.node.additionalProperties, lookup(e.defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l0 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v, defs = e.defs
        node = merge(e.node.items, lookup(e.defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  schema_l2 = concat(
    flatten([for e in local.schema_l1 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k], defs = e.defs
        node = merge(e.node.properties[k], lookup(e.defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l1 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k], defs = e.defs
        node = merge(e.node.additionalProperties, lookup(e.defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l1 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v, defs = e.defs
        node = merge(e.node.items, lookup(e.defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  schema_l3 = concat(
    flatten([for e in local.schema_l2 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k], defs = e.defs
        node = merge(e.node.properties[k], lookup(e.defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l2 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k], defs = e.defs
        node = merge(e.node.additionalProperties, lookup(e.defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l2 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v, defs = e.defs
        node = merge(e.node.items, lookup(e.defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  schema_l4 = concat(
    flatten([for e in local.schema_l3 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k], defs = e.defs
        node = merge(e.node.properties[k], lookup(e.defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l3 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k], defs = e.defs
        node = merge(e.node.additionalProperties, lookup(e.defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l3 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v, defs = e.defs
        node = merge(e.node.items, lookup(e.defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  schema_l5 = concat(
    flatten([for e in local.schema_l4 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k], defs = e.defs
        node = merge(e.node.properties[k], lookup(e.defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l4 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k], defs = e.defs
        node = merge(e.node.additionalProperties, lookup(e.defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l4 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v, defs = e.defs
        node = merge(e.node.items, lookup(e.defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  # Keys of an object value that its schema node does not allow, per depth.
  schema_unknown = [
    for lvl in [local.schema_l0, local.schema_l1, local.schema_l2, local.schema_l3, local.schema_l4, local.schema_l5] : flatten([
      for e in lvl : [
        for k in keys(e.value) : "${e.file}: ${join(".", compact([e.path, k]))}"
        if !contains(keys(lookup(e.node, "properties", {})), k)
      ] if can(keys(e.value)) && !can(keys(lookup(e.node, "additionalProperties", false)))
    ])
  ]
}

resource "terraform_data" "schema" {
  lifecycle {
    precondition {
      condition     = length(local.schema_unknown[0]) == 0
      error_message = "Unknown keys at depth 0 (not in the org schemas): ${join(", ", local.schema_unknown[0])}."
    }
    precondition {
      condition     = length(local.schema_unknown[1]) == 0
      error_message = "Unknown keys at depth 1 (not in the org schemas): ${join(", ", local.schema_unknown[1])}."
    }
    precondition {
      condition     = length(local.schema_unknown[2]) == 0
      error_message = "Unknown keys at depth 2 (not in the org schemas): ${join(", ", local.schema_unknown[2])}."
    }
    precondition {
      condition     = length(local.schema_unknown[3]) == 0
      error_message = "Unknown keys at depth 3 (not in the org schemas): ${join(", ", local.schema_unknown[3])}."
    }
    precondition {
      condition     = length(local.schema_unknown[4]) == 0
      error_message = "Unknown keys at depth 4 (not in the org schemas): ${join(", ", local.schema_unknown[4])}."
    }
    precondition {
      condition     = length(local.schema_unknown[5]) == 0
      error_message = "Unknown keys at depth 5 (not in the org schemas): ${join(", ", local.schema_unknown[5])}."
    }
  }
}

# Warns (a check never fails the plan) when a repo file names a runner group
# that runner-groups.yaml does not define, or when a repository selected for
# a group was not found on GitHub (its repo stack has not been applied yet).
check "runner_group_references" {
  assert {
    condition = alltrue([
      for r, m in local.repo_meta : m.runner_group == null || m.archived || contains(keys(local.runner_groups), coalesce(m.runner_group, "-"))
    ])
    error_message = "repos/*.yaml name runner groups that org/runner-groups.yaml does not define: ${join(", ", [for r, m in local.repo_meta : "${r} (${m.runner_group})" if m.runner_group != null && !m.archived && !contains(keys(local.runner_groups), coalesce(m.runner_group, "-"))])}."
  }
  assert {
    condition     = alltrue([for r, d in data.github_repository.runner_group : d.repo_id != null])
    error_message = "Repositories selected for a runner group were not found and are left out: ${join(", ", [for r, d in data.github_repository.runner_group : r if d.repo_id == null])}."
  }
}
