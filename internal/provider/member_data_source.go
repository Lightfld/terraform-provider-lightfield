package provider

import (
	"context"
	"fmt"

	lightfield "github.com/Lightfld/lightfield-go"
	"github.com/Lightfld/lightfield-go/option"
	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ datasource.DataSourceWithConfigure        = (*memberDataSource)(nil)
	_ datasource.DataSourceWithConfigValidators = (*memberDataSource)(nil)
)

type memberDataSource struct {
	client *apiClient
}

func newMemberDataSource() datasource.DataSource {
	return &memberDataSource{}
}

func (d *memberDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_member"
}

func (d *memberDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	computedString := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, Description: description}
	}
	fieldValue := func(description string) schema.SingleNestedAttribute {
		return schema.SingleNestedAttribute{
			Computed:    true,
			Description: description,
			Attributes: map[string]schema.Attribute{
				"value":      computedString("The field value."),
				"value_type": computedString("The data type of the field value."),
			},
		}
	}

	resp.Schema = schema.Schema{
		Description: "A workspace member, looked up by ID or email.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Unique identifier of the member. Set this or email.",
			},
			"email": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Email address of the member, matched case-insensitively. Set this or id.",
			},
			"created_at": computedString("ISO 8601 timestamp of when the member was created."),
			"updated_at": computedString("ISO 8601 timestamp of when the member was last updated, or null."),
			"http_link":  computedString("URL to view the member in the Lightfield web app, or null."),
			"fields": schema.SingleNestedAttribute{
				Computed:    true,
				Description: "Map of field names to their typed values.",
				Attributes: map[string]schema.Attribute{
					"_email": fieldValue("The member's email address."),
					"_name": schema.SingleNestedAttribute{
						Computed:    true,
						Description: "The member's full name.",
						Attributes: map[string]schema.Attribute{
							"value": schema.SingleNestedAttribute{
								Computed:    true,
								Description: "The field value.",
								Attributes: map[string]schema.Attribute{
									"first_name": computedString("The member's first name."),
									"last_name":  computedString("The member's last name."),
								},
							},
							"value_type": computedString("The data type of the field value."),
						},
					},
					"_role": fieldValue("The member's workspace role."),
				},
			},
			"relationships": schema.SingleNestedAttribute{
				Computed:    true,
				Description: "Map of relationship names to their associated entities.",
				Attributes: map[string]schema.Attribute{
					"_user": schema.SingleNestedAttribute{
						Computed:    true,
						Description: "The underlying user record for this workspace member.",
						Attributes: map[string]schema.Attribute{
							"cardinality": computedString("Whether the relationship is has_one or has_many."),
							"object_type": computedString("The type of the related object."),
							"values": schema.ListAttribute{
								Computed:    true,
								ElementType: types.StringType,
								Description: "IDs of the related users.",
							},
						},
					},
				},
			},
		},
	}
}

func (d *memberDataSource) ConfigValidators(_ context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("email")),
	}
}

func (d *memberDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *memberDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var id, email types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("email"), &email)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var rawMember string
	if !id.IsNull() {
		member, err := d.client.Member.Get(ctx, id.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Unable to read member", describeAPIError(err).Error())
			return
		}
		rawMember = member.RawJSON()
	} else {
		// the email filter isn't a declared query param in the spec, so the SDK has no typed field for it
		members, err := d.client.Member.List(ctx, lightfield.MemberListParams{}, option.WithQuery("$email", email.ValueString()))
		if err != nil {
			resp.Diagnostics.AddError("Unable to look up member by email", describeAPIError(err).Error())
			return
		}
		if len(members.Data) != 1 {
			resp.Diagnostics.AddError(
				"Member lookup by email did not match exactly one member",
				fmt.Sprintf("%d members matched email %q.", members.TotalCount, email.ValueString()),
			)
			return
		}
		rawMember = members.Data[0].RawJSON()
	}

	object, err := decodeJSONObject(rawMember)
	if err == nil {
		// state must echo the configured email verbatim; otherwise surface the member's own
		if !email.IsNull() {
			object["email"] = email.ValueString()
		} else if fields, ok := object["fields"].(map[string]any); ok {
			if emailField, ok := fields["$email"].(map[string]any); ok {
				object["email"] = emailField["value"]
			}
		}
		resp.State.Raw, err = stateFromJSON(ctx, resp.State.Schema, object)
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to map member response", err.Error())
	}
}
