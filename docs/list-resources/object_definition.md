---
page_title: "lightfield_object_definition List Resource - lightfield"
subcategory: ""
description: |-
  Finds existing lightfield_object_definition resources for terraform query.
---

# lightfield_object_definition (List Resource)

Finds the `lightfield_object_definition` resources that already exist in the workspace, so [`terraform query`](https://developer.hashicorp.com/terraform/cli/commands/query) can list them and write their `resource` and `import` blocks. List resources need Terraform 1.14 or later. See the [`lightfield_object_definition` resource](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/object_definition) for what importing it involves.

Put the `list` block in a `.tfquery.hcl` file in a directory whose configuration declares the provider, then run:

```shell
terraform query                                     # lists them
terraform query -generate-config-out=generated.tf   # writes their resource and import blocks
```

After that, `terraform plan` should report only imports, and `terraform apply` adopts them.

## Example Usage

```terraform
list "lightfield_object_definition" "all" {
  provider = lightfield
}
```

## Schema

This list resource takes no `config` block.
