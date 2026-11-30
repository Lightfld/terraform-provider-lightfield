package provider

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Lightfld/lightfield-go/option"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/querycheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// fakePermissionAPI mirrors the object permission endpoints.
// Members and groups are stored by raw ID; requests and responses carry prefixes.
type fakePermissionAPI struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	// keyed by object type: $account, $contact, $opportunity or a custom object slug
	types map[string]*fakeTypePermissions
	// custom object slug to whether it is archived
	customObjects map[string]bool
	members       map[string]bool
	// group ID to whether it is archived
	groups map[string]bool
	// whether VIEW and NONE rules are allowed, which needs read visibility for the workspace
	visibilityAvailable bool
	// keyed by "METHOD objectType"
	failures map[string]fakeFailure
	// methods answered like a backend without the permission routes
	missingRoutes []string
	// lists member and group rules in descending grantee order
	reverseRules bool
	requests     []fakeRequest
}

type fakeFailure struct {
	status int
	code   string
}

type fakeTypePermissions struct {
	// the configuration marker, set by the first replacement
	configured bool
	// read visibility; a workspace NONE turns it on
	visibility bool
	// the stored workspace rule's level, nil for no rule
	workspace *string
	// an EDIT workspace rule standing for EDIT_OWNER_DELETE
	raised  bool
	members map[string]string
	groups  map[string]string
}

func fakeOwnerDeleteType(objectType string) bool {
	return objectType == "$account" || objectType == "$opportunity"
}

// as GET reports it
func (p *fakeTypePermissions) workspaceLevel(objectType string) string {
	if !p.configured {
		if fakeOwnerDeleteType(objectType) {
			return "EDIT_OWNER_DELETE"
		}
		return "EDIT"
	}
	level := "NONE"
	if p.workspace != nil {
		level = *p.workspace
		if level == "EDIT" && p.raised && fakeOwnerDeleteType(objectType) {
			level = "EDIT_OWNER_DELETE"
		}
	}
	if level == "NONE" && !p.visibility {
		return "VIEW"
	}
	return level
}

var fakeBuiltInPermissionPaths = map[string]string{
	"accounts":      "$account",
	"contacts":      "$contact",
	"opportunities": "$opportunity",
}

func newFakePermissionAPI(t *testing.T) *fakePermissionAPI {
	api := &fakePermissionAPI{
		t:             t,
		types:         map[string]*fakeTypePermissions{},
		customObjects: map[string]bool{"partner": false, "vendor": false},
		members:       map[string]bool{"alice": true, "bob": true},
		groups:        map[string]bool{"sales": false, "support": false},
		failures:      map[string]fakeFailure{},
	}
	api.server = httptest.NewServer(http.HandlerFunc(api.handle))
	t.Cleanup(api.server.Close)
	return api
}

func (f *fakePermissionAPI) providerConfig() string {
	return fmt.Sprintf(`
provider "lightfield" {
  api_key  = "sk_test"
  base_url = %q
}
`, f.server.URL)
}

func (f *fakePermissionAPI) fail(method, objectType string, status int, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if status == 0 {
		delete(f.failures, method+" "+objectType)
		return
	}
	f.failures[method+" "+objectType] = fakeFailure{status, code}
}

func (f *fakePermissionAPI) removeRoutes(methods ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.missingRoutes = methods
}

