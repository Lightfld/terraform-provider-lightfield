data "lightfield_object_definition" "vendor" {
  slug = "vendor"
}

output "vendor_plural_label" {
  value = data.lightfield_object_definition.vendor.label_plural
}
