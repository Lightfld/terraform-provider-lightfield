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
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// fakeGroupAPI mirrors the group endpoints. Groups and
// members are stored by raw ID; responses carry the grp_ and mem_ prefixes.
type fakeGroupAPI struct {
	t       *testing.T
	server  *httptest.Server
	mu      sync.Mutex
	groups  map[string]map[string]any
	members map[string]bool
	nextID  int
	// keyed by "METHOD rawID", or "POST name" for creation
	failures map[string]int
	// archives the target group just before the next update is applied
	archiveBeforeUpdate bool
	// archives the holder of a name right after refusing a create for it, like a destroy landing late
	freeNameOnConflict bool
	// methods answered like a backend without the group routes
	missingRoutes []string
	requests      []fakeRequest
}

func newFakeGroupAPI(t *testing.T) *fakeGroupAPI {
	api := &fakeGroupAPI{
		t:        t,
		groups:   map[string]map[string]any{},
		members:  map[string]bool{"alice": true, "bob": true, "carol": true},
		failures: map[string]int{},
	}
	api.server = httptest.NewServer(http.HandlerFunc(api.handle))
	t.Cleanup(api.server.Close)
	return api
}

func (f *fakeGroupAPI) fail(method, key string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if status == 0 {
		delete(f.failures, method+" "+key)
		return
	}
	f.failures[method+" "+key] = status
}

func (f *fakeGroupAPI) removeRoutes(methods ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.missingRoutes = methods
}

func (f *fakeGroupAPI) group(rawID string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.groups[rawID]
}

func (f *fakeGroupAPI) edit(rawID string, change func(map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.groups[rawID])
}

