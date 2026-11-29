package provider

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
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
	_ resource.ResourceWithConfigure   = (*relationshipGroupResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*relationshipGroupResource)(nil)
	_ resource.ResourceWithImportState = (*relationshipGroupResource)(nil)
	_ resource.ResourceWithIdentity    = (*relationshipGroupResource)(nil)
)

type relationshipGroupResource struct {
	client *apiClient
}

type relationshipGroupModel struct {
	ID                types.String `tfsdk:"id"`
	ObjectType        types.String `tfsdk:"object_type"`
	Key               types.String `tfsdk:"key"`
	Label             types.String `tfsdk:"label"`
	RelatedObjectType types.String `tfsdk:"related_object_type"`
	InverseLabel      types.String `tfsdk:"inverse_label"`
}

func newRelationshipGroupResource() resource.Resource {
	return &relationshipGroupResource{}
}

func (r *relationshipGroupResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_relationship_group"
}

func (r *relationshipGroupResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *relationshipGroupResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = definitionIdentitySchema()
}

func (r *relationshipGroupResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}

	resp.Schema = schema.Schema{
		Description: "A group of relationships between the same two object types, declared from one of them. " +
			"Destroying it archives the group and every relationship in it; its key stays taken across the workspace.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "ID of the group.", PlanModifiers: keep},
			"object_type": schema.StringAttribute{
				Required:      true,
				Description:   "The object type this group is declared from: `$account`, `$contact`, `$opportunity`, or the slug of a custom object. Changing it needs a new `key` too: the archived group keeps the old one taken.",
				Validators:    []validator.String{bareBuiltInObjectType{}},
				PlanModifiers: replace,
			},
			"key": schema.StringAttribute{
				Required:      true,
				Description:   "Key of the group, unique across the workspace: up to 255 lowercase letters and digits separated by single hyphens. Changing it archives this group and creates another.",
				PlanModifiers: replace,
			},
			"label": schema.StringAttribute{
				Required:    true,
				Validators:  labelValidators,
				Description: "Name of the group as it reads from `object_type`," + labelRule,
			},
			"related_object_type": schema.StringAttribute{
				Required:    true,
				Validators:  []validator.String{notObjectTypeAlias{}},
				Description: "The object type every relationship in the group points to. Can't be changed once the group exists.",
			},
			"inverse_label": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Validators:    labelValidators,
				Description:   "Name of the group as it reads from `related_object_type`," + labelRule + " Starts as `label` when left out, and doesn't follow later changes to it.",
				PlanModifiers: keep,
			},
		},
	}
}

func (r *relationshipGroupResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var plan, state relationshipGroupModel
	if req.State.Raw.IsNull() {
		if !req.Plan.Raw.IsNull() && !req.Plan.Get(ctx, &plan).HasError() {
			checkNewKey(&resp.Diagnostics, plan.Key, relationshipGroupKind)
		}
		return
	}
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if req.Plan.Raw.IsNull() {
		r.warnAboutArchivedRelationships(ctx, state, &resp.Diagnostics)
		return
	}
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.Key.Equal(state.Key) {
		// replaced, which archives the old group
		checkNewKey(&resp.Diagnostics, plan.Key, relationshipGroupKind)
		r.warnAboutArchivedRelationships(ctx, state, &resp.Diagnostics)
		return
	}
	// the archived group keeps the key, which is unique across the workspace
	refuseChange(&resp.Diagnostics, "object_type", plan.ObjectType, state.ObjectType, relationshipGroupKind.noun)
	refuseChange(&resp.Diagnostics, "related_object_type", plan.RelatedObjectType, state.RelatedObjectType, relationshipGroupKind.noun)
}

