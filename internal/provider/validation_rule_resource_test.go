package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// fakeRulesAPI mirrors the validation rule and `required` parts of the $account definitions
// endpoints, plus plain field, relationship and group upserts.
type fakeRulesAPI struct {
	server        *httptest.Server
	mu            sync.Mutex
	available     bool
	fields        map[string]map[string]any
	relationships map[string]map[string]any
	groups        map[string]map[string]any
	rules         map[string]map[string]any
	nextID        int
	posts         []map[string]any
	// rule writes answered with the API's lost-race 409 before one goes through
	conflicts int
	// a deleted rule was already deleted by someone else, as a second resource for it would
	deletedElsewhere bool
}

func newFakeRulesAPI(t *testing.T) *fakeRulesAPI {
	f := &fakeRulesAPI{available: true, fields: map[string]map[string]any{}, relationships: map[string]map[string]any{},
		groups: map[string]map[string]any{}, rules: map[string]map[string]any{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeRulesAPI) config(resources string) string {
	return fmt.Sprintf(`
provider "lightfield" {
  api_key  = "sk_test"
  base_url = %q
}
`, f.server.URL) + resources
}

// an edit made outside terraform
func (f *fakeRulesAPI) locked(run func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run()
}

func (f *fakeRulesAPI) lastPost() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.posts) == 0 {
		return nil
	}
	return f.posts[len(f.posts)-1]
}

// stands in for the API's re-rendering of formula text
func fakeRender(expression string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(expression, ">=", " >= ")), " ")
}

func (f *fakeRulesAPI) definitions(fieldKeys, ruleKeys []string) map[string]any {
	fields := map[string]any{}
	for key, field := range f.fields {
		if fieldKeys == nil || slices.Contains(fieldKeys, key) {
			fields[key] = field
		}
	}
	definitions := map[string]any{
		"objectType":                   "$account",
		"fieldDefinitions":             fields,
		"relationshipDefinitions":      f.relationships,
		"relationshipGroupDefinitions": f.groups,
	}
	if f.available {
		rules := map[string]any{}
		for key, rule := range f.rules {
			if ruleKeys == nil || slices.Contains(ruleKeys, key) {
				rules[key] = rule
			}
		}
		definitions["validationRules"] = rules
	}
	return definitions
}

