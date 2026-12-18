package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/Lightfld/lightfield-go/option"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

const fieldAddress = "lightfield_attribute_definition.tier"

func fieldConfig(f *fakeRulesAPI, body string) string {
	return f.config(`
resource "lightfield_attribute_definition" "tier" {
  object_type = "$account"
  key         = "tier"
  value_type  = "TEXT"
` + body + `
}
`)
}

func expectAttrOf(address string) func(string, knownvalue.Check) statecheck.StateCheck {
	return func(name string, value knownvalue.Check) statecheck.StateCheck {
		return statecheck.ExpectKnownValue(address, tfjsonpath.New(name), value)
	}
}

func expectArchived(definitions map[string]map[string]any, key string, archived bool) func(*terraform.State) error {
	return func(*terraform.State) error {
		if got := definitions[key]["archived"]; got != archived {
			return fmt.Errorf("%s archived = %v, want %v", key, got, archived)
		}
		return nil
	}
}

func TestAttributeDefinitionLifecycle(t *testing.T) {
	f := newFakeRulesAPI(t)
	expect := expectAttrOf(fieldAddress)
	created := fieldConfig(f, `  label = "Tier"`)
	updated := fieldConfig(f, `
  label              = "Customer tier"
  description        = "Pricing tier"
  ai_fillable        = "SUGGEST"
  ai_fillable_prompt = "Use the plan on the latest invoice"
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: created,
				ConfigStateChecks: []statecheck.StateCheck{
					expect("id", knownvalue.StringExact("ad_1")),
					expect("value_source", knownvalue.StringExact("MANUAL")),
					expect("ai_fillable", knownvalue.StringExact("OFF")),
					expect("description", knownvalue.Null()),
				},
			},
			{
				Config:           created,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
			{
				Config: updated,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(fieldAddress, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expect("id", knownvalue.StringExact("ad_1")),
					expect("label", knownvalue.StringExact("Customer tier")),
					expect("description", knownvalue.StringExact("Pricing tier")),
					expect("ai_fillable", knownvalue.StringExact("SUGGEST")),
					expect("ai_fillable_prompt", knownvalue.NotNull()),
				},
			},
			{
				ResourceName: fieldAddress, ImportState: true, ImportStateId: "$account/tier",
				ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "key",
			},
			{
				// archived outside terraform: dropped from state, and creating it again restores it
				PreConfig: func() { f.locked(func() { f.fields["tier"]["archived"] = true }) },
				Config:    updated,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(fieldAddress, plancheck.ResourceActionCreate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{expect("id", knownvalue.StringExact("ad_1"))},
			},
			{Config: f.config(""), Check: expectArchived(f.fields, "tier", true)},
		},
	})
}

func TestFieldUniqueness(t *testing.T) {
	f := newFakeRulesAPI(t)
	config := func(settings string) string {
		return f.config(`
resource "lightfield_attribute_definition" "tier" {
  object_type        = "$account"
  key                = "tier"
  label              = "Tier"
  value_type         = "NUMBER"
  type_configuration = { ` + settings + ` }
}
`)
	}
	unique := tfjsonpath.New("type_configuration").AtMapKey("unique")
	enabled := config("unique = true, decimal_places = 0")
	disabled := config("unique = false, decimal_places = 2")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:            enabled,
				ConfigStateChecks: []statecheck.StateCheck{statecheck.ExpectKnownValue(fieldAddress, unique, knownvalue.Bool(true))},
			},
			{
				ResourceName: fieldAddress, ImportState: true, ImportStateId: "$account/tier",
				ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "key",
			},
			{
				Config: config("decimal_places = 2"),
				Check: func(*terraform.State) error {
					field, _ := fieldDefinition(f.lastPost(), "tier")
					settings, _ := field["typeConfiguration"].(map[string]any)
					if _, sent := settings["unique"]; sent {
						return fmt.Errorf("sent omitted unique: %v", settings)
					}
					return nil
				},
				ConfigStateChecks: []statecheck.StateCheck{statecheck.ExpectKnownValue(fieldAddress, unique, knownvalue.Bool(true))},
			},
			{
				Config: disabled,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(fieldAddress, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{statecheck.ExpectKnownValue(fieldAddress, unique, knownvalue.Bool(false))},
			},
			{Config: disabled, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
			{Config: enabled, PlanOnly: true, ExpectError: regexp.MustCompile(`unique = true`)},
		},
	})
}

func TestFieldCannotEnableUniquenessAfterCreation(t *testing.T) {
	f := newFakeRulesAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: fieldConfig(f, `  label = "Tier"`)},
			{Config: fieldConfig(f, `  label = "Tier"
  type_configuration = { unique = true }`), PlanOnly: true, ExpectError: regexp.MustCompile(`unique = true`)},
			{Config: fieldConfig(f, `  label = "Tier"
  type_configuration = { unique = false }`)},
			{
				Config: fieldConfig(f, `  label = "Customer tier"`),
				Check: func(*terraform.State) error {
					field, _ := fieldDefinition(f.lastPost(), "tier")
					if _, sent := field["typeConfiguration"]; sent {
						return fmt.Errorf("label change sent omitted type configuration: %v", field)
					}
					return nil
				},
			},
		},
	})
}

func TestFieldBuiltInUniqueness(t *testing.T) {
	f := newFakeRulesAPI(t)
	f.fields["$domain"] = map[string]any{
		"id": "ad_domain", "archived": false, "label": "Domain", "valueType": "URL", "valueSource": "MANUAL",
		"typeConfiguration": map[string]any{"unique": true},
	}
	config := f.config(`
resource "lightfield_attribute_definition" "tier" {
  object_type = "$account"
  key         = "$domain"
  label       = "Domain"
  value_type  = "URL"
  type_configuration = { unique = false }
}
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config, ResourceName: fieldAddress, ImportState: true, ImportStateId: "$account/$domain", ImportStatePersist: true},
			{Config: config, PlanOnly: true, ExpectError: regexp.MustCompile(`unique = false`)},
		},
	})
}

