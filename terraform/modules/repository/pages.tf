# GitHub Pages. Import ID: "<repo>". pages = null: not managed (no
# resource); a managed site whose YAML turns null is forgotten, never
# disabled (internal/runner stackroot.go).
resource "github_repository_pages" "this" {
  count = local.c.pages == null ? 0 : 1

  repository = github_repository.this.name
  build_type = local.c.pages.build_type
  cname      = local.c.pages.cname

  dynamic "source" {
    for_each = local.c.pages.source_branch == null ? [] : [local.c.pages]
    content {
      branch = source.value.source_branch
      path   = source.value.source_path
    }
  }
}