func (f *fakeRulesAPI) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/auth/validate" {
		fakeJSON(w, 200, map[string]any{"active": true, "scopes": []string{}, "subjectType": "workspace", "tokenType": "api_key"})
		return
	}
	if r.URL.Path != "/v1/accounts/definitions" {
		fakeError(w, 404, "not found")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodGet {
		fakeJSON(w, 200, f.definitions(nil, nil))
		return
	}

	var body struct {
		FieldDefinitions             map[string]map[string]any `json:"fieldDefinitions"`
		RelationshipDefinitions      map[string]map[string]any `json:"relationshipDefinitions"`
		RelationshipGroupDefinitions map[string]map[string]any `json:"relationshipGroupDefinitions"`
		ValidationRules              map[string]*struct {
			Name    string `json:"name"`
			When    string `json:"when"`
			Require []struct {
				ID         *string `json:"id"`
				Expression string  `json:"expression"`
			} `json:"require"`
		} `json:"validationRules"`
	}
	var raw map[string]any
	decoded, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(decoded, &raw)
	_ = json.Unmarshal(decoded, &body)
	f.posts = append(f.posts, raw)

	if len(body.ValidationRules) > 0 && f.conflicts > 0 {
		f.conflicts--
		fakeJSON(w, 409, map[string]any{"error": map[string]any{"type": "conflict", "message": "The request has 1 problem.",
			"issues": []any{map[string]any{"code": "conflict", "path": "validationRules", "message": "The object type's validation rules changed while this request was applied. Send it again."}}}})
		return
	}
	var issues []map[string]any
	for key, rule := range body.ValidationRules {
		if rule == nil && f.deletedElsewhere {
			delete(f.rules, key)
		}
		if rule != nil && strings.Trim(rule.When, "() ") == "true" {
			issues = append(issues, map[string]any{"code": "invalid_value", "path": "validationRules." + key + ".when", "message": "A rule's condition can't be `true`."})
		}
		if !f.available {
			issues = append(issues, map[string]any{"code": "invalid_value", "path": "validationRules." + key, "message": "Validation rules are not available for this object type in this workspace."})
		} else if body.ValidationRules[key] == nil && f.rules[key] == nil {
			issues = append(issues, map[string]any{"code": "not_found", "path": "validationRules." + key, "message": "No validation rule `" + key + "` exists on this object type."})
		}
	}
	for key, changes := range body.FieldDefinitions {
		if field := f.fields[key]; field != nil && field["required"] == true && changes["archived"] == true && changes["required"] != false {
			fakeJSON(w, 409, map[string]any{"error": map[string]any{"type": "conflict", "message": "The request has 1 problem. Nothing was changed.",
				"issues": []any{map[string]any{"code": "conflict", "path": "fieldDefinitions." + key, "message": "This field is used in validation rules “Required fields”."}}}})
			return
		}
	}
	if len(issues) > 0 {
		fakeJSON(w, 422, map[string]any{"error": map[string]any{"type": "unprocessable_content", "message": "The request has problems. Nothing was changed.", "issues": issues}})
		return
	}

	f.upsert(f.fields, body.FieldDefinitions, func(id string) map[string]any {
		return map[string]any{
			"id": "ad_" + id, "archived": false, "archivedAt": nil, "description": nil,
			"aiFillable": "OFF", "aiFillablePrompt": nil, "valueSource": "MANUAL", "formula": nil,
			"typeConfiguration": map[string]any{}, "required": false,
		}
	})
	f.upsert(f.relationships, body.RelationshipDefinitions, func(id string) map[string]any {
		return map[string]any{"id": "rd_" + id, "archived": false, "archivedAt": nil, "description": nil, "inverse": map[string]any{}}
	})
	f.upsert(f.groups, body.RelationshipGroupDefinitions, func(id string) map[string]any {
		return map[string]any{"id": "rg_" + id, "archived": false, "archivedAt": nil, "inverse": map[string]any{}}
	})
	fieldKeys := slices.Collect(maps.Keys(body.FieldDefinitions))
	var ruleKeys []string
	for key, rule := range body.ValidationRules {
		ruleKeys = append(ruleKeys, key)
		if rule == nil {
			delete(f.rules, key)
			continue
		}
		var require []any
		for _, requirement := range rule.Require {
			id := ""
			if requirement.ID != nil {
				id = *requirement.ID
			} else {
				f.nextID++
				id = fmt.Sprintf("req_%d", f.nextID)
			}
			require = append(require, map[string]any{"id": id, "expression": fakeRender(requirement.Expression)})
		}
		f.rules[key] = map[string]any{"name": rule.Name, "when": fakeRender(rule.When), "require": require}
	}
	fakeJSON(w, 200, f.definitions(fieldKeys, ruleKeys))
}

// a written definition changes only what's sent, `inverse` included; written without `archived`, it's restored
func (f *fakeRulesAPI) upsert(stored, written map[string]map[string]any, created func(id string) map[string]any) {
	for key, changes := range written {
		definition := stored[key]
		if definition == nil {
			f.nextID++
			definition = created(strconv.Itoa(f.nextID))
			stored[key] = definition
		}
		if _, sent := changes["archived"]; !sent {
			definition["archived"] = false
		}
		for name, value := range changes {
			if nested, ok := value.(map[string]any); ok && (name == "inverse" || name == "typeConfiguration") {
				maps.Copy(definition[name].(map[string]any), nested)
				continue
			}
			definition[name] = value
		}
	}
}

const ruleAddress = "lightfield_validation_rule.positive"

const minimalRule = `
  name    = "Positive ARR"
  when    = "{attr:arr} != 42"
  require = ["{attr:arr} > 0"]
`

func ruleConfig(f *fakeRulesAPI, body string) string {
	return f.config(`
resource "lightfield_validation_rule" "positive" {
  object_type = "$account"
  key         = "positive"
` + body + `
}
`)
}

func expectRuleAttr(name string, value knownvalue.Check) statecheck.StateCheck {
	return statecheck.ExpectKnownValue(ruleAddress, tfjsonpath.New(name), value)
}

func sentRule(f *fakeRulesAPI) (map[string]any, error) {
	rules, _ := f.lastPost()["validationRules"].(map[string]any)
	if _, ok := rules["positive"]; !ok {
		return nil, fmt.Errorf("last write didn't carry the rule: %v", f.lastPost())
	}
	rule, _ := rules["positive"].(map[string]any)
	return rule, nil
}

