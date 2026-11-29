package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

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
	_ resource.ResourceWithConfigure   = (*objectDefinitionResource)(nil)
	_ resource.ResourceWithImportState = (*objectDefinitionResource)(nil)
	_ resource.ResourceWithIdentity    = (*objectDefinitionResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*objectDefinitionResource)(nil)
)

type objectDefinitionResource struct {
	client *apiClient
}

type objectDefinitionModel struct {
	ID            types.String `tfsdk:"id"`
	Slug          types.String `tfsdk:"slug"`
	LabelSingular types.String `tfsdk:"label_singular"`
	LabelPlural   types.String `tfsdk:"label_plural"`
	Description   types.String `tfsdk:"description"`
	Icon          types.String `tfsdk:"icon"`
	CreatedAt     types.String `tfsdk:"created_at"`
	UpdatedAt     types.String `tfsdk:"updated_at"`
}

type objectDefinitionIdentity struct {
	Slug types.String `tfsdk:"slug"`
}

type objectDefinitionResponse struct {
	ID            string  `json:"id"`
	Slug          string  `json:"slug"`
	LabelSingular string  `json:"labelSingular"`
	LabelPlural   *string `json:"labelPlural"`
	Description   *string `json:"description"`
	Icon          *string `json:"icon"`
	Archived      bool    `json:"archived"`
	CreatedAt     string  `json:"createdAt"`
	UpdatedAt     string  `json:"updatedAt"`
}

func (o objectDefinitionResponse) model() objectDefinitionModel {
	// other writers can store "", which config can't express
	if o.Description != nil && *o.Description == "" {
		o.Description = nil
	}
	return objectDefinitionModel{
		ID:            types.StringValue(o.ID),
		Slug:          types.StringValue(o.Slug),
		LabelSingular: types.StringValue(o.LabelSingular),
		LabelPlural:   types.StringPointerValue(o.LabelPlural),
		Description:   types.StringPointerValue(o.Description),
		Icon:          types.StringPointerValue(o.Icon),
		CreatedAt:     types.StringValue(o.CreatedAt),
		UpdatedAt:     types.StringValue(o.UpdatedAt),
	}
}

func getObjectDefinition(ctx context.Context, client *apiClient, slug string) (objectDefinitionResponse, error) {
	var definition objectDefinitionResponse
	raw, err := objectTypeSettings(client, slug).send(ctx, nil)
	if err != nil {
		return definition, err
	}
	return definition, json.Unmarshal(raw, &definition)
}

func archivedObjectType(ctx context.Context, client *apiClient, objectTypes ...string) string {
	for _, objectType := range objectTypes {
		if !customObjectSlug.MatchString(objectType) {
			continue
		}
		raw, err := client.cachedGet(ctx, "settings "+objectType, objectTypeSettings(client, objectType))
		if err != nil {
			continue
		}
		var definition objectDefinitionResponse
		if json.Unmarshal([]byte(raw), &definition) == nil && definition.Archived {
			return objectType
		}
	}
	return ""
}

// The definitions that archiving the object type puts out of reach without archiving them,
// and that restoring it brings back; built-in ($) ones aren't terraform's concern.
func customDefinitionsOf(ctx context.Context, client *apiClient, slug string) (count int, summary string) {
	definitions, err := getDefinitions(ctx, client, slug)
	if err != nil {
		return 0, ""
	}
	var lines []string
	for _, kind := range []definitionKind{attributeDefinitionKind, relationshipDefinitionKind, relationshipGroupKind} {
		section, _ := definitions[kind.section].(map[string]any)
		var keys []string
		for _, key := range slices.Sorted(maps.Keys(section)) {
			definition, _ := section[key].(map[string]any)
			if !strings.HasPrefix(key, "$") && definition["archived"] != true {
				keys = append(keys, key)
			}
		}
		if len(keys) > 0 {
			count += len(keys)
			lines = append(lines, fmt.Sprintf("- %ss: %s", kind.noun, strings.Join(keys, ", ")))
		}
	}
	return count, strings.Join(lines, "\n")
}

type notBlank struct{}

func (notBlank) Description(context.Context) string { return "must not be blank" }
func (v notBlank) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (notBlank) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if trimLikeAPI(req.ConfigValue.ValueString()) == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Blank value", "Give it at least one character that isn't whitespace.")
	}
}

// the API accepts these as slugs, but everywhere else reads them as the built-in object types
type notBuiltInObjectName struct{}

func (notBuiltInObjectName) Description(context.Context) string {
	return "must not be the name of a built-in object type"
}
func (v notBuiltInObjectName) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (notBuiltInObjectName) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if value := req.ConfigValue.ValueString(); slices.Contains(objectTypeAliases, value) {
		resp.Diagnostics.AddAttributeError(req.Path, "Slug is the name of a built-in object type",
			fmt.Sprintf("%q refers to the built-in %s everywhere an object type is named, so a custom object type with this slug couldn't be given fields or relationships. Choose another slug.", value, "$"+value))
	}
}