func (f *fakeGroupAPI) bodiesOf(method, path string) []map[string]any {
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

func (f *fakeGroupAPI) lastBody(method, path string) (map[string]any, error) {
	bodies := f.bodiesOf(method, path)
	if len(bodies) == 0 {
		return nil, fmt.Errorf("no %s %s request", method, path)
	}
	return bodies[len(bodies)-1], nil
}

func (f *fakeGroupAPI) providerConfig() string {
	return fmt.Sprintf(`
provider "lightfield" {
  api_key  = "sk_test"
  base_url = %q
}
`, f.server.URL)
}

func serializeFakeGroup(group map[string]any) map[string]any {
	members := slices.Sorted(slices.Values(group["members"].([]string)))
	memberIDs := make([]string, len(members))
	for i, id := range members {
		memberIDs[i] = "mem_" + id
	}
	return map[string]any{
		"id": "grp_" + group["id"].(string), "name": group["name"], "description": group["description"],
		"memberIds": memberIDs, "archivedAt": group["archivedAt"],
		"createdAt": group["createdAt"], "updatedAt": group["updatedAt"],
	}
}

// returns an error message when the body has a key the strict API schema rejects
func unexpectedKey(body map[string]any, allowed ...string) string {
	for key := range body {
		if !slices.Contains(allowed, key) {
			return "Unrecognized key: " + key
		}
	}
	return ""
}

func fakeGroupName(value any) (string, bool) {
	name, ok := value.(string)
	name = trimLikeAPI(name)
	return name, ok && name != ""
}

const fakeBlankName = "Too small: expected string to have >=1 characters"

// the API tells the SDK not to retry this one
func fakeNameTaken(w http.ResponseWriter) {
	w.Header().Set("x-should-retry", "false")
	fakeJSON(w, 409, map[string]any{"error": map[string]any{
		"type": "conflict", "code": "group.name_taken", "message": "A group in this workspace already uses that name.",
	}})
}

// strips mem_ prefixes and duplicates, and checks every member is in the workspace
func (f *fakeGroupAPI) parseMembers(value any) ([]string, string, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, "memberIds must be an array", false
	}
	var ids []string
	for _, item := range list {
		id, ok := item.(string)
		if !ok || id == "" {
			return nil, "member IDs must be non-empty strings", false
		}
		id = strings.TrimPrefix(id, "mem_")
		if !f.members[id] {
			return nil, "Every group member must belong to this workspace.", false
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if ids == nil {
		ids = []string{}
	}
	return ids, "", true
}

func (f *fakeGroupAPI) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/auth/validate" {
		fakeJSON(w, 200, map[string]any{"active": true, "scopes": []string{}, "subjectType": "workspace", "tokenType": "api_key"})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/v1/members/") {
		id := strings.TrimPrefix(r.URL.Path, "/v1/members/")
		if !f.members[strings.TrimPrefix(id, "mem_")] {
			fakeError(w, 404, "Member not found")
			return
		}
		fakeJSON(w, 200, map[string]any{"id": "mem_" + strings.TrimPrefix(id, "mem_"), "fields": map[string]any{}, "relationships": map[string]any{}})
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

	rawID := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/v1/groups"), "/")
	rawID = strings.TrimPrefix(rawID, "grp_")
	key := rawID
	if r.Method == http.MethodPost && rawID == "" {
		key, _ = fakeGroupName(body["name"])
	}
	notFound := func() {
		fakeJSON(w, 404, map[string]any{"error": map[string]any{"code": "group.not_found", "message": "Group not found in this workspace."}})
	}
	if status, ok := f.failures[r.Method+" "+key]; ok {
		if status == http.StatusNotFound {
			notFound()
		} else {
			fakeError(w, status, fmt.Sprintf("injected %d", status))
		}
		return
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	existing := f.groups[rawID]

	switch {
	case slices.Contains(f.missingRoutes, r.Method) || !strings.HasPrefix(r.URL.Path, "/v1/groups"):
		fakeError(w, 404, fmt.Sprintf("No API route found for %s %s", r.Method, r.URL.Path))

	case r.Method == http.MethodPost && rawID == "":
		if message := unexpectedKey(body, "name", "description", "memberIds"); message != "" {
			fakeError(w, 400, message)
			return
		}
		name, ok := fakeGroupName(body["name"])
		if !ok {
			fakeError(w, 400, fakeBlankName)
			return
		}
		members, message, ok := f.parseMembers(body["memberIds"])
		if !ok {
			fakeError(w, 400, message)
			return
		}
		var restore map[string]any
		for _, group := range f.groups {
			if group["name"] != name {
				continue
			}
			if group["archivedAt"] == nil {
				fakeNameTaken(w)
				if f.freeNameOnConflict {
					group["archivedAt"] = now
				}
				return
			}
			restore = group
		}
		if restore != nil {
			restore["archivedAt"], restore["description"], restore["members"], restore["updatedAt"] = nil, body["description"], members, now
			fakeJSON(w, 200, serializeFakeGroup(restore))
			return
		}
		f.nextID++
		id := fmt.Sprintf("g%d", f.nextID)
		f.groups[id] = map[string]any{
			"id": id, "name": name, "description": body["description"], "members": members,
			"archivedAt": nil, "createdAt": now, "updatedAt": now,
		}
		fakeJSON(w, 201, serializeFakeGroup(f.groups[id]))

	case r.Method == http.MethodGet && rawID == "":
		active := []any{}
		for _, id := range slices.Sorted(maps.Keys(f.groups)) {
			if f.groups[id]["archivedAt"] == nil {
				active = append(active, serializeFakeGroup(f.groups[id]))
			}
		}
		fakeJSON(w, 200, map[string]any{"object": "list", "data": fakePage(r, active), "totalCount": len(active)})

	case existing == nil:
		notFound()

	case r.Method == http.MethodGet:
		if existing["archivedAt"] != nil && r.URL.Query().Get("includeArchived") != "true" {
			notFound()
			return
		}
		fakeJSON(w, 200, serializeFakeGroup(existing))

	case r.Method == http.MethodPost:
		if message := unexpectedKey(body, "name", "description", "memberIds"); message != "" {
			fakeError(w, 400, message)
			return
		}
		if f.archiveBeforeUpdate {
			f.archiveBeforeUpdate = false
			existing["archivedAt"] = now
		}
		update := map[string]any{}
		if value, sent := body["name"]; sent {
			name, ok := fakeGroupName(value)
			if !ok {
				fakeError(w, 400, fakeBlankName)
				return
			}
			for id, group := range f.groups {
				if id != rawID && group["name"] == name {
					fakeNameTaken(w)
					return
				}
			}
			update["name"] = name
		}
		if value, sent := body["description"]; sent {
			update["description"] = value
		}
		if value, sent := body["memberIds"]; sent {
			change, ok := value.(map[string]any)
			if !ok {
				fakeError(w, 400, "memberIds must be an object")
				return
			}
			if message := unexpectedKey(change, "replace", "add", "remove"); message != "" {
				fakeError(w, 400, message)
				return
			}
			replace, replacing := change["replace"]
			if !replacing || change["add"] != nil || change["remove"] != nil {
				fakeError(w, 400, "the fake only supports memberIds.replace")
				return
			}
			members, message, ok := f.parseMembers(replace)
			if !ok {
				fakeError(w, 400, message)
				return
			}
			update["members"] = members
		}
		for field, value := range update {
			existing[field] = value
		}
		existing["updatedAt"] = now
		fakeJSON(w, 200, serializeFakeGroup(existing))

	case r.Method == http.MethodDelete:
		if existing["archivedAt"] == nil {
			existing["archivedAt"], existing["updatedAt"] = now, now
		}
		fakeJSON(w, 200, serializeFakeGroup(existing))

	default:
		fakeError(w, 404, "No API route found")
	}
}

const groupAddress = "lightfield_member_group.sales"

func groupConfig(f *fakeGroupAPI, body string) string {
	return f.providerConfig() + `
resource "lightfield_member_group" "sales" {
` + body + `
}
`
}

func expectGroupAttr(name string, value knownvalue.Check) statecheck.StateCheck {
	return statecheck.ExpectKnownValue(groupAddress, tfjsonpath.New(name), value)
}

func memberSet(ids ...string) knownvalue.Check {
	checks := make([]knownvalue.Check, len(ids))
	for i, id := range ids {
		checks[i] = knownvalue.StringExact(id)
	}
	return knownvalue.SetExact(checks)
}

func sentMembers(body map[string]any, replace bool) ([]string, error) {
	value := body["memberIds"]
	if replace {
		change, ok := value.(map[string]any)
		if !ok || len(change) != 1 {
			return nil, fmt.Errorf("memberIds wasn't {replace: [...]}: %v", body)
		}
		value = change["replace"]
	}
	list, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("memberIds wasn't an array: %v", body)
	}
	ids := []string{}
	for _, id := range list {
		ids = append(ids, id.(string))
	}
	slices.Sort(ids)
	return ids, nil
}

func expectSent(body map[string]any, replace bool, want ...string) error {
	got, err := sentMembers(body, replace)
	if err != nil {
		return err
	}
	if !slices.Equal(got, append([]string{}, want...)) {
		return fmt.Errorf("sent members %v, want %v", got, want)
	}
	return nil
}

func TestMemberGroupLifecycle(t *testing.T) {
	f := newFakeGroupAPI(t)
	members := `
data "lightfield_member" "alice" {
  id = "mem_alice"
}

data "lightfield_member" "bob" {
  id = "mem_bob"
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: members + groupConfig(f, `
  name       = "Sales"
  member_ids = [data.lightfield_member.alice.id]
`),
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("id", knownvalue.StringExact("grp_g1")),
					expectGroupAttr("name", knownvalue.StringExact("Sales")),
					expectGroupAttr("description", knownvalue.Null()),
					expectGroupAttr("member_ids", memberSet("mem_alice")),
					expectGroupAttr("created_at", knownvalue.NotNull()),
					expectGroupAttr("updated_at", knownvalue.NotNull()),
				},
				Check: func(*terraform.State) error {
					created, err := f.lastBody(http.MethodPost, "/v1/groups")
					if err != nil {
						return err
					}
					if created["name"] != "Sales" {
						return fmt.Errorf("unexpected create body: %v", created)
					}
					return expectSent(created, false, "mem_alice")
				},
			},
			{
				// rename, describe and replace membership in place
				Config: members + groupConfig(f, `
  name        = "Sales team"
  description = "Account executives"
  member_ids  = [data.lightfield_member.bob.id, data.lightfield_member.alice.id]
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(groupAddress, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("id", knownvalue.StringExact("grp_g1")),
					expectGroupAttr("name", knownvalue.StringExact("Sales team")),
					expectGroupAttr("description", knownvalue.StringExact("Account executives")),
					expectGroupAttr("member_ids", memberSet("mem_alice", "mem_bob")),
				},
				Check: func(*terraform.State) error {
					updated, err := f.lastBody(http.MethodPost, "/v1/groups/grp_g1")
					if err != nil {
						return err
					}
					if updated["name"] != "Sales team" || updated["description"] != "Account executives" {
						return fmt.Errorf("unexpected update body: %v", updated)
					}
					return expectSent(updated, true, "mem_alice", "mem_bob")
				},
			},
			{
				// removing description clears it; an empty set removes every member
				Config: members + groupConfig(f, `
  name       = "Sales team"
  member_ids = []
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(groupAddress, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("description", knownvalue.Null()),
					expectGroupAttr("member_ids", knownvalue.SetSizeExact(0)),
				},
				Check: func(*terraform.State) error {
					updated, err := f.lastBody(http.MethodPost, "/v1/groups/grp_g1")
					if err != nil {
						return err
					}
					if v, sent := updated["description"]; !sent || v != nil {
						return fmt.Errorf("description wasn't cleared with null: %v", updated)
					}
					if stored := f.group("g1"); stored["description"] != nil || len(stored["members"].([]string)) != 0 {
						return fmt.Errorf("group wasn't cleared: %v", stored)
					}
					return expectSent(updated, true)
				},
			},
			{
				ResourceName:      groupAddress,
				ImportState:       true,
				ImportStateId:     "grp_g1",
				ImportStateVerify: true,
			},
			{
				// raw IDs import into the canonical grp_ ID
				ResourceName:      groupAddress,
				ImportState:       true,
				ImportStateId:     "g1",
				ImportStateVerify: true,
			},
		},
	})
}

func TestMemberGroupSetIgnoresOrderAndDuplicates(t *testing.T) {
	f := newFakeGroupAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_carol", "mem_alice", "mem_alice"]
`),
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("member_ids", memberSet("mem_alice", "mem_carol")),
				},
				Check: func(*terraform.State) error {
					created, err := f.lastBody(http.MethodPost, "/v1/groups")
					if err != nil {
						return err
					}
					return expectSent(created, false, "mem_alice", "mem_carol")
				},
			},
			{
				Config: groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice", "mem_carol"]
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}

