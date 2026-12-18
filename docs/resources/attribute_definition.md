---
page_title: "lightfield_attribute_definition Resource - lightfield"
subcategory: ""
description: |-
  A field on an object type. Destroying it archives the field; its key stays taken by a field of this type.
---

# lightfield_attribute_definition (Resource)

A field on an object type. Destroying it archives the field; its key stays taken by a field of this type.

Use an API key that acts as a workspace owner or admin. Grant the object type's read scope (`accounts:read`, `contacts:read`, `opportunities:read` or `custom_objects:read`) plus `config:update` and `config:delete`. Custom objects also need `config:read` to check that the type exists and is active. Grant `config:create` to create new fields. Restoring a `SYSTEM` field does not require `config:create`.

## Example Usage

```terraform
resource "lightfield_attribute_definition" "tier" {
  object_type = "$account"
  key         = "tier"
  label       = "Tier"
  description = "Commercial tier of the account"
  value_type  = "SINGLE_SELECT"

  type_configuration = {
    options = [
      { id = "opt_enterprise", label = "Enterprise" },
      { id = "opt_mid-market", label = "Mid-market", description = "50 to 500 seats", color = "BLUE" },
      { id = "opt_self-serve", label = "Self-serve" },
    ]
  }
}

resource "lightfield_attribute_definition" "contract_value" {
  object_type = "$account"
  key         = "contract-value"
  label       = "Contract value"
  value_type  = "CURRENCY"

  type_configuration = {
    currency       = "USD"
    decimal_places = 2
  }
}

# Requires a workspace with unique fields enabled.
resource "lightfield_attribute_definition" "external_id" {
  object_type = "$account"
  key         = "external-id"
  label       = "External ID"
  value_type  = "TEXT"

  type_configuration = {
    unique = true
  }
}
```

## Behavior

### Object types

- Built-in object types are written with their `$`. Without it, `object_type = "account"` means a custom object whose slug is `account`; the plan warns, since that is usually a missing `$`.
- For a custom object, set `object_type` from the object resource (`lightfield_object_definition.<name>.slug`) rather than repeating the slug, so Terraform creates the type first. With a repeated string the provider waits up to 15 seconds for the type to exist before giving up.
- Nothing can be created or changed on an archived custom object type; restore the type first.

### Required fields

- `required` needs the validation rules entitlement. Omit it to keep the current setting. Use `required = false` to make an ordinary field optional.
- Calculated and checkbox fields can't be required; the plan refuses them.
- Destroying an ordinary required field makes it optional and archives it in one request. For a required `SYSTEM` field, remove the requirement from the validation rules before destroying the resource. Terraform can only change whether that field is archived.
- Rules that go beyond a single required field are managed with [`lightfield_validation_rule`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/validation_rule).

### Formula fields

The API refuses to archive a field or relationship while an active formula or validation rule uses it, and Terraform only knows that order when the configuration says so.

- Write formulas with references: `formula = "{attr:${lightfield_attribute_definition.amount.key}} * 2"`. Terraform then creates the source first and archives the formula field first.
- To remove a source field and change the formula that uses it, make two edits: change the formula and apply, then remove the source field and apply. In one edit Terraform archives the source first, the API refuses, and the formula change never runs.
- If a destroy stops with `This field is used in formulas for ...`, run it again: the formula field was archived in the first run.

### Managing SYSTEM fields

Lightfield maintains the values of fields with `value_source = "SYSTEM"`. These fields are read-only and start archived. Terraform reports `value_source` in state. Select the field by its `key` and leave `value_source` out of the configuration.

- **Restore** an archived field by creating a resource with its exact `$key`. Match the stored `label`, `description` and `value_type`. Omit `description` if the field has none. Omit `formula` in all cases. The provider refuses changes to the definition.
- **Import** an enabled field using `<object_type>/$key`, for example `project/$lastInteractionAt`.
- **Archive** the field by destroying the resource. If a validation rule requires the field, remove that requirement first.

