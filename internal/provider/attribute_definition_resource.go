package provider

import (
	"context"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/numberplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

var (
	_ resource.ResourceWithConfigure      = (*attributeDefinitionResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*attributeDefinitionResource)(nil)
	_ resource.ResourceWithImportState    = (*attributeDefinitionResource)(nil)
	_ resource.ResourceWithIdentity       = (*attributeDefinitionResource)(nil)
	_ resource.ResourceWithValidateConfig = (*attributeDefinitionResource)(nil)
)

var (
	fieldValueTypes = []string{
		"ADDRESS", "CHECKBOX", "CURRENCY", "DATE", "DATETIME", "EMAIL", "FULL_NAME",
		"MULTI_SELECT", "NUMBER", "SINGLE_SELECT", "SOCIAL_HANDLE", "TELEPHONE", "TEXT", "URL",
	}
	optionColors     = []string{"RED", "ORANGE", "YELLOW", "LIME", "GREEN", "BLUE", "INDIGO", "PURPLE", "COPPER", "GRAY"}
	handleServices   = []string{"TWITTER", "LINKEDIN", "FACEBOOK", "INSTAGRAM"}
	uniqueFieldTypes = []string{"TEXT", "NUMBER", "EMAIL", "TELEPHONE", "URL", "SOCIAL_HANDLE"}
	uniquePath       = path.Root("type_configuration").AtName("unique")
)

// Built-in fields Lightfield calculates from a record's synced activity. Every custom object type
// has them, archived until turned on, so a block with one of these keys restores it rather than
// creating a field. Built-in object types have nothing stored under these keys to manage.
var summaryFieldValueTypes = map[string]string{
	"$interactionCount":  "NUMBER",
	"$lastInteractionAt": "DATETIME",
	"$nextInteractionAt": "DATETIME",
}

func isSummaryField(objectType types.String, key types.String) bool {
	_, summary := summaryFieldValueTypes[key.ValueString()]
	return summary && !slices.Contains(builtInObjectTypes, objectType.ValueString())
}

type attributeDefinitionResource struct {
	client *apiClient
}

type attributeDefinitionModel struct {
	ID                types.String `tfsdk:"id"`
	ObjectType        types.String `tfsdk:"object_type"`
	Key               types.String `tfsdk:"key"`
	Label             types.String `tfsdk:"label"`
	Description       types.String `tfsdk:"description"`
	ValueType         types.String `tfsdk:"value_type"`
	AIFillable        types.String `tfsdk:"ai_fillable"`
	AIFillablePrompt  types.String `tfsdk:"ai_fillable_prompt"`
	Formula           types.String `tfsdk:"formula"`
	FormulaRendered   types.String `tfsdk:"formula_rendered"`
	ValueSource       types.String `tfsdk:"value_source"`
	TypeConfiguration types.Object `tfsdk:"type_configuration"`
	Required          types.Bool   `tfsdk:"required"`
}

type typeConfigurationModel struct {
	Options        types.List   `tfsdk:"options"`
	Currency       types.String `tfsdk:"currency"`
	DecimalPlaces  types.Number `tfsdk:"decimal_places"`
	Unique         types.Bool   `tfsdk:"unique"`
	MultipleValues types.Bool   `tfsdk:"multiple_values"`
	HandleService  types.String `tfsdk:"handle_service"`
}

type selectOptionModel struct {
	ID          types.String `tfsdk:"id"`
	Label       types.String `tfsdk:"label"`
	Description types.String `tfsdk:"description"`
	Color       types.String `tfsdk:"color"`
}

func newAttributeDefinitionResource() resource.Resource {
	return &attributeDefinitionResource{}
}

func (r *attributeDefinitionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_attribute_definition"
}

func (r *attributeDefinitionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *attributeDefinitionResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = definitionIdentitySchema()
}

func (r *attributeDefinitionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keepString := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	replaceString := []planmodifier.String{stringplanmodifier.RequiresReplace()}

	resp.Schema = schema.Schema{
		Description: "A field on an object type. Destroying it archives the field; its key stays taken by a field of this type.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "ID of the field.",
				PlanModifiers: keepString,
			},
			"object_type": schema.StringAttribute{
				Required:      true,
				Description:   "`$account`, `$contact`, `$opportunity`, or the slug of a custom object.",
				Validators:    []validator.String{bareBuiltInObjectType{}},
				PlanModifiers: replaceString,
			},
			"key": schema.StringAttribute{
				Required: true,
				Description: "For a new field, use up to 255 lowercase letters and digits separated by single hyphens. Keys starting with `$` are reserved for built-in fields. " +
					"Use the exact `$key` of a supported `SYSTEM` field to restore it. Changing the key replaces the resource and archives the original field.",
				PlanModifiers: replaceString,
			},
			"label": schema.StringAttribute{
				Required:    true,
				Description: "Display name of the field," + labelRule,
				Validators:  labelValidators,
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Description: "Description of the field. Leave out for none; an empty string isn't accepted.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"value_type": schema.StringAttribute{
				Required:    true,
				Description: "Data type of the field. Can't be changed once the field exists. " + oneOfText(fieldValueTypes),
				Validators:  []validator.String{stringvalidator.OneOf(fieldValueTypes...)},
			},
			"ai_fillable": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Whether AI fills this field automatically (`ON`), only suggests values (`SUGGEST`), or leaves it alone (`OFF`). A calculated field can't turn it on.",
				Validators:    []validator.String{stringvalidator.OneOf("ON", "SUGGEST", "OFF")},
				PlanModifiers: keepString,
			},
			"ai_fillable_prompt": schema.StringAttribute{
				Optional:    true,
				Description: "Instructions AI follows when filling this field. Leave out for none; an empty string isn't accepted.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"formula": schema.StringAttribute{
				Optional: true,
				Description: "Formula of a calculated field. Omit it for `SYSTEM` fields. A field can't switch between calculated and entered once it exists. " +
					"Reference another managed field as `{attr:${lightfield_attribute_definition.other.key}}` so it is created first.",
			},
			"formula_rendered": schema.StringAttribute{
				Computed:    true,
				Description: "The formula as the API prints it back.",
			},
			"value_source": schema.StringAttribute{
				Computed:      true,
				Description:   "How the field gets its values. Users enter `MANUAL` values, a `formula` calculates `COMPUTED` values, and Lightfield maintains read-only `SYSTEM` values. Terraform can only restore or archive a `SYSTEM` field.",
				PlanModifiers: keepString,
			},
			"required": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Description: "Whether a record must have a value in this field to be created or saved. Needs the validation rules entitlement, and can't be set on calculated fields. " +
					"Omit it to keep the current setting. Set false to make an ordinary field optional. For `SYSTEM` fields, manage requirements through validation rules.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"type_configuration": schema.SingleNestedAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Settings specific to the value type. Setting one the type doesn't support is an error.",
				PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
				Attributes: map[string]schema.Attribute{
					"options": schema.ListNestedAttribute{
						Optional:      true,
						Computed:      true,
						Description:   "Full option list of a `SINGLE_SELECT` or `MULTI_SELECT` field, in display order. Options left out are removed, which clears them from records.",
						PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"id": schema.StringAttribute{
									Required: true,
									Description: "Identity of the option, chosen once: `opt_` followed by lowercase letters and digits separated by single hyphens or underscores, up to 255 characters in all and not starting with `opt_opt_`. " +
										"Records hold this, so the label can change freely; changing the ID removes the option and adds another.",
									Validators: []validator.String{stringvalidator.RegexMatches(
										regexp.MustCompile(`^opt_`), "must start with `opt_`",
									)},
								},
								"label": schema.StringAttribute{
									Required:    true,
									Description: "Display name of the option, unique within the field regardless of case," + labelRule,
									Validators:  labelValidators,
								},
								"description": schema.StringAttribute{
									Optional:    true,
									Description: "Description of the option. Leave out for none; an empty string isn't accepted.",
									Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
								},
								"color": schema.StringAttribute{
									Optional:    true,
									Computed:    true,
									Default:     stringdefault.StaticString("GRAY"),
									Description: "Color the option is displayed in, `GRAY` by default. " + oneOfText(optionColors),
									Validators:  []validator.String{stringvalidator.OneOf(optionColors...)},
								},
							},
						},
					},
					"currency": schema.StringAttribute{
						Optional:      true,
						Computed:      true,
						Description:   "ISO 4217 code, for `CURRENCY` fields.",
						PlanModifiers: keepString,
					},
					"decimal_places": schema.NumberAttribute{
						Optional:      true,
						Computed:      true,
						Description:   "Whole number from 0 to 10, for `NUMBER` and `CURRENCY` fields. Can't be unset once set.",
						Validators:    []validator.Number{wholeNumber{}, numberBetween{0, 10}},
						PlanModifiers: []planmodifier.Number{numberplanmodifier.UseStateForUnknown()},
					},
					"unique": schema.BoolAttribute{
						Optional: true,
						Computed: true,
						Description: "Require unique values on a `" + strings.Join(uniqueFieldTypes, "`, `") + "` field. " +
							"You can enable uniqueness only when creating a custom field in a workspace with unique fields enabled. " +
							"Set `false` to disable uniqueness permanently, or omit to keep the current setting. " +
							"Calculated fields can't be unique. Built-in fields keep their original setting.",
						PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
					},
					"multiple_values": schema.BoolAttribute{
						Optional:      true,
						Computed:      true,
						Description:   "For `EMAIL`, `TELEPHONE` and `URL` fields.",
						PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
					},
					"handle_service": schema.StringAttribute{
						Optional:      true,
						Computed:      true,
						Description:   "For `SOCIAL_HANDLE` fields. " + oneOfText(handleServices),
						Validators:    []validator.String{stringvalidator.OneOf(handleServices...)},
						PlanModifiers: keepString,
					},
				},
			},
		},
	}
}

