---
page_title: "lightfield_automation List Resource - lightfield"
subcategory: ""
description: |-
  Finds existing lightfield_automation resources for terraform query.
---

# lightfield_automation (List Resource)

Finds the `lightfield_automation` resources that already exist in the workspace, so [`terraform query`](https://developer.hashicorp.com/terraform/cli/commands/query) can list them and write their `resource` and `import` blocks. List resources need Terraform 1.14 or later. See the [`lightfield_automation` resource](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/automation) for what importing it involves.

Put the `list` block in a `.tfquery.hcl` file in a directory whose configuration declares the provider, then run:

```shell
terraform query                                     # lists them
terraform query -generate-config-out=generated.tf   # writes their resource and import blocks
```

After that, `terraform plan` should report only imports, and `terraform apply` adopts them.

## Example Usage

```terraform
# published workspace automations: ones never published from the app and
# personal assistant automations aren't listed
list "lightfield_automation" "all" {
  provider = lightfield
}
```

## Schema

This list resource takes no `config` block.