// puts middleware in front of a fake's handler
func intercept(server *httptest.Server, handle http.HandlerFunc, middleware func(w http.ResponseWriter, r *http.Request, next http.HandlerFunc)) {
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { middleware(w, r, handle) })
}

// as the API answers where validation rules are off: fields without `required`
func withoutRules(f *fakeRulesAPI) {
	f.available = false
	intercept(f.server, f.handle, func(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
		recorder := httptest.NewRecorder()
		next(recorder, r)
		var body map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		fields, _ := body["fieldDefinitions"].(map[string]any)
		for _, field := range fields {
			delete(field.(map[string]any), "required")
		}
		fakeJSON(w, recorder.Code, body)
	})
}

func TestFieldRequiredWithoutValidationRules(t *testing.T) {
	f := newFakeRulesAPI(t)
	withoutRules(f)
	expect := expectAttrOf(fieldAddress)
	sentRequired := func(*terraform.State) error {
		for _, post := range f.posts {
			fields, _ := post["fieldDefinitions"].(map[string]any)
			if _, sent := fields["tier"].(map[string]any)["required"]; sent {
				return fmt.Errorf("sent required: %v", post)
			}
		}
		return nil
	}
	optional := fieldConfig(f, "  label = \"Tier\"\n  required = false")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: optional, Check: sentRequired, ConfigStateChecks: []statecheck.StateCheck{expect("required", knownvalue.Bool(false))}},
			{Config: optional, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
			{Config: f.config("")},
			{Config: fieldConfig(f, `  label = "Tier"`), ConfigStateChecks: []statecheck.StateCheck{expect("required", knownvalue.Bool(false))}},
			// adding it to an existing field would send a `false` the API refuses here
			{Config: optional, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}, Check: sentRequired},
		},
	})
}

func archiveOnNthRead(f *fakeRulesAPI, n int, key string) *int {
	reads := 0
	intercept(f.server, f.handle, func(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/definitions" {
			f.locked(func() {
				if reads++; reads == n {
					f.fields[key]["archived"] = true
				}
			})
		}
		next(w, r)
	})
	return &reads
}

// a renamed block's old address is destroyed alongside the new one's create
func TestFieldCreateWaitsForTakenKey(t *testing.T) {
	for _, c := range []struct {
		name      string
		freedOn   int
		wantError bool
	}{{"freed", 2, false}, {"never freed", 0, true}} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeRulesAPI(t)
			f.fields["tier"] = map[string]any{"id": "ad_held", "archived": false, "label": "Tier", "valueType": "TEXT", "aiFillable": "OFF", "valueSource": "MANUAL", "typeConfiguration": map[string]any{}, "required": false}
			reads := archiveOnNthRead(f, c.freedOn, "tier")
			step := resource.TestStep{Config: fieldConfig(f, `  label = "Tier"`)}
			if c.wantError {
				step.ExpectError = regexp.MustCompile(`terraform\s+import\s+<address>\s+'\$account/tier'`)
			} else {
				step.ConfigStateChecks = []statecheck.StateCheck{expectAttrOf(fieldAddress)("id", knownvalue.StringExact("ad_held"))}
			}
			resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: testProviderFactories, Steps: []resource.TestStep{step}})
			if c.wantError && *reads != len(conflictWaits)+1 {
				t.Fatalf("read the definitions %d times, want %d", *reads, len(conflictWaits)+1)
			}
		})
	}
}

func TestFieldRenamedBlockKeepsField(t *testing.T) {
	f := newFakeRulesAPI(t)
	block := func(name string) string {
		return f.config(`
resource "lightfield_attribute_definition" "` + name + `" {
  object_type = "$account"
  key         = "tier"
  label       = "Tier"
  value_type  = "TEXT"
}
`)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: block("old")},
			{
				Config:            block("renamed"),
				ConfigStateChecks: []statecheck.StateCheck{expectAttrOf("lightfield_attribute_definition.renamed")("id", knownvalue.StringExact("ad_1"))},
				Check:             expectArchived(f.fields, "tier", false),
			},
		},
	})
}