func TestValidationRuleLifecycle(t *testing.T) {
	f := newFakeRulesAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: ruleConfig(f, `
  name    = "Positive ARR"
  when    = "{attr:arr} > -1000"
  require = ["{attr:arr}>=0"]
`),
				ConfigStateChecks: []statecheck.StateCheck{
					expectRuleAttr("when", knownvalue.StringExact("{attr:arr} > -1000")),
					// state keeps the formula as written; the API's rendering sits beside it
					expectRuleAttr("require", knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("{attr:arr}>=0")})),
					expectRuleAttr("require_rendered", knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("{attr:arr} >= 0")})),
				},
				Check: func(*terraform.State) error {
					rule, err := sentRule(f)
					if err != nil {
						return err
					}
					want := map[string]any{"name": "Positive ARR", "when": "{attr:arr} > -1000", "require": []any{map[string]any{"expression": "{attr:arr}>=0"}}}
					if !reflect.DeepEqual(rule, want) {
						return fmt.Errorf("create sent %v, want %v", rule, want)
					}
					return nil
				},
			},
			{
				// requirements that stay keep their ID; a new one gets one from the API
				Config: ruleConfig(f, `
  name    = "Sensible ARR"
  when    = "{attr:arr} != 42"
  require = ["{attr:arr}>=0", "{attr:arr} < 100"]
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(ruleAddress, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					rule, err := sentRule(f)
					if err != nil {
						return err
					}
					want := []any{
						map[string]any{"id": "req_1", "expression": "{attr:arr}>=0"},
						map[string]any{"expression": "{attr:arr} < 100"},
					}
					if !reflect.DeepEqual(rule["require"], want) {
						return fmt.Errorf("update sent %v, want %v", rule["require"], want)
					}
					return nil
				},
			},
			{
				// changed in the app: only what really changed shows up, and the apply puts it back
				PreConfig: func() {
					f.locked(func() {
						f.rules["positive"]["name"] = "Edited in app"
						f.rules["positive"]["require"].([]any)[1] = map[string]any{"id": "req_2", "expression": "{attr:arr} < 5"}
					})
				},
				Config: ruleConfig(f, `
  name    = "Sensible ARR"
  when    = "{attr:arr} != 42"
  require = ["{attr:arr}>=0", "{attr:arr} < 100"]
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(ruleAddress, plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue(ruleAddress, tfjsonpath.New("name"), knownvalue.StringExact("Sensible ARR")),
				}},
				Check: func(*terraform.State) error {
					rule, err := sentRule(f)
					if err != nil {
						return err
					}
					if rule["name"] != "Sensible ARR" {
						return fmt.Errorf("drift wasn't reverted: %v", rule)
					}
					// the requirement edited in the app is put back under its ID
					return expectRequirementIDs(rule, "req_1", "req_2")
				},
			},
			{
				// reordered in the app: matched by formula, so both keep their IDs
				PreConfig: func() {
					f.locked(func() {
						require := f.rules["positive"]["require"].([]any)
						require[0], require[1] = require[1], require[0]
					})
				},
				Config: ruleConfig(f, `
  name    = "Sensible ARR"
  when    = "{attr:arr} != 42"
  require = ["{attr:arr}>=0", "{attr:arr} < 100"]
`),
				Check: func(*terraform.State) error {
					rule, err := sentRule(f)
					if err != nil {
						return err
					}
					return expectRequirementIDs(rule, "req_1", "req_2")
				},
			},
			{
				// a respaced formula renders the same, and keeps its ID
				Config: ruleConfig(f, `
  name    = "Sensible ARR"
  when    = "{attr:arr} != 42"
  require = ["{attr:arr}   >=   0", "{attr:arr} < 100"]
`),
				Check: func(*terraform.State) error {
					rule, err := sentRule(f)
					if err != nil {
						return err
					}
					return expectRequirementIDs(rule, "req_1", "req_2")
				},
			},
			{
				ResourceName: ruleAddress, ImportState: true, ImportStateId: "$account/positive",
				ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "key",
				// an import has only the API's rendering to go by
				ImportStateVerifyIgnore: []string{"require"},
			},
			{
				ResourceName: ruleAddress, ImportState: true, ImportStateId: "$account/missing",
				ExpectError: regexp.MustCompile(`Nothing to import`),
			},
			{
				Config: f.config(""),
				Check: func(*terraform.State) error {
					rules, _ := f.lastPost()["validationRules"].(map[string]any)
					if rule, sent := rules["positive"]; !sent || rule != nil {
						return fmt.Errorf("destroy didn't delete the rule: %v", f.lastPost())
					}
					if len(f.rules) != 0 {
						return fmt.Errorf("destroy left %v", f.rules)
					}
					return nil
				},
			},
		},
	})
}

