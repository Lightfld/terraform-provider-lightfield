package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	lightfield "github.com/Lightfld/lightfield-go"
	"github.com/Lightfld/lightfield-go/option"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.ResourceWithConfigure      = (*configLockResource)(nil)
	_ resource.ResourceWithImportState    = (*configLockResource)(nil)
	_ resource.ResourceWithIdentity       = (*configLockResource)(nil)
	_ resource.ResourceWithValidateConfig = (*configLockResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*configLockResource)(nil)
)

// The areas whose writes the workspace config lock guards. The policy also stores
// overrides for other areas, but nothing enforces them yet.
var configLockAreas = []string{"dataModel", "automations"}

var (
	configLockStatuses = []string{"ALLOWED", "BLOCKED"}
	// MEMBER is refused wherever it would apply: nothing may open past owners and admins.
	configLockRoles    = []string{"OWNER", "ADMIN"}
	configLockChannels = []string{"web", "slack", "imessage", "telegram", "automation", "mcp"}
)

const configLockAreaDescription = "`dataModel` (object types, fields, relationships, pipelines and validation rules) or `automations`."

func workspacePolicyRead(client *apiClient) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.WorkspacePolicy.Get(ctx, opts...))
	}
}

func workspacePolicyUpdate(client *apiClient) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.WorkspacePolicy.Update(ctx, lightfield.WorkspacePolicyUpdateParams{}, opts...))
	}
}

type configLockRoleJSON struct {
	Limit string `json:"limit"`
}

type configLockAccessJSON struct {
	Status string              `json:"status,omitempty"`
	Role   *configLockRoleJSON `json:"role,omitempty"`
}

type configLockAgentJSON struct {
	Status   string                          `json:"status,omitempty"`
	Role     *configLockRoleJSON             `json:"role,omitempty"`
	Channels map[string]configLockAccessJSON `json:"channels,omitempty"`
}

// An area's `edit`: who may change it, restating only what differs from the root `edit`.
type configLockEditJSON struct {
	UI    *configLockAccessJSON `json:"ui,omitempty"`
	Agent *configLockAgentJSON  `json:"agent,omitempty"`
	API   *configLockAccessJSON `json:"api,omitempty"`
}

type configLockAreaJSON struct {
	Edit *configLockEditJSON `json:"edit,omitempty"`
}

// The area's override, or nil when the area follows the root `edit`.
func readConfigLockArea(ctx context.Context, client *apiClient, area string) (*configLockAreaJSON, error) {
	raw, err := workspacePolicyRead(client).send(ctx, nil)
	if err != nil {
		return nil, err
	}
	var policy struct {
		Config struct {
			Areas map[string]json.RawMessage `json:"areas"`
		} `json:"config"`
	}
	if err := json.Unmarshal(raw, &policy); err != nil {
		return nil, fmt.Errorf("unexpected workspace policies response: %w", err)
	}
	stored, ok := policy.Config.Areas[area]
	if !ok || string(stored) == "null" {
		return nil, nil
	}
	var override configLockAreaJSON
	if err := json.Unmarshal(stored, &override); err != nil {
		return nil, fmt.Errorf("unexpected %s policy: %w", area, err)
	}
	return &override, nil
}

// Sends only config.areas.<area>: the API keeps the root edit and every other area as
// they are, and replaces the sent area whole. nil removes the override.
func writeConfigLockArea(ctx context.Context, client *apiClient, area string, override *configLockAreaJSON) error {
	var value any
	if override != nil {
		value = override
	}
	body := map[string]any{"config": map[string]any{"areas": map[string]any{area: value}}}
	_, err := workspacePolicyUpdate(client).send(ctx, body)
	return err
}

// The policy endpoints answer 404 while workspace policies are off for the workspace.
func describeConfigLockError(err error) string {
	if isNotFound(err) {
		return "The workspace policies endpoint answered 404: workspace policies aren't available to this workspace yet."
	}
	return describeAPIError(err).Error()
}

type configLockResource struct {
	client *apiClient
}

type configLockAccessModel struct {
	Status types.String `tfsdk:"status"`
	Role   types.String `tfsdk:"role"`
}

type configLockAgentModel struct {
	Status   types.String                     `tfsdk:"status"`
	Role     types.String                     `tfsdk:"role"`
	Channels map[string]configLockAccessModel `tfsdk:"channels"`
}

type configLockResourceModel struct {
	ID    types.String           `tfsdk:"id"`
	Area  types.String           `tfsdk:"area"`
	UI    *configLockAccessModel `tfsdk:"ui"`
	Agent *configLockAgentModel  `tfsdk:"agent"`
	API   *configLockAccessModel `tfsdk:"api"`
}