For a custom object, use a workspace owner or admin API key with `custom_objects:read` and `config:read`. Restoring requires `config:update` and archiving requires `config:delete`. Lightfield already created the definition, so restoring it needs no `config:create`.

#### Replacing a field

Terraform can archive the original field before restoring its replacement. When an existing resource targets a known `SYSTEM` key, the provider requires known settings, an active and readable object type, and restore permission at plan time. This includes forced replacements with the same `SYSTEM` key. The provider also refuses to replace a `SYSTEM` field if the new key is unknown. A new resource can still restore a field in the same apply that creates its object type.

When replacing an ordinary field with a `SYSTEM` field, use a literal key. If the key is unknown until apply, the provider cannot check the destination during planning. In that case, restore the new field in a separate resource and apply before removing the original.

#### Supported SYSTEM fields

The provider currently supports these fields on custom objects.

| Key | Value type | Value |
| --- | --- | --- |
| `$interactionCount` | `NUMBER` | Number of linked emails, past meetings and eligible conversation segments in LinkedIn and WhatsApp direct messages. |
| `$lastInteractionAt` | `DATETIME` | Latest email date, past meeting start or message time across those interactions. Empty if there are none. |
| `$nextInteractionAt` | `DATETIME` | Start of the next linked meeting. Empty if none is scheduled. |

Only activity linked to the record counts. Activity shown solely through a relationship with `$account` is excluded. The values can include activity that some viewers cannot open.

```terraform
resource "lightfield_object_definition" "project" {
  slug           = "project"
  label_singular = "Project"
  label_plural   = "Projects"
}

# Each key restores a SYSTEM field. Lightfield maintains its values.
# Match the stored label, description and value_type. Omit formula and value_source.
# Import an enabled field instead, for example with the ID project/$lastInteractionAt.
resource "lightfield_attribute_definition" "project_last_interaction" {
  object_type = lightfield_object_definition.project.slug
  key         = "$lastInteractionAt"
  label       = "Last interaction"
  value_type  = "DATETIME"
}

resource "lightfield_attribute_definition" "project_next_interaction" {
  object_type = lightfield_object_definition.project.slug
  key         = "$nextInteractionAt"
  label       = "Next interaction"
  value_type  = "DATETIME"
}

resource "lightfield_attribute_definition" "project_interaction_count" {
  object_type = lightfield_object_definition.project.slug
  key         = "$interactionCount"
  label       = "Interaction count"
  value_type  = "NUMBER"
}
```

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `key` (String) For a new field, use up to 255 lowercase letters and digits separated by single hyphens. Keys starting with `$` are reserved for built-in fields. Use the exact `$key` of a supported `SYSTEM` field to restore it. Changing the key replaces the resource and archives the original field.
- `label` (String) Display name of the field, 1 to 255 characters, where a character outside the Basic Multilingual Plane, such as an emoji, counts as two.
- `object_type` (String) `$account`, `$contact`, `$opportunity`, or the slug of a custom object.
- `value_type` (String) Data type of the field. Can't be changed once the field exists. One of `ADDRESS`, `CHECKBOX`, `CURRENCY`, `DATE`, `DATETIME`, `EMAIL`, `FULL_NAME`, `MULTI_SELECT`, `NUMBER`, `SINGLE_SELECT`, `SOCIAL_HANDLE`, `TELEPHONE`, `TEXT`, `URL`.

### Optional

- `ai_fillable` (String) Whether AI fills this field automatically (`ON`), only suggests values (`SUGGEST`), or leaves it alone (`OFF`). A calculated field can't turn it on.
- `ai_fillable_prompt` (String) Instructions AI follows when filling this field. Leave out for none; an empty string isn't accepted.
- `description` (String) Description of the field. Leave out for none; an empty string isn't accepted.
- `formula` (String) Formula of a calculated field. Omit it for `SYSTEM` fields. A field can't switch between calculated and entered once it exists. Reference another managed field as `{attr:${lightfield_attribute_definition.other.key}}` so it is created first.
- `required` (Boolean) Whether a record must have a value in this field to be created or saved. Needs the validation rules entitlement, and can't be set on calculated fields. Omit it to keep the current setting. Set false to make an ordinary field optional. For `SYSTEM` fields, manage requirements through validation rules.
- `type_configuration` (Attributes) Settings specific to the value type. Setting one the type doesn't support is an error. (see [below for nested schema](#nestedatt--type_configuration))

