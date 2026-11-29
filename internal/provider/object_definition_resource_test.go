package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lightfld/lightfield-go/option"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// fakeObjectAPI mirrors the object definition endpoints.
type fakeObjectAPI struct {
	t       *testing.T
	server  *httptest.Server
	mu      sync.Mutex
	objects map[string]map[string]any
	nextID  int
	// keyed by "METHOD slug"; the status is returned instead of handling the request
	failures map[string]int
	requests []fakeRequest
}

type fakeRequest struct {
	method, path string
	body         map[string]any
}

func newFakeObjectAPI(t *testing.T) *fakeObjectAPI {
	api := &fakeObjectAPI{t: t, objects: map[string]map[string]any{}, failures: map[string]int{}}
	api.server = httptest.NewServer(http.HandlerFunc(api.handle))
	t.Cleanup(api.server.Close)
	return api
}

func (f *fakeObjectAPI) fail(method, slug string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if status == 0 {
		delete(f.failures, method+" "+slug)
		return
	}
	f.failures[method+" "+slug] = status
}

func (f *fakeObjectAPI) object(slug string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.objects[slug]
}

func (f *fakeObjectAPI) edit(slug string, change func(map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.objects[slug])
}

func (f *fakeObjectAPI) bodiesOf(method, path string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var bodies []map[string]any
	for _, r := range f.requests {
		if r.method == method && r.path == path {
			bodies = append(bodies, r.body)
		}
	}
	return bodies
}

func fakeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	if status >= 400 {
		// keeps the SDK's retries of 409 and 5xx fast
		w.Header().Set("Retry-After-Ms", "1")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fakeError(w http.ResponseWriter, status int, message string) {
	fakeJSON(w, status, map[string]any{"error": map[string]any{"message": message}})
}

func fakePlural(singular string) string {
	return strings.TrimSpace(singular) + "s"
}

func (f *fakeObjectAPI) handle(w http.ResponseWriter, r *http.Request) {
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

	segments := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/objects"), "/")
	slug := ""
	if len(segments) > 1 {
		slug = segments[1]
	}
	if r.Method == http.MethodPost && slug == "" {
		slug, _ = body["slug"].(string)
	}
	if status, ok := f.failures[r.Method+" "+slug]; ok {
		fakeError(w, status, fmt.Sprintf("injected %d", status))
		return
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	existing := f.objects[slug]
	active := existing != nil && existing["archived"] == false

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/objects":
		if active {
			fakeError(w, 409, "slug taken")
			return
		}
		singular, _ := body["labelSingular"].(string)
		plural, _ := body["labelPlural"].(string)
		if strings.TrimSpace(plural) == "" {
			plural = fakePlural(singular)
		}
		object := map[string]any{
			"slug": slug, "labelSingular": singular, "labelPlural": strings.TrimSpace(plural),
			"description": body["description"], "icon": body["icon"],
			"archived": false, "archivedAt": nil, "updatedAt": now,
		}
		if existing != nil {
			object["id"], object["createdAt"] = existing["id"], existing["createdAt"]
		} else {
			f.nextID++
			object["id"], object["createdAt"] = fmt.Sprintf("objdef_%d", f.nextID), now
		}
		f.objects[slug] = object
		fakeJSON(w, 200, object)

	case existing != nil && !active && r.Method == http.MethodGet && r.URL.Query().Get("includeArchived") == "true":
		fakeJSON(w, 200, existing)

	case !active:
		fakeError(w, 404, fmt.Sprintf("No custom object type '%s' found.", slug))

	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/settings"):
		fakeJSON(w, 200, existing)

	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/settings"):
		if plural, ok := body["labelPlural"].(string); ok && strings.TrimSpace(plural) == "" {
			fakeError(w, 422, "labelPlural must be a non-empty string or null")
			return
		}
		for _, field := range []string{"labelSingular", "labelPlural", "description", "icon"} {
			if value, ok := body[field]; ok {
				existing[field] = value
			}
		}
		existing["updatedAt"] = now
		fakeJSON(w, 200, existing)

	case r.Method == http.MethodDelete:
		existing["archived"], existing["archivedAt"], existing["updatedAt"] = true, now, now
		fakeJSON(w, 200, existing)

	default:
		fakeError(w, 404, "No API route found")
	}
}

func (f *fakeObjectAPI) providerConfig() string {
	return fmt.Sprintf(`
provider "lightfield" {
  api_key  = "sk_test"
  base_url = %q
}
`, f.server.URL)
}

var testProviderFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"lightfield": providerserver.NewProtocol6WithError(New("test")()),
}

