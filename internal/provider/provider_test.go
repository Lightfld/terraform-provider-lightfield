package provider

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

func configureProvider(ctx context.Context, terraformVersion string, apiKey, baseURL tftypes.Value) *provider.ConfigureResponse {
	p := New("test")()
	var schemaResp provider.SchemaResponse
	p.Schema(ctx, provider.SchemaRequest{}, &schemaResp)
	raw := tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), map[string]tftypes.Value{"api_key": apiKey, "base_url": baseURL})
	resp := &provider.ConfigureResponse{}
	p.Configure(ctx, provider.ConfigureRequest{TerraformVersion: terraformVersion, Config: tfsdk.Config{Schema: schemaResp.Schema, Raw: raw}}, resp)
	return resp
}

func TestConfigureReplacesUserAgentAndLogsRequests(t *testing.T) {
	var userAgents []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userAgents = r.Header.Values("User-Agent")
		fakeJSON(w, 200, map[string]any{"active": true, "scopes": []string{}, "subjectType": "workspace", "tokenType": "api_key"})
	}))
	defer server.Close()
	var logs bytes.Buffer
	ctx := tflogtest.RootLogger(t.Context(), &logs)

	resp := configureProvider(ctx, "1.14.0", tftypes.NewValue(tftypes.String, "sk_test"), tftypes.NewValue(tftypes.String, server.URL))
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if want := []string{"terraform-provider-lightfield/test Terraform/1.14.0"}; !slices.Equal(userAgents, want) {
		t.Errorf("got User-Agent %q, want %q", userAgents, want)
	}
	entries, err := tflogtest.MultilineJSONDecode(&logs)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(entries, func(entry map[string]any) bool {
		return entry["path"] == "/v1/auth/validate" && entry["status"] == float64(200)
	}) {
		t.Errorf("no log entry for the validate request: %v", entries)
	}
}

func TestRequestLogLeavesOutQuery(t *testing.T) {
	var logs bytes.Buffer
	ctx := tflogtest.RootLogger(t.Context(), &logs)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://api.lightfield.app/v1/members?%24email=alice%40example.com", nil)
	req.Header.Set("Authorization", "Bearer sk_secret")
	_, _ = logRequest(req, func(*http.Request) (*http.Response, error) { return &http.Response{StatusCode: 200}, nil })
	if strings.Contains(logs.String(), "alice") || strings.Contains(logs.String(), "sk_secret") {
		t.Errorf("logged the query or headers: %s", logs.String())
	}
	entries, err := tflogtest.MultilineJSONDecode(&logs)
	if err != nil || len(entries) != 1 || entries[0]["path"] != "/v1/members" || entries[0]["method"] != "GET" {
		t.Errorf("got %v, %v", entries, err)
	}
}

func TestUnknownProviderConfigIsAnAttributeError(t *testing.T) {
	unknown := tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
	for attribute, config := range map[string][2]tftypes.Value{
		"api_key":  {unknown, tftypes.NewValue(tftypes.String, nil)},
		"base_url": {tftypes.NewValue(tftypes.String, "sk_test"), unknown},
	} {
		resp := configureProvider(t.Context(), "", config[0], config[1])
		errs := resp.Diagnostics.Errors()
		if len(errs) != 1 {
			t.Fatalf("%s: got %v", attribute, errs)
		}
		if withPath, ok := errs[0].(diag.DiagnosticWithPath); !ok || !withPath.Path().Equal(path.Root(attribute)) {
			t.Errorf("%s: error isn't on the attribute: %v", attribute, errs[0])
		}
		if resp.ResourceData != nil {
			t.Errorf("%s: configured a client anyway", attribute)
		}
	}
}
