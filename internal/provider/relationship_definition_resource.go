package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

var (
	_ resource.ResourceWithValidateConfig = (*relationshipDefinitionResource)(nil)
	_ resource.ResourceWithConfigure      = (*relationshipDefinitionResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*relationshipDefinitionResource)(nil)
	_ resource.ResourceWithImportState    = (*relationshipDefinitionResource)(nil)
	_ resource.ResourceWithIdentity       = (*relationshipDefinitionResource)(nil)
)

type relationshipDefinitionResource struct {
	client *apiClient
}

type relationshipDefinitionModel struct {
	ID                    types.String `tfsdk:"id"`
	ObjectType            types.String `tfsdk:"object_type"`
	Key                   types.String `tfsdk:"key"`
	Label                 types.String `tfsdk:"label"`
	Description           types.String `tfsdk:"description"`
	Cardinality           types.String `tfsdk:"cardinality"`
	RelatedObjectType     types.String `tfsdk:"related_object_type"`
	InverseLabel          types.String `tfsdk:"inverse_label"`
	InverseCardinality    types.String `tfsdk:"inverse_cardinality"`
	ForwardSyncedActivity types.Bool   `tfsdk:"forward_synced_activity"`
	GroupKey              types.String `tfsdk:"group_key"`
}

func newRelationshipDefinitionResource() resource.Resource {
	return &relationshipDefinitionResource{}
}

func (r *relationshipDefinitionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_relationship_definition"
}

func (r *relationshipDefinitionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *relationshipDefinitionResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = definitionIdentitySchema()
}

func (r *relationshipDefinitionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	cardinality := []validator.String{stringvalidator.OneOf("HAS_ONE", "HAS_MANY")}

	resp.Schema = schema.Schema{
		Description: "A relationship between two object types, declared from one of them. It is listed on both, so declare it once. " +
			"Destroying it archives the relationship; its key stays taken.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "ID of the relationship.", PlanModifiers: keep},
			"object_type": schema.StringAttribute{
				Required:      true,
				Description:   "The object type this relationship is declared from: `$account`, `$contact`, `$opportunity`, or the slug of a custom object. Changing it needs a new `key` too: the archived relationship keeps the old one taken.",
				Validators:    []validator.String{bareBuiltInObjectType{}},
				PlanModifiers: replace,
			},
			"key": schema.StringAttribute{
				Required:      true,
				Description:   "Key of the relationship: up to 255 lowercase letters and digits separated by single hyphens. Changing it archives this relationship and creates another.",
				PlanModifiers: replace,
			},
			"label": schema.StringAttribute{
				Required:    true,
				Validators:  labelValidators,
				Description: "Name of the relationship as it reads from `object_type`," + labelRule,
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Description: "Description of the relationship. Leave out for none; an empty string isn't accepted.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"cardinality": schema.StringAttribute{
				Required:    true,
				Description: "Whether a record of `object_type` has one (`HAS_ONE`) or many (`HAS_MANY`) related records. Can't be changed once the relationship exists.",
				Validators:  cardinality,
			},
			"related_object_type": schema.StringAttribute{
				Required:    true,
				Validators:  []validator.String{notObjectTypeAlias{}},
				Description: "The object type on the other end, for example `$contact`, `$member` or a custom object slug. Can't be changed once the relationship exists.",
			},
			"inverse_label": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Validators:    labelValidators,
				Description:   "Name of the relationship as it reads from `related_object_type`," + labelRule + " Starts as `label` when left out, and doesn't follow later changes to it.",
				PlanModifiers: keep,
			},
			"inverse_cardinality": schema.StringAttribute{
				Required:    true,
				Description: "Whether a record of `related_object_type` has one or many records of `object_type`. Can't be changed once the relationship exists.",
				Validators:  cardinality,
			},
			"forward_synced_activity": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Description: "Show synced emails and meetings on related custom records. Only available between a custom object and `$contact` or `$account`. " +
					"Leave unset to keep the current setting, or set false to turn forwarding off.",
			},
			"group_key": schema.StringAttribute{
				Optional: true,
				Description: "Key of the relationship group this relationship belongs to. Write it as a reference, `lightfield_relationship_group.x.key`, so the group is created first. " +
					"Set only when the relationship is created: it can never be moved into, out of, or between groups. " +
					"A one-to-many relationship fits a group only when the group's own `object_type` is the side with many: use a group declared from the other object type for the opposite.",
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
		},
	}
}

