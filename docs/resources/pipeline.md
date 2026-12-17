---
page_title: "lightfield_pipeline Resource - lightfield"
subcategory: ""
description: |-
  A pipeline on an object type, with its stages. Destroying it deletes the pipeline for good and clears the stage of every record in it; so does removing a stage.
---

# lightfield_pipeline (Resource)

A pipeline on an object type, with its stages. Destroying it deletes the pipeline for good and clears the stage of every record in it; so does removing a stage.

Manages a pipeline on `$account`, `$contact`, `$opportunity` or a custom object. Creating or deleting one needs the multiple-pipelines entitlement; the built-in opportunity pipeline can be edited without it. Pipeline writes and their dry runs require a workspace owner or admin. The API key needs the object type's read scope (`accounts:read`, `contacts:read`, `opportunities:read` or `custom_objects:read`) plus `config:create`, `config:update` and `config:delete`. Creating this resource on a custom object also requires `config:read` to verify that the type is active.

## Example Usage

```terraform
# stages is the whole list: a stage left out is deleted and cleared from its records.
# Destroying or replacing the pipeline is refused while records hold its stages, unless
# force_destroy = true has been applied first.
resource "lightfield_pipeline" "renewals" {
  object_type      = "$opportunity"
  slug             = "renewals"
  name             = "Renewals"
  description      = "Existing customers"
  forecast_enabled = true

  stages = [
    {
      id                  = "opt_renewal-open"
      label               = "Open"
      color               = "BLUE"
      icon                = "ACTIVE"
      category            = "ACTIVE"
      forecast_percentage = 50
    },
    {
      id                  = "opt_renewal-won"
      label               = "Won"
      color               = "GREEN"
      icon                = "CLOSED_WON"
      category            = "COMPLETED"
      forecast_percentage = 100
    },
    {
      id                  = "opt_renewal-lost"
      label               = "Lost"
      color               = "RED"
      icon                = "CLOSED_LOST"
      category            = "COMPLETED"
      forecast_percentage = 0
    },
  ]

  lifecycle {
    prevent_destroy = true
  }
}
```

## Behavior

### Deleting

- **Deleting is permanent.** Destroying or replacing a pipeline deletes it and clears its stages from every record holding one. The provider refuses to do that while any record does, unless `force_destroy = true` was applied first. That covers `terraform destroy`, a changed `slug` or `object_type`, `-replace` and a tainted resource; the last two never show a warning in the plan, because Terraform decides on them without asking the provider. Use a `moved` block when you rename a resource or change a `for_each` key.
- **Clear a pipeline before removing it.** Move its records to another pipeline, or clear their stage, before you destroy the pipeline or the custom object it is on. Otherwise the apply stops at the pipeline after the fields, relationships and rules around it are already gone, and `force_destroy` can only be set while the pipeline's block is still in the configuration.
- **Removing a stage is permanent too**, and `force_destroy` doesn't guard it. The plan warns with the number of records that would lose their stage, when there are any. `lifecycle { prevent_destroy = true }` stops a destroy or replacement from being planned, but not a stage removal.

### Stages

- `stages` is the whole list in display order. Each stage has an `id` you choose (`opt_` followed by a UUID in any letter case or by groups of lowercase letters and digits separated by single hyphens or underscores), and that ID is what records hold. Relabelling or reordering keeps the stage; changing its `id` deletes it and creates another. Stages that already exist, such as an imported pipeline's, keep whatever ID they have.
- `forecast_percentage` is only allowed with `forecast_enabled = true`. Turning forecasting off means removing the percentages in the same edit.
- An update sends only the attributes the plan changes, and `stages` is sent whole when it is one of them.

### Names, slugs and stage IDs

