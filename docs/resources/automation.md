---
page_title: "lightfield_automation Resource - lightfield"
subcategory: ""
description: |-
  An automation. Needs an API key whose user is a workspace owner or admin, with the automations:* scopes. Inputs, skills and files set in the app aren't managed here; changing triggers or steps replaces them whole.
---

# lightfield_automation (Resource)

An automation. Needs an API key whose user is a workspace owner or admin, with the `automations:*` scopes. Inputs, skills and files set in the app aren't managed here; changing `triggers` or `steps` replaces them whole.

Requires the automations entitlement and an API key whose user is a workspace owner or admin, with `automations:read`, `automations:create`, `automations:update` and `automations:delete`. API scopes granted to a step must be held by the key itself.

## Example Usage

```terraform
resource "lightfield_attribute_definition" "renewal_notes" {
  object_type = "$account"
  key         = "renewal-notes"
  label       = "Renewal notes"
  value_type  = "TEXT"
}

# referencing the field's key and object type makes Terraform create the field first
resource "lightfield_automation" "renewal_watch" {
  name        = "Renewal watch"
  description = "Flags accounts whose renewal notes change"
  paused      = false

  triggers = [
    {
      type           = "RECORD_UPDATED"
      object_type    = lightfield_attribute_definition.renewal_notes.object_type
      watched_fields = [lightfield_attribute_definition.renewal_notes.key]
    },
    { type = "SCHEDULED", cron = "0 9 * * 1-5", timezone = "America/New_York" },
  ]

  steps = [
    {
      type   = "AGENT"
      name   = "Review"
      prompt = "Summarize what changed in the account's renewal notes and flag any risk."
      permissions = [
        { type = "API", scopes = ["accounts:read"], reason = "Read the account" },
      ]
    },
    { type = "SLEEP", name = "Settle", duration = 1, unit = "DAY" },
  ]
}

output "renewal_watch_id" {
  value = lightfield_automation.renewal_watch.id
}
```

## Behavior

### Pausing

- `paused` pauses and resumes the automation. The API creates automations live, so a new automation with `paused = true` is live for a moment before it is paused. If that pause fails, the apply errors and the next apply replaces the automation with a paused one.
- Applying a change while pausing pauses first, so the new version never runs live. Applying a change while resuming resumes last.

### Updates

- Only changed top-level attributes are sent. Each is replaced whole: changing `triggers` drops webhook example payloads set in the app, and changing `steps` replaces every step. Inputs, skills and files set in the app aren't managed here.
- Without `model` or `run_as`, the API uses `auto` and `WORKSPACE` on creation, and the current values are kept afterwards. A model the workspace can't choose fails with 422.
- Not representable here, so they show as a change that Terraform overwrites: `SLEEP` durations written as templates in the app, and `run_as` set to `FROM_INPUT` in the app.

### Triggers