func (f *fakePermissionAPI) edit(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// the type's permissions, created unconfigured on first use; callers hold f.mu
func (f *fakePermissionAPI) typePermissions(objectType string) *fakeTypePermissions {
	p := f.types[objectType]
	if p == nil {
		p = &fakeTypePermissions{members: map[string]string{}, groups: map[string]string{}}
		f.types[objectType] = p
	}
	return p
}

func (f *fakePermissionAPI) requestsTo(method, path string) []map[string]any {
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

func (f *fakePermissionAPI) requestCount(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, r := range f.requests {
		if r.method == method {
			count++
		}
	}
	return count
}

func (p *fakeTypePermissions) serialize(objectType string, reverse bool) map[string]any {
	named := []map[string]any{}
	for _, id := range slices.Sorted(maps.Keys(p.groups)) {
		named = append(named, map[string]any{"grantee": "grp_" + id, "level": p.groups[id]})
	}
	for _, id := range slices.Sorted(maps.Keys(p.members)) {
		named = append(named, map[string]any{"grantee": "mem_" + id, "level": p.members[id]})
	}
	if reverse {
		slices.Reverse(named)
	}
	return map[string]any{
		"objectType": objectType,
		"rules":      append([]map[string]any{{"grantee": "workspace", "level": p.workspaceLevel(objectType)}}, named...),
	}
}

func fakeCodedError(w http.ResponseWriter, status int, code, message string) {
	fakeJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": message}})
}

func fakeRulesError(w http.ResponseWriter, message string) {
	fakeJSON(w, 400, map[string]any{"error": map[string]any{"code": "grant.invalid_grantee", "param": "rules", "message": message}})
}

// the object type a permissions collection path names; ok is false for any other route
func fakePermissionRoute(path string) (objectType string, ok bool) {
	segments := strings.Split(strings.TrimPrefix(path, "/v1/"), "/")
	if objectType, builtIn := fakeBuiltInPermissionPaths[segments[0]]; builtIn && len(segments) == 2 && segments[1] == "permissions" {
		return objectType, true
	}
	if segments[0] == "objects" && len(segments) == 3 && segments[2] == "permissions" {
		return segments[1], true
	}
	return "", false
}

var fakeRuleLevels = []string{"NONE", "VIEW", "CREATE", "EDIT", "EDIT_OWNER_DELETE", "FULL"}

// parses rules as strictly as the API does; message is set on refusal
func fakeParseRules(body map[string]any) (workspace string, members, groups map[string]string, message string) {
	items, ok := body["rules"].([]any)
	if !ok || unexpectedKey(body, "rules") != "" {
		return "", nil, nil, "Invalid body"
	}
	members, groups = map[string]string{}, map[string]string{}
	seen := map[string]bool{}
	for _, item := range items {
		rule, ok := item.(map[string]any)
		grantee, _ := rule["grantee"].(string)
		level, _ := rule["level"].(string)
		if !ok || unexpectedKey(rule, "grantee", "level") != "" || !slices.Contains(fakeRuleLevels, level) {
			return "", nil, nil, "Invalid rule"
		}
		if seen[grantee] {
			return "", nil, nil, "More than one rule for " + grantee + "."
		}
		seen[grantee] = true
		switch {
		case grantee == "workspace":
			workspace = level
		case level == "EDIT_OWNER_DELETE":
			return "", nil, nil, "EDIT_OWNER_DELETE applies only to the workspace rule."
		case strings.HasPrefix(grantee, "mem_") && grantee != "mem_":
			members[strings.TrimPrefix(grantee, "mem_")] = level
		case strings.HasPrefix(grantee, "grp_") && grantee != "grp_":
			groups[strings.TrimPrefix(grantee, "grp_")] = level
		default:
			return "", nil, nil, grantee + " is not `workspace`, a member ID or a group ID."
		}
	}
	if workspace == "" {
		return "", nil, nil, "The rules must include a `workspace` rule."
	}
	return workspace, members, groups, ""
}

func (f *fakePermissionAPI) handle(w http.ResponseWriter, r *http.Request) {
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

	if slug, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v1/objects/"), "/settings"); ok && r.Method == http.MethodGet {
		archived, exists := f.customObjects[slug]
		if !exists || (archived && r.URL.Query().Get("includeArchived") != "true") {
			fakeError(w, 404, fmt.Sprintf("No custom object type '%s' found.", slug))
			return
		}
		fakeJSON(w, 200, map[string]any{
			"id": "objdef_" + slug, "slug": slug, "labelSingular": slug, "labelPlural": slug + "s",
			"archived": archived, "createdAt": "2026-01-01T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z",
		})
		return
	}

	if r.URL.Path == "/v1/objects" && r.Method == http.MethodGet {
		active := []any{}
		for _, slug := range slices.Sorted(maps.Keys(f.customObjects)) {
			if !f.customObjects[slug] {
				active = append(active, map[string]any{"objectType": slug})
			}
		}
		fakeJSON(w, 200, map[string]any{"object": "list", "data": active, "totalCount": len(active)})
		return
	}

	objectType, ok := fakePermissionRoute(r.URL.Path)
	if !ok || slices.Contains(f.missingRoutes, r.Method) || (r.Method != http.MethodGet && r.Method != http.MethodPost) {
		fakeError(w, 404, fmt.Sprintf("No API route found for %s %s", r.Method, r.URL.Path))
		return
	}
	if failure, injected := f.failures[r.Method+" "+objectType]; injected {
		if failure.code != "" {
			fakeCodedError(w, failure.status, failure.code, fmt.Sprintf("injected %d", failure.status))
		} else {
			fakeError(w, failure.status, fmt.Sprintf("injected %d", failure.status))
		}
		return
	}
	if !strings.HasPrefix(objectType, "$") {
		if archived, exists := f.customObjects[objectType]; !exists || archived {
			fakeError(w, 404, fmt.Sprintf("No custom object type '%s' found.", objectType))
			return
		}
	}
	p := f.typePermissions(objectType)
	if r.Method == http.MethodGet {
		fakeJSON(w, 200, p.serialize(objectType, f.reverseRules))
		return
	}

	// like the API: resolve the type, parse the rules, then check levels and grantees
	workspace, members, groups, message := fakeParseRules(body)
	if message != "" {
		fakeRulesError(w, message)
		return
	}
	if workspace == "EDIT_OWNER_DELETE" && !fakeOwnerDeleteType(objectType) {
		fakeCodedError(w, 400, "grant.workspace_level_unavailable", "EDIT_OWNER_DELETE applies only to accounts and opportunities. Send EDIT for this type.")
		return
	}
	visibilityRefused := func(level string) bool {
		if f.visibilityAvailable || (level != "VIEW" && level != "NONE") {
			return false
		}
		fakeCodedError(w, 400, "grant.visibility_not_enabled", "View and No access require read visibility for this workspace.")
		return true
	}
	for _, level := range slices.Concat(slices.Collect(maps.Values(members)), slices.Collect(maps.Values(groups))) {
		if visibilityRefused(level) {
			return
		}
	}
	if workspace == "NONE" && visibilityRefused(workspace) {
		return
	}
	for id := range members {
		if !f.members[id] {
			fakeCodedError(w, 404, "grant.foreign_org_grantee", "Member or group not found in this workspace.")
			return
		}
	}
	for id := range groups {
		if _, exists := f.groups[id]; !exists {
			fakeCodedError(w, 404, "grant.foreign_org_grantee", "Member or group not found in this workspace.")
			return
		}
	}

	next := *p
	next.configured = true
	next.visibility = p.visibility || workspace == "NONE"
	if next.workspaceLevel(objectType) != workspace {
		if workspace == "VIEW" && !next.visibility {
			next.workspace, next.raised = nil, false
		} else {
			if workspace == "VIEW" && visibilityRefused(workspace) {
				return
			}
			stored := workspace
			if workspace == "EDIT_OWNER_DELETE" {
				stored = "EDIT"
			}
			next.workspace, next.raised = &stored, workspace == "EDIT_OWNER_DELETE"
		}
	}
	next.members, next.groups = members, groups
	*p = next
	fakeJSON(w, 200, p.serialize(objectType, f.reverseRules))
}

const permissionsAddress = "lightfield_object_permissions.this"

func permissionsConfig(f *fakePermissionAPI, objectType, body string) string {
	return f.providerConfig() + fmt.Sprintf("\nresource \"lightfield_object_permissions\" \"this\" {\n  object_type = %q\n%s\n}\n", objectType, body)
}

func rulesConfig(workspace, members, groups string) string {
	return fmt.Sprintf("  workspace = %q\n  members   = {%s}\n  groups    = {%s}\n", workspace, members, groups)
}

func expectPermissionsAttr(attribute string, value knownvalue.Check) statecheck.StateCheck {
	return statecheck.ExpectKnownValue(permissionsAddress, tfjsonpath.New(attribute), value)
}

func levels(grants map[string]string) knownvalue.Check {
	checks := map[string]knownvalue.Check{}
	for id, level := range grants {
		checks[id] = knownvalue.StringExact(level)
	}
	return knownvalue.MapExact(checks)
}

// compares what the type stores; workspace is "" for no workspace rule
func expectStored(f *fakePermissionAPI, objectType string, configured bool, workspace string, members, groups map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.typePermissions(objectType)
	stored := ""
	if p.workspace != nil {
		stored = *p.workspace
	}
	if p.configured != configured || stored != workspace || !maps.Equal(p.members, members) || !maps.Equal(p.groups, groups) {
		return fmt.Errorf("%s stores configured %v, workspace %q, members %v, groups %v; want %v, %q, %v, %v",
			objectType, p.configured, stored, p.members, p.groups, configured, workspace, members, groups)
	}
	return nil
}

func expectFlags(f *fakePermissionAPI, objectType string, visibility, raised bool) func(*terraform.State) error {
	return func(*terraform.State) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		p := f.typePermissions(objectType)
		if p.visibility != visibility || p.raised != raised {
			return fmt.Errorf("%s has visibility %v, raised %v; want %v, %v", objectType, p.visibility, p.raised, visibility, raised)
		}
		return nil
	}
}

