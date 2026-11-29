package provider

import (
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
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// fakePipelineAPI mirrors the pipeline endpoints.
type fakePipelineAPI struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	// keyed by the path's object type, such as "opportunities" or "objects/project"
	pipelines map[string][]map[string]any
	nextID    int
	// records holding each stage ID
	records map[string]int
	// custom object slug to whether it is archived; once set, unlisted ones don't exist
	customObjects map[string]bool
	// answered like a backend whose definitions predate pipeline slugs
	oldDefinitions bool
	// renames the holder of a name right after refusing a create for it, like a rename landing late
	freeNameOnConflict bool
	requests           []fakeRequest
}

var (
	fakePipelineRoute    = regexp.MustCompile(`^/v1/(accounts|contacts|opportunities|objects/[^/]+)/pipelines(?:/(.+))?$`)
	fakeDefinitionsRoute = regexp.MustCompile(`^/v1/(accounts|contacts|opportunities|objects/[^/]+)/definitions$`)
)

func newFakePipelineAPI(t *testing.T) *fakePipelineAPI {
	api := &fakePipelineAPI{t: t, pipelines: map[string][]map[string]any{}, records: map[string]int{}}
	api.server = httptest.NewServer(http.HandlerFunc(api.handle))
	t.Cleanup(api.server.Close)
	return api
}

func (f *fakePipelineAPI) config(resources string) string {
	return fmt.Sprintf(`
provider "lightfield" {
  api_key  = "sk_test"
  base_url = %q
}
`, f.server.URL) + resources
}

// an edit made outside terraform
func (f *fakePipelineAPI) locked(run func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run()
}

// request lines including query parameters, writes only
func (f *fakePipelineAPI) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var lines []string
	for _, r := range f.requests {
		if r.method != http.MethodGet {
			lines = append(lines, r.method+" "+r.path)
		}
	}
	return lines
}

func (f *fakePipelineAPI) lastBody(method, path string) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if r := f.requests[i]; r.method == method && r.path == path {
			return r.body, nil
		}
	}
	return nil, fmt.Errorf("no %s %s request", method, path)
}

func (f *fakePipelineAPI) seed(objectType string, pipeline map[string]any) {
	f.nextID++
	pipeline["id"] = fmt.Sprintf("pd_%d", f.nextID)
	for _, field := range []string{"description"} {
		if _, set := pipeline[field]; !set {
			pipeline[field] = nil
		}
	}
	if _, set := pipeline["forecastEnabled"]; !set {
		pipeline["forecastEnabled"] = false
	}
	if _, set := pipeline["stages"]; !set {
		pipeline["stages"] = []any{}
	}
	f.pipelines[objectType] = append(f.pipelines[objectType], pipeline)
}

// the pipeline fields of GET definitions, as the API builds them
func (f *fakePipelineAPI) definitions(objectType string) map[string]any {
	fields := map[string]any{}
	if pipelines := f.pipelines[objectType]; len(pipelines) > 0 {
		var pipelineOptions, stageOptions []any
		for _, pipeline := range pipelines {
			option := map[string]any{"id": pipeline["id"], "label": pipeline["name"], "description": pipeline["description"]}
			if !f.oldDefinitions {
				option["slug"] = pipeline["slug"]
				option["forecastEnabled"] = pipeline["forecastEnabled"]
			}
			pipelineOptions = append(pipelineOptions, option)
			for _, stage := range pipeline["stages"].([]any) {
				owned := maps.Clone(stage.(map[string]any))
				owned["parentId"] = pipeline["id"]
				stageOptions = append(stageOptions, owned)
			}
		}
		fields["$pipeline"] = map[string]any{"valueType": "SINGLE_SELECT", "typeConfiguration": map[string]any{"options": pipelineOptions}}
		fields["$stage"] = map[string]any{"valueType": "SINGLE_SELECT", "typeConfiguration": map[string]any{"parentFieldKey": "$pipeline", "options": stageOptions}}
	}
	return map[string]any{"fieldDefinitions": fields, "relationshipDefinitions": map[string]any{}}
}

// an archived object type is reachable only where the API takes includeArchived
func (f *fakePipelineAPI) objectTypeMissing(objectType string, archivedReachable bool) bool {
	slug, custom := strings.CutPrefix(objectType, "objects/")
	archived, exists := f.customObjects[slug]
	return custom && f.customObjects != nil && (!exists || (archived && !archivedReachable))
}

