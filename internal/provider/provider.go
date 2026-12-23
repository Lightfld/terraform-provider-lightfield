package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	lightfield "github.com/Lightfld/lightfield-go"
	"github.com/Lightfld/lightfield-go/option"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/list"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const apiKeyEnvVar = "LIGHTFIELD_API_KEY"

var _ provider.ProviderWithListResources = (*lightfieldProvider)(nil)

type lightfieldProvider struct {
	version string
}

type providerModel struct {
	APIKey  types.String `tfsdk:"api_key"`
	BaseURL types.String `tfsdk:"base_url"`
}

func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &lightfieldProvider{version: version}
	}
}

func (p *lightfieldProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "lightfield"
	resp.Version = p.version
}

func (p *lightfieldProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Attributes: map[string]schema.Attribute{
			"api_key": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "Lightfield API key. Falls back to the " + apiKeyEnvVar + " environment variable.",
			},
			"base_url": schema.StringAttribute{
				Optional:    true,
				Description: "Override the API base URL. Falls back to LIGHTFIELD_BASE_URL, then production.",
			},
		},
	}
}

func (p *lightfieldProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if config.APIKey.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("api_key"), "Unknown Lightfield API key",
			"api_key depends on a value that isn't known until apply. Set it statically, use the "+apiKeyEnvVar+" environment variable, or apply its source first with -target.")
	}
	if config.BaseURL.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("base_url"), "Unknown Lightfield base URL",
			"base_url depends on a value that isn't known until apply. Set it statically, use the LIGHTFIELD_BASE_URL environment variable, or apply its source first with -target.")
	}
	if resp.Diagnostics.HasError() {
		return
	}

	apiKey := config.APIKey.ValueString()
	if apiKey == "" {
		apiKey = os.Getenv(apiKeyEnvVar)
	}
	if apiKey == "" {
		resp.Diagnostics.AddError(
			"Missing Lightfield API key",
			"Set api_key in the provider block or the "+apiKeyEnvVar+" environment variable.",
		)
		return
	}

	// the default of 2 gives up on a 429 within about a second
	opts := []option.RequestOption{
		option.WithAPIKey(apiKey),
		option.WithMaxRetries(6),
		option.WithRequestTimeout(60 * time.Second),
		option.WithHeader("User-Agent", fmt.Sprintf("terraform-provider-lightfield/%s Terraform/%s", p.version, req.TerraformVersion)),
		option.WithMiddleware(logRequest),
	}
	baseURL := config.BaseURL.ValueString()
	if baseURL == "" {
		baseURL = os.Getenv("LIGHTFIELD_BASE_URL")
	}
	if baseURL != "" {
		if parsed, err := url.Parse(baseURL); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			resp.Diagnostics.AddError("Invalid Lightfield base URL", fmt.Sprintf("%q must look like https://api.lightfield.app.", baseURL))
			return
		}
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	client := newAPIClient(opts...)

	// without this a bad key or URL passes `plan` whenever state is empty, and fails only at apply
	key, err := client.Auth.Validate(ctx)
	if err != nil {
		var apiError *lightfield.Error
		if errors.As(err, &apiError) && apiError.StatusCode == http.StatusUnauthorized {
			resp.Diagnostics.AddError("Lightfield API key was rejected",
				"The key in api_key or "+apiKeyEnvVar+" isn't a valid key for "+describeBaseURL(baseURL)+".")
			return
		}
		resp.Diagnostics.AddError("Unable to reach the Lightfield API", describeAPIError(err).Error())
		return
	}
	// no scopes listed means the key has full access
	client.scopes = key.Scopes
	if len(key.Scopes) > 0 {
		var missing []string
		for _, scope := range []string{"config:read", "config:create", "config:update", "config:delete", "automations:read", "automations:create", "automations:update", "automations:delete"} {
			if !slices.Contains(key.Scopes, scope) {
				missing = append(missing, scope)
			}
		}
		if len(missing) > 0 {
			resp.Diagnostics.AddWarning("Lightfield API key is missing scopes",
				"The key lacks "+strings.Join(missing, ", ")+", so the API will refuse whatever needs them.")
		}
	}

	resp.DataSourceData = client
	resp.ResourceData = client
	resp.ListResourceData = client
}

func (p *lightfieldProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		newMemberDataSource,
		newMemberGroupDataSource,
		newObjectDefinitionDataSource,
	}
}

func (p *lightfieldProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		newAttributeDefinitionResource,
		newRelationshipDefinitionResource,
		newRelationshipGroupResource,
		newObjectDefinitionResource,
		newMemberGroupResource,
		newAutomationResource,
		newPipelineResource,
		newValidationRuleResource,
		newObjectPermissionsResource,
		newWorkspaceSettingsResource,
	}
}

func (p *lightfieldProvider) ListResources(_ context.Context) []func() list.ListResource {
	return []func() list.ListResource{
		newAttributeDefinitionListResource,
		newRelationshipDefinitionListResource,
		newRelationshipGroupListResource,
		newObjectDefinitionListResource,
		newMemberGroupListResource,
		newAutomationListResource,
		newPipelineListResource,
		newValidationRuleListResource,
		newObjectPermissionsListResource,
		newWorkspaceSettingsListResource,
	}
}

func describeBaseURL(baseURL string) string {
	if baseURL == "" {
		return "the Lightfield API"
	}
	return baseURL
}

// docs don't render validators, so allowed values go in the description too
func oneOfText(values []string) string {
	return "One of `" + strings.Join(values, "`, `") + "`."
}

// path only: the query can carry an email
func logRequest(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	start := time.Now()
	res, err := next(req)
	fields := map[string]any{"method": req.Method, "path": req.URL.Path, "duration_ms": time.Since(start).Milliseconds()}
	if res != nil {
		fields["status"] = res.StatusCode
	}
	tflog.Debug(req.Context(), "Lightfield API request", fields)
	return res, err
}

func clientFromProviderData(providerData any, diags *diag.Diagnostics) *apiClient {
	if providerData == nil {
		return nil
	}
	client, ok := providerData.(*apiClient)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("expected *apiClient, got %T", providerData))
	}
	return client
}
