module "repository" {
  source = "../../modules/repository"

  name       = var.repo
  owner_kind = var.owner_kind
  config     = local.effective

  # Nothing is planned for a file that fails the schema-derived key check.
  depends_on = [terraform_data.schema]
}
