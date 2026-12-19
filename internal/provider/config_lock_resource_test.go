package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// fakePolicyAPI mirrors GET and POST /v1/workspace/policies: POST keeps the root edit and
// areas it isn't sent, replaces a sent area whole and removes one sent as null.
type fakePolicyAPI struct {
	t        *testing.T
	server   *httptest.Server
	mu       sync.Mutex
	edit     map[string]any
	areas    map[string]any
	disabled bool // answers 404, as while the release flag is off
	posts    []map[string]any
}

func newFakePolicyAPI(t *testing.T) *fakePolicyAPI {
	admins := func() map[string]any {
		return map[string]any{"status": "ALLOWED", "role": map[string]any{"limit": "ADMIN"}}
	}
	api := &fakePolicyAPI{
		t:     t,
		edit:  map[string]any{"ui": admins(), "agent": admins(), "api": admins()},
		areas: map[string]any{},
	}
	api.server = httptest.NewServer(http.HandlerFunc(api.handle))
	t.Cleanup(api.server.Close)
	return api
}

func (f *fakePolicyAPI) providerConfig() string {
	return fmt.Sprintf(`
provider "lightfield" {
  api_key  = "sk_test"
  base_url = %q
}
`, f.server.URL)
}

func (f *fakePolicyAPI) config() map[string]any {
	config := map[string]any{"edit": f.edit}
	if len(f.areas) > 0 {
		config["areas"] = f.areas
	}
	return config
}

// The API's 400s for an access: ALLOWED needs a role, BLOCKED takes none, MEMBER is refused.
func fakeAccessError(name string, access any) string {
	node, ok := access.(map[string]any)
	if !ok {
		return name + " must be an object"
	}
	role, hasRole := node["role"].(map[string]any)
	switch {
	case node["status"] == "ALLOWED" && !hasRole:
		return name + ": an ALLOWED access needs its own role"
	case node["status"] == "BLOCKED" && hasRole:
		return name + ": a blocked access takes no role"
	case hasRole && role["limit"] == "MEMBER":
		return name + ": MEMBER is refused"
	}
	if channels, ok := node["channels"].(map[string]any); ok {
		for channel, value := range channels {
			if message := fakeAccessError(name+".channels."+channel, value); message != "" {
				return message
			}
		}
	}
	return ""
}

func (f *fakePolicyAPI) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/auth/validate" {
		fakeJSON(w, 200, map[string]any{"active": true, "scopes": []string{}, "subjectType": "workspace", "tokenType": "api_key"})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != "/v1/workspace/policies" || f.disabled {
		fakeError(w, 404, "Not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		fakeJSON(w, 200, map[string]any{"config": f.config(), "updatedAt": nil, "updatedBy": nil})
	case http.MethodPost:
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fakeError(w, 400, err.Error())
			return
		}
		f.posts = append(f.posts, body)
		config, _ := body["config"].(map[string]any)
		if edit, ok := config["edit"]; ok {
			f.edit = edit.(map[string]any)
		}
		areas, _ := config["areas"].(map[string]any)
		for area, value := range areas {
			if value == nil {
				delete(f.areas, area)
				continue
			}
			if edit, ok := value.(map[string]any)["edit"].(map[string]any); ok {
				for access, node := range edit {
					if message := fakeAccessError(area+"."+access, node); message != "" {
						fakeError(w, 400, message)
						return
					}
				}
			}
			f.areas[area] = value
		}
		fakeJSON(w, 200, map[string]any{"config": f.config(), "updatedAt": "2026-12-18T00:00:00.000Z"})
	default:
		fakeError(w, 405, "Method not allowed")
	}
}

func (f *fakePolicyAPI) area(name string) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.areas[name]
}

func (f *fakePolicyAPI) expectArea(name string, want any) func(*terraform.State) error {
	return func(*terraform.State) error {
		got := f.area(name)
		encodedGot, _ := json.Marshal(got)
		encodedWant, _ := json.Marshal(want)
		if string(encodedGot) != string(encodedWant) {
			return fmt.Errorf("%s area: got %s, want %s", name, encodedGot, encodedWant)
		}
		return nil
	}
}

const lockAddress = "lightfield_config_lock.data_model"

func lockConfig(f *fakePolicyAPI, body string) string {
	return f.providerConfig() + `
resource "lightfield_config_lock" "data_model" {
  area = "dataModel"
` + body + `
}
`
}

const terraformOnly = `
  ui    = { status = "BLOCKED" }
  agent = { status = "BLOCKED" }
  api   = { status = "ALLOWED", role = "ADMIN" }
`

var terraformOnlyArea = map[string]any{"edit": map[string]any{
	"ui":    map[string]any{"status": "BLOCKED"},
	"agent": map[string]any{"status": "BLOCKED"},
	"api":   map[string]any{"status": "ALLOWED", "role": map[string]any{"limit": "ADMIN"}},
}}

