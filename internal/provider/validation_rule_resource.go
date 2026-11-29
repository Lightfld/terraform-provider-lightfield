package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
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
	_ resource.ResourceWithConfigure   = (*validationRuleResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*validationRuleResource)(nil)
	_ resource.ResourceWithImportState = (*validationRuleResource)(nil)
	_ resource.ResourceWithIdentity    = (*validationRuleResource)(nil)
)

type validationRuleResource struct {
	client *apiClient
}

type validationRuleModel struct {
	ObjectType      types.String `tfsdk:"object_type"`
	Key             types.String `tfsdk:"key"`
	Name            types.String `tfsdk:"name"`
	When            types.String `tfsdk:"when"`
	Require         types.List   `tfsdk:"require"`
	WhenRendered    types.String `tfsdk:"when_rendered"`
	RequireRendered types.List   `tfsdk:"require_rendered"`
}

func newValidationRuleResource() resource.Resource {
	return &validationRuleResource{}
}

func (r *validationRuleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_validation_rule"
}

func (r *validationRuleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *validationRuleResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = definitionIdentitySchema()
}

func (r *validationRuleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	formulaHint := " Reference a managed field as `{attr:${lightfield_attribute_definition.other.key}}` so it is created first."

	resp.Schema = schema.Schema{
		Description: "A rule every record of an object type must meet to be created or saved. Needs the validation rules entitlement. " +
			"Destroying it deletes the rule. Required fields are set with `required` on `lightfield_attribute_definition` instead.",
		Attributes: map[string]schema.Attribute{
			"object_type": schema.StringAttribute{
				Required:      true,
				Description:   "`$account`, `$contact`, `$opportunity`, or the slug of a custom object.",
				Validators:    []validator.String{bareBuiltInObjectType{}},
				PlanModifiers: replace,
			},
			"key": schema.StringAttribute{
				Required:      true,
				Description:   "Key of the rule, unique on the object type. Changing it deletes this rule and creates another.",
				Validators:    []validator.String{utf16Length{min: 1, max: 64}},
				PlanModifiers: replace,
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Shown when a write breaks the rule.",
				Validators:  []validator.String{utf16Length{min: 1, max: 120}, noSurroundingSpace{}},
			},
			"when": schema.StringAttribute{
				Required: true,
				Description: "Formula deciding which records the rule applies to. It can't be `true`: to always require a field, set `required` on the field." +
					formulaHint,
				Validators: []validator.String{notAlwaysTrue{}},
			},
			"require": schema.ListAttribute{
				Required:    true,
				ElementType: types.StringType,
				Description: "Formulas a record the rule applies to must all make true." + formulaHint,
				Validators: []validator.List{
					listvalidator.SizeAtLeast(1),
					listvalidator.NoNullValues(),
					listvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
				},
			},
			"when_rendered": schema.StringAttribute{
				Computed:    true,
				Description: "`when` as the API prints it back.",
			},
			"require_rendered": schema.ListAttribute{
				Computed:    true,
				ElementType: types.StringType,
				Description: "`require` as the API prints it back.",
			},
		},
	}
}

// the API counts a JS string's length (UTF-16 code units); stringvalidator counts bytes
type utf16Length struct{ min, max int }

func (v utf16Length) Description(context.Context) string {
	return fmt.Sprintf("must be %d to %d characters", v.min, v.max)
}
func (v utf16Length) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }
func (v utf16Length) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if n := len(utf16.Encode([]rune(req.ConfigValue.ValueString()))); n < v.min || n > v.max {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid length", fmt.Sprintf("Must be %d to %d characters, got %d.", v.min, v.max, n))
	}
}

// the API refuses it, since its rule for required fields is the one rule that always applies
type notAlwaysTrue struct{}

