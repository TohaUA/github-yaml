module "repository" {
  source = "../../modules/repository"

  name       = var.repo
  owner_kind = var.owner_kind
  config     = local.effective

  custom_property_types       = local.custom_property_types
  org_forbids_private_forking = local.org_forbids_private_forking
  keep_security_updates       = local.keep_security_updates

  # Nothing is planned for a file that fails the schema-derived key check.
  depends_on = [terraform_data.schema]
}