func (r *attributeDefinitionResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config attributeDefinitionModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var unique types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, uniquePath, &unique)...)
	if !unique.IsNull() && !unique.IsUnknown() {
		if isSet(config.ValueType) && !slices.Contains(uniqueFieldTypes, config.ValueType.ValueString()) {
			resp.Diagnostics.AddAttributeError(uniquePath, "This field type doesn't support uniqueness",
				"Remove `unique`. Supported field types are "+strings.Join(uniqueFieldTypes, ", ")+".")
		}
		if unique.ValueBool() && isSet(config.Formula) {
			resp.Diagnostics.AddAttributeError(uniquePath, "Calculated fields can't be unique",
				"Remove `unique` or set it to false.")
		}
	}
	options, _ := selectOptionsAt(ctx, req.Config)
	labels := map[string]bool{}
	for i, option := range options {
		if !isSet(option.Label) {
			continue
		}
		label := strings.ToLower(trimLikeAPI(option.Label.ValueString()))
		if labels[label] {
			resp.Diagnostics.AddAttributeError(optionsPath.AtListIndex(i).AtName("label"), "Duplicate option label",
				fmt.Sprintf("Two options are labelled %q. Labels are compared without regard to case.", option.Label.ValueString()))
		}
		labels[label] = true
	}

	checkSummaryFieldConfig(config, &resp.Diagnostics)

	// The API writes the field before it refuses `required`, which would leave it created but not
	// in state, so these are refused before anything is sent.
	switch {
	case config.Required.IsNull():
	case !config.Formula.IsNull():
		resp.Diagnostics.AddAttributeError(path.Root("required"), "Calculated fields can't be required",
			"Remove `required`: a field with a formula always has its calculated value.")
	case config.ValueType.ValueString() == "CHECKBOX" && config.Required.ValueBool():
		resp.Diagnostics.AddAttributeError(path.Root("required"), "Checkbox fields can't be required",
			"An unchecked box is a value too. To insist on a checked box, use a lightfield_validation_rule.")
	}
}

