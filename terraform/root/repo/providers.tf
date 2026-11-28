# Org-owned repos authenticate only as the org's GitHub App; user-owned repos
# use GITHUB_TOKEN. The CLI unsets GITHUB_TOKEN and sets GH_PATH=/nonexistent
# for org stacks, and must not set GITHUB_APP_* for user stacks.
#
# Provider v6.13.0 (github/provider.go getAppAuth, lines 668-708) behaves like
# this:
# - It reads GITHUB_APP_ID, GITHUB_APP_INSTALLATION_ID and GITHUB_APP_PEM_FILE
#   even without an app_auth block. Empty strings in the block are ignored, so
#   the env values still apply.
# - When an app_auth block is present but those values are missing, configure
#   fails with "app_auth block is set but required fields are missing" (line
#   407). The block therefore stops an org stack from silently falling back to
#   GITHUB_TOKEN or `gh auth token`.
# - The attributes are Required with an env DefaultFunc, so an empty
#   `content {}` fails validation whenever those env vars are unset, even when
#   for_each yields no block. A user stack could then not plan at all. Explicit
#   empty strings avoid that.
provider "github" {
  owner = var.owner

  dynamic "app_auth" {
    for_each = var.owner_kind == "org" ? [1] : []
    content {
      id              = ""
      installation_id = ""
      pem_file        = ""
    }
  }
}