func newObjectDefinitionResource() resource.Resource {
	return &objectDefinitionResource{}
}

func (r *objectDefinitionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_object_definition"
}

func (r *objectDefinitionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *objectDefinitionResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = identityschema.Schema{
		Attributes: map[string]identityschema.Attribute{
			"slug": identityschema.StringAttribute{RequiredForImport: true, Description: "Slug of the custom object type."},
		},
	}
}

func (r *objectDefinitionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}

	resp.Schema = schema.Schema{
		Description: "A custom object type. Requires the custom objects entitlement. " +
			"Destroying it archives the type and its lists but keeps its records. Its fields, relationships and groups are hidden with it, not archived. " +
			"Creating the same slug again restores the type with its records and whichever of those definitions were not archived themselves, but not its lists.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "ID of the object type.", PlanModifiers: keep},
			"slug": schema.StringAttribute{
				Required: true,
				Description: "Slug of the object type, unique in the workspace and used in API paths: lowercase letters and digits separated by single hyphens. " +
					"Changing it archives this type and creates another.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{
					stringvalidator.RegexMatches(customObjectSlug, "must be lowercase letters and digits separated by single hyphens, such as `channel-partner`"),
					notBuiltInObjectName{},
				},
			},
			"label_singular": schema.StringAttribute{
				Required:    true,
				Description: "Singular display label.",
				Validators:  []validator.String{notBlank{}, noSurroundingSpace{}},
			},
			"label_plural": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "Plural display label. When unset, the API pluralizes `label_singular` on creation, " +
					"and afterwards keeps whatever value the type has, including edits made in the app.",
				PlanModifiers: keep,
				// a blank one is replaced with the default on create and refused on update
				Validators: []validator.String{notBlank{}, noSurroundingSpace{}},
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Description: "Description of the object type. Removing it clears the description.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"icon": schema.StringAttribute{
				Optional:    true,
				Description: "Display icon name, such as `Teams` or `Briefcase`. Removing it restores the default icon.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"created_at": schema.StringAttribute{Computed: true, Description: "When the object type was created, as an ISO 8601 timestamp.", PlanModifiers: keep},
			"updated_at": schema.StringAttribute{Computed: true, Description: "When the object type was last changed, as an ISO 8601 timestamp."},
		},
	}
}

// Archiving the type takes its fields, relationships and groups out of reach without
// archiving them, including ones terraform doesn't manage, and nothing in the plan shows that.
func (r *objectDefinitionResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.client == nil || req.State.Raw.IsNull() {
		return
	}
	var plan, state objectDefinitionModel
	if req.State.Get(ctx, &state).HasError() {
		return
	}
	if !req.Plan.Raw.IsNull() {
		if req.Plan.Get(ctx, &plan).HasError() || plan.Slug.IsUnknown() || plan.Slug.Equal(state.Slug) {
			return
		}
	}
	slug := state.Slug.ValueString()
	count, summary := customDefinitionsOf(ctx, r.client, slug)
	if count == 0 {
		return
	}
	resp.Diagnostics.AddWarning(fmt.Sprintf("Archiving object type %q hides %d definition(s) without archiving them", slug, count),
		"Unless this run archives them first, these stay as they are, out of reach, whether or not they are in this configuration:\n"+summary+
			fmt.Sprintf("\n\nThey come back, active, if %q is created again. To remove them for good, destroy them before the object type, "+
				"which terraform does by itself when they refer to this resource's slug instead of repeating it.", slug))
}

func (r *objectDefinitionResource) setState(ctx context.Context, state *tfsdk.State, identity *tfsdk.ResourceIdentity, definition objectDefinitionResponse, diags *diag.Diagnostics) {
	diags.Append(state.Set(ctx, definition.model())...)
	if identity != nil {
		diags.Append(identity.Set(ctx, objectDefinitionIdentity{Slug: types.StringValue(definition.Slug)})...)
	}
}

func alreadyExists(slug string) error {
	return keyTakenError{fmt.Errorf("There is already a custom object type %q. %s, or choose another slug.", slug, takenAdvice(fmt.Sprintf("'%s'", slug)))}
}