// the body of the last POST to path, compared as JSON
func expectLastPost(f *fakePermissionAPI, path, want string) error {
	bodies := f.requestsTo(http.MethodPost, path)
	if len(bodies) == 0 {
		return fmt.Errorf("no POST to %s", path)
	}
	var expected map[string]any
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		return err
	}
	if got := bodies[len(bodies)-1]; !reflect.DeepEqual(got, expected) {
		return fmt.Errorf("POST %s sent %v, want %v", path, got, expected)
	}
	return nil
}

func expectPostCount(f *fakePermissionAPI, want int) func(*terraform.State) error {
	return func(*terraform.State) error {
		if count := f.requestCount(http.MethodPost); count != want {
			return fmt.Errorf("sent %d POSTs, want %d", count, want)
		}
		return nil
	}
}

func emptyPlan() resource.ConfigPlanChecks {
	return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
}

func expectAction(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
	return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(permissionsAddress, action)}}
}

// a removed block with destroy = false must write nothing
func forgetPermissions(f *fakePermissionAPI, addresses ...string) resource.TestStep {
	config := f.providerConfig()
	for _, address := range addresses {
		config += fmt.Sprintf("\nremoved {\n  from = %s\n  lifecycle {\n    destroy = false\n  }\n}\n", address)
	}
	posts := -1
	return resource.TestStep{
		PreConfig: func() { posts = f.requestCount(http.MethodPost) },
		Config:    config,
		Check: func(state *terraform.State) error {
			if count := f.requestCount(http.MethodPost); count != posts {
				return fmt.Errorf("forgetting sent %d POSTs", count-posts)
			}
			for _, address := range addresses {
				if _, kept := state.RootModule().Resources[address]; kept {
					return fmt.Errorf("%s is still in state", address)
				}
			}
			return nil
		},
	}
}

