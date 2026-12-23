## (Unreleased)

FEATURES:

* **New Resource:** `lightfield_workspace_settings`, to configure workspace-level visibility of built-in Accounts and Opportunities independently.
* **New List Resource:** `lightfield_workspace_settings`, so `terraform query` finds the workspace settings and can write their `import` block.

## 0.3.1 (December 18, 2026)

ENHANCEMENTS:

* resource/lightfield_attribute_definition: set `type_configuration.unique` when creating a custom field. Leave it out to preserve uniqueness or set it to `false` to disable it permanently.
* resource/lightfield_attribute_definition: restore or archive read-only `SYSTEM` fields on custom objects. Lightfield maintains the values of the three supported fields (`$interactionCount`, `$lastInteractionAt` and `$nextInteractionAt`).

## 0.3.0 (December 17, 2026)

ENHANCEMENTS:

* resource/lightfield_relationship_definition: set `forward_synced_activity` to control whether synced emails and meetings appear on related custom records. Omit it to preserve the existing setting.

## 0.2.1 (November 29, 2026)

FEATURES:

* **New List Resource:** `lightfield_object_permissions`, so `terraform query` finds every object type's permission rules and can write their `import` blocks.

ENHANCEMENTS:

* resource/lightfield_object_permissions: the plan warns, and lists the rules, when creating the resource would replace rules the object type already has.

DOCUMENTATION:

* resource/lightfield_automation: the example defines the field its trigger watches.
* resource/lightfield_pipeline, resource/lightfield_object_definition: say to clear a pipeline's records before removing the pipeline or the custom object it is on.

## 0.2.0 (November 29, 2026)

Tagged from the same commit as 0.1.0 by mistake. It has no changes; use 0.2.1.

## 0.1.0 (November 29, 2026)

Initial release.

FEATURES:

* **New Resource:** `lightfield_object_definition`
* **New Resource:** `lightfield_attribute_definition`
* **New Resource:** `lightfield_relationship_definition`
* **New Resource:** `lightfield_relationship_group`
* **New Resource:** `lightfield_validation_rule`
* **New Resource:** `lightfield_pipeline`
* **New Resource:** `lightfield_member_group`
* **New Resource:** `lightfield_object_permissions`
* **New Resource:** `lightfield_automation`
* **New Data Source:** `lightfield_member`
* **New Data Source:** `lightfield_member_group`
* **New Data Source:** `lightfield_object_definition`
* **New List Resource:** `lightfield_object_definition`
* **New List Resource:** `lightfield_attribute_definition`
* **New List Resource:** `lightfield_relationship_definition`
* **New List Resource:** `lightfield_relationship_group`
* **New List Resource:** `lightfield_validation_rule`
* **New List Resource:** `lightfield_pipeline`
* **New List Resource:** `lightfield_member_group`
* **New List Resource:** `lightfield_automation`
* Every resource supports import by ID and, on Terraform 1.12 and later, by resource identity.
