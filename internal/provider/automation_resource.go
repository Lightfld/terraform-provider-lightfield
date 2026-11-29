package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.ResourceWithConfigure      = (*automationResource)(nil)
	_ resource.ResourceWithImportState    = (*automationResource)(nil)
	_ resource.ResourceWithValidateConfig = (*automationResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*automationResource)(nil)
	_ resource.ResourceWithIdentity       = (*automationResource)(nil)
)

type automationResource struct {
	client *apiClient
}

type automationModel struct {
	ID          types.String   `tfsdk:"id"`
	Name        types.String   `tfsdk:"name"`
	Description types.String   `tfsdk:"description"`
	Model       types.String   `tfsdk:"model"`
	RunAs       types.Object   `tfsdk:"run_as"`
	Paused      types.Bool     `tfsdk:"paused"`
	WebhookURL  types.String   `tfsdk:"webhook_url"`
	Triggers    []triggerModel `tfsdk:"triggers"`
	Steps       []stepModel    `tfsdk:"steps"`
}

type triggerModel struct {
	Type                 types.String             `tfsdk:"type"`
	Cron                 types.String             `tfsdk:"cron"`
	Timezone             types.String             `tfsdk:"timezone"`
	ObjectType           types.String             `tfsdk:"object_type"`
	WatchedFields        types.Set                `tfsdk:"watched_fields"`
	WatchedRelationships []relationshipWatchModel `tfsdk:"watched_relationships"`
}

type relationshipWatchModel struct {
	Key       types.String `tfsdk:"key"`
	Direction types.String `tfsdk:"direction"`
}

type stepModel struct {
	Type        types.String      `tfsdk:"type"`
	Name        types.String      `tfsdk:"name"`
	Prompt      types.String      `tfsdk:"prompt"`
	Command     types.String      `tfsdk:"command"`
	Description types.String      `tfsdk:"description"`
	Duration    types.Number      `tfsdk:"duration"`
	Unit        types.String      `tfsdk:"unit"`
	Permissions []permissionModel `tfsdk:"permissions"`
}

type permissionModel struct {
	Type      types.String `tfsdk:"type"`
	Name      types.String `tfsdk:"name"`
	Connector types.String `tfsdk:"connector"`
	Tools     types.List   `tfsdk:"tools"`
	Scopes    types.List   `tfsdk:"scopes"`
	Domain    types.String `tfsdk:"domain"`
	Method    types.String `tfsdk:"method"`
	Headers   types.Map    `tfsdk:"headers"`
	Reason    types.String `tfsdk:"reason"`
}

var runAsAttributeTypes = map[string]attr.Type{
	"type":      types.StringType,
	"member_id": types.StringType,
}

type automationJSON struct {
	ID          string        `json:"id"`
	Status      string        `json:"status"`
	Name        string        `json:"name"`
	Description *string       `json:"description"`
	Model       string        `json:"model"`
	RunAs       runAsJSON     `json:"runAs"`
	Triggers    []triggerJSON `json:"triggers"`
	Steps       []stepJSON    `json:"steps"`
}

type runAsJSON struct {
	Type     string  `json:"type"`
	MemberID *string `json:"memberId,omitempty"`
}

type scheduleJSON struct {
	Cron     string `json:"cron"`
	Timezone string `json:"timezone"`
}

type triggerJSON struct {
	Type          string        `json:"type"`
	Schedule      *scheduleJSON `json:"schedule,omitempty"`
	ObjectType    *string       `json:"objectType,omitempty"`
	WatchedFields []string      `json:"watchedFields,omitempty"`
	URL           *string       `json:"url,omitempty"` // response only

	WatchedRelationships []relationshipWatchJSON `json:"watchedRelationships,omitempty"`
}

type relationshipWatchJSON struct {
	Key       string  `json:"key"`
	Direction *string `json:"direction,omitempty"` // always in responses
}

type stepJSON struct {
	Type        string           `json:"type"`
	Name        string           `json:"name"`
	Prompt      *string          `json:"prompt,omitempty"`
	Command     *string          `json:"command,omitempty"`
	Description *string          `json:"description,omitempty"`
	Duration    any              `json:"duration,omitempty"` // int, or a template string set in the app
	Unit        *string          `json:"unit,omitempty"`
	Permissions []permissionJSON `json:"permissions,omitempty"`
}