func fakeCoded(w http.ResponseWriter, status int, code, message string) {
	fakeJSON(w, status, map[string]any{"error": map[string]any{"type": "conflict", "code": code, "message": message}})
}

func fakeStageIDs(pipeline map[string]any) []string {
	var ids []string
	for _, stage := range pipeline["stages"].([]any) {
		ids = append(ids, stage.(map[string]any)["id"].(string))
	}
	return ids
}

// The stage list a write leaves the pipeline with: properties left out are kept, and an ID
// the pipeline doesn't have is a new stage, which needs every required property.
func (f *fakePipelineAPI) mergeStages(objectType string, pipeline map[string]any, sent []any, forecastEnabled bool) ([]any, int, string, string) {
	owned := map[string]map[string]any{}
	if pipeline != nil {
		for _, stage := range pipeline["stages"].([]any) {
			owned[stage.(map[string]any)["id"].(string)] = stage.(map[string]any)
		}
	}
	var merged []any
	labels := map[string]bool{}
	for _, item := range sent {
		write := item.(map[string]any)
		id, _ := write["id"].(string)
		stage := map[string]any{"id": id, "description": nil, "forecastPercentage": nil}
		if existing, ok := owned[id]; ok {
			for key, value := range existing {
				stage[key] = value
			}
		} else {
			if !newPipelineStageID.MatchString(id) || len(strings.TrimPrefix(id, "opt_")) > 255 {
				return nil, 422, "", fmt.Sprintf("`%s` cannot be the ID of a new stage.", id)
			}
			for _, other := range f.pipelines[objectType] {
				if !reflect.DeepEqual(other["id"], pipelineID(pipeline)) && slices.Contains(fakeStageIDs(other), id) {
					return nil, 409, "crm.pipeline.stage_id_taken", fmt.Sprintf("Stage %s already exists on this record type's Stage definition; choose another ID", id)
				}
			}
			for _, required := range []string{"label", "color", "icon", "category"} {
				if _, set := write[required]; !set {
					return nil, 422, "", "Invalid Pipeline Stage: " + required + " is required"
				}
			}
		}
		for key, value := range write {
			stage[key] = value
		}
		label := trimLikeAPI(stage["label"].(string))
		if label == "" || labels[strings.ToLower(label)] {
			return nil, 422, "", fmt.Sprintf("Duplicate option label: %q", label)
		}
		labels[strings.ToLower(label)] = true
		stage["label"] = label
		if !forecastEnabled && stage["forecastPercentage"] != nil {
			if _, set := write["forecastPercentage"]; set {
				return nil, 422, "", "Cannot set a Stage forecast value when forecasting is disabled"
			}
			stage["forecastPercentage"] = nil
		}
		merged = append(merged, stage)
	}
	if merged == nil {
		merged = []any{}
	}
	return merged, 0, "", ""
}

func pipelineID(pipeline map[string]any) any {
	if pipeline == nil {
		return nil
	}
	return pipeline["id"]
}

func (f *fakePipelineAPI) nameHolder(objectType, name string, except map[string]any) map[string]any {
	for _, other := range f.pipelines[objectType] {
		if !reflect.DeepEqual(other["id"], pipelineID(except)) && strings.EqualFold(other["name"].(string), name) {
			return other
		}
	}
	return nil
}

