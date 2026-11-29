package provider

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/list"
	listschema "github.com/hashicorp/terraform-plugin-framework/list/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

var _ list.ListResourceWithConfigure = (*definitionListResource)(nil)

// Backs `terraform query`, which finds existing definitions and writes their import and
// resource blocks. One instance per kind of definition.
type definitionListResource struct {
	client *apiClient

	typeName string
	section  string // key of the definitions response this kind lives under
	// built-in ($) definitions of this kind can be changed, so listing them is offered
	builtInsWritable bool
	idless           bool // see definitionKind
	manageable       func(key string, definition map[string]any) bool
	state            func(ctx context.Context, schema interface{ Type() attr.Type }, objectType, key string, definition map[string]any) (tftypes.Value, error)
}

type definitionListModel struct {
	ObjectType     types.String `tfsdk:"object_type"`
	IncludeBuiltIn types.Bool   `tfsdk:"include_built_in"`
}

// identity shared by every kind: what `terraform import` and `terraform query` address a definition by
type definitionIdentity struct {
	ObjectType types.String `tfsdk:"object_type"`
	Key        types.String `tfsdk:"key"`
}

func (l *definitionListResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + l.typeName
}

func (l *definitionListResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	l.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (l *definitionListResource) ListResourceConfigSchema(_ context.Context, _ list.ListResourceSchemaRequest, resp *list.ListResourceSchemaResponse) {
	includeBuiltIn := "Built-in definitions (keys starting with `$`) of this kind can't be changed, so this has no effect."
	if l.builtInsWritable {
		includeBuiltIn = "Also list built-in definitions (keys starting with `$`) that can be changed. Off by default: destroying one archives it."
	}
	resp.Schema = listschema.Schema{
		Attributes: map[string]listschema.Attribute{
			"object_type": listschema.StringAttribute{
				Optional:    true,
				Description: "`$account`, `$contact`, `$opportunity`, or the slug of a custom object. Every one of them when left out.",
			},
			"include_built_in": listschema.BoolAttribute{Optional: true, Description: includeBuiltIn},
		},
	}
}

func (l *definitionListResource) List(ctx context.Context, req list.ListRequest, stream *list.ListResultsStream) {
	var config definitionListModel
	diags := req.Config.Get(ctx, &config)
	if diags.HasError() {
		stream.Results = list.ListResultsStreamDiagnostics(diags)
		return
	}

	objectTypes := []string{config.ObjectType.ValueString()}
	if config.ObjectType.IsNull() {
		var err error
		if objectTypes, err = definitionObjectTypes(ctx, l.client); err != nil {
			diags.AddError("Unable to list object types", err.Error())
			stream.Results = list.ListResultsStreamDiagnostics(diags)
			return
		}
	}
	includeBuiltIn := l.builtInsWritable && config.IncludeBuiltIn.ValueBool()

	stream.Results = func(push func(list.ListResult) bool) {
		// relationships and groups are listed under both object types they connect
		listedIDs := map[any]bool{}
		for _, objectType := range objectTypes {
			definitions, err := getDefinitions(ctx, l.client, objectType)
			if err != nil {
				var diags diag.Diagnostics
				diags.AddError("Unable to read definitions of "+objectType, err.Error())
				push(list.ListResult{Diagnostics: diags})
				return
			}
			section, _ := definitions[l.section].(map[string]any)
			for _, key := range slices.Sorted(maps.Keys(section)) {
				definition, _ := section[key].(map[string]any)
				id := definition["id"]
				if l.idless {
					id = objectType + "/" + key
				}
				if id == nil || definition["archived"] == true || listedIDs[id] {
					continue
				}
				// a rule's `$` is just a character: rules have no built-ins
				if strings.HasPrefix(key, "$") && !includeBuiltIn && !l.idless {
					continue
				}
				if l.manageable != nil && !l.manageable(key, definition) {
					continue
				}
				// with includeArchived the API also returns definitions whose other end is an archived object, which the app hides
				if related, _ := definition["objectType"].(string); archivedObjectType(ctx, l.client, related) != "" {
					continue
				}
				if req.Limit > 0 && int64(len(listedIDs)) >= req.Limit {
					return
				}
				listedIDs[id] = true

				result := req.NewListResult(ctx)
				label, _ := definition["label"].(string)
				if name, ok := definition["name"].(string); ok && label == "" {
					label = name
				}
				result.DisplayName = objectType + "/" + key + " (" + label + ")"
				result.Diagnostics.Append(result.Identity.Set(ctx, definitionIdentity{
					ObjectType: types.StringValue(objectType),
					Key:        types.StringValue(key),
				})...)
				if req.IncludeResource {
					raw, err := l.state(ctx, result.Resource.Schema, objectType, key, definition)
					if err != nil {
						result.Diagnostics.AddError("Unable to map definition "+objectType+"/"+key, err.Error())
					}
					result.Resource.Raw = raw
				}
				if !push(result) {
					return
				}
			}
		}
	}
}

func newAttributeDefinitionListResource() list.ListResource {
	return &definitionListResource{
		typeName:         "_attribute_definition",
		section:          "fieldDefinitions",
		builtInsWritable: true,
		manageable: func(key string, field map[string]any) bool {
			return unmanageableField(key, field) == ""
		},
		state: func(ctx context.Context, schema interface{ Type() attr.Type }, objectType, key string, field map[string]any) (tftypes.Value, error) {
			known := attributeDefinitionModel{ObjectType: types.StringValue(objectType), Key: types.StringValue(key)}
			return attributeDefinitionState(ctx, schema, known, field)
		},
	}
}

func newRelationshipDefinitionListResource() list.ListResource {
	return &definitionListResource{
		typeName: "_relationship_definition",
		section:  relationshipDefinitionKind.section,
		state:    relationshipDefinitionState,
	}
}

func newRelationshipGroupListResource() list.ListResource {
	return &definitionListResource{
		typeName: "_relationship_group",
		section:  relationshipGroupKind.section,
		state:    relationshipGroupState,
	}
}

func newValidationRuleListResource() list.ListResource {
	return &definitionListResource{
		typeName: "_validation_rule",
		section:  validationRuleKind.section,
		idless:   true,
		state: func(ctx context.Context, schema interface{ Type() attr.Type }, objectType, key string, rule map[string]any) (tftypes.Value, error) {
			known := validationRuleModel{ObjectType: types.StringValue(objectType), Key: types.StringValue(key)}
			return validationRuleState(ctx, schema, known, rule)
		},
	}
}
