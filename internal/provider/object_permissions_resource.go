package provider

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// TODO: Use typed SDK methods once the object permission endpoints are published in OpenAPI.

var (
	_ resource.ResourceWithConfigure      = (*objectPermissionsResource)(nil)
	_ resource.ResourceWithImportState    = (*objectPermissionsResource)(nil)
	_ resource.ResourceWithIdentity       = (*objectPermissionsResource)(nil)
	_ resource.ResourceWithValidateConfig = (*objectPermissionsResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*objectPermissionsResource)(nil)
)

var builtInPermissionsPaths = map[string]string{
	"$account":     "v1/accounts/permissions",
	"$contact":     "v1/contacts/permissions",
	"$opportunity": "v1/opportunities/permissions",
}

const (
	ownerDeleteLevel = "EDIT_OWNER_DELETE"
	workspaceGrantee = "workspace"
	memberPrefix     = "mem_"
	groupPrefix      = "grp_"
)

// The types whose default workspace level keeps trashing and restoring to record owners.
var ownerDeleteObjectTypes = []string{"$account", "$opportunity"}

var (
	permissionLevels   = []string{"NONE", "VIEW", "CREATE", "EDIT", "FULL"}
	permissionMemberID = regexp.MustCompile(`^` + memberPrefix + `[^\s/\p{Cc}]+$`)
	permissionGroupID  = regexp.MustCompile(`^` + groupPrefix + `[^\s/\p{Cc}]+$`)
)

var permissionObjectTypeValidators = []validator.String{
	notObjectTypeAlias{},
	stringvalidator.Any(
		stringvalidator.OneOf("$account", "$contact", "$opportunity"),
		stringvalidator.RegexMatches(customObjectSlug, "must be a custom object slug"),
	),
}

func objectPermissionsPath(objectType string) (string, error) {
	if path, ok := builtInPermissionsPaths[objectType]; ok {
		return path, nil
	}
	if _, ok := builtInPermissionsPaths["$"+objectType]; ok {
		return "", fmt.Errorf("use %q instead of %q; built-in object types start with $", "$"+objectType, objectType)
	}
	if !customObjectSlug.MatchString(objectType) {
		return "", fmt.Errorf("%q isn't an object type with permissions; use $account, $contact, $opportunity or a custom object slug", objectType)
	}
	return "v1/objects/" + objectType + "/permissions", nil
}

type permissionRule struct {
	Grantee string `json:"grantee"`
	Level   string `json:"level"`
}

// The POST body, and the GET/POST response minus objectType.
type objectPermissionRules struct {
	Rules []permissionRule `json:"rules"`
}

func (r objectPermissionRules) model(objectType types.String) (objectPermissionsResourceModel, error) {
	model := objectPermissionsResourceModel{ID: objectType, ObjectType: objectType, Members: map[string]string{}, Groups: map[string]string{}}
	for _, rule := range r.Rules {
		switch {
		case rule.Grantee == workspaceGrantee:
			model.Workspace = types.StringValue(rule.Level)
		case strings.HasPrefix(rule.Grantee, memberPrefix):
			model.Members[rule.Grantee] = rule.Level
		case strings.HasPrefix(rule.Grantee, groupPrefix):
			model.Groups[rule.Grantee] = rule.Level
		default:
			return model, fmt.Errorf("the API returned a rule for unknown grantee %q", rule.Grantee)
		}
	}
	if model.Workspace.IsNull() {
		return model, fmt.Errorf("the API returned no %s rule", workspaceGrantee)
	}
	return model, nil
}

func getObjectPermissions(ctx context.Context, client *apiClient, objectType string) (objectPermissionRules, error) {
	var rules objectPermissionRules
	path, err := objectPermissionsPath(objectType)
	if err == nil {
		err = client.Get(ctx, path, nil, &rules)
	}
	return rules, err
}

func replaceObjectPermissions(ctx context.Context, client *apiClient, objectType string, replacement objectPermissionRules) (objectPermissionRules, error) {
	var rules objectPermissionRules
	path, err := objectPermissionsPath(objectType)
	if err == nil {
		err = client.Post(ctx, path, replacement, &rules)
	}
	return rules, err
}

// Only a successful settings response proves archival; an uncoded 404 can mean a missing route.
func objectTypeGone(ctx context.Context, client *apiClient, objectType string) bool {
	if _, builtIn := builtInPermissionsPaths[objectType]; builtIn {
		return false
	}
	definition, err := getObjectDefinition(ctx, client, objectType)
	return err == nil && definition.Archived
}