func (f *fakePipelineAPI) handle(w http.ResponseWriter, r *http.Request) {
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
	line := r.URL.Path
	if r.URL.RawQuery != "" {
		line += "?" + r.URL.RawQuery
	}
	f.requests = append(f.requests, fakeRequest{r.Method, line, body})

	if r.URL.Path == "/v1/objects" {
		objects := []any{}
		for _, objectType := range slices.Sorted(maps.Keys(f.pipelines)) {
			if slug, custom := strings.CutPrefix(objectType, "objects/"); custom {
				objects = append(objects, map[string]any{"objectType": slug})
			}
		}
		fakeJSON(w, 200, map[string]any{"object": "list", "data": objects, "totalCount": len(objects)})
		return
	}
	includeArchived := r.URL.Query().Get("includeArchived") == "true"
	if slug, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v1/objects/"), "/settings"); ok && r.Method == http.MethodGet {
		if f.objectTypeMissing("objects/"+slug, includeArchived) {
			fakeError(w, 404, fmt.Sprintf("No custom object type '%s' found.", slug))
			return
		}
		fakeJSON(w, 200, map[string]any{"id": "objdef_" + slug, "slug": slug, "labelSingular": slug, "archived": f.customObjects[slug]})
		return
	}
	if definitions := fakeDefinitionsRoute.FindStringSubmatch(r.URL.Path); definitions != nil && r.Method == http.MethodGet {
		if f.objectTypeMissing(definitions[1], includeArchived) {
			fakeError(w, 404, fmt.Sprintf("No object type '%s' found.", definitions[1]))
			return
		}
		fakeJSON(w, 200, f.definitions(definitions[1]))
		return
	}
	route := fakePipelineRoute.FindStringSubmatch(r.URL.Path)
	if route == nil {
		fakeError(w, 404, "No resource found in 'opportunities' with ID 'pipelines'.")
		return
	}
	objectType, key := route[1], route[2]
	// reads and deletes reach an archived object's pipelines; creates and updates don't
	if f.objectTypeMissing(objectType, r.Method != http.MethodPost) {
		fakeError(w, 404, fmt.Sprintf("No object type '%s' found.", objectType))
		return
	}
	dryRun := r.URL.Query().Get("dryRun") == "true"
	var pipeline map[string]any
	for _, candidate := range f.pipelines[objectType] {
		if candidate["id"] == key || candidate["slug"] == key {
			pipeline = candidate
		}
	}
	if key != "" && pipeline == nil {
		fakeError(w, 404, fmt.Sprintf("No pipeline '%s' found on '%s'.", key, objectType))
		return
	}
	held := func(ids []string) int {
		count := 0
		for _, id := range ids {
			count += f.records[id]
		}
		return count
	}

	switch {
	case r.Method == http.MethodPost && key == "":
		if message := unexpectedKey(body, "slug", "name", "description", "forecastEnabled", "stages"); message != "" {
			fakeError(w, 400, message)
			return
		}
		if description, sent := body["description"].(string); sent && trimLikeAPI(description) == "" {
			fakeError(w, 422, "`description` cannot be empty or only whitespace. Send null to clear it.")
			return
		}
		name := trimLikeAPI(fmt.Sprint(body["name"]))
		slug, chosen := body["slug"].(string)
		if !chosen {
			slug = strings.ReplaceAll(strings.ToLower(name), " ", "-")
		}
		for _, other := range f.pipelines[objectType] {
			if chosen && other["slug"] == slug {
				fakeCoded(w, 409, "crm.pipeline.slug_taken", fmt.Sprintf("Pipeline slug %q is already in use", slug))
				return
			}
		}
		if holder := f.nameHolder(objectType, name, nil); holder != nil {
			fakeCoded(w, 409, "crm.pipeline.name_taken", fmt.Sprintf("Duplicate Pipeline name: %q", name))
			if f.freeNameOnConflict {
				holder["name"] = name + " (old)"
			}
			return
		}
		forecastEnabled, _ := body["forecastEnabled"].(bool)
		sent, _ := body["stages"].([]any)
		stages, status, code, message := f.mergeStages(objectType, nil, sent, forecastEnabled)
		if status != 0 {
			fakeCoded(w, status, code, message)
			return
		}
		created := map[string]any{"slug": slug, "name": name, "description": body["description"], "forecastEnabled": forecastEnabled, "stages": stages}
		f.seed(objectType, created)
		fakeJSON(w, 201, created)

	case r.Method == http.MethodPost:
		if message := unexpectedKey(body, "name", "description", "forecastEnabled", "stages"); message != "" {
			fakeError(w, 400, message)
			return
		}
		next := map[string]any{}
		for field, value := range pipeline {
			next[field] = value
		}
		if value, sent := body["name"]; sent {
			name := trimLikeAPI(fmt.Sprint(value))
			if f.nameHolder(objectType, name, pipeline) != nil {
				fakeCoded(w, 409, "crm.pipeline.name_taken", fmt.Sprintf("Duplicate Pipeline name: %q", name))
				return
			}
			next["name"] = name
		}
		if value, sent := body["description"]; sent {
			next["description"] = value
		}
		if value, sent := body["forecastEnabled"]; sent {
			next["forecastEnabled"] = value
		}
		sent, replacing := body["stages"].([]any)
		if !replacing {
			sent = pipeline["stages"].([]any)
			if next["forecastEnabled"] == false {
				// turning forecasting off clears every stage forecast
				sent = nil
				for _, stage := range pipeline["stages"].([]any) {
					sent = append(sent, map[string]any{"id": stage.(map[string]any)["id"], "forecastPercentage": nil})
				}
			}
		}
		stages, status, code, message := f.mergeStages(objectType, pipeline, sent, next["forecastEnabled"].(bool))
		if status != 0 {
			fakeCoded(w, status, code, message)
			return
		}
		next["stages"] = stages
		var removed []string
		for _, id := range fakeStageIDs(pipeline) {
			if !slices.Contains(fakeStageIDs(next), id) {
				removed = append(removed, id)
			}
		}
		if len(removed) > 0 && r.URL.Query().Get("force") != "true" {
			fakeError(w, http.StatusConflict, "Stage removal requires force=true.")
			return
		}
		if dryRun {
			fakeJSON(w, 200, map[string]any{"affectedRecordCount": held(removed)})
			return
		}
		for _, id := range removed {
			delete(f.records, id)
		}
		for field, value := range next {
			pipeline[field] = value
		}
		fakeJSON(w, 200, pipeline)

	case r.Method == http.MethodDelete:
		ids := fakeStageIDs(pipeline)
		count := held(ids)
		if !dryRun {
			for _, id := range ids {
				delete(f.records, id)
			}
			f.pipelines[objectType] = slices.DeleteFunc(f.pipelines[objectType], func(p map[string]any) bool { return p["id"] == pipeline["id"] })
		}
		fakeJSON(w, 200, map[string]any{"affectedRecordCount": count})

	default:
		fakeError(w, 404, "No API route found")
	}
}