func TestConfigLockLifecycle(t *testing.T) {
	f := newFakePolicyAPI(t)
	// another area's override and the root edit must survive every write
	automations := map[string]any{"edit": map[string]any{"agent": map[string]any{"channels": map[string]any{
		"mcp": map[string]any{"status": "ALLOWED", "role": map[string]any{"limit": "OWNER"}},
	}}}}
	f.areas["automations"] = automations
	rootEdit, _ := json.Marshal(f.edit)
	keepsTheRest := func(*terraform.State) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !reflect.DeepEqual(f.areas["automations"], automations) {
			return fmt.Errorf("automations area changed: %v", f.areas["automations"])
		}
		if edit, _ := json.Marshal(f.edit); string(edit) != string(rootEdit) {
			return fmt.Errorf("root edit changed: %s", edit)
		}
		for _, post := range f.posts {
			config := post["config"].(map[string]any)
			if _, sent := config["edit"]; sent || len(config) != 1 || len(config["areas"].(map[string]any)) != 1 {
				return fmt.Errorf("a write sent more than the dataModel area: %v", post)
			}
		}
		return nil
	}

	withChannels := `
  ui    = { status = "BLOCKED" }
  agent = {
    status   = "BLOCKED"
    channels = { mcp = { status = "ALLOWED", role = "OWNER" } }
  }
  api = { status = "ALLOWED", role = "ADMIN" }
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: lockConfig(f, terraformOnly),
				Check:  resource.ComposeTestCheckFunc(f.expectArea("dataModel", terraformOnlyArea), keepsTheRest),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(lockAddress, tfjsonpath.New("id"), knownvalue.StringExact("dataModel")),
					statecheck.ExpectKnownValue(lockAddress, tfjsonpath.New("ui").AtMapKey("role"), knownvalue.Null()),
					statecheck.ExpectKnownValue(lockAddress, tfjsonpath.New("api").AtMapKey("role"), knownvalue.StringExact("ADMIN")),
					statecheck.ExpectKnownValue(lockAddress, tfjsonpath.New("agent").AtMapKey("channels"), knownvalue.Null()),
				},
			},
			{
				Config: lockConfig(f, withChannels),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(lockAddress, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeTestCheckFunc(f.expectArea("dataModel", map[string]any{"edit": map[string]any{
					"ui": map[string]any{"status": "BLOCKED"},
					"agent": map[string]any{"status": "BLOCKED", "channels": map[string]any{
						"mcp": map[string]any{"status": "ALLOWED", "role": map[string]any{"limit": "OWNER"}},
					}},
					"api": map[string]any{"status": "ALLOWED", "role": map[string]any{"limit": "ADMIN"}},
				}}), keepsTheRest),
			},
			{
				ResourceName:      lockAddress,
				ImportState:       true,
				ImportStateId:     "dataModel",
				ImportStateVerify: true,
			},
			{
				// destroying removes only this area's override
				Config: f.providerConfig(),
				Check:  resource.ComposeTestCheckFunc(f.expectArea("dataModel", nil), keepsTheRest),
			},
		},
	})
}

func TestConfigLockRecreatesRemovedOverride(t *testing.T) {
	f := newFakePolicyAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: lockConfig(f, terraformOnly)},
			{
				// someone removes the lock in the app
				PreConfig: func() {
					f.mu.Lock()
					delete(f.areas, "dataModel")
					f.mu.Unlock()
				},
				Config: lockConfig(f, terraformOnly),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(lockAddress, plancheck.ResourceActionCreate)},
				},
				Check: f.expectArea("dataModel", terraformOnlyArea),
			},
			{
				// changed in the app: the plan restores the configuration
				PreConfig: func() {
					f.mu.Lock()
					f.areas["dataModel"] = map[string]any{"edit": map[string]any{"ui": map[string]any{"status": "ALLOWED", "role": map[string]any{"limit": "OWNER"}}}}
					f.mu.Unlock()
				},
				Config: lockConfig(f, terraformOnly),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(lockAddress, plancheck.ResourceActionUpdate)},
				},
				Check: f.expectArea("dataModel", terraformOnlyArea),
			},
		},
	})
}

func TestConfigLockRejectsAtPlan(t *testing.T) {
	f := newFakePolicyAPI(t)
	cases := map[string]struct {
		body string
		err  string
	}{
		"allowed without role": {`api = { status = "ALLOWED" }`, `An ALLOWED access needs its own role`},
		"blocked with role":    {`ui = { status = "BLOCKED", role = "ADMIN" }`, `A BLOCKED access takes no role`},
		"member role":          {`api = { status = "ALLOWED", role = "MEMBER" }`, `value must be one of`},
		"nothing":              {``, `Set at least one of ui, agent and api`},
		"empty agent":          {`agent = {}`, `Set status, role or both`},
		"channel without role": {`agent = { channels = { mcp = { status = "ALLOWED" } } }`, `An ALLOWED access needs its own role`},
		"unknown channel":      {`agent = { channels = { email = { status = "BLOCKED" } } }`, `value must be one of`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{{
					Config:      lockConfig(f, c.body),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(regexp.QuoteMeta(c.err)),
				}},
			})
		})
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: f.providerConfig() + `
resource "lightfield_config_lock" "x" {
  area = "connections"
  ui   = { status = "BLOCKED" }
}
`,
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`value must be one of`),
		}},
	})
	if len(f.posts) != 0 {
		t.Fatalf("a rejected configuration reached the API: %v", f.posts)
	}
}

func TestConfigLockImportNeedsAnOverride(t *testing.T) {
	f := newFakePolicyAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config:        lockConfig(f, terraformOnly),
			ResourceName:  lockAddress,
			ImportState:   true,
			ImportStateId: "dataModel",
			ExpectError:   regexp.MustCompile(`dataModel has no override`),
		}},
	})
}

func TestConfigLockWhilePoliciesAreUnavailable(t *testing.T) {
	f := newFakePolicyAPI(t)
	f.disabled = true
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config:      lockConfig(f, terraformOnly),
			ExpectError: regexp.MustCompile(`workspace policies aren't\s+available to this workspace`),
		}},
	})
}
