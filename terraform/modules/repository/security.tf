# Dependabot security updates. Import ID: "<repo>".
# Dependabot alerts stay on github_repository.vulnerability_alerts (see README).
#
# Provider 6.13.0 Create sends DELETE .../automated-security-fixes for
# enabled = false (resource_github_repository_dependabot_security_updates.go);
# that was reported to fail with 422 while vulnerability alerts are off. A
# repository created with alerts and security updates both off therefore gets
# no resource, and later plans leave it unmanaged while both stay off: the
# engine writes no import entry for it once the stack's state holds the
# repository without it (var.keep_security_updates false). A repository
# whose state holds it (every one applied before v0.4.3), or one being
# adopted, keeps or imports it whatever the alerts say: dropping it would
# plan a destroy, which sends the same DELETE. Turning alerts or security
# updates on creates it.
resource "github_repository_dependabot_security_updates" "this" {
  count = (
    !var.keep_security_updates && !local.c.security.vulnerability_alerts && !local.c.security.dependabot_security_updates
  ) ? 0 : 1

  repository = github_repository.this.name
  enabled    = local.c.security.dependabot_security_updates
}