const pipelineAddress = "lightfield_pipeline.renewals"

func pipelineResourceConfig(body string) string {
	return `
resource "lightfield_pipeline" "renewals" {
  object_type = "$opportunity"
` + body + `
}
`
}

func fakeStage(id, label string, extra string) string {
	return fmt.Sprintf(`{ id = %q, label = %q, color = "BLUE", icon = "ACTIVE", category = "ACTIVE"%s }`, id, label, extra)
}

func expectPipelineAttr(name string, value knownvalue.Check) statecheck.StateCheck {
	return statecheck.ExpectKnownValue(pipelineAddress, tfjsonpath.New(name), value)
}

func expectStageIDs(ids ...string) statecheck.StateCheck {
	checks := make([]knownvalue.Check, len(ids))
	for i, id := range ids {
		checks[i] = knownvalue.ObjectPartial(map[string]knownvalue.Check{"id": knownvalue.StringExact(id)})
	}
	return expectPipelineAttr("stages", knownvalue.ListExact(checks))
}

func TestPipelineLifecycle(t *testing.T) {
	f := newFakePipelineAPI(t)
	const openID = "opt_01AB23CD-4567-489A-8ABC-0123456789EF"
	open, won := fakeStage(openID, "Open", ""), fakeStage("opt_won", "Won", "")
	onlyKeys := func(body map[string]any, keys ...string) error {
		for key := range body {
			if !slices.Contains(keys, key) {
				return fmt.Errorf("update sent %q, want only %v: %v", key, keys, body)
			}
		}
		return nil
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: f.config(pipelineResourceConfig(`
  slug   = "renewals"
  name   = "Renewals"
  stages = [` + open + `, ` + won + `]
`)),
				ConfigStateChecks: []statecheck.StateCheck{
					expectPipelineAttr("id", knownvalue.StringExact("pd_1")),
					expectPipelineAttr("slug", knownvalue.StringExact("renewals")),
					expectPipelineAttr("description", knownvalue.Null()),
					expectPipelineAttr("forecast_enabled", knownvalue.Bool(false)),
					expectStageIDs(openID, "opt_won"),
				},
				Check: func(*terraform.State) error {
					created, err := f.lastBody(http.MethodPost, "/v1/opportunities/pipelines")
					if err != nil {
						return err
					}
					if created["slug"] != "renewals" || created["name"] != "Renewals" || len(created["stages"].([]any)) != 2 {
						return fmt.Errorf("unexpected create body: %v", created)
					}
					return nil
				},
			},
			{
				// a rename leaves the stages alone
				Config: f.config(pipelineResourceConfig(`
  slug   = "renewals"
  name   = "Renewals 2027"
  stages = [` + open + `, ` + won + `]
`)),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(pipelineAddress, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					updated, err := f.lastBody(http.MethodPost, "/v1/opportunities/pipelines/pd_1")
					if err != nil {
						return err
					}
					return onlyKeys(updated, "name")
				},
			},
			{
				// reorder, relabel, add and remove stages; forecasting on
				Config: f.config(pipelineResourceConfig(`
  slug             = "renewals"
  name             = "Renewals 2027"
  description      = "Existing customers"
  forecast_enabled = true
  stages = [
    ` + fakeStage("opt_won", "Closed won", `, forecast_percentage = 100`) + `,
    ` + fakeStage("opt_opt_review", "In review", `, description = "Legal", forecast_percentage = 62.5`) + `,
  ]
`)),
				ConfigStateChecks: []statecheck.StateCheck{
					expectPipelineAttr("id", knownvalue.StringExact("pd_1")),
					expectPipelineAttr("description", knownvalue.StringExact("Existing customers")),
					expectStageIDs("opt_won", "opt_opt_review"),
				},
				Check: func(*terraform.State) error {
					updated, err := f.lastBody(http.MethodPost, "/v1/opportunities/pipelines/pd_1?force=true")
					if err != nil {
						return err
					}
					if err := onlyKeys(updated, "description", "forecastEnabled", "stages"); err != nil {
						return err
					}
					first := updated["stages"].([]any)[0].(map[string]any)
					// every property goes out, null included, so nothing is left to what the pipeline had
					if len(first) != 7 || first["description"] != nil || first["label"] != "Closed won" {
						return fmt.Errorf("stage wasn't sent whole: %v", first)
					}
					return nil
				},
			},
			{
				// forecasting off, description cleared
				Config: f.config(pipelineResourceConfig(`
  slug   = "renewals"
  name   = "Renewals 2027"
  stages = [` + fakeStage("opt_won", "Closed won", "") + `, ` + fakeStage("opt_opt_review", "In review", "") + `]
`)),
				ConfigStateChecks: []statecheck.StateCheck{
					expectPipelineAttr("description", knownvalue.Null()),
					expectPipelineAttr("forecast_enabled", knownvalue.Bool(false)),
				},
			},
			{ResourceName: pipelineAddress, ImportState: true, ImportStateId: "$opportunity/renewals", ImportStateVerify: true},
			{ResourceName: pipelineAddress, ImportState: true, ImportStateId: "$opportunity/pd_1", ImportStateVerify: true},
			{
				Config: f.config(pipelineResourceConfig(`
  slug   = "renewals"
  name   = "Renewals 2027"
  stages = []
`)),
				ResourceName: pipelineAddress, ImportState: true, ImportStateId: "$opportunity/missing",
				ExpectError: regexp.MustCompile(`Nothing to import`),
			},
			{
				Config: f.config(pipelineResourceConfig(`
  slug   = "renewals"
  name   = "Renewals 2027"
  stages = []
`)),
				ResourceName: pipelineAddress, ImportState: true, ImportStateId: "renewals",
				ExpectError: regexp.MustCompile(`Invalid import ID`),
			},
			{
				Config: f.config(""),
				Check: func(*terraform.State) error {
					if left := len(f.pipelines["opportunities"]); left != 0 {
						return fmt.Errorf("destroy left %d pipeline(s)", left)
					}
					return nil
				},
			},
		},
	})
}