// each case points at the attribute's line in the config, not at the wording
func TestFieldRejectsAtPlan(t *testing.T) {
	f := newFakeRulesAPI(t)
	field := func(key, body string) string {
		return f.config(fmt.Sprintf(`
resource "lightfield_attribute_definition" "f" {
  object_type = "$account"
  key         = %q
  value_type  = "SINGLE_SELECT"
%s
}
`, key, body))
	}
	options := func(list string) string {
		return "  label = \"F\"\n  type_configuration = { options = [" + list + "] }"
	}
	long := strings.Repeat("😀", 128)
	steps := []resource.TestStep{
		// 127 emoji are 254 UTF-16 code units
		{Config: field("f", `  label = "`+strings.Repeat("😀", 127)+`"`), PlanOnly: true, ExpectNonEmptyPlan: true},
		{Config: field("f", options(`{ id = "opt_a_b-1", label = "A" }`)), PlanOnly: true, ExpectNonEmptyPlan: true},
	}
	for _, c := range []struct{ config, line string }{
		{field("f", `  label = "F"
  type_configuration = { unique = false }`), `unique = false`},
		{fieldConfig(f, `  label = "F"
  formula = "1 + 1"
  type_configuration = { unique = true }`), `unique = true`},
		{field("f", `  label = ""`), `label = ""`},
		{field("f", `  label = "`+long+`"`), `label = "😀`},
		{field("Tier", `  label = "F"`), `key\s+= "Tier"`},
		{field("a--b", `  label = "F"`), `key\s+= "a--b"`},
		{field("$tier", `  label = "F"`), `key\s+= "\$tier"`},
		{field(strings.Repeat("k", 256), `  label = "F"`), `key\s+= "kkk`},
		{field("f", options(`{ id = "opt_a", label = "" }`)), `label = ""`},
		{field("f", options(`{ id = "opt_ABC", label = "A" }`)), `opt_ABC`},
		{field("f", options(`{ id = "opt_opt_a", label = "A" }`)), `opt_opt_a`},
		{field("f", options(`{ id = "opt_a_", label = "A" }`)), `opt_a_"`},
		{field("f", options(`{ id = "opt_`+strings.Repeat("a", 252)+`", label = "A" }`)), `opt_aaa`},
		{field("f", options(`{ id = "opt_a", label = "Gold" }, { id = "opt_b", label = "gold" }`)), `"gold"`},
		{f.config(`
resource "lightfield_attribute_definition" "f" {
  object_type        = "$account"
  key                = "f"
  label              = "F"
  value_type         = "NUMBER"
  type_configuration = { decimal_places = 11 }
}
`), `decimal_places = 11`},
		{f.config(`
resource "lightfield_attribute_definition" "f" {
  object_type = "$account"
  key         = "f"
  label       = "F"
  value_type  = "NUMBER"
  formula     = "1 + 1"
  ai_fillable = "ON"
}
`), `ai_fillable = "ON"`},
	} {
		steps = append(steps, resource.TestStep{Config: c.config, PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:.*` + c.line)})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: testProviderFactories, Steps: steps})
}

// IDs the field already has are the API's to judge, whatever their shape
func TestFieldKeepsOptionIDsOfOlderShapes(t *testing.T) {
	f := newFakeRulesAPI(t)
	config := func(id string) string {
		return f.config(`
resource "lightfield_attribute_definition" "f" {
  object_type        = "$account"
  key                = "f"
  label              = "F"
  value_type         = "SINGLE_SELECT"
  type_configuration = { options = [{ id = "` + id + `", label = "A" }] }
}
`)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config("opt_a")},
			{
				PreConfig: func() {
					f.locked(func() {
						f.fields["f"]["typeConfiguration"] = map[string]any{"options": []any{map[string]any{"id": "opt_LEGACY", "label": "A", "color": "GRAY", "description": nil}}}
					})
				},
				RefreshState:       true,
				ExpectNonEmptyPlan: true,
			},
			{Config: config("opt_LEGACY"), PlanOnly: true},
		},
	})
}

func archivedSummaryField(id, label, valueType string) map[string]any {
	return map[string]any{
		"id": id, "archived": true, "archivedAt": "2026-12-01T00:00:00.000Z", "label": label, "description": nil,
		"valueType": valueType, "readOnly": true, "valueSource": "SYSTEM", "aiFillable": "OFF", "aiFillablePrompt": nil,
		"formula": nil, "typeConfiguration": map[string]any{}, "required": false,
	}
}

// Serves the fake's definitions as the custom object `projects`, refusing what the API refuses
// on a built-in summary field: any write but turning it on or off.
func asProjects(t *testing.T, f *fakeRulesAPI) {
	intercept(f.server, f.handle, func(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
		switch r.URL.Path {
		case "/v1/objects/projects/settings":
			fakeJSON(w, http.StatusOK, map[string]any{"id": "objdef_projects", "slug": "projects", "archived": false})
			return
		case "/v1/objects/projects/definitions":
			r.URL.Path = "/v1/accounts/definitions"
		}
		if r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var body struct {
				FieldDefinitions map[string]map[string]any `json:"fieldDefinitions"`
			}
			_ = json.Unmarshal(raw, &body)
			for key, changes := range body.FieldDefinitions {
				var system bool
				f.locked(func() { system = f.fields[key]["valueSource"] == "SYSTEM" })
				if _, archiving := changes["archived"]; system && (len(changes) != 1 || !archiving) {
					t.Errorf("wrote more than archived to %s: %v", key, changes)
					fakeJSON(w, 422, map[string]any{"error": map[string]any{"message": "The request has 1 problem. Nothing was changed.",
						"issues": []any{map[string]any{"path": "fieldDefinitions." + key, "message": "`" + key + "` is a built-in field and cannot be changed."}}}})
					return
				}
			}
		}
		next(w, r)
	})
}

func seedSummaryFields(f *fakeRulesAPI) {
	f.fields["$interactionCount"] = archivedSummaryField("ad_count", "Interactions", "NUMBER")
	f.fields["$interactionCount"]["typeConfiguration"] = map[string]any{"decimalPlaces": 0}
	f.fields["$lastInteractionAt"] = archivedSummaryField("ad_last", "Last interaction", "DATETIME")
	f.fields["$nextInteractionAt"] = archivedSummaryField("ad_next", "Next interaction", "DATETIME")
	f.fields["$nextInteractionAt"]["description"] = "Next scheduled meeting"
}

const projectSummaryFields = `
resource "lightfield_attribute_definition" "interaction_count" {
  object_type = "projects"
  key         = "$interactionCount"
  label       = "Interactions"
  value_type  = "NUMBER"
}

resource "lightfield_attribute_definition" "last_interaction" {
  object_type = "projects"
  key         = "$lastInteractionAt"
  label       = "Last interaction"
  value_type  = "DATETIME"
}

resource "lightfield_attribute_definition" "next_interaction" {
  object_type = "projects"
  key         = "$nextInteractionAt"
  label       = "Next interaction"
  description = "Next scheduled meeting"
  value_type  = "DATETIME"
}
`

func expectSummaryFieldsArchived(f *fakeRulesAPI, archived bool) func(*terraform.State) error {
	return func(state *terraform.State) error {
		for _, key := range []string{"$interactionCount", "$lastInteractionAt", "$nextInteractionAt"} {
			if err := expectArchived(f.fields, key, archived)(state); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestSummaryFieldsTurnOnAndOff(t *testing.T) {
	t.Run("existing object type", func(t *testing.T) { testSummaryFieldsTurnOnAndOff(t, false) })
	t.Run("object type new to the apply", func(t *testing.T) { testSummaryFieldsTurnOnAndOff(t, true) })
}

func testSummaryFieldsTurnOnAndOff(t *testing.T, newObjectType bool) {
	f := newFakeRulesAPI(t)
	asProjects(t, f)
	if newObjectType {
		missingUntilApply(f)
	}
	seedSummaryFields(f)
	last := expectAttrOf("lightfield_attribute_definition.last_interaction")
	count := expectAttrOf("lightfield_attribute_definition.interaction_count")
	config := f.config(projectSummaryFields)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check:  expectSummaryFieldsArchived(f, false),
				ConfigStateChecks: []statecheck.StateCheck{
					last("id", knownvalue.StringExact("ad_last")),
					last("value_source", knownvalue.StringExact("SYSTEM")),
					last("ai_fillable", knownvalue.StringExact("OFF")),
					last("required", knownvalue.Bool(false)),
					count("id", knownvalue.StringExact("ad_count")),
					count("type_configuration", knownvalue.ObjectPartial(map[string]knownvalue.Check{"decimal_places": knownvalue.Int64Exact(0)})),
					expectAttrOf("lightfield_attribute_definition.next_interaction")("description", knownvalue.StringExact("Next scheduled meeting")),
				},
			},
			{
				Config:           config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
			{
				ResourceName: "lightfield_attribute_definition.last_interaction", ImportState: true, ImportStateId: "projects/$lastInteractionAt",
				ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "key",
			},
			{
				// turned off in the app: dropped from state, and the next apply turns it on again
				PreConfig: func() { f.locked(func() { f.fields["$lastInteractionAt"]["archived"] = true }) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("lightfield_attribute_definition.last_interaction", plancheck.ResourceActionCreate),
				}},
				Check:             expectArchived(f.fields, "$lastInteractionAt", false),
				ConfigStateChecks: []statecheck.StateCheck{last("id", knownvalue.StringExact("ad_last"))},
			},
			// destroying archives the fields again
			{Config: f.config(""), Check: expectSummaryFieldsArchived(f, true)},
		},
	})
}

// each case points at the attribute's line in the config
func TestSummaryFieldRejectsAtPlan(t *testing.T) {
	f := newFakeRulesAPI(t)
	field := func(objectType, key, body string) string {
		return f.config(fmt.Sprintf(`
resource "lightfield_attribute_definition" "f" {
  object_type = %q
  key         = %q
  label       = "Last interaction"
%s
}
`, objectType, key, body))
	}
	var steps []resource.TestStep
	for _, c := range []struct{ config, line string }{
		{field("$account", "$lastInteractionAt", `  value_type = "DATETIME"`), `key\s+= "\$lastInteractionAt"`},
		{field("projects", "$lastInteractionAt", `  value_type = "DATE"`), `value_type = "DATE"`},
		{field("projects", "$interactionCount", `  value_type = "TEXT"`), `value_type = "TEXT"`},
		{field("projects", "$lastInteraction", `  value_type = "DATETIME"`), `key\s+= "\$lastInteraction"`},
		{field("projects", "$lastInteractionAt", "  value_type = \"DATETIME\"\n  formula = \"1\""), `formula = "1"`},
	} {
		steps = append(steps, resource.TestStep{Config: c.config, PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:.*` + c.line)})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: testProviderFactories, Steps: steps})
}