func expectRequirementIDs(rule map[string]any, ids ...string) error {
	var got []any
	for _, requirement := range rule["require"].([]any) {
		got = append(got, requirement.(map[string]any)["id"])
	}
	want := make([]any, len(ids))
	for i, id := range ids {
		want[i] = id
	}
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("sent requirement IDs %v, want %v", got, want)
	}
	return nil
}

func TestValidationRuleTakenKeyPointsToImport(t *testing.T) {
	f := newFakeRulesAPI(t)
	f.rules["positive"] = map[string]any{"name": "From the app", "when": "true", "require": []any{map[string]any{"id": "r", "expression": "true"}}}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config:      ruleConfig(f, minimalRule),
			ExpectError: regexp.MustCompile(`already has a validation rule "positive"(.|\n)*terraform\s+import`),
		}},
	})
}

// dropping the rule from state would only plan a create that the API refuses
func TestValidationRuleReadFailsWhenUnavailable(t *testing.T) {
	f := newFakeRulesAPI(t)
	config := ruleConfig(f, minimalRule)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig:   func() { f.locked(func() { f.available = false }) },
				Config:      config,
				ExpectError: regexp.MustCompile(`validation rules aren't available on \$account`),
			},
			{
				PreConfig: func() { f.locked(func() { f.available = true }) },
				Config:    config,
			},
		},
	})
}

func TestFieldRequired(t *testing.T) {
	f := newFakeRulesAPI(t)
	field := func(label, required string) string {
		return f.config(`
resource "lightfield_attribute_definition" "arr" {
  object_type = "$account"
  key         = "arr"
  label       = "` + label + `"
  value_type  = "NUMBER"
` + required + `
}
`)
	}
	sentRequired := func(want any) func(*terraform.State) error {
		return func(*terraform.State) error {
			fields, _ := f.lastPost()["fieldDefinitions"].(map[string]any)
			arr, _ := fields["arr"].(map[string]any)
			if got, sent := arr["required"]; got != want || (want == nil && sent) {
				return fmt.Errorf("sent required %v, want %v", arr["required"], want)
			}
			return nil
		}
	}
	expectRequired := func(want bool) statecheck.StateCheck {
		return statecheck.ExpectKnownValue("lightfield_attribute_definition.arr", tfjsonpath.New("required"), knownvalue.Bool(want))
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: field("ARR", `  required = true`), Check: sentRequired(true), ConfigStateChecks: []statecheck.StateCheck{expectRequired(true)}},
			// left out keeps what the field has
			{Config: field("Annual ARR", ""), Check: sentRequired(nil), ConfigStateChecks: []statecheck.StateCheck{expectRequired(true)}},
			{Config: field("Annual ARR", `  required = false`), Check: sentRequired(false), ConfigStateChecks: []statecheck.StateCheck{expectRequired(false)}},
			{Config: field("Annual ARR", `  required = true`), Check: sentRequired(true)},
			{
				// the API only archives a required field when the same request makes it optional
				Config: f.config(""),
				Check: func(*terraform.State) error {
					fields, _ := f.lastPost()["fieldDefinitions"].(map[string]any)
					if sent := fields["arr"]; !reflect.DeepEqual(sent, map[string]any{"archived": true, "required": false}) {
						return fmt.Errorf("destroy sent %v", sent)
					}
					if arr := f.fields["arr"]; arr["archived"] != true || arr["required"] != false {
						return fmt.Errorf("destroy left %v", arr)
					}
					return nil
				},
			},
		},
	})
}

