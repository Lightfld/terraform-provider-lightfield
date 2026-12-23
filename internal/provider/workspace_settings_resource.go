package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// TODO: Use typed SDK methods once the workspace settings endpoints are published in OpenAPI.

const (
	workspaceSettingsPath = "v1/workspace/settings"
	workspaceSettingsID   = "workspace"
)

var (
	_ resource.ResourceWithConfigure   = (*workspaceSettingsResource)(nil)
	_ resource.ResourceWithImportState = (*workspaceSettingsResource)(nil)
	_ resource.ResourceWithIdentity    = (*workspaceSettingsResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*workspaceSettingsResource)(nil)
)

var (
	workspaceObjectVisibilityAttrTypes = map[string]attr.Type{
		"hidden":           types.BoolType,
		"effective_hidden": types.BoolType,
	}
	workspaceSettingsObjectsAttrTypes = map[string]attr.Type{
		"accounts":      types.ObjectType{AttrTypes: workspaceObjectVisibilityAttrTypes},
		"opportunities": types.ObjectType{AttrTypes: workspaceObjectVisibilityAttrTypes},
	}
)

type workspaceObjectVisibilityPayload struct {
	Hidden *bool `json:"hidden,omitempty"`
}

type workspaceSettingsObjectsPayload struct {
	Accounts      *workspaceObjectVisibilityPayload `json:"accounts,omitempty"`
	Opportunities *workspaceObjectVisibilityPayload `json:"opportunities,omitempty"`
}

type workspaceSettingsUpdatePayload struct {
	Objects *workspaceSettingsObjectsPayload `json:"objects,omitempty"`
}

type workspaceObjectVisibilityResponse struct {
	Hidden          bool `json:"hidden"`
	EffectiveHidden bool `json:"effectiveHidden"`
}

type workspaceSettingsObjectsResponse struct {
	Accounts      workspaceObjectVisibilityResponse `json:"accounts"`
	Opportunities workspaceObjectVisibilityResponse `json:"opportunities"`
}

type workspaceSettingsResponse struct {
	Objects workspaceSettingsObjectsResponse `json:"objects"`
}

func (r workspaceSettingsResponse) model(diags *diag.Diagnostics) workspaceSettingsResourceModel {
	accounts, d := types.ObjectValue(workspaceObjectVisibilityAttrTypes, map[string]attr.Value{
		"hidden":           types.BoolValue(r.Objects.Accounts.Hidden),
		"effective_hidden": types.BoolValue(r.Objects.Accounts.EffectiveHidden),
	})
	diags.Append(d...)
	opportunities, d := types.ObjectValue(workspaceObjectVisibilityAttrTypes, map[string]attr.Value{
		"hidden":           types.BoolValue(r.Objects.Opportunities.Hidden),
		"effective_hidden": types.BoolValue(r.Objects.Opportunities.EffectiveHidden),
	})
	diags.Append(d...)
	objects, d := types.ObjectValue(workspaceSettingsObjectsAttrTypes, map[string]attr.Value{
		"accounts":      accounts,
		"opportunities": opportunities,
	})
	diags.Append(d...)
	return workspaceSettingsResourceModel{
		ID:      types.StringValue(workspaceSettingsID),
		Objects: objects,
	}
}

func (r workspaceSettingsResponse) describe() string {
	state := func(hidden bool) string {
		if hidden {
			return "hidden"
		}
		return "shown"
	}
	return fmt.Sprintf("accounts %s, opportunities %s", state(r.Objects.Accounts.Hidden), state(r.Objects.Opportunities.Hidden))
}

func getWorkspaceSettings(ctx context.Context, client *apiClient) (workspaceSettingsResponse, error) {
	var settings workspaceSettingsResponse
	err := client.Get(ctx, workspaceSettingsPath, nil, &settings)
	return settings, err
}

func updateWorkspaceSettings(ctx context.Context, client *apiClient, body workspaceSettingsUpdatePayload) (workspaceSettingsResponse, error) {
	var settings workspaceSettingsResponse
	err := client.Post(ctx, workspaceSettingsPath, body, &settings)
	return settings, err
}

