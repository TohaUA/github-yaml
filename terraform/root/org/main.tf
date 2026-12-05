module "organization" {
  source = "../../modules/organization"

  billing_email               = var.billing_email
  protected_admins            = lookup(local.org_doc, "protected_admins", [])
  settings                    = local.settings
  actions                     = local.actions
  oidc                        = { subject_claims = local.oidc.subject_claims }
  members                     = local.members
  teams                       = local.teams
  runner_groups               = local.runner_groups
  runner_group_repository_ids = local.runner_group_repository_ids
  custom_properties           = local.custom_properties
  rulesets                    = local.rulesets

  # Nothing is planned for files that fail the schema-derived key check.
  depends_on = [terraform_data.schema]
}
