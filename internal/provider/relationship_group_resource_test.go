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

const groupDefinitionAddress = "lightfield_relationship_group.roles"

func relationshipGroupConfig(f *fakeRulesAPI, body string) string {
	return f.config(`
resource "lightfield_relationship_group" "roles" {
  object_type         = "$account"
  key                 = "roles"
  related_object_type = "$contact"
` + body + `
}
`)
}

func TestRelationshipGroupLifecycle(t *testing.T) {
	f := newFakeRulesAPI(t)
	expect := expectAttrOf(groupDefinitionAddress)
	created := relationshipGroupConfig(f, `  label = "Roles"`)
	updated := relationshipGroupConfig(f, `
  label         = "Contact roles"
  inverse_label = "Account roles"
`)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: created,
				ConfigStateChecks: []statecheck.StateCheck{
					expect("id", knownvalue.StringExact("rg_1")),
					expect("inverse_label", knownvalue.StringExact("Roles")),
				},
			},
			{
				Config:           created,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
			{
				Config: updated,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(groupDefinitionAddress, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					expect("id", knownvalue.StringExact("rg_1")),
					expect("label", knownvalue.StringExact("Contact roles")),
					expect("inverse_label", knownvalue.StringExact("Account roles")),
				},
			},
			{
				ResourceName: groupDefinitionAddress, ImportState: true, ImportStateId: "$account/roles",
				ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "key",
			},
			{
				PreConfig: func() { f.locked(func() { f.groups["roles"]["archived"] = true }) },
				Config:    updated,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(groupDefinitionAddress, plancheck.ResourceActionCreate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{expect("id", knownvalue.StringExact("rg_1"))},
			},
			{Config: f.config(""), Check: expectArchived(f.groups, "roles", true)},
		},
	})
}

// the archived group would keep the key, which is unique across the workspace
func TestRelationshipGroupObjectTypeChangeRejectedAtPlan(t *testing.T) {
	f := newFakeRulesAPI(t)
	moved := strings.Replace(relationshipGroupConfig(f, `  label = "Roles"`), `"$account"`, `"$opportunity"`, 1)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: relationshipGroupConfig(f, `  label = "Roles"`)},
			{Config: moved, PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:\s+object_type\s+= "\$opportunity"`)},
		},
	})
}

func TestRelationshipGroupRejectsAtPlan(t *testing.T) {
	f := newFakeRulesAPI(t)
	var steps []resource.TestStep
	for _, c := range []struct{ config, line string }{
		{relationshipGroupConfig(f, `  label = ""`), `label = ""`},
		{relationshipGroupConfig(f, "  label = \"Roles\"\n  inverse_label = \""+strings.Repeat("😀", 128)+"\""), `inverse_label = "😀`},
		{strings.Replace(relationshipGroupConfig(f, `  label = "Roles"`), `= "roles"`, `= "$roles"`, 1), `key\s+= "\$roles"`},
		{strings.Replace(relationshipGroupConfig(f, `  label = "Roles"`), `= "roles"`, `= "ro_les"`, 1), `key\s+= "ro_les"`},
	} {
		steps = append(steps, resource.TestStep{Config: c.config, PlanOnly: true, ExpectError: regexp.MustCompile(`(?m)^\s*\d+:.*` + c.line)})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: testProviderFactories, Steps: steps})
}
