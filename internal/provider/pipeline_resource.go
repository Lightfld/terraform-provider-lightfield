package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Lightfld/lightfield-go/option"
	"github.com/hashicorp/terraform-plugin-framework-validators/float64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

var (
	_ resource.ResourceWithConfigure      = (*pipelineResource)(nil)
	_ resource.ResourceWithImportState    = (*pipelineResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*pipelineResource)(nil)
	_ resource.ResourceWithValidateConfig = (*pipelineResource)(nil)
	_ resource.ResourceWithIdentity       = (*pipelineResource)(nil)
)

type pipelineResource struct {
	client *apiClient
}

type pipelineModel struct {
	ID              types.String `tfsdk:"id"`
	ObjectType      types.String `tfsdk:"object_type"`
	Slug            types.String `tfsdk:"slug"`
	Name            types.String `tfsdk:"name"`
	Description     types.String `tfsdk:"description"`
	ForecastEnabled types.Bool   `tfsdk:"forecast_enabled"`
	Stages          types.List   `tfsdk:"stages"`
	// terraform's own; the API knows nothing of it
	ForceDestroy types.Bool `tfsdk:"force_destroy"`
}

// what `terraform import` and `terraform query` address a pipeline by
type pipelineIdentity struct {
	ObjectType types.String `tfsdk:"object_type"`
	ID         types.String `tfsdk:"id"`
}

func (m pipelineModel) setIdentity(ctx context.Context, identity *tfsdk.ResourceIdentity, diags *diag.Diagnostics) {
	if identity != nil {
		diags.Append(identity.Set(ctx, pipelineIdentity{ObjectType: m.ObjectType, ID: m.ID})...)
	}
}

type pipelineStageModel struct {
	ID                 types.String  `tfsdk:"id"`
	Label              types.String  `tfsdk:"label"`
	Description        types.String  `tfsdk:"description"`
	Color              types.String  `tfsdk:"color"`
	Icon               types.String  `tfsdk:"icon"`
	Category           types.String  `tfsdk:"category"`
	ForecastPercentage types.Float64 `tfsdk:"forecast_percentage"`
}

var pipelineStageType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"id":                  types.StringType,
	"label":               types.StringType,
	"description":         types.StringType,
	"color":               types.StringType,
	"icon":                types.StringType,
	"category":            types.StringType,
	"forecast_percentage": types.Float64Type,
}}

// also the write shape: a stage property left out is kept, so every one is sent, null to clear
type pipelineStageJSON struct {
	ID                 string   `json:"id"`
	Label              string   `json:"label"`
	Description        *string  `json:"description"`
	Color              string   `json:"color"`
	Icon               string   `json:"icon"`
	Category           string   `json:"category"`
	ForecastPercentage *float64 `json:"forecastPercentage"`
}

type pipelineJSON struct {
	ID              string              `json:"id"`
	Slug            string              `json:"slug"`
	Name            string              `json:"name"`
	Description     *string             `json:"description"`
	ForecastEnabled bool                `json:"forecastEnabled"`
	Stages          []pipelineStageJSON `json:"stages"`
}

func (p pipelineJSON) model(ctx context.Context, objectType types.String, diags *diag.Diagnostics) pipelineModel {
	stages := make([]pipelineStageModel, len(p.Stages))
	for i, stage := range p.Stages {
		stages[i] = pipelineStageModel{
			ID:                 types.StringValue(stage.ID),
			Label:              types.StringValue(stage.Label),
			Description:        descriptionValue(stage.Description),
			Color:              types.StringValue(stage.Color),
			Icon:               types.StringValue(stage.Icon),
			Category:           types.StringValue(stage.Category),
			ForecastPercentage: types.Float64PointerValue(stage.ForecastPercentage),
		}
	}
	list, listDiags := types.ListValueFrom(ctx, pipelineStageType, stages)
	diags.Append(listDiags...)
	return pipelineModel{
		ID:              types.StringValue(p.ID),
		ObjectType:      objectType,
		Slug:            types.StringValue(p.Slug),
		Name:            types.StringValue(p.Name),
		Description:     descriptionValue(p.Description),
		ForecastEnabled: types.BoolValue(p.ForecastEnabled),
		Stages:          list,
		ForceDestroy:    types.BoolValue(false),
	}
}

