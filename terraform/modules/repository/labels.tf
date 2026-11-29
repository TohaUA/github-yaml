# Authoritative issue and pull request labels: apply deletes a live label
# the map does not declare. labels = null: not managed (no resource).
# labels = {}: managed and empty. The provider (6.13.0) compares name, color
# and description with GitHub's values exactly. Import ID: "<repo>".
#
# The engine plans a stack whose state holds this resource while the
# effective config no longer manages labels in a per-stack copy of the root
# without this file and with a removed { lifecycle { destroy = false } }
# block (internal/runner/stackroot.go), so leaving label management never
# deletes a label.
resource "github_issue_labels" "this" {
  count = local.c.labels == null ? 0 : 1

  repository = github_repository.this.name

  dynamic "label" {
    for_each = local.c.labels
    content {
      name        = label.key
      color       = label.value.color
      description = label.value.description
    }
  }
}
