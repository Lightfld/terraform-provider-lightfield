resource "lightfield_relationship_group" "partners" {
  object_type         = "$account"
  key                 = "partners"
  label               = "Partners"
  inverse_label       = "Partner of"
  related_object_type = "$contact"
}

# group_key puts the relationship in the group
resource "lightfield_relationship_definition" "reseller" {
  object_type         = "$account"
  key                 = "reseller-contact"
  label               = "Resellers"
  cardinality         = "HAS_MANY"
  related_object_type = "$contact"
  inverse_label       = "Resells for"
  inverse_cardinality = "HAS_MANY"
  group_key           = lightfield_relationship_group.partners.key
}