func TestMemberGroupCreateWithEmptyMembers(t *testing.T) {
	f := newFakeGroupAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: groupConfig(f, `
  name       = "Sales"
  member_ids = []
`),
			ConfigStateChecks: []statecheck.StateCheck{
				expectGroupAttr("member_ids", knownvalue.SetSizeExact(0)),
			},
			Check: func(*terraform.State) error {
				created, err := f.lastBody(http.MethodPost, "/v1/groups")
				if err != nil {
					return err
				}
				return expectSent(created, false)
			},
		}},
	})
}

func TestMemberGroupEmptyDescriptionReadsAsNull(t *testing.T) {
	f := newFakeGroupAPI(t)
	config := groupConfig(f, `
  name       = "Sales"
  member_ids = []
`)
	dataSource := `
data "lightfield_member_group" "sales" {
  id = lightfield_member_group.sales.id
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					f.edit("g1", func(g map[string]any) { g["description"] = "" })
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("description", knownvalue.Null()),
				},
			},
			{
				Config: config + dataSource,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("data.lightfield_member_group.sales", tfjsonpath.New("description"), knownvalue.Null()),
				},
			},
		},
	})
}

func TestMemberGroupRejectsInvalidConfig(t *testing.T) {
	f := newFakeGroupAPI(t)
	cases := map[string]string{
		`member_ids`: `
  name = "Sales"
`,
		`name`: `
  member_ids = []
`,
	}
	for _, name := range []string{"", "  ", " Sales", "Sales ", "\ufeffSales", "Sales\ufeff", "\ufeff"} {
		cases[fmt.Sprintf("name %q", name)] = fmt.Sprintf(`
  name       = %q
  member_ids = []
`, name)
	}
	for _, id := range []string{"", "alice", "mem_", "usr_alice", "mem_ alice"} {
		cases[fmt.Sprintf("member %q", id)] = fmt.Sprintf(`
  name       = "Sales"
  member_ids = [%q]
`, id)
	}
	cases["member null"] = `
  name       = "Sales"
  member_ids = ["mem_alice", null]
`
	cases["description empty"] = `
  name        = "Sales"
  description = ""
  member_ids  = []
`
	// the API counts UTF-16 code units: an emoji is two
	cases["name too long"] = fmt.Sprintf(`
  name       = %q
  member_ids = []
`, strings.Repeat("\U0001F600", 128))
	cases["description too long"] = fmt.Sprintf(`
  name        = "Sales"
  description = %q
  member_ids  = []
`, strings.Repeat("\U0001F600", 256))
	for label, body := range cases {
		t.Run(label, func(t *testing.T) {
			attribute := "name"
			if strings.Contains(label, "member") {
				attribute = "member_ids"
			} else if strings.Contains(label, "description") {
				attribute = "description"
			}
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{{
					Config:      groupConfig(f, body),
					ExpectError: regexp.MustCompile(attribute),
				}},
			})
		})
	}
	if requests := f.bodiesOf(http.MethodPost, "/v1/groups"); len(requests) != 0 {
		t.Fatalf("invalid config reached the API: %v", requests)
	}
}

func TestMemberGroupUnknownMember(t *testing.T) {
	f := newFakeGroupAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice", "mem_nobody"]
`),
				ExpectError: regexp.MustCompile(`Every group member must belong to this workspace`),
			},
			{
				Config: groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice"]
`),
			},
			{
				Config: groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_nobody"]
`),
				ExpectError: regexp.MustCompile(`Every group member must belong to this workspace`),
			},
			{
				// the failed update left the group and its state unchanged
				Config: groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice"]
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}