// what's stored is never replaced: a definition that isn't there, isn't a summary field or
// differs from the config stops the plan, or, where the object type is new to this apply, the
// apply before anything is written
func TestSummaryFieldRestoreRefusals(t *testing.T) {
	for _, c := range []struct {
		name    string
		stored  map[string]any
		want    string
		atApply bool // a field that is already on may be held by a block this apply removes
	}{
		{"absent", nil, `projects has no SYSTEM field "\$lastInteractionAt" to restore`, false},
		{"not a summary field", map[string]any{"id": "ad_x", "archived": true, "label": "Last interaction", "valueType": "DATETIME", "valueSource": "MANUAL"}, `isn't a restorable SYSTEM field`, false},
		{"no stored definition", map[string]any{"archived": true, "label": "Last interaction", "valueType": "DATETIME", "valueSource": "SYSTEM"}, `isn't a restorable SYSTEM field`, false},
		{"label differs", archivedSummaryField("ad_last", "Latest touch", "DATETIME"), `label\s+is\s+"Latest\s+touch"\s+there\s+and\s+"Last\s+interaction"\s+in\s+this\s+configuration`, false},
		{"description differs", func() map[string]any {
			field := archivedSummaryField("ad_last", "Last interaction", "DATETIME")
			field["description"] = "Most recent meeting or email"
			return field
		}(), `description\s+is\s+"Most\s+recent\s+meeting\s+or\s+email"\s+there\s+and\s+not\s+set`, false},
		{"already on", func() map[string]any {
			field := archivedSummaryField("ad_last", "Last interaction", "DATETIME")
			field["archived"] = false
			return field
		}(), `terraform\s+import\s+<address>\s+'projects/\$lastInteractionAt'`, true},
	} {
		for _, newObjectType := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/new object type %v", c.name, newObjectType), func(t *testing.T) {
				f := newFakeRulesAPI(t)
				asProjects(t, f)
				if newObjectType {
					missingUntilApply(f)
				}
				if c.stored != nil {
					f.fields["$lastInteractionAt"] = c.stored
				}
				resource.UnitTest(t, resource.TestCase{
					ProtoV6ProviderFactories: testProviderFactories,
					Steps: []resource.TestStep{{
						Config: f.config(`
resource "lightfield_attribute_definition" "last_interaction" {
  object_type = "projects"
  key         = "$lastInteractionAt"
  label       = "Last interaction"
  value_type  = "DATETIME"
}
`),
						// a readable object type reports it at plan
						PlanOnly:    !newObjectType && !c.atApply,
						ExpectError: regexp.MustCompile(c.want),
					}},
				})
				if len(f.posts) != 0 {
					t.Fatalf("wrote %v", f.posts)
				}
			})
		}
	}
}