func TestObjectPermissionsPath(t *testing.T) {
	cases := map[string]string{
		"$account":         "v1/accounts/permissions",
		"$contact":         "v1/contacts/permissions",
		"$opportunity":     "v1/opportunities/permissions",
		"my-custom-object": "v1/objects/my-custom-object/permissions",
	}
	for objectType, want := range cases {
		if got, err := objectPermissionsPath(objectType); err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", objectType, got, err, want)
		}
	}
	for _, objectType := range []string{"", "$task", "$member", "account", "Partner", "partner/permissions"} {
		if _, err := objectPermissionsPath(objectType); err == nil {
			t.Errorf("%q: expected an error", objectType)
		}
	}
}

func TestObjectPermissionsLifecycle(t *testing.T) {
	f := newFakePermissionAPI(t)
	f.edit(func() { f.visibilityAvailable = true })
	updated := rulesConfig("VIEW", "mem_bob = \"VIEW\"", "grp_support = \"NONE\", grp_sales = \"EDIT\"")
	final := func(*terraform.State) error {
		return expectStored(f, "$account", true, "", map[string]string{"bob": "VIEW"}, map[string]string{"sales": "EDIT", "support": "NONE"})
	}
	forget := forgetPermissions(f, permissionsAddress)
	forget.Check = resource.ComposeTestCheckFunc(forget.Check, final)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: permissionsConfig(f, "$account", rulesConfig("CREATE", "mem_alice = \"FULL\"", "")),
				Check: func(*terraform.State) error {
					return expectLastPost(f, "/v1/accounts/permissions",
						`{"rules":[{"grantee":"workspace","level":"CREATE"},{"grantee":"mem_alice","level":"FULL"}]}`)
				},
				ConfigStateChecks: []statecheck.StateCheck{
					expectPermissionsAttr("id", knownvalue.StringExact("$account")),
					expectPermissionsAttr("workspace", knownvalue.StringExact("CREATE")),
					expectPermissionsAttr("members", levels(map[string]string{"mem_alice": "FULL"})),
					expectPermissionsAttr("groups", levels(map[string]string{})),
				},
			},
			{
				// rules left out are removed; workspace VIEW without visibility is no stored rule, read back as VIEW
				Config: permissionsConfig(f, "$account", updated),
				Check: resource.ComposeTestCheckFunc(final, expectFlags(f, "$account", false, false), func(*terraform.State) error {
					return expectLastPost(f, "/v1/accounts/permissions",
						`{"rules":[{"grantee":"workspace","level":"VIEW"},{"grantee":"mem_bob","level":"VIEW"},`+
							`{"grantee":"grp_sales","level":"EDIT"},{"grantee":"grp_support","level":"NONE"}]}`)
				}),
				ConfigStateChecks: []statecheck.StateCheck{
					expectPermissionsAttr("workspace", knownvalue.StringExact("VIEW")),
					expectPermissionsAttr("members", levels(map[string]string{"mem_bob": "VIEW"})),
					expectPermissionsAttr("groups", levels(map[string]string{"grp_sales": "EDIT", "grp_support": "NONE"})),
				},
			},
			{Config: permissionsConfig(f, "$account", updated), ConfigPlanChecks: emptyPlan(), Check: expectPostCount(f, 2)},
			forget,
		},
	})
}

func TestObjectPermissionsWorkspaceNoneTurnsVisibilityOn(t *testing.T) {
	f := newFakePermissionAPI(t)
	f.edit(func() { f.visibilityAvailable = true })
	none := permissionsConfig(f, "partner", rulesConfig("NONE", "", ""))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: none,
				Check: resource.ComposeTestCheckFunc(expectFlags(f, "partner", true, false), func(*terraform.State) error {
					return expectStored(f, "partner", true, "", map[string]string{}, map[string]string{})
				}),
				ConfigStateChecks: []statecheck.StateCheck{expectPermissionsAttr("workspace", knownvalue.StringExact("NONE"))},
			},
			{Config: none, ConfigPlanChecks: emptyPlan()},
			{
				// with visibility on, VIEW is a stored rule
				Config: permissionsConfig(f, "partner", rulesConfig("VIEW", "", "")),
				Check: resource.ComposeTestCheckFunc(expectFlags(f, "partner", true, false), func(*terraform.State) error {
					return expectStored(f, "partner", true, "VIEW", map[string]string{}, map[string]string{})
				}),
				ConfigStateChecks: []statecheck.StateCheck{expectPermissionsAttr("workspace", knownvalue.StringExact("VIEW"))},
			},
			forgetPermissions(f, permissionsAddress),
		},
	})
}

func TestObjectPermissionsRefreshRevertsDrift(t *testing.T) {
	f := newFakePermissionAPI(t)
	config := permissionsConfig(f, "partner", rulesConfig("CREATE", "mem_alice = \"FULL\", mem_bob = \"EDIT\"", "grp_sales = \"EDIT\""))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				// the order the API lists rules in doesn't matter
				PreConfig:        func() { f.edit(func() { f.reverseRules = true }) },
				Config:           config,
				ConfigPlanChecks: emptyPlan(),
			},
			{
				PreConfig: func() {
					f.edit(func() {
						p := f.typePermissions("partner")
						p.workspace = new("FULL")
						p.members["alice"] = "CREATE"
						delete(p.members, "bob")
						p.groups["support"] = "FULL"
					})
				},
				Config:           config,
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check: func(*terraform.State) error {
					return expectStored(f, "partner", true, "CREATE", map[string]string{"alice": "FULL", "bob": "EDIT"}, map[string]string{"sales": "EDIT"})
				},
			},
			{Config: config, ConfigPlanChecks: emptyPlan()},
			forgetPermissions(f, permissionsAddress),
		},
	})
}