// A summary field's values and settings are Lightfield's: a block turns it on, and every other
// setting it gives is checked against what is stored (see summaryFieldMismatches).
func checkSummaryFieldConfig(config attributeDefinitionModel, diags *diag.Diagnostics) {
	key := config.Key.ValueString()
	valueType, summary := summaryFieldValueTypes[key]
	if !summary || config.Key.IsUnknown() {
		return
	}
	if slices.Contains(builtInObjectTypes, config.ObjectType.ValueString()) {
		diags.AddAttributeError(path.Root("key"), "This SYSTEM field requires a custom object",
			fmt.Sprintf("%s has no SYSTEM field %q to restore. Use a custom object's slug as object_type.", config.ObjectType.ValueString(), key))
		return
	}
	if !config.ValueType.IsUnknown() && config.ValueType.ValueString() != valueType {
		diags.AddAttributeError(path.Root("value_type"), "Wrong value type for a SYSTEM field",
			fmt.Sprintf("%q is a %s field. Set value_type = %q.", key, valueType, valueType))
	}
	if !config.Formula.IsNull() {
		diags.AddAttributeError(path.Root("formula"), "SYSTEM fields cannot have a formula",
			fmt.Sprintf("Lightfield maintains the values of %q. Remove formula.", key))
	}
}

