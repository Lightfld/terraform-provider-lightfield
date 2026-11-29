resource "lightfield_attribute_definition" "arr" {
  object_type = "$account"
  key         = "arr"
  label       = "ARR"
  value_type  = "CURRENCY"
  required    = true
  type_configuration = {
    currency = "USD"
  }
}

resource "lightfield_attribute_definition" "seats" {
  object_type = "$account"
  key         = "seats"
  label       = "Seats"
  value_type  = "NUMBER"
}

resource "lightfield_validation_rule" "paying_accounts_have_seats" {
  object_type = "$account"
  key         = "paying-accounts-have-seats"
  name        = "Paying accounts need at least one seat"
  when        = "{attr:${lightfield_attribute_definition.arr.key}} > 0"
  require = [
    "{attr:${lightfield_attribute_definition.seats.key}} >= 1",
  ]
}
