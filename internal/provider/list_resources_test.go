package provider

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/querycheck"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
)

// the slice of a fake list an offset-paginated request asks for, capped like the API
func fakePage(r *http.Request, items []any) []any {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit > listPageSize {
		limit = listPageSize
	}
	return items[min(offset, len(items)):min(offset+limit, len(items))]
}

var queryNeedsTerraform = []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_14_0)}

func TestMemberGroupQuery(t *testing.T) {
	f := newFakeGroupAPI(t)
	// more than a page, and one archived group that mustn't be listed
	for i := range 2*listPageSize + 3 {
		id := fmt.Sprintf("seed%02d", i)
		f.groups[id] = map[string]any{
			"id": id, "name": "Seeded " + id, "description": nil, "members": []string{},
			"archivedAt": nil, "createdAt": "2026-01-01T00:00:00.000Z", "updatedAt": "2026-01-01T00:00:00.000Z",
		}
	}
	f.groups["seed00"]["archivedAt"] = "2026-01-02T00:00:00.000Z"
	config := groupConfig(f, `
  name       = "Sales"
  member_ids = ["mem_alice"]
`)
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   queryNeedsTerraform,
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				Query: true,
				// the provider block comes from the step before
				Config: `
list "lightfield_member_group" "all" {
  provider = lightfield
}
`,
				QueryResultChecks: []querycheck.QueryResultCheck{
					querycheck.ExpectLength("lightfield_member_group.all", 2*listPageSize+3),
					querycheck.ExpectIdentity("lightfield_member_group.all", map[string]knownvalue.Check{"id": knownvalue.StringExact("grp_g1")}),
				},
			},
			{
				Config: config, ResourceName: groupAddress,
				ImportState: true, ImportStateKind: resource.ImportBlockWithResourceIdentity,
			},
		},
	})
}

func TestAutomationQuery(t *testing.T) {
	f := newFakeAutomationAPI(t)
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   queryNeedsTerraform,
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: f.config(automationBody(""))},
			{
				Query: true,
				Config: `
list "lightfield_automation" "all" {
  provider = lightfield
}
`,
				QueryResultChecks: []querycheck.QueryResultCheck{
					querycheck.ExpectLength("lightfield_automation.all", 1),
					querycheck.ExpectIdentity("lightfield_automation.all", map[string]knownvalue.Check{"id": knownvalue.StringExact("aut_1")}),
				},
			},
			{
				Config: f.config(automationBody("")), ResourceName: automationAddress,
				ImportState: true, ImportStateKind: resource.ImportBlockWithResourceIdentity,
			},
		},
	})
}

func TestPipelineQuery(t *testing.T) {
	f := newFakePipelineAPI(t)
	f.seed("opportunities", map[string]any{"slug": "$default-pipeline", "name": "Default"})
	f.seed("objects/project", map[string]any{"slug": "delivery", "name": "Delivery"})
	config := f.config(pipelineResourceConfig(`
  name   = "Renewals"
  stages = [` + fakeStage("opt_open", "Open", "") + `]
`))
	identity := func(objectType, id string) map[string]knownvalue.Check {
		return map[string]knownvalue.Check{"object_type": knownvalue.StringExact(objectType), "id": knownvalue.StringExact(id)}
	}
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   queryNeedsTerraform,
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				Query: true,
				Config: `
list "lightfield_pipeline" "all" {
  provider = lightfield
}

list "lightfield_pipeline" "opportunity" {
  provider = lightfield

  config {
    object_type = "$opportunity"
  }
}
`,
				QueryResultChecks: []querycheck.QueryResultCheck{
					querycheck.ExpectLength("lightfield_pipeline.all", 3),
					querycheck.ExpectLength("lightfield_pipeline.opportunity", 2),
					querycheck.ExpectIdentity("lightfield_pipeline.all", identity("$opportunity", "pd_1")),
					querycheck.ExpectIdentity("lightfield_pipeline.all", identity("project", "pd_2")),
					querycheck.ExpectIdentity("lightfield_pipeline.opportunity", identity("$opportunity", "pd_3")),
				},
			},
			{
				Config: config, ResourceName: pipelineAddress,
				ImportState: true, ImportStateKind: resource.ImportBlockWithResourceIdentity,
			},
		},
	})
}
