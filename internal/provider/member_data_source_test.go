package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// a member as the API returns it
func fakeMember(rawID, email, firstName string) map[string]any {
	return map[string]any{
		"id":        "mem_" + rawID,
		"createdAt": "2026-01-01T00:00:00.000Z",
		"updatedAt": "2026-01-02T00:00:00.000Z",
		"httpLink":  "https://app.example.com/crm/member/" + rawID,
		"fields": map[string]any{
			"$email":        map[string]any{"value": email, "valueType": "EMAIL"},
			"$name":         map[string]any{"value": map[string]any{"firstName": firstName, "lastName": nil}, "valueType": "FULL_NAME"},
			"$profileImage": map[string]any{"value": nil, "valueType": "URL"},
			"$role":         map[string]any{"value": "ADMIN", "valueType": "TEXT"},
		},
		"relationships": map[string]any{
			"$user": map[string]any{"cardinality": "has_one", "objectType": "$user", "values": []any{"usr_" + rawID}},
		},
	}
}

func newFakeMemberAPI(t *testing.T) string {
	members := []map[string]any{
		fakeMember("alice", "alice@example.com", "Alice"),
		fakeMember("shared1", "shared@example.com", "Shared"),
		fakeMember("shared2", "shared@example.com", "Shared"),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/auth/validate":
			fakeJSON(w, 200, map[string]any{"active": true, "scopes": []string{}, "subjectType": "workspace", "tokenType": "api_key"})
		case r.URL.Path == "/v1/members":
			email := r.URL.Query().Get("$email")
			matched := []any{}
			for _, member := range members {
				if strings.EqualFold(member["fields"].(map[string]any)["$email"].(map[string]any)["value"].(string), email) {
					matched = append(matched, member)
				}
			}
			fakeJSON(w, 200, map[string]any{"object": "list", "data": matched, "totalCount": len(matched)})
		default:
			for _, member := range members {
				if r.URL.Path == "/v1/members/"+member["id"].(string) {
					fakeJSON(w, 200, member)
					return
				}
			}
			fakeError(w, 404, "Member not found")
		}
	}))
	t.Cleanup(server.Close)
	return fmt.Sprintf(`
provider "lightfield" {
  api_key  = "sk_test"
  base_url = %q
}
`, server.URL)
}

func TestMemberDataSource(t *testing.T) {
	provider := newFakeMemberAPI(t)
	const address = "data.lightfield_member.alice"
	expect := func(attributePath tfjsonpath.Path, value knownvalue.Check) statecheck.StateCheck {
		return statecheck.ExpectKnownValue(address, attributePath, value)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: provider + `
data "lightfield_member" "alice" {
  id = "mem_alice"
}
`,
				ConfigStateChecks: []statecheck.StateCheck{
					expect(tfjsonpath.New("id"), knownvalue.StringExact("mem_alice")),
					expect(tfjsonpath.New("email"), knownvalue.StringExact("alice@example.com")),
					expect(tfjsonpath.New("created_at"), knownvalue.StringExact("2026-01-01T00:00:00.000Z")),
					expect(tfjsonpath.New("updated_at"), knownvalue.StringExact("2026-01-02T00:00:00.000Z")),
					expect(tfjsonpath.New("http_link"), knownvalue.StringExact("https://app.example.com/crm/member/alice")),
					expect(tfjsonpath.New("fields").AtMapKey("_email").AtMapKey("value"), knownvalue.StringExact("alice@example.com")),
					expect(tfjsonpath.New("fields").AtMapKey("_name").AtMapKey("value").AtMapKey("first_name"), knownvalue.StringExact("Alice")),
					expect(tfjsonpath.New("fields").AtMapKey("_name").AtMapKey("value").AtMapKey("last_name"), knownvalue.Null()),
					expect(tfjsonpath.New("fields").AtMapKey("_role").AtMapKey("value"), knownvalue.StringExact("ADMIN")),
					expect(tfjsonpath.New("relationships").AtMapKey("_user").AtMapKey("values"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("usr_alice")})),
				},
			},
			{
				// state keeps the configured email as written
				Config: provider + `
data "lightfield_member" "alice" {
  email = "ALICE@example.com"
}
`,
				ConfigStateChecks: []statecheck.StateCheck{
					expect(tfjsonpath.New("id"), knownvalue.StringExact("mem_alice")),
					expect(tfjsonpath.New("email"), knownvalue.StringExact("ALICE@example.com")),
					expect(tfjsonpath.New("fields").AtMapKey("_email").AtMapKey("value"), knownvalue.StringExact("alice@example.com")),
				},
			},
		},
	})
}

func TestMemberDataSourceEmailMustMatchOneMember(t *testing.T) {
	provider := newFakeMemberAPI(t)
	for _, email := range []string{"nobody@example.com", "shared@example.com"} {
		t.Run(email, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{{
					Config: provider + fmt.Sprintf(`
data "lightfield_member" "lookup" {
  email = %q
}
`, email),
					ExpectError: regexp.MustCompile(regexp.QuoteMeta(email)),
				}},
			})
		})
	}
}