// the API may still hold "" from before it refused one; config can't say "", so it reads as none
func descriptionValue(description *string) types.String {
	if description == nil || trimLikeAPI(*description) == "" {
		return types.StringNull()
	}
	return types.StringValue(*description)
}

// false when the list or anything in it isn't known yet
func pipelineStages(ctx context.Context, list types.List) ([]pipelineStageModel, bool) {
	if list.IsNull() || list.IsUnknown() {
		return nil, false
	}
	stages := make([]pipelineStageModel, 0, len(list.Elements()))
	for _, element := range list.Elements() {
		object, ok := element.(types.Object)
		if !ok || object.IsNull() || object.IsUnknown() {
			return nil, false
		}
		var stage pipelineStageModel
		if object.As(ctx, &stage, basetypes.ObjectAsOptions{}).HasError() {
			return nil, false
		}
		stages = append(stages, stage)
	}
	return stages, true
}

func stagesJSON(stages []pipelineStageModel) []pipelineStageJSON {
	out := make([]pipelineStageJSON, len(stages))
	for i, stage := range stages {
		out[i] = pipelineStageJSON{
			ID:                 stage.ID.ValueString(),
			Label:              stage.Label.ValueString(),
			Description:        stage.Description.ValueStringPointer(),
			Color:              stage.Color.ValueString(),
			Icon:               stage.Icon.ValueString(),
			Category:           stage.Category.ValueString(),
			ForecastPercentage: stage.ForecastPercentage.ValueFloat64Pointer(),
		}
	}
	return out
}

// an option of $pipeline, or of the stage field that names it as parent
type pipelineOptionJSON struct {
	pipelineStageJSON
	ParentID        string  `json:"parentId"`
	Slug            *string `json:"slug"`
	ForecastEnabled *bool   `json:"forecastEnabled"`
}

// Reads go through the definitions: one request covers every pipeline on the object type, and a
// pipeline missing from them is gone for sure. No pipelines means no $pipeline field.
func listPipelines(ctx context.Context, client *apiClient, objectType string) ([]pipelineJSON, error) {
	if err := checkObjectType(objectType); err != nil {
		return nil, err
	}
	raw, err := client.cachedGet(ctx, "definitions "+objectType, definitionsRead(client, objectType))
	if err != nil {
		return nil, err
	}
	var definitions struct {
		FieldDefinitions map[string]struct {
			TypeConfiguration struct {
				ParentFieldKey string               `json:"parentFieldKey"`
				Options        []pipelineOptionJSON `json:"options"`
			} `json:"typeConfiguration"`
		} `json:"fieldDefinitions"`
	}
	if err := json.Unmarshal([]byte(raw), &definitions); err != nil {
		return nil, err
	}
	var stages []pipelineOptionJSON
	for _, field := range definitions.FieldDefinitions {
		if field.TypeConfiguration.ParentFieldKey == "$pipeline" {
			stages = field.TypeConfiguration.Options
		}
	}
	pipelines := []pipelineJSON{}
	for _, option := range definitions.FieldDefinitions["$pipeline"].TypeConfiguration.Options {
		// a backend from before pipelines were readable here; reading on would lose the slug
		if option.Slug == nil || option.ForecastEnabled == nil {
			return nil, fmt.Errorf("the API's definitions for %s don't describe pipelines fully, so it may be older than this provider", objectType)
		}
		pipeline := pipelineJSON{
			ID:              option.ID,
			Slug:            *option.Slug,
			Name:            option.Label,
			Description:     option.Description,
			ForecastEnabled: *option.ForecastEnabled,
			Stages:          []pipelineStageJSON{},
		}
		for _, stage := range stages {
			if stage.ParentID == option.ID {
				pipeline.Stages = append(pipeline.Stages, stage.pipelineStageJSON)
			}
		}
		pipelines = append(pipelines, pipeline)
	}
	return pipelines, nil
}

