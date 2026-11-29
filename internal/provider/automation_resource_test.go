package provider

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// fakeAutomationAPI mirrors the automation endpoints, including how responses differ from requests.
type fakeAutomationAPI struct {
	t           *testing.T
	server      *httptest.Server
	mu          sync.Mutex
	automations map[string]map[string]any
	nextID      int
	// keyed by "METHOD path"; the status is returned instead of handling the request
	failures map[string]int
	requests []fakeRequest
}

func newFakeAutomationAPI(t *testing.T) *fakeAutomationAPI {
	api := &fakeAutomationAPI{t: t, automations: map[string]map[string]any{}, failures: map[string]int{}}
	api.server = httptest.NewServer(http.HandlerFunc(api.handle))
	t.Cleanup(api.server.Close)
	return api
}

func (f *fakeAutomationAPI) edit(id string, change func(map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.automations[id])
}

func (f *fakeAutomationAPI) remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.automations, id)
}

func (f *fakeAutomationAPI) fail(method, path string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if status == 0 {
		delete(f.failures, method+" "+path)
		return
	}
	f.failures[method+" "+path] = status
}

// writes since the last call, as "METHOD path"
func (f *fakeAutomationAPI) takeWrites() ([]string, []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var writes []string
	var bodies []map[string]any
	for _, r := range f.requests {
		if r.method != http.MethodGet {
			writes = append(writes, r.method+" "+r.path)
			bodies = append(bodies, r.body)
		}
	}
	f.requests = nil
	return writes, bodies
}

// the directions a non-self relationship's key resolves to, from the trigger's object type
var fakeRelationshipDirections = map[string]string{"$contact": "DESTINATION", "partner": "SOURCE"}

const fakeSelfRelationship = "parent-account"

// like the API: derive or check the direction, refuse ambiguity and repeats
func checkWatches(body map[string]any) string {
	triggers, _ := body["triggers"].([]any)
	for _, raw := range triggers {
		watches, _ := raw.(map[string]any)["watchedRelationships"].([]any)
		seen := map[string]bool{}
		for _, rawWatch := range watches {
			watch := rawWatch.(map[string]any)
			key, _ := watch["key"].(string)
			direction, _ := watch["direction"].(string)
			derived, known := fakeRelationshipDirections[key]
			switch {
			case key == fakeSelfRelationship && direction == "":
				return fmt.Sprintf("Relationship '%s' is ambiguous for 'account'; specify direction 'SOURCE' or 'DESTINATION'.", key)
			case key == fakeSelfRelationship:
			case !known:
				return fmt.Sprintf("Relationship '%s' is not supported for automation triggers on 'account' in this workspace.", key)
			case direction != "" && direction != derived:
				return fmt.Sprintf("Direction '%s' for relationship '%s' does not apply to 'account'.", direction, key)
			default:
				direction = derived
			}
			if seen[key+direction] {
				return fmt.Sprintf("Relationship '%s' is watched more than once in the same direction.", key)
			}
			seen[key+direction] = true
			watch["direction"] = direction
		}
	}
	return ""
}

func (f *fakeAutomationAPI) normalizeTriggers(id string, triggers []any) []any {
	for _, raw := range triggers {
		trigger := raw.(map[string]any)
		switch trigger["type"] {
		case "WEBHOOK":
			trigger["url"] = "https://api.example.test/webhooks/" + id
		case "RECORD_UPDATED":
			// the API lists built-in fields before custom ones
			fields, _ := trigger["watchedFields"].([]any)
			slices.SortFunc(fields, func(a, b any) int {
				return strings.Compare(fmt.Sprint(b), fmt.Sprint(a))
			})
			if fields == nil {
				fields = []any{}
			}
			trigger["watchedFields"] = fields
		}
	}
	return triggers
}

func normalizeSteps(steps []any) []any {
	for i, raw := range steps {
		step := raw.(map[string]any)
		step["id"] = fmt.Sprintf("step_%d", i)
		if step["type"] != "SLEEP" && step["permissions"] == nil {
			step["permissions"] = []any{}
		}
	}
	return steps
}

