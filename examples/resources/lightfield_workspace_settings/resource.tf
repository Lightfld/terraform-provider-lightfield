# Hide built-in Opportunities while keeping Accounts shown.
# Destroying resets both Accounts and Opportunities to shown; to stop managing
# workspace settings and keep them as they are, replace the block with:
#
# removed {
#   from = lightfield_workspace_settings.this
#   lifecycle {
#     destroy = false
#   }
# }
resource "lightfield_workspace_settings" "this" {
  objects = {
    accounts = {
      hidden = false
    }
    opportunities = {
      hidden = true
    }
  }
}