func (notAlwaysTrue) Description(context.Context) string { return "can't be `true`" }
func (v notAlwaysTrue) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (notAlwaysTrue) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if strings.Trim(req.ConfigValue.ValueString(), "() \t\r\n") == "true" {
		resp.Diagnostics.AddAttributeError(req.Path, "A rule's condition can't be `true`",
			"To require a field on every record, set `required = true` on its lightfield_attribute_definition instead of writing a rule.")
	}
}

func (r *validationRuleResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state validationRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.When.Equal(state.When) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("when_rendered"), state.WhenRendered)...)
	}
	if plan.Require.Equal(state.Require) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("require_rendered"), state.RequireRendered)...)
	}
}

// Violation reports name requirements by ID, so a requirement that stays keeps its ID: first
// by formula, then an edited one takes the ID of the one it replaces, in order.
// current is the stored rule's requirements; written and rendered are state's.
func requirementsToSend(planned, written, rendered []string, current []any) []map[string]any {
	renderedOf := map[string]string{}
	for i, text := range written {
		if i < len(rendered) {
			renderedOf[text] = rendered[i]
		}
	}
	type storedRequirement struct {
		id         any
		expression string
		taken      bool
	}
	stored := make([]*storedRequirement, len(current))
	for i, requirement := range current {
		requirement, _ := requirement.(map[string]any)
		expression, _ := requirement["expression"].(string)
		stored[i] = &storedRequirement{id: requirement["id"], expression: expression}
	}
	sent := make([]map[string]any, len(planned))
	var unmatched []map[string]any
	for i, text := range planned {
		sent[i] = map[string]any{"expression": text}
		expression := text
		if r, ok := renderedOf[text]; ok {
			expression = r
		}
		j := slices.IndexFunc(stored, func(s *storedRequirement) bool { return !s.taken && s.expression == expression })
		if j < 0 {
			unmatched = append(unmatched, sent[i])
			continue
		}
		stored[j].taken = true
		sent[i]["id"] = stored[j].id
	}
	for _, s := range stored {
		if len(unmatched) == 0 {
			break
		}
		if !s.taken {
			unmatched[0]["id"], unmatched = s.id, unmatched[1:]
		}
	}
	return sent
}

func ruleBody(plan validationRuleModel, requirements []map[string]any) map[string]any {
	return map[string]any{
		"name":    plan.Name.ValueString(),
		"when":    plan.When.ValueString(),
		"require": requirements,
	}
}

// The API re-renders formulas, so state keeps the text as written for as long as the
// rendering it produced is still what the API returns; anything else is real drift.
func validationRuleState(ctx context.Context, schema interface{ Type() attr.Type }, known validationRuleModel, rule map[string]any) (tftypes.Value, error) {
	var requireRendered []any
	requirements, _ := rule["require"].([]any)
	for _, requirement := range requirements {
		requirement, _ := requirement.(map[string]any)
		requireRendered = append(requireRendered, requirement["expression"])
	}
	state := map[string]any{
		"objectType":      known.ObjectType.ValueString(),
		"key":             known.Key.ValueString(),
		"name":            rule["name"],
		"when":            rule["when"],
		"whenRendered":    rule["when"],
		"require":         requireRendered,
		"requireRendered": requireRendered,
	}

	if !known.When.IsNull() && !known.When.IsUnknown() &&
		(known.WhenRendered.IsUnknown() || stringOrNil(known.WhenRendered) == rule["when"]) {
		state["when"] = known.When.ValueString()
	}
	// matched by rendering, not position, so drift that moves requirements doesn't show the
	// unmoved ones as changed. Right after a write the API's order is the order sent.
	written := stringsOf(ctx, known.Require)
	knownRendered := stringsOf(ctx, known.RequireRendered)
	if known.RequireRendered.IsUnknown() {
		knownRendered = nil
		for _, rendered := range requireRendered {
			text, _ := rendered.(string)
			knownRendered = append(knownRendered, text)
		}
	}
	writtenByRendered := map[string][]string{}
	for i, text := range written {
		if i < len(knownRendered) {
			writtenByRendered[knownRendered[i]] = append(writtenByRendered[knownRendered[i]], text)
		}
	}
	require := slices.Clone(requireRendered)
	for i, rendered := range requireRendered {
		text, _ := rendered.(string)
		if texts := writtenByRendered[text]; len(texts) > 0 {
			require[i], writtenByRendered[text] = texts[0], texts[1:]
		}
	}
	state["require"] = require
	return stateFromJSON(ctx, schema, state)
}