func (f *fakeAutomationAPI) apply(automation, body map[string]any) {
	for _, field := range []string{"name", "description", "model", "runAs"} {
		if value, ok := body[field]; ok {
			automation[field] = value
		}
	}
	if triggers, ok := body["triggers"].([]any); ok {
		automation["triggers"] = f.normalizeTriggers(automation["id"].(string), triggers)
	}
	if steps, ok := body["steps"].([]any); ok {
		automation["steps"] = normalizeSteps(steps)
	}
}

func (f *fakeAutomationAPI) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/auth/validate" {
		fakeJSON(w, 200, map[string]any{"active": true, "scopes": []string{}, "subjectType": "workspace", "tokenType": "api_key"})
		return
	}
	var body map[string]any
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fakeError(w, 400, err.Error())
			return
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, fakeRequest{r.Method, r.URL.Path, body})
	if status, ok := f.failures[r.Method+" "+r.URL.Path]; ok {
		fakeError(w, status, fmt.Sprintf("injected %d", status))
		return
	}
	if model, ok := body["model"].(string); ok && model != "auto" && model != "auto_high" {
		fakeError(w, 422, "This workspace can't choose automation models; omit `model` or send `auto`")
		return
	}
	if problem := checkWatches(body); problem != "" {
		fakeError(w, 422, problem)
		return
	}

	if r.Method == http.MethodGet && r.URL.Path == "/v1/automations" {
		previews := []any{}
		for _, id := range slices.Sorted(maps.Keys(f.automations)) {
			previews = append(previews, map[string]any{"id": id, "name": f.automations[id]["name"], "status": f.automations[id]["status"]})
		}
		fakeJSON(w, 200, map[string]any{"object": "list", "data": fakePage(r, previews), "totalCount": len(previews)})
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/v1/automations" {
		f.nextID++
		id := fmt.Sprintf("aut_%d", f.nextID)
		automation := map[string]any{
			"id": id, "objectType": "automation", "status": "ACTIVE",
			"model": "auto", "runAs": map[string]any{"type": "WORKSPACE"},
			"createdAt": "2026-11-17T00:00:00.000Z", "updatedAt": "2026-11-17T00:00:00.000Z",
			"lastRunAt": nil, "lastFailureAt": nil,
		}
		f.apply(automation, body)
		f.automations[id] = automation
		fakeJSON(w, 200, automation)
		return
	}

	id, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/automations/"), "/")
	automation, ok := f.automations[id]
	if !ok {
		fakeError(w, 404, fmt.Sprintf("No automation found with ID '%s'.", id))
		return
	}
	switch {
	case r.Method == http.MethodGet && action == "":
		fakeJSON(w, 200, automation)
	case r.Method == http.MethodPost && action == "":
		f.apply(automation, body)
		fakeJSON(w, 200, automation)
	case r.Method == http.MethodPost && action == "pause":
		automation["status"] = "PAUSED"
		fakeJSON(w, 200, automation)
	case r.Method == http.MethodPost && action == "resume":
		automation["status"] = "ACTIVE"
		fakeJSON(w, 200, automation)
	case r.Method == http.MethodDelete && action == "":
		delete(f.automations, id)
		fakeJSON(w, 200, map[string]any{"id": id, "objectType": "automation", "deleted": true})
	default:
		fakeError(w, 404, "No API route found")
	}
}

func (f *fakeAutomationAPI) config(body string) string {
	return fmt.Sprintf(`
provider "lightfield" {
  api_key  = "sk_test"
  base_url = %q
}

resource "lightfield_automation" "digest" {
%s
}
`, f.server.URL, body)
}

const automationAddress = "lightfield_automation.digest"

func expectAutomationAttr(attributePath tfjsonpath.Path, value knownvalue.Check) statecheck.StateCheck {
	return statecheck.ExpectKnownValue(automationAddress, attributePath, value)
}

func automationBody(extra string) string {
	return `
  name        = "Daily digest"
  description = "Summarizes new accounts"
  triggers    = [{ type = "MANUAL" }]
  steps       = [{ type = "AGENT", name = "Summarize", prompt = "Summarize new accounts" }]
` + extra
}