const objectAddress = "lightfield_object_definition.partner"

func objectConfig(f *fakeObjectAPI, body string) string {
	return f.providerConfig() + `
resource "lightfield_object_definition" "partner" {
` + body + `
}
`
}

func expectAttr(name string, value knownvalue.Check) statecheck.StateCheck {
	return statecheck.ExpectKnownValue(objectAddress, tfjsonpath.New(name), value)
}

func TestObjectDefinitionLifecycle(t *testing.T) {
	f := newFakeObjectAPI(t)
	minimal := objectConfig(f, `
  slug           = "partner"
  label_singular = "Partner"
`)
	full := objectConfig(f, `
  slug           = "partner"
  label_singular = "Channel partner"
  label_plural   = "Channel partners"
  description    = "Resellers and referral partners"
  icon           = "Teams"
`)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: minimal,
				ConfigStateChecks: []statecheck.StateCheck{
					expectAttr("id", knownvalue.StringExact("objdef_1")),
					expectAttr("label_plural", knownvalue.StringExact("Partners")),
					expectAttr("description", knownvalue.Null()),
					expectAttr("icon", knownvalue.Null()),
					expectAttr("created_at", knownvalue.NotNull()),
				},
			},
			{
				Config: full,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(objectAddress, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expectAttr("id", knownvalue.StringExact("objdef_1")),
					expectAttr("label_singular", knownvalue.StringExact("Channel partner")),
					expectAttr("label_plural", knownvalue.StringExact("Channel partners")),
					expectAttr("description", knownvalue.StringExact("Resellers and referral partners")),
					expectAttr("icon", knownvalue.StringExact("Teams")),
				},
			},
			{
				// dropping the optional fields clears description and icon; label_plural keeps its value
				Config: objectConfig(f, `
  slug           = "partner"
  label_singular = "Channel partner"
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(objectAddress, plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue(objectAddress, tfjsonpath.New("label_plural"), knownvalue.StringExact("Channel partners")),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expectAttr("label_plural", knownvalue.StringExact("Channel partners")),
					expectAttr("description", knownvalue.Null()),
					expectAttr("icon", knownvalue.Null()),
				},
				Check: func(*terraform.State) error {
					stored := f.object("partner")
					if stored["description"] != nil || stored["icon"] != nil {
						return fmt.Errorf("description and icon weren't cleared: %v", stored)
					}
					updates := f.bodiesOf(http.MethodPost, "/v1/objects/partner/settings")
					last := updates[len(updates)-1]
					if _, sent := last["labelPlural"]; sent {
						return fmt.Errorf("unconfigured labelPlural was sent: %v", last)
					}
					if v, sent := last["description"]; !sent || v != nil {
						return fmt.Errorf("description wasn't cleared with null: %v", last)
					}
					return nil
				},
			},
			{
				ResourceName:                         objectAddress,
				ImportState:                          true,
				ImportStateId:                        "partner",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "slug",
			},
		},
	})
}

func TestObjectDefinitionCreateWithEveryField(t *testing.T) {
	f := newFakeObjectAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: objectConfig(f, `
  slug           = "partner"
  label_singular = "Partner"
  label_plural   = "Partner companies"
  description    = "Resellers"
  icon           = "Teams"
`),
			ConfigStateChecks: []statecheck.StateCheck{
				expectAttr("label_plural", knownvalue.StringExact("Partner companies")),
				expectAttr("description", knownvalue.StringExact("Resellers")),
				expectAttr("icon", knownvalue.StringExact("Teams")),
			},
		}},
	})
}

func TestObjectDefinitionRejectsValuesTheAPIWouldRefuseOrRewrite(t *testing.T) {
	f := newFakeObjectAPI(t)
	for _, tc := range []struct{ want, body string }{
		{"label_plural", `slug = "partner", label_singular = "Partner", label_plural = "  "`},
		{"label_singular", `slug = "partner", label_singular = " "`},
		// the API trims labels, which terraform would see as a changed value
		{"(?s)label_plural.*whitespace", `slug = "partner", label_singular = "Partner", label_plural = " Partners\nand friends "`},
		{"(?s)label_singular.*whitespace", `slug = "partner", label_singular = "Partner "`},
		{"description", `slug = "partner", label_singular = "Partner", description = ""`},
		{"icon", `slug = "partner", label_singular = "Partner", icon = ""`},
		{"slug", `slug = "Channel_Partner", label_singular = "Partner"`},
		{"built-in", `slug = "account", label_singular = "Partner"`},
	} {
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testProviderFactories,
			Steps: []resource.TestStep{{
				Config:      objectConfig(f, strings.ReplaceAll(tc.body, ", ", "\n")),
				ExpectError: regexp.MustCompile(tc.want),
			}},
		})
	}
}

func TestObjectDefinitionCreateRefusesActiveSlug(t *testing.T) {
	f := newFakeObjectAPI(t)
	config := objectConfig(f, `
  slug           = "partner"
  label_singular = "Partner"
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			PreConfig: func() {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.objects["partner"] = map[string]any{"id": "objdef_app", "slug": "partner", "labelSingular": "Made in the app", "archived": false}
			},
			Config:      config,
			ExpectError: regexp.MustCompile(`terraform\s+import\s+<address>\s+'partner'`),
		}},
	})
	if f.object("partner")["labelSingular"] != "Made in the app" {
		t.Fatalf("the existing object was overwritten: %v", f.object("partner"))
	}
}

