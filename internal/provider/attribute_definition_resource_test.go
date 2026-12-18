package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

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
