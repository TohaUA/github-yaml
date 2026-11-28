# Org stacks authenticate only as the org's GitHub App. The CLI unsets
# GITHUB_TOKEN and sets GH_PATH=/nonexistent for org stacks.
#
# Provider v6.13.0 (github/provider.go getAppAuth, lines 668-708) reads
# GITHUB_APP_ID, GITHUB_APP_INSTALLATION_ID and GITHUB_APP_PEM_FILE even
# without an app_auth block, and ignores empty strings in the block, so the
# env values apply. With the block present and those values missing,
# configure fails with "app_auth block is set but required fields are
# missing" (line 407): a missing App env fails instead of falling back to
# GITHUB_TOKEN or `gh auth token`. The attributes are Required with an env
# DefaultFunc, so the explicit empty strings also keep `validate` passing
# when the env is unset (same approach as terraform/root/repo).
#
# The block is static rather than the root/repo `dynamic "app_auth"`: this
# root only ever serves an organization, so the condition is always true.
#
# Owner: `owner` is the LAST source the provider consults (v6.13.0
# github/provider.go:374-395). `organization` (DefaultFunc GITHUB_ORGANIZATION,
# line 54) wins first, then the GITHUB_OWNER env var (line 383), and only then
# the `owner` attribute (line 389). So GITHUB_ORGANIZATION or GITHUB_OWNER in
# the environment silently retargets this stack; the CLI (Task 7) unsets both.
# The deprecated `organization` argument is deliberately not set.
provider "github" {
  owner = var.org

  app_auth {
    id              = ""
    installation_id = ""
    pem_file        = ""
  }
}