func (r *objectDefinitionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan objectDefinitionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	slug := plan.Slug.ValueString()
	body := map[string]any{
		"slug":          slug,
		"labelSingular": plan.LabelSingular.ValueString(),
		"labelPlural":   stringOrNil(plan.LabelPlural),
		"description":   stringOrNil(plan.Description),
		"icon":          stringOrNil(plan.Icon),
	}
	restoring := false
	created, err := retryingWhileTaken(ctx, r.client, func() (objectDefinitionResponse, error) {
		var created objectDefinitionResponse
		existing, err := getObjectDefinition(ctx, r.client, slug)
		if err != nil && !isNotFound(err) {
			return created, describeAPIError(err)
		}
		restoring = err == nil
		if restoring && !existing.Archived {
			return created, alreadyExists(slug)
		}
		raw, err := r.client.postRetryingRateLimits(ctx, objectTypeCreate(r.client), body)
		if statusOf(err) == http.StatusConflict {
			// created by someone else since the check above
			return created, alreadyExists(slug)
		}
		if err == nil {
			err = json.Unmarshal(raw, &created)
		}
		return created, err
	})
	if err != nil {
		resp.Diagnostics.AddError("Unable to create object definition", err.Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, created, &resp.Diagnostics)
	if restoring {
		warnRestored(ctx, r.client, slug, &resp.Diagnostics)
	}
}

// said even when no definitions come back: the ID and records are the archived type's
func warnRestored(ctx context.Context, client *apiClient, slug string, diags *diag.Diagnostics) {
	detail := "The slug belonged to an archived object type, so it was restored with its ID and records instead of created empty."
	if count, summary := customDefinitionsOf(ctx, client, slug); count > 0 {
		detail += fmt.Sprintf(" These %d definition(s) were never archived themselves and are active again:\n", count) + summary +
			"\n\nAny that this configuration declares but terraform reports as already existing need importing; any it doesn't declare stay unmanaged."
	}
	diags.AddWarning(fmt.Sprintf("Restored archived object type %q", slug), detail)
}

func (r *objectDefinitionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state objectDefinitionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	definition, err := getObjectDefinition(ctx, r.client, state.Slug.ValueString())
	if isNotFound(err) || (err == nil && definition.Archived) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read object definition", describeAPIError(err).Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, definition, &resp.Diagnostics)
}

func (r *objectDefinitionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, config objectDefinitionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// the API leaves omitted fields unchanged and clears those sent as null
	body := map[string]any{
		"labelSingular": plan.LabelSingular.ValueString(),
		"description":   stringOrNil(plan.Description),
		"icon":          stringOrNil(plan.Icon),
	}
	// null would clear the plural rather than restore the default, so an unset one is left alone
	if !config.LabelPlural.IsNull() {
		body["labelPlural"] = config.LabelPlural.ValueString()
	}
	raw, err := r.client.postRetryingRateLimits(ctx, objectTypeUpdate(r.client, plan.Slug.ValueString()), body)
	var updated objectDefinitionResponse
	if err == nil {
		err = json.Unmarshal(raw, &updated)
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to update object definition", err.Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, updated, &resp.Diagnostics)
}

func (r *objectDefinitionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state objectDefinitionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.client.deleteRetryingRateLimits(ctx, objectTypeArchive(r.client, state.Slug.ValueString()))
	if err != nil && !isNotFound(err) {
		resp.Diagnostics.AddError("Unable to archive object definition", describeAPIError(err).Error())
	}
}

// Checked against the API so a bad import fails here with the reason, instead of
// terraform's generic "non-existent remote object".
func (r *objectDefinitionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	slug := req.ID
	if slug == "" && req.Identity != nil && !req.Identity.Raw.IsNull() {
		var identity objectDefinitionIdentity
		resp.Diagnostics.Append(req.Identity.Get(ctx, &identity)...)
		if resp.Diagnostics.HasError() {
			return
		}
		slug = identity.Slug.ValueString()
	}
	if slug == "" {
		resp.Diagnostics.AddError("Invalid import ID", "Expected the slug of a custom object type, for example `partner`.")
		return
	}
	definition, err := getObjectDefinition(ctx, r.client, slug)
	switch {
	case isNotFound(err) && strings.HasPrefix(slug, "$"):
		resp.Diagnostics.AddError("Can't be managed", fmt.Sprintf("%s is a built-in object type. Only custom object types can be imported; its fields and relationships can be, with object_type = %q.", slug, slug))
	case isNotFound(err):
		resp.Diagnostics.AddError("Nothing to import", fmt.Sprintf("There is no custom object type with the slug %q.", slug))
	case err != nil:
		resp.Diagnostics.AddError("Unable to read object definition", describeAPIError(err).Error())
	case definition.Archived:
		resp.Diagnostics.AddError("Nothing to import", fmt.Sprintf(
			"The custom object type %q is archived. Remove the import block and run `terraform apply`: creating it again restores it.", slug))
	}
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("slug"), slug)...)
	if resp.Identity != nil {
		resp.Diagnostics.Append(resp.Identity.Set(ctx, objectDefinitionIdentity{Slug: types.StringValue(slug)})...)
	}
}
