# Dependabot security updates. Import ID: "<repo>".
# Dependabot alerts are github_repository_vulnerability_alerts (vulnerability_alerts.tf).
#
# Provider 6.13.0 Create sends DELETE .../automated-security-fixes for
# enabled = false (resource_github_repository_dependabot_security_updates.go);
# that was reported to fail with 422 while vulnerability alerts are off. A
# repository created with alerts and security updates both off
# (security.vulnerability_alerts and security.dependabot_security_updates)
# therefore gets no resource, and later plans leave it unmanaged while both
# stay off: the engine writes no import entry for it once the stack's state
# holds the repository without it (var.keep_security_updates false). A
# repository whose state holds it (every one applied before v0.4.3), or one
# being adopted, keeps or imports it whatever the alerts say: dropping it
# would plan a destroy, which sends the same DELETE. Turning alerts or
# security updates on creates it.
#
# An archived repository has none (issue #41): GitHub turns security updates
# off on archive, and the read-only repository refuses any change to them.
# Archiving one whose state holds it forgets it (internal/runner
# stackroot.go plans that stack in a copy without this file), so it is never
# destroyed either.
resource "github_repository_dependabot_security_updates" "this" {
  count = (
    local.archived || (!var.keep_security_updates && !local.c.security.vulnerability_alerts && !local.c.security.dependabot_security_updates)
  ) ? 0 : 1

  repository = github_repository.this.name
  enabled    = local.c.security.dependabot_security_updates

  # Until v0.5.0 the alerts setting was an argument of github_repository, so
  # it was always written before security updates; keep that order now that
  # alerts are their own resource. A stack root that leaves alerts unmanaged
  # cuts this line with vulnerability_alerts.tf (internal/runner
  # stackroot.go).
  depends_on = [github_repository_vulnerability_alerts.this]
}

# Here, not in outputs.tf: a stack root that leaves this resource leaves this
# file, and the output with it.
output "dependabot_security_updates_managed" {
  description = "Whether the module manages github_repository_dependabot_security_updates (false for an archived repository, and while alerts and security updates are off and keep_security_updates is false)."
  value       = length(github_repository_dependabot_security_updates.this) == 1
}