// key is a pd_ ID or a slug; slugs can't start with pd_
func findPipeline(pipelines []pipelineJSON, key string) (pipelineJSON, bool) {
	for _, pipeline := range pipelines {
		if pipeline.ID == key || pipeline.Slug == key {
			return pipeline, true
		}
	}
	return pipelineJSON{}, false
}

var pipelineTakenCodes = []string{"crm.pipeline.name_taken", "crm.pipeline.slug_taken", "crm.pipeline.stage_id_taken"}

// SDK retries are off: they'd repeat a create, and wait ~20s on a name that stays taken
func writePipeline(ctx context.Context, client *apiClient, write sdkCall, body any, opts ...option.RequestOption) (pipelineJSON, error) {
	var pipeline pipelineJSON
	raw, err := retryingTaken(ctx, pipelineTakenCodes, func() ([]byte, error) {
		// per try, so the write that frees the name can take its turn
		client.definitionsWriteLock.Lock()
		defer client.definitionsWriteLock.Unlock()
		return client.postRetryingRateLimits(ctx, write, body, opts...)
	})
	if err != nil {
		return pipeline, err
	}
	return pipeline, json.Unmarshal(raw, &pipeline)
}

// How many records would lose their stage; false when the API can't say. change is the
// update to try, nil for a delete.
// refused is the API's 409/422 to the change itself, which the real write would get too
func affectedRecords(ctx context.Context, dryRun sdkCall, change any) (count int64, known bool, refused error) {
	opts := []option.RequestOption{option.WithQuery("dryRun", "true"), option.WithMaxRetries(0)}
	if change != nil {
		opts = append(opts, option.WithQuery("force", "true"))
	}
	var raw []byte
	var err error
	// a plan refreshes and dry-runs every pipeline at once, past the API's 25 requests a second
	for attempt := 0; ; attempt++ {
		raw, err = dryRun.send(ctx, change, opts...)
		if attempt >= maxWriteRetries || statusOf(err) != http.StatusTooManyRequests {
			break
		}
		select {
		case <-ctx.Done():
			return 0, false, nil
		case <-time.After(min(8*time.Second, 500*time.Millisecond<<attempt)):
		}
	}
	if status := statusOf(err); status == http.StatusConflict || status == http.StatusUnprocessableEntity {
		return 0, false, err
	}
	var impact struct {
		AffectedRecordCount *int64 `json:"affectedRecordCount"`
	}
	if err != nil || json.Unmarshal(raw, &impact) != nil || impact.AffectedRecordCount == nil {
		return 0, false, nil
	}
	return *impact.AffectedRecordCount, true, nil
}

func warnOfRefusal(diags *diag.Diagnostics, title string, refused error) {
	diags.AddWarning(title+" will be refused",
		"The API refuses this change as things stand, so the apply will fail unless that changes first:\n\n"+describeAPIError(refused).Error())
}

var (
	pipelineSlug    = regexp.MustCompile(`^\$?[a-z0-9]+(?:-[a-z0-9]+)*$`)
	pipelineStageID = regexp.MustCompile(`^opt_\S+$`)
	// what the API takes for a stage it is creating; stored IDs come in older shapes too
	newPipelineStageID = regexp.MustCompile(`^opt_(?:[a-z0-9]+(?:[-_][a-z0-9]+)*|(?i:[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}))$`)
)

type pipelineObjectType struct{}

func (pipelineObjectType) Description(context.Context) string {
	return "must be $account, $contact, $opportunity or a custom object slug"
}
func (v pipelineObjectType) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (pipelineObjectType) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if err := checkObjectType(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Not an object type with pipelines",
			fmt.Sprintf("%q isn't $account, $contact, $opportunity or a custom object's slug.", req.ConfigValue.ValueString()))
	}
}

func newPipelineResource() resource.Resource {
	return &pipelineResource{}
}

func (r *pipelineResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_pipeline"
}

