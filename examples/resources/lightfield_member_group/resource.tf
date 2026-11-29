data "lightfield_member" "alice" {
  email = "alice@example.com"
}

data "lightfield_member" "bob" {
  email = "bob@example.com"
}

# member_ids is the complete membership: members added in the app are removed on the next apply
resource "lightfield_member_group" "sales" {
  name        = "Sales"
  description = "Account executives"
  member_ids  = [data.lightfield_member.alice.id, data.lightfield_member.bob.id]
}