// Archiving a group archives every relationship in it, including ones terraform doesn't
// manage, and nothing in the plan shows that. Restoring the group doesn't bring them back.
func (r *relationshipGroupResource) warnAboutArchivedRelationships(ctx context.Context, state relationshipGroupModel, diags *diag.Diagnostics) {
	if r.client == nil {
		return
	}
	definitions, err := getDefinitions(ctx, r.client, state.ObjectType.ValueString())
	if err != nil {
		return
	}
	relationships, _ := definitions[relationshipDefinitionKind.section].(map[string]any)
	var members []string
	for _, key := range slices.Sorted(maps.Keys(relationships)) {
		relationship, _ := relationships[key].(map[string]any)
		if relationship["groupKey"] == state.Key.ValueString() && relationship["archived"] != true {
			members = append(members, key)
		}
	}
	if len(members) > 0 {
		diags.AddWarning(fmt.Sprintf("Archiving group %q also archives %d relationship(s)", state.Key.ValueString(), len(members)),
			"These relationships are in the group and will be archived with it, whether or not they are in this configuration: "+strings.Join(members, ", ")+
				".\n\nRe-creating the group later doesn't restore them; each has to be re-created too.")
	}
}

// same renaming as relationshipDefinitionState
func relationshipGroupState(ctx context.Context, schema interface{ Type() attr.Type }, objectType, key string, definition map[string]any) (tftypes.Value, error) {
	inverse, _ := definition["inverse"].(map[string]any)
	definition["relatedObjectType"] = definition["objectType"]
	definition["objectType"] = objectType
	definition["key"] = key
	definition["inverseLabel"] = inverse["label"]
	return stateFromJSON(ctx, schema, definition)
}

func (r *relationshipGroupResource) setState(ctx context.Context, state *tfsdk.State, identity *tfsdk.ResourceIdentity, known relationshipGroupModel, definition map[string]any, diags *diag.Diagnostics) {
	raw, err := relationshipGroupState(ctx, state.Schema, known.ObjectType.ValueString(), known.Key.ValueString(), definition)
	if err != nil {
		diags.AddError("Unable to map relationship group response", err.Error())
		return
	}
	state.Raw = raw
	if identity != nil {
		diags.Append(identity.Set(ctx, definitionIdentity{ObjectType: known.ObjectType, Key: known.Key})...)
	}
}

func groupChanges(plan relationshipGroupModel) map[string]any {
	changes := map[string]any{"label": plan.Label.ValueString()}
	if label := stringOrNil(plan.InverseLabel); label != nil {
		changes["inverse"] = map[string]any{"label": label}
	}
	return changes
}

// a create may restore an archived group, which would keep its old inverse label
func newGroup(plan relationshipGroupModel) map[string]any {
	definition := groupChanges(plan)
	definition["objectType"] = plan.RelatedObjectType.ValueString()
	if definition["inverse"] == nil {
		definition["inverse"] = map[string]any{"label": plan.Label.ValueString()}
	}
	return definition
}

func (r *relationshipGroupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan relationshipGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	objectType, key := plan.ObjectType.ValueString(), plan.Key.ValueString()
	restorable := func(archived map[string]any) error {
		return restoreMismatch(relationshipGroupKind, objectType, key, archived, map[string][2]any{
			"related_object_type": {archived["objectType"], plan.RelatedObjectType.ValueString()},
		})
	}
	created, err := relationshipGroupKind.create(ctx, r.client, objectType, key, newGroup(plan), restorable)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create relationship group", err.Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, plan, created, &resp.Diagnostics)
}

func (r *relationshipGroupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state relationshipGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	definition, found, err := relationshipGroupKind.read(ctx, r.client, state.ObjectType.ValueString(), state.Key.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read relationship group", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, state, definition, &resp.Diagnostics)
}

func (r *relationshipGroupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan relationshipGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	updated, err := relationshipGroupKind.write(ctx, r.client, plan.ObjectType.ValueString(), plan.Key.ValueString(), groupChanges(plan))
	if err != nil {
		resp.Diagnostics.AddError("Unable to update relationship group", err.Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, plan, updated, &resp.Diagnostics)
}

func (r *relationshipGroupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state relationshipGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := relationshipGroupKind.archive(ctx, r.client, state.ObjectType.ValueString(), state.Key.ValueString()); err != nil {
		resp.Diagnostics.AddError("Unable to archive relationship group", err.Error())
	}
}

func (r *relationshipGroupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	relationshipGroupKind.importState(ctx, r.client, builtInIsReadOnly(relationshipGroupKind.noun), req, resp)
}