func (r *pipelineResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *pipelineResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = identityschema.Schema{
		Attributes: map[string]identityschema.Attribute{
			"object_type": identityschema.StringAttribute{RequiredForImport: true, Description: "`$account`, `$contact`, `$opportunity`, or the slug of a custom object."},
			"id":          identityschema.StringAttribute{RequiredForImport: true, Description: "The pipeline's ID or slug."},
		},
	}
}

func (r *pipelineResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	// the API's limit is in characters
	label := []validator.String{notBlank{}, noSurroundingSpace{}, stringvalidator.UTF8LengthAtMost(255)}

	resp.Schema = schema.Schema{
		Description: "A pipeline on an object type, with its stages. Destroying it deletes the pipeline for good " +
			"and clears the stage of every record in it; so does removing a stage.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Pipeline ID, starting with `pd_`. Records hold it in `$pipeline`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"object_type": schema.StringAttribute{
				Required:      true,
				Description:   "`$account`, `$contact`, `$opportunity`, or the slug of a custom object.",
				Validators:    []validator.String{pipelineObjectType{}, bareBuiltInObjectType{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"slug": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "Key of the pipeline, unique on the object type and fixed once created. Derived from `name` " +
					"when left out. Pipelines Lightfield provides have a `$` slug, such as `$default-pipeline`, and can only be imported.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(pipelineSlug, "must be lowercase letters and digits, separated by single hyphens"),
					stringvalidator.LengthAtMost(255),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown(), stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Display name, unique among the object type's pipelines regardless of case.",
				Validators:  label,
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Description: "Removing it clears the description. Can't be blank.",
				Validators:  []validator.String{notBlank{}},
			},
			"forecast_enabled": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
				Description: "Whether stages carry a `forecast_percentage`. Defaults to false.",
			},
			"force_destroy": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				Description: "Let a destroy or replacement go ahead when records hold the pipeline's stages; they are cleared. " +
					"Off by default, which refuses it. It has to be applied as `true` before the destroy.",
			},
			"stages": schema.ListNestedAttribute{
				Required: true,
				Description: "Every stage, in display order; `[]` for none. A stage left out is deleted and cleared " +
					"from the records that hold it.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id": schema.StringAttribute{
						Required: true,
						Description: "Option ID records hold in `$stage`. Use `opt_` followed by a UUID or by lowercase letters and digits separated by single hyphens or underscores. " +
							"Stage IDs must be unique across the object type's pipelines even after ignoring case, hyphens and underscores. " +
							"Changing it deletes the stage and creates another.",
						Validators: []validator.String{stringvalidator.RegexMatches(pipelineStageID, "must be a stage ID starting with opt_")},
					},
					"label": schema.StringAttribute{
						Required:    true,
						Description: "Display name, unique in the pipeline regardless of case.",
						Validators:  label,
					},
					"description": schema.StringAttribute{
						Optional:    true,
						Description: "Removing it clears the description. Can't be blank.",
						Validators:  []validator.String{notBlank{}},
					},
					"color": schema.StringAttribute{
						Required: true,
						Description: "Color the stage is displayed in: `RED`, `ORANGE`, `YELLOW`, `LIME`, `GREEN`, `BLUE`, `INDIGO`, " +
							"`PURPLE`, `COPPER` or `GRAY`.",
						Validators: []validator.String{stringvalidator.OneOf(
							"RED", "ORANGE", "YELLOW", "LIME", "GREEN", "BLUE", "INDIGO", "PURPLE", "COPPER", "GRAY")},
					},
					"icon": schema.StringAttribute{
						Required: true,
						Description: "Icon the stage is displayed with: `BACKLOG`, `QUALIFICATION`, `DISCOVERY`, `ACTIVE`, `NEGOTIATION`, " +
							"`CLOSED_WON` or `CLOSED_LOST`.",
						Validators: []validator.String{stringvalidator.OneOf(
							"BACKLOG", "QUALIFICATION", "DISCOVERY", "ACTIVE", "NEGOTIATION", "CLOSED_WON", "CLOSED_LOST")},
					},
					"category": schema.StringAttribute{
						Required:    true,
						Description: "`ACTIVE` (in progress) or `COMPLETED` (done).",
						Validators:  []validator.String{stringvalidator.OneOf("ACTIVE", "COMPLETED")},
					},
					"forecast_percentage": schema.Float64Attribute{
						Optional:    true,
						Description: "Forecast weighting from 0 to 100. Only with `forecast_enabled`.",
						Validators:  []validator.Float64{float64validator.Between(0, 100)},
					},
				}},
			},
		},
	}
}

