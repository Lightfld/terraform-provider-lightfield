package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	lightfield "github.com/Lightfld/lightfield-go"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// TODO: Use typed SDK methods once the group endpoints are published in OpenAPI.

var (
	_ resource.ResourceWithConfigure   = (*memberGroupResource)(nil)
	_ resource.ResourceWithImportState = (*memberGroupResource)(nil)
	_ resource.ResourceWithIdentity    = (*memberGroupResource)(nil)
)

type memberGroupResource struct {
	client *apiClient
}

type memberGroupModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	MemberIDs   types.Set    `tfsdk:"member_ids"`
	CreatedAt   types.String `tfsdk:"created_at"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
}

type memberGroupResponse struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description *string  `json:"description"`
	MemberIDs   []string `json:"memberIds"`
	ArchivedAt  *string  `json:"archivedAt"`
	CreatedAt   string   `json:"createdAt"`
	UpdatedAt   string   `json:"updatedAt"`
}

func (g memberGroupResponse) model() memberGroupModel {
	// other writers can store "", which config can't express
	if g.Description != nil && *g.Description == "" {
		g.Description = nil
	}
	members := make([]attr.Value, len(g.MemberIDs))
	for i, id := range g.MemberIDs {
		members[i] = types.StringValue(id)
	}
	return memberGroupModel{
		ID:          types.StringValue(g.ID),
		Name:        types.StringValue(g.Name),
		Description: types.StringPointerValue(g.Description),
		MemberIDs:   types.SetValueMust(types.StringType, members),
		CreatedAt:   types.StringValue(g.CreatedAt),
		UpdatedAt:   types.StringValue(g.UpdatedAt),
	}
}

// the API also accepts unprefixed IDs but returns prefixed ones, which wouldn't match config
var (
	canonicalGroupID  = regexp.MustCompile(`^grp_\S+$`)
	canonicalMemberID = regexp.MustCompile(`^mem_\S+$`)
)

func memberGroupPath(id string) string {
	return "v1/groups/" + url.PathEscape(id)
}

// excludes archived groups, which 404
func getMemberGroup(ctx context.Context, client *apiClient, id string) (memberGroupResponse, error) {
	var group memberGroupResponse
	err := client.Get(ctx, memberGroupPath(id), nil, &group)
	return group, err
}

func apiErrorCode(err error) string {
	var apiError *lightfield.Error
	if !errors.As(err, &apiError) {
		return ""
	}
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(apiError.RawJSON()), &payload)
	return payload.Error.Code
}

// a backend without the group routes also answers 404, without this code
func isGroupNotFound(err error) bool {
	return isNotFound(err) && apiErrorCode(err) == "group.not_found"
}

// SDK retries are off: they'd repeat a create whose response was lost
func postMemberGroup(ctx context.Context, client *apiClient, apiPath string, body any) (memberGroupResponse, error) {
	var group memberGroupResponse
	raw, err := retryingTaken(ctx, []string{"group.name_taken"}, func() ([]byte, error) {
		return client.postRetryingRateLimits(ctx, untypedPost(client, apiPath), body)
	})
	if err != nil {
		return group, err
	}
	return group, json.Unmarshal(raw, &group)
}

func memberIDList(ctx context.Context, set types.Set, diags *diag.Diagnostics) []string {
	ids := []string{}
	diags.Append(set.ElementsAs(ctx, &ids, false)...)
	return ids
}

func newMemberGroupResource() resource.Resource {
	return &memberGroupResource{}
}

func (r *memberGroupResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_member_group"
}

func (r *memberGroupResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *memberGroupResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = idIdentitySchema
}

func (r *memberGroupResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}

	resp.Schema = schema.Schema{
		Description: "A permission group of workspace members. Requires an owner or admin API key and the RBAC entitlement. " +
			"Destroying it archives the group, suspending its grants but keeping its membership and permission rules; " +
			"creating the same name again restores the group with the configured members.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Group ID, starting with `grp_`.",
				PlanModifiers: keep,
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Group name, unique in the workspace and case-sensitive. At most 255 characters, counted in UTF-16 code units.",
				Validators:  []validator.String{notBlank{}, noSurroundingSpace{}, utf16Length{min: 1, max: 255}},
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Description: "Group description, at most 511 characters, counted in UTF-16 code units. Removing it clears the description.",
				Validators:  []validator.String{utf16Length{min: 1, max: 511}},
			},
			"member_ids": schema.SetAttribute{
				Required:    true,
				ElementType: types.StringType,
				Description: "Complete membership: `mem_` IDs, such as `data.lightfield_member.<name>.id`. " +
					"Members added outside Terraform are removed; an empty set removes every member.",
				Validators: []validator.Set{
					setvalidator.NoNullValues(),
					setvalidator.ValueStringsAre(
						stringvalidator.RegexMatches(canonicalMemberID, "must be a member ID starting with mem_"),
					),
				},
			},
			"created_at": schema.StringAttribute{
				Computed:      true,
				Description:   "ISO 8601 timestamp of when the group was created.",
				PlanModifiers: keep,
			},
			"updated_at": schema.StringAttribute{
				Computed:    true,
				Description: "ISO 8601 timestamp of when the group was last updated.",
			},
		},
	}
}

func (r *memberGroupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan memberGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	memberIDs := memberIDList(ctx, plan.MemberIDs, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// restores an archived group with the same name, keeping its ID and grants
	body := map[string]any{
		"name":        plan.Name.ValueString(),
		"description": stringOrNil(plan.Description),
		"memberIds":   memberIDs,
	}
	created, err := postMemberGroup(ctx, r.client, "v1/groups", body)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create member group", describeAPIError(err).Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, created.model())...)
	setIDIdentity(ctx, resp.Identity, created.ID, &resp.Diagnostics)
}

func (r *memberGroupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state memberGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	group, err := getMemberGroup(ctx, r.client, state.ID.ValueString())
	if isGroupNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read member group", describeAPIError(err).Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, group.model())...)
	setIDIdentity(ctx, resp.Identity, group.ID, &resp.Diagnostics)
}

func (r *memberGroupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state memberGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// the API keeps what's omitted, so edits made in the app since the plan survive
	body := map[string]any{}
	next := plan
	if !plan.Name.Equal(state.Name) {
		body["name"] = plan.Name.ValueString()
	}
	if !plan.Description.Equal(state.Description) {
		body["description"] = stringOrNil(plan.Description)
	}
	if !plan.MemberIDs.Equal(state.MemberIDs) {
		body["memberIds"] = map[string]any{"replace": memberIDList(ctx, plan.MemberIDs, &resp.Diagnostics)}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	updated, err := postMemberGroup(ctx, r.client, memberGroupPath(state.ID.ValueString()), body)
	if err != nil {
		resp.Diagnostics.AddError("Unable to update member group", describeAPIError(err).Error())
		return
	}
	// the API edits archived groups without restoring them
	if updated.ArchivedAt != nil {
		resp.Diagnostics.AddError("Member group was archived",
			"Group "+updated.ID+" was archived outside Terraform. Apply again to restore it.")
		return
	}
	// for what wasn't sent, state keeps the plan; the next refresh reports the API's value as drift
	result := updated.model()
	if _, sent := body["name"]; sent {
		next.Name = result.Name
	}
	if _, sent := body["description"]; sent {
		next.Description = result.Description
	}
	if _, sent := body["memberIds"]; sent {
		next.MemberIDs = result.MemberIDs
	}
	next.ID, next.CreatedAt, next.UpdatedAt = result.ID, result.CreatedAt, result.UpdatedAt
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
	setIDIdentity(ctx, resp.Identity, updated.ID, &resp.Diagnostics)
}

func (r *memberGroupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state memberGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.client.Delete(ctx, memberGroupPath(state.ID.ValueString()), nil, nil)
	if err != nil && !isGroupNotFound(err) {
		resp.Diagnostics.AddError("Unable to archive member group", describeAPIError(err).Error())
	}
}

func (r *memberGroupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// "" and "." would read the list endpoint, which answers 200 with no group in it
	id := importedID(ctx, req, &resp.Diagnostics)
	if strings.Trim(id, ".") == "" {
		resp.Diagnostics.AddError("Invalid import ID", "Expected a group ID, for example `grp_...`.")
		return
	}
	group, err := getMemberGroup(ctx, r.client, id)
	if isGroupNotFound(err) {
		resp.Diagnostics.AddError("Nothing to import", fmt.Sprintf(
			"There is no active member group with the ID %q. An archived group can't be imported; "+
				"a resource with the same name restores it on apply.", id))
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read member group", describeAPIError(err).Error())
		return
	}
	// the API also answers to the ID without its prefix
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), group.ID)...)
	setIDIdentity(ctx, resp.Identity, group.ID, &resp.Diagnostics)
}