func resetWorkspaceSettings(ctx context.Context, client *apiClient) error {
	return client.Delete(ctx, workspaceSettingsPath, nil, nil)
}

type workspaceSettingsResource struct {
	client *apiClient
}

type workspaceSettingsResourceModel struct {
	ID      types.String `tfsdk:"id"`
	Objects types.Object `tfsdk:"objects"`
}

type workspaceSettingsObjectsModel struct {
	Accounts      types.Object `tfsdk:"accounts"`
	Opportunities types.Object `tfsdk:"opportunities"`
}

type workspaceObjectVisibilityModel struct {
	Hidden          types.Bool `tfsdk:"hidden"`
	EffectiveHidden types.Bool `tfsdk:"effective_hidden"`
}

func extractVisibilityFlags(ctx context.Context, model workspaceSettingsResourceModel, diags *diag.Diagnostics) (accountsHidden, opportunitiesHidden types.Bool) {
	if model.Objects.IsUnknown() {
		return types.BoolUnknown(), types.BoolUnknown()
	}
	accountsHidden = types.BoolNull()
	opportunitiesHidden = types.BoolNull()
	if model.Objects.IsNull() {
		return accountsHidden, opportunitiesHidden
	}
	var objects workspaceSettingsObjectsModel
	diags.Append(model.Objects.As(ctx, &objects, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return accountsHidden, opportunitiesHidden
	}
	switch {
	case objects.Accounts.IsUnknown():
		accountsHidden = types.BoolUnknown()
	case !objects.Accounts.IsNull():
		var accounts workspaceObjectVisibilityModel
		diags.Append(objects.Accounts.As(ctx, &accounts, basetypes.ObjectAsOptions{})...)
		accountsHidden = accounts.Hidden
	}
	switch {
	case objects.Opportunities.IsUnknown():
		opportunitiesHidden = types.BoolUnknown()
	case !objects.Opportunities.IsNull():
		var opportunities workspaceObjectVisibilityModel
		diags.Append(objects.Opportunities.As(ctx, &opportunities, basetypes.ObjectAsOptions{})...)
		opportunitiesHidden = opportunities.Hidden
	}
	return accountsHidden, opportunitiesHidden
}

func newWorkspaceSettingsResource() resource.Resource {
	return &workspaceSettingsResource{}
}

func (r *workspaceSettingsResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_settings"
}

func (r *workspaceSettingsResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *workspaceSettingsResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = idIdentitySchema
}

func (r *workspaceSettingsResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Workspace-level configuration settings, including visibility of built-in CRM object types (`accounts` and `opportunities`). " +
			"Requires an owner or admin API key with `config:read` and `config:update`, and respects the workspace `dataModel` config lock. " +
			"Omitted fields preserve their current value in the workspace. Declare at most one resource per workspace. " +
			"Destroying it resets built-in Accounts and Opportunities to shown.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Always `workspace`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"objects": schema.SingleNestedAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Visibility settings for built-in CRM object types in this workspace. Omitted object types keep their current value.",
				PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
				Attributes: map[string]schema.Attribute{
					"accounts": schema.SingleNestedAttribute{
						Optional:      true,
						Computed:      true,
						Description:   "Visibility settings for built-in Accounts. Accounts cannot be hidden while Opportunities are shown.",
						PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
						Attributes: map[string]schema.Attribute{
							"hidden": schema.BoolAttribute{
								Optional:      true,
								Computed:      true,
								Description:   "Persisted workspace setting for whether built-in Accounts are hidden across the workspace (app, API, and agent tools).",
								PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
							},
							"effective_hidden": schema.BoolAttribute{
								Computed:      true,
								Description:   "Effective visibility of built-in Accounts, accounting for both the persisted setting and the legacy `hide-accounts-and-opportunities` feature flag.",
								PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
							},
						},
					},
					"opportunities": schema.SingleNestedAttribute{
						Optional:      true,
						Computed:      true,
						Description:   "Visibility settings for built-in Opportunities. Opportunities can be hidden independently while Accounts remain shown.",
						PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
						Attributes: map[string]schema.Attribute{
							"hidden": schema.BoolAttribute{
								Optional:      true,
								Computed:      true,
								Description:   "Persisted workspace setting for whether built-in Opportunities are hidden across the workspace (app, API, and agent tools).",
								PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
							},
							"effective_hidden": schema.BoolAttribute{
								Computed:      true,
								Description:   "Effective visibility of built-in Opportunities, accounting for both the persisted setting and the legacy `hide-accounts-and-opportunities` feature flag.",
								PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
							},
						},
					},
				},
			},
		},
	}
}