func (r *pipelineResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config pipelineModel
	if resp.Diagnostics.Append(req.Config.Get(ctx, &config)...); resp.Diagnostics.HasError() || config.Stages.IsUnknown() || config.Stages.IsNull() {
		return
	}
	ids, labels := map[string]bool{}, map[string]bool{}
	for i, element := range config.Stages.Elements() {
		var stage pipelineStageModel
		object, ok := element.(types.Object)
		if !ok || object.IsUnknown() || object.As(ctx, &stage, basetypes.ObjectAsOptions{}).HasError() {
			continue
		}
		at := path.Root("stages").AtListIndex(i)
		if id := stage.ID.ValueString(); isSet(stage.ID) {
			if ids[id] {
				resp.Diagnostics.AddAttributeError(at.AtName("id"), "Duplicate stage ID", fmt.Sprintf("Two stages have the ID %q.", id))
			}
			ids[id] = true
		}
		if label := strings.ToLower(trimLikeAPI(stage.Label.ValueString())); isSet(stage.Label) {
			if labels[label] {
				resp.Diagnostics.AddAttributeError(at.AtName("label"), "Duplicate stage label",
					fmt.Sprintf("Two stages are labelled %q. Labels are compared without regard to case.", stage.Label.ValueString()))
			}
			labels[label] = true
		}
		forecast := stage.ForecastPercentage
		if !forecast.IsNull() && !forecast.IsUnknown() && !config.ForecastEnabled.IsUnknown() && !config.ForecastEnabled.ValueBool() {
			resp.Diagnostics.AddAttributeError(at.AtName("forecast_percentage"), "Forecasting is off",
				"Set `forecast_enabled = true`, or remove the stage's forecast_percentage.")
		}
	}
}

const pipelineLossAdvice = "This can't be undone. If the resource was only renamed or moved, use a `moved` block instead; " +
	"`lifecycle { prevent_destroy = true }` stops it from being planned at all."

// What only the API could otherwise say at apply: the keys of a pipeline or stage this plan creates.
func checkNewPipelineKeys(ctx context.Context, plan, state pipelineModel, creating bool, diags *diag.Diagnostics) {
	if slug := plan.Slug.ValueString(); creating && strings.HasPrefix(slug, "$") {
		diags.AddAttributeError(path.Root("slug"), "Pipelines with a $ slug can't be created",
			fmt.Sprintf("%q is a pipeline Lightfield provides. If it exists, import it with `terraform import <address> '%s/%s'`; "+
				"once deleted it can't be created again, so choose a slug without the $.", slug, plan.ObjectType.ValueString(), slug))
	}
	planned, known := pipelineStages(ctx, plan.Stages)
	if !known {
		return
	}
	var existing []pipelineStageModel
	if !creating {
		existing, _ = pipelineStages(ctx, state.Stages)
	}
	for i, stage := range planned {
		id := stage.ID.ValueString()
		if stage.ID.IsUnknown() || slices.ContainsFunc(existing, func(held pipelineStageModel) bool { return held.ID.Equal(stage.ID) }) {
			continue
		}
		rest := strings.TrimPrefix(id, "opt_")
		if !newPipelineStageID.MatchString(id) || len(rest) > 255 {
			diags.AddAttributeError(path.Root("stages").AtListIndex(i).AtName("id"), "Not a valid ID for a new stage",
				fmt.Sprintf("%q would be a new stage. After opt_, use a UUID or up to 255 lowercase letters and digits separated by single hyphens or underscores.", id))
		}
	}
}