func expectWrites(f *fakeAutomationAPI, want ...string) func(*terraform.State) error {
	return func(*terraform.State) error {
		got, _ := f.takeWrites()
		if !slices.Equal(got, want) {
			return fmt.Errorf("writes = %q, want %q", got, want)
		}
		return nil
	}
}

func TestAutomationLifecycle(t *testing.T) {
	f := newFakeAutomationAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(automationBody("")),
				ConfigStateChecks: []statecheck.StateCheck{
					expectAutomationAttr(tfjsonpath.New("id"), knownvalue.StringExact("aut_1")),
					expectAutomationAttr(tfjsonpath.New("model"), knownvalue.StringExact("auto")),
					expectAutomationAttr(tfjsonpath.New("run_as").AtMapKey("type"), knownvalue.StringExact("WORKSPACE")),
					expectAutomationAttr(tfjsonpath.New("paused"), knownvalue.Bool(false)),
					expectAutomationAttr(tfjsonpath.New("webhook_url"), knownvalue.Null()),
					expectAutomationAttr(tfjsonpath.New("steps").AtSliceIndex(0).AtMapKey("permissions"), knownvalue.Null()),
				},
				Check: expectWrites(f, "POST /v1/automations"),
			},
			{
				// only the changed field is sent
				Config: f.config(strings.Replace(automationBody(""), "Daily digest", "Morning digest", 1)),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(automationAddress, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					writes, bodies := f.takeWrites()
					if !slices.Equal(writes, []string{"POST /v1/automations/aut_1"}) {
						return fmt.Errorf("writes = %q", writes)
					}
					if len(bodies[0]) != 1 || bodies[0]["name"] != "Morning digest" {
						return fmt.Errorf("update body = %v, want only name", bodies[0])
					}
					return nil
				},
			},
			{
				ResourceName:      automationAddress,
				ImportState:       true,
				ImportStateId:     "aut_1",
				ImportStateVerify: true,
			},
		},
	})
}

func TestAutomationEveryVariantRoundTrips(t *testing.T) {
	f := newFakeAutomationAPI(t)
	config := f.config(`
  name        = "Everything"
  description = "Every trigger, step and permission type"
  model       = "auto_high"
  run_as      = { type = "MEMBER", member_id = "mem_1" }
  triggers = [
    { type = "MANUAL" },
    { type = "WEBHOOK" },
    { type = "SCHEDULED", cron = "0 9 * * 1-5", timezone = "America/New_York" },
    { type = "RECORD_CREATED", object_type = "$contact" },
    { type = "RECORD_UPDATED", object_type = "$account", watched_fields = ["$name", "tier"] },
    { type = "RECORD_UPDATED", object_type = "partner" },
    { type = "SEQUENCE_REPLY" },
  ]
  steps = [
    {
      type   = "AGENT"
      name   = "Research"
      prompt = "Research the account"
      permissions = [
        { type = "TOOL", name = "web_search", reason = "Look things up" },
        { type = "MCP", connector = "linear", tools = ["createIssue", "listIssues"], reason = "File follow-ups" },
        { type = "API", scopes = ["accounts:read"], reason = "Read accounts" },
      ]
    },
    {
      type        = "CODE"
      name        = "Post"
      command     = "curl -X POST https://hooks.example.com"
      description = "Posts the summary"
      permissions = [
        { type = "NETWORK", domain = "hooks.example.com", method = "POST", headers = { Authorization = "Bearer x" }, reason = "Post it" },
      ]
    },
    { type = "SLEEP", name = "Settle", duration = 2, unit = "HOUR" },
  ]
`)
	headers := tfjsonpath.New("steps").AtSliceIndex(1).AtMapKey("permissions").AtSliceIndex(0).AtMapKey("headers")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					expectAutomationAttr(tfjsonpath.New("webhook_url"), knownvalue.StringExact("https://api.example.test/webhooks/aut_1")),
					expectAutomationAttr(tfjsonpath.New("run_as").AtMapKey("member_id"), knownvalue.StringExact("mem_1")),
					expectAutomationAttr(headers, knownvalue.MapExact(map[string]knownvalue.Check{"Authorization": knownvalue.StringExact("Bearer x")})),
				},
			},
			{
				// reordered watched_fields, step ids and [] for omitted lists don't show as changes
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				Config: strings.Replace(config, "Bearer x", "Bearer y", 1),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(automationAddress, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expectAutomationAttr(headers, knownvalue.MapExact(map[string]knownvalue.Check{"Authorization": knownvalue.StringExact("Bearer y")})),
				},
			},
			{
				// adopting with -generate-config-out has to keep headers, so the plan only imports
				ResourceName:    automationAddress,
				ImportState:     true,
				ImportStateKind: resource.ImportBlockWithID,
				ImportStateId:   "aut_1",
				GenerateConfig:  true,
			},
		},
	})
}