// The object type `projects` reads as missing until the apply waits for it, as one the same
// apply creates does when terraform plans.
func missingUntilApply(f *fakeRulesAPI) {
	next := f.server.Config.Handler
	var created bool
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var exists bool
		f.locked(func() {
			created = created || r.URL.Path == "/v1/objects/projects/settings"
			exists = created
		})
		if !exists && r.URL.Path == "/v1/objects/projects/definitions" {
			fakeError(w, http.StatusNotFound, "not found")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// the stored label and description are Lightfield's; a block naming others is refused, not applied
func TestSummaryFieldLabelChangeRejectedAtPlan(t *testing.T) {
	f := newFakeRulesAPI(t)
	asProjects(t, f)
	seedSummaryFields(f)
	config := f.config(projectSummaryFields)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				Config:      strings.Replace(config, `"Last interaction"`, `"Latest touch"`, 1),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?m)^\s*\d+:\s+label\s+= "Latest touch"`),
			},
			{
				Config:      strings.Replace(config, `  description = "Next scheduled meeting"`+"\n", "", 1),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`description\s+is\s+"Next\s+scheduled\s+meeting"\s+there\s+and\s+not\s+set`),
			},
		},
	})
}

func summaryFieldState(t *testing.T, r *attributeDefinitionResource) tfsdk.State {
	t.Helper()
	ctx := t.Context()
	var schemaResp fwresource.SchemaResponse
	r.Schema(ctx, fwresource.SchemaRequest{}, &schemaResp)
	state := tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil)}
	for name, value := range map[string]string{"object_type": "projects", "key": "$lastInteractionAt", "label": "Last interaction", "value_type": "DATETIME"} {
		if diags := state.SetAttribute(ctx, path.Root(name), value); diags.HasError() {
			t.Fatal(diags)
		}
	}
	return state
}

func TestRequiredSummaryFieldDeletePreservesValidationRules(t *testing.T) {
	f := newFakeRulesAPI(t)
	asProjects(t, f)
	seedSummaryFields(f)
	field := f.fields["$lastInteractionAt"]
	field["archived"], field["required"] = false, true
	r := &attributeDefinitionResource{client: newAPIClient(option.WithBaseURL(f.server.URL), option.WithAPIKey("sk_test"))}
	state := summaryFieldState(t, r)
	if diags := state.SetAttribute(t.Context(), path.Root("required"), true); diags.HasError() {
		t.Fatal(diags)
	}
	var resp fwresource.DeleteResponse
	r.Delete(t.Context(), fwresource.DeleteRequest{State: state}, &resp)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "used in validation rules") {
		t.Fatalf("expected the validation rule conflict, got %v", resp.Diagnostics)
	}
	want := map[string]any{"fieldDefinitions": map[string]any{"$lastInteractionAt": map[string]any{"archived": true}}}
	if len(f.posts) != 1 || !reflect.DeepEqual(f.posts[0], want) {
		t.Fatalf("writes = %v, want only %v", f.posts, want)
	}
}

// Terraform skips an update the final plan shows as no change, and the plan refuses every change
// to a summary field it can see, so no configuration reaches Update; a direct call stands in.
func TestSummaryFieldUpdateRefused(t *testing.T) {
	ctx := t.Context()
	r := &attributeDefinitionResource{}
	state := summaryFieldState(t, r)
	// a nil client panics on any write
	resp := &fwresource.UpdateResponse{State: state}
	r.Update(ctx, fwresource.UpdateRequest{Plan: tfsdk.Plan(state), State: state}, resp)
	if !resp.Diagnostics.HasError() || resp.Diagnostics.Errors()[0].Summary() != "Unable to update field definition" {
		t.Fatalf("got %v, want the update refused", resp.Diagnostics)
	}
}

// `terraform plan -generate-config-out` writes every optional setting as imported
func TestSummaryFieldAdoptedWithGeneratedConfig(t *testing.T) {
	for _, key := range []string{"$interactionCount", "$lastInteractionAt"} {
		t.Run(key, func(t *testing.T) {
			f := newFakeRulesAPI(t)
			asProjects(t, f)
			seedSummaryFields(f)
			f.fields[key]["archived"] = false
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{{
					ResourceName: "lightfield_attribute_definition.f", ImportState: true, ImportStateKind: resource.ImportBlockWithID,
					ImportStateId: "projects/" + key, GenerateConfig: true, ImportStateConfigExact: true,
					Config: f.config(`
import {
  to = lightfield_attribute_definition.f
  id = "projects/` + key + `"
}
`),
				}},
			})
			if len(f.posts) != 0 {
				t.Fatalf("wrote %v", f.posts)
			}
		})
	}
}

// a block kept from generated config (as `terraform query -generate-config-out` writes it) asserts
// what is stored: it turns the field on again and plans nothing after, and a setting that differs
// is refused before anything is written
func TestSummaryFieldGeneratedSettingsAreAssertions(t *testing.T) {
	f := newFakeRulesAPI(t)
	asProjects(t, f)
	seedSummaryFields(f)
	count := expectAttrOf("lightfield_attribute_definition.interaction_count")
	block := func(aiFillable, decimalPlaces string) string {
		return f.config(`
resource "lightfield_attribute_definition" "interaction_count" {
  ai_fillable        = "` + aiFillable + `"
  ai_fillable_prompt = null
  description        = null
  formula            = null
  key                = "$interactionCount"
  label              = "Interactions"
  object_type        = "projects"
  required           = false
  type_configuration = {
    decimal_places = ` + decimalPlaces + `
  }
  value_type = "NUMBER"
}

resource "lightfield_attribute_definition" "last_interaction" {
  ai_fillable        = "OFF"
  ai_fillable_prompt = null
  description        = null
  formula            = null
  key                = "$lastInteractionAt"
  label              = "Last interaction"
  object_type        = "projects"
  required           = false
  type_configuration = {
  }
  value_type = "DATETIME"
}
`)
	}
	config := block("OFF", "0")
	var postsBefore int
	noWrites := func() {
		f.locked(func() { postsBefore = len(f.posts) })
	}
	expectNoWritesSince := func(*terraform.State) error {
		if len(f.posts) != postsBefore {
			return fmt.Errorf("wrote %v", f.posts[postsBefore:])
		}
		return nil
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check:  resource.ComposeTestCheckFunc(expectArchived(f.fields, "$interactionCount", false), expectArchived(f.fields, "$lastInteractionAt", false)),
				ConfigStateChecks: []statecheck.StateCheck{
					count("id", knownvalue.StringExact("ad_count")),
					count("type_configuration", knownvalue.ObjectPartial(map[string]knownvalue.Check{"decimal_places": knownvalue.Int64Exact(0)})),
				},
			},
			{Config: config, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
			{PreConfig: noWrites, Config: block("ON", "0"), PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:\s+ai_fillable\s+= "ON"`)},
			{Config: block("OFF", "2"), PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:\s+decimal_places\s+= 2`)},
			{Config: strings.Replace(config, "required           = false", "required           = true", 1), PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:\s+required\s+= true`)},
			{Config: strings.Replace(config, "ai_fillable_prompt = null", `ai_fillable_prompt = "Count them"`, 1), PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:\s+ai_fillable_prompt = "Count them"`)},
			{Config: strings.Replace(config, "formula            = null", `formula            = "1"`, 1), PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:\s+formula\s+= "1"`)},
			{
				// turned off in the app: restoring checks the settings against the archived field
				PreConfig: func() {
					f.locked(func() { f.fields["$interactionCount"]["archived"] = true; postsBefore = len(f.posts) })
				},
				Config:      block("SUGGEST", "0"),
				ExpectError: regexp.MustCompile(`ai_fillable`),
			},
			{
				Config: config,
				PreConfig: func() {
					if err := expectNoWritesSince(nil); err != nil {
						t.Fatal(err)
					}
				},
				Check: expectArchived(f.fields, "$interactionCount", false),
			},
			{Config: config, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		},
	})
}