// The API reads a same-type relationship from its "many" end, so it refuses the mirrored
// form at apply time, after other resources in the run were already written.
func (r *relationshipDefinitionResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config relationshipDefinitionModel
	if req.Config.Get(ctx, &config).HasError() {
		return
	}
	sameType := !config.ObjectType.IsUnknown() && !config.ObjectType.IsNull() && config.ObjectType.Equal(config.RelatedObjectType)
	if sameType && config.Cardinality.ValueString() == "HAS_ONE" && config.InverseCardinality.ValueString() == "HAS_MANY" {
		resp.Diagnostics.AddAttributeError(path.Root("cardinality"), "Same-type relationship declared from its single end",
			fmt.Sprintf("A relationship from %s to itself has to be declared from the side with many: set cardinality = \"HAS_MANY\" and inverse_cardinality = \"HAS_ONE\", and swap label and inverse_label.", config.ObjectType.ValueString()))
	}
}

func (r *relationshipDefinitionResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan, state relationshipDefinitionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if req.State.Raw.IsNull() || !plan.Key.Equal(state.Key) {
		checkNewKey(&resp.Diagnostics, plan.Key, relationshipDefinitionKind)
		return
	}
	noun := relationshipDefinitionKind.noun
	// the archived relationship keeps the key on the related object type
	refuseChange(&resp.Diagnostics, "object_type", plan.ObjectType, state.ObjectType, noun)
	refuseChange(&resp.Diagnostics, "cardinality", plan.Cardinality, state.Cardinality, noun)
	refuseChange(&resp.Diagnostics, "related_object_type", plan.RelatedObjectType, state.RelatedObjectType, noun)
	refuseChange(&resp.Diagnostics, "inverse_cardinality", plan.InverseCardinality, state.InverseCardinality, noun)
	if !plan.GroupKey.IsUnknown() && !plan.GroupKey.Equal(state.GroupKey) {
		resp.Diagnostics.AddAttributeError(path.Root("group_key"), "A relationship can't move between groups",
			fmt.Sprintf("%q was created with group_key %s, and that is fixed. If you are renaming the group, its relationships need new keys too; otherwise put group_key back, or use a different key to create a new relationship.",
				state.Key.ValueString(), describeString(state.GroupKey)))
	}
}

// The API nests the far end under `inverse` and calls the related type `objectType`,
// which is this resource's name for the declaring end.
func relationshipDefinitionState(ctx context.Context, schema interface{ Type() attr.Type }, objectType, key string, definition map[string]any) (tftypes.Value, error) {
	inverse, _ := definition["inverse"].(map[string]any)
	if definition["description"] == "" {
		definition["description"] = nil
	}
	definition["relatedObjectType"] = definition["objectType"]
	definition["objectType"] = objectType
	definition["key"] = key
	definition["inverseLabel"] = inverse["label"]
	definition["inverseCardinality"] = inverse["cardinality"]
	return stateFromJSON(ctx, schema, definition)
}

func (r *relationshipDefinitionResource) setState(ctx context.Context, state *tfsdk.State, identity *tfsdk.ResourceIdentity, known relationshipDefinitionModel, definition map[string]any, diags *diag.Diagnostics) {
	raw, err := relationshipDefinitionState(ctx, state.Schema, known.ObjectType.ValueString(), known.Key.ValueString(), definition)
	if err != nil {
		diags.AddError("Unable to map relationship definition response", err.Error())
		return
	}
	state.Raw = raw
	if identity != nil {
		diags.Append(identity.Set(ctx, definitionIdentity{ObjectType: known.ObjectType, Key: known.Key})...)
	}
}