func TestAutomationPausedFollowsTheEndpoints(t *testing.T) {
	f := newFakeAutomationAPI(t)
	renamed := strings.Replace(automationBody(""), "Daily digest", "Renamed", 1)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(automationBody("paused = true")),
				ConfigStateChecks: []statecheck.StateCheck{
					expectAutomationAttr(tfjsonpath.New("paused"), knownvalue.Bool(true)),
				},
				Check: expectWrites(f, "POST /v1/automations", "POST /v1/automations/aut_1/pause"),
			},
			{
				// resumes only once the new version is live
				Config: f.config(renamed + "paused = false"),
				Check:  expectWrites(f, "POST /v1/automations/aut_1", "POST /v1/automations/aut_1/resume"),
			},
			{
				// pauses before the new version goes live
				Config: f.config(automationBody("paused = true")),
				Check:  expectWrites(f, "POST /v1/automations/aut_1/pause", "POST /v1/automations/aut_1"),
			},
			{
				// unset means unpaused
				Config: f.config(automationBody("")),
				ConfigStateChecks: []statecheck.StateCheck{
					expectAutomationAttr(tfjsonpath.New("paused"), knownvalue.Bool(false)),
				},
				Check: expectWrites(f, "POST /v1/automations/aut_1/resume"),
			},
		},
	})
}

func TestAutomationCreatedButNotPaused(t *testing.T) {
	f := newFakeAutomationAPI(t)
	f.fail(http.MethodPost, "/v1/automations/aut_1/pause", http.StatusForbidden)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      f.config(automationBody("paused = true")),
				ExpectError: regexp.MustCompile(`Automation created but not paused`),
			},
			{
				// tainted, so the retry swaps it for a paused one
				PreConfig: func() { f.fail(http.MethodPost, "/v1/automations/aut_1/pause", 0); f.takeWrites() },
				Config:    f.config(automationBody("paused = true")),
				ConfigStateChecks: []statecheck.StateCheck{
					expectAutomationAttr(tfjsonpath.New("paused"), knownvalue.Bool(true)),
				},
				Check: expectWrites(f, "DELETE /v1/automations/aut_1", "POST /v1/automations", "POST /v1/automations/aut_2/pause"),
			},
		},
	})
}

func TestAutomationRefreshDetectsDrift(t *testing.T) {
	f := newFakeAutomationAPI(t)
	config := f.config(automationBody(""))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					f.takeWrites()
					f.edit("aut_1", func(a map[string]any) { a["status"] = "PAUSED" })
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(automationAddress, plancheck.ResourceActionUpdate),
				}},
				Check: expectWrites(f, "POST /v1/automations/aut_1/resume"),
			},
			{
				// deleted in the app
				PreConfig: func() { f.remove("aut_1") },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(automationAddress, plancheck.ResourceActionCreate),
				}},
			},
		},
	})
}

