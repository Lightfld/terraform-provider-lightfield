package provider

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Lightfld/lightfield-go/option"
)

// each operation has to reach the endpoint it names, with the provider's own body and the raw answer back
func TestSDKCallsReachTheirEndpoints(t *testing.T) {
	var request, sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		request, sent = r.Method+" "+r.URL.RequestURI(), string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answer":true}`))
	}))
	defer server.Close()
	client := newAPIClient(option.WithBaseURL(server.URL), option.WithAPIKey("sk_test"), option.WithMaxRetries(0))
	body := map[string]any{"name": "x", "description": nil}

	for _, c := range []struct {
		call sdkCall
		body any
		want string
	}{
		{definitionsRead(client, "$account"), nil, "GET /v1/accounts/definitions?includeArchived=true"},
		{definitionsRead(client, "$contact"), nil, "GET /v1/contacts/definitions?includeArchived=true"},
		{definitionsRead(client, "$opportunity"), nil, "GET /v1/opportunities/definitions?includeArchived=true"},
		{definitionsRead(client, "partner"), nil, "GET /v1/objects/partner/definitions?includeArchived=true"},
		{definitionsWrite(client, "$account"), body, "POST /v1/accounts/definitions"},
		{definitionsWrite(client, "$contact"), body, "POST /v1/contacts/definitions"},
		{definitionsWrite(client, "$opportunity"), body, "POST /v1/opportunities/definitions"},
		{definitionsWrite(client, "partner"), body, "POST /v1/objects/partner/definitions"},
		{pipelineCreate(client, "$account"), body, "POST /v1/accounts/pipelines"},
		{pipelineCreate(client, "$contact"), body, "POST /v1/contacts/pipelines"},
		{pipelineCreate(client, "$opportunity"), body, "POST /v1/opportunities/pipelines"},
		{pipelineCreate(client, "partner"), body, "POST /v1/objects/partner/pipelines"},
		{pipelineUpdate(client, "$account", "pd_1"), body, "POST /v1/accounts/pipelines/pd_1"},
		{pipelineUpdate(client, "$contact", "pd_1"), body, "POST /v1/contacts/pipelines/pd_1"},
		{pipelineUpdate(client, "$opportunity", "$default-pipeline"), body, "POST /v1/opportunities/pipelines/$default-pipeline"},
		{pipelineUpdate(client, "partner", "pd_1"), body, "POST /v1/objects/partner/pipelines/pd_1"},
		{pipelineDelete(client, "$account", "pd_1"), nil, "DELETE /v1/accounts/pipelines/pd_1"},
		{pipelineDelete(client, "$contact", "pd_1"), nil, "DELETE /v1/contacts/pipelines/pd_1"},
		{pipelineDelete(client, "$opportunity", "pd_1"), nil, "DELETE /v1/opportunities/pipelines/pd_1"},
		{pipelineDelete(client, "partner", "pd_1"), nil, "DELETE /v1/objects/partner/pipelines/pd_1"},
		{objectTypesList(client), nil, "GET /v1/objects"},
		{objectTypeSettings(client, "partner"), nil, "GET /v1/objects/partner/settings?includeArchived=true"},
		{objectTypeCreate(client), body, "POST /v1/objects"},
		{objectTypeUpdate(client, "partner"), body, "POST /v1/objects/partner/settings"},
		{objectTypeArchive(client, "partner"), nil, "DELETE /v1/objects/partner"},
		{automationCreate(client), body, "POST /v1/automations"},
		{automationRead(client, "aut_1"), nil, "GET /v1/automations/aut_1"},
		{automationUpdate(client, "aut_1"), body, "POST /v1/automations/aut_1"},
		{automationPause(client, "aut_1"), nil, "POST /v1/automations/aut_1/pause"},
		{automationResume(client, "aut_1"), nil, "POST /v1/automations/aut_1/resume"},
		{automationDelete(client, "aut_1"), nil, "DELETE /v1/automations/aut_1"},
		{automationsPage(client, 25, 50), nil, "GET /v1/automations?limit=25&offset=50"},
		{untypedGet(client, "v1/groups"), nil, "GET /v1/groups"},
		{untypedPost(client, "v1/groups/grp_1"), body, "POST /v1/groups/grp_1"},
	} {
		raw, err := c.call.send(t.Context(), c.body)
		if err != nil || string(raw) != `{"answer":true}` {
			t.Errorf("%s: got %q, %v", c.want, raw, err)
		}
		if request != c.want {
			t.Errorf("got %s, want %s", request, c.want)
		}
		// the typed methods' own (empty) parameters must not replace or add to what the provider sends
		if c.body != nil && sent != `{"description":null,"name":"x"}` {
			t.Errorf("%s: sent %s", c.want, sent)
		}
	}

	// a dry run rides along as a query parameter
	if _, err := pipelineDelete(client, "partner", "pd_1").send(t.Context(), nil, option.WithQuery("dryRun", "true")); err != nil || request != "DELETE /v1/objects/partner/pipelines/pd_1?dryRun=true" {
		t.Errorf("got %s, %v", request, err)
	}
}