- Stage IDs must be unique across all pipelines on an object type after ignoring case, hyphens and underscores. A new stage ID also cannot match another stage's label, with or without the `opt_` prefix. Pipeline names are unique on the object type regardless of case.
- The provider waits a few seconds when a name, slug or stage ID is taken, which covers one being freed in the same apply: renaming A and giving its old name to B, or moving a stage ID from A to B (which still clears it from A's records).
- Three things can never work in one apply, because each half needs the other to go first: swapping two pipelines' names, swapping stage IDs between two pipelines, and `create_before_destroy` unless the name, slug and every stage ID change. Use a temporary value and two applies.
- `slug` is fixed once created; changing it replaces the pipeline. Leave it out to have it derived from the name.
- `description` can't be `""`; leave it out for none.

### Object types and built-in pipelines

- For a custom object, set `object_type` from the object resource (`lightfield_object_definition.<name>.slug`). With a repeated string the provider waits up to 15 seconds for the type to exist.
- Pipelines Lightfield provides have a `$` slug. They can be imported and edited, but not created, so one that is destroyed can't be brought back; a pipeline made in its place is an ordinary one.

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `name` (String) Display name, unique among the object type's pipelines regardless of case.
- `object_type` (String) `$account`, `$contact`, `$opportunity`, or the slug of a custom object.
- `stages` (Attributes List) Every stage, in display order; `[]` for none. A stage left out is deleted and cleared from the records that hold it. (see [below for nested schema](#nestedatt--stages))

### Optional

- `description` (String) Removing it clears the description. Can't be blank.
- `force_destroy` (Boolean) Let a destroy or replacement go ahead when records hold the pipeline's stages; they are cleared. Off by default, which refuses it. It has to be applied as `true` before the destroy.
- `forecast_enabled` (Boolean) Whether stages carry a `forecast_percentage`. Defaults to false.
- `slug` (String) Key of the pipeline, unique on the object type and fixed once created. Derived from `name` when left out. Pipelines Lightfield provides have a `$` slug, such as `$default-pipeline`, and can only be imported.

### Read-Only

- `id` (String) Pipeline ID, starting with `pd_`. Records hold it in `$pipeline`.

<a id="nestedatt--stages"></a>
### Nested Schema for `stages`

Required:

- `category` (String) `ACTIVE` (in progress) or `COMPLETED` (done).
- `color` (String) Color the stage is displayed in: `RED`, `ORANGE`, `YELLOW`, `LIME`, `GREEN`, `BLUE`, `INDIGO`, `PURPLE`, `COPPER` or `GRAY`.
- `icon` (String) Icon the stage is displayed with: `BACKLOG`, `QUALIFICATION`, `DISCOVERY`, `ACTIVE`, `NEGOTIATION`, `CLOSED_WON` or `CLOSED_LOST`.
- `id` (String) Option ID records hold in `$stage`. Use `opt_` followed by a UUID or by lowercase letters and digits separated by single hyphens or underscores. Stage IDs must be unique across the object type's pipelines even after ignoring case, hyphens and underscores. Changing it deletes the stage and creates another.
- `label` (String) Display name, unique in the pipeline regardless of case.

Optional:

- `description` (String) Removing it clears the description. Can't be blank.
- `forecast_percentage` (Number) Forecast weighting from 0 to 100. Only with `forecast_enabled`.

## Import

Import a pipeline as `<object_type>/<pipeline ID or slug>`, for example `$opportunity/$default-pipeline` for the built-in opportunity pipeline. The [`lightfield_pipeline` list resource](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/list-resources/pipeline) finds existing pipelines, on one object type or all, with `terraform query` (Terraform 1.14 and later).

In Terraform v1.12.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `identity` attribute, for example:

```terraform
import {
  to = lightfield_pipeline.default
  identity = {
    object_type = "$opportunity"
    id          = "$default-pipeline"
  }
}
```

<!-- schema generated by tfplugindocs -->
### Identity Schema

#### Required

- `id` (String) The pipeline's ID or slug.
- `object_type` (String) `$account`, `$contact`, `$opportunity`, or the slug of a custom object.

In Terraform v1.5.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `id` attribute, for example:

```terraform
# The built-in opportunity pipeline can't be created, only imported
import {
  to = lightfield_pipeline.default
  id = "$opportunity/$default-pipeline"
}
```

The [`terraform import` command](https://developer.hashicorp.com/terraform/cli/commands/import) can be used, for example:

```shell
# <object_type>/<pipeline ID or slug>; quote it so the shell leaves the $ alone
terraform import lightfield_pipeline.renewals '$opportunity/renewals'

# The built-in opportunity pipeline can't be created, only imported. Add a resource for it, then:
terraform import lightfield_pipeline.default '$opportunity/$default-pipeline'
```