type configLockIdentity struct {
	Area types.String `tfsdk:"area"`
}

func roleToJSON(role types.String) *configLockRoleJSON {
	if role.IsNull() || role.IsUnknown() {
		return nil
	}
	return &configLockRoleJSON{Limit: role.ValueString()}
}

func roleFromJSON(role *configLockRoleJSON) types.String {
	if role == nil {
		return types.StringNull()
	}
	return types.StringValue(role.Limit)
}

func statusFromJSON(status string) types.String {
	if status == "" {
		return types.StringNull()
	}
	return types.StringValue(status)
}

func (m *configLockAccessModel) toJSON() *configLockAccessJSON {
	if m == nil {
		return nil
	}
	return &configLockAccessJSON{Status: m.Status.ValueString(), Role: roleToJSON(m.Role)}
}

func accessFromJSON(access *configLockAccessJSON) *configLockAccessModel {
	if access == nil {
		return nil
	}
	return &configLockAccessModel{Status: statusFromJSON(access.Status), Role: roleFromJSON(access.Role)}
}

func (m configLockResourceModel) toJSON() *configLockAreaJSON {
	edit := &configLockEditJSON{UI: m.UI.toJSON(), API: m.API.toJSON()}
	if m.Agent != nil {
		edit.Agent = &configLockAgentJSON{Status: m.Agent.Status.ValueString(), Role: roleToJSON(m.Agent.Role)}
		if len(m.Agent.Channels) > 0 {
			edit.Agent.Channels = map[string]configLockAccessJSON{}
			for name, channel := range m.Agent.Channels {
				edit.Agent.Channels[name] = *channel.toJSON()
			}
		}
	}
	return &configLockAreaJSON{Edit: edit}
}

func configLockModelFromJSON(area string, override *configLockAreaJSON) configLockResourceModel {
	model := configLockResourceModel{ID: types.StringValue(area), Area: types.StringValue(area)}
	if override == nil || override.Edit == nil {
		return model
	}
	edit := override.Edit
	model.UI = accessFromJSON(edit.UI)
	model.API = accessFromJSON(edit.API)
	if edit.Agent != nil {
		model.Agent = &configLockAgentModel{Status: statusFromJSON(edit.Agent.Status), Role: roleFromJSON(edit.Agent.Role)}
		if len(edit.Agent.Channels) > 0 {
			model.Agent.Channels = map[string]configLockAccessModel{}
			for name, channel := range edit.Agent.Channels {
				model.Agent.Channels[name] = *accessFromJSON(&channel)
			}
		}
	}
	return model
}

func newConfigLockResource() resource.Resource {
	return &configLockResource{}
}

func (r *configLockResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_config_lock"
}

func (r *configLockResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *configLockResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = identityschema.Schema{
		Attributes: map[string]identityschema.Attribute{
			"area": identityschema.StringAttribute{
				RequiredForImport: true,
				Description:       configLockAreaDescription,
			},
		},
	}
}

const (
	statusDescription = "`ALLOWED` lets this access change the area; `BLOCKED` refuses it."
	roleDescription   = "Minimum workspace role: `OWNER` (owners) or `ADMIN` (owners and admins). Required when `status` is `ALLOWED`, and not accepted when it is `BLOCKED`."
)

func accessAttributes(statusRequired bool, statusText string) map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"status": schema.StringAttribute{
			Required:    statusRequired,
			Optional:    !statusRequired,
			Description: statusText,
			Validators:  []validator.String{stringvalidator.OneOf(configLockStatuses...)},
		},
		"role": schema.StringAttribute{
			Optional:    true,
			Description: roleDescription,
			Validators:  []validator.String{stringvalidator.OneOf(configLockRoles...)},
		},
	}
}