type permissionJSON struct {
	Type      string            `json:"type"`
	Name      *string           `json:"name,omitempty"`
	Connector *string           `json:"connector,omitempty"`
	Tools     []string          `json:"tools,omitempty"`
	Scopes    []string          `json:"scopes,omitempty"`
	Domain    *string           `json:"domain,omitempty"`
	Method    *string           `json:"method,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Reason    *string           `json:"reason,omitempty"`
}

// which fields each `type` takes, beyond `type` itself and the always-required ones
type variantFields struct {
	required []string
	optional []string
}

var (
	triggerVariants = map[string]variantFields{
		"MANUAL":         {},
		"WEBHOOK":        {},
		"SCHEDULED":      {required: []string{"cron", "timezone"}},
		"RECORD_CREATED": {required: []string{"object_type"}},
		"RECORD_UPDATED": {required: []string{"object_type"}, optional: []string{"watched_fields", "watched_relationships"}},
		"SEQUENCE_REPLY": {},
	}
	stepVariants = map[string]variantFields{
		"AGENT": {required: []string{"prompt"}, optional: []string{"permissions"}},
		"CODE":  {required: []string{"command"}, optional: []string{"description", "permissions"}},
		"SLEEP": {required: []string{"duration", "unit"}},
	}
	permissionVariants = map[string]variantFields{
		"TOOL":    {required: []string{"name"}},
		"MCP":     {required: []string{"connector", "tools"}},
		"API":     {required: []string{"scopes"}},
		"NETWORK": {required: []string{"domain"}, optional: []string{"method", "headers"}},
	}
	waitUnits   = []string{"MILLISECOND", "SECOND", "MINUTE", "HOUR", "DAY"}
	httpMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
)

func newAutomationResource() resource.Resource {
	return &automationResource{}
}

func (r *automationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_automation"
}

func (r *automationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *automationResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = idIdentitySchema
}

func (r *automationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	nonEmpty := []validator.String{stringvalidator.LengthAtLeast(1)}
	// the API refuses "" and turns a whitespace-only value into null, which terraform would see as a changed value
	notBlankString := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, Description: description, Validators: []validator.String{notBlank{}}}
	}
	// the API trims these, which terraform would see as a changed value
	trimmedString := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, Description: description, Validators: []validator.String{stringvalidator.LengthAtLeast(1), noSurroundingSpace{}}}
	}
	optionalString := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, Description: description, Validators: nonEmpty}
	}
	omitInsteadOfEmpty := "Omit it instead of setting it to an empty list."

	resp.Schema = schema.Schema{
		Description: "An automation. Needs an API key whose user is a workspace owner or admin, with the `automations:*` scopes. " +
			"Inputs, skills and files set in the app aren't managed here; changing `triggers` or `steps` replaces them whole.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Automation ID, starting with `aut_`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name":        schema.StringAttribute{Required: true, Description: "Display name.", Validators: nonEmpty},
			"description": notBlankString("What the automation is meant to accomplish."),
			"model": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "Model the agent steps run on. Unset, the API picks `auto` on creation and the current model is kept afterwards. " +
					"Workspaces that can't choose models may only use `auto` or `auto_high`.",
				Validators:    nonEmpty,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"run_as": schema.SingleNestedAttribute{
				Optional: true,
				Computed: true,
				Description: "Who the automation acts as. Unset, the API runs it as `WORKSPACE` on creation and the current setting is kept afterwards. " +
					"Admins may name only themselves, a member, or `WORKSPACE`; only an owner may name another admin or an owner.",
				PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
				Attributes: map[string]schema.Attribute{
					"type": schema.StringAttribute{
						Required:    true,
						Description: "`WORKSPACE` (no acting member) or `MEMBER`. Reads back as `FROM_INPUT` when set that way in the app.",
						Validators:  []validator.String{stringvalidator.OneOf("WORKSPACE", "MEMBER")},
					},
					"member_id": schema.StringAttribute{
						Optional:    true,
						Description: "Member to run as, when `type` is `MEMBER`: a `mem_` id, such as `data.lightfield_member.<name>.id`.",
						Validators:  []validator.String{prefixedID{prefix: "mem_", hint: "Use a member's id, such as data.lightfield_member.<name>.id."}},
					},
				},
			},
			"paused": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				Description: "Whether the automation is paused: it keeps its triggers but starts no runs. " +
					"The API creates automations live, so a new automation with `paused = true` is live for a moment before it's paused.",
			},
			"webhook_url": schema.StringAttribute{
				Computed: true,
				// anyone holding the URL can start a run
				Sensitive:   true,
				Description: "URL that starts a run on a POST, when a trigger is `WEBHOOK`. Sensitive: anyone who has it can start a run.",
			},
			"triggers": schema.ListNestedAttribute{
				Required:    true,
				Description: "What starts a run, with at most one `WEBHOOK`. Use `{ type = \"MANUAL\" }` for one that only runs when started by hand.",
				Validators:  []validator.List{listvalidator.SizeAtLeast(1)},
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"type": schema.StringAttribute{
						Required: true,
						Description: "`MANUAL` (started by hand), `WEBHOOK` (a POST to `webhook_url`), `SCHEDULED` (on `cron`), " +
							"`RECORD_CREATED` / `RECORD_UPDATED` (a record of `object_type`), or `SEQUENCE_REPLY` (a reply to a sequence; needs sequences enabled).",
						Validators: []validator.String{stringvalidator.OneOf(slices.Sorted(maps.Keys(triggerVariants))...)},
					},
					"cron":     trimmedString("`SCHEDULED`: 5-field cron expression, for example `0 9 * * 1-5`. Runs at most hourly."),
					"timezone": trimmedString("`SCHEDULED`: timezone the cron is evaluated in: `UTC` or an `Area/Location` zone, such as `America/New_York`."),
					"object_type": schema.StringAttribute{
						Optional: true,
						Description: "`RECORD_CREATED` / `RECORD_UPDATED`: `$account`, `$contact`, `$opportunity`, `$meeting`, `$task`, `$note` (`$email` for `RECORD_CREATED` only), or a custom object slug. " +
							"Without the `$`, a name such as `account` means a custom object with that slug.",
						Validators: []validator.String{triggerObjectType{}},
					},
					"watched_fields": schema.SetAttribute{
						Optional:    true,
						ElementType: types.StringType,
						Description: "`RECORD_UPDATED`: field keys whose changes start a run (`$name` for a built-in field, a custom field's key). " +
							"With neither `watched_fields` nor `watched_relationships`, any change starts a run. " + omitInsteadOfEmpty,
						Validators: []validator.Set{
							setvalidator.SizeAtLeast(1),
							setvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1), noSurroundingSpace{}, notAttributeDefinitionID{}),
						},
					},
					"watched_relationships": schema.SetNestedAttribute{
						Optional:    true,
						Description: "`RECORD_UPDATED`: relationships whose additions or removals start a run. " + omitInsteadOfEmpty,
						Validators:  []validator.Set{setvalidator.SizeAtLeast(1)},
						NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
							"key": schema.StringAttribute{
								Required: true,
								Description: "Relationship key, such as `$contact` or a custom relationship's key (`lightfield_relationship_definition.<name>.key`). " +
									"Built-in keys are the ones the object type's definitions list.",
								Validators: []validator.String{stringvalidator.LengthAtLeast(1), noSurroundingSpace{}, notDefinitionID{prefix: "rd_", noun: "relationship"}},
							},
							"direction": schema.StringAttribute{
								Optional: true,
								Computed: true,
								Description: "Which end of the relationship the watched record is on: `SOURCE` or `DESTINATION`. " +
									"Required for a relationship between two records of the same type; otherwise the API works it out.",
								Validators: []validator.String{stringvalidator.OneOf("SOURCE", "DESTINATION")},
							},
						}},
					},
				}},
			},
			"steps": schema.ListNestedAttribute{
				Required:    true,
				Description: "What a run does, in order.",
				Validators:  []validator.List{listvalidator.SizeAtLeast(1)},
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"type": schema.StringAttribute{
						Required:    true,
						Description: "`AGENT` (an agent follows `prompt`), `CODE` (runs `command`), or `SLEEP` (waits `duration`).",
						Validators:  []validator.String{stringvalidator.OneOf(slices.Sorted(maps.Keys(stepVariants))...)},
					},
					"name":        schema.StringAttribute{Required: true, Description: "Display name of the step.", Validators: nonEmpty},
					"prompt":      optionalString("`AGENT`: instructions the agent follows."),
					"command":     optionalString("`CODE`: bash command the step runs as written."),
					"description": optionalString("`CODE`: what the command does. Doesn't change what runs."),
					// a number so 1.5 gets a readable error; an int64 attribute fails it inside the framework
					"duration": schema.NumberAttribute{
						Optional:    true,
						Description: "`SLEEP`: how long to wait before the next step, a whole number of `unit`, at most one year. Two `SLEEP` steps can't be consecutive.",
						Validators:  []validator.Number{wholeNumber{}, positiveNumber{}},
					},
					"unit": schema.StringAttribute{
						Optional:    true,
						Description: "`SLEEP`: unit of `duration`. " + oneOfText(waitUnits),
						Validators:  []validator.String{stringvalidator.OneOf(waitUnits...)},
					},
					"permissions": schema.ListNestedAttribute{
						Optional:    true,
						Description: "`AGENT` / `CODE`: what the step may use. `CODE` steps take only `API` and `NETWORK`. " + omitInsteadOfEmpty,
						Validators:  []validator.List{listvalidator.SizeAtLeast(1)},
						NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
							"type": schema.StringAttribute{
								Required:    true,
								Description: "`TOOL` (an app tool), `MCP` (a connector's tools), `API` (Lightfield API scopes), or `NETWORK` (HTTP calls to a domain).",
								Validators:  []validator.String{stringvalidator.OneOf(slices.Sorted(maps.Keys(permissionVariants))...)},
							},
							"name":      optionalString("`TOOL`: tool name as shown in the app, for example `web_search`. Tools that write records or send email, and `run_code`, can't be granted here."),
							"connector": optionalString("`MCP`: connector the tools are on."),
							"tools": schema.ListAttribute{
								Optional:    true,
								ElementType: types.StringType,
								Description: "`MCP`: connector tools the step may call.",
								Validators:  []validator.List{listvalidator.SizeAtLeast(1), listvalidator.ValueStringsAre(nonEmpty...)},
							},
							"scopes": schema.ListAttribute{
								Optional:    true,
								ElementType: types.StringType,
								Description: "`API`: Lightfield API scopes, for example `contacts:read`. The provider's API key must hold each one.",
								Validators:  []validator.List{listvalidator.SizeAtLeast(1)},
							},
							"domain": optionalString("`NETWORK`: domain the step may call, optionally followed by a path glob."),
							"method": schema.StringAttribute{
								Optional:    true,
								Description: "`NETWORK`: restricts the permission to one HTTP method. " + oneOfText(httpMethods),
								Validators:  []validator.String{stringvalidator.OneOf(httpMethods...)},
							},
							"headers": schema.MapAttribute{
								Optional:    true,
								ElementType: types.StringType,
								// not sensitive: generated config writes sensitive values as null, so adopting an automation would delete its headers
								Description: "`NETWORK`: headers added to every request this permission allows. Stored, returned and shown in plans as written, " +
									"so for a secret, reference a workspace secret, written `$${WORKSPACE.NAME}` in Terraform, never the value itself. " +
									"Within one `CODE` step, every permission for the same host must carry the same headers. Omit it instead of setting it to an empty map.",
								Validators: []validator.Map{mapvalidator.SizeAtLeast(1)},
							},
							"reason": notBlankString("Why the step needs this permission. Shown to whoever reviews the automation's runs."),
						}},
					},
				}},
			},
		},
	}
}

