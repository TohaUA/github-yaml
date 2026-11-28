# Dependabot security updates. Import ID: "<repo>".
# Dependabot alerts stay on github_repository.vulnerability_alerts (see README).
resource "github_repository_dependabot_security_updates" "this" {
  count = 1

  repository = github_repository.this.name
  enabled    = local.c.security.dependabot_security_updates
}