func TestMemberGroupCreateNameConflict(t *testing.T) {
	f := newFakeGroupAPI(t)
	f.groups["existing"] = map[string]any{
		"id": "existing", "name": "Sales", "description": nil, "members": []string{},
		"archivedAt": nil, "createdAt": "2026-01-01T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z",
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: groupConfig(f, `
  name       = "Sales"
  member_ids = []
`),
			ExpectError: regexp.MustCompile(`already uses that name`),
		}},
	})
}

func TestMemberGroupCreateWaitsForAFreedName(t *testing.T) {
	f := newFakeGroupAPI(t)
	f.groups["existing"] = map[string]any{
		"id": "existing", "name": "Sales", "description": nil, "members": []string{},
		"archivedAt": nil, "createdAt": "2026-01-01T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z",
	}
	f.freeNameOnConflict = true
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice"]
`),
			ConfigStateChecks: []statecheck.StateCheck{
				expectGroupAttr("id", knownvalue.StringExact("grp_existing")),
				expectGroupAttr("member_ids", memberSet("mem_alice")),
			},
			Check: func(*terraform.State) error {
				if attempts := len(f.bodiesOf(http.MethodPost, "/v1/groups")); attempts != 2 {
					return fmt.Errorf("%d create requests, want 2", attempts)
				}
				return nil
			},
		}},
	})
}

// a repeated create would find its own first attempt holding the name
func TestMemberGroupCreateIsNotRepeatedOnServerError(t *testing.T) {
	f := newFakeGroupAPI(t)
	f.fail(http.MethodPost, "Sales", http.StatusInternalServerError)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: groupConfig(f, `
  name       = "Sales"
  member_ids = []
`),
			ExpectError: regexp.MustCompile(`500`),
		}},
	})
	if attempts := len(f.bodiesOf(http.MethodPost, "/v1/groups")); attempts != 1 {
		t.Fatalf("%d create requests, want 1", attempts)
	}
}

func TestMemberGroupUpdateSendsOnlyWhatChanged(t *testing.T) {
	f := newFakeGroupAPI(t)
	config := func(description string) string {
		return groupConfig(f, fmt.Sprintf(`
  name        = "Sales"
  description = %q
  member_ids  = ["mem_alice"]

  lifecycle {
    ignore_changes = [member_ids]
  }
`, description))
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config("v1")},
			{
				// membership is managed in the app
				PreConfig: func() {
					f.edit("g1", func(g map[string]any) { g["members"] = []string{"alice", "bob"} })
				},
				Config: config("v2"),
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("description", knownvalue.StringExact("v2")),
					expectGroupAttr("member_ids", memberSet("mem_alice", "mem_bob")),
				},
				Check: func(*terraform.State) error {
					updated, err := f.lastBody(http.MethodPost, "/v1/groups/grp_g1")
					if err != nil {
						return err
					}
					if len(updated) != 1 || updated["description"] != "v2" {
						return fmt.Errorf("update sent more than the description: %v", updated)
					}
					if members := f.group("g1")["members"].([]string); !slices.Equal(members, []string{"alice", "bob"}) {
						return fmt.Errorf("membership was changed: %v", members)
					}
					return nil
				},
			},
		},
	})
}

func TestMemberGroupImportChecksTheID(t *testing.T) {
	f := newFakeGroupAPI(t)
	config := groupConfig(f, `
  name       = "Sales"
  member_ids = []
`)
	steps := []resource.TestStep{{Config: config}}
	for id, message := range map[string]string{".": "Invalid import ID", "..": "Invalid import ID", "grp_missing": "Nothing to import"} {
		steps = append(steps, resource.TestStep{
			Config: config, ResourceName: groupAddress,
			ImportState: true, ImportStateId: id, ExpectError: regexp.MustCompile(message),
		})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: testProviderFactories, Steps: steps})
}

func TestMemberGroupRefreshReconcilesDrift(t *testing.T) {
	f := newFakeGroupAPI(t)
	config := groupConfig(f, `
  name        = "Sales"
  description = "Managed by Terraform"
  member_ids  = ["mem_alice"]
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					f.edit("g1", func(g map[string]any) {
						g["name"] = "Renamed in the app"
						g["description"] = nil
						g["members"] = []string{"bob", "carol"}
					})
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(groupAddress, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("id", knownvalue.StringExact("grp_g1")),
					expectGroupAttr("name", knownvalue.StringExact("Sales")),
					expectGroupAttr("description", knownvalue.StringExact("Managed by Terraform")),
					expectGroupAttr("member_ids", memberSet("mem_alice")),
				},
				Check: func(*terraform.State) error {
					if members := f.group("g1")["members"].([]string); !slices.Equal(members, []string{"alice"}) {
						return fmt.Errorf("membership wasn't replaced: %v", members)
					}
					return nil
				},
			},
		},
	})
}

