package provider

import (
	"context"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/list"
	listschema "github.com/hashicorp/terraform-plugin-framework/list/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ list.ListResourceWithConfigure = (*objectDefinitionListResource)(nil)

// Backs `terraform query` for the active custom object types.
type objectDefinitionListResource struct {
	client *apiClient
}

func newObjectDefinitionListResource() list.ListResource {
	return &objectDefinitionListResource{}
}

func (l *objectDefinitionListResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_object_definition"
}

func (l *objectDefinitionListResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	l.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (l *objectDefinitionListResource) ListResourceConfigSchema(_ context.Context, _ list.ListResourceSchemaRequest, resp *list.ListResourceSchemaResponse) {
	resp.Schema = listschema.Schema{}
}

func (l *objectDefinitionListResource) List(ctx context.Context, req list.ListRequest, stream *list.ListResultsStream) {
	objectTypes, err := definitionObjectTypes(ctx, l.client)
	if err != nil {
		var diags diag.Diagnostics
		diags.AddError("Unable to list object types", err.Error())
		stream.Results = list.ListResultsStreamDiagnostics(diags)
		return
	}
	stream.Results = func(push func(list.ListResult) bool) {
		listed := int64(0)
		for _, slug := range objectTypes {
			if slices.Contains(builtInObjectTypes, slug) {
				continue
			}
			if req.Limit > 0 && listed >= req.Limit {
				return
			}
			listed++
			result := req.NewListResult(ctx)
			definition, err := getObjectDefinition(ctx, l.client, slug)
			if err != nil {
				result.Diagnostics.AddError("Unable to read object definition "+slug, describeAPIError(err).Error())
				push(result)
				return
			}
			result.DisplayName = slug + " (" + definition.LabelSingular + ")"
			result.Diagnostics.Append(result.Identity.Set(ctx, objectDefinitionIdentity{Slug: types.StringValue(slug)})...)
			if req.IncludeResource {
				result.Diagnostics.Append(result.Resource.Set(ctx, definition.model())...)
			}
			if !push(result) {
				return
			}
		}
	}
}
