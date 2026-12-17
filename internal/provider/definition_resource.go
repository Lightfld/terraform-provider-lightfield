package provider

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Shared by the resources kept in an object type's definitions document. Every kind is
// upserted by key through the same endpoint and archived instead of deleted.
type definitionKind struct {
	section string // key of the definitions document this kind lives under
	noun    string
	// the API refuses every write to a built-in ($) definition of this kind
	builtInsReadOnly bool
	// listed under both object types it connects, so "already exists" may mean "declared from the other end"
	twoEnded bool
	// no id or archived state: every listed one is stored, and it is deleted rather than archived
	idless bool
}

var (
	attributeDefinitionKind    = definitionKind{section: "fieldDefinitions", noun: "field"}
	relationshipDefinitionKind = definitionKind{section: "relationshipDefinitions", noun: "relationship", builtInsReadOnly: true, twoEnded: true}
	relationshipGroupKind      = definitionKind{section: "relationshipGroupDefinitions", noun: "relationship group", builtInsReadOnly: true, twoEnded: true}
	validationRuleKind         = definitionKind{section: "validationRules", noun: "validation rule", idless: true}
)

func (k definitionKind) find(definitions map[string]any, key string) (map[string]any, bool) {
	section, _ := definitions[k.section].(map[string]any)
	definition, ok := section[key].(map[string]any)
	return definition, ok
}

// found is false when the definition is missing or archived, which terraform treats as gone
func (k definitionKind) read(ctx context.Context, client *apiClient, objectType, key string) (definition map[string]any, found bool, err error) {
	definitions, err := getDefinitions(ctx, client, objectType)
	if isNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	definition, ok := k.find(definitions, key)
	return definition, ok && definition["archived"] != true, nil
}

func (k definitionKind) write(ctx context.Context, client *apiClient, objectType, key string, changes map[string]any) (map[string]any, error) {
	written, err := postDefinitions(ctx, client, objectType, map[string]any{k.section: map[string]any{key: changes}})
	if err != nil {
		return nil, err
	}
	definition, ok := k.find(written, key)
	if !ok {
		return nil, fmt.Errorf("the API response did not include the %s", k.noun)
	}
	return definition, nil
}

// The endpoint upserts by key, which would silently take over a definition terraform
// didn't create. An archived one is restored; `restorable` can veto that when the
// archived definition can't become what the config describes.
func (k definitionKind) create(ctx context.Context, client *apiClient, objectType, key string, definition map[string]any, restorable func(archived map[string]any) error) (map[string]any, error) {
	if k.builtInsReadOnly && strings.HasPrefix(key, "$") {
		return nil, fmt.Errorf("keys starting with $ belong to built-in %ss, which can't be created or changed. Choose a key without it", k.noun)
	}
	related, _ := definition["objectType"].(string)
	if err := waitForObjectTypes(ctx, client, objectType, related); err != nil {
		return nil, err
	}
	return retryingWhileTaken(ctx, client, func() (map[string]any, error) {
		return k.createOnce(ctx, client, objectType, key, definition, restorable)
	})
}

func (k definitionKind) createOnce(ctx context.Context, client *apiClient, objectType, key string, definition map[string]any, restorable func(archived map[string]any) error) (map[string]any, error) {
	// two blocks naming the same definition would otherwise both pass the existence check before either writes
	client.definitionsCreateLock.Lock()
	defer client.definitionsCreateLock.Unlock()

	definitions, err := getDefinitions(ctx, client, objectType)
	if err != nil {
		return nil, err
	}
	if existing, ok := k.find(definitions, key); ok {
		if existing["archived"] != true {
			if k.twoEnded {
				return nil, keyTakenError{fmt.Errorf("%s already has a %s %q. A %s is listed on both object types it connects: if it is already declared from the other end, remove this block, because two blocks for one %s overwrite each other. %s",
					objectType, k.noun, key, k.noun, k.noun, takenAdvice(fmt.Sprintf("'%s/%s'", objectType, key)))}
			}
			if reason := unmanageableField(key, existing); k.section == attributeDefinitionKind.section && reason != "" {
				return nil, errors.New(reason)
			}
			return nil, keyTakenError{fmt.Errorf("%s already has a %s %q. %s", objectType, k.noun, key, takenAdvice(fmt.Sprintf("'%s/%s'", objectType, key)))}
		}
		if restorable != nil {
			if err := restorable(existing); err != nil {
				return nil, err
			}
		}
	} else if strings.HasPrefix(key, "$") && !k.idless {
		// a built-in is only ever restored; the API would refuse the write anyway (a rule's $ is just a character)
		return nil, fmt.Errorf("%s has no built-in %s %q to turn on", objectType, k.noun, key)
	}
	return k.write(ctx, client, objectType, key, definition)
}