func TestPipelineRejectsInvalidConfig(t *testing.T) {
	f := newFakePipelineAPI(t)
	stage := fakeStage("opt_open", "Open", "")
	cases := map[string]string{
		"blank name":                `name = "  "` + "\n  stages = []",
		"padded name":               `name = " Renewals"` + "\n  stages = []",
		"slug shape":                `slug = "Renewals_1"` + "\n  name = \"Renewals\"\n  stages = []",
		"no stages attribute":       `name = "Renewals"`,
		"stage id prefix":           `name = "Renewals"` + "\n  stages = [" + fakeStage("open", "Open", "") + "]",
		"duplicate stage id":        `name = "Renewals"` + "\n  stages = [" + stage + ", " + fakeStage("opt_open", "Other", "") + "]",
		"duplicate label":           `name = "Renewals"` + "\n  stages = [" + stage + ", " + fakeStage("opt_other", "OPEN", "") + "]",
		"padded label":              `name = "Renewals"` + "\n  stages = [" + fakeStage("opt_open", "Open ", "") + "]",
		"forecast while off":        `name = "Renewals"` + "\n  stages = [" + fakeStage("opt_open", "Open", ", forecast_percentage = 50") + "]",
		"forecast over 100":         `name = "Renewals"` + "\n  forecast_enabled = true\n  stages = [" + fakeStage("opt_open", "Open", ", forecast_percentage = 101") + "]",
		"unknown color":             `name = "Renewals"` + "\n  stages = [" + strings.Replace(stage, "BLUE", "TEAL", 1) + "]",
		"missing category":          `name = "Renewals"` + "\n  stages = [{ id = \"opt_open\", label = \"Open\", color = \"BLUE\", icon = \"ACTIVE\" }]",
		"new stage id case":         `name = "Renewals"` + "\n  stages = [" + fakeStage("opt_Open", "Open", "") + "]",
		"new stage id hyphens":      `name = "Renewals"` + "\n  stages = [" + fakeStage("opt_a--b", "Open", "") + "]",
		"invalid uppercase UUID":    `name = "Renewals"` + "\n  stages = [" + fakeStage("opt_01AB23CD-4567-489A-7ABC-0123456789EF", "Open", "") + "]",
		"$ slug on create":          `slug = "$mine"` + "\n  name = \"Renewals\"\n  stages = []",
		"blank description":         `name = "Renewals"` + "\n  description = \"\"\n  stages = []",
		"blank stage description":   `name = "Renewals"` + "\n  stages = [" + fakeStage("opt_open", "Open", `, description = " "`) + "]",
		"label over 255 characters": `name = "Renewals"` + "\n  stages = [" + fakeStage("opt_open", strings.Repeat("é", 256), "") + "]",
	}
	for label, body := range cases {
		t.Run(label, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps:                    []resource.TestStep{{Config: f.config(pipelineResourceConfig(body)), PlanOnly: true, ExpectError: regexp.MustCompile(`Error`)}},
			})
		})
	}
	if writes := f.writes(); len(writes) != 0 {
		t.Fatalf("invalid config reached the API: %v", writes)
	}
}