func TestObjectDefinitionImportExplainsWhatIsWrong(t *testing.T) {
	f := newFakeObjectAPI(t)
	config := objectConfig(f, `
  slug           = "partner"
  label_singular = "Partner"
`)
	failedImport := func(id, message string, before func()) resource.TestStep {
		return resource.TestStep{
			PreConfig: before, Config: config, ResourceName: objectAddress,
			ImportState: true, ImportStateId: id, ExpectError: regexp.MustCompile(message),
		}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			failedImport("missing", "Nothing to import", nil),
			failedImport("$account", "Can't be managed", nil),
			failedImport("partner", "is archived", func() {
				f.edit("partner", func(o map[string]any) { o["archived"] = true })
			}),
			{
				PreConfig: func() { f.edit("partner", func(o map[string]any) { o["archived"] = false }) },
				Config:    config,
			},
		},
	})
}

func TestObjectDefinitionRefreshDetectsDrift(t *testing.T) {
	f := newFakeObjectAPI(t)
	config := objectConfig(f, `
  slug           = "partner"
  label_singular = "Partner"
  description    = "Managed by Terraform"
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					f.edit("partner", func(o map[string]any) {
						o["description"] = "Edited in the app"
						o["labelPlural"] = "Partner orgs"
					})
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(objectAddress, plancheck.ResourceActionUpdate),
					// unconfigured label_plural follows the server
					plancheck.ExpectKnownValue(objectAddress, tfjsonpath.New("label_plural"), knownvalue.StringExact("Partner orgs")),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expectAttr("description", knownvalue.StringExact("Managed by Terraform")),
				},
			},
			{
				// archived outside Terraform: read drops it and the plan recreates it
				PreConfig: func() {
					f.edit("partner", func(o map[string]any) { o["archived"] = true })
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(objectAddress, plancheck.ResourceActionCreate),
				}},
			},
		},
	})
}

func TestObjectDefinitionSlugChangeReplaces(t *testing.T) {
	f := newFakeObjectAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: objectConfig(f, `
  slug           = "partner"
  label_singular = "Partner"
`)},
			{
				Config: objectConfig(f, `
  slug           = "reseller"
  label_singular = "Partner"
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(objectAddress, plancheck.ResourceActionDestroyBeforeCreate),
				}},
				Check: func(*terraform.State) error {
					if f.object("partner")["archived"] != true {
						return fmt.Errorf("old slug wasn't archived")
					}
					return nil
				},
			},
		},
	})
}