// the API takes ids but returns field keys, which terraform sees as a changed value
type notAttributeDefinitionID struct{}

func (notAttributeDefinitionID) Description(context.Context) string {
	return "must be a field key, not an attribute definition id"
}
func (v notAttributeDefinitionID) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (notAttributeDefinitionID) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if value := req.ConfigValue.ValueString(); strings.HasPrefix(value, "ad_") || bareUUID.MatchString(value) {
		resp.Diagnostics.AddAttributeError(req.Path, "Attribute definition id instead of a field key",
			fmt.Sprintf("Use the field's key (its slug, or $name for a built-in field) instead of %q.", value))
	}
}

// same idea for relationships, which the API refuses with a message that doesn't mention keys
type notDefinitionID struct{ prefix, noun string }

func (v notDefinitionID) Description(context.Context) string {
	return "must be a " + v.noun + " key, not an id"
}
func (v notDefinitionID) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }
func (v notDefinitionID) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if value := req.ConfigValue.ValueString(); strings.HasPrefix(value, v.prefix) || bareUUID.MatchString(value) {
		resp.Diagnostics.AddAttributeError(req.Path, "Id instead of a "+v.noun+" key", fmt.Sprintf("Use the %s's key instead of %q.", v.noun, value))
	}
}

var bareUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var builtInTriggerObjectTypes = []string{"$account", "$contact", "$opportunity", "$meeting", "$task", "$note", "$email"}