func (r *configLockResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Who may change one area of workspace configuration, in the app, through Lightfield agents and over the API: " +
			"the area's override in the workspace config lock (workspace policies). Requires an owner or admin API key with `config:read` and `config:update`. " +
			"It manages only this area's override; the workspace-wide access and other areas are left as they are. " +
			"An access left out follows the workspace-wide access. Destroying it removes the override, so the area follows the workspace-wide access again.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "The area.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"area": schema.StringAttribute{
				Required:      true,
				Description:   configLockAreaDescription + " Changing it replaces the resource, which removes the old area's override.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.OneOf(configLockAreas...)},
			},
			"ui": schema.SingleNestedAttribute{
				Optional: true,
				Description: "Members changing the area in the Lightfield app. `BLOCKED` refuses every member, owners included; an owner can still change the lock itself in the app. " +
					"Leave out to follow the workspace-wide app access.",
				Attributes: accessAttributes(true, statusDescription),
			},
			"agent": schema.SingleNestedAttribute{
				Optional: true,
				Description: "Lightfield agents, automations and outside AI tools over MCP. Limits use the workspace role of the member they act for; " +
					"a run without a member passes only when there is no role limit. Leave out to follow the workspace-wide agent access.",
				Attributes: func() map[string]schema.Attribute {
					attributes := accessAttributes(false, statusDescription+" Leave out to follow the workspace-wide agent access; a `role` alone then only narrows it.")
					attributes["channels"] = schema.MapNestedAttribute{
						Optional: true,
						Description: "Exceptions by channel, keyed by `" + strings.Join(configLockChannels, "`, `") + "`. " +
							"A channel that sets `status` uses its own `role` instead of the agent's. The API replaces the area's channels as a whole, so channels set in the app and left out here are removed.",
						NestedObject: schema.NestedAttributeObject{
							Attributes: accessAttributes(false, statusDescription+" Leave out to follow the agent's `status`; a `role` alone then only narrows it."),
						},
						Validators: []validator.Map{
							mapvalidator.KeysAre(stringvalidator.OneOf(configLockChannels...)),
							mapvalidator.SizeAtLeast(1),
						},
					}
					return attributes
				}(),
			},
			"api": schema.SingleNestedAttribute{
				Optional: true,
				Description: "API keys, including this provider and the SDKs. User keys use their member's current role. Workspace keys use their creator's current role, capped at creation; " +
					"a key created before the cap can't pass a role limit. Leave out to follow the workspace-wide API access.",
				Attributes: accessAttributes(true, statusDescription),
			},
		},
	}
}

// The API's rules for one access, checked before it refuses them with a 400.
func validateAccess(at path.Path, access configLockAccessModel, diags *diag.Diagnostics) {
	if access.Status.IsUnknown() || access.Role.IsUnknown() {
		return
	}
	switch status := access.Status.ValueString(); {
	case status == "ALLOWED" && access.Role.IsNull():
		diags.AddAttributeError(at.AtName("role"), "Missing role",
			"An ALLOWED access needs its own role, OWNER or ADMIN: without one it would admit every member, which the API refuses.")
	case status == "BLOCKED" && !access.Role.IsNull():
		diags.AddAttributeError(at.AtName("role"), "Role on a blocked access", "A BLOCKED access takes no role.")
	case access.Status.IsNull() && access.Role.IsNull():
		diags.AddAttributeError(at, "Empty access", "Set status, role or both, or leave this access out.")
	}
}

func (r *configLockResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var model configLockResourceModel
	// fails while a nested access isn't known yet; the API checks those
	if req.Config.Get(ctx, &model).HasError() {
		return
	}
	if model.UI == nil && model.Agent == nil && model.API == nil {
		resp.Diagnostics.AddError("Nothing to lock", "Set at least one of ui, agent and api. To follow the workspace-wide access everywhere, remove the resource.")
		return
	}
	if model.UI != nil {
		validateAccess(path.Root("ui"), *model.UI, &resp.Diagnostics)
	}
	if model.API != nil {
		validateAccess(path.Root("api"), *model.API, &resp.Diagnostics)
	}
	if model.Agent != nil {
		agent := configLockAccessModel{Status: model.Agent.Status, Role: model.Agent.Role}
		if !agent.Status.IsNull() || !agent.Role.IsNull() || len(model.Agent.Channels) == 0 {
			validateAccess(path.Root("agent"), agent, &resp.Diagnostics)
		}
		for _, name := range slices.Sorted(maps.Keys(model.Agent.Channels)) {
			validateAccess(path.Root("agent").AtName("channels").AtMapKey(name), model.Agent.Channels[name], &resp.Diagnostics)
		}
	}
}