func TestPipelineReadsThroughTheDefinitions(t *testing.T) {
	f := newFakePipelineAPI(t)
	config := f.config(pipelineResourceConfig(`
  name   = "Renewals"
  stages = [` + fakeStage("opt_open", "Open", "") + `, ` + fakeStage("opt_won", "Won", "") + `]
`))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				// derived from the name when the config has none
				ConfigStateChecks: []statecheck.StateCheck{expectPipelineAttr("slug", knownvalue.StringExact("renewals"))},
			},
			{
				// definitions without pipeline slugs must not read as a renamed or vanished pipeline
				PreConfig:   func() { f.locked(func() { f.oldDefinitions = true }) },
				Config:      config,
				ExpectError: regexp.MustCompile(`Unable to read pipeline`),
			},
			{
				PreConfig: func() { f.locked(func() { f.oldDefinitions = false }) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// reordered and relabelled in the app
				PreConfig: func() {
					f.locked(func() {
						stages := f.pipelines["opportunities"][0]["stages"].([]any)
						slices.Reverse(stages)
						stages[0].(map[string]any)["label"] = "Closed"
					})
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(pipelineAddress, plancheck.ResourceActionUpdate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{expectStageIDs("opt_open", "opt_won")},
				Check: func(*terraform.State) error {
					// Reordering and relabelling may not confirm deletion of stages added since the plan.
					_, err := f.lastBody(http.MethodPost, "/v1/opportunities/pipelines/pd_1")
					return err
				},
			},
			{
				// deleted in the app
				PreConfig: func() { f.locked(func() { f.pipelines["opportunities"] = nil }) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(pipelineAddress, plancheck.ResourceActionCreate),
				}},
				ConfigStateChecks: []statecheck.StateCheck{expectPipelineAttr("id", knownvalue.StringExact("pd_2"))},
			},
		},
	})
}

