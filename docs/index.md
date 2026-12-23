---
page_title: "Provider: Lightfield"
description: |-
  Manage Lightfield workspace configuration with Terraform: custom object types, fields, relationships, validation rules, pipelines, member groups, object permissions and automations.
---

# Lightfield Provider

The Lightfield provider manages the configuration of a Lightfield workspace as code:

- the data model: custom object types ([`lightfield_object_definition`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/object_definition)), fields ([`lightfield_attribute_definition`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/attribute_definition)), relationships ([`lightfield_relationship_definition`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/relationship_definition)) and relationship groups ([`lightfield_relationship_group`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/relationship_group))
- record rules and processes: validation rules ([`lightfield_validation_rule`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/validation_rule)) and pipelines with their stages ([`lightfield_pipeline`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/pipeline))
- access: member groups ([`lightfield_member_group`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/member_group)) and object permissions ([`lightfield_object_permissions`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/object_permissions))
- workspace settings: built-in object visibility ([`lightfield_workspace_settings`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/workspace_settings))
- automations ([`lightfield_automation`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/automation))

Data sources look up members, member groups and custom object types. List resources let `terraform query` find configuration that already exists in the workspace so it can be imported.

## Example Usage

```terraform
terraform {
  required_providers {
    lightfield = {
      source = "lightfld/lightfield"
    }
  }
}

# reads LIGHTFIELD_API_KEY and LIGHTFIELD_BASE_URL from the environment
provider "lightfield" {}
```

## Authentication

The provider authenticates with a Lightfield API key:

- `api_key`, or the `LIGHTFIELD_API_KEY` environment variable when `api_key` is not set. Prefer the environment variable, so the key stays out of your configuration.
- `base_url`, or the `LIGHTFIELD_BASE_URL` environment variable, overrides the API endpoint, which defaults to `https://api.lightfield.app`.

Both must be known when Terraform plans: a value computed by another resource during apply is refused.

The provider checks the key when it starts, so a rejected key or an unreachable API fails the plan instead of the apply. It also warns when the key lacks any of the `config:*` or `automations:*` scopes below.

## API key scopes

What each resource needs from the API key. "Object read scope" means the read scope of the object type the resource is on: `accounts:read` for `$account`, `contacts:read` for `$contact`, `opportunities:read` for `$opportunity` and `custom_objects:read` for a custom object.

| Resource or data source | Scopes | Also requires |
| --- | --- | --- |
| `lightfield_object_definition` | `config:read`, `config:create`, `config:update`, `config:delete` | Custom objects entitlement |
| `lightfield_attribute_definition` | Object read scope, `config:update`, `config:delete`, plus `config:read` on a custom object and `config:create` for new definitions | Workspace owner or admin. Restoring a `SYSTEM` field needs no `config:create`. Validation rules entitlement to set `required` |
| `lightfield_relationship_definition`, `lightfield_relationship_group` | Object read scope, `config:create`, `config:update`, `config:delete` | |
| `lightfield_validation_rule` | Object read scope, `config:create`, `config:update`, `config:delete` | Validation rules entitlement |
| `lightfield_pipeline` | Object read scope, `config:create`, `config:update`, `config:delete` | Workspace owner or admin; multiple-pipelines entitlement to create or delete a pipeline |
| `lightfield_member_group` | `config:read`, `config:create`, `config:update`, `config:delete` | Workspace owner or admin; RBAC entitlement; editable permission configuration |
| `lightfield_object_permissions` | `config:read`, `config:update` | Workspace owner or admin; RBAC entitlement; editable permission configuration |
| `lightfield_workspace_settings` | `config:read`, `config:update` | Workspace owner or admin; editable data model configuration |
| `lightfield_automation` | `automations:read`, `automations:create`, `automations:update`, `automations:delete`, plus every API scope a step grants | Workspace owner or admin; automations entitlement |
| `lightfield_member` data source | `members:read` | |

"Workspace owner or admin" refers to the member the API key acts as.

## Terraform versions

The provider uses plugin protocol 6 and works with Terraform 1.0 and later. Some features need a newer Terraform:

| Feature | Minimum Terraform |
| --- | --- |
| `moved` blocks, to rename resources without archiving or deleting | 1.1 |
| `import` blocks with `id` | 1.5 |
| `removed` blocks, to stop managing a resource without destroying it | 1.7 |
| `import` blocks with `identity` | 1.12 |
| List resources and `terraform query` | 1.14 |

## Object types

Resources that sit on an object type take it as `object_type`:

- Built-in object types are written with a `$`: `$account`, `$contact`, `$opportunity`. Relationships can also point to `$member`, and automation triggers accept `$meeting`, `$task`, `$note` and `$email` too.
- A custom object type is written as its slug. Reference it from the object resource (`lightfield_object_definition.<name>.slug`) so Terraform creates the type before what depends on it.
- Without the `$`, `object_type = "account"` means a custom object whose slug is `account`. The plan warns, since that is usually a missing `$`.

## What destroying does

Most Lightfield configuration is archived rather than deleted, and creating it again under the same slug, key or name restores it:

| Resource | On destroy |
| --- | --- |
| `lightfield_object_definition` | Archives the type and its lists, keeps its records |
| `lightfield_attribute_definition`, `lightfield_relationship_definition` | Archives the definition; its key stays taken |
| `lightfield_relationship_group` | Archives the group and every relationship in it |
| `lightfield_member_group` | Archives the group, suspending its grants |
| `lightfield_object_permissions` | Resets the type to its default permissions |
| `lightfield_workspace_settings` | Resets built-in Accounts and Opportunities to shown |
| `lightfield_validation_rule` | Deletes the rule |
| `lightfield_automation` | Deletes the automation |
| `lightfield_pipeline` | **Deletes the pipeline permanently** and clears its stages from records; refused while records hold them unless `force_destroy` is set |

## Importing existing configuration

Every resource can be imported with `terraform import`, an `import` block with `id`, or an `import` block with `identity`. Each resource page lists the ID format.

To find what already exists, put `list` blocks in a `.tfquery.hcl` file next to your configuration (Terraform 1.14 and later), for example:

```terraform
list "lightfield_object_definition" "all" {
  provider = lightfield
}

list "lightfield_attribute_definition" "all" {
  provider = lightfield
}
```

Then:

```shell
terraform query                                     # lists them
terraform query -generate-config-out=generated.tf   # writes their resource and import blocks
```

`terraform plan` should then report only imports, and `terraform apply` adopts them. Every resource has a list resource.

<!-- schema generated by tfplugindocs -->
## Schema

### Optional

- `api_key` (String, Sensitive) Lightfield API key. Falls back to the LIGHTFIELD_API_KEY environment variable.
- `base_url` (String) Override the API base URL. Falls back to LIGHTFIELD_BASE_URL, then production.