func (r *configLockResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	destroying, creating := req.Plan.Raw.IsNull(), req.State.Raw.IsNull()
	var priorArea, plannedArea types.String
	if !creating {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("area"), &priorArea)...)
	}
	if !destroying {
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("area"), &plannedArea)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if !creating && (destroying || !plannedArea.Equal(priorArea)) {
		resp.Diagnostics.AddWarning(fmt.Sprintf("The %s lock will be removed", priorArea.ValueString()),
			fmt.Sprintf("Who may change %s then follows the workspace-wide access, which by default lets owners and admins change it in the app, through agents and over the API. ", priorArea.ValueString())+
				"To stop managing the lock and keep it as it is, use a `removed` block with `destroy = false` instead, or `terraform state rm`.")
	}
	if destroying {
		return
	}
	var plan configLockResourceModel
	if req.Plan.Get(ctx, &plan).HasError() {
		return
	}
	if plan.API != nil && plan.API.Status.ValueString() == "BLOCKED" {
		resp.Diagnostics.AddAttributeWarning(path.Root("api"), "API access is blocked",
			fmt.Sprintf("The API, and so this provider, can no longer change %s once this is applied. The lock itself stays editable over the API and in the app.", plannedArea.ValueString()))
	}
	// A create replaces whatever override the area has, and the plan shows only what is added.
	if r.client == nil || plannedArea.IsUnknown() || !(creating || !plannedArea.Equal(priorArea)) {
		return
	}
	current, err := readConfigLockArea(ctx, r.client, plannedArea.ValueString())
	if err != nil || current == nil {
		return
	}
	if !reflect.DeepEqual(current, plan.toJSON()) {
		described, _ := json.Marshal(current)
		resp.Diagnostics.AddWarning(fmt.Sprintf("%s already has a lock, which this replaces", plannedArea.ValueString()),
			fmt.Sprintf("Creating this resource replaces the %s override, which is now: %s.\n\n", plannedArea.ValueString(), described)+
				fmt.Sprintf("To adopt it instead, import it before applying, with `terraform import <address> %s` or an `import` block.", plannedArea.ValueString()))
	}
}

func (r *configLockResource) setState(ctx context.Context, state *tfsdk.State, identity *tfsdk.ResourceIdentity, area string, override *configLockAreaJSON, diags *diag.Diagnostics) {
	diags.Append(state.Set(ctx, configLockModelFromJSON(area, override))...)
	if identity != nil {
		diags.Append(identity.Set(ctx, configLockIdentity{Area: types.StringValue(area)})...)
	}
}

func (r *configLockResource) write(ctx context.Context, plan tfsdk.Plan, state *tfsdk.State, identity *tfsdk.ResourceIdentity, diags *diag.Diagnostics) {
	var model configLockResourceModel
	diags.Append(plan.Get(ctx, &model)...)
	if diags.HasError() {
		return
	}
	area := model.Area.ValueString()
	if err := writeConfigLockArea(ctx, r.client, area, model.toJSON()); err != nil {
		diags.AddError("Unable to set the "+area+" lock", describeConfigLockError(err))
		return
	}
	stored, err := readConfigLockArea(ctx, r.client, area)
	if err != nil {
		diags.AddError("Unable to read the "+area+" lock", describeConfigLockError(err))
		return
	}
	r.setState(ctx, state, identity, area, stored, diags)
}

func (r *configLockResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	r.write(ctx, req.Plan, &resp.State, resp.Identity, &resp.Diagnostics)
}

func (r *configLockResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	r.write(ctx, req.Plan, &resp.State, resp.Identity, &resp.Diagnostics)
}

func (r *configLockResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var area types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("area"), &area)...)
	if resp.Diagnostics.HasError() {
		return
	}
	stored, err := readConfigLockArea(ctx, r.client, area.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read the "+area.ValueString()+" lock", describeConfigLockError(err))
		return
	}
	// removed in the app or over the API: the area follows the workspace-wide access
	if stored == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, area.ValueString(), stored, &resp.Diagnostics)
}

func (r *configLockResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var area types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("area"), &area)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := writeConfigLockArea(ctx, r.client, area.ValueString(), nil); err != nil {
		resp.Diagnostics.AddError("Unable to remove the "+area.ValueString()+" lock", describeConfigLockError(err))
	}
}

func (r *configLockResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	identity := configLockIdentity{Area: types.StringValue(req.ID)}
	if req.ID == "" {
		if req.Identity == nil || req.Identity.Raw.IsNull() {
			resp.Diagnostics.AddError("Invalid import ID", "Expected an area: `dataModel` or `automations`.")
			return
		}
		resp.Diagnostics.Append(req.Identity.Get(ctx, &identity)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	area := identity.Area.ValueString()
	if !slices.Contains(configLockAreas, area) {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("%q isn't an area the lock guards; use `dataModel` or `automations`.", area))
		return
	}
	stored, err := readConfigLockArea(ctx, r.client, area)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read the "+area+" lock", describeConfigLockError(err))
		return
	}
	if stored == nil {
		resp.Diagnostics.AddError("No lock to import", fmt.Sprintf("%s has no override: it follows the workspace-wide access. Create the resource instead.", area))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("area"), identity.Area)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), identity.Area)...)
	if resp.Identity != nil {
		resp.Diagnostics.Append(resp.Identity.Set(ctx, identity)...)
	}
}