- `object_type` on a trigger is `$account`, `$contact`, `$opportunity`, `$meeting`, `$task`, `$note` (`$email` for `RECORD_CREATED` only) or a custom object's slug, the same spelling the definition resources use, so `lightfield_attribute_definition.x.object_type` can be passed straight in. Without the `$`, a name such as `account` means a custom object with that slug, and the plan warns about it. IDs and prefixed forms are refused at plan time.
- `watched_fields` takes field keys (`$name` for a built-in field, a custom field's key), not IDs. A built-in field written without its `$` is refused by the API. Reference the field resource (`lightfield_attribute_definition.x.key`) so Terraform creates the field first. Leave `watched_fields`, `watched_relationships` and `permissions` out rather than setting them to `[]`.
- `watched_relationships` takes relationship keys; reference `lightfield_relationship_definition.x.key` for custom ones. `direction` (`SOURCE` / `DESTINATION`) is required only for a relationship between two records of the same type; otherwise the API works it out and returns it. Watches added in the app show up as a change that removes them.
- Archiving a field or custom object that an automation still watches isn't refused, and the automation keeps the watch and stays editable. Its `triggers` can't be changed, though, until the watch is removed or the definition restored, so remove the watch in the same apply.
- A `SCHEDULED` trigger runs at most hourly. Two `SLEEP` steps can't be consecutive.

### Webhook URL

`webhook_url` is set while a trigger is `WEBHOOK`, and stays the same across changes and pauses. It is sensitive, since anyone who has it can start a run: plans show `(sensitive value)`, an `output` of it needs `sensitive = true`, and `terraform output -raw <name>` prints it. It is still stored in state in plain text.

### Step permissions

- `TOOL` permissions use the tool names shown in the app, such as `web_search`. Tools the API grants automatically (`run_code`), tools that write records or send email (`update_records`, `update_accounts`, `send_emails` and similar) and tools that need an opt-in the workspace doesn't have are refused with 422. Older tool grants made in the app that have no public name aren't returned, so Terraform doesn't see them, and changing `steps` removes them.
- `NETWORK` permissions for the same host must carry the same `headers` within one `CODE` step. For a secret in a header, reference a workspace secret, which Terraform needs written with a doubled `$`: `Authorization = "Bearer $${WORKSPACE.MY_TOKEN}"`. Header values are stored, returned and shown in plans exactly as written, so don't put the secret itself there. In a `CODE` step, a secret reference can't be used with a wildcard host.
- The API refuses (422) values it would otherwise rewrite: an `MCP` `connector` must be lowercase, its `tools` unique, and a `NETWORK` `domain` a lowercase host with an optional path, without a scheme, query or fragment.

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `name` (String) Display name.
- `steps` (Attributes List) What a run does, in order. (see [below for nested schema](#nestedatt--steps))
- `triggers` (Attributes List) What starts a run, with at most one `WEBHOOK`. Use `{ type = "MANUAL" }` for one that only runs when started by hand. (see [below for nested schema](#nestedatt--triggers))

### Optional

- `description` (String) What the automation is meant to accomplish.
- `model` (String) Model the agent steps run on. Unset, the API picks `auto` on creation and the current model is kept afterwards. Workspaces that can't choose models may only use `auto` or `auto_high`.
- `paused` (Boolean) Whether the automation is paused: it keeps its triggers but starts no runs. The API creates automations live, so a new automation with `paused = true` is live for a moment before it's paused.
- `run_as` (Attributes) Who the automation acts as. Unset, the API runs it as `WORKSPACE` on creation and the current setting is kept afterwards. Admins may name only themselves, a member, or `WORKSPACE`; only an owner may name another admin or an owner. (see [below for nested schema](#nestedatt--run_as))

### Read-Only

- `id` (String) Automation ID, starting with `aut_`.
- `webhook_url` (String, Sensitive) URL that starts a run on a POST, when a trigger is `WEBHOOK`. Sensitive: anyone who has it can start a run.

<a id="nestedatt--steps"></a>
### Nested Schema for `steps`

Required:

- `name` (String) Display name of the step.
- `type` (String) `AGENT` (an agent follows `prompt`), `CODE` (runs `command`), or `SLEEP` (waits `duration`).

Optional:

- `command` (String) `CODE`: bash command the step runs as written.
- `description` (String) `CODE`: what the command does. Doesn't change what runs.
- `duration` (Number) `SLEEP`: how long to wait before the next step, a whole number of `unit`, at most one year. Two `SLEEP` steps can't be consecutive.
- `permissions` (Attributes List) `AGENT` / `CODE`: what the step may use. `CODE` steps take only `API` and `NETWORK`. Omit it instead of setting it to an empty list. (see [below for nested schema](#nestedatt--steps--permissions))
- `prompt` (String) `AGENT`: instructions the agent follows.
- `unit` (String) `SLEEP`: unit of `duration`. One of `MILLISECOND`, `SECOND`, `MINUTE`, `HOUR`, `DAY`.

<a id="nestedatt--steps--permissions"></a>
### Nested Schema for `steps.permissions`

Required:

- `type` (String) `TOOL` (an app tool), `MCP` (a connector's tools), `API` (Lightfield API scopes), or `NETWORK` (HTTP calls to a domain).

Optional:

- `connector` (String) `MCP`: connector the tools are on.
- `domain` (String) `NETWORK`: domain the step may call, optionally followed by a path glob.
- `headers` (Map of String) `NETWORK`: headers added to every request this permission allows. Stored, returned and shown in plans as written, so for a secret, reference a workspace secret, written `$${WORKSPACE.NAME}` in Terraform, never the value itself. Within one `CODE` step, every permission for the same host must carry the same headers. Omit it instead of setting it to an empty map.
- `method` (String) `NETWORK`: restricts the permission to one HTTP method. One of `GET`, `POST`, `PUT`, `PATCH`, `DELETE`.
- `name` (String) `TOOL`: tool name as shown in the app, for example `web_search`. Tools that write records or send email, and `run_code`, can't be granted here.
- `reason` (String) Why the step needs this permission. Shown to whoever reviews the automation's runs.
- `scopes` (List of String) `API`: Lightfield API scopes, for example `contacts:read`. The provider's API key must hold each one.
- `tools` (List of String) `MCP`: connector tools the step may call.



<a id="nestedatt--triggers"></a>
### Nested Schema for `triggers`

Required:

- `type` (String) `MANUAL` (started by hand), `WEBHOOK` (a POST to `webhook_url`), `SCHEDULED` (on `cron`), `RECORD_CREATED` / `RECORD_UPDATED` (a record of `object_type`), or `SEQUENCE_REPLY` (a reply to a sequence; needs sequences enabled).

Optional:

- `cron` (String) `SCHEDULED`: 5-field cron expression, for example `0 9 * * 1-5`. Runs at most hourly.
- `object_type` (String) `RECORD_CREATED` / `RECORD_UPDATED`: `$account`, `$contact`, `$opportunity`, `$meeting`, `$task`, `$note` (`$email` for `RECORD_CREATED` only), or a custom object slug. Without the `$`, a name such as `account` means a custom object with that slug.
- `timezone` (String) `SCHEDULED`: timezone the cron is evaluated in: `UTC` or an `Area/Location` zone, such as `America/New_York`.
- `watched_fields` (Set of String) `RECORD_UPDATED`: field keys whose changes start a run (`$name` for a built-in field, a custom field's key). With neither `watched_fields` nor `watched_relationships`, any change starts a run. Omit it instead of setting it to an empty list.
- `watched_relationships` (Attributes Set) `RECORD_UPDATED`: relationships whose additions or removals start a run. Omit it instead of setting it to an empty list. (see [below for nested schema](#nestedatt--triggers--watched_relationships))

<a id="nestedatt--triggers--watched_relationships"></a>
### Nested Schema for `triggers.watched_relationships`

Required:

- `key` (String) Relationship key, such as `$contact` or a custom relationship's key (`lightfield_relationship_definition.<name>.key`). Built-in keys are the ones the object type's definitions list.

Optional:

- `direction` (String) Which end of the relationship the watched record is on: `SOURCE` or `DESTINATION`. Required for a relationship between two records of the same type; otherwise the API works it out.



<a id="nestedatt--run_as"></a>
### Nested Schema for `run_as`

Required:

- `type` (String) `WORKSPACE` (no acting member) or `MEMBER`. Reads back as `FROM_INPUT` when set that way in the app.

Optional:

- `member_id` (String) Member to run as, when `type` is `MEMBER`: a `mem_` id, such as `data.lightfield_member.<name>.id`.

## Import

Import an automation by its `aut_` ID. The [`lightfield_automation` list resource](https://registry.terraform.io/providers/lightfld/lightfield/latest/docs/list-resources/automation) finds existing automations with `terraform query` (Terraform 1.14 and later). It lists what the API's automation list returns, which leaves out automations never published from the app and personal assistant automations.

In Terraform v1.12.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `identity` attribute, for example:

```terraform
import {
  to = lightfield_automation.renewal_watch
  identity = {
    id = "aut_..."
  }
}
```

<!-- schema generated by tfplugindocs -->
### Identity Schema

#### Required

- `id` (String) ID of the resource.

In Terraform v1.5.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `id` attribute, for example:

```terraform
import {
  to = lightfield_automation.renewal_watch
  id = "aut_..."
}
```

The [`terraform import` command](https://developer.hashicorp.com/terraform/cli/commands/import) can be used, for example:

```shell
terraform import lightfield_automation.renewal_watch aut_...
```
