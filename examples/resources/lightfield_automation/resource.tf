resource "lightfield_attribute_definition" "renewal_notes" {
  object_type = "$account"
  key         = "renewal-notes"
  label       = "Renewal notes"
  value_type  = "TEXT"
}

# referencing the field's key and object type makes Terraform create the field first
resource "lightfield_automation" "renewal_watch" {
  name        = "Renewal watch"
  description = "Flags accounts whose renewal notes change"
  paused      = false

  triggers = [
    {
      type           = "RECORD_UPDATED"
      object_type    = lightfield_attribute_definition.renewal_notes.object_type
      watched_fields = [lightfield_attribute_definition.renewal_notes.key]
    },
    { type = "SCHEDULED", cron = "0 9 * * 1-5", timezone = "America/New_York" },
  ]

  steps = [
    {
      type   = "AGENT"
      name   = "Review"
      prompt = "Summarize what changed in the account's renewal notes and flag any risk."
      permissions = [
        { type = "API", scopes = ["accounts:read"], reason = "Read the account" },
      ]
    },
    { type = "SLEEP", name = "Settle", duration = 1, unit = "DAY" },
  ]
}

output "renewal_watch_id" {
  value = lightfield_automation.renewal_watch.id
}