// The API also takes ids and prefixed forms and returns the slug, which terraform sees as
// a changed value, and answers an unrecognised built-in name with its whole request schema.
type triggerObjectType struct{}

func (triggerObjectType) Description(context.Context) string {
	return "must be a built-in record type starting with $, or a custom object slug"
}
func (v triggerObjectType) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }
func (triggerObjectType) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	switch {
	case slices.Contains(builtInTriggerObjectTypes, value):
	case slices.Contains(builtInTriggerObjectTypes, "$"+value):
		warnBareBuiltIn(req.Path, value, &resp.Diagnostics)
	case bareUUID.MatchString(value) || !customObjectSlug.MatchString(value):
		resp.Diagnostics.AddAttributeError(req.Path, "Not a record type",
			fmt.Sprintf("%q isn't one of %s, or a custom object's slug (lightfield_object_definition.<name>.slug). Ids and prefixed forms aren't accepted.", value, strings.Join(builtInTriggerObjectTypes, ", ")))
	}
}

type prefixedID struct{ prefix, hint string }

func (v prefixedID) Description(context.Context) string { return "must start with " + v.prefix }
func (v prefixedID) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (v prefixedID) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if value := req.ConfigValue.ValueString(); !strings.HasPrefix(value, v.prefix) || len(value) == len(v.prefix) {
		resp.Diagnostics.AddAttributeError(req.Path, "Not a "+v.prefix+" id", fmt.Sprintf("%q isn't a %s id. %s", value, v.prefix, v.hint))
	}
}

type positiveNumber struct{}

func (positiveNumber) Description(context.Context) string         { return "must be at least 1" }
func (positiveNumber) MarkdownDescription(context.Context) string { return "must be at least 1" }
func (positiveNumber) ValidateNumber(_ context.Context, req validator.NumberRequest, resp *validator.NumberResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if req.ConfigValue.ValueBigFloat().Cmp(big.NewFloat(1)) < 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Too small", "Must be at least 1.")
	}
}