// a changed key archives the old field before turning on the new one, so the new one is checked first
func TestSummaryFieldKeyChangeChecksDestinationAtPlan(t *testing.T) {
	for _, c := range []struct {
		name  string
		setUp func(f *fakeRulesAPI)
		want  string
	}{
		{"wrong label", func(*fakeRulesAPI) {}, `(?m)^\s*\d+:\s+label\s+= "Last interaction"`},
		{"absent", func(f *fakeRulesAPI) { delete(f.fields, "$nextInteractionAt") }, `projects has no SYSTEM field "\$nextInteractionAt"`},
		{"not a summary field", func(f *fakeRulesAPI) { f.fields["$nextInteractionAt"]["valueSource"] = "MANUAL" }, `isn't a restorable SYSTEM field`},
		{"already on", func(f *fakeRulesAPI) { f.fields["$nextInteractionAt"]["archived"] = false }, `"\$nextInteractionAt" on projects is already enabled`},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeRulesAPI(t)
			asProjects(t, f)
			seedSummaryFields(f)
			field := func(key string) string {
				return f.config(`
resource "lightfield_attribute_definition" "interaction" {
  object_type = "projects"
  key         = "` + key + `"
  label       = "Last interaction"
  value_type  = "DATETIME"
}
`)
			}
			var posts int
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{
					{Config: field("$lastInteractionAt"), Check: func(*terraform.State) error { posts = len(f.posts); return nil }},
					{
						PreConfig:   func() { f.locked(func() { c.setUp(f) }) },
						Config:      field("$nextInteractionAt"),
						PlanOnly:    true,
						ExpectError: regexp.MustCompile(c.want),
					},
					{
						PreConfig: func() {
							f.locked(func() {
								if f.fields["$lastInteractionAt"]["archived"] != false || len(f.posts) != posts {
									t.Fatalf("$lastInteractionAt archived = %v, writes %v", f.fields["$lastInteractionAt"]["archived"], f.posts[posts:])
								}
							})
						},
						Config:           field("$lastInteractionAt"),
						ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
					},
				},
			})
		})
	}
}