func TestObjectPermissionsDestroyResetsToDefault(t *testing.T) {
	f := newFakePermissionAPI(t)
	body := rulesConfig("FULL", "mem_alice = \"FULL\"", "grp_sales = \"CREATE\"")
	none := map[string]string{}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: permissionsConfig(f, "$contact", body)},
			{
				Config: f.providerConfig(),
				Check: resource.ComposeTestCheckFunc(func(*terraform.State) error {
					return expectLastPost(f, "/v1/contacts/permissions", `{"rules":[{"grantee":"workspace","level":"EDIT"}]}`)
				}, func(*terraform.State) error {
					return expectStored(f, "$contact", true, "EDIT", none, none)
				}),
			},
			{Config: permissionsConfig(f, "$opportunity", body)},
			{
				// replacing resets the old type before writing the new one
				Config:           permissionsConfig(f, "$account", body),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionDestroyBeforeCreate),
				Check: resource.ComposeTestCheckFunc(expectFlags(f, "$opportunity", false, true), func(*terraform.State) error {
					return expectStored(f, "$opportunity", true, "EDIT", none, none)
				}, func(*terraform.State) error {
					return expectStored(f, "$account", true, "FULL", map[string]string{"alice": "FULL"}, map[string]string{"sales": "CREATE"})
				}),
			},
		},
		CheckDestroy: func(*terraform.State) error {
			return expectStored(f, "$account", true, "EDIT", none, none)
		},
	})
}

func TestObjectPermissionsGranteeUnknownWhilePlanning(t *testing.T) {
	f := newFakePermissionAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: permissionsConfig(f, "$contact", strings.Replace(rulesConfig("", "", "(terraform_data.group.output) = \"EDIT\""), `""`, "terraform_data.workspace.output", 1)) +
				"\nresource \"terraform_data\" \"group\" {\n  input = \"grp_sales\"\n}\n" +
				"\nresource \"terraform_data\" \"workspace\" {\n  input = \"NONE\"\n}\n",
			PreConfig: func() { f.edit(func() { f.visibilityAvailable = true }) },
			Check: func(*terraform.State) error {
				return expectStored(f, "$contact", true, "", map[string]string{}, map[string]string{"sales": "EDIT"})
			},
		}},
	})
}

func TestObjectPermissionsImport(t *testing.T) {
	f := newFakePermissionAPI(t)
	f.edit(func() {
		p := f.typePermissions("partner")
		p.configured = true
		p.workspace = new("EDIT")
		p.groups["sales"] = "FULL"
	})
	config := permissionsConfig(f, "partner", rulesConfig("EDIT", "", "grp_sales = \"FULL\""))
	steps := []resource.TestStep{
		{
			Config:             config,
			ResourceName:       permissionsAddress,
			ImportState:        true,
			ImportStateId:      "partner",
			ImportStatePersist: true,
			ImportStateCheck: func(states []*terraform.InstanceState) error {
				if len(states) != 1 || states[0].Attributes["groups.grp_sales"] != "FULL" || states[0].Attributes["workspace"] != "EDIT" {
					return fmt.Errorf("imported %v", states)
				}
				return nil
			},
		},
		{Config: config, ConfigPlanChecks: emptyPlan(), Check: expectPostCount(f, 0)},
	}
	for id, message := range map[string]string{
		"partner/x":    `isn't an object type`,
		"$task":        `isn't an object type`,
		"Partner":      `isn't an object type`,
		"missing-type": `No custom object type 'missing-type' found`,
		"account":      `\$account`,
	} {
		steps = append(steps, resource.TestStep{
			Config:        config + "\nresource \"lightfield_object_permissions\" \"other\" {\n  object_type = \"vendor\"\n" + rulesConfig("EDIT", "", "") + "}\n",
			ResourceName:  "lightfield_object_permissions.other",
			ImportState:   true,
			ImportStateId: id,
			ExpectError:   regexp.MustCompile(message),
		})
	}
	steps = append(steps, forgetPermissions(f, permissionsAddress))
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: testProviderFactories, Steps: steps})
}