type visibilityField struct {
	name   string
	config types.Bool
	plan   types.Bool
	prior  types.Bool
}

type visibilityFields struct {
	accounts      visibilityField
	opportunities visibilityField
}

func readVisibilityFields(ctx context.Context, config tfsdk.Config, plan tfsdk.Plan, prior *tfsdk.State, diags *diag.Diagnostics) visibilityFields {
	var configModel, planModel workspaceSettingsResourceModel
	diags.Append(config.Get(ctx, &configModel)...)
	diags.Append(plan.Get(ctx, &planModel)...)
	if diags.HasError() {
		return visibilityFields{}
	}
	cfgAccounts, cfgOpportunities := extractVisibilityFlags(ctx, configModel, diags)
	planAccounts, planOpportunities := extractVisibilityFlags(ctx, planModel, diags)
	priorAccounts, priorOpportunities := types.BoolNull(), types.BoolNull()
	if prior != nil {
		var priorModel workspaceSettingsResourceModel
		diags.Append(prior.Get(ctx, &priorModel)...)
		if !diags.HasError() {
			priorAccounts, priorOpportunities = extractVisibilityFlags(ctx, priorModel, diags)
		}
	}
	return visibilityFields{
		accounts: visibilityField{
			name:   "accounts",
			config: cfgAccounts,
			plan:   planAccounts,
			prior:  priorAccounts,
		},
		opportunities: visibilityField{
			name:   "opportunities",
			config: cfgOpportunities,
			plan:   planOpportunities,
			prior:  priorOpportunities,
		},
	}
}

func (f visibilityField) hiddenPath() path.Path {
	return path.Root("objects").AtName(f.name).AtName("hidden")
}

func (f visibilityField) effectiveHiddenPath() path.Path {
	return path.Root("objects").AtName(f.name).AtName("effective_hidden")
}

func (f visibilityField) isOmitted() bool {
	return f.config.IsNull()
}

func (f visibilityField) hasKnownPlan() bool {
	return !f.plan.IsNull() && !f.plan.IsUnknown()
}

// isPlanChanging reports whether ModifyPlan will schedule a write for this field
// (including configured values that are unknown until apply).
func (f visibilityField) isPlanChanging() bool {
	return !f.isOmitted() && (f.plan.IsUnknown() || !f.plan.Equal(f.prior))
}

// isApplyChanging reports whether Update has a concrete changed value to send.
func (f visibilityField) isApplyChanging() bool {
	return !f.isOmitted() && f.hasKnownPlan() && !f.plan.Equal(f.prior)
}

func (f visibilityField) effectiveWithFallback(fallback types.Bool) types.Bool {
	if f.isOmitted() {
		return fallback
	}
	return f.plan
}

func (f visibilityField) payloadForCreate() *workspaceObjectVisibilityPayload {
	if f.isOmitted() || !f.hasKnownPlan() {
		return nil
	}
	hidden := f.plan.ValueBool()
	return &workspaceObjectVisibilityPayload{Hidden: &hidden}
}

func (f visibilityField) payloadForUpdate() *workspaceObjectVisibilityPayload {
	if !f.isApplyChanging() {
		return nil
	}
	hidden := f.plan.ValueBool()
	return &workspaceObjectVisibilityPayload{Hidden: &hidden}
}

