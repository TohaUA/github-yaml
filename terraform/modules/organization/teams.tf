# parent is a slug: parent_team_id accepts an ID or a slug (v6.13.0
# resource_github_team.go:57-68, util_team.go getTeamID), which avoids a
# self-reference inside this for_each. Nested teams default to closed
# because GitHub rejects secret nested teams.
resource "github_team" "this" {
  for_each = var.teams

  name           = each.value.name
  description    = each.value.description
  privacy        = coalesce(each.value.privacy, each.value.parent == null ? "secret" : "closed")
  parent_team_id = each.value.parent

  notification_setting = each.value.notification_setting

  depends_on = [terraform_data.guard]
}

# Authoritative per team. members is a Required set block, so a team without
# members gets no instance; removing every member destroys the instance,
# whose delete removes all members (resource_github_team_members.go:220-239).
resource "github_team_members" "this" {
  for_each = { for slug, t in var.teams : slug => t if length(t.members) > 0 }

  team_slug = github_team.this[each.key].slug

  dynamic "members" {
    for_each = each.value.members
    content {
      username = members.key
      role     = members.value
    }
  }
}
