---
page_title: "lightfield_object_permissions Resource - lightfield"
subcategory: ""
description: |-
  Every rule on an object type: the workspace level and every member and group rule. Requires an owner or admin API key and the RBAC entitlement. Rules left out of the configuration are removed, including ones set in the app. Creating it replaces the type's existing rules, so import the type to adopt them instead. Destroying it, or changing object_type, resets the type to its default: a workspace level of EDIT_OWNER_DELETE on $account and $opportunity, EDIT otherwise, and no member or group rules. Writes stay enforced, which changes nothing at those levels, and read visibility stays on if a workspace NONE turned it on.
---

# lightfield_object_permissions (Resource)

Every rule on an object type: the workspace level and every member and group rule. Requires an owner or admin API key and the RBAC entitlement. Rules left out of the configuration are removed, including ones set in the app. Creating it replaces the type's existing rules, so import the type to adopt them instead. Destroying it, or changing `object_type`, resets the type to its default: a workspace level of `EDIT_OWNER_DELETE` on `$account` and `$opportunity`, `EDIT` otherwise, and no member or group rules. Writes stay enforced, which changes nothing at those levels, and read visibility stays on if a workspace `NONE` turned it on.

Requires the RBAC entitlement, a workspace whose permission configuration can be edited, and an API key acting as a workspace owner or admin with `config:read` and `config:update`.

## Example Usage

```terraform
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
```

## Behavior

### Levels

- `object_type` is `$account`, `$contact`, `$opportunity` or a live custom object slug; changing it replaces the resource, which resets the old type like a destroy.
- `workspace` is a required level for every member no other rule names. `members` and `groups` are required maps of `mem_` or `grp_` ID to level (`{}` for none).
- Member and group `NONE` and `VIEW`, and workspace `NONE`, need read visibility to be available to the workspace; workspace `VIEW` doesn't.
- A workspace `NONE` turns read visibility on for the type, and it can't be turned off: members no rule names then see only record names, whatever the workspace level is raised to later. The plan warns before it happens.
- On `$account` and `$opportunity`, the workspace level `EDIT_OWNER_DELETE`, their default, is `EDIT` except that members no other rule gives `EDIT` or `FULL` can trash and restore only records they own. `EDIT` lets every member trash and restore any record. Member and group rules, and other types, can't use it.

### Ownership of the whole configuration

- The resource owns the type's whole configuration. Every apply sends the complete set, so rules added in the app are removed. The first apply also enforces writes on the type for good, so members no rule names can only do what `workspace` allows. Declare at most one resource per type.
- Creating the resource replaces the type's existing rules. The plan warns when the type has rules that aren't the default, and lists them. To adopt them instead, import the type (see [Import](#import)); [`terraform query`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/list-resources/object_permissions) finds every type's rules and writes the `import` blocks. A type nobody has configured imports with its default workspace level (`EDIT_OWNER_DELETE` on accounts and opportunities, `EDIT` otherwise) and no other rules, and applying that unchanged writes nothing.

### Destroying

Destroying the resource resets the type to its default: workspace `EDIT_OWNER_DELETE` on accounts and opportunities, `EDIT` otherwise, and no member or group rules. Writes stay enforced, which changes nothing at those levels, and read visibility stays on if a workspace `NONE` turned it on. The plan warns before a reset.

To stop managing a type's permissions and leave them as they are, delete the resource block and add a `removed` block (Terraform 1.7 and later), or run `terraform state rm lightfield_object_permissions.accounts`:

```terraform
removed {
  from = lightfield_object_permissions.accounts
  lifecycle {
    destroy = false
  }
}
```

### Groups and custom objects

- Rules for archived groups are kept but grant nothing until the group is restored.
- Set group IDs from `lightfield_member_group.<name>.id` and `object_type` from `lightfield_object_definition.<name>.slug`, so Terraform resets a custom object's permissions before archiving it. Removing a group and its rule in one apply archives the group first, which is harmless since its rules grant nothing while it's archived.
- Permissions on an archived custom object type are dropped from state. When the API can't confirm that the type was archived, the provider keeps the resource in state instead, since a missing type can't be told apart from a temporarily unavailable API.

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `groups` (Map of String) Level of each group rule, keyed by `grp_` ID such as `lightfield_member_group.<name>.id`. `{}` for none. Rules for archived groups are kept but grant nothing until the group is restored. `NONE`, `VIEW`, `CREATE`, `EDIT` or `FULL`; each includes the levels before it. `NONE` and `VIEW` need read visibility to be available to the workspace.
- `members` (Map of String) Level of each member rule, keyed by `mem_` ID such as `data.lightfield_member.<name>.id`. `{}` for none. `NONE`, `VIEW`, `CREATE`, `EDIT` or `FULL`; each includes the levels before it. `NONE` and `VIEW` need read visibility to be available to the workspace.
- `object_type` (String) `$account`, `$contact`, `$opportunity`, or the slug of a custom object, such as `lightfield_object_definition.<name>.slug`. Changing it replaces the resource, which resets the old type to its default.
- `workspace` (String) The level of every member no member or group rule names. `NONE`, `VIEW`, `CREATE`, `EDIT` or `FULL`; each includes the levels before it. `NONE` needs read visibility to be available to the workspace, and turns read visibility on for the type, which can't be turned off: those members then see only record names. On `$account` and `$opportunity`, `EDIT_OWNER_DELETE`, the default there, is `EDIT` except that members no other rule gives `EDIT` or `FULL` can trash and restore only records they own. `EDIT` lets every member trash and restore any record.

### Read-Only

- `id` (String) The object type.

## Import

Import the permissions of an object type by the type itself: `$account`, `$contact`, `$opportunity` or a custom object slug. Quote a `$` type on the command line.

In Terraform v1.12.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `identity` attribute, for example:

```terraform
import {
  to = lightfield_object_permissions.partner
  identity = {
    object_type = "partner"
  }
}
```

<!-- schema generated by tfplugindocs -->
### Identity Schema

#### Required

- `object_type` (String) `$account`, `$contact`, `$opportunity`, or the slug of a custom object.

In Terraform v1.5.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `id` attribute, for example:

```terraform
import {
  to = lightfield_object_permissions.accounts
  id = "$account"
}
```

The [`terraform import` command](https://developer.hashicorp.com/terraform/cli/commands/import) can be used, for example:

```shell
# Creating the resource replaces every rule on the type. To adopt the
# existing rules instead, import the type before the first apply (quote the $)
terraform import lightfield_object_permissions.accounts '$account'
```