func TestAutomationWebhookURLStaysKnownAcrossUpdates(t *testing.T) {
	f := newFakeAutomationAPI(t)
	withWebhook := func(name string) string {
		return f.config(strings.Replace(strings.Replace(automationBody(""), `type = "MANUAL"`, `type = "WEBHOOK"`, 1), "Daily digest", name, 1))
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: withWebhook("Daily digest")},
			{
				Config: withWebhook("Renamed"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectKnownValue(automationAddress, tfjsonpath.New("webhook_url"), knownvalue.StringExact("https://api.example.test/webhooks/aut_1")),
				}},
			},
			{
				Config: f.config(automationBody("")),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectKnownValue(automationAddress, tfjsonpath.New("webhook_url"), knownvalue.Null()),
				}},
			},
		},
	})
}

func TestAutomationWebhookURLWithTriggerTypeKnownOnlyAtApply(t *testing.T) {
	f := newFakeAutomationAPI(t)
	withKind := func(kind string) string {
		body := strings.Replace(automationBody(""), `type = "MANUAL"`, `type = terraform_data.kind.output`, 1)
		return f.config(body) + fmt.Sprintf("\nresource \"terraform_data\" \"kind\" {\n  input = %q\n}\n", kind)
	}
	webhookURL := func(want knownvalue.Check) []statecheck.StateCheck {
		return []statecheck.StateCheck{statecheck.ExpectKnownValue(automationAddress, tfjsonpath.New("webhook_url"), want)}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: withKind("WEBHOOK"), ConfigStateChecks: webhookURL(knownvalue.StringExact("https://api.example.test/webhooks/aut_1"))},
			{Config: withKind("MANUAL"), ConfigStateChecks: webhookURL(knownvalue.Null())},
			{Config: withKind("WEBHOOK"), ConfigStateChecks: webhookURL(knownvalue.NotNull())},
		},
	})
}

func TestAutomationSurfacesModelRefusal(t *testing.T) {
	f := newFakeAutomationAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config:      f.config(automationBody(`model = "opus"`)),
			ExpectError: regexp.MustCompile(`(?s)422.*omit .model. or send .auto.`),
		}},
	})
}

func TestAutomationRejectsConfigTheAPIWouldRefuseOrRewrite(t *testing.T) {
	f := newFakeAutomationAPI(t)
	agentStep := `[{ type = "AGENT", name = "a", prompt = "p" }]`
	for name, tc := range map[string]struct{ triggers, steps, extra, want string }{
		"schedule without cron": {`[{ type = "SCHEDULED", timezone = "UTC" }]`, agentStep, "", `cron is required`},
		"field of another type": {`[{ type = "MANUAL", object_type = "$account" }]`, agentStep, "", `object_type doesn't apply`},
		"attribute id":          {`[{ type = "RECORD_UPDATED", object_type = "$account", watched_fields = ["ad_123"] }]`, agentStep, "", `field key`},
		"empty watched_fields":  {`[{ type = "RECORD_UPDATED", object_type = "$account", watched_fields = [] }]`, agentStep, "", `watched_fields`},
		"no triggers":           {`[]`, agentStep, "", `triggers`},
		"prompt on wait":        {`[{ type = "MANUAL" }]`, `[{ type = "SLEEP", name = "w", duration = 1, unit = "DAY", prompt = "p" }]`, "", `prompt doesn't apply`},
		"tool on code step": {`[{ type = "MANUAL" }]`,
			`[{ type = "CODE", name = "c", command = "ls", permissions = [{ type = "TOOL", name = "x", reason = "r" }] }]`, "", `CODE steps take only`},
		"empty permissions": {`[{ type = "MANUAL" }]`, `[{ type = "AGENT", name = "a", prompt = "p", permissions = [] }]`, "", `permissions`},
		"member without id": {`[{ type = "MANUAL" }]`, agentStep, `run_as = { type = "MEMBER" }`, `member_id is required`},
	} {
		t.Run(name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{{
					Config: f.config(fmt.Sprintf(`
  name        = "x"
  description = "x"
  triggers    = %s
  steps       = %s
  %s
`, tc.triggers, tc.steps, tc.extra)),
					ExpectError: regexp.MustCompile(tc.want),
				}},
			})
		})
	}
}

