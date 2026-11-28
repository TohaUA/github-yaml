# Schema-derived key check. Terraform drops object attributes that the
# module's config type does not declare, so a typo would otherwise vanish
# silently. Allowed keys come from repo.schema.json; only "properties",
# "additionalProperties" (a schema = map of values), "items" (arrays of
# objects) and "$ref" into "$defs" are read. Value types and enums are not
# checked here: the module's type and validations do that, and
# `github-yaml validate` checks the full schema before any plan.
#
# The walk is breadth-first with one local per depth. Each entry is
# {file, path, value, node}; node is the schema for value with "$ref"
# resolved. Depth 0 is the file; depth 6 is the deepest object in the
# contract (rulesets.<n>.rules.required_checks.checks[<i>]).

locals {
  schema_path = coalesce(var.schema_path, "${path.module}/../../../schema/repo.schema.json")
  schema      = jsondecode(file(local.schema_path))
  schema_defs = lookup(local.schema, "$defs", {})

  schema_l0 = [
    { file = "repos/${var.repo}.yaml", path = "", value = local.repo_doc, node = local.schema },
    { file = "defaults.yaml", path = "", value = local.defaults_doc_full, node = local.schema },
  ]

  schema_l1 = concat(
    flatten([for e in local.schema_l0 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.properties[k], lookup(local.schema_defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l0 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.additionalProperties, lookup(local.schema_defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l0 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v
        node = merge(e.node.items, lookup(local.schema_defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  schema_l2 = concat(
    flatten([for e in local.schema_l1 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.properties[k], lookup(local.schema_defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l1 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.additionalProperties, lookup(local.schema_defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l1 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v
        node = merge(e.node.items, lookup(local.schema_defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  schema_l3 = concat(
    flatten([for e in local.schema_l2 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.properties[k], lookup(local.schema_defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l2 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.additionalProperties, lookup(local.schema_defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l2 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v
        node = merge(e.node.items, lookup(local.schema_defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  schema_l4 = concat(
    flatten([for e in local.schema_l3 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.properties[k], lookup(local.schema_defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l3 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.additionalProperties, lookup(local.schema_defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l3 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v
        node = merge(e.node.items, lookup(local.schema_defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  schema_l5 = concat(
    flatten([for e in local.schema_l4 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.properties[k], lookup(local.schema_defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l4 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.additionalProperties, lookup(local.schema_defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l4 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v
        node = merge(e.node.items, lookup(local.schema_defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  schema_l6 = concat(
    flatten([for e in local.schema_l5 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.properties[k], lookup(local.schema_defs, trimprefix(lookup(e.node.properties[k], "$ref", ""), "#/$defs/"), {}))
      } if contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value))]),
    flatten([for e in local.schema_l5 : [
      for k in keys(e.value) : {
        file = e.file, path = join(".", compact([e.path, k])), value = e.value[k]
        node = merge(e.node.additionalProperties, lookup(local.schema_defs, trimprefix(lookup(e.node.additionalProperties, "$ref", ""), "#/$defs/"), {}))
      } if !contains(keys(lookup(e.node, "properties", {})), k)
    ] if can(keys(e.value)) && can(keys(lookup(e.node, "additionalProperties", false)))]),
    flatten([for e in local.schema_l5 : [
      for idx, v in e.value : {
        file = e.file, path = "${e.path}[${idx}]", value = v
        node = merge(e.node.items, lookup(local.schema_defs, trimprefix(lookup(e.node.items, "$ref", ""), "#/$defs/"), {}))
      }
    ] if !can(keys(e.value)) && can(length(e.value)) && !can(tostring(e.value)) && can(keys(lookup(e.node, "items", false)))]),
  )

  # Keys of an object value that its schema node does not allow, per depth.
  schema_unknown = [
    for lvl in [local.schema_l0, local.schema_l1, local.schema_l2, local.schema_l3, local.schema_l4, local.schema_l5, local.schema_l6] : flatten([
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
      error_message = "Unknown keys at depth 0 (not in repo.schema.json): ${join(", ", local.schema_unknown[0])}."
    }
    precondition {
      condition     = length(local.schema_unknown[1]) == 0
      error_message = "Unknown keys at depth 1 (not in repo.schema.json): ${join(", ", local.schema_unknown[1])}."
    }
    precondition {
      condition     = length(local.schema_unknown[2]) == 0
      error_message = "Unknown keys at depth 2 (not in repo.schema.json): ${join(", ", local.schema_unknown[2])}."
    }
    precondition {
      condition     = length(local.schema_unknown[3]) == 0
      error_message = "Unknown keys at depth 3 (not in repo.schema.json): ${join(", ", local.schema_unknown[3])}."
    }
    precondition {
      condition     = length(local.schema_unknown[4]) == 0
      error_message = "Unknown keys at depth 4 (not in repo.schema.json): ${join(", ", local.schema_unknown[4])}."
    }
    precondition {
      condition     = length(local.schema_unknown[5]) == 0
      error_message = "Unknown keys at depth 5 (not in repo.schema.json): ${join(", ", local.schema_unknown[5])}."
    }
    precondition {
      condition     = length(local.schema_unknown[6]) == 0
      error_message = "Unknown keys at depth 6 (not in repo.schema.json): ${join(", ", local.schema_unknown[6])}."
    }
  }
}

# Warns (a check never fails the plan) when the plan would change the
# visibility of an existing repository. Only a repository in the import map
# exists on GitHub, so only then is it looked up. A data block nested in the
# check would turn lookup errors into warnings, but nested data blocks
# support neither count nor for_each, so this one sits at the root.
data "github_repository" "live" {
  count     = contains(keys(local.import_keys), "repository") ? 1 : 0
  full_name = "${var.owner}/${var.repo}"
}

check "visibility_unchanged" {
  assert {
    condition     = length(data.github_repository.live) == 0 || one(data.github_repository.live[*].visibility) == local.visibility
    error_message = "visibility of ${var.owner}/${var.repo} changes from ${coalesce(one(data.github_repository.live[*].visibility), "unknown")} to ${local.visibility}."
  }
}