func TestObjectPermissionsImportUnconfiguredType(t *testing.T) {
	f := newFakePermissionAPI(t)
	unconfigured := func(*terraform.State) error {
		return expectStored(f, "$contact", false, "", map[string]string{}, map[string]string{})
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:             permissionsConfig(f, "$contact", rulesConfig("EDIT", "", "")),
				ResourceName:       permissionsAddress,
				ImportState:        true,
				ImportStateId:      "$contact",
				ImportStatePersist: true,
			},
			{
				// the default level reads back, so adopting the type writes nothing
				Config:            permissionsConfig(f, "$contact", rulesConfig("EDIT", "", "")),
				ConfigPlanChecks:  emptyPlan(),
				Check:             resource.ComposeTestCheckFunc(unconfigured, expectPostCount(f, 0)),
				ConfigStateChecks: []statecheck.StateCheck{expectPermissionsAttr("workspace", knownvalue.StringExact("EDIT"))},
			},
			{
				Config:           permissionsConfig(f, "$contact", rulesConfig("EDIT", "mem_alice = \"FULL\"", "")),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check: func(*terraform.State) error {
					return expectStored(f, "$contact", true, "EDIT", map[string]string{"alice": "FULL"}, map[string]string{})
				},
			},
			forgetPermissions(f, permissionsAddress),
		},
	})
}

func TestObjectPermissionsOwnerDeleteWorkspaceLevel(t *testing.T) {
	f := newFakePermissionAPI(t)
	ownerDelete := permissionsConfig(f, "$opportunity", rulesConfig("EDIT_OWNER_DELETE", "mem_alice = \"FULL\"", ""))
	edit := permissionsConfig(f, "$opportunity", rulesConfig("EDIT", "mem_alice = \"FULL\"", ""))
	stored := func(*terraform.State) error {
		return expectStored(f, "$opportunity", true, "EDIT", map[string]string{"alice": "FULL"}, map[string]string{})
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: ownerDelete,
				Check: resource.ComposeTestCheckFunc(stored, expectFlags(f, "$opportunity", false, true), func(*terraform.State) error {
					return expectLastPost(f, "/v1/opportunities/permissions",
						`{"rules":[{"grantee":"workspace","level":"EDIT_OWNER_DELETE"},{"grantee":"mem_alice","level":"FULL"}]}`)
				}),
				ConfigStateChecks: []statecheck.StateCheck{expectPermissionsAttr("workspace", knownvalue.StringExact("EDIT_OWNER_DELETE"))},
			},
			{Config: ownerDelete, ConfigPlanChecks: emptyPlan()},
			{
				Config:            edit,
				ConfigPlanChecks:  expectAction(plancheck.ResourceActionUpdate),
				Check:             resource.ComposeTestCheckFunc(stored, expectFlags(f, "$opportunity", false, false)),
				ConfigStateChecks: []statecheck.StateCheck{expectPermissionsAttr("workspace", knownvalue.StringExact("EDIT"))},
			},
			{
				Config:           ownerDelete,
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
				Check:            resource.ComposeTestCheckFunc(stored, expectFlags(f, "$opportunity", false, true)),
			},
			forgetPermissions(f, permissionsAddress),
		},
	})
}

func TestObjectPermissionsAPIErrorsKeepState(t *testing.T) {
	f := newFakePermissionAPI(t)
	config := permissionsConfig(f, "$account", rulesConfig("EDIT", "mem_alice = \"EDIT\"", ""))
	keptState := []statecheck.StateCheck{expectPermissionsAttr("members", levels(map[string]string{"mem_alice": "EDIT"}))}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig:   func() { f.fail(http.MethodGet, "$account", http.StatusUnauthorized, "") },
				Config:      config,
				ExpectError: regexp.MustCompile(`401`),
			},
			{
				PreConfig:   func() { f.fail(http.MethodGet, "$account", http.StatusForbidden, "rbac.configuration_denied") },
				Config:      config,
				ExpectError: regexp.MustCompile(`403`),
			},
			{
				PreConfig:   func() { f.fail(http.MethodGet, "$account", http.StatusInternalServerError, "") },
				Config:      config,
				ExpectError: regexp.MustCompile(`500`),
			},
			{
				// a backend without the routes answers 404, which says nothing about the rules
				PreConfig: func() {
					f.fail(http.MethodGet, "$account", 0, "")
					f.removeRoutes(http.MethodGet)
				},
				Config:      config,
				ExpectError: regexp.MustCompile(`No API route found`),
			},
			{
				PreConfig: func() {
					f.removeRoutes()
					f.fail(http.MethodPost, "$account", http.StatusForbidden, "rbac.configuration_denied")
				},
				Config:      permissionsConfig(f, "$account", rulesConfig("EDIT", "mem_alice = \"FULL\"", "")),
				ExpectError: regexp.MustCompile(`403`),
			},
			{
				PreConfig:   func() { f.fail(http.MethodPost, "$account", 0, "") },
				Config:      permissionsConfig(f, "$account", rulesConfig("EDIT", "mem_alice = \"VIEW\"", "")),
				ExpectError: regexp.MustCompile(`View and No access require read visibility`),
			},
			{
				Config:      permissionsConfig(f, "$account", rulesConfig("NONE", "mem_alice = \"EDIT\"", "")),
				ExpectError: regexp.MustCompile(`View and No access require read visibility`),
			},
			{
				Config:      permissionsConfig(f, "$account", rulesConfig("EDIT", "mem_nobody = \"EDIT\"", "")),
				ExpectError: regexp.MustCompile(`Member or group not found in this workspace`),
			},
			{
				Config:      permissionsConfig(f, "$account", rulesConfig("EDIT", "", "grp_gone = \"EDIT\"")),
				ExpectError: regexp.MustCompile(`Member or group not found in this workspace`),
			},
			{
				// refused writes changed nothing, so the stored rules still match the state
				Config:            config,
				ConfigPlanChecks:  emptyPlan(),
				ConfigStateChecks: keptState,
				Check: resource.ComposeTestCheckFunc(expectFlags(f, "$account", false, false), func(*terraform.State) error {
					return expectStored(f, "$account", true, "EDIT", map[string]string{"alice": "EDIT"}, map[string]string{})
				}),
			},
			forgetPermissions(f, permissionsAddress),
		},
	})
}