func watchingConfig(f *fakeAutomationAPI, name, watches string) string {
	return f.config(fmt.Sprintf(`
  name        = %q
  description = "Watches relationships"
  triggers = [{
    type                  = "RECORD_UPDATED"
    object_type           = "$account"
    watched_relationships = %s
  }]
  steps = [{ type = "AGENT", name = "Summarize", prompt = "Summarize the change" }]
`, name, watches))
}

func TestAutomationRelationshipWatches(t *testing.T) {
	f := newFakeAutomationAPI(t)
	watches := `[
      { key = "$contact" },
      { key = "parent-account", direction = "SOURCE" },
      { key = "parent-account", direction = "DESTINATION" },
    ]`
	watchesAt := tfjsonpath.New("triggers").AtSliceIndex(0).AtMapKey("watched_relationships")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: watchingConfig(f, "Daily digest", watches),
				ConfigStateChecks: []statecheck.StateCheck{
					// the API fills in the direction it derived
					expectAutomationAttr(watchesAt, knownvalue.SetExact([]knownvalue.Check{
						knownvalue.ObjectExact(map[string]knownvalue.Check{"key": knownvalue.StringExact("$contact"), "direction": knownvalue.StringExact("DESTINATION")}),
						knownvalue.ObjectExact(map[string]knownvalue.Check{"key": knownvalue.StringExact("parent-account"), "direction": knownvalue.StringExact("SOURCE")}),
						knownvalue.ObjectExact(map[string]knownvalue.Check{"key": knownvalue.StringExact("parent-account"), "direction": knownvalue.StringExact("DESTINATION")}),
					})),
				},
			},
			{
				Config: watchingConfig(f, "Daily digest", watches),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// terraform keeps the derived direction from state, so the triggers aren't sent again
				PreConfig: func() { f.takeWrites() },
				Config:    watchingConfig(f, "Renamed", watches),
				Check: func(*terraform.State) error {
					_, bodies := f.takeWrites()
					if len(bodies) != 1 || len(bodies[0]) != 1 || bodies[0]["name"] != "Renamed" {
						return fmt.Errorf("update bodies = %v, want only name", bodies)
					}
					return nil
				},
			},
			{
				// spelling out the derived direction is the same watch
				Config: watchingConfig(f, "Renamed", strings.Replace(watches, `{ key = "$contact" }`, `{ key = "$contact", direction = "DESTINATION" }`, 1)),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				ResourceName:      automationAddress,
				ImportState:       true,
				ImportStateId:     "aut_1",
				ImportStateVerify: true,
			},
		},
	})
}

func TestAutomationRelationshipWatchAddedInTheApp(t *testing.T) {
	f := newFakeAutomationAPI(t)
	config := watchingConfig(f, "Daily digest", `[{ key = "$contact" }]`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					f.edit("aut_1", func(a map[string]any) {
						trigger := a["triggers"].([]any)[0].(map[string]any)
						trigger["watchedRelationships"] = append(trigger["watchedRelationships"].([]any),
							map[string]any{"key": "partner", "direction": "SOURCE"})
					})
					f.takeWrites()
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(automationAddress, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					_, bodies := f.takeWrites()
					triggers, _ := bodies[0]["triggers"].([]any)
					if len(triggers) != 1 || len(triggers[0].(map[string]any)["watchedRelationships"].([]any)) != 1 {
						return fmt.Errorf("the watch added in the app wasn't removed: %v", bodies)
					}
					return nil
				},
			},
		},
	})
}

func TestAutomationRelationshipWatchErrors(t *testing.T) {
	f := newFakeAutomationAPI(t)
	for name, tc := range map[string]struct{ watches, want string }{
		"ambiguous":     {`[{ key = "parent-account" }]`, `(?s)422.*ambiguous`},
		"contradictory": {`[{ key = "$contact", direction = "SOURCE" }]`, `(?s)422.*does not apply`},
		"unknown key":   {`[{ key = "nope" }]`, `(?s)422.*not supported`},
		"empty":         {`[]`, `watched_relationships`},
		"bad direction": {`[{ key = "$contact", direction = "UP" }]`, `direction`},
	} {
		t.Run(name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{{
					Config:      watchingConfig(f, "x", tc.watches),
					ExpectError: regexp.MustCompile(tc.want),
				}},
			})
		})
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config:      f.config(strings.Replace(automationBody(""), `{ type = "MANUAL" }`, `{ type = "MANUAL", watched_relationships = [{ key = "$contact" }] }`, 1)),
			ExpectError: regexp.MustCompile(`watched_relationships doesn't apply`),
		}},
	})
}

