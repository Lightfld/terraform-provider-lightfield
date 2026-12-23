package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/querycheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

const workspaceSettingsAddress = "lightfield_workspace_settings.this"

type fakeWorkspaceSettingsAPI struct {
	t                   *testing.T
	server              *httptest.Server
	mu                  sync.Mutex
	accountsHidden      bool
	opportunitiesHidden bool
	legacyFlagOn        bool
	onGet               func()
	onPost              func()
	failures            map[string]fakeFailure
	requests            []fakeRequest
}

func newFakeWorkspaceSettingsAPI(t *testing.T) *fakeWorkspaceSettingsAPI {
	api := &fakeWorkspaceSettingsAPI{
		t:        t,
		failures: map[string]fakeFailure{},
	}
	api.server = httptest.NewServer(http.HandlerFunc(api.handle))
	t.Cleanup(api.server.Close)
	return api
}

func (f *fakeWorkspaceSettingsAPI) config(body string) string {
	return fmt.Sprintf(`
provider "lightfield" {
  api_key  = "sk_test"
  base_url = %q
}

resource "lightfield_workspace_settings" "this" {
%s
}
`, f.server.URL, body)
}

func (f *fakeWorkspaceSettingsAPI) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/auth/validate" {
		fakeJSON(w, 200, map[string]any{"active": true, "scopes": []string{}, "subjectType": "workspace", "tokenType": "api_key"})
		return
	}
	if r.URL.Path != "/v1/workspace/settings" {
		fakeJSON(w, 404, map[string]any{"error": map[string]any{"code": "not_found", "message": "not found"}})
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if fail, ok := f.failures[r.Method]; ok {
		fakeJSON(w, fail.status, map[string]any{"error": map[string]any{"code": fail.code, "message": fail.code}})
		return
	}

	switch r.Method {
	case http.MethodGet:
		if f.onGet != nil {
			f.onGet()
		}
		f.requests = append(f.requests, fakeRequest{method: r.Method, path: r.URL.Path})
		fakeJSON(w, 200, f.response())
	case http.MethodPost:
		var body workspaceSettingsUpdatePayload
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fakeJSON(w, 400, map[string]any{"error": map[string]any{"code": "invalid_request", "message": err.Error()}})
			return
		}
		if f.onPost != nil {
			f.onPost()
		}
		f.requests = append(f.requests, fakeRequest{method: r.Method, path: r.URL.Path})
		nextAccounts := f.accountsHidden
		nextOpportunities := f.opportunitiesHidden
		if body.Objects != nil {
			if body.Objects.Accounts != nil && body.Objects.Accounts.Hidden != nil {
				nextAccounts = *body.Objects.Accounts.Hidden
			}
			if body.Objects.Opportunities != nil && body.Objects.Opportunities.Hidden != nil {
				nextOpportunities = *body.Objects.Opportunities.Hidden
			}
		}
		if nextAccounts && !nextOpportunities {
			fakeJSON(w, 400, map[string]any{"error": map[string]any{
				"code":    "invalid_request",
				"message": "Accounts cannot be hidden while Opportunities are shown because every opportunity requires an account.",
			}})
			return
		}
		f.accountsHidden = nextAccounts
		f.opportunitiesHidden = nextOpportunities
		fakeJSON(w, 200, f.response())
	case http.MethodDelete:
		f.requests = append(f.requests, fakeRequest{method: r.Method, path: r.URL.Path})
		f.accountsHidden = false
		f.opportunitiesHidden = false
		fakeJSON(w, 200, f.response())
	default:
		fakeJSON(w, 405, map[string]any{"error": map[string]any{"code": "method_not_allowed", "message": "method not allowed"}})
	}
}

func (f *fakeWorkspaceSettingsAPI) response() workspaceSettingsResponse {
	return workspaceSettingsResponse{
		Objects: workspaceSettingsObjectsResponse{
			Accounts: workspaceObjectVisibilityResponse{
				Hidden:          f.accountsHidden,
				EffectiveHidden: f.accountsHidden || f.legacyFlagOn,
			},
			Opportunities: workspaceObjectVisibilityResponse{
				Hidden:          f.opportunitiesHidden,
				EffectiveHidden: f.opportunitiesHidden || f.legacyFlagOn,
			},
		},
	}
}