func TestPipelineWaitsForAFreedName(t *testing.T) {
	f := newFakePipelineAPI(t)
	f.seed("opportunities", map[string]any{"slug": "old", "name": "renewals"})
	f.freeNameOnConflict = true
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: f.config(pipelineResourceConfig(`
  name   = "Renewals"
  stages = []
`)),
			ConfigStateChecks: []statecheck.StateCheck{expectPipelineAttr("id", knownvalue.StringExact("pd_2"))},
			Check: func(*terraform.State) error {
				if writes := f.writes(); len(writes) != 2 {
					return fmt.Errorf("want one refused create and one retry, got %v", writes)
				}
				return nil
			},
		}},
	})
}

func TestPipelineTakenSlugPointsToImport(t *testing.T) {
	f := newFakePipelineAPI(t)
	f.seed("opportunities", map[string]any{"slug": "renewals", "name": "Something else"})
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: f.config(pipelineResourceConfig(`
  slug   = "renewals"
  name   = "Renewals"
  stages = []
`)),
			ExpectError: regexp.MustCompile(`(?s)already in use.*terraform\s+import`),
		}},
	})
}

// a taken stage ID on another pipeline of the same object type
func TestPipelineTakenStageID(t *testing.T) {
	f := newFakePipelineAPI(t)
	f.seed("opportunities", map[string]any{"slug": "new-business", "name": "New business", "stages": []any{
		map[string]any{"id": "opt_open", "label": "Open", "description": nil, "color": "BLUE", "icon": "ACTIVE", "category": "ACTIVE", "forecastPercentage": nil},
	}})
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: f.config(pipelineResourceConfig(`
  name   = "Renewals"
  stages = [` + fakeStage("opt_open", "Open", "") + `]
`)),
			ExpectError: regexp.MustCompile(`(?s)opt_open already exists.*Held by the pipeline "New business"`),
		}},
	})
}

func TestPipelineCountsRecordsBeforeClearingThem(t *testing.T) {
	f := newFakePipelineAPI(t)
	open, won := fakeStage("opt_open", "Open", ""), fakeStage("opt_won", "Won", "")
	const one = "/v1/opportunities/pipelines/pd_1"
	// each destructive write is preceded by its dry run, and a dry run changes nothing
	follows := func(write, preview string) error {
		writes := f.writes()
		last := slices.Index(writes, write)
		dry := slices.Index(writes, preview)
		if dry < 0 || last < dry {
			return fmt.Errorf("want %q after its dry run, got %v", write, writes)
		}
		return nil
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: f.config(pipelineResourceConfig("name   = \"Renewals\"\n  stages = [" + open + ", " + won + "]"))},
			{
				PreConfig: func() { f.locked(func() { f.records["opt_open"], f.records["opt_won"] = 3, 4 }) },
				Config:    f.config(pipelineResourceConfig("name   = \"Renewals\"\n  stages = [" + won + "]")),
				Check: func(*terraform.State) error {
					if f.records["opt_won"] != 4 || f.records["opt_open"] != 0 {
						return fmt.Errorf("unexpected records after stage removal: %v", f.records)
					}
					return follows("POST "+one+"?force=true", "POST "+one+"?dryRun=true&force=true")
				},
			},
			{
				// terraform can decide on a delete the plan never showed (-replace, taint), so the delete checks too
				Config:      f.config(""),
				ExpectError: regexp.MustCompile(`(?s)Pipeline has records.*4 record`),
			},
			{
				Config: f.config(pipelineResourceConfig("name   = \"Renewals\"\n  force_destroy = true\n  stages = [" + won + "]")),
				Check: func(*terraform.State) error {
					if f.records["opt_won"] != 4 || len(f.pipelines["opportunities"]) != 1 {
						return fmt.Errorf("the refused destroy changed something: %v %v", f.records, f.pipelines)
					}
					if writes := f.writes(); writes[len(writes)-1] != "DELETE "+one+"?dryRun=true" {
						return fmt.Errorf("force_destroy alone reached the API: %v", writes)
					}
					return nil
				},
			},
			{
				Config: f.config(""),
				Check: func(*terraform.State) error {
					if len(f.pipelines["opportunities"]) != 0 {
						return fmt.Errorf("pipeline wasn't deleted")
					}
					return follows("DELETE "+one, "DELETE "+one+"?dryRun=true")
				},
			},
		},
	})
}