// Destroying an ordinary required field also removes its validation rule.
func TestRequiredFieldReplacementWithActiveSummaryRefusedAtPlan(t *testing.T) {
	f := newFakeRulesAPI(t)
	asProjects(t, f)
	seedSummaryFields(f)
	f.fields["$lastInteractionAt"]["archived"] = false
	field := func(key string, required bool) string {
		return f.config(fmt.Sprintf(`
resource "lightfield_attribute_definition" "interaction" {
  object_type = "projects"
  key         = %q
  label       = "Last interaction"
  required    = %t
  value_type  = "DATETIME"
}
`, key, required))
	}
	original := field("visit", true)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: original},
			{
				Config:      field("$lastInteractionAt", false),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`"\$lastInteractionAt" on projects is already enabled`),
			},
			{
				Config:           original,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
				Check: func(*terraform.State) error {
					if visit := f.fields["visit"]; visit["required"] != true || visit["archived"] != false {
						return fmt.Errorf("original required field changed: %v", visit)
					}
					return nil
				},
			},
		},
	})
}

// A destination that cannot be verified until apply is too late for a replacement.
// Terraform will already have archived the source by then.
func TestSummaryFieldReplacementRequiresKnownDestination(t *testing.T) {
	f := newFakeRulesAPI(t)
	asProjects(t, f)
	seedSummaryFields(f)
	const field = `resource "lightfield_attribute_definition" "interaction" {
  object_type = "projects"
  key         = "$lastInteractionAt"
  label       = "Last interaction"
  value_type  = "DATETIME"
}
`
	const late = `resource "terraform_data" "late" { input = "Wrong label" }
`
	next := strings.Replace(field, "$lastInteractionAt", "$nextInteractionAt", 1)
	next = strings.Replace(next, `"Last interaction"`, "terraform_data.late.output", 1)
	next = strings.Replace(next, "  value_type", "  description = \"Next scheduled meeting\"\n  value_type", 1)
	refuse := func(body string) resource.TestStep {
		return resource.TestStep{Config: f.config(body), PlanOnly: true, ExpectError: regexp.MustCompile("Cannot verify the replacement field")}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: f.config(field)},
			refuse(late + next),
			refuse(strings.Replace(field, `"projects"`, `"missing"`, 1)),
			refuse(late + strings.Replace(field, `"projects"`, "terraform_data.late.output", 1)),
			refuse(late + strings.Replace(field, `"$lastInteractionAt"`, "terraform_data.late.output", 1)),
			// unchanged key: Terraform doesn't tell the provider about `-replace` or `replace_triggered_by`
			refuse(late + strings.Replace(field, `"Last interaction"`, "terraform_data.late.output", 1)),
			{Config: f.config(field), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}, Check: expectArchived(f.fields, "$lastInteractionAt", false)},
		},
	})
}

// an ordinary field's replacement key can still come from another resource
func TestOrdinaryFieldReplacementWithDeferredKey(t *testing.T) {
	for _, objectType := range []string{"$account", "projects"} {
		t.Run(objectType, func(t *testing.T) {
			f := newFakeRulesAPI(t)
			asProjects(t, f)
			field := `resource "lightfield_attribute_definition" "f" {
  object_type = "` + objectType + `"
  key         = "visit"
  label       = "Visit"
  value_type  = "DATETIME"
}
`
			// unknown until terraform_data is created, after the plan
			late := f.config(`resource "terraform_data" "late" { input = "visit-again" }
` + strings.Replace(field, `"visit"`, "terraform_data.late.output", 1))
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{
					{Config: f.config(field)},
					{Config: late, Check: resource.ComposeTestCheckFunc(expectArchived(f.fields, "visit", true), expectArchived(f.fields, "visit-again", false))},
					{Config: late, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
				},
			})
		})
	}
}