func (r *attributeDefinitionResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan, state attributeDefinitionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	// a new key or object type is a different field, with nothing to carry over
	creating := req.State.Raw.IsNull() || !plan.ObjectType.Equal(state.ObjectType) || !plan.Key.Equal(state.Key)
	summary := isSummaryField(plan.ObjectType, plan.Key)
	if plan.Key.IsUnknown() && isSummaryField(state.ObjectType, state.Key) {
		refuseUnverifiedSummaryReplacement(&resp.Diagnostics)
		return
	}
	if summary {
		r.checkSummaryFieldPlan(ctx, req, resp, state, creating)
	} else if creating {
		checkNewKey(&resp.Diagnostics, plan.Key, attributeDefinitionKind)
	}
	checkNewOptionIDs(ctx, req, &resp.Diagnostics, creating)
	// the API keeps AI fill on a calculated field that already has it, but won't turn it on
	if aiFill := plan.AIFillable.ValueString(); !plan.Formula.IsNull() && (aiFill == "ON" || aiFill == "SUGGEST") && (creating || !plan.AIFillable.Equal(state.AIFillable)) {
		resp.Diagnostics.AddAttributeError(path.Root("ai_fillable"), "Calculated fields can't turn on AI fill",
			"A field with a formula always has its calculated value. Set ai_fillable = \"OFF\" or leave it out.")
	}
	if creating {
		return
	}

	var unique, previous types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, uniquePath, &unique)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, uniquePath, &previous)...)
	if !unique.IsNull() && !unique.IsUnknown() && unique.ValueBool() != previous.ValueBool() {
		switch {
		case strings.HasPrefix(plan.Key.ValueString(), "$"):
			resp.Diagnostics.AddAttributeError(uniquePath, "Built-in fields keep their uniqueness setting",
				"Omit `unique` to keep the setting Lightfield manages.")
		case unique.ValueBool():
			resp.Diagnostics.AddAttributeError(uniquePath, "Uniqueness can only be enabled on a new field",
				"Omit `unique` or choose a new key. Reusing the key restores the existing field.")
		default:
			resp.Diagnostics.AddAttributeWarning(uniquePath, "Disabling uniqueness is permanent",
				"This field will accept duplicate values. You can't turn uniqueness back on for this key.")
		}
	}

	// destroy-and-recreate can't change these: the archived field is restored under the same key
	if !summary {
		refuseChange(&resp.Diagnostics, "value_type", plan.ValueType, state.ValueType, attributeDefinitionKind.noun)
	}
	if !plan.Formula.IsUnknown() && plan.Formula.IsNull() != state.Formula.IsNull() {
		detail := "The existing field has entered values, so it can't take a formula. Remove formula, or use a different key to create a calculated field."
		if !state.Formula.IsNull() {
			detail = fmt.Sprintf("The existing field is calculated. Keep its formula (currently %q), or use a different key to create a field with entered values.", state.FormulaRendered.ValueString())
		}
		resp.Diagnostics.AddAttributeError(path.Root("formula"), "A field can't switch between calculated and entered", detail)
	}
	if resp.Diagnostics.HasError() {
		return
	}

	r.warnAboutRemovedOptions(ctx, req, resp, plan.Key.ValueString())

	if plan.Formula.Equal(state.Formula) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("formula_rendered"), state.FormulaRendered)...)
	}

}

func refuseUnverifiedSummaryReplacement(diags *diag.Diagnostics) {
	diags.AddError("Cannot verify the replacement field",
		"Terraform could archive the current field before checking its replacement. Make sure the destination object exists and the field settings are known at plan time, or add the new field in a separate resource and apply before removing the original.")
}

// Nothing but `archived` is ever written to a summary field, so everything else a block sets
// has to match what is stored: a new block is checked against the stored field it would turn
// on, and an existing one against its state.
func (r *attributeDefinitionResource) checkSummaryFieldPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse, state attributeDefinitionModel, creating bool) {
	// Terraform can archive the current field first, even with an unchanged key and object
	// type. It doesn't tell the provider about -replace or replace_triggered_by.
	existing := !req.State.Raw.IsNull()
	if existing {
		if r.client == nil || !req.Config.Raw.IsFullyKnown() {
			refuseUnverifiedSummaryReplacement(&resp.Diagnostics)
			return
		}
		// Archiving needs config:delete, but restoring the replacement needs config:update.
		if len(r.client.scopes) > 0 && !slices.Contains(r.client.scopes, "config:update") {
			resp.Diagnostics.AddError("Cannot verify the replacement field",
				"The API key lacks config:update. Terraform could archive the current field and then fail to restore its replacement. Grant config:update before planning this SYSTEM field.")
			return
		}
	}
	var config attributeDefinitionModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	stored := state
	if creating {
		// an unknown object type, or one this apply creates, is checked when the field is turned on
		if r.client == nil || config.ObjectType.IsUnknown() || config.Key.IsUnknown() {
			return
		}
		objectType, key := config.ObjectType.ValueString(), config.Key.ValueString()
		definitions, err := getDefinitions(ctx, r.client, objectType)
		if isNotFound(err) {
			if existing {
				refuseUnverifiedSummaryReplacement(&resp.Diagnostics)
			}
			return
		}
		if err != nil {
			resp.Diagnostics.AddError("Unable to read field definitions", err.Error())
			return
		}
		field, found := attributeDefinitionKind.find(definitions, key)
		if err := summaryFieldProblem(objectType, key, field, found); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("key"), "Cannot restore this SYSTEM field", err.Error())
			return
		}
		// A new block may take over a field from another block being removed in this apply.
		if existing && field["archived"] != true {
			resp.Diagnostics.AddAttributeError(path.Root("key"), "SYSTEM field is already enabled", fmt.Sprintf(
				"%q on %s is already enabled. Terraform could archive the current field and then fail to restore this one. Import %q into a block of its own, or remove the block that manages it and apply before replacing the current field.",
				key, objectType, objectType+"/"+key))
			return
		}
		if stored, err = summaryFieldModel(ctx, tfsdk.State{Schema: req.Plan.Schema}, config, field); err != nil {
			resp.Diagnostics.AddError("Unable to map field definition response", err.Error())
			return
		}
	}
	if existing {
		checkReplacementObjectType(ctx, r.client, config.ObjectType.ValueString(), &resp.Diagnostics)
	}
	for _, mismatch := range summaryFieldMismatches(config, stored) {
		advice := "Set it to match."
		if mismatch.unsetKeepsStored {
			advice = "Set it to match, or leave it out."
		}
		resp.Diagnostics.AddAttributeError(mismatch.at, "Setting differs from the SYSTEM field", fmt.Sprintf(
			"The settings for %q are read-only. %s. %s", config.Key.ValueString(), mismatch, advice))
	}
}