type objectPermissionsResource struct {
	client *apiClient
}

type objectPermissionsResourceModel struct {
	ID         types.String      `tfsdk:"id"`
	ObjectType types.String      `tfsdk:"object_type"`
	Workspace  types.String      `tfsdk:"workspace"`
	Members    map[string]string `tfsdk:"members"`
	Groups     map[string]string `tfsdk:"groups"`
}

type objectPermissionsIdentity struct {
	ObjectType types.String `tfsdk:"object_type"`
}

func (m objectPermissionsResourceModel) rules() objectPermissionRules {
	rules := []permissionRule{{Grantee: workspaceGrantee, Level: m.Workspace.ValueString()}}
	for _, id := range slices.Sorted(maps.Keys(m.Members)) {
		rules = append(rules, permissionRule{Grantee: id, Level: m.Members[id]})
	}
	for _, id := range slices.Sorted(maps.Keys(m.Groups)) {
		rules = append(rules, permissionRule{Grantee: id, Level: m.Groups[id]})
	}
	return objectPermissionRules{Rules: rules}
}

func newObjectPermissionsResource() resource.Resource {
	return &objectPermissionsResource{}
}

func (r *objectPermissionsResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_object_permissions"
}

func (r *objectPermissionsResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *objectPermissionsResource) IdentitySchema(_ context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	resp.IdentitySchema = identityschema.Schema{
		Attributes: map[string]identityschema.Attribute{
			"object_type": identityschema.StringAttribute{
				RequiredForImport: true,
				Description:       "`$account`, `$contact`, `$opportunity`, or the slug of a custom object.",
			},
		},
	}
}

func grantMapValidators(id *regexp.Regexp, message string) []validator.Map {
	return []validator.Map{
		mapvalidator.KeysAre(stringvalidator.RegexMatches(id, message)),
		mapvalidator.NoNullValues(),
		mapvalidator.ValueStringsAre(stringvalidator.OneOf(permissionLevels...)),
	}
}

const permissionLevelDescription = "`NONE`, `VIEW`, `CREATE`, `EDIT` or `FULL`; each includes the levels before it."

const ruleLevelDescription = permissionLevelDescription + " `NONE` and `VIEW` need read visibility to be available to the workspace."

const workspaceLevelDescription = "The level of every member no member or group rule names. " + permissionLevelDescription +
	" `NONE` needs read visibility to be available to the workspace, and turns read visibility on for the type, which can't be turned off: those members then see only record names. " +
	"On `$account` and `$opportunity`, `EDIT_OWNER_DELETE`, the default there, is `EDIT` except that members no other rule gives `EDIT` or `FULL` " +
	"can trash and restore only records they own. `EDIT` lets every member trash and restore any record."

const resetDescription = "Destroying it, or changing `object_type`, resets the type to its default: a workspace level of `EDIT_OWNER_DELETE` on `$account` and `$opportunity`, " +
	"`EDIT` otherwise, and no member or group rules. Writes stay enforced, which changes nothing at those levels, and read visibility stays on if a workspace `NONE` turned it on."

func defaultWorkspaceLevel(objectType string) string {
	if slices.Contains(ownerDeleteObjectTypes, objectType) {
		return ownerDeleteLevel
	}
	return "EDIT"
}

func (r objectPermissionRules) describe() string {
	parts := make([]string, len(r.Rules))
	for i, rule := range r.Rules {
		parts[i] = rule.Grantee + " " + rule.Level
	}
	return strings.Join(parts, ", ")
}

// The rules a create would silently replace: the type's current ones, unless nobody has set
// any or they are already what's planned. planned is nil while it isn't fully known.
func rulesCreateReplaces(objectType string, current objectPermissionRules, planned *objectPermissionRules) (objectPermissionRules, bool) {
	level := func(rule permissionRule) string { return rule.Grantee + "\x00" + rule.Level }
	have := slices.Sorted(func(yield func(string) bool) {
		for _, rule := range current.Rules {
			if !yield(level(rule)) {
				return
			}
		}
	})
	same := func(rules []permissionRule) bool {
		want := make([]string, len(rules))
		for i, rule := range rules {
			want[i] = level(rule)
		}
		slices.Sort(want)
		return slices.Equal(have, want)
	}
	untouched := []permissionRule{{Grantee: workspaceGrantee, Level: defaultWorkspaceLevel(objectType)}}
	if same(untouched) || (planned != nil && same(planned.Rules)) {
		return objectPermissionRules{}, false
	}
	return current, true
}

