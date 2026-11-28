# Deploy keys, keyed by title. Import ID: "<repo>:<key_id>".
# read_only null falls to the provider Default (true).
resource "github_repository_deploy_key" "this" {
  for_each = local.c.deploy_keys

  repository = github_repository.this.name
  title      = each.key
  key        = each.value.key
  read_only  = each.value.read_only
}
