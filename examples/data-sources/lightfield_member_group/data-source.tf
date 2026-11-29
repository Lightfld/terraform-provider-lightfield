data "lightfield_member_group" "support" {
  id = "grp_..."
}

output "support_member_ids" {
  value = data.lightfield_member_group.support.member_ids
}
