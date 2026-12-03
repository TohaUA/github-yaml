# Dependabot security updates. Import ID: "<repo>".
# Dependabot alerts stay on github_repository.vulnerability_alerts (see README).
#
# Provider 6.13.0 Create sends DELETE .../automated-security-fixes for
# enabled = false (resource_github_repository_dependabot_security_updates.go);
# that was reported to fail with 422 while vulnerability alerts are off. A
# new repository with alerts and security updates both off therefore gets no
# resource. An existing one keeps it whatever the alerts say: its state holds
# it (every live repository imports it), and dropping it would plan a destroy,
# which sends the same DELETE. Once created, the next plan imports it.
resource "github_repository_dependabot_security_updates" "this" {
  count = (
    var.new_repository && !local.c.security.vulnerability_alerts && !local.c.security.dependabot_security_updates
  ) ? 0 : 1

  repository = github_repository.this.name
  enabled    = local.c.security.dependabot_security_updates
}