func (r *automationResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config automationModel
	// an unknown list (built from another resource's output) can't be checked yet
	if diags := req.Config.Get(ctx, &config); diags.HasError() {
		return
	}

	if runAs := config.RunAs; !runAs.IsNull() && !runAs.IsUnknown() {
		runAsType, memberID := runAs.Attributes()["type"], runAs.Attributes()["member_id"]
		memberPath := path.Root("run_as").AtName("member_id")
		if runAsType.Equal(types.StringValue("MEMBER")) && memberID.IsNull() {
			resp.Diagnostics.AddAttributeError(memberPath, "Missing member_id", "member_id is required when run_as.type is MEMBER.")
		}
		if runAsType.Equal(types.StringValue("WORKSPACE")) && !memberID.IsNull() {
			resp.Diagnostics.AddAttributeError(memberPath, "Unexpected member_id", "member_id applies only when run_as.type is MEMBER.")
		}
	}

	for i, trigger := range config.Triggers {
		validateVariant(&resp.Diagnostics, path.Root("triggers").AtListIndex(i), trigger.Type, triggerVariants, map[string]bool{
			"cron":                  !trigger.Cron.IsNull(),
			"timezone":              !trigger.Timezone.IsNull(),
			"object_type":           !trigger.ObjectType.IsNull(),
			"watched_fields":        !trigger.WatchedFields.IsNull(),
			"watched_relationships": trigger.WatchedRelationships != nil,
		})
		if trigger.Type.ValueString() == "RECORD_UPDATED" && trigger.ObjectType.ValueString() == "$email" {
			resp.Diagnostics.AddAttributeError(path.Root("triggers").AtListIndex(i).AtName("object_type"), "$email can't be watched for updates",
				"$email is available for RECORD_CREATED triggers only.")
		}
		if trigger.Type.ValueString() == "WEBHOOK" && slices.ContainsFunc(config.Triggers[:i], func(t triggerModel) bool { return t.Type.Equal(trigger.Type) }) {
			resp.Diagnostics.AddAttributeError(path.Root("triggers").AtListIndex(i).AtName("type"), "More than one WEBHOOK trigger",
				"An automation takes at most one WEBHOOK trigger.")
		}
	}
	for i, step := range config.Steps {
		stepPath := path.Root("steps").AtListIndex(i)
		validateVariant(&resp.Diagnostics, stepPath, step.Type, stepVariants, map[string]bool{
			"prompt":      !step.Prompt.IsNull(),
			"command":     !step.Command.IsNull(),
			"description": !step.Description.IsNull(),
			"duration":    !step.Duration.IsNull(),
			"unit":        !step.Unit.IsNull(),
			"permissions": step.Permissions != nil,
		})
		for j, permission := range step.Permissions {
			permissionPath := stepPath.AtName("permissions").AtListIndex(j)
			validateVariant(&resp.Diagnostics, permissionPath, permission.Type, permissionVariants, map[string]bool{
				"name":      !permission.Name.IsNull(),
				"connector": !permission.Connector.IsNull(),
				"tools":     !permission.Tools.IsNull(),
				"scopes":    !permission.Scopes.IsNull(),
				"domain":    !permission.Domain.IsNull(),
				"method":    !permission.Method.IsNull(),
				"headers":   !permission.Headers.IsNull(),
			})
			if step.Type.ValueString() == "CODE" && (permission.Type.ValueString() == "TOOL" || permission.Type.ValueString() == "MCP") {
				resp.Diagnostics.AddAttributeError(permissionPath.AtName("type"), "Not allowed on a CODE step",
					"CODE steps take only API and NETWORK permissions.")
			}
		}
	}
}

func validateVariant(diags *diag.Diagnostics, at path.Path, variantType types.String, variants map[string]variantFields, set map[string]bool) {
	if variantType.IsNull() || variantType.IsUnknown() {
		return
	}
	variant, ok := variants[variantType.ValueString()]
	if !ok {
		return // OneOf reports it
	}
	for _, field := range variant.required {
		if !set[field] {
			diags.AddAttributeError(at.AtName(field), "Missing "+field, fmt.Sprintf("%s is required when type is %s.", field, variantType.ValueString()))
		}
	}
	for _, field := range slices.Sorted(maps.Keys(set)) {
		if set[field] && !slices.Contains(variant.required, field) && !slices.Contains(variant.optional, field) {
			diags.AddAttributeError(at.AtName(field), "Unexpected "+field, fmt.Sprintf("%s doesn't apply when type is %s.", field, variantType.ValueString()))
		}
	}
}

// One webhook per automation, kept even while paused, so its URL holds once there is one.
func (r *automationResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var triggers []triggerModel
	if diags := req.Plan.GetAttribute(ctx, path.Root("triggers"), &triggers); diags.HasError() {
		return
	}
	if r.dropStaleDirections(ctx, req, triggers) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("triggers"), triggers)...)
	}
	// a type known only at apply may turn out to be WEBHOOK, so leave the URL unknown
	if slices.ContainsFunc(triggers, func(t triggerModel) bool { return t.Type.IsUnknown() }) {
		return
	}
	hasWebhook := slices.ContainsFunc(triggers, func(t triggerModel) bool { return t.Type.ValueString() == "WEBHOOK" })
	if !hasWebhook {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("webhook_url"), types.StringNull())...)
		return
	}
	if req.State.Raw.IsNull() {
		return
	}
	var current types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("webhook_url"), &current)...)
	if !current.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("webhook_url"), current)...)
	}
}

