package provider

import (
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
)

const relationshipAddress = "lightfield_relationship_definition.champion"

func relationshipConfig(f *fakeRulesAPI, body string) string {
	return f.config(`
resource "lightfield_relationship_definition" "champion" {
  object_type         = "$account"
  key                 = "champion"
  cardinality         = "HAS_ONE"
  related_object_type = "$contact"
  inverse_cardinality = "HAS_MANY"
` + body + `
}
`)
}

func TestRelationshipDefinitionLifecycle(t *testing.T) {
	f := newFakeRulesAPI(t)
	expect := expectAttrOf(relationshipAddress)
	created := relationshipConfig(f, `  label = "Champion"`)
	updated := relationshipConfig(f, `
  label         = "Executive champion"
  description   = "Main advocate"
  inverse_label = "Champion of"
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: created,
				ConfigStateChecks: []statecheck.StateCheck{
					expect("id", knownvalue.StringExact("rd_1")),
					expect("inverse_label", knownvalue.StringExact("Champion")),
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
					plancheck.ExpectResourceAction(relationshipAddress, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expect("id", knownvalue.StringExact("rd_1")),
					expect("label", knownvalue.StringExact("Executive champion")),
					expect("description", knownvalue.StringExact("Main advocate")),
					expect("inverse_label", knownvalue.StringExact("Champion of")),
					expect("inverse_cardinality", knownvalue.StringExact("HAS_MANY")),
				},
			},
			{
				ResourceName: relationshipAddress, ImportState: true, ImportStateId: "$account/champion",
				ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "key",
			},
			{
				PreConfig: func() { f.locked(func() { f.relationships["champion"]["archived"] = true }) },
				Config:    updated,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(relationshipAddress, plancheck.ResourceActionCreate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{expect("id", knownvalue.StringExact("rd_1"))},
			},
			{Config: f.config(""), Check: expectArchived(f.relationships, "champion", true)},
		},
	})
}

// the archived relationship would keep the key on the related object type
func TestRelationshipObjectTypeChangeRejectedAtPlan(t *testing.T) {
	f := newFakeRulesAPI(t)
	moved := strings.Replace(relationshipConfig(f, `  label = "Champion"`), `"$account"`, `"$opportunity"`, 1)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: relationshipConfig(f, `  label = "Champion"`)},
			{Config: moved, PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:\s+object_type\s+= "\$opportunity"`)},
		},
	})
}

func TestRelationshipRejectsAtPlan(t *testing.T) {
	f := newFakeRulesAPI(t)
	var steps []resource.TestStep
	for _, c := range []struct{ config, line string }{
		{relationshipConfig(f, `  label = ""`), `label = ""`},
		{relationshipConfig(f, "  label = \"Champion\"\n  inverse_label = \""+strings.Repeat("😀", 128)+"\""), `inverse_label = "😀`},
		{strings.Replace(relationshipConfig(f, `  label = "Champion"`), `= "champion"`, `= "champion-"`, 1), `key\s+= "champion-"`},
	} {
		steps = append(steps, resource.TestStep{Config: c.config, PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:.*` + c.line)})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: testProviderFactories, Steps: steps})
}