func (r *validationRuleResource) setState(ctx context.Context, state *tfsdk.State, identity *tfsdk.ResourceIdentity, known validationRuleModel, rule map[string]any, diags *diag.Diagnostics) {
	raw, err := validationRuleState(ctx, state.Schema, known, rule)
	if err != nil {
		diags.AddError("Unable to map validation rule response", err.Error())
		return
	}
	state.Raw = raw
	if identity != nil {
		diags.Append(identity.Set(ctx, definitionIdentity{ObjectType: known.ObjectType, Key: known.Key})...)
	}
}

// The API leaves validationRules out where the workspace can't have them. Dropping the rule
// from state would only plan a create that fails, so this says why instead.
func readValidationRule(ctx context.Context, client *apiClient, objectType, key string) (rule map[string]any, found bool, err error) {
	definitions, err := getDefinitions(ctx, client, objectType)
	if isNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if _, available := definitions[validationRuleKind.section]; !available {
		return nil, false, fmt.Errorf("validation rules aren't available on %s in this workspace, so the rule %q can't be read. "+
			"The workspace needs the validation rules entitlement; to stop managing the rule, `terraform state rm` it", objectType, key)
	}
	rule, found = validationRuleKind.find(definitions, key)
	return rule, found, nil
}

func (r *validationRuleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan validationRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	requirements := requirementsToSend(stringsOf(ctx, plan.Require), nil, nil, nil)
	rule, err := validationRuleKind.create(ctx, r.client, plan.ObjectType.ValueString(), plan.Key.ValueString(), ruleBody(plan, requirements), nil)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create validation rule", err.Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, plan, rule, &resp.Diagnostics)
}

func (r *validationRuleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state validationRuleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	rule, found, err := readValidationRule(ctx, r.client, state.ObjectType.ValueString(), state.Key.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read validation rule", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, state, rule, &resp.Diagnostics)
}

func (r *validationRuleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state validationRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	objectType, key := plan.ObjectType.ValueString(), plan.Key.ValueString()
	current, _, err := readValidationRule(ctx, r.client, objectType, key)
	if err != nil {
		resp.Diagnostics.AddError("Unable to update validation rule", err.Error())
		return
	}
	currentRequirements, _ := current["require"].([]any)
	requirements := requirementsToSend(
		stringsOf(ctx, plan.Require),
		stringsOf(ctx, state.Require),
		stringsOf(ctx, state.RequireRendered),
		currentRequirements,
	)
	rule, err := validationRuleKind.write(ctx, r.client, objectType, key, ruleBody(plan, requirements))
	if err != nil {
		resp.Diagnostics.AddError("Unable to update validation rule", err.Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, plan, rule, &resp.Diagnostics)
}

func (r *validationRuleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state validationRuleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	objectType, key := state.ObjectType.ValueString(), state.Key.ValueString()
	_, exists, err := readValidationRule(ctx, r.client, objectType, key)
	if err == nil && exists {
		_, err = postDefinitions(ctx, r.client, objectType, map[string]any{validationRuleKind.section: map[string]any{key: nil}})
		// another resource for the same rule may have deleted it since the read
		if err != nil {
			if _, stillExists, readErr := readValidationRule(ctx, r.client, objectType, key); readErr == nil && !stillExists {
				err = nil
			}
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to delete validation rule", err.Error())
	}
}

func (r *validationRuleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	validationRuleKind.importState(ctx, r.client, func(string, map[string]any) string { return "" }, req, resp)
}
