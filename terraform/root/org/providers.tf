# Org stacks authenticate only as the org's GitHub App. The CLI removes
# GITHUB_TOKEN and GH_TOKEN and sets GH_PATH=/nonexistent for org stacks.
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
# the environment silently retargets this stack; the CLI unsets both.
# The deprecated `organization` argument is deliberately not set.
#
# Client: legacy_client = true is v6.13.0's default (provider.go:149-153,
# EnvDefaultFunc("GITHUB_LEGACY_CLIENT", true)) and the client every proof ran
# on. It waits out primary and secondary rate limits itself
# (github/transport.go:98,109); the non-legacy client fails at once on a
# primary limit. Pinned as a literal so the shell cannot switch it (the CLI
# also drops GITHUB_LEGACY_CLIENT); max_retries = 3 is the provider argument's
# schema Default (provider.go:122-128), pinned with it.
provider "github" {
  owner = var.org

  legacy_client = true
  max_retries   = 3

  app_auth {
    id              = ""
    installation_id = ""
    pem_file        = ""
  }
}
