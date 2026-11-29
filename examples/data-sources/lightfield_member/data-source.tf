variable "member_email" {
  type = string
}

data "lightfield_member" "this" {
  email = var.member_email
}

output "member" {
  value = data.lightfield_member.this
}