// A key or slug held by an active definition. Terraform destroys a renamed block's old
// address alongside the create of its new one, so the holder is often about to be archived.
type keyTakenError struct{ error }

func takenAdvice(importID string) string {
	return "If a block this configuration renamed still holds it, add a `moved` block from the old address to the new one, or apply again once the old one is destroyed. " +
		"Otherwise import it with `terraform import <address> " + importID + "`"
}

// like retryingTaken, for a conflict found before writing rather than refused by the API
func retryingWhileTaken[T any](ctx context.Context, client *apiClient, create func() (T, error)) (T, error) {
	for attempt := 0; ; attempt++ {
		created, err := create()
		if !errors.As(err, &keyTakenError{}) || attempt == len(conflictWaits) {
			return created, err
		}
		select {
		case <-ctx.Done():
			return created, ctx.Err()
		case <-time.After(conflictWaits[attempt]):
		}
		client.forgetDefinitions()
	}
}

// An archived object type still lets its definitions be archived, so the order terraform destroys them in doesn't matter.
func (k definitionKind) archive(ctx context.Context, client *apiClient, objectType, key string) error {
	_, exists, err := k.read(ctx, client, objectType, key)
	if err != nil || !exists {
		return err
	}
	_, err = k.write(ctx, client, objectType, key, map[string]any{"archived": true})
	return err
}

// A definition written with its object type's slug as a string has no dependency on the
// lightfield_object_definition, so terraform can start creating it before the object's
// create or restore in the same apply has finished. The API refuses it until then.
var objectTypeWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}

func waitForObjectTypes(ctx context.Context, client *apiClient, objectTypes ...string) error {
	for _, objectType := range objectTypes {
		if !customObjectSlug.MatchString(objectType) {
			continue
		}
		for attempt := 0; ; attempt++ {
			definition, err := getObjectDefinition(ctx, client, objectType)
			if err == nil && !definition.Archived {
				break
			}
			if err != nil && !isNotFound(err) {
				return describeAPIError(err)
			}
			if attempt == len(objectTypeWaits) {
				problem := "There is no custom object type %q"
				if err == nil {
					problem = "The custom object type %q is archived"
				}
				return fmt.Errorf(problem+". A lightfield_object_definition with that slug creates or restores it; if this configuration has one, set this from its slug instead of repeating the slug, so terraform creates it first", objectType)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(objectTypeWaits[attempt]):
			}
		}
	}
	return nil
}

func definitionIdentitySchema() identityschema.Schema {
	return identityschema.Schema{
		Attributes: map[string]identityschema.Attribute{
			"object_type": identityschema.StringAttribute{
				RequiredForImport: true,
				Description:       "`$account`, `$contact`, `$opportunity`, or the slug of a custom object.",
			},
			"key": identityschema.StringAttribute{RequiredForImport: true, Description: "Key of the definition on that object type."},
		},
	}
}