func TestWorkspaceSettingsLifecycle(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.accountsHidden || f.opportunitiesHidden {
				return fmt.Errorf("expected destroy to reset visibility to shown, got accounts=%v opportunities=%v", f.accountsHidden, f.opportunitiesHidden)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				// Hide Opportunities independently while keeping Accounts shown
				Config: f.config(`
  objects = {
    accounts = {
      hidden = false
    }
    opportunities = {
      hidden = true
    }
  }
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("id"), knownvalue.StringExact("workspace")),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("hidden"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden"), knownvalue.Bool(true)),
				},
			},
			{
				// Hide both Accounts and Opportunities
				Config: f.config(`
  objects = {
    accounts = {
      hidden = true
    }
    opportunities = {
      hidden = true
    }
  }
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("hidden"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden"), knownvalue.Bool(true)),
				},
			},
			{
				// Import by string ID
				ResourceName:      workspaceSettingsAddress,
				ImportState:       true,
				ImportStateId:     "workspace",
				ImportStateVerify: true,
			},
			{
				// Show Accounts again while keeping Opportunities hidden
				Config: f.config(`
  objects = {
    accounts = {
      hidden = false
    }
    opportunities = {
      hidden = true
    }
  }
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("hidden"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden"), knownvalue.Bool(true)),
				},
			},
		},
	})
}

func TestWorkspaceSettingsPartialConfigPreservesUnsetFields(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				// Omit accounts; server keeps accounts=false and returns both
				Config: f.config(`
  objects = {
    opportunities = {
      hidden = true
    }
  }
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("hidden"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden"), knownvalue.Bool(true)),
				},
			},
			{
				// Re-applying the same partial config produces no diff
				Config: f.config(`
  objects = {
    opportunities = {
      hidden = true
    }
  }
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

func TestWorkspaceSettingsRejectsAccountsHiddenWithOpportunitiesShown(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(`
  objects = {
    accounts = {
      hidden = true
    }
    opportunities = {
      hidden = false
    }
  }
`),
				ExpectError: regexp.MustCompile(`Accounts cannot be hidden while Opportunities are shown`),
			},
		},
	})
}

func TestWorkspaceSettingsRejectsPartialUpdateHidingAccountsWhileOpportunitiesShown(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(`
  objects = {
    accounts = {
      hidden = false
    }
    opportunities = {
      hidden = false
    }
  }
`),
			},
			{
				Config: f.config(`
  objects = {
    accounts = {
      hidden = true
    }
  }
`),
				ExpectError: regexp.MustCompile(`Accounts cannot be hidden while Opportunities are shown`),
			},
		},
	})
}

func TestWorkspaceSettingsRejectsBadImportID(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(`
  objects = {
    opportunities = {
      hidden = true
    }
  }
`),
			},
			{
				ResourceName:  workspaceSettingsAddress,
				ImportState:   true,
				ImportStateId: "invalid",
				ExpectError:   regexp.MustCompile(`Expected "workspace"`),
			},
		},
	})
}

func TestWorkspaceSettingsQueryAndIdentityImport(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)
	config := f.config(`
  objects = {
    accounts = {
      hidden = false
    }
    opportunities = {
      hidden = true
    }
  }
`)

	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   queryNeedsTerraform,
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				Query: true,
				Config: `
list "lightfield_workspace_settings" "this" {
  provider = lightfield
}
`,
				QueryResultChecks: []querycheck.QueryResultCheck{
					querycheck.ExpectLength("lightfield_workspace_settings.this", 1),
					querycheck.ExpectIdentity("lightfield_workspace_settings.this", map[string]knownvalue.Check{
						"id": knownvalue.StringExact("workspace"),
					}),
				},
			},
			{
				Config:          config,
				ResourceName:    workspaceSettingsAddress,
				ImportState:     true,
				ImportStateKind: resource.ImportBlockWithResourceIdentity,
			},
		},
	})
}

func TestWorkspaceSettingsSurfacesConfigLockError(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)
	f.failures[http.MethodPost] = fakeFailure{status: 403, code: "workspace_config_locked"}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(`
  objects = {
    opportunities = {
      hidden = true
    }
  }
`),
				ExpectError: regexp.MustCompile(`workspace_config_locked`),
			},
		},
	})
}

func TestWorkspaceSettingsRejectsInitialCreateHidingOnlyAccountsWhenOpportunitiesShown(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				PlanOnly: true,
				Config: f.config(`
  objects = {
    accounts = {
      hidden = true
    }
  }
`),
				ExpectError: regexp.MustCompile(`Hiding Accounts requires explicitly setting`),
			},
		},
	})
}

func TestWorkspaceSettingsRespectsIgnoreChanges(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(`
  objects = {
    accounts = {
      hidden = true
    }
    opportunities = {
      hidden = true
    }
  }
  lifecycle {
    ignore_changes = [objects.opportunities.hidden]
  }
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("hidden"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden"), knownvalue.Bool(true)),
				},
			},
			{
				// Change accounts.hidden to false while also changing the ignored opportunities.hidden to false.
				// Because opportunities.hidden is ignored, Update must send the planned value (true), not the ignored config value (false).
				Config: f.config(`
  objects = {
    accounts = {
      hidden = false
    }
    opportunities = {
      hidden = false
    }
  }
  lifecycle {
    ignore_changes = [objects.opportunities.hidden]
  }
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("hidden"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden"), knownvalue.Bool(true)),
				},
			},
		},
	})
}

func TestWorkspaceSettingsIgnoreChangesAllowsConflictingLiteral(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(`
  objects = {
    accounts = {
      hidden = false
    }
    opportunities = {
      hidden = true
    }
  }
  lifecycle {
    ignore_changes = [objects.opportunities.hidden]
  }
`),
			},
			{
				// Setting accounts.hidden = true while changing the ignored opportunities.hidden literal to false
				// must succeed because Terraform retains opportunities.hidden = true in the plan.
				Config: f.config(`
  objects = {
    accounts = {
      hidden = true
    }
    opportunities = {
      hidden = false
    }
  }
  lifecycle {
    ignore_changes = [objects.opportunities.hidden]
  }
`),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("hidden"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden"), knownvalue.Bool(true)),
				},
			},
		},
	})
}

func TestWorkspaceSettingsSavedPlanToleratesExternalChangeToOmittedField(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(`
  objects = {
    accounts = {
      hidden = true
    }
    opportunities = {
      hidden = true
    }
  }
`),
			},
			{
				// Plan an Accounts update with Opportunities omitted; simulate an external change
				// flipping opportunities.hidden to false between plan and apply.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.onPost = func() {
						f.opportunitiesHidden = false
						f.onPost = nil
					}
				},
				Config: f.config(`
  objects = {
    accounts = {
      hidden = false
    }
  }
`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectUnknownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden")),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("hidden"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden"), knownvalue.Bool(false)),
				},
			},
		},
	})
}

func TestWorkspaceSettingsDestroySucceedsUnderLegacyFlag(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)
	f.legacyFlagOn = true
	f.accountsHidden = true
	f.opportunitiesHidden = true

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.accountsHidden || f.opportunitiesHidden {
				return fmt.Errorf("expected destroy to clear persisted visibility, got accounts=%v opportunities=%v", f.accountsHidden, f.opportunitiesHidden)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: f.config(`
  objects = {
    accounts = {
      hidden = true
    }
    opportunities = {
      hidden = true
    }
  }
`),
				ResourceName:  workspaceSettingsAddress,
				ImportState:   true,
				ImportStateId: "workspace",
			},
			{
				Config: f.config(`
  objects = {
    accounts = {
      hidden = true
    }
    opportunities = {
      hidden = true
    }
  }
`),
				Destroy: true,
			},
		},
	})
}

func TestWorkspaceSettingsRejectsUnsafeReplaceWhenOpportunitiesOmitted(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	bothHidden := f.config(`
  objects = {
    accounts = {
      hidden = true
    }
    opportunities = {
      hidden = true
    }
  }
`)
	accountsOnlyHidden := f.config(`
  objects = {
    accounts = {
      hidden = true
    }
  }
`)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: bothHidden,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("hidden"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden"), knownvalue.Bool(true)),
				},
			},
			{
				// Removing opportunities from config while accounts stays hidden is valid on update
				// because opportunities remains hidden in state.
				Config: accountsOnlyHidden,
			},
			{
				// Forcing replacement must be rejected at plan time BEFORE Delete runs, so workspace
				// visibility settings are not cleared.
				Taint:       []string{workspaceSettingsAddress},
				Config:      accountsOnlyHidden,
				ExpectError: regexp.MustCompile(`Hiding Accounts requires explicitly setting`),
				Check: func(*terraform.State) error {
					f.mu.Lock()
					defer f.mu.Unlock()
					if !f.accountsHidden || !f.opportunitiesHidden {
						return fmt.Errorf("expected failed replacement not to clear workspace settings, got accounts=%v opportunities=%v", f.accountsHidden, f.opportunitiesHidden)
					}
					return nil
				},
			},
		},
	})
}

func TestWorkspaceSettingsImportUnderLegacyFlagWritesPersistedOverrides(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)
	f.legacyFlagOn = true
	// No persisted overrides yet — only the legacy flag is hiding records.

	cfg := f.config(`
  objects = {
    accounts = {
      hidden = true
    }
    opportunities = {
      hidden = true
    }
  }
`)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:             cfg,
				ResourceName:       workspaceSettingsAddress,
				ImportState:        true,
				ImportStateId:      "workspace",
				ImportStatePersist: true,
				Check: func(*terraform.State) error {
					f.mu.Lock()
					defer f.mu.Unlock()
					if f.accountsHidden || f.opportunitiesHidden {
						return fmt.Errorf("expected import not to persist overrides yet")
					}
					return nil
				},
			},
			{
				// Applying after import must see persisted hidden = false vs desired true and write
				// the persisted overrides so turning off the legacy flag keeps both types hidden.
				Config: cfg,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("hidden"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("accounts").AtMapKey("effective_hidden"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("hidden"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(workspaceSettingsAddress, tfjsonpath.New("objects").AtMapKey("opportunities").AtMapKey("effective_hidden"), knownvalue.Bool(true)),
				},
				Check: func(*terraform.State) error {
					f.mu.Lock()
					defer f.mu.Unlock()
					if !f.accountsHidden || !f.opportunitiesHidden {
						return fmt.Errorf("expected persisted overrides to be written, got accounts=%v opportunities=%v", f.accountsHidden, f.opportunitiesHidden)
					}
					// Turning off the legacy flag must keep both hidden because persisted overrides exist.
					f.legacyFlagOn = false
					return nil
				},
			},
			{
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
		},
	})
}

func TestWorkspaceSettingsSavedPlanRejectsDriftOnIgnoredFieldWithoutOverwriting(t *testing.T) {
	f := newFakeWorkspaceSettingsAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(`
  objects = {
    accounts = {
      hidden = true
    }
    opportunities = {
      hidden = true
    }
  }
  lifecycle {
    ignore_changes = [objects.opportunities.hidden]
  }
`),
			},
			{
				// Plan an Accounts update with ignore_changes on opportunities.hidden; simulate
				// an external change to opportunities.hidden between plan and apply. Update must
				// detect the drift before issuing POST and never overwrite opportunities.hidden.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					getCount := 0
					f.onGet = func() {
						getCount++
						// First GET is Terraform's refresh before plan; second GET is Update's pre-write check.
						if getCount == 2 {
							f.accountsHidden = false
							f.opportunitiesHidden = false
							f.onGet = nil
						}
					}
				},
				Config: f.config(`
  objects = {
    accounts = {
      hidden = false
    }
    opportunities = {
      hidden = true
    }
  }
  lifecycle {
    ignore_changes = [objects.opportunities.hidden]
  }
`),
				ExpectError: regexp.MustCompile(`Workspace settings changed externally`),
			},
		},
	})

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.opportunitiesHidden {
		t.Fatalf("expected external opportunities.hidden = false not to be overwritten back to true")
	}
}