// Restoring the field calls waitForObjectTypes. Check its prerequisites before Terraform
// can archive the current field.
func checkReplacementObjectType(ctx context.Context, client *apiClient, objectType string, diags *diag.Diagnostics) {
	if !customObjectSlug.MatchString(objectType) {
		return
	}
	definition, err := getObjectDefinition(ctx, client, objectType)
	var problem string
	switch {
	case isNotFound(err):
		problem = fmt.Sprintf("There is no custom object type %q.", objectType)
	case err != nil:
		problem = fmt.Sprintf("Unable to read the custom object type %q. Reading its settings needs config:read. %s", objectType, describeAPIError(err))
	case definition.Archived:
		problem = fmt.Sprintf("The custom object type %q is archived.", objectType)
	default:
		return
	}
	diags.AddAttributeError(path.Root("object_type"), "Cannot verify the replacement field", problem+
		" Terraform could archive the current field before restoring its replacement. Make sure the object type is active and readable before planning this field.")
}

// nil when the stored definition is a summary field that can be turned on
func summaryFieldProblem(objectType, key string, stored map[string]any, found bool) error {
	switch {
	case !found:
		return fmt.Errorf("%s has no SYSTEM field %q to restore", objectType, key)
	case stored["id"] == nil || stored["valueSource"] != "SYSTEM":
		return fmt.Errorf("%q on %s isn't a restorable SYSTEM field", key, objectType)
	}
	return nil
}

// the stored definition as state would hold it, so it compares with a block's settings; shape
// carries the resource schema
func summaryFieldModel(ctx context.Context, shape tfsdk.State, known attributeDefinitionModel, field map[string]any) (attributeDefinitionModel, error) {
	var stored attributeDefinitionModel
	raw, err := attributeDefinitionState(ctx, shape.Schema, known, maps.Clone(field))
	if err != nil {
		return stored, err
	}
	shape.Raw = raw
	if diags := shape.Get(ctx, &stored); diags.HasError() {
		return stored, fmt.Errorf("%v", diags)
	}
	return stored, nil
}

type summaryFieldMismatch struct {
	at                 path.Path
	stored, configured string
	unsetKeepsStored   bool
}

func (m summaryFieldMismatch) String() string {
	return fmt.Sprintf("%s is %s there and %s in this configuration", m.at, m.stored, m.configured)
}

// A setting the block leaves out keeps what is stored. description and ai_fillable_prompt have
// no stored default, so leaving them out says the field has none.
func summaryFieldMismatches(configured, stored attributeDefinitionModel) []summaryFieldMismatch {
	var mismatches []summaryFieldMismatch
	compare := func(at path.Path, configured, stored attr.Value, unsetKeepsStored bool) {
		if configured.IsUnknown() || (unsetKeepsStored && configured.IsNull()) || (stored != nil && configured.Equal(stored)) {
			return
		}
		mismatches = append(mismatches, summaryFieldMismatch{at: at, stored: describeAttr(stored), configured: describeAttr(configured), unsetKeepsStored: unsetKeepsStored})
	}
	compare(path.Root("value_type"), configured.ValueType, stored.ValueType, false)
	compare(path.Root("label"), configured.Label, stored.Label, false)
	compare(path.Root("description"), configured.Description, stored.Description, false)
	compare(path.Root("ai_fillable"), configured.AIFillable, stored.AIFillable, true)
	compare(path.Root("ai_fillable_prompt"), configured.AIFillablePrompt, stored.AIFillablePrompt, false)
	compare(path.Root("required"), configured.Required, stored.Required, true)
	if !configured.TypeConfiguration.IsNull() && !configured.TypeConfiguration.IsUnknown() {
		settings, storedSettings := configured.TypeConfiguration.Attributes(), stored.TypeConfiguration.Attributes()
		for _, name := range slices.Sorted(maps.Keys(settings)) {
			compare(path.Root("type_configuration").AtName(name), settings[name], storedSettings[name], true)
		}
	}
	return mismatches
}

func describeAttr(value attr.Value) string {
	if value == nil || value.IsNull() {
		return "not set"
	}
	return value.String()
}