func (r *objectPermissionsResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Every rule on an object type: the workspace level and every member and group rule. Requires an owner or admin API key and the RBAC entitlement. " +
			"Rules left out of the configuration are removed, including ones set in the app. " +
			"Creating it replaces the type's existing rules, so import the type to adopt them instead. " + resetDescription,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "The object type.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"object_type": schema.StringAttribute{
				Required:      true,
				Description:   "`$account`, `$contact`, `$opportunity`, or the slug of a custom object, such as `lightfield_object_definition.<name>.slug`. Changing it replaces the resource, which resets the old type to its default.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    permissionObjectTypeValidators,
			},
			"workspace": schema.StringAttribute{
				Required:    true,
				Description: workspaceLevelDescription,
				Validators:  []validator.String{stringvalidator.OneOf(append(slices.Clone(permissionLevels), ownerDeleteLevel)...)},
			},
			"members": schema.MapAttribute{
				Required:    true,
				ElementType: types.StringType,
				Description: "Level of each member rule, keyed by `mem_` ID such as `data.lightfield_member.<name>.id`. `{}` for none. " + ruleLevelDescription,
				Validators:  grantMapValidators(permissionMemberID, "must be a member ID starting with "+memberPrefix),
			},
			"groups": schema.MapAttribute{
				Required:    true,
				ElementType: types.StringType,
				Description: "Level of each group rule, keyed by `grp_` ID such as `lightfield_member_group.<name>.id`. `{}` for none. " +
					"Rules for archived groups are kept but grant nothing until the group is restored. " + ruleLevelDescription,
				Validators: grantMapValidators(permissionGroupID, "must be a group ID starting with "+groupPrefix),
			},
		},
	}
}

func (r *objectPermissionsResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var objectType, level types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("object_type"), &objectType)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("workspace"), &level)...)
	if resp.Diagnostics.HasError() || level.ValueString() != ownerDeleteLevel || objectType.IsUnknown() || slices.Contains(ownerDeleteObjectTypes, objectType.ValueString()) {
		return
	}
	resp.Diagnostics.AddAttributeError(path.Root("workspace"), "Invalid workspace level",
		"EDIT_OWNER_DELETE is only a workspace level of $account and $opportunity.")
}

func (r *objectPermissionsResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// attribute by attribute: members and groups can be unknown while planning
	var priorType, priorWorkspace, plannedType, plannedWorkspace types.String
	destroying, creating := req.Plan.Raw.IsNull(), req.State.Raw.IsNull()
	if !creating {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("object_type"), &priorType)...)
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("workspace"), &priorWorkspace)...)
	}
	if !destroying {
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("object_type"), &plannedType)...)
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("workspace"), &plannedWorkspace)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if !creating && (destroying || !plannedType.Equal(priorType)) {
		objectType := priorType.ValueString()
		resp.Diagnostics.AddWarning(fmt.Sprintf("Permissions on %s will be reset to the default", objectType),
			fmt.Sprintf("Every member and group rule on %s is removed and its workspace level set to %s. ", objectType, defaultWorkspaceLevel(objectType))+
				"To stop managing the permissions and keep them as they are, use a `removed` block with `destroy = false` instead, or `terraform state rm`.")
	}
	// A create is a replacement of whatever the type has, and the plan shows only what is added.
	if r.client != nil && !destroying && !plannedType.IsUnknown() && (creating || !plannedType.Equal(priorType)) {
		objectType := plannedType.ValueString()
		var planned *objectPermissionRules
		var model objectPermissionsResourceModel
		// fails while members or groups aren't known yet
		if !req.Plan.Get(ctx, &model).HasError() && !model.Workspace.IsUnknown() {
			rules := model.rules()
			planned = &rules
		}
		// a custom object this run creates has nothing to replace, and answers 404
		if current, err := getObjectPermissions(ctx, r.client, objectType); err == nil {
			if replaced, any := rulesCreateReplaces(objectType, current, planned); any {
				resp.Diagnostics.AddWarning(fmt.Sprintf("%s already has permission rules, which this replaces", objectType),
					fmt.Sprintf("Creating this resource replaces every rule on %s. It has now: %s.\n\n", objectType, replaced.describe())+
						fmt.Sprintf("To adopt those rules instead, import the type before applying, with `terraform import <address> '%s'` or an `import` block; ", objectType)+
						"`terraform query` lists every type's rules.")
			}
		}
	}
	// visibility can't be switched off again, and nothing in the plan shows it being switched on
	if destroying || priorWorkspace.ValueString() == "NONE" {
		return
	}
	consequence := "That needs read visibility to be available to the workspace; otherwise the API refuses NONE. " +
		"It can't be turned off again, so members no rule names will see only record names even if the workspace level is raised later."
	switch {
	case plannedWorkspace.IsUnknown():
		resp.Diagnostics.AddAttributeWarning(path.Root("workspace"), "Workspace may turn read visibility on",
			"The workspace level is only known while applying. If it's NONE, applying turns read visibility on for the object type if it isn't already. "+consequence)
	case plannedWorkspace.ValueString() == "NONE":
		resp.Diagnostics.AddAttributeWarning(path.Root("workspace"), "Workspace NONE may turn read visibility on",
			"Applying this turns read visibility on for the object type if it isn't already. "+consequence)
	}
}

