resource "lightfield_relationship_group" "partners" {
  object_type         = "$account"
  key                 = "partners"
  label               = "Partners"
  inverse_label       = "Partner of"
  related_object_type = "$contact"
}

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

resource "lightfield_relationship_definition" "sponsor" {
  object_type         = "$opportunity"
  key                 = "exec-sponsor"
  label               = "Exec sponsor"
  cardinality         = "HAS_ONE"
  related_object_type = "$contact"
  inverse_cardinality = "HAS_MANY"
}

resource "lightfield_relationship_definition" "csm" {
  object_type         = "my-custom-object"
  key                 = "csm"
  label               = "CSM"
  cardinality         = "HAS_ONE"
  related_object_type = "$member"
  inverse_label       = "CSM of"
  inverse_cardinality = "HAS_MANY"
}