func (r *relationshipDefinitionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan relationshipDefinitionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// A create may restore an archived relationship. Omitted forwarding settings survive the restore.
	inverse := map[string]any{"cardinality": plan.InverseCardinality.ValueString(), "label": plan.Label.ValueString()}
	if label := stringOrNil(plan.InverseLabel); label != nil {
		inverse["label"] = label
	}
	definition := map[string]any{
		"label":       plan.Label.ValueString(),
		"description": stringOrNil(plan.Description),
		"cardinality": plan.Cardinality.ValueString(),
		"objectType":  plan.RelatedObjectType.ValueString(),
		"inverse":     inverse,
	}
	if !plan.ForwardSyncedActivity.IsNull() && !plan.ForwardSyncedActivity.IsUnknown() {
		definition["forwardSyncedActivity"] = plan.ForwardSyncedActivity.ValueBool()
	}
	if groupKey := stringOrNil(plan.GroupKey); groupKey != nil {
		definition["groupKey"] = groupKey
	}
	objectType, key := plan.ObjectType.ValueString(), plan.Key.ValueString()
	restorable := func(archived map[string]any) error {
		archivedInverse, _ := archived["inverse"].(map[string]any)
		return restoreMismatch(relationshipDefinitionKind, objectType, key, archived, map[string][2]any{
			"cardinality":         {archived["cardinality"], plan.Cardinality.ValueString()},
			"related_object_type": {archived["objectType"], plan.RelatedObjectType.ValueString()},
			"inverse_cardinality": {archivedInverse["cardinality"], plan.InverseCardinality.ValueString()},
			"group_key":           {archived["groupKey"], stringOrNil(plan.GroupKey)},
		})
	}
	created, err := relationshipDefinitionKind.create(ctx, r.client, objectType, key, definition, restorable)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create relationship definition", err.Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, plan, created, &resp.Diagnostics)
}

func (r *relationshipDefinitionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state relationshipDefinitionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	definition, found, err := relationshipDefinitionKind.read(ctx, r.client, state.ObjectType.ValueString(), state.Key.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read relationship definition", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, state, definition, &resp.Diagnostics)
}

func (r *relationshipDefinitionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan relationshipDefinitionModel
	var forwarding types.Bool
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("forward_synced_activity"), &forwarding)...)
	if resp.Diagnostics.HasError() {
		return
	}
	changes := map[string]any{
		"label":       plan.Label.ValueString(),
		"description": stringOrNil(plan.Description),
	}
	// The plan can carry the previous value even when the configuration omits it.
	if !forwarding.IsNull() && !forwarding.IsUnknown() {
		changes["forwardSyncedActivity"] = forwarding.ValueBool()
	}
	if label := stringOrNil(plan.InverseLabel); label != nil {
		changes["inverse"] = map[string]any{"label": label}
	}
	updated, err := relationshipDefinitionKind.write(ctx, r.client, plan.ObjectType.ValueString(), plan.Key.ValueString(), changes)
	if err != nil {
		resp.Diagnostics.AddError("Unable to update relationship definition", err.Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, plan, updated, &resp.Diagnostics)
}

func (r *relationshipDefinitionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state relationshipDefinitionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := relationshipDefinitionKind.archive(ctx, r.client, state.ObjectType.ValueString(), state.Key.ValueString()); err != nil {
		resp.Diagnostics.AddError("Unable to archive relationship definition", err.Error())
	}
}

func (r *relationshipDefinitionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	relationshipDefinitionKind.importState(ctx, r.client, builtInIsReadOnly(relationshipDefinitionKind.noun), req, resp)
}