func TestAutomationDescriptionAndReasonAreOptional(t *testing.T) {
	f := newFakeAutomationAPI(t)
	body := func(description, reason string) string {
		return description + `
  name     = "Daily digest"
  triggers = [{ type = "MANUAL" }]
  steps = [{
    type        = "AGENT"
    name        = "Summarize"
    prompt      = "Summarize new accounts"
    permissions = [{ type = "API", scopes = ["accounts:read"]` + reason + ` }]
  }]
`
	}
	reasonPath := tfjsonpath.New("steps").AtSliceIndex(0).AtMapKey("permissions").AtSliceIndex(0).AtMapKey("reason")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(body("", "")),
				ConfigStateChecks: []statecheck.StateCheck{
					expectAutomationAttr(tfjsonpath.New("description"), knownvalue.Null()),
					expectAutomationAttr(reasonPath, knownvalue.Null()),
				},
				Check: func(*terraform.State) error {
					_, bodies := f.takeWrites()
					if _, sent := bodies[0]["description"]; sent {
						return fmt.Errorf("unset description was sent: %v", bodies[0])
					}
					return nil
				},
			},
			{
				Config: f.config(body(`description = "Summarizes new accounts"`, `, reason = "Read accounts"`)),
				ConfigStateChecks: []statecheck.StateCheck{
					expectAutomationAttr(tfjsonpath.New("description"), knownvalue.StringExact("Summarizes new accounts")),
					expectAutomationAttr(reasonPath, knownvalue.StringExact("Read accounts")),
				},
			},
			{
				Config: f.config(body(`description = "Summarizes new accounts"`, "")),
				ConfigStateChecks: []statecheck.StateCheck{
					expectAutomationAttr(reasonPath, knownvalue.Null()),
				},
			},
		},
	})
}

func TestAutomationRejectsBlankDescriptionAndReason(t *testing.T) {
	f := newFakeAutomationAPI(t)
	for _, blank := range []string{`""`, `"   "`} {
		for _, body := range []string{
			`
  name        = "Daily digest"
  description = ` + blank + `
  triggers    = [{ type = "MANUAL" }]
  steps       = [{ type = "AGENT", name = "Summarize", prompt = "Summarize" }]
`,
			`
  name     = "Daily digest"
  triggers = [{ type = "MANUAL" }]
  steps = [{
    type        = "AGENT"
    name        = "Summarize"
    prompt      = "Summarize"
    permissions = [{ type = "API", scopes = ["accounts:read"], reason = ` + blank + ` }]
  }]
`,
		} {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps:                    []resource.TestStep{{Config: f.config(body), ExpectError: regexp.MustCompile(`Blank value`)}},
			})
		}
	}
}