func (r *pipelineResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var plan, state pipelineModel
	creating, deleting := req.State.Raw.IsNull(), req.Plan.Raw.IsNull()
	if (!creating && req.State.Get(ctx, &state).HasError()) || (!deleting && req.Plan.Get(ctx, &plan).HasError()) {
		return
	}
	// a changed slug or object type is a new pipeline too
	replacing := !creating && !deleting && (!plan.ObjectType.Equal(state.ObjectType) || !plan.Slug.Equal(state.Slug))
	if !deleting {
		checkNewPipelineKeys(ctx, plan, state, creating || replacing, &resp.Diagnostics)
	}
	if r.client == nil || creating {
		return
	}
	objectType, id := state.ObjectType.ValueString(), state.ID.ValueString()
	if checkObjectType(objectType) != nil {
		return
	}
	name := state.Name.ValueString()
	if deleting || replacing {
		advice := pipelineLossAdvice
		if !state.ForceDestroy.ValueBool() {
			advice = "The apply will refuse to: set `force_destroy = true` and apply that first if the records should lose their stage. " + advice
		}
		count, known, refused := affectedRecords(ctx, pipelineDelete(r.client, objectType, id), nil)
		switch {
		case refused != nil:
			warnOfRefusal(&resp.Diagnostics, fmt.Sprintf("Deleting pipeline %q", name), refused)
		case !known:
			resp.Diagnostics.AddWarning(fmt.Sprintf("Deleting pipeline %q clears the stage of every record in it", name), advice)
		case count > 0:
			resp.Diagnostics.AddWarning(fmt.Sprintf("Deleting pipeline %q clears the stage of %d record(s)", name, count), advice)
		}
		return
	}

	body, removed := pipelineUpdateBody(ctx, plan, state)
	if len(removed) == 0 {
		return
	}
	title := fmt.Sprintf("Removing %s from pipeline %q", strings.Join(removed, ", "), name)
	advice := "A stage is identified by its `id`, so changing an ID removes the stage. This can't be undone."
	// the whole update, or a stage change that depends on another (forecasting on) is refused
	count, known, refused := affectedRecords(ctx, pipelineUpdate(r.client, objectType, id), body)
	switch {
	case refused != nil:
		warnOfRefusal(&resp.Diagnostics, title, refused)
	case !known:
		resp.Diagnostics.AddWarning(title+" clears it from every record that holds it", advice)
	case count > 0:
		resp.Diagnostics.AddWarning(fmt.Sprintf("%s clears the stage of %d record(s)", title, count), advice)
	}
}

// only what the plan changes: the API keeps what's omitted, so edits made in the app since the plan survive
func pipelineUpdateBody(ctx context.Context, plan, state pipelineModel) (map[string]any, []string) {
	body := map[string]any{}
	var removed []string
	if !plan.Name.Equal(state.Name) {
		body["name"] = plan.Name.ValueString()
	}
	if !plan.Description.Equal(state.Description) {
		body["description"] = stringOrNil(plan.Description)
	}
	if !plan.ForecastEnabled.Equal(state.ForecastEnabled) {
		body["forecastEnabled"] = plan.ForecastEnabled.ValueBool()
	}
	if !plan.Stages.Equal(state.Stages) {
		stages, known := pipelineStages(ctx, plan.Stages)
		if known && !slices.ContainsFunc(stages, func(s pipelineStageModel) bool { return s.ID.IsUnknown() }) {
			body["stages"] = stagesJSON(stages)
			before, _ := pipelineStages(ctx, state.Stages)
			for _, stage := range before {
				if !slices.ContainsFunc(stages, func(kept pipelineStageModel) bool { return kept.ID.Equal(stage.ID) }) {
					removed = append(removed, stage.ID.ValueString())
				}
			}
		}
	}
	return body, removed
}