func (f visibilityField) checkUnchangedDrift(live bool, diags *diag.Diagnostics) {
	if f.isApplyChanging() || !f.hasKnownPlan() || live == f.plan.ValueBool() {
		return
	}
	diags.AddAttributeError(
		f.hiddenPath(),
		"Workspace settings changed externally",
		fmt.Sprintf(
			"objects.%s.hidden is currently %t in the workspace, but this plan expects %t. Re-run `terraform plan` to refresh state before applying.",
			f.name,
			live,
			f.plan.ValueBool(),
		),
	)
}

func checkVisibilityDependency(accountsHidden, opportunitiesHidden types.Bool, diags *diag.Diagnostics) {
	if accountsHidden.IsNull() || accountsHidden.IsUnknown() || opportunitiesHidden.IsNull() || opportunitiesHidden.IsUnknown() {
		return
	}
	if accountsHidden.ValueBool() && !opportunitiesHidden.ValueBool() {
		diags.AddAttributeError(
			path.Root("objects").AtName("accounts").AtName("hidden"),
			"Invalid object visibility",
			"Accounts cannot be hidden while Opportunities are shown because every opportunity requires an account. Hide Opportunities as well, or keep Accounts shown.",
		)
	}
}

func (r *workspaceSettingsResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	destroying, creating := req.Plan.Raw.IsNull(), req.State.Raw.IsNull()
	if !creating && destroying {
		resp.Diagnostics.AddWarning(
			"Workspace settings will be reset to defaults",
			"Persisted built-in Accounts and Opportunities visibility overrides will be cleared. "+
				"To stop managing workspace settings and keep them as they are, use a `removed` block with `destroy = false` instead, or `terraform state rm`.",
		)
		return
	}

	var prior *tfsdk.State
	if !creating {
		prior = &req.State
	}
	fields := readVisibilityFields(ctx, req.Config, req.Plan, prior, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	if creating {
		checkVisibilityDependency(fields.accounts.plan, fields.opportunities.plan, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		if fields.accounts.hasKnownPlan() && fields.accounts.plan.ValueBool() && fields.opportunities.isOmitted() {
			resp.Diagnostics.AddAttributeError(
				fields.accounts.hiddenPath(),
				"Invalid object visibility",
				"Hiding Accounts requires explicitly setting `objects.opportunities.hidden = true` in this resource. "+
					"Because creating or replacing this resource resets workspace settings before applying, omitting `objects.opportunities.hidden` would leave Accounts hidden while Opportunities are shown.",
			)
			return
		}
		if r.client != nil {
			current, err := getWorkspaceSettings(ctx, r.client)
			if err == nil {
				// Only substitute the live value when the attribute is omitted from config;
				// a configured value that is unknown until apply must not be treated as unchanged.
				checkVisibilityDependency(
					fields.accounts.effectiveWithFallback(types.BoolValue(current.Objects.Accounts.Hidden)),
					fields.opportunities.effectiveWithFallback(types.BoolValue(current.Objects.Opportunities.Hidden)),
					&resp.Diagnostics,
				)
				if resp.Diagnostics.HasError() {
					return
				}
				if current.Objects.Accounts.Hidden || current.Objects.Opportunities.Hidden {
					accountsDiffers := fields.accounts.hasKnownPlan() && fields.accounts.plan.ValueBool() != current.Objects.Accounts.Hidden
					opportunitiesDiffers := fields.opportunities.hasKnownPlan() && fields.opportunities.plan.ValueBool() != current.Objects.Opportunities.Hidden
					if accountsDiffers || opportunitiesDiffers {
						resp.Diagnostics.AddWarning(
							"Workspace already has non-default visibility settings",
							fmt.Sprintf("The workspace currently has: %s.\n\n", current.describe())+
								"To adopt the existing settings instead, import the resource before applying, with `terraform import <address> workspace` or an `import` block; "+
								"`terraform query` lists the workspace settings.",
						)
					}
				}
			}
		}
		return
	}

	// Updating an existing resource: validate against effective values (respecting ignore_changes
	// in req.Plan) and leave omitted fields unknown when a write will occur so an external change
	// between plan and apply cannot fail Terraform after the API write succeeds.
	checkVisibilityDependency(
		fields.accounts.effectiveWithFallback(fields.accounts.prior),
		fields.opportunities.effectiveWithFallback(fields.opportunities.prior),
		&resp.Diagnostics,
	)
	if resp.Diagnostics.HasError() {
		return
	}

	if fields.accounts.isPlanChanging() || fields.opportunities.isPlanChanging() {
		for _, f := range []visibilityField{fields.accounts, fields.opportunities} {
			if f.isOmitted() {
				resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, f.hiddenPath(), types.BoolUnknown())...)
			}
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, f.effectiveHiddenPath(), types.BoolUnknown())...)
		}
	}
}

