data "lightfield_member" "alice" {
  email = "alice@example.com"
}

resource "lightfield_member_group" "sales" {
  name       = "Sales"
  member_ids = [data.lightfield_member.alice.id]
}

resource "lightfield_object_definition" "partner" {
  slug           = "partner"
  label_singular = "Partner"
}

# every rule on accounts; rules set in the app are removed on the next apply
resource "lightfield_object_permissions" "accounts" {
  object_type = "$account"
  workspace   = "CREATE"
  members = {
    (data.lightfield_member.alice.id) = "FULL"
  }
  groups = {}
}

# members no rule names can only view partners.
# Destroying resets the type to its default rules; to stop managing them and keep them as they are, replace the block with:
#
# removed {
#   from = lightfield_object_permissions.partner
#   lifecycle {
#     destroy = false
#   }
# }
resource "lightfield_object_permissions" "partner" {
  object_type = lightfield_object_definition.partner.slug
  workspace   = "VIEW"
  members     = {}
  groups = {
    (lightfield_member_group.sales.id) = "EDIT"
  }
}
