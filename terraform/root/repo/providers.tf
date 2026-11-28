# Org-owned repos authenticate only as the org's GitHub App; user-owned repos
# use GITHUB_TOKEN. The CLI removes GITHUB_TOKEN and GH_TOKEN and sets
# GH_PATH=/nonexistent for org stacks, and removes GITHUB_APP_ID,
# GITHUB_APP_INSTALLATION_ID and GITHUB_APP_PEM_FILE for user stacks.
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
  owner = var.owner

  legacy_client = true
  max_retries   = 3

  dynamic "app_auth" {
    for_each = var.owner_kind == "org" ? [1] : []
    content {
      id              = ""
      installation_id = ""
      pem_file        = ""
    }
  }
}