// What the API takes as the ID of an option it creates; options already in state may have older shapes.
func checkNewOptionIDs(ctx context.Context, req resource.ModifyPlanRequest, diags *diag.Diagnostics, creating bool) {
	planned, _ := selectOptionsAt(ctx, req.Plan)
	var existing []selectOptionModel
	if !creating {
		existing, _ = selectOptionsAt(ctx, req.State)
	}
	for i, option := range planned {
		id := option.ID.ValueString()
		if option.ID.IsUnknown() || slices.ContainsFunc(existing, func(held selectOptionModel) bool { return held.ID.Equal(option.ID) }) {
			continue
		}
		// the API strips one opt_ to store it, and lists it with one
		if !newOptionID.MatchString(id) || strings.HasPrefix(id, "opt_opt_") || len(id) > maxNameLength {
			diags.AddAttributeError(optionsPath.AtListIndex(i).AtName("id"), "Not a valid ID for a new option",
				fmt.Sprintf("%q would be a new option. Use opt_ followed by lowercase letters and digits separated by single hyphens or underscores, up to %d characters in all, not starting with opt_opt_.", id, maxNameLength))
		}
	}
}

var newOptionID = regexp.MustCompile(`^opt_[a-z0-9]+(?:[-_][a-z0-9]+)*$`)

type numberBetween struct{ min, max int64 }

func (v numberBetween) Description(context.Context) string {
	return fmt.Sprintf("must be from %d to %d", v.min, v.max)
}
func (v numberBetween) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }
func (v numberBetween) ValidateNumber(_ context.Context, req validator.NumberRequest, resp *validator.NumberResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if value := req.ConfigValue.ValueBigFloat(); value.Cmp(big.NewFloat(float64(v.min))) < 0 || value.Cmp(big.NewFloat(float64(v.max))) > 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Out of range", fmt.Sprintf("Must be from %d to %d, got %s.", v.min, v.max, value.Text('f', -1)))
	}
}

// Int64Attribute turns a fraction in config into a framework error that blames the provider
type wholeNumber struct{}

func (wholeNumber) Description(context.Context) string         { return "must be a whole number" }
func (wholeNumber) MarkdownDescription(context.Context) string { return "must be a whole number" }
func (wholeNumber) ValidateNumber(_ context.Context, req validator.NumberRequest, resp *validator.NumberResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if value := req.ConfigValue.ValueBigFloat(); !value.IsInt() {
		resp.Diagnostics.AddAttributeError(req.Path, "Not a whole number", fmt.Sprintf("Must be a whole number, got %s.", value.Text('f', -1)))
	}
}

var optionsPath = path.Root("type_configuration").AtName("options")

func selectOptionsAt(ctx context.Context, source interface {
	GetAttribute(context.Context, path.Path, any) diag.Diagnostics
}) ([]selectOptionModel, bool) {
	var list types.List
	var options []selectOptionModel
	if source.GetAttribute(ctx, optionsPath, &list).HasError() || list.IsNull() || list.IsUnknown() {
		return nil, false
	}
	return options, !list.ElementsAs(ctx, &options, false).HasError()
}

// Terraform shows a list change position by position, so an insert or reorder reads as
// every later option changing ID. This says outright which options really go away.
func (r *attributeDefinitionResource) warnAboutRemovedOptions(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse, key string) {
	planned, ok := selectOptionsAt(ctx, req.Plan)
	if !ok {
		return
	}
	existing, _ := selectOptionsAt(ctx, req.State)
	kept := map[string]bool{}
	for _, option := range planned {
		if option.ID.IsUnknown() {
			return
		}
		kept[option.ID.ValueString()] = true
	}
	var removed []string
	for _, option := range existing {
		if !kept[option.ID.ValueString()] {
			removed = append(removed, fmt.Sprintf("%s (%q)", option.ID.ValueString(), option.Label.ValueString()))
		}
	}
	if len(removed) > 0 {
		resp.Diagnostics.AddAttributeWarning(optionsPath, fmt.Sprintf("Removes %d option(s) from %q", len(removed), key),
			"Records set to these options lose that value: "+strings.Join(removed, ", ")+".\n\n"+
				"Options are matched by id, so the other options keep their records even where the plan shows their position changing.")
	}
}

func stringOrNil(value types.String) any {
	if value.IsNull() || value.IsUnknown() {
		return nil
	}
	return value.ValueString()
}