// `direction` is computed when unset, and terraform carries the old one over by matching
// watches on `key`, even once the trigger's object_type has changed and it no longer applies.
func (r *automationResource) dropStaleDirections(ctx context.Context, req resource.ModifyPlanRequest, planned []triggerModel) (changed bool) {
	var config, state []triggerModel
	if req.Config.GetAttribute(ctx, path.Root("triggers"), &config).HasError() || len(config) != len(planned) {
		return false
	}
	if !req.State.Raw.IsNull() {
		req.State.GetAttribute(ctx, path.Root("triggers"), &state)
	}
	for i, trigger := range planned {
		for j, watch := range trigger.WatchedRelationships {
			written := slices.ContainsFunc(config[i].WatchedRelationships, func(w relationshipWatchModel) bool {
				return w.Key.Equal(watch.Key) && !w.Direction.IsNull()
			})
			stillApplies := slices.ContainsFunc(state, func(t triggerModel) bool {
				return t.ObjectType.Equal(trigger.ObjectType) && slices.ContainsFunc(t.WatchedRelationships, func(w relationshipWatchModel) bool {
					return w.Key.Equal(watch.Key) && w.Direction.Equal(watch.Direction)
				})
			})
			if !written && !stillApplies && !watch.Direction.IsUnknown() {
				planned[i].WatchedRelationships[j].Direction = types.StringUnknown()
				changed = true
			}
		}
	}
	return changed
}

var conflictWaits = []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second}

func (r *automationResource) read(ctx context.Context, id string) (automationJSON, error) {
	var automation automationJSON
	raw, err := automationRead(r.client, id).send(ctx, nil)
	if err != nil {
		return automation, err
	}
	return automation, json.Unmarshal(raw, &automation)
}

// The SDK's own retries repeat 409s and 500s that won't change, 20s each, and could repeat a
// create. A 409 on anything but a create means another write to this automation landed mid-request.
func (r *automationResource) write(ctx context.Context, write sdkCall, body any, retryConflicts bool) (automationJSON, error) {
	var automation automationJSON
	for attempt := 0; ; attempt++ {
		raw, err := r.client.postRetryingRateLimits(ctx, write, body)
		if err == nil {
			return automation, json.Unmarshal(raw, &automation)
		}
		if statusOf(err) != http.StatusConflict || !retryConflicts || attempt == len(conflictWaits) {
			return automation, err
		}
		select {
		case <-ctx.Done():
			return automation, ctx.Err()
		case <-time.After(conflictWaits[attempt]):
		}
	}
}

func (r *automationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan automationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := map[string]any{
		"name":     plan.Name.ValueString(),
		"triggers": triggersToJSON(ctx, plan.Triggers),
		"steps":    stepsToJSON(ctx, plan.Steps),
	}
	if isSet(plan.Description) {
		body["description"] = plan.Description.ValueString()
	}
	if isSet(plan.Model) {
		body["model"] = plan.Model.ValueString()
	}
	if !plan.RunAs.IsNull() && !plan.RunAs.IsUnknown() {
		body["runAs"] = runAsToJSON(plan.RunAs)
	}
	created, err := r.write(ctx, automationCreate(r.client), body, false)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create automation", describeAPIError(err).Error())
		return
	}
	if plan.Paused.ValueBool() {
		paused, err := r.write(ctx, automationPause(r.client, created.ID), nil, true)
		if err != nil {
			resp.Diagnostics.AddError("Automation created but not paused",
				"It is live until the next apply, which replaces it with a paused one. "+describeAPIError(err).Error())
		} else {
			created = paused
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, created.model(ctx))...)
	setIDIdentity(ctx, resp.Identity, created.ID, &resp.Diagnostics)
}

func (r *automationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state automationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	automation, err := r.read(ctx, state.ID.ValueString())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read automation", describeAPIError(err).Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, automation.model(ctx))...)
	setIDIdentity(ctx, resp.Identity, automation.ID, &resp.Diagnostics)
}

