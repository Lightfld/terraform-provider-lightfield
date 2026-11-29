package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSourceWithConfigure = (*memberGroupDataSource)(nil)

type memberGroupDataSource struct {
	client *apiClient
}

func newMemberGroupDataSource() datasource.DataSource {
	return &memberGroupDataSource{}
}

func (d *memberGroupDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_member_group"
}

func (d *memberGroupDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *memberGroupDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An active permission group, looked up by ID. Requires an owner or admin API key and the RBAC entitlement.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Required:    true,
				Description: "Group ID, starting with `grp_`.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(canonicalGroupID, "must be a group ID starting with grp_"),
				},
			},
			"name":        schema.StringAttribute{Computed: true, Description: "Group name."},
			"description": schema.StringAttribute{Computed: true, Description: "Group description, or null."},
			"member_ids": schema.SetAttribute{
				Computed:    true,
				ElementType: types.StringType,
				Description: "`mem_` IDs of the group's members.",
			},
			"created_at": schema.StringAttribute{Computed: true, Description: "ISO 8601 timestamp of when the group was created."},
			"updated_at": schema.StringAttribute{Computed: true, Description: "ISO 8601 timestamp of when the group was last updated."},
		},
	}
}

func (d *memberGroupDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config memberGroupModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	group, err := getMemberGroup(ctx, d.client, config.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read member group", describeAPIError(err).Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, group.model())...)
}