func TestMemberGroupArchivedOutsideTerraformIsRestored(t *testing.T) {
	f := newFakeGroupAPI(t)
	config := groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice"]
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				// archive keeps membership; restoration replaces it with the configured members
				PreConfig: func() {
					f.edit("g1", func(g map[string]any) {
						g["archivedAt"] = "2026-01-01T00:00:00.000Z"
						g["members"] = []string{"bob"}
					})
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(groupAddress, plancheck.ResourceActionCreate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("id", knownvalue.StringExact("grp_g1")),
					expectGroupAttr("member_ids", memberSet("mem_alice")),
				},
				Check: func(*terraform.State) error {
					if stored := f.group("g1"); stored["archivedAt"] != nil {
						return fmt.Errorf("group wasn't restored: %v", stored)
					}
					return nil
				},
			},
		},
	})
}

func TestMemberGroupArchivedDuringUpdate(t *testing.T) {
	f := newFakeGroupAPI(t)
	renamed := groupConfig(f, `
  name       = "Sales team"
  member_ids = ["mem_alice"]
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice"]
`)},
			{
				PreConfig: func() {
					f.mu.Lock()
					f.archiveBeforeUpdate = true
					f.mu.Unlock()
				},
				Config:      renamed,
				ExpectError: regexp.MustCompile(`archived`),
			},
			{
				// the next run restores the archived group under its new name
				Config: renamed,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(groupAddress, plancheck.ResourceActionCreate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("id", knownvalue.StringExact("grp_g1")),
					expectGroupAttr("name", knownvalue.StringExact("Sales team")),
				},
			},
		},
	})
}