// values the API would accept and then return in another form, or refuse with its whole schema
func TestAutomationRejectsNonCanonicalValuesAtPlan(t *testing.T) {
	f := newFakeAutomationAPI(t)
	wait := `[{ type = "SLEEP", name = "W", duration = 1, unit = "DAY" }]`
	config := func(extra, triggers, steps string) string {
		return f.config("\n  name = \"Daily digest\"\n" + extra + "\n  triggers = " + triggers + "\n  steps = " + steps + "\n")
	}
	for name, body := range map[string]string{
		"unknown built-in type":    config("", `[{ type = "RECORD_CREATED", object_type = "$partner" }]`, wait),
		"object type prefixed":     config("", `[{ type = "RECORD_CREATED", object_type = "co_partner" }]`, wait),
		"object type uuid":         config("", `[{ type = "RECORD_CREATED", object_type = "3ff978fa-1111-2222-3333-444455556666" }]`, wait),
		"email updates":            config("", `[{ type = "RECORD_UPDATED", object_type = "$email" }]`, wait),
		"field uuid":               config("", `[{ type = "RECORD_UPDATED", object_type = "$account", watched_fields = ["b4ad996d-1111-2222-3333-444455556666"] }]`, wait),
		"relationship id":          config("", `[{ type = "RECORD_UPDATED", object_type = "$account", watched_relationships = [{ key = "rd_abc" }] }]`, wait),
		"padded cron":              config("", `[{ type = "SCHEDULED", cron = "0 9 * * 1 ", timezone = "UTC" }]`, wait),
		"padded timezone":          config("", `[{ type = "SCHEDULED", cron = "0 9 * * 1", timezone = " UTC" }]`, wait),
		"member id without prefix": config(`run_as = { type = "MEMBER", member_id = "cmvuc37020005p4bzl85lux51" }`, `[{ type = "MANUAL" }]`, wait),
		"empty headers":            config("", `[{ type = "MANUAL" }]`, `[{ type = "CODE", name = "c", command = "ls", permissions = [{ type = "NETWORK", domain = "example.org", headers = {} }] }]`),
		"fractional duration":      config("", `[{ type = "MANUAL" }]`, `[{ type = "SLEEP", name = "W", duration = 1.5, unit = "DAY" }]`),
		"zero duration":            config("", `[{ type = "MANUAL" }]`, `[{ type = "SLEEP", name = "W", duration = 0, unit = "DAY" }]`),
		"two webhooks":             config("", `[{ type = "WEBHOOK" }, { type = "MANUAL" }, { type = "WEBHOOK" }]`, wait),
	} {
		t.Run(name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps:                    []resource.TestStep{{Config: body, PlanOnly: true, ExpectError: regexp.MustCompile(`Error: `)}},
			})
			if writes, _ := f.takeWrites(); len(writes) > 0 {
				t.Fatalf("reached the API: %q", writes)
			}
		})
	}
}

// a bare built-in name is a legal custom object slug, so it warns instead of failing
func TestAutomationTriggerObjectTypeSpelling(t *testing.T) {
	for value, want := range map[string]string{
		"$account": "", "$email": "", "partner": "", "account": "warning", "email": "warning",
		"$partner": "error", "co_partner": "error", "ObjectDefinition:partner": "error",
	} {
		var resp validator.StringResponse
		triggerObjectType{}.ValidateString(t.Context(), validator.StringRequest{ConfigValue: types.StringValue(value)}, &resp)
		got := ""
		switch {
		case resp.Diagnostics.HasError():
			got = "error"
		case resp.Diagnostics.WarningsCount() > 0:
			got = "warning"
		}
		if got != want {
			t.Errorf("%q: got %q, want %q: %v", value, got, want, resp.Diagnostics)
		}
	}
	// the object_type of a definition or pipeline, which only the three with definitions endpoints can be
	for value, warns := range map[string]bool{"$account": false, "partner": false, "account": true, "opportunity": true, "member": false} {
		var resp validator.StringResponse
		bareBuiltInObjectType{}.ValidateString(t.Context(), validator.StringRequest{ConfigValue: types.StringValue(value)}, &resp)
		if resp.Diagnostics.HasError() || (resp.Diagnostics.WarningsCount() > 0) != warns {
			t.Errorf("object_type %q: warns = %v, want %v: %v", value, !warns, warns, resp.Diagnostics)
		}
	}
}

func TestAutomationImportChecksTheID(t *testing.T) {
	f := newFakeAutomationAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: f.config(automationBody(""))},
			{
				Config: f.config(automationBody("")), ResourceName: automationAddress,
				ImportState: true, ImportStateId: "aut_missing", ExpectError: regexp.MustCompile(`Nothing to import`),
			},
			{ResourceName: automationAddress, ImportState: true, ImportStateId: "aut_1", ImportStateVerify: true},
		},
	})
}