// Checked against the API so a bad import fails here with the reason, instead of
// terraform's generic "non-existent remote object" or an error on the first later change.
func (k definitionKind) importState(ctx context.Context, client *apiClient, unmanageable func(key string, definition map[string]any) string, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	var identity definitionIdentity
	if req.ID != "" {
		objectType, key, found := strings.Cut(req.ID, "/")
		if !found || objectType == "" || key == "" {
			resp.Diagnostics.AddError("Invalid import ID", "Expected `<object_type>/<key>`, for example `$account/tier`.")
			return
		}
		identity = definitionIdentity{ObjectType: types.StringValue(objectType), Key: types.StringValue(key)}
	} else if req.Identity == nil || req.Identity.Raw.IsNull() {
		resp.Diagnostics.AddError("Invalid import ID", "Expected `<object_type>/<key>`, for example `$account/tier`.")
		return
	} else {
		resp.Diagnostics.Append(req.Identity.Get(ctx, &identity)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	objectType, key := identity.ObjectType.ValueString(), identity.Key.ValueString()

	definitions, err := getDefinitions(ctx, client, objectType)
	if isNotFound(err) {
		resp.Diagnostics.AddError("Nothing to import", fmt.Sprintf("There is no object type %q.", objectType))
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read definitions", err.Error())
		return
	}
	definition, ok := k.find(definitions, key)
	switch {
	case !ok:
		resp.Diagnostics.AddError("Nothing to import", fmt.Sprintf("%s has no %s %q.", objectType, k.noun, key))
	case definition["archived"] == true:
		resp.Diagnostics.AddError("Nothing to import", fmt.Sprintf(
			"The %s %q on %s is archived. Remove the import block and run `terraform apply`: creating it again restores it.", k.noun, key, objectType))
	case definition["id"] == nil && !k.idless:
		resp.Diagnostics.AddError("Can't be managed", fmt.Sprintf("%q is a built-in %s with nothing stored to change.", key, k.noun))
	default:
		if reason := unmanageable(key, definition); reason != "" {
			resp.Diagnostics.AddError("Can't be managed", reason)
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("object_type"), identity.ObjectType)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("key"), identity.Key)...)
	if resp.Identity != nil {
		resp.Diagnostics.Append(resp.Identity.Set(ctx, identity)...)
	}
}

func builtInIsReadOnly(noun string) func(string, map[string]any) string {
	return func(key string, _ map[string]any) string {
		if strings.HasPrefix(key, "$") {
			return fmt.Sprintf("%q is a built-in %s and can't be changed.", key, noun)
		}
		return ""
	}
}

const maxNameLength = 255

// What the API takes as the key of a new definition. Keys already in state may predate it, and built-ins start with $.
func checkNewKey(diags *diag.Diagnostics, key types.String, k definitionKind) {
	value := key.ValueString()
	switch {
	case key.IsUnknown():
	case strings.HasPrefix(value, "$"):
		detail := fmt.Sprintf("%q would be a new %s, and keys starting with $ belong to built-in ones. Choose a key without the $.", value, k.noun)
		if !k.builtInsReadOnly {
			detail += fmt.Sprintf(" To manage a built-in %s, import it.", k.noun)
		}
		diags.AddAttributeError(path.Root("key"), "Keys starting with $ can't be created", detail)
	case !customObjectSlug.MatchString(value) || len(value) > maxNameLength:
		diags.AddAttributeError(path.Root("key"), "Not a valid key for a new "+k.noun,
			fmt.Sprintf("%q would be a new %s. Use up to %d lowercase letters and digits separated by single hyphens.", value, k.noun, maxNameLength))
	}
}

// the API refuses "" and anything over 255 UTF-16 code units
var labelValidators = []validator.String{noSurroundingSpace{}, utf16Length{min: 1, max: maxNameLength}}

const labelRule = " 1 to 255 characters, where a character outside the Basic Multilingual Plane, such as an emoji, counts as two."

// For properties the API fixes at creation. Destroy-and-recreate can't change them either:
// re-creating a key restores the archived definition, which still has the old value.
func refuseChange(diags *diag.Diagnostics, attribute string, planned, current types.String, noun string) {
	if planned.IsUnknown() || planned.Equal(current) {
		return
	}
	diags.AddAttributeError(path.Root(attribute),
		fmt.Sprintf("%s can't be changed once the %s exists", attribute, noun),
		fmt.Sprintf("The existing %s has it as %s. Set %s to match, or use a different key to create a new %s.", noun, describeString(current), attribute, noun))
}

func describeString(value types.String) string {
	if value.IsNull() {
		return "not set"
	}
	return fmt.Sprintf("%q", value.ValueString())
}

// For the archived definition a create would restore: the API keeps its fixed properties,
// so a config that disagrees can never apply. Says so in terraform's terms, up front.
func restoreMismatch(k definitionKind, objectType, key string, archived map[string]any, fixed map[string][2]any) error {
	var mismatches []string
	for _, attribute := range slices.Sorted(maps.Keys(fixed)) {
		if stored, planned := fixed[attribute][0], fixed[attribute][1]; stored != planned {
			mismatches = append(mismatches, fmt.Sprintf("%s is %s there and %s in this configuration", attribute, describeValue(stored), describeValue(planned)))
		}
	}
	if len(mismatches) == 0 {
		return nil
	}
	return fmt.Errorf("%s has an archived %s %q, and creating it again restores it, but %s. Match the archived %s, or use a different key",
		objectType, k.noun, key, strings.Join(mismatches, "; "), k.noun)
}

func describeValue(value any) string {
	if value == nil {
		return "not set"
	}
	return fmt.Sprintf("%q", value)
}

// Where an object type is addressed (a definition's or pipeline's object_type, an automation
// trigger), a built-in's name without its $ is a custom object's slug: legal, but far more
// often a forgotten $.
func warnBareBuiltIn(at path.Path, value string, diags *diag.Diagnostics) {
	diags.AddAttributeWarning(at, fmt.Sprintf("%q is a custom object here, not the built-in type", value),
		fmt.Sprintf("Without the $, %q means a custom object whose slug is %q. For the built-in type, write %q.", value, value, "$"+value))
}

type bareBuiltInObjectType struct{}

func (bareBuiltInObjectType) Description(context.Context) string {
	return "warns when a built-in object type is written without its $"
}
func (v bareBuiltInObjectType) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (bareBuiltInObjectType) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	value := req.ConfigValue.ValueString()
	if slices.Contains(builtInObjectTypes, "$"+value) {
		warnBareBuiltIn(req.Path, value, &resp.Diagnostics)
	}
}