func TestObjectPermissionsMissingTypeOnCreate(t *testing.T) {
	f := newFakePermissionAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config:      permissionsConfig(f, "missing-type", rulesConfig("EDIT", "", "")),
			ExpectError: regexp.MustCompile(`No custom object type 'missing-type' found`),
		}},
	})
}

func TestObjectPermissionsCustomObjectArchived(t *testing.T) {
	f := newFakePermissionAPI(t)
	config := permissionsConfig(f, "partner", rulesConfig("EDIT", "mem_alice = \"FULL\"", ""))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				// archived before the run: refresh drops the resource, so nothing is destroyed or written
				PreConfig: func() { f.edit(func() { f.customObjects["partner"] = true }) },
				Config:    f.providerConfig(),
				Check:     expectPostCount(f, 1),
			},
		},
	})
}

func TestObjectPermissionsRejectsInvalidConfig(t *testing.T) {
	f := newFakePermissionAPI(t)
	cases := map[string][2]string{}
	for _, objectType := range []string{"", "$task", "account", "Partner", "partner/permissions"} {
		cases["object_type "+objectType] = [2]string{objectType, rulesConfig("EDIT", "", "")}
	}
	for _, key := range []string{"alice", "mem_", "grp_alice", "workspace", "mem_a/b"} {
		cases["members "+key] = [2]string{"$account", rulesConfig("EDIT", fmt.Sprintf("%q = \"EDIT\"", key), "")}
	}
	for _, key := range []string{"sales", "grp_", "mem_sales"} {
		cases["groups "+key] = [2]string{"$account", rulesConfig("EDIT", "", fmt.Sprintf("%q = \"EDIT\"", key))}
	}
	for _, level := range []string{"", "edit", "OWNER", "EDIT_OWNER_DELETE"} {
		cases["members level "+level] = [2]string{"$account", rulesConfig("EDIT", fmt.Sprintf("mem_alice = %q", level), "")}
		cases["groups level "+level] = [2]string{"$account", rulesConfig("EDIT", "", fmt.Sprintf("grp_sales = %q", level))}
	}
	for _, level := range []string{"", "edit", "OWNER"} {
		cases["workspace level "+level] = [2]string{"$account", rulesConfig(level, "", "")}
	}
	for _, objectType := range []string{"$contact", "partner"} {
		cases["workspace EDIT_OWNER_DELETE on "+objectType] = [2]string{objectType, rulesConfig("EDIT_OWNER_DELETE", "", "")}
	}
	cases["members control character"] = [2]string{"$account", rulesConfig("EDIT", `"mem_a\u0000b" = "EDIT"`, "")}
	cases["groups control character"] = [2]string{"$account", rulesConfig("EDIT", "", `"grp_a\u007fb" = "EDIT"`)}
	cases["members level null"] = [2]string{"$account", rulesConfig("EDIT", "mem_alice = null", "")}
	cases["groups level null"] = [2]string{"$account", rulesConfig("EDIT", "", "grp_sales = null")}
	// must fail validating, not converting the plan at apply
	patterns := map[string]string{"members level null": "Null Map Value", "groups level null": "Null Map Value"}
	cases["workspace missing"] = [2]string{"$account", "  members = {}\n  groups  = {}"}
	cases["workspace null"] = [2]string{"$account", "  workspace = null\n  members   = {}\n  groups    = {}"}
	cases["workspace object"] = [2]string{"$account", "  workspace = { level = \"EDIT\" }\n  members   = {}\n  groups    = {}"}
	cases["members missing"] = [2]string{"$account", "  workspace = \"EDIT\"\n  groups    = {}"}
	cases["members null"] = [2]string{"$account", "  workspace = \"EDIT\"\n  members   = null\n  groups    = {}"}
	cases["groups missing"] = [2]string{"$account", "  workspace = \"EDIT\"\n  members   = {}"}
	cases["enforced"] = [2]string{"$account", rulesConfig("EDIT", "", "") + "  enforced = { write = true }\n"}
	for label, values := range cases {
		t.Run(label, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{{
					Config:      permissionsConfig(f, values[0], values[1]),
					ExpectError: regexp.MustCompile(cmp.Or(patterns[label], strings.Fields(label)[0])),
				}},
			})
		})
	}
	if count := f.requestCount(http.MethodPost); count != 0 {
		t.Fatalf("invalid config reached the API %d times", count)
	}
}