func (r *automationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state automationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()

	// only what changed: sending `triggers` also drops relationship watches set in the app
	body := map[string]any{}
	if !plan.Name.Equal(state.Name) {
		body["name"] = plan.Name.ValueString()
	}
	if !plan.Description.Equal(state.Description) {
		// null when removed from config, to clear it
		body["description"] = stringPointer(plan.Description)
	}
	if isSet(plan.Model) && !plan.Model.Equal(state.Model) {
		body["model"] = plan.Model.ValueString()
	}
	if !plan.RunAs.IsNull() && !plan.RunAs.IsUnknown() && !plan.RunAs.Equal(state.RunAs) {
		body["runAs"] = runAsToJSON(plan.RunAs)
	}
	if planned := triggersToJSON(ctx, plan.Triggers); !sameJSON(planned, triggersToJSON(ctx, state.Triggers)) {
		body["triggers"] = planned
	}
	if planned := stepsToJSON(ctx, plan.Steps); !sameJSON(planned, stepsToJSON(ctx, state.Steps)) {
		body["steps"] = planned
	}

	// pause before a new version goes live, resume only after it has
	type call struct {
		write   sdkCall
		summary string
		body    any
	}
	var calls []call
	pausing := plan.Paused.ValueBool() && !state.Paused.ValueBool()
	resuming := !plan.Paused.ValueBool() && state.Paused.ValueBool()
	if pausing {
		calls = append(calls, call{automationPause(r.client, id), "Unable to pause automation", nil})
	}
	if len(body) > 0 {
		calls = append(calls, call{automationUpdate(r.client, id), "Unable to update automation", body})
	}
	if resuming {
		calls = append(calls, call{automationResume(r.client, id), "Unable to resume automation", nil})
	}

	var latest *automationJSON
	for _, c := range calls {
		automation, err := r.write(ctx, c.write, c.body, true)
		if err != nil {
			resp.Diagnostics.AddError(c.summary, describeAPIError(err).Error())
			break
		}
		latest = &automation
	}
	if latest == nil && !resp.Diagnostics.HasError() {
		automation, err := r.read(ctx, id)
		if err != nil {
			resp.Diagnostics.AddError("Unable to read automation", describeAPIError(err).Error())
			return
		}
		latest = &automation
	}
	// after a partial failure this records the steps that did go through
	if latest != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, latest.model(ctx))...)
		setIDIdentity(ctx, resp.Identity, latest.ID, &resp.Diagnostics)
	}
}

func (r *automationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state automationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, err := automationDelete(r.client, state.ID.ValueString()).send(ctx, nil)
	if err != nil && !isNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete automation", describeAPIError(err).Error())
	}
}

func (r *automationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id := importedID(ctx, req, &resp.Diagnostics)
	if id == "" {
		resp.Diagnostics.AddError("Invalid import ID", "Expected an automation id, for example `aut_...`.")
		return
	}
	automation, err := r.read(ctx, id)
	if isNotFound(err) {
		resp.Diagnostics.AddError("Nothing to import", fmt.Sprintf("There is no automation with the id %q.", id))
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read automation", describeAPIError(err).Error())
		return
	}
	// the API also answers to the id without its prefix
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), automation.ID)...)
	setIDIdentity(ctx, resp.Identity, automation.ID, &resp.Diagnostics)
}

func isSet(value types.String) bool {
	return !value.IsNull() && !value.IsUnknown()
}

func ptrString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func stringPointer(value types.String) *string {
	if value.IsNull() || value.IsUnknown() {
		return nil
	}
	s := value.ValueString()
	return &s
}

func stringsOf(ctx context.Context, value interface {
	IsNull() bool
	IsUnknown() bool
	ElementsAs(context.Context, any, bool) diag.Diagnostics
}) []string {
	if value.IsNull() || value.IsUnknown() {
		return nil
	}
	var values []string
	value.ElementsAs(ctx, &values, false)
	return values
}

func sameJSON(a, b any) bool {
	encodedA, errA := json.Marshal(a)
	encodedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(encodedA) == string(encodedB)
}

func runAsToJSON(runAs types.Object) runAsJSON {
	attributes := runAs.Attributes()
	runAsType, _ := attributes["type"].(types.String)
	memberID, _ := attributes["member_id"].(types.String)
	return runAsJSON{Type: runAsType.ValueString(), MemberID: stringPointer(memberID)}
}

func triggersToJSON(ctx context.Context, triggers []triggerModel) []triggerJSON {
	result := make([]triggerJSON, len(triggers))
	for i, t := range triggers {
		trigger := triggerJSON{Type: t.Type.ValueString(), ObjectType: stringPointer(t.ObjectType)}
		if isSet(t.Cron) || isSet(t.Timezone) {
			trigger.Schedule = &scheduleJSON{Cron: t.Cron.ValueString(), Timezone: t.Timezone.ValueString()}
		}
		trigger.WatchedFields = stringsOf(ctx, t.WatchedFields)
		slices.Sort(trigger.WatchedFields)
		for _, w := range t.WatchedRelationships {
			trigger.WatchedRelationships = append(trigger.WatchedRelationships, relationshipWatchJSON{Key: w.Key.ValueString(), Direction: stringPointer(w.Direction)})
		}
		slices.SortFunc(trigger.WatchedRelationships, func(a, b relationshipWatchJSON) int {
			return strings.Compare(a.Key+"/"+ptrString(a.Direction), b.Key+"/"+ptrString(b.Direction))
		})
		result[i] = trigger
	}
	return result
}