func (r *objectPermissionsResource) setState(ctx context.Context, state *tfsdk.State, identity *tfsdk.ResourceIdentity, objectType types.String, rules objectPermissionRules, diags *diag.Diagnostics) {
	model, err := rules.model(objectType)
	if err != nil {
		diags.AddError("Unexpected object permissions response", err.Error())
		return
	}
	diags.Append(state.Set(ctx, model)...)
	if identity != nil {
		diags.Append(identity.Set(ctx, objectPermissionsIdentity{ObjectType: objectType})...)
	}
}

func (r *objectPermissionsResource) write(ctx context.Context, plan tfsdk.Plan, state *tfsdk.State, identity *tfsdk.ResourceIdentity, diags *diag.Diagnostics) {
	var model objectPermissionsResourceModel
	diags.Append(plan.Get(ctx, &model)...)
	if diags.HasError() {
		return
	}
	rules, err := replaceObjectPermissions(ctx, r.client, model.ObjectType.ValueString(), model.rules())
	if err != nil {
		diags.AddError("Unable to set object permissions", describeAPIError(err).Error())
		return
	}
	r.setState(ctx, state, identity, model.ObjectType, rules, diags)
}

func (r *objectPermissionsResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	r.write(ctx, req.Plan, &resp.State, resp.Identity, &resp.Diagnostics)
}

func (r *objectPermissionsResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	r.write(ctx, req.Plan, &resp.State, resp.Identity, &resp.Diagnostics)
}

func (r *objectPermissionsResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var objectType types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("object_type"), &objectType)...)
	if resp.Diagnostics.HasError() {
		return
	}
	rules, err := getObjectPermissions(ctx, r.client, objectType.ValueString())
	if isNotFound(err) && objectTypeGone(ctx, r.client, objectType.ValueString()) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read object permissions", describeAPIError(err).Error())
		return
	}
	r.setState(ctx, &resp.State, resp.Identity, objectType, rules, &resp.Diagnostics)
}

func (r *objectPermissionsResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var objectType types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("object_type"), &objectType)...)
	if resp.Diagnostics.HasError() {
		return
	}
	defaults := objectPermissionRules{Rules: []permissionRule{{Grantee: workspaceGrantee, Level: defaultWorkspaceLevel(objectType.ValueString())}}}
	_, err := replaceObjectPermissions(ctx, r.client, objectType.ValueString(), defaults)
	if isNotFound(err) && objectTypeGone(ctx, r.client, objectType.ValueString()) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to reset object permissions", describeAPIError(err).Error())
	}
}

// Checked against the API so a bad import fails here with the reason, instead of
// terraform's generic "non-existent remote object".
func (r *objectPermissionsResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	identity := objectPermissionsIdentity{ObjectType: types.StringValue(req.ID)}
	if req.ID == "" {
		if req.Identity == nil || req.Identity.Raw.IsNull() {
			resp.Diagnostics.AddError("Invalid import ID", "Expected an object type, for example `'$account'` or `partner`.")
			return
		}
		resp.Diagnostics.Append(req.Identity.Get(ctx, &identity)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	objectType := identity.ObjectType.ValueString()
	if _, err := objectPermissionsPath(objectType); err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	if _, err := getObjectPermissions(ctx, r.client, objectType); err != nil {
		resp.Diagnostics.AddError("Unable to read object permissions", describeAPIError(err).Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("object_type"), identity.ObjectType)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), identity.ObjectType)...)
	if resp.Identity != nil {
		resp.Diagnostics.Append(resp.Identity.Set(ctx, identity)...)
	}
}