func (r *workspaceSettingsResource) setState(ctx context.Context, state *tfsdk.State, identity *tfsdk.ResourceIdentity, settings workspaceSettingsResponse, diags *diag.Diagnostics) {
	model := settings.model(diags)
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, model)...)
	setIDIdentity(ctx, identity, workspaceSettingsID, diags)
}

func (r *workspaceSettingsResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	fields := readVisibilityFields(ctx, req.Config, req.Plan, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	objects := workspaceSettingsObjectsPayload{
		Accounts:      fields.accounts.payloadForCreate(),
		Opportunities: fields.opportunities.payloadForCreate(),
	}
	var payload workspaceSettingsUpdatePayload
	if objects.Accounts != nil || objects.Opportunities != nil {
		payload.Objects = &objects
	}
	settings, err := updateWorkspaceSettings(ctx, r.client, payload)
	if err != nil {
		resp.Diagnostics.AddError("Unable to update workspace settings", describeAPIError(err).Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, settings, &resp.Diagnostics)
}

func (r *workspaceSettingsResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	fields := readVisibilityFields(ctx, req.Config, req.Plan, &req.State, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	// Check for external drift on unchanged fields pinned to a known value in the plan
	// (for example via ignore_changes) before issuing the write, so applying a stale
	// saved plan never overwrites an ignored setting or fails after mutating the server.
	current, err := getWorkspaceSettings(ctx, r.client)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read current workspace settings", describeAPIError(err).Error())
		return
	}
	fields.accounts.checkUnchangedDrift(current.Objects.Accounts.Hidden, &resp.Diagnostics)
	fields.opportunities.checkUnchangedDrift(current.Objects.Opportunities.Hidden, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	settings := current
	objects := workspaceSettingsObjectsPayload{
		Accounts:      fields.accounts.payloadForUpdate(),
		Opportunities: fields.opportunities.payloadForUpdate(),
	}
	if objects.Accounts != nil || objects.Opportunities != nil {
		settings, err = updateWorkspaceSettings(ctx, r.client, workspaceSettingsUpdatePayload{Objects: &objects})
		if err != nil {
			resp.Diagnostics.AddError("Unable to update workspace settings", describeAPIError(err).Error())
			return
		}
	}
	r.setState(ctx, &resp.State, resp.Identity, settings, &resp.Diagnostics)
}

func (r *workspaceSettingsResource) Read(ctx context.Context, _ resource.ReadRequest, resp *resource.ReadResponse) {
	settings, err := getWorkspaceSettings(ctx, r.client)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read workspace settings", describeAPIError(err).Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, settings, &resp.Diagnostics)
}

func (r *workspaceSettingsResource) Delete(ctx context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	if err := resetWorkspaceSettings(ctx, r.client); err != nil {
		resp.Diagnostics.AddError("Unable to reset workspace settings", describeAPIError(err).Error())
	}
}

func (r *workspaceSettingsResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id := importedID(ctx, req, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if id != workspaceSettingsID {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("Expected %q, got %q.", workspaceSettingsID, id))
		return
	}
	if _, err := getWorkspaceSettings(ctx, r.client); err != nil {
		resp.Diagnostics.AddError("Unable to import workspace settings", describeAPIError(err).Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), types.StringValue(workspaceSettingsID))...)
	setIDIdentity(ctx, resp.Identity, workspaceSettingsID, &resp.Diagnostics)
}