func stepsToJSON(ctx context.Context, steps []stepModel) []stepJSON {
	result := make([]stepJSON, len(steps))
	for i, s := range steps {
		step := stepJSON{
			Type:        s.Type.ValueString(),
			Name:        s.Name.ValueString(),
			Prompt:      stringPointer(s.Prompt),
			Command:     stringPointer(s.Command),
			Description: stringPointer(s.Description),
			Unit:        stringPointer(s.Unit),
		}
		if !s.Duration.IsNull() && !s.Duration.IsUnknown() {
			step.Duration, _ = s.Duration.ValueBigFloat().Int64()
		}
		for _, p := range s.Permissions {
			permission := permissionJSON{
				Type:      p.Type.ValueString(),
				Name:      stringPointer(p.Name),
				Connector: stringPointer(p.Connector),
				Tools:     stringsOf(ctx, p.Tools),
				Scopes:    stringsOf(ctx, p.Scopes),
				Domain:    stringPointer(p.Domain),
				Method:    stringPointer(p.Method),
				Reason:    stringPointer(p.Reason),
			}
			if !p.Headers.IsNull() && !p.Headers.IsUnknown() {
				p.Headers.ElementsAs(ctx, &permission.Headers, false)
			}
			step.Permissions = append(step.Permissions, permission)
		}
		result[i] = step
	}
	return result
}

func (a automationJSON) model(ctx context.Context) automationModel {
	runAs, _ := types.ObjectValue(runAsAttributeTypes, map[string]attr.Value{
		"type":      types.StringValue(a.RunAs.Type),
		"member_id": types.StringPointerValue(a.RunAs.MemberID),
	})
	model := automationModel{
		ID:          types.StringValue(a.ID),
		Name:        types.StringValue(a.Name),
		Description: types.StringPointerValue(a.Description),
		Model:       types.StringValue(a.Model),
		RunAs:       runAs,
		Paused:      types.BoolValue(a.Status == "PAUSED"),
		WebhookURL:  types.StringNull(),
		Triggers:    make([]triggerModel, len(a.Triggers)),
		Steps:       make([]stepModel, len(a.Steps)),
	}
	for i, t := range a.Triggers {
		trigger := triggerModel{
			Type:          types.StringValue(t.Type),
			Cron:          types.StringNull(),
			Timezone:      types.StringNull(),
			ObjectType:    types.StringPointerValue(t.ObjectType),
			WatchedFields: types.SetNull(types.StringType),
		}
		if t.Schedule != nil {
			trigger.Cron, trigger.Timezone = types.StringValue(t.Schedule.Cron), types.StringValue(t.Schedule.Timezone)
		}
		// returned as [] when omitted
		if len(t.WatchedFields) > 0 {
			trigger.WatchedFields, _ = types.SetValueFrom(ctx, types.StringType, t.WatchedFields)
		}
		for _, w := range t.WatchedRelationships {
			trigger.WatchedRelationships = append(trigger.WatchedRelationships, relationshipWatchModel{
				Key:       types.StringValue(w.Key),
				Direction: types.StringPointerValue(w.Direction),
			})
		}
		if t.Type == "WEBHOOK" && t.URL != nil && model.WebhookURL.IsNull() {
			model.WebhookURL = types.StringValue(*t.URL)
		}
		model.Triggers[i] = trigger
	}
	for i, s := range a.Steps {
		step := stepModel{
			Type:        types.StringValue(s.Type),
			Name:        types.StringValue(s.Name),
			Prompt:      types.StringPointerValue(s.Prompt),
			Command:     types.StringPointerValue(s.Command),
			Description: types.StringPointerValue(s.Description),
			Duration:    durationValue(s.Duration),
			Unit:        types.StringPointerValue(s.Unit),
		}
		// AGENT and CODE steps come back with [] when they have none
		for _, p := range s.Permissions {
			permission := permissionModel{
				Type:      types.StringValue(p.Type),
				Name:      types.StringPointerValue(p.Name),
				Connector: types.StringPointerValue(p.Connector),
				Tools:     types.ListNull(types.StringType),
				Scopes:    types.ListNull(types.StringType),
				Domain:    types.StringPointerValue(p.Domain),
				Method:    types.StringPointerValue(p.Method),
				Headers:   types.MapNull(types.StringType),
				Reason:    types.StringPointerValue(p.Reason),
			}
			if p.Tools != nil {
				permission.Tools, _ = types.ListValueFrom(ctx, types.StringType, p.Tools)
			}
			if p.Scopes != nil {
				permission.Scopes, _ = types.ListValueFrom(ctx, types.StringType, p.Scopes)
			}
			if p.Headers != nil {
				permission.Headers, _ = types.MapValueFrom(ctx, types.StringType, p.Headers)
			}
			step.Permissions = append(step.Permissions, permission)
		}
		model.Steps[i] = step
	}
	return model
}

// a template duration set in the app reads as null, which the configured number then overwrites
func durationValue(duration any) types.Number {
	switch d := duration.(type) {
	case float64:
		return types.NumberValue(big.NewFloat(d))
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(d), 10, 64); err == nil {
			return types.NumberValue(new(big.Float).SetInt64(n))
		}
	}
	return types.NumberNull()
}