func TestCheckObjectType(t *testing.T) {
	for _, objectType := range []string{"$account", "$contact", "$opportunity", "my-custom-object"} {
		if err := checkObjectType(objectType); err != nil {
			t.Errorf("%s: %v", objectType, err)
		}
	}
	for _, objectType := range []string{"", "$task", "$member", "Bad Type"} {
		if checkObjectType(objectType) == nil {
			t.Errorf("%q: expected an error", objectType)
		}
	}
}

func TestValidationIssueLines(t *testing.T) {
	issues := `[{"origin":"string","code":"invalid_format","path":["id"],"message":"A new Stage ID must be lowercase"}]`
	for message, want := range map[string][]string{
		issues:                              {"id: A new Stage ID must be lowercase"},
		"Invalid Pipeline Stage: " + issues: {"Invalid Pipeline Stage:", "id: A new Stage ID must be lowercase"},
		"Stage [x] is not valid":            nil,
		"plain":                             nil,
	} {
		if got := validationIssueLines(message); !slices.Equal(got, want) {
			t.Errorf("%q: got %q, want %q", message, got, want)
		}
	}
}

func TestUnparsedAPIErrorLeavesOutBodyAndQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("TypeError: secret stack trace"))
	}))
	defer server.Close()
	client := newAPIClient(option.WithBaseURL(server.URL), option.WithAPIKey("sk_test"), option.WithMaxRetries(0))

	_, err := untypedGet(client, "v1/members").send(t.Context(), nil, option.WithQuery("$email", "alice@example.com"))
	described := describeAPIError(err)
	if strings.Contains(described.Error(), "secret") || strings.Contains(described.Error(), "alice") {
		t.Errorf("leaked the body or query: %s", described)
	}
	if statusOf(described) != http.StatusInternalServerError {
		t.Errorf("the API error should stay reachable: %v", described)
	}
}

func TestCachedGetSharesOneFetchPerKey(t *testing.T) {
	var lock sync.Mutex
	hits := map[string]int{}
	slowArrived, releaseSlow := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		hits[r.URL.Path]++
		lock.Unlock()
		if r.URL.Path == "/v1/slow" {
			close(slowArrived)
			<-releaseSlow
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	client := newAPIClient(option.WithBaseURL(server.URL), option.WithAPIKey("sk_test"), option.WithMaxRetries(0))

	var readers sync.WaitGroup
	for range 5 {
		readers.Go(func() {
			if _, err := client.cachedGet(t.Context(), "slow", untypedGet(client, "v1/slow")); err != nil {
				t.Error(err)
			}
		})
	}
	<-slowArrived
	// another key doesn't wait on the slow fetch
	if _, err := client.cachedGet(t.Context(), "fast", untypedGet(client, "v1/fast")); err != nil {
		t.Fatal(err)
	}
	close(releaseSlow)
	readers.Wait()
	if hits["/v1/slow"] != 1 {
		t.Errorf("fetched %d times", hits["/v1/slow"])
	}
}