### Read-Only

- `formula_rendered` (String) The formula as the API prints it back.
- `id` (String) ID of the field.
- `value_source` (String) How the field gets its values. Users enter `MANUAL` values, a `formula` calculates `COMPUTED` values, and Lightfield maintains read-only `SYSTEM` values. Terraform can only restore or archive a `SYSTEM` field.

<a id="nestedatt--type_configuration"></a>
### Nested Schema for `type_configuration`

Optional:

- `currency` (String) ISO 4217 code, for `CURRENCY` fields.
- `decimal_places` (Number) Whole number from 0 to 10, for `NUMBER` and `CURRENCY` fields. Can't be unset once set.
- `handle_service` (String) For `SOCIAL_HANDLE` fields. One of `TWITTER`, `LINKEDIN`, `FACEBOOK`, `INSTAGRAM`.
- `multiple_values` (Boolean) For `EMAIL`, `TELEPHONE` and `URL` fields.
- `options` (Attributes List) Full option list of a `SINGLE_SELECT` or `MULTI_SELECT` field, in display order. Options left out are removed, which clears them from records. (see [below for nested schema](#nestedatt--type_configuration--options))
- `unique` (Boolean) Require unique values on a `TEXT`, `NUMBER`, `EMAIL`, `TELEPHONE`, `URL`, `SOCIAL_HANDLE` field. You can enable uniqueness only when creating a custom field in a workspace with unique fields enabled. Set `false` to disable uniqueness permanently, or omit to keep the current setting. Calculated fields can't be unique. Built-in fields keep their original setting.

<a id="nestedatt--type_configuration--options"></a>
### Nested Schema for `type_configuration.options`

Required:

- `id` (String) Identity of the option, chosen once: `opt_` followed by lowercase letters and digits separated by single hyphens or underscores, up to 255 characters in all and not starting with `opt_opt_`. Records hold this, so the label can change freely; changing the ID removes the option and adds another.
- `label` (String) Display name of the option, unique within the field regardless of case, 1 to 255 characters, where a character outside the Basic Multilingual Plane, such as an emoji, counts as two.

Optional:

- `color` (String) Color the option is displayed in, `GRAY` by default. One of `RED`, `ORANGE`, `YELLOW`, `LIME`, `GREEN`, `BLUE`, `INDIGO`, `PURPLE`, `COPPER`, `GRAY`.
- `description` (String) Description of the option. Leave out for none; an empty string isn't accepted.

## Import

Import a field as `<object_type>/<key>`. Built-in fields (keys starting with `$`) that the API lets you change can be imported too; destroying one archives it. An archived field can't be imported; a resource with its key restores it on apply instead. The [`lightfield_attribute_definition` list resource](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/list-resources/attribute_definition) finds existing fields with `terraform query` (Terraform 1.14 and later).

In Terraform v1.12.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `identity` attribute, for example:

```terraform
import {
  to = lightfield_attribute_definition.tier
  identity = {
    object_type = "$account"
    key         = "tier"
  }
}
```

<!-- schema generated by tfplugindocs -->
### Identity Schema

#### Required

- `key` (String) Key of the definition on that object type.
- `object_type` (String) `$account`, `$contact`, `$opportunity`, or the slug of a custom object.

In Terraform v1.5.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `id` attribute, for example:

```terraform
import {
  to = lightfield_attribute_definition.tier
  id = "$account/tier"
}
```

The [`terraform import` command](https://developer.hashicorp.com/terraform/cli/commands/import) can be used, for example:

```shell
# <object_type>/<key>; quote it so the shell leaves the $ alone
terraform import lightfield_attribute_definition.tier '$account/tier'
```
