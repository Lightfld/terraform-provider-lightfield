---
page_title: "lightfield_attribute_definition Resource - lightfield"
subcategory: ""
description: |-
  A field on an object type. Destroying it archives the field; its key stays taken by a field of this type.
---

# lightfield_attribute_definition (Resource)

A field on an object type. Destroying it archives the field; its key stays taken by a field of this type.

Requires an API key with the object type's read scope (`accounts:read`, `contacts:read`, `opportunities:read` or `custom_objects:read`) plus `config:create`, `config:update` and `config:delete`. For custom objects, also grant `config:read` so the provider can check that the object type exists and is active.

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
```

## Behavior

### Object types

- Built-in object types are written with their `$`. Without it, `object_type = "account"` means a custom object whose slug is `account`; the plan warns, since that is usually a missing `$`.
- For a custom object, set `object_type` from the object resource (`lightfield_object_definition.<name>.slug`) rather than repeating the slug, so Terraform creates the type first. With a repeated string the provider waits up to 15 seconds for the type to exist before giving up.
- Nothing can be created or changed on an archived custom object type; restore the type first.

### Required fields

- `required` needs the validation rules entitlement. Leaving it out keeps what the field has; `required = false` makes the field optional.
- Calculated and checkbox fields can't be required; the plan refuses them.
- The API only archives a required field when the same request makes it optional, so destroying one sends both.
- Rules that go beyond a single required field are managed with [`lightfield_validation_rule`](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/resources/validation_rule).

### Formula fields

The API refuses to archive a field or relationship while an active formula or validation rule uses it, and Terraform only knows that order when the configuration says so.

- Write formulas with references: `formula = "{attr:${lightfield_attribute_definition.amount.key}} * 2"`. Terraform then creates the source first and archives the formula field first.
- To remove a source field and change the formula that uses it, make two edits: change the formula and apply, then remove the source field and apply. In one edit Terraform archives the source first, the API refuses, and the formula change never runs.
- If a destroy stops with `This field is used in formulas for ...`, run it again: the formula field was archived in the first run.

### Built-in summary fields

Custom objects have three read-only fields for activity summaries. Lightfield calculates `$interactionCount` (`NUMBER`), `$lastInteractionAt` (`DATETIME`) and `$nextInteractionAt` (`DATETIME`). The fields start archived. Declare each field you want to restore. Destroying the resource archives that field again and leaves forwarding unchanged.

Set `forward_synced_activity = true` on a relationship with `$contact`. The summary uses linked emails, meetings and eligible LinkedIn and WhatsApp conversations. Activity shown only through a relationship with `$account` does not count. A summary can include activity that some people viewing the record cannot open.

```terraform
resource "lightfield_object_definition" "project" {
  slug           = "project"
  label_singular = "Project"
  label_plural   = "Projects"
}

# Forward Contact activity to project records.
resource "lightfield_relationship_definition" "project_contacts" {
  object_type             = lightfield_object_definition.project.slug
  key                     = "contacts"
  label                   = "Contacts"
  cardinality             = "HAS_MANY"
  related_object_type     = "$contact"
  inverse_label           = "Projects"
  inverse_cardinality     = "HAS_MANY"
  forward_synced_activity = true
}

# Match each field’s stored label and description.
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

- Set `label`, `description` and `value_type` to match the existing field. If they differ, the provider reports the stored values before restoring the field.
- Omit `formula`. You can omit `ai_fillable`, `ai_fillable_prompt`, `required` and `type_configuration` or use the stored values that Terraform generates during import. The provider checks these settings before restoring the field.
- A new resource can turn on a field in the same apply that creates its object type. Every replacement needs a known field key. Replacing an existing resource with a summary field also requires the destination type to exist and the settings to be known at plan time. Terraform can also replace a resource without a key change (`-replace`, `replace_triggered_by`) and does not tell the provider, so every plan of an existing summary field needs its settings known at plan time and its custom object type active and readable with `config:read`. Scoped keys also need `config:update` to restore the replacement. Otherwise, add the new field in a separate resource and apply before removing the original.
- These three keys work on custom objects only. Other keys starting with `$` still cannot be created.
- Import a field that is already on using `<object_type>/<key>`, for example `project/$lastInteractionAt`.

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `key` (String) Key of the field: up to 255 lowercase letters and digits separated by single hyphens, not starting with `$`, which marks built-in fields. Changing it archives this field and creates another. On a custom object, `$interactionCount`, `$lastInteractionAt` and `$nextInteractionAt` turn on that built-in summary field instead.
- `label` (String) Display name of the field, 1 to 255 characters, where a character outside the Basic Multilingual Plane, such as an emoji, counts as two.
- `object_type` (String) `$account`, `$contact`, `$opportunity`, or the slug of a custom object.
- `value_type` (String) Data type of the field. Can't be changed once the field exists. One of `ADDRESS`, `CHECKBOX`, `CURRENCY`, `DATE`, `DATETIME`, `EMAIL`, `FULL_NAME`, `MULTI_SELECT`, `NUMBER`, `SINGLE_SELECT`, `SOCIAL_HANDLE`, `TELEPHONE`, `TEXT`, `URL`.

### Optional

- `ai_fillable` (String) Whether AI fills this field automatically (`ON`), only suggests values (`SUGGEST`), or leaves it alone (`OFF`). A calculated field can't turn it on.
- `ai_fillable_prompt` (String) Instructions AI follows when filling this field. Leave out for none; an empty string isn't accepted.
- `description` (String) Description of the field. Leave out for none; an empty string isn't accepted.
- `formula` (String) Formula of a calculated field. A field can't switch between calculated and entered once it exists. Reference another managed field as `{attr:${lightfield_attribute_definition.other.key}}` so it is created first.
- `required` (Boolean) Whether a record must have a value in this field to be created or saved. Needs the validation rules entitlement, and can't be set on calculated fields. Leaving it out keeps what the field has; set false to make a required field optional.
- `type_configuration` (Attributes) Settings specific to the value type. Setting one the type doesn't support is an error. (see [below for nested schema](#nestedatt--type_configuration))

### Read-Only

- `formula_rendered` (String) The formula as the API prints it back.
- `id` (String) ID of the field.
- `value_source` (String) Whether values are entered (`MANUAL`), calculated from `formula` (`COMPUTED`), or calculated by Lightfield (`SYSTEM`, the built-in summary fields).

<a id="nestedatt--type_configuration"></a>
### Nested Schema for `type_configuration`

Optional:

- `currency` (String) ISO 4217 code, for `CURRENCY` fields.
- `decimal_places` (Number) Whole number from 0 to 10, for `NUMBER` and `CURRENCY` fields. Can't be unset once set.
- `handle_service` (String) For `SOCIAL_HANDLE` fields. One of `TWITTER`, `LINKEDIN`, `FACEBOOK`, `INSTAGRAM`.
- `multiple_values` (Boolean) For `EMAIL`, `TELEPHONE` and `URL` fields.
- `options` (Attributes List) Full option list of a `SINGLE_SELECT` or `MULTI_SELECT` field, in display order. Options left out are removed, which clears them from records. (see [below for nested schema](#nestedatt--type_configuration--options))

Read-Only:

- `unique` (Boolean) Whether values must be unique, on `EMAIL`, `TELEPHONE`, `URL` and `SOCIAL_HANDLE` fields. Read-only: the API doesn't let it be set or changed.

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