func TestObjectPermissionsUnexpectedResponse(t *testing.T) {
	for label, rules := range map[string]string{
		"no workspace rule": `[{"grantee":"mem_alice","level":"EDIT"}]`,
		"unknown grantee":   `[{"grantee":"workspace","level":"EDIT"},{"grantee":"usr_alice","level":"EDIT"}]`,
	} {
		t.Run(label, func(t *testing.T) {
			var response objectPermissionRules
			if err := json.Unmarshal([]byte(`{"objectType":"$account","rules":`+rules+`}`), &response); err != nil {
				t.Fatal(err)
			}
			if _, err := response.model(types.StringValue("$account")); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestObjectPermissionsMissingSettingsRouteIsNotProofOfArchival(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fakeError(w, http.StatusNotFound, "No API route found")
	}))
	defer server.Close()
	client := newAPIClient(option.WithAPIKey("test"), option.WithBaseURL(server.URL), option.WithMaxRetries(0))
	if objectTypeGone(t.Context(), client, "partner") {
		t.Fatal("an ambiguous settings 404 must not remove permissions from state")
	}
}

func TestRulesCreateReplaces(t *testing.T) {
	rules := func(pairs ...string) objectPermissionRules {
		var out objectPermissionRules
		for i := 0; i < len(pairs); i += 2 {
			out.Rules = append(out.Rules, permissionRule{Grantee: pairs[i], Level: pairs[i+1]})
		}
		return out
	}
	set := rules("workspace", "CREATE", "mem_alice", "FULL")
	same := rules("mem_alice", "FULL", "workspace", "CREATE")
	other := rules("workspace", "VIEW")
	for name, c := range map[string]struct {
		objectType string
		current    objectPermissionRules
		planned    *objectPermissionRules
		replaces   bool
	}{
		"nobody has set rules on accounts":   {"$account", rules("workspace", "EDIT_OWNER_DELETE"), &other, false},
		"nobody has set rules on a custom":   {"partner", rules("workspace", "EDIT"), &other, false},
		"accounts lowered to plain EDIT":     {"$account", rules("workspace", "EDIT"), &other, true},
		"rules set in the app":               {"partner", set, &other, true},
		"the plan is what the type has":      {"partner", set, &same, false},
		"the plan isn't known yet":           {"partner", set, nil, true},
		"defaults while the plan is unknown": {"partner", rules("workspace", "EDIT"), nil, false},
	} {
		replaced, any := rulesCreateReplaces(c.objectType, c.current, c.planned)
		if any != c.replaces || (any && replaced.describe() != c.current.describe()) {
			t.Errorf("%s: got %v (%q), want %v", name, any, replaced.describe(), c.replaces)
		}
	}
}

// creating over rules set elsewhere still replaces them; the plan warns, which a test step can't see
func TestObjectPermissionsCreateOverExistingRules(t *testing.T) {
	f := newFakePermissionAPI(t)
	f.edit(func() {
		p := f.typePermissions("partner")
		level := "CREATE"
		p.configured, p.workspace, p.members = true, &level, map[string]string{"alice": "FULL"}
	})
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: permissionsConfig(f, "partner", rulesConfig("EDIT", "", `"grp_sales" = "FULL"`)),
				Check: func(*terraform.State) error {
					return expectStored(f, "partner", true, "EDIT", map[string]string{}, map[string]string{"sales": "FULL"})
				},
			},
			forgetPermissions(f, permissionsAddress),
		},
	})
}

func TestObjectPermissionsQuery(t *testing.T) {
	f := newFakePermissionAPI(t)
	f.edit(func() {
		p := f.typePermissions("partner")
		level := "CREATE"
		p.configured, p.workspace, p.groups = true, &level, map[string]string{"sales": "FULL"}
		f.customObjects["retired"] = true
	})
	identity := func(objectType string) map[string]knownvalue.Check {
		return map[string]knownvalue.Check{"object_type": knownvalue.StringExact(objectType)}
	}
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   queryNeedsTerraform,
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: f.providerConfig()},
			{
				Query: true,
				Config: `
list "lightfield_object_permissions" "all" {
  provider = lightfield
}

list "lightfield_object_permissions" "partner" {
  provider = lightfield

  config {
    object_type = "partner"
  }
}
`,
				QueryResultChecks: []querycheck.QueryResultCheck{
					// the three built-in types and the two active custom objects, not the archived one
					querycheck.ExpectLength("lightfield_object_permissions.all", 5),
					querycheck.ExpectLength("lightfield_object_permissions.partner", 1),
					querycheck.ExpectIdentity("lightfield_object_permissions.all", identity("$account")),
					querycheck.ExpectIdentity("lightfield_object_permissions.all", identity("vendor")),
					querycheck.ExpectIdentity("lightfield_object_permissions.partner", identity("partner")),
				},
			},
			{
				// what the query finds is importable as found
				Config:       permissionsConfig(f, "partner", rulesConfig("CREATE", "", `"grp_sales" = "FULL"`)),
				ResourceName: permissionsAddress, ImportState: true, ImportStateId: "partner", ImportStatePersist: true,
			},
			{
				Config:           permissionsConfig(f, "partner", rulesConfig("CREATE", "", `"grp_sales" = "FULL"`)),
				ConfigPlanChecks: emptyPlan(),
			},
			forgetPermissions(f, permissionsAddress),
		},
	})
}
