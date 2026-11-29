package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

var _ datasource.DataSourceWithConfigure = (*objectDefinitionDataSource)(nil)

type objectDefinitionDataSource struct {
	client *apiClient
}

func newObjectDefinitionDataSource() datasource.DataSource {
	return &objectDefinitionDataSource{}
}

func (d *objectDefinitionDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_object_definition"
}

func (d *objectDefinitionDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *objectDefinitionDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An active custom object type, looked up by slug.",
		Attributes: map[string]schema.Attribute{
			"slug":           schema.StringAttribute{Required: true, Description: "Slug of the object type."},
			"id":             schema.StringAttribute{Computed: true, Description: "ID of the object type."},
			"label_singular": schema.StringAttribute{Computed: true, Description: "Singular display label."},
			"label_plural":   schema.StringAttribute{Computed: true, Description: "Plural display label."},
			"description":    schema.StringAttribute{Computed: true, Description: "Description of the object type, or null when it has none."},
			"icon":           schema.StringAttribute{Computed: true, Description: "Display icon name, or null for the default icon."},
			"created_at":     schema.StringAttribute{Computed: true, Description: "When the object type was created, as an ISO 8601 timestamp."},
			"updated_at":     schema.StringAttribute{Computed: true, Description: "When the object type was last changed, as an ISO 8601 timestamp."},
		},
	}
}

func (d *objectDefinitionDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config objectDefinitionModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	definition, err := getObjectDefinition(ctx, d.client, config.Slug.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read object definition", describeAPIError(err).Error())
		return
	}
	if definition.Archived {
		resp.Diagnostics.AddError("Unable to read object definition", fmt.Sprintf("The custom object type %q is archived.", definition.Slug))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, definition.model())...)
}