func TestObjectDefinitionDelete(t *testing.T) {
	f := newFakeObjectAPI(t)
	config := objectConfig(f, `
  slug           = "partner"
  label_singular = "Partner"
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig:   func() { f.fail(http.MethodDelete, "partner", http.StatusConflict) },
				Config:      f.providerConfig(),
				ExpectError: regexp.MustCompile(`(?s)409.*injected 409`),
			},
			{
				// the failed destroy kept it in state
				PreConfig: func() { f.fail(http.MethodDelete, "partner", 0) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// already gone between refresh and delete
				PreConfig: func() { f.fail(http.MethodDelete, "partner", http.StatusNotFound) },
				Config:    f.providerConfig(),
			},
			{
				// recreating an archived slug restores it
				PreConfig: func() {
					f.fail(http.MethodDelete, "partner", 0)
					f.edit("partner", func(o map[string]any) { o["archived"] = true })
				},
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					expectAttr("id", knownvalue.StringExact("objdef_1")),
				},
			},
			{
				Config: f.providerConfig(),
				Check: func(*terraform.State) error {
					if f.object("partner")["archived"] != true {
						return fmt.Errorf("destroy didn't archive it")
					}
					return nil
				},
			},
		},
	})
}

func TestObjectDefinitionReadErrorsKeepState(t *testing.T) {
	f := newFakeObjectAPI(t)
	config := objectConfig(f, `
  slug           = "partner"
  label_singular = "Partner"
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig:   func() { f.fail(http.MethodGet, "partner", http.StatusForbidden) },
				Config:      config,
				ExpectError: regexp.MustCompile(`403`),
			},
			{
				PreConfig:   func() { f.fail(http.MethodGet, "partner", http.StatusInternalServerError) },
				Config:      config,
				ExpectError: regexp.MustCompile(`500`),
			},
			{
				PreConfig: func() { f.fail(http.MethodGet, "partner", 0) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}

func TestObjectDefinitionDataSource(t *testing.T) {
	f := newFakeObjectAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: objectConfig(f, `
  slug           = "partner"
  label_singular = "Partner"
  icon           = "Teams"
`) + `
data "lightfield_object_definition" "partner" {
  slug = lightfield_object_definition.partner.slug
}
`,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("data.lightfield_object_definition.partner", tfjsonpath.New("id"), knownvalue.StringExact("objdef_1")),
					statecheck.ExpectKnownValue("data.lightfield_object_definition.partner", tfjsonpath.New("label_plural"), knownvalue.StringExact("Partners")),
					statecheck.ExpectKnownValue("data.lightfield_object_definition.partner", tfjsonpath.New("description"), knownvalue.Null()),
					statecheck.ExpectKnownValue("data.lightfield_object_definition.partner", tfjsonpath.New("icon"), knownvalue.StringExact("Teams")),
					statecheck.ExpectKnownValue("data.lightfield_object_definition.partner", tfjsonpath.New("created_at"), knownvalue.NotNull()),
				},
			},
			{
				// only active types are looked up
				PreConfig: func() { f.edit("partner", func(o map[string]any) { o["archived"] = true }) },
				Config: f.providerConfig() + `
data "lightfield_object_definition" "partner" {
  slug = "partner"
}
`,
				ExpectError: regexp.MustCompile(`"partner"`),
			},
			{
				Config: f.providerConfig() + `
data "lightfield_object_definition" "missing" {
  slug = "missing"
}
`,
				ExpectError: regexp.MustCompile(`No custom object type 'missing' found`),
			},
		},
	})
}

// a renamed block's old address is destroyed alongside the new one's create
func TestObjectDefinitionCreateWaitsForTakenSlug(t *testing.T) {
	f := newFakeObjectAPI(t)
	f.objects["partner"] = map[string]any{"id": "objdef_held", "slug": "partner", "labelSingular": "Partner", "archived": false}
	reads := 0
	intercept(f.server, f.handle, func(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/objects/partner/settings" {
			if reads++; reads == 2 {
				f.edit("partner", func(o map[string]any) { o["archived"] = true })
			}
		}
		next(w, r)
	})
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config:            objectConfig(f, "  slug           = \"partner\"\n  label_singular = \"Partner\""),
			ConfigStateChecks: []statecheck.StateCheck{expectAttr("id", knownvalue.StringExact("objdef_held"))},
		}},
	})
}

func TestObjectDefinitionRestoreAlwaysWarns(t *testing.T) {
	f := newFakeObjectAPI(t)
	client := newAPIClient(option.WithBaseURL(f.server.URL), option.WithAPIKey("sk_test"), option.WithMaxRetries(0))
	var diags diag.Diagnostics
	warnRestored(context.Background(), client, "partner", &diags)
	if diags.WarningsCount() != 1 || diags.HasError() {
		t.Fatalf("want one warning, got %v", diags)
	}
}
