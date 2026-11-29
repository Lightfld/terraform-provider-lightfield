# stages is the whole list: a stage left out is deleted and cleared from its records.
# Destroying or replacing the pipeline is refused while records hold its stages, unless
# force_destroy = true has been applied first.
resource "lightfield_pipeline" "renewals" {
  object_type      = "$opportunity"
  slug             = "renewals"
  name             = "Renewals"
  description      = "Existing customers"
  forecast_enabled = true

  stages = [
    {
      id                  = "opt_renewal-open"
      label               = "Open"
      color               = "BLUE"
      icon                = "ACTIVE"
      category            = "ACTIVE"
      forecast_percentage = 50
    },
    {
      id                  = "opt_renewal-won"
      label               = "Won"
      color               = "GREEN"
      icon                = "CLOSED_WON"
      category            = "COMPLETED"
      forecast_percentage = 100
    },
    {
      id                  = "opt_renewal-lost"
      label               = "Lost"
      color               = "RED"
      icon                = "CLOSED_LOST"
      category            = "COMPLETED"
      forecast_percentage = 0
    },
  ]

  lifecycle {
    prevent_destroy = true
  }
}