// the pipeline that has the name, slug or stage ID a write was refused for, which the API's message doesn't name
func (r *pipelineResource) holderOf(ctx context.Context, wanted pipelineModel, refusal error) (pipelineJSON, bool) {
	code := apiErrorCode(refusal)
	if !slices.Contains(pipelineTakenCodes, code) {
		return pipelineJSON{}, false
	}
	r.client.forgetDefinitions()
	pipelines, err := listPipelines(ctx, r.client, wanted.ObjectType.ValueString())
	if err != nil {
		return pipelineJSON{}, false
	}
	stages, _ := pipelineStages(ctx, wanted.Stages)
	for _, held := range pipelines {
		if held.ID == wanted.ID.ValueString() {
			continue
		}
		switch code {
		case "crm.pipeline.slug_taken":
			if held.Slug == wanted.Slug.ValueString() {
				return held, true
			}
		case "crm.pipeline.name_taken":
			if strings.EqualFold(held.Name, wanted.Name.ValueString()) {
				return held, true
			}
		default:
			for _, stage := range held.Stages {
				if slices.ContainsFunc(stages, func(w pipelineStageModel) bool { return w.ID.ValueString() == stage.ID }) {
					return held, true
				}
			}
		}
	}
	return pipelineJSON{}, false
}

func (r *pipelineResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan pipelineModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	objectType := plan.ObjectType.ValueString()
	if err := checkObjectType(objectType); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("object_type"), "Invalid object type", err.Error())
		return
	}
	// the object may be created by this same apply without being referred to
	if err := waitForObjectTypes(ctx, r.client, objectType); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("object_type"), "Unable to create pipeline", err.Error())
		return
	}
	stages, _ := pipelineStages(ctx, plan.Stages)
	body := map[string]any{
		"name":            plan.Name.ValueString(),
		"description":     stringOrNil(plan.Description),
		"forecastEnabled": plan.ForecastEnabled.ValueBool(),
		"stages":          stagesJSON(stages),
	}
	if isSet(plan.Slug) {
		body["slug"] = plan.Slug.ValueString()
	}
	created, err := writePipeline(ctx, r.client, pipelineCreate(r.client, objectType), body)
	if err != nil {
		detail := describeAPIError(err).Error()
		if holder, found := r.holderOf(ctx, plan, err); found {
			detail += fmt.Sprintf("\n\nHeld by the pipeline %q. If that is this resource, for example after an apply that was cut short, "+
				"import it with `terraform import <address> '%s/%s'`.", holder.Name, objectType, holder.Slug)
		}
		resp.Diagnostics.AddError("Unable to create pipeline", detail)
		return
	}
	if created.ID == "" {
		resp.Diagnostics.AddError("Unable to create pipeline", "The API answered without a pipeline.")
		return
	}
	state := created.model(ctx, plan.ObjectType, &resp.Diagnostics)
	state.ForceDestroy = plan.ForceDestroy
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	state.setIdentity(ctx, resp.Identity, &resp.Diagnostics)
}

func (r *pipelineResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state pipelineModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	pipelines, err := listPipelines(ctx, r.client, state.ObjectType.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read pipeline", describeAPIError(err).Error())
		return
	}
	pipeline, found := findPipeline(pipelines, state.ID.ValueString())
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	forceDestroy := state.ForceDestroy
	state = pipeline.model(ctx, state.ObjectType, &resp.Diagnostics)
	// null right after an import
	if !forceDestroy.IsNull() {
		state.ForceDestroy = forceDestroy
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	state.setIdentity(ctx, resp.Identity, &resp.Diagnostics)
}

func (r *pipelineResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state pipelineModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	objectType, id := state.ObjectType.ValueString(), state.ID.ValueString()
	if err := checkObjectType(objectType); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("object_type"), "Invalid object type", err.Error())
		return
	}
	body, removed := pipelineUpdateBody(ctx, plan, state)
	if len(body) == 0 {
		// force_destroy alone
		resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
		plan.setIdentity(ctx, resp.Identity, &resp.Diagnostics)
		return
	}
	var opts []option.RequestOption
	if len(removed) > 0 {
		opts = append(opts, option.WithQuery("force", "true"))
	}
	updated, err := writePipeline(ctx, r.client, pipelineUpdate(r.client, objectType, id), body, opts...)
	if err != nil {
		detail := describeAPIError(err).Error()
		if holder, found := r.holderOf(ctx, plan, err); found {
			detail += fmt.Sprintf("\n\nHeld by the pipeline %q (%s).", holder.Name, holder.Slug)
		}
		resp.Diagnostics.AddError("Unable to update pipeline", detail)
		return
	}
	// for what wasn't sent, state keeps the plan; the next refresh reports the API's value as drift
	next := plan
	result := updated.model(ctx, plan.ObjectType, &resp.Diagnostics)
	if _, sent := body["name"]; sent {
		next.Name = result.Name
	}
	if _, sent := body["description"]; sent {
		next.Description = result.Description
	}
	if _, sent := body["forecastEnabled"]; sent {
		next.ForecastEnabled = result.ForecastEnabled
	}
	if _, sent := body["stages"]; sent {
		next.Stages = result.Stages
	}
	next.ID, next.Slug = result.ID, result.Slug
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
	next.setIdentity(ctx, resp.Identity, &resp.Diagnostics)
}