func TestMemberGroupReadErrorsKeepState(t *testing.T) {
	f := newFakeGroupAPI(t)
	config := groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice"]
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig:   func() { f.fail(http.MethodGet, "g1", http.StatusUnauthorized) },
				Config:      config,
				ExpectError: regexp.MustCompile(`401`),
			},
			{
				PreConfig:   func() { f.fail(http.MethodGet, "g1", http.StatusForbidden) },
				Config:      config,
				ExpectError: regexp.MustCompile(`403`),
			},
			{
				PreConfig:   func() { f.fail(http.MethodGet, "g1", http.StatusInternalServerError) },
				Config:      config,
				ExpectError: regexp.MustCompile(`500`),
			},
			{
				PreConfig: func() { f.fail(http.MethodGet, "g1", 0) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}

func TestMemberGroupMissingRoutesKeepState(t *testing.T) {
	f := newFakeGroupAPI(t)
	config := groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice"]
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig:   func() { f.removeRoutes(http.MethodGet, http.MethodPost) },
				Config:      config,
				ExpectError: regexp.MustCompile(`No API route found`),
			},
			{
				PreConfig: func() { f.removeRoutes() },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// refresh succeeds, then the archive call hits a backend without the route
				PreConfig:   func() { f.removeRoutes(http.MethodDelete) },
				Config:      f.providerConfig(),
				ExpectError: regexp.MustCompile(`No API route found`),
			},
			{
				PreConfig: func() { f.removeRoutes() },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}

func TestMemberGroupDelete(t *testing.T) {
	f := newFakeGroupAPI(t)
	config := groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice", "mem_bob"]
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig:   func() { f.fail(http.MethodDelete, "g1", http.StatusConflict) },
				Config:      f.providerConfig(),
				ExpectError: regexp.MustCompile(`(?s)409.*injected 409`),
			},
			{
				PreConfig:   func() { f.fail(http.MethodDelete, "g1", http.StatusForbidden) },
				Config:      f.providerConfig(),
				ExpectError: regexp.MustCompile(`403`),
			},
			{
				// the failed destroys kept it in state
				PreConfig: func() { f.fail(http.MethodDelete, "g1", 0) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// already gone between refresh and delete
				PreConfig: func() { f.fail(http.MethodDelete, "g1", http.StatusNotFound) },
				Config:    f.providerConfig(),
			},
			{
				PreConfig: func() {
					f.fail(http.MethodDelete, "g1", 0)
					f.edit("g1", func(g map[string]any) { g["archivedAt"] = "2026-01-01T00:00:00.000Z" })
				},
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("id", knownvalue.StringExact("grp_g1")),
				},
			},
			{
				Config: f.providerConfig(),
				Check: func(*terraform.State) error {
					stored := f.group("g1")
					if stored["archivedAt"] == nil {
						return fmt.Errorf("destroy didn't archive it")
					}
					if members := stored["members"].([]string); len(members) != 2 {
						return fmt.Errorf("archive dropped membership: %v", members)
					}
					return nil
				},
			},
			{
				// creating the archived name restores the same group with the configured members
				Config: groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_carol"]
`),
				ConfigStateChecks: []statecheck.StateCheck{
					expectGroupAttr("id", knownvalue.StringExact("grp_g1")),
					expectGroupAttr("description", knownvalue.Null()),
					expectGroupAttr("member_ids", memberSet("mem_carol")),
				},
			},
		},
	})
}

func TestMemberGroupDataSource(t *testing.T) {
	f := newFakeGroupAPI(t)
	const address = "data.lightfield_member_group.sales"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: groupConfig(f, `
  name        = "Sales"
  description = "Account executives"
  member_ids  = ["mem_bob", "mem_alice"]
`) + `
data "lightfield_member_group" "sales" {
  id = lightfield_member_group.sales.id
}
`,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(address, tfjsonpath.New("id"), knownvalue.StringExact("grp_g1")),
					statecheck.ExpectKnownValue(address, tfjsonpath.New("name"), knownvalue.StringExact("Sales")),
					statecheck.ExpectKnownValue(address, tfjsonpath.New("description"), knownvalue.StringExact("Account executives")),
					statecheck.ExpectKnownValue(address, tfjsonpath.New("member_ids"), memberSet("mem_alice", "mem_bob")),
					statecheck.ExpectKnownValue(address, tfjsonpath.New("created_at"), knownvalue.NotNull()),
					statecheck.ExpectKnownValue(address, tfjsonpath.New("updated_at"), knownvalue.NotNull()),
				},
			},
			{
				Config: f.providerConfig() + `
data "lightfield_member_group" "raw" {
  id = "g1"
}
`,
				ExpectError: regexp.MustCompile(`grp_`),
			},
			{
				Config: f.providerConfig() + `
data "lightfield_member_group" "missing" {
  id = "grp_missing"
}
`,
				ExpectError: regexp.MustCompile(`Group not found in this workspace`),
			},
			{
				// destroying the resource above archived the group, which the lookup excludes
				Config: f.providerConfig() + `
data "lightfield_member_group" "archived" {
  id = "grp_g1"
}
`,
				ExpectError: regexp.MustCompile(`Group not found in this workspace`),
			},
		},
	})
}