// a destination that matches is turned on once the old field is archived
func TestSummaryFieldKeyChange(t *testing.T) {
	f := newFakeRulesAPI(t)
	asProjects(t, f)
	seedSummaryFields(f)
	field := func(key, label, description string) string {
		return f.config(`
resource "lightfield_attribute_definition" "interaction" {
  object_type = "projects"
  key         = "` + key + `"
  label       = "` + label + `"
  description = ` + description + `
  value_type  = "DATETIME"
}
`)
	}
	next := field("$nextInteractionAt", "Next interaction", `"Next scheduled meeting"`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: field("$lastInteractionAt", "Last interaction", "null")},
			{
				Config: next,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("lightfield_attribute_definition.interaction", plancheck.ResourceActionDestroyBeforeCreate),
				}},
				Check:             resource.ComposeTestCheckFunc(expectArchived(f.fields, "$lastInteractionAt", true), expectArchived(f.fields, "$nextInteractionAt", false)),
				ConfigStateChecks: []statecheck.StateCheck{expectAttrOf("lightfield_attribute_definition.interaction")("id", knownvalue.StringExact("ad_next"))},
			},
			{Config: next, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		},
	})
}

// Terraform can archive the source before it tries to restore the destination.
// Verify both changed keys and forced replacements reject an unusable destination.
func TestSummaryFieldReplacementChecksObjectTypeAtPlan(t *testing.T) {
	const field = `resource "terraform_data" "trigger" { input = %q }

resource "lightfield_attribute_definition" "interaction" {
  object_type = "projects"
  key         = %q
  label       = %q
  description = %s
  value_type  = "DATETIME"
  lifecycle { replace_triggered_by = [terraform_data.trigger] }
}
`
	last := func(trigger string) string {
		return fmt.Sprintf(field, trigger, "$lastInteractionAt", "Last interaction", "null")
	}
	next := fmt.Sprintf(field, "a", "$nextInteractionAt", "Next interaction", `"Next scheduled meeting"`)
	for _, c := range []struct {
		name     string
		endpoint string
		respond  func(w http.ResponseWriter)
		want     string
	}{
		{"missing", "/v1/objects/projects/settings", func(w http.ResponseWriter) {
			fakeError(w, http.StatusNotFound, "not found")
		}, `Cannot verify the replacement field`},
		{"archived", "/v1/objects/projects/settings", func(w http.ResponseWriter) {
			fakeJSON(w, http.StatusOK, map[string]any{"id": "objdef_projects", "slug": "projects", "archived": true})
		}, `custom\s+object\s+type\s+"projects"\s+is\s+archived`},
		{"settings unreadable", "/v1/objects/projects/settings", func(w http.ResponseWriter) {
			fakeError(w, http.StatusForbidden, "Missing scope config:read")
		}, `Missing\s+scope\s+config:read`},
		{"restore unauthorized", "/v1/auth/validate", func(w http.ResponseWriter) {
			fakeJSON(w, http.StatusOK, map[string]any{
				"active": true, "subjectType": "workspace", "tokenType": "api_key",
				"scopes": []string{"config:read", "config:create", "config:delete", "custom_objects:read"},
			})
		}, `Cannot verify the replacement field(?s:.*)config:update`},
	} {
		for _, replacement := range []struct{ name, config string }{
			{"changed key", next},
			{"forced", last("b")},
		} {
			t.Run(c.name+"/"+replacement.name, func(t *testing.T) {
				f := newFakeRulesAPI(t)
				asProjects(t, f)
				seedSummaryFields(f)
				var broken bool
				projects := f.server.Config.Handler
				f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var intercept bool
					f.locked(func() { intercept = broken && r.URL.Path == c.endpoint })
					if intercept {
						c.respond(w)
						return
					}
					projects.ServeHTTP(w, r)
				})
				var posts int
				resource.UnitTest(t, resource.TestCase{
					ProtoV6ProviderFactories: testProviderFactories,
					Steps: []resource.TestStep{
						{Config: f.config(last("a"))},
						{
							PreConfig:   func() { f.locked(func() { posts, broken = len(f.posts), true }) },
							Config:      f.config(replacement.config),
							PlanOnly:    true,
							ExpectError: regexp.MustCompile(c.want),
						},
						{
							PreConfig: func() {
								f.locked(func() {
									if f.fields["$lastInteractionAt"]["archived"] != false || len(f.posts) != posts {
										t.Fatalf("$lastInteractionAt archived = %v, writes %v", f.fields["$lastInteractionAt"]["archived"], f.posts[posts:])
									}
									broken = false
								})
							},
							Config:           f.config(last("a")),
							ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
						},
					},
				})
			})
		}
	}
}

// a forced replacement whose settings check out archives the field and turns it on again
func TestSummaryFieldForcedReplacement(t *testing.T) {
	f := newFakeRulesAPI(t)
	asProjects(t, f)
	seedSummaryFields(f)
	field := func(trigger string) string {
		return f.config(`resource "terraform_data" "trigger" { input = "` + trigger + `" }

resource "lightfield_attribute_definition" "interaction" {
  object_type = "projects"
  key         = "$lastInteractionAt"
  label       = "Last interaction"
  value_type  = "DATETIME"
  lifecycle { replace_triggered_by = [terraform_data.trigger] }
}
`)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: field("a")},
			{
				Config: field("b"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("lightfield_attribute_definition.interaction", plancheck.ResourceActionDestroyBeforeCreate),
				}},
				Check:             expectArchived(f.fields, "$lastInteractionAt", false),
				ConfigStateChecks: []statecheck.StateCheck{expectAttrOf("lightfield_attribute_definition.interaction")("id", knownvalue.StringExact("ad_last"))},
			},
		},
	})
}