// Unlike object_type, the other end of a relationship reads these as the built-in: the API
// takes them without the $ and returns them with it, which terraform sees as a changed value.
var objectTypeAliases = []string{"account", "contact", "opportunity", "member"}

type notObjectTypeAlias struct{}

func (notObjectTypeAlias) Description(context.Context) string {
	return "built-in object types start with $"
}
func (v notObjectTypeAlias) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (notObjectTypeAlias) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if value := req.ConfigValue.ValueString(); slices.Contains(objectTypeAliases, value) {
		resp.Diagnostics.AddAttributeError(req.Path, "Built-in object types start with $", fmt.Sprintf("Use %q instead of %q.", "$"+value, value))
	}
}

// JS trim(), which the API uses: unlike strings.TrimSpace it strips a BOM and keeps U+0085
func trimLikeAPI(value string) string {
	return strings.TrimFunc(value, func(r rune) bool {
		return r == '\uFEFF' || (r != '\u0085' && unicode.IsSpace(r))
	})
}

// the API trims these, which terraform sees as a changed value
type noSurroundingSpace struct{}

func (noSurroundingSpace) Description(context.Context) string {
	return "must not start or end with whitespace"
}
func (v noSurroundingSpace) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (noSurroundingSpace) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if value := req.ConfigValue.ValueString(); value != trimLikeAPI(value) {
		resp.Diagnostics.AddAttributeError(req.Path, "Leading or trailing whitespace", "Remove the whitespace around the value; the API would trim or refuse it.")
	}
}
