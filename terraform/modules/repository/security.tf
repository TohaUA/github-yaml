# Dependabot security updates. Import ID: "<repo>".
# Dependabot alerts are github_repository_vulnerability_alerts (vulnerability_alerts.tf).
resource "github_repository_dependabot_security_updates" "this" {
  count = 1

  repository = github_repository.this.name
  enabled    = local.c.security.dependabot_security_updates
}
