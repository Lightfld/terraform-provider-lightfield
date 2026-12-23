---
page_title: "lightfield_workspace_settings List Resource - lightfield"
subcategory: ""
description: |-
  Finds existing lightfield_workspace_settings resources for terraform query.
---

# lightfield_workspace_settings (List Resource)

Finds the `lightfield_workspace_settings` resources that already exist in the workspace, so [`terraform query`](https://developer.hashicorp.com/terraform/cli/commands/query) can list them and write their `resource` and `import` blocks. List resources need Terraform 1.14 or later. See the [`lightfield_workspace_settings` resource](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/workspace_settings) for what importing it involves.

Lists the workspace's settings so they can be imported.

Put the `list` block in a `.tfquery.hcl` file in a directory whose configuration declares the provider, then run:

```shell
terraform query                                     # lists them
terraform query -generate-config-out=generated.tf   # writes their resource and import blocks
```

After that, `terraform plan` should report only imports, and `terraform apply` adopts them.

## Example Usage

```terraform
list "lightfield_workspace_settings" "this" {
  provider = lightfield
}
```

## Schema

This list resource takes no `config` block.