// The API changes only what it's sent and null clears, so this carries the whole desired
// field. Unknown and unset computed values are left out to keep the server's.
func (r *attributeDefinitionResource) writeBody(ctx context.Context, plan attributeDefinitionModel, creating bool, diags *diag.Diagnostics) map[string]any {
	field := map[string]any{
		"label":            plan.Label.ValueString(),
		"description":      stringOrNil(plan.Description),
		"aiFillablePrompt": stringOrNil(plan.AIFillablePrompt),
	}
	if creating {
		field["valueType"] = plan.ValueType.ValueString()
	}
	if aiFillable := stringOrNil(plan.AIFillable); aiFillable != nil {
		field["aiFillable"] = aiFillable
	}
	if formula := stringOrNil(plan.Formula); formula != nil {
		field["formula"] = formula
	}
	// a new field is optional anyway, and the API refuses even `false` on fields that can't be required
	if !plan.Required.IsNull() && !plan.Required.IsUnknown() && (plan.Required.ValueBool() || !creating) {
		field["required"] = plan.Required.ValueBool()
	}

	if !plan.TypeConfiguration.IsNull() && !plan.TypeConfiguration.IsUnknown() {
		var configuration typeConfigurationModel
		diags.Append(plan.TypeConfiguration.As(ctx, &configuration, basetypes.ObjectAsOptions{})...)
		if diags.HasError() {
			return nil
		}
		typeConfiguration := map[string]any{}
		if currency := stringOrNil(configuration.Currency); currency != nil {
			typeConfiguration["currency"] = currency
		}
		if handleService := stringOrNil(configuration.HandleService); handleService != nil {
			typeConfiguration["handleService"] = handleService
		}
		if !configuration.DecimalPlaces.IsNull() && !configuration.DecimalPlaces.IsUnknown() {
			decimalPlaces, _ := configuration.DecimalPlaces.ValueBigFloat().Int64()
			typeConfiguration["decimalPlaces"] = decimalPlaces
		}
		if !configuration.Unique.IsNull() && !configuration.Unique.IsUnknown() {
			typeConfiguration["unique"] = configuration.Unique.ValueBool()
		}
		if !configuration.MultipleValues.IsNull() && !configuration.MultipleValues.IsUnknown() {
			typeConfiguration["multipleValues"] = configuration.MultipleValues.ValueBool()
		}
		if !configuration.Options.IsNull() && !configuration.Options.IsUnknown() {
			var options []selectOptionModel
			diags.Append(configuration.Options.ElementsAs(ctx, &options, false)...)
			if diags.HasError() {
				return nil
			}
			sent := make([]map[string]any, len(options))
			for i, option := range options {
				sent[i] = map[string]any{
					"id":          option.ID.ValueString(),
					"label":       option.Label.ValueString(),
					"description": stringOrNil(option.Description),
					"color":       option.Color.ValueString(),
				}
			}
			typeConfiguration["options"] = sent
		}
		if len(typeConfiguration) > 0 {
			field["typeConfiguration"] = typeConfiguration
		}
	}

	return map[string]any{"fieldDefinitions": map[string]any{plan.Key.ValueString(): field}}
}

func fieldDefinition(definitions map[string]any, key string) (map[string]any, bool) {
	fields, _ := definitions["fieldDefinitions"].(map[string]any)
	field, ok := fields[key].(map[string]any)
	return field, ok
}

// The API re-renders formulas, so state keeps the text as written for as long as the
// rendering it produced is still what the API returns; anything else is real drift.
func attributeDefinitionState(ctx context.Context, schema interface{ Type() attr.Type }, known attributeDefinitionModel, field map[string]any) (tftypes.Value, error) {
	field["objectType"] = known.ObjectType.ValueString()
	field["key"] = known.Key.ValueString()
	// left out where the workspace has no validation rules, so no field there is required
	if _, listed := field["required"]; !listed && field["valueSource"] != "COMPUTED" {
		field["required"] = false
	}
	// the API stores "" where the app cleared a text; terraform can't tell that from unset
	for _, name := range []string{"description", "aiFillablePrompt"} {
		if field[name] == "" {
			field[name] = nil
		}
	}
	if typeConfiguration, ok := field["typeConfiguration"].(map[string]any); ok {
		options, _ := typeConfiguration["options"].([]any)
		for _, option := range options {
			if option, ok := option.(map[string]any); ok && option["description"] == "" {
				option["description"] = nil
			}
		}
	}

	rendered := field["formula"]
	field["formulaRendered"] = rendered
	writtenStillCurrent := !known.Formula.IsNull() && !known.Formula.IsUnknown() &&
		(known.FormulaRendered.IsUnknown() || stringOrNil(known.FormulaRendered) == rendered)
	if writtenStillCurrent && rendered != nil {
		field["formula"] = known.Formula.ValueString()
	}
	return stateFromJSON(ctx, schema, field)
}

func (r *attributeDefinitionResource) setState(ctx context.Context, state *tfsdk.State, identity *tfsdk.ResourceIdentity, known attributeDefinitionModel, field map[string]any, diags *diag.Diagnostics) {
	raw, err := attributeDefinitionState(ctx, state.Schema, known, field)
	if err != nil {
		diags.AddError("Unable to map field definition response", err.Error())
		return
	}
	state.Raw = raw
	if identity != nil {
		diags.Append(identity.Set(ctx, definitionIdentity{ObjectType: known.ObjectType, Key: known.Key})...)
	}
}