func (r *pipelineResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state pipelineModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	pipelines, err := listPipelines(ctx, r.client, state.ObjectType.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to delete pipeline", describeAPIError(err).Error())
		return
	}
	if _, found := findPipeline(pipelines, state.ID.ValueString()); !found {
		return
	}
	remove := pipelineDelete(r.client, state.ObjectType.ValueString(), state.ID.ValueString())
	// The plan can't always warn: with -replace or a tainted resource terraform decides on the
	// delete without the provider seeing one coming.
	if !state.ForceDestroy.ValueBool() {
		count, known, refused := affectedRecords(ctx, remove, nil)
		if refused != nil {
			resp.Diagnostics.AddError("Unable to delete pipeline", describeAPIError(refused).Error())
			return
		}
		if !known {
			resp.Diagnostics.AddError("Unable to delete pipeline",
				"The API didn't say how many records hold this pipeline's stages, so it was left alone. Apply again, or set `force_destroy = true` to skip the check.")
			return
		}
		if count > 0 {
			resp.Diagnostics.AddError("Pipeline has records in its stages", fmt.Sprintf(
				"Deleting pipeline %q would clear the stage of %d record(s), for good. Nothing was deleted. "+
					"If that is intended, set `force_destroy = true`, apply, and then destroy or replace it.", state.Name.ValueString(), count))
			return
		}
	}
	r.client.definitionsWriteLock.Lock()
	err = r.client.deleteRetryingRateLimits(ctx, remove)
	r.client.definitionsWriteLock.Unlock()
	// the definitions just showed it, so a 404 means something else deleted it meanwhile
	if err != nil && !isNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete pipeline", describeAPIError(err).Error())
	}
}

func (r *pipelineResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	objectType, key, ok := strings.Cut(req.ID, "/")
	if req.ID == "" && req.Identity != nil && !req.Identity.Raw.IsNull() {
		var identity pipelineIdentity
		resp.Diagnostics.Append(req.Identity.Get(ctx, &identity)...)
		objectType, key, ok = identity.ObjectType.ValueString(), identity.ID.ValueString(), true
	}
	if !ok || objectType == "" || key == "" {
		resp.Diagnostics.AddError("Invalid import ID",
			"Expected `<object_type>/<pipeline ID or slug>`, for example `$opportunity/$default-pipeline`.")
		return
	}
	pipelines, err := listPipelines(ctx, r.client, objectType)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read pipelines", describeAPIError(err).Error())
		return
	}
	pipeline, found := findPipeline(pipelines, key)
	if !found {
		resp.Diagnostics.AddError("Nothing to import", fmt.Sprintf("There is no pipeline %q on %s.", key, objectType))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("object_type"), objectType)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), pipeline.ID)...)
	pipelineModel{ObjectType: types.StringValue(objectType), ID: types.StringValue(pipeline.ID)}.setIdentity(ctx, resp.Identity, &resp.Diagnostics)
}
