package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	lightfield "github.com/Lightfld/lightfield-go"
	"github.com/Lightfld/lightfield-go/option"
	"github.com/Lightfld/lightfield-go/packages/param"
)

// The provider's request and response shapes follow its terraform schemas, so it keeps them
// and uses the SDK's typed methods for what they know: which endpoint an operation is. A
// method is handed its body ready-made and asked for the raw answer.
type sdkCall func(ctx context.Context, opts ...option.RequestOption) error

func (call sdkCall) send(ctx context.Context, body any, opts ...option.RequestOption) ([]byte, error) {
	var raw []byte
	opts = slices.Concat(opts, []option.RequestOption{option.WithResponseBodyInto(&raw)})
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		opts = append(opts, option.WithRequestBody("application/json", encoded))
	}
	return raw, call(ctx, opts...)
}

func typed[T any](_ T, err error) error { return err }

var builtInObjectTypes = []string{"$account", "$contact", "$opportunity"}

func checkObjectType(objectType string) error {
	if !slices.Contains(builtInObjectTypes, objectType) && !customObjectSlug.MatchString(objectType) {
		return fmt.Errorf("%q isn't an object type whose definitions can be managed; use $account, $contact, $opportunity or a custom object slug", objectType)
	}
	return nil
}

var archivedToo = param.NewOpt(true)

// The SDK gives accounts, contacts, opportunities and custom objects a method each, with
// types of their own, so every operation on an object type picks among the four.

func definitionsRead(client *apiClient, objectType string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		switch objectType {
		case "$account":
			return typed(client.Account.Definitions(ctx, lightfield.AccountDefinitionsParams{IncludeArchived: archivedToo}, opts...))
		case "$contact":
			return typed(client.Contact.Definitions(ctx, lightfield.ContactDefinitionsParams{IncludeArchived: archivedToo}, opts...))
		case "$opportunity":
			return typed(client.Opportunity.Definitions(ctx, lightfield.OpportunityDefinitionsParams{IncludeArchived: archivedToo}, opts...))
		}
		return typed(client.Object.Definitions(ctx, objectType, lightfield.ObjectDefinitionsParams{IncludeArchived: archivedToo}, opts...))
	}
}

func definitionsWrite(client *apiClient, objectType string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		switch objectType {
		case "$account":
			return typed(client.Account.UpdateDefinitions(ctx, lightfield.AccountUpdateDefinitionsParams{}, opts...))
		case "$contact":
			return typed(client.Contact.UpdateDefinitions(ctx, lightfield.ContactUpdateDefinitionsParams{}, opts...))
		case "$opportunity":
			return typed(client.Opportunity.UpdateDefinitions(ctx, lightfield.OpportunityUpdateDefinitionsParams{}, opts...))
		}
		return typed(client.Object.UpdateDefinitions(ctx, objectType, lightfield.ObjectUpdateDefinitionsParams{}, opts...))
	}
}

func pipelineCreate(client *apiClient, objectType string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		switch objectType {
		case "$account":
			return typed(client.Account.NewPipeline(ctx, lightfield.AccountNewPipelineParams{}, opts...))
		case "$contact":
			return typed(client.Contact.NewPipeline(ctx, lightfield.ContactNewPipelineParams{}, opts...))
		case "$opportunity":
			return typed(client.Opportunity.NewPipeline(ctx, lightfield.OpportunityNewPipelineParams{}, opts...))
		}
		return typed(client.Object.NewPipeline(ctx, objectType, lightfield.ObjectNewPipelineParams{}, opts...))
	}
}

func pipelineUpdate(client *apiClient, objectType, id string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		switch objectType {
		case "$account":
			return typed(client.Account.UpdatePipeline(ctx, id, lightfield.AccountUpdatePipelineParams{}, opts...))
		case "$contact":
			return typed(client.Contact.UpdatePipeline(ctx, id, lightfield.ContactUpdatePipelineParams{}, opts...))
		case "$opportunity":
			return typed(client.Opportunity.UpdatePipeline(ctx, id, lightfield.OpportunityUpdatePipelineParams{}, opts...))
		}
		return typed(client.Object.UpdatePipeline(ctx, id, lightfield.ObjectUpdatePipelineParams{EntitySlug: objectType}, opts...))
	}
}

func pipelineDelete(client *apiClient, objectType, id string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		switch objectType {
		case "$account":
			return typed(client.Account.DeletePipeline(ctx, id, lightfield.AccountDeletePipelineParams{}, opts...))
		case "$contact":
			return typed(client.Contact.DeletePipeline(ctx, id, lightfield.ContactDeletePipelineParams{}, opts...))
		case "$opportunity":
			return typed(client.Opportunity.DeletePipeline(ctx, id, lightfield.OpportunityDeletePipelineParams{}, opts...))
		}
		return typed(client.Object.DeletePipeline(ctx, id, lightfield.ObjectDeletePipelineParams{EntitySlug: objectType}, opts...))
	}
}

func objectTypesList(client *apiClient) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Object.ListDefinitions(ctx, opts...))
	}
}

// includes archived types, which the endpoint otherwise 404s
func objectTypeSettings(client *apiClient, slug string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Object.GetSettings(ctx, slug, lightfield.ObjectGetSettingsParams{IncludeArchived: archivedToo}, opts...))
	}
}

func objectTypeCreate(client *apiClient) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Object.NewType(ctx, lightfield.ObjectNewTypeParams{}, opts...))
	}
}

func objectTypeUpdate(client *apiClient, slug string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Object.UpdateSettings(ctx, slug, lightfield.ObjectUpdateSettingsParams{}, opts...))
	}
}

func objectTypeArchive(client *apiClient, slug string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Object.ArchiveType(ctx, slug, lightfield.ObjectArchiveTypeParams{}, opts...))
	}
}

func automationCreate(client *apiClient) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Automation.New(ctx, lightfield.AutomationNewParams{}, opts...))
	}
}

func automationRead(client *apiClient, id string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Automation.Get(ctx, id, opts...))
	}
}

func automationUpdate(client *apiClient, id string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Automation.Update(ctx, id, lightfield.AutomationUpdateParams{}, opts...))
	}
}

func automationPause(client *apiClient, id string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Automation.Pause(ctx, id, lightfield.AutomationPauseParams{}, opts...))
	}
}

func automationResume(client *apiClient, id string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Automation.Resume(ctx, id, lightfield.AutomationResumeParams{}, opts...))
	}
}

func automationDelete(client *apiClient, id string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Automation.Delete(ctx, id, lightfield.AutomationDeleteParams{}, opts...))
	}
}

func automationsPage(client *apiClient, limit, offset int) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return typed(client.Automation.List(ctx, lightfield.AutomationListParams{
			Limit: param.NewOpt(int64(limit)), Offset: param.NewOpt(int64(offset)),
		}, opts...))
	}
}

// Member groups aren't in the SDK yet, so these go through its generic calls.

func untypedGet(client *apiClient, path string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return client.Get(ctx, path, nil, nil, opts...)
	}
}

func untypedPost(client *apiClient, path string) sdkCall {
	return func(ctx context.Context, opts ...option.RequestOption) error {
		return client.Post(ctx, path, nil, nil, opts...)
	}
}