func (r *attributeDefinitionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan attributeDefinitionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	objectType, key := plan.ObjectType.ValueString(), plan.Key.ValueString()

	body := r.writeBody(ctx, plan, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	changes, _ := body[attributeDefinitionKind.section].(map[string]any)[key].(map[string]any)
	// the API keeps an archived field's formula when none is sent, restoring it as calculated
	restorable := func(archived map[string]any) error {
		if archived["formula"] != nil && plan.Formula.IsNull() {
			return fmt.Errorf("%s has an archived calculated field %q (formula %q), and creating it again restores it. Set formula, or use a different key for a field with entered values", objectType, key, archived["formula"])
		}
		return nil
	}
	if isSummaryField(plan.ObjectType, plan.Key) {
		var config attributeDefinitionModel
		resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
		if resp.Diagnostics.HasError() {
			return
		}
		// turned on in place: anything else sent would overwrite what Lightfield keeps for it
		changes = map[string]any{"archived": false}
		restorable = func(archived map[string]any) error {
			return summaryFieldRestoreProblem(ctx, resp.State, config, archived)
		}
	}
	field, err := attributeDefinitionKind.create(ctx, r.client, objectType, key, changes, restorable)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create field definition", err.Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, plan, field, &resp.Diagnostics)
}

// what the plan checked, again against the field as it is now (or first seen, when this apply
// created its object type)
func summaryFieldRestoreProblem(ctx context.Context, shape tfsdk.State, config attributeDefinitionModel, archived map[string]any) error {
	objectType, key := config.ObjectType.ValueString(), config.Key.ValueString()
	if err := summaryFieldProblem(objectType, key, archived, true); err != nil {
		return err
	}
	stored, err := summaryFieldModel(ctx, shape, config, archived)
	if err != nil {
		return err
	}
	var mismatches []string
	for _, mismatch := range summaryFieldMismatches(config, stored) {
		mismatches = append(mismatches, mismatch.String())
	}
	if len(mismatches) > 0 {
		return fmt.Errorf("cannot restore SYSTEM field %q on %s. %s. Match the stored settings", key, objectType, strings.Join(mismatches, "; "))
	}
	return nil
}

func (r *attributeDefinitionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state attributeDefinitionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	definitions, err := getDefinitions(ctx, r.client, state.ObjectType.ValueString())
	if isNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read field definitions", err.Error())
		return
	}
	field, ok := fieldDefinition(definitions, state.Key.ValueString())
	if !ok || field["archived"] == true {
		resp.State.RemoveResource(ctx)
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, state, field, &resp.Diagnostics)
}

func (r *attributeDefinitionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state attributeDefinitionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// the plan refuses every change it can see; this keeps a stored setting the config can't
	// express from being overwritten by the full write below
	if isSummaryField(plan.ObjectType, plan.Key) {
		resp.Diagnostics.AddError("Unable to update field definition", fmt.Sprintf(
			"%q is a SYSTEM field. Terraform can only restore or archive it. Run `terraform apply -refresh-only` and compare the configuration with its stored settings.", plan.Key.ValueString()))
		return
	}
	body := r.writeBody(ctx, plan, false, &resp.Diagnostics)
	var unique types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, uniquePath, &unique)...)
	if resp.Diagnostics.HasError() {
		return
	}
	changes, _ := fieldDefinition(body, plan.Key.ValueString())
	// every `required` sent rewrites the object's validation rules
	if plan.Required.Equal(state.Required) {
		delete(changes, "required")
	}
	// The plan may carry a prior value even when the user omitted unique.
	if unique.IsNull() || unique.IsUnknown() {
		settings, _ := changes["typeConfiguration"].(map[string]any)
		delete(settings, "unique")
		if len(settings) == 0 {
			delete(changes, "typeConfiguration")
		}
	}
	written, err := postDefinitions(ctx, r.client, plan.ObjectType.ValueString(), body)
	if err != nil {
		resp.Diagnostics.AddError("Unable to update field definition", err.Error())
		return
	}
	field, ok := fieldDefinition(written, plan.Key.ValueString())
	if !ok {
		resp.Diagnostics.AddError("Unable to update field definition", "The API response did not include the field.")
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, plan, field, &resp.Diagnostics)
}

func (r *attributeDefinitionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state attributeDefinitionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	objectType, key := state.ObjectType.ValueString(), state.Key.ValueString()
	field, exists, err := attributeDefinitionKind.read(ctx, r.client, objectType, key)
	if err == nil && exists {
		changes := map[string]any{"archived": true}
		// Ordinary required fields must be made optional to archive them. Summary fields
		// only toggle archived, so leave any conflicting validation rule for the API to report.
		summary := field["valueSource"] == "SYSTEM" && isSummaryField(state.ObjectType, state.Key)
		if field["required"] == true && !summary {
			changes["required"] = false
		}
		_, err = attributeDefinitionKind.write(ctx, r.client, objectType, key, changes)
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to archive field definition", err.Error())
	}
}

func (r *attributeDefinitionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	attributeDefinitionKind.importState(ctx, r.client, unmanageableField, req, resp)
}

// owned by pipelines, or of a type that can't be written; "" when the field can be managed
func unmanageableField(key string, field map[string]any) string {
	switch {
	case key == "$stage" || key == "$pipeline":
		return fmt.Sprintf("%q is managed by pipelines and can't be changed as a field.", key)
	case field["valueType"] == "MARKDOWN" || field["valueType"] == "HTML":
		return fmt.Sprintf("%q is a %s field, which can't be changed through the API.", key, field["valueType"])
	}
	return ""
}