func TestRequirementsToSend(t *testing.T) {
	current := []any{
		map[string]any{"id": "a", "expression": "{attr:x} >= 0"},
		map[string]any{"id": "b", "expression": "{attr:x} < 9"},
		map[string]any{"id": "c", "expression": "{attr:x} < 9"},
	}
	got := requirementsToSend(
		[]string{"{attr:x} < 9", "{attr:x}>=0", "{attr:x} < 9", "{attr:x} < 9", "new"},
		[]string{"{attr:x}>=0"}, []string{"{attr:x} >= 0"},
		current,
	)
	want := []map[string]any{
		{"id": "b", "expression": "{attr:x} < 9"},
		// matched through state's rendering of the text as written
		{"id": "a", "expression": "{attr:x}>=0"},
		{"id": "c", "expression": "{attr:x} < 9"},
		// each ID is handed out once
		{"expression": "{attr:x} < 9"},
		{"expression": "new"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// an edited formula takes the ID of the requirement it replaces
func TestRequirementsToSendKeepsEditedIDs(t *testing.T) {
	current := []any{
		map[string]any{"id": "a", "expression": "{attr:x} >= 0"},
		map[string]any{"id": "b", "expression": "{attr:x} < 9"},
	}
	got := requirementsToSend([]string{"{attr:x}  >=  0", "{attr:x} < 9", "new"}, nil, nil, current)
	want := []map[string]any{
		{"id": "a", "expression": "{attr:x}  >=  0"},
		{"id": "b", "expression": "{attr:x} < 9"},
		{"expression": "new"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestValidationRuleRejectsAtPlan(t *testing.T) {
	f := newFakeRulesAPI(t)
	rule := func(key, name, when, require string) string {
		return f.config(fmt.Sprintf(`
resource "lightfield_validation_rule" "positive" {
  object_type = "$account"
  key         = %q
  name        = %q
  when        = %q
  require     = %s
}
`, key, name, when, require))
	}
	ok := `["{attr:arr} > 0"]`
	// lengths count characters as the API does, not bytes
	umlauts := "fzr-" + strings.Repeat("ü", 60)
	steps := []resource.TestStep{
		{Config: rule(umlauts, strings.Repeat("é", 120), "{attr:arr} != 1", ok), PlanOnly: true, ExpectNonEmptyPlan: true},
	}
	for _, c := range []struct{ config, want string }{
		{rule("positive", "Positive", "(true)", ok), "condition can't be `true`"},
		{rule("positive", "Positive", " true ", ok), "condition can't be `true`"},
		{rule(strings.Repeat("k", 65), "Positive", "{attr:arr} != 1", ok), "Must be 1 to 64 characters, got 65"},
		{rule(umlauts+"üü", "Positive", "{attr:arr} != 1", ok), "Must be 1 to 64 characters, got 66"},
		{rule("positive", strings.Repeat("n", 121), "{attr:arr} != 1", ok), "Must be 1 to 120 characters, got 121"},
		{rule("positive", "Positive", "{attr:arr} != 1", `[null]`), "null"},
	} {
		steps = append(steps, resource.TestStep{Config: c.config, PlanOnly: true, ExpectError: regexp.MustCompile(regexp.QuoteMeta(c.want))})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: testProviderFactories, Steps: steps})
}

// another writer saved the object's rules in between; nothing was saved, so it's sent again
func TestValidationRuleRetriesLostRace(t *testing.T) {
	f := newFakeRulesAPI(t)
	f.conflicts = 2
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: ruleConfig(f, minimalRule),
			Check: func(*terraform.State) error {
				if f.conflicts != 0 || f.rules["positive"] == nil {
					return fmt.Errorf("conflicts left %d, rule %v", f.conflicts, f.rules["positive"])
				}
				return nil
			},
		}},
	})
}

func TestValidationRuleDeleteOfDeletedRule(t *testing.T) {
	f := newFakeRulesAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: ruleConfig(f, minimalRule)},
			{
				PreConfig: func() { f.locked(func() { f.deletedElsewhere = true }) },
				Config:    f.config(""),
			},
		},
	})
}

func TestFieldRequiredRejectsAtPlan(t *testing.T) {
	f := newFakeRulesAPI(t)
	field := func(valueType, extra string) string {
		return f.config(`
resource "lightfield_attribute_definition" "f" {
  object_type = "$account"
  key         = "f"
  label       = "F"
  value_type  = "` + valueType + `"
` + extra + `
}
`)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: field("NUMBER", "  formula = \"1 + 1\"\n  required = false"), PlanOnly: true, ExpectError: regexp.MustCompile(`Calculated fields can't be required`)},
			{Config: field("CHECKBOX", "  required = true"), PlanOnly: true, ExpectError: regexp.MustCompile(`Checkbox fields can't be required`)},
			{
				// the API refuses even `false` on a field that can't be required, and a new field is optional anyway
				Config: field("CHECKBOX", "  required = false"),
				Check: func(*terraform.State) error {
					fields, _ := f.lastPost()["fieldDefinitions"].(map[string]any)
					if _, sent := fields["f"].(map[string]any)["required"]; sent {
						return fmt.Errorf("create sent required: %v", fields["f"])
					}
					return nil
				},
			},
		},
	})
}
