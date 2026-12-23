package provider

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/Lightfld/lightfield-go/option"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/list"
	listschema "github.com/hashicorp/terraform-plugin-framework/list/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// what `terraform import` and `terraform query` address a resource by when its ID is all it takes
type idIdentity struct {
	ID types.String `tfsdk:"id"`
}

var idIdentitySchema = identityschema.Schema{
	Attributes: map[string]identityschema.Attribute{
		"id": identityschema.StringAttribute{RequiredForImport: true, Description: "ID of the resource."},
	},
}

func setIDIdentity(ctx context.Context, identity *tfsdk.ResourceIdentity, id string, diags *diag.Diagnostics) {
	if identity != nil {
		diags.Append(identity.Set(ctx, idIdentity{ID: types.StringValue(id)})...)
	}
}

// the ID an import names, from `terraform import` or an import block's identity
func importedID(ctx context.Context, req resource.ImportStateRequest, diags *diag.Diagnostics) string {
	if req.ID != "" || req.Identity == nil || req.Identity.Raw.IsNull() {
		return req.ID
	}
	var identity idIdentity
	diags.Append(req.Identity.Get(ctx, &identity)...)
	return identity.ID.ValueString()
}

const listPageSize = 25 // the API's maximum

// walks an offset-paginated list endpoint until visit returns false
func eachListed[T any](ctx context.Context, page func(limit, offset int) sdkCall, visit func(T) bool) error {
	for offset := 0; ; offset += listPageSize {
		raw, err := page(listPageSize, offset).send(ctx, nil)
		if err != nil {
			return describeAPIError(err)
		}
		var page struct {
			Data []T `json:"data"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return err
		}
		for _, item := range page.Data {
			if !visit(item) {
				return nil
			}
		}
		if len(page.Data) < listPageSize {
			return nil
		}
	}
}

func listFailure(summary string, err error) list.ListResult {
	var diags diag.Diagnostics
	diags.AddError(summary, err.Error())
	return list.ListResult{Diagnostics: diags}
}

// Backs `terraform query` for the active member groups.
type memberGroupListResource struct {
	client *apiClient
}

var _ list.ListResourceWithConfigure = (*memberGroupListResource)(nil)

func newMemberGroupListResource() list.ListResource {
	return &memberGroupListResource{}
}

func (l *memberGroupListResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_member_group"
}

func (l *memberGroupListResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	l.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (l *memberGroupListResource) ListResourceConfigSchema(_ context.Context, _ list.ListResourceSchemaRequest, resp *list.ListResourceSchemaResponse) {
	resp.Schema = listschema.Schema{}
}

func (l *memberGroupListResource) List(ctx context.Context, req list.ListRequest, stream *list.ListResultsStream) {
	stream.Results = func(push func(list.ListResult) bool) {
		listed := int64(0)
		// not in the SDK yet
		groupsPage := func(limit, offset int) sdkCall {
			return func(ctx context.Context, opts ...option.RequestOption) error {
				paging := []option.RequestOption{option.WithQuery("limit", strconv.Itoa(limit)), option.WithQuery("offset", strconv.Itoa(offset))}
				return untypedGet(l.client, "v1/groups")(ctx, append(paging, opts...)...)
			}
		}
		err := eachListed(ctx, groupsPage, func(group memberGroupResponse) bool {
			if req.Limit > 0 && listed >= req.Limit {
				return false
			}
			listed++
			result := req.NewListResult(ctx)
			result.DisplayName = group.Name
			setIDIdentity(ctx, result.Identity, group.ID, &result.Diagnostics)
			if req.IncludeResource {
				result.Diagnostics.Append(result.Resource.Set(ctx, group.model())...)
			}
			return push(result)
		})
		if err != nil {
			push(listFailure("Unable to list member groups", err))
		}
	}
}

// Backs `terraform query` for the workspace's automations.
type automationListResource struct {
	client *apiClient
}

var _ list.ListResourceWithConfigure = (*automationListResource)(nil)

func newAutomationListResource() list.ListResource {
	return &automationListResource{}
}

func (l *automationListResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_automation"
}

func (l *automationListResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	l.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (l *automationListResource) ListResourceConfigSchema(_ context.Context, _ list.ListResourceSchemaRequest, resp *list.ListResourceSchemaResponse) {
	resp.Schema = listschema.Schema{}
}

func (l *automationListResource) List(ctx context.Context, req list.ListRequest, stream *list.ListResultsStream) {
	automations := &automationResource{client: l.client}
	stream.Results = func(push func(list.ListResult) bool) {
		listed := int64(0)
		// the list holds previews only
		type preview struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		automationsPage := func(limit, offset int) sdkCall { return automationsPage(l.client, limit, offset) }
		err := eachListed(ctx, automationsPage, func(item preview) bool {
			if req.Limit > 0 && listed >= req.Limit {
				return false
			}
			listed++
			result := req.NewListResult(ctx)
			result.DisplayName = item.Name
			setIDIdentity(ctx, result.Identity, item.ID, &result.Diagnostics)
			if req.IncludeResource {
				automation, err := automations.read(ctx, item.ID)
				if err != nil {
					result.Diagnostics.AddError("Unable to read automation "+item.ID, describeAPIError(err).Error())
				} else {
					result.Diagnostics.Append(result.Resource.Set(ctx, automation.model(ctx))...)
				}
			}
			return push(result)
		})
		if err != nil {
			push(listFailure("Unable to list automations", err))
		}
	}
}

// Backs `terraform query` for pipelines, on one object type or all of them.
type pipelineListResource struct {
	client *apiClient
}

var _ list.ListResourceWithConfigure = (*pipelineListResource)(nil)

func newPipelineListResource() list.ListResource {
	return &pipelineListResource{}
}

func (l *pipelineListResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_pipeline"
}

func (l *pipelineListResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	l.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (l *pipelineListResource) ListResourceConfigSchema(_ context.Context, _ list.ListResourceSchemaRequest, resp *list.ListResourceSchemaResponse) {
	resp.Schema = listschema.Schema{
		Attributes: map[string]listschema.Attribute{
			"object_type": listschema.StringAttribute{
				Optional:    true,
				Description: "`$account`, `$contact`, `$opportunity`, or the slug of a custom object. Every one of them when left out.",
			},
		},
	}
}

func (l *pipelineListResource) List(ctx context.Context, req list.ListRequest, stream *list.ListResultsStream) {
	var config struct {
		ObjectType types.String `tfsdk:"object_type"`
	}
	if diags := req.Config.Get(ctx, &config); diags.HasError() {
		stream.Results = list.ListResultsStreamDiagnostics(diags)
		return
	}
	objectTypes := []string{config.ObjectType.ValueString()}
	if config.ObjectType.IsNull() {
		var err error
		if objectTypes, err = definitionObjectTypes(ctx, l.client); err != nil {
			stream.Results = func(push func(list.ListResult) bool) { push(listFailure("Unable to list object types", err)) }
			return
		}
	}
	stream.Results = func(push func(list.ListResult) bool) {
		listed := int64(0)
		for _, objectType := range objectTypes {
			pipelines, err := listPipelines(ctx, l.client, objectType)
			if err != nil {
				push(listFailure("Unable to read pipelines of "+objectType, describeAPIError(err)))
				return
			}
			for _, pipeline := range pipelines {
				if req.Limit > 0 && listed >= req.Limit {
					return
				}
				listed++
				result := req.NewListResult(ctx)
				result.DisplayName = objectType + "/" + pipeline.Slug + " (" + pipeline.Name + ")"
				result.Diagnostics.Append(result.Identity.Set(ctx, pipelineIdentity{
					ObjectType: types.StringValue(objectType),
					ID:         types.StringValue(pipeline.ID),
				})...)
				if req.IncludeResource {
					model := pipeline.model(ctx, types.StringValue(objectType), &result.Diagnostics)
					result.Diagnostics.Append(result.Resource.Set(ctx, model)...)
				}
				if !push(result) {
					return
				}
			}
		}
	}
}

// Backs `terraform query` for object permissions. Every object type has a set of rules, the
// default one when nobody has changed them, so every type is listed.
type objectPermissionsListResource struct {
	client *apiClient
}

var _ list.ListResourceWithConfigure = (*objectPermissionsListResource)(nil)

func newObjectPermissionsListResource() list.ListResource {
	return &objectPermissionsListResource{}
}

func (l *objectPermissionsListResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_object_permissions"
}

func (l *objectPermissionsListResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	l.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (l *objectPermissionsListResource) ListResourceConfigSchema(_ context.Context, _ list.ListResourceSchemaRequest, resp *list.ListResourceSchemaResponse) {
	resp.Schema = listschema.Schema{
		Description: "Lists the permissions of every object type, including types whose rules nobody has changed: those import with their default workspace level and no other rules.",
		Attributes: map[string]listschema.Attribute{
			"object_type": listschema.StringAttribute{
				Optional:    true,
				Description: "`$account`, `$contact`, `$opportunity`, or the slug of a custom object. Every one of them when left out.",
			},
		},
	}
}

func (l *objectPermissionsListResource) List(ctx context.Context, req list.ListRequest, stream *list.ListResultsStream) {
	var config struct {
		ObjectType types.String `tfsdk:"object_type"`
	}
	if diags := req.Config.Get(ctx, &config); diags.HasError() {
		stream.Results = list.ListResultsStreamDiagnostics(diags)
		return
	}
	objectTypes := []string{config.ObjectType.ValueString()}
	if config.ObjectType.IsNull() {
		var err error
		if objectTypes, err = definitionObjectTypes(ctx, l.client); err != nil {
			stream.Results = func(push func(list.ListResult) bool) { push(listFailure("Unable to list object types", err)) }
			return
		}
	}
	stream.Results = func(push func(list.ListResult) bool) {
		for listed, objectType := range objectTypes {
			if req.Limit > 0 && int64(listed) >= req.Limit {
				return
			}
			rules, err := getObjectPermissions(ctx, l.client, objectType)
			if err != nil {
				push(listFailure("Unable to read permissions of "+objectType, describeAPIError(err)))
				return
			}
			result := req.NewListResult(ctx)
			result.DisplayName = objectType + " (" + rules.describe() + ")"
			result.Diagnostics.Append(result.Identity.Set(ctx, objectPermissionsIdentity{ObjectType: types.StringValue(objectType)})...)
			if req.IncludeResource {
				model, err := rules.model(types.StringValue(objectType))
				if err != nil {
					result.Diagnostics.AddError("Unexpected object permissions response", err.Error())
				}
				result.Diagnostics.Append(result.Resource.Set(ctx, model)...)
			}
			if !push(result) {
				return
			}
		}
	}
}

// Backs `terraform query` for the workspace's settings.
type workspaceSettingsListResource struct {
	client *apiClient
}

var _ list.ListResourceWithConfigure = (*workspaceSettingsListResource)(nil)

func newWorkspaceSettingsListResource() list.ListResource {
	return &workspaceSettingsListResource{}
}

func (l *workspaceSettingsListResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_settings"
}

func (l *workspaceSettingsListResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	l.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (l *workspaceSettingsListResource) ListResourceConfigSchema(_ context.Context, _ list.ListResourceSchemaRequest, resp *list.ListResourceSchemaResponse) {
	resp.Schema = listschema.Schema{
		Description: "Lists the workspace's settings so they can be imported.",
	}
}

func (l *workspaceSettingsListResource) List(ctx context.Context, req list.ListRequest, stream *list.ListResultsStream) {
	stream.Results = func(push func(list.ListResult) bool) {
		settings, err := getWorkspaceSettings(ctx, l.client)
		if err != nil {
			push(listFailure("Unable to read workspace settings", describeAPIError(err)))
			return
		}
		result := req.NewListResult(ctx)
		result.DisplayName = workspaceSettingsID + " (" + settings.describe() + ")"
		setIDIdentity(ctx, result.Identity, workspaceSettingsID, &result.Diagnostics)
		if req.IncludeResource {
			model := settings.model(&result.Diagnostics)
			if !result.Diagnostics.HasError() {
				result.Diagnostics.Append(result.Resource.Set(ctx, model)...)
			}
		}
		push(result)
	}
}