// a 409/422 is the API refusing the change, which the real write would get too; other failures only leave the count unknown
func TestPipelineDryRunTellsARefusalFromAnUnknownCount(t *testing.T) {
	for _, c := range []struct {
		status  int
		body    string
		known   bool
		refused bool
	}{
		{200, `{"affectedRecordCount":3}`, true, false},
		{409, `{"error":{"message":"taken"}}`, false, true},
		{422, `{"error":{"message":"used in validation rules"}}`, false, true},
		{500, `{"error":{"message":"boom"}}`, false, false},
		{200, `{}`, false, false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		client := newAPIClient(option.WithBaseURL(server.URL), option.WithAPIKey("sk_test"), option.WithMaxRetries(0))
		count, known, refused := affectedRecords(t.Context(), pipelineUpdate(client, "$opportunity", "pd_1"), map[string]any{})
		server.Close()
		if known != c.known || (refused != nil) != c.refused || (c.known && count != 3) {
			t.Errorf("%d %s: got count %d, known %v, refused %v", c.status, c.body, count, known, refused)
		}
	}
}

// IDs stored before the API settled on a shape stay usable; only new ones are held to it
func TestPipelineKeepsLegacyStageIDs(t *testing.T) {
	f := newFakePipelineAPI(t)
	f.seed("opportunities", map[string]any{"slug": "$default-pipeline", "name": "Default", "description": "", "stages": []any{
		map[string]any{"id": "opt_Legacy.ID", "label": "Lead", "description": "", "color": "GRAY", "icon": "BACKLOG", "category": "ACTIVE", "forecastPercentage": nil},
	}})
	config := func(stages string) string {
		return f.config(`
import {
  to = lightfield_pipeline.renewals
  id = "$opportunity/$default-pipeline"
}
` + pipelineResourceConfig(`
  slug   = "$default-pipeline"
  name   = "`+strings.Repeat("é", 255)+`"
  stages = [`+stages+`]
`))
	}
	legacy := `{ id = "opt_Legacy.ID", label = "Qualified lead", color = "GRAY", icon = "BACKLOG", category = "ACTIVE" }`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config(legacy),
				ConfigStateChecks: []statecheck.StateCheck{
					expectPipelineAttr("id", knownvalue.StringExact("pd_1")),
					// "" read as none
					expectPipelineAttr("description", knownvalue.Null()),
					expectStageIDs("opt_Legacy.ID"),
				},
			},
			{
				Config:      config(legacy + `, ` + fakeStage("opt_New.ID", "New", "")),
				ExpectError: regexp.MustCompile(`Not a valid ID for a new stage`),
			},
		},
	})
}

func TestPipelineObjectTypeIsCheckedAtPlan(t *testing.T) {
	f := newFakePipelineAPI(t)
	for _, objectType := range []string{"$task", "Bad Type", ""} {
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testProviderFactories,
			Steps: []resource.TestStep{{
				Config:      f.config(fmt.Sprintf("resource \"lightfield_pipeline\" \"renewals\" {\n  object_type = %q\n  name = \"Renewals\"\n  stages = []\n}\n", objectType)),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Not an object type with pipelines`),
			}},
		})
	}
}

func customObjectPipelineConfig(f *fakePipelineAPI) string {
	return f.config(`
resource "lightfield_pipeline" "renewals" {
  object_type = "project"
  name        = "Renewals"
  stages      = []
}
`)
}

// the API still lists and deletes an archived object's pipelines, which come back if it's restored
func TestPipelineOfAnArchivedObjectType(t *testing.T) {
	f := newFakePipelineAPI(t)
	f.customObjects = map[string]bool{"project": false}
	config := customObjectPipelineConfig(f)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() { f.locked(func() { f.customObjects["project"] = true }) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				Config: f.config(""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(pipelineAddress, plancheck.ResourceActionDestroy),
				}},
				Check: func(*terraform.State) error {
					if remaining := f.pipelines["objects/project"]; len(remaining) > 0 {
						return fmt.Errorf("want the pipeline deleted, got %v", remaining)
					}
					return nil
				},
			},
		},
	})
}

// an uncoded 404 could as well be a route that isn't there, so it mustn't drop state
func TestPipelineKeepsStateWhenItsObjectTypeIsUnreadable(t *testing.T) {
	f := newFakePipelineAPI(t)
	f.customObjects = map[string]bool{"project": false}
	config := customObjectPipelineConfig(f)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig:   func() { f.locked(func() { delete(f.customObjects, "project") }) },
				Config:      config,
				ExpectError: regexp.MustCompile(`.`),
			},
			{
				PreConfig: func() { f.locked(func() { f.customObjects["project"] = false }) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}
