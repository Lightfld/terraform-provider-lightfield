resource "lightfield_attribute_definition" "tier" {
  object_type = "$account"
  key         = "tier"
  label       = "Tier"
  description = "Commercial tier of the account"
  value_type  = "SINGLE_SELECT"

  type_configuration = {
    options = [
      { id = "opt_enterprise", label = "Enterprise" },
      { id = "opt_mid-market", label = "Mid-market", description = "50 to 500 seats", color = "BLUE" },
      { id = "opt_self-serve", label = "Self-serve" },
    ]
  }
}

resource "lightfield_attribute_definition" "contract_value" {
  object_type = "$account"
  key         = "contract-value"
  label       = "Contract value"
  value_type  = "CURRENCY"

  type_configuration = {
    currency       = "USD"
    decimal_places = 2
  }
}
