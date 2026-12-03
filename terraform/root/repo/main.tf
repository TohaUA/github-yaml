module "repository" {
  source = "../../modules/repository"

  name       = var.repo
  owner_kind = var.owner_kind
  config     = local.effective

  org_forbids_private_forking = local.org_forbids_private_forking
  new_repository              = local.new_repository

  # Nothing is planned for a file that fails the schema-derived key check.
  depends_on = [terraform_data.schema]
}
