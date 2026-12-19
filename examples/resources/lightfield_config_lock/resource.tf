# Data model changes only through Terraform and other API clients: the app and
# Lightfield agents can't change object types, fields or relationships.
resource "lightfield_config_lock" "data_model" {
  area  = "dataModel"
  ui    = { status = "BLOCKED" }
  agent = { status = "BLOCKED" }
  api   = { status = "ALLOWED", role = "ADMIN" }
}

# Automations: owners only in the app, and only owners may change them over MCP.
# agent and api follow the workspace-wide access.
resource "lightfield_config_lock" "automations" {
  area = "automations"
  ui   = { status = "ALLOWED", role = "OWNER" }
  agent = {
    channels = {
      mcp = { status = "ALLOWED", role = "OWNER" }
    }
  }
}
