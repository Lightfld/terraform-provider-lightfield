resource "lightfield_object_definition" "partner" {
  slug           = "partner"
  label_singular = "Partner"
  label_plural   = "Partners"
  description    = "Resellers and referral partners"
  icon           = "Teams"
}

# referencing the slug makes Terraform create the object type first
resource "lightfield_attribute_definition" "partner_tier" {
  object_type = lightfield_object_definition.partner.slug
  key         = "tier"
  label       = "Tier"
  value_type  = "TEXT"
}
