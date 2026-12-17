package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	lightfield "github.com/Lightfld/lightfield-go"
	"github.com/Lightfld/lightfield-go/option"
)

var customObjectSlug = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// A refresh reads the same document once per resource, which trips the API's rate limit
// on larger configs, so reads within one burst share a fetch. Writes drop it.
const definitionsCacheTTL = 2 * time.Second

const maxWriteRetries = 6

type apiClient struct {
	*lightfield.Client
	scopes []string // Auth.Validate returns no scopes for unrestricted keys.
	// terraform applies up to 10 resources at once; formula writes share a per-org lock server-side
	definitionsWriteLock  sync.Mutex
	definitionsCreateLock sync.Mutex
	cacheLock             sync.Mutex
	cache                 map[string]*cachedRead
}

func newAPIClient(opts ...option.RequestOption) *apiClient {
	client := lightfield.NewClient(opts...)
	return &apiClient{Client: &client, cache: map[string]*cachedRead{}}
}

// done closes once raw/err are set
type cachedRead struct {
	done      chan struct{}
	raw       string
	err       error
	fetchedAt time.Time
}

func (c *cachedRead) usable() bool {
	select {
	case <-c.done:
		return c.err == nil && time.Since(c.fetchedAt) <= definitionsCacheTTL
	default:
		return true
	}
}

func getDefinitions(ctx context.Context, client *apiClient, objectType string) (map[string]any, error) {
	if err := checkObjectType(objectType); err != nil {
		return nil, err
	}
	raw, err := client.cachedGet(ctx, "definitions "+objectType, definitionsRead(client, objectType))
	if err != nil {
		return nil, err
	}
	// decoded per caller: they edit the maps they get back
	return decodeJSONObject(raw)
}

// key names what read is fetching; concurrent callers for one key share its fetch
func (c *apiClient) cachedGet(ctx context.Context, key string, read sdkCall) (string, error) {
	c.cacheLock.Lock()
	entry, ok := c.cache[key]
	fetching := !ok || !entry.usable()
	if fetching {
		entry = &cachedRead{done: make(chan struct{})}
		c.cache[key] = entry
	}
	c.cacheLock.Unlock()
	if fetching {
		raw, err := read.send(ctx, nil)
		entry.raw, entry.err, entry.fetchedAt = string(raw), describeAPIError(err), time.Now()
		close(entry.done)
	}
	select {
	case <-entry.done:
		return entry.raw, entry.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (c *apiClient) forgetDefinitions() {
	c.cacheLock.Lock()
	defer c.cacheLock.Unlock()
	clear(c.cache)
}

func postDefinitions(ctx context.Context, client *apiClient, objectType string, body map[string]any) (map[string]any, error) {
	if err := checkObjectType(objectType); err != nil {
		return nil, err
	}
	client.definitionsWriteLock.Lock()
	defer client.definitionsWriteLock.Unlock()
	raw, err := client.postRetryingRateLimits(ctx, definitionsWrite(client, objectType), body)
	if err != nil {
		return nil, err
	}
	return decodeJSONObject(string(raw))
}

// The SDK also retries 409, which on these endpoints is almost always a refusal that will never
// succeed, so each one cost ~20s. Only 429 (rate limit, or the definitions lock being busy) and
// a lost race on the validation rules are worth retrying.
func (c *apiClient) postRetryingRateLimits(ctx context.Context, write sdkCall, body any, opts ...option.RequestOption) ([]byte, error) {
	defer c.forgetDefinitions()
	opts = slices.Concat(opts, []option.RequestOption{option.WithMaxRetries(0)})
	for attempt := 0; ; attempt++ {
		raw, err := write.send(ctx, body, opts...)
		if err == nil {
			return raw, nil
		}
		if attempt >= maxWriteRetries || !(statusOf(err) == http.StatusTooManyRequests || isRulesVersionConflict(err)) {
			return nil, describeAPIError(err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(8*time.Second, 500*time.Millisecond<<attempt)):
		}
	}
}

// like postRetryingRateLimits, for a delete
func (c *apiClient) deleteRetryingRateLimits(ctx context.Context, remove sdkCall) error {
	defer c.forgetDefinitions()
	for attempt := 0; ; attempt++ {
		_, err := remove.send(ctx, nil, option.WithMaxRetries(0))
		if attempt >= maxWriteRetries || statusOf(err) != http.StatusTooManyRequests {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(8*time.Second, 500*time.Millisecond<<attempt)):
		}
	}
}

// Terraform frees a name or key (destroy, rename) alongside the write that claims it, and
// the claim often lands first, so a refusal with one of these codes gets a few more tries.
func retryingTaken(ctx context.Context, takenCodes []string, write func() ([]byte, error)) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		raw, err := write()
		if err == nil || !slices.Contains(takenCodes, apiErrorCode(err)) || attempt == len(conflictWaits) {
			return raw, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(conflictWaits[attempt]):
		}
	}
}

// every object type whose definitions can be managed: the built-ins plus custom objects
func definitionObjectTypes(ctx context.Context, client *apiClient) ([]string, error) {
	raw, err := objectTypesList(client).send(ctx, nil)
	if err != nil {
		return nil, describeAPIError(err)
	}
	var customObjects struct {
		Data []struct {
			ObjectType string `json:"objectType"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &customObjects); err != nil {
		return nil, err
	}
	objectTypes := slices.Clone(builtInObjectTypes)
	for _, object := range customObjects.Data {
		objectTypes = append(objectTypes, object.ObjectType)
	}
	return objectTypes, nil
}

// Another writer saved the object's validation rules between the API reading and saving them.
// It has no code of its own, so the text is all that tells it from a lasting conflict. The
// request's other writes are upserts of the desired state, so sending it whole again is safe.
func isRulesVersionConflict(err error) bool {
	var apiError *lightfield.Error
	return errors.As(err, &apiError) && apiError.StatusCode == http.StatusConflict &&
		strings.Contains(apiError.RawJSON(), "validation rules changed while this request was applied")
}

func statusOf(err error) int {
	var apiError *lightfield.Error
	if errors.As(err, &apiError) {
		return apiError.StatusCode
	}
	return 0
}

func isNotFound(err error) bool { return statusOf(err) == http.StatusNotFound }

type describedAPIError struct {
	description string
	cause       error
}

func (e *describedAPIError) Error() string { return e.description }
func (e *describedAPIError) Unwrap() error { return e.cause }

// 409/422 from the definitions endpoint list every problem under `issues`; other errors
// carry one message. The raw body and query string stay out of it.
func describeAPIError(err error) error {
	var apiError *lightfield.Error
	if !errors.As(err, &apiError) {
		return err
	}
	var payload struct {
		Error struct {
			Message string `json:"message"`
			Param   string `json:"param"`
			Issues  []struct {
				Path    string `json:"path"`
				Message string `json:"message"`
			} `json:"issues"`
		} `json:"error"`
	}
	status := fmt.Sprintf("%d %s", apiError.StatusCode, http.StatusText(apiError.StatusCode))
	if json.Unmarshal([]byte(apiError.RawJSON()), &payload) != nil || payload.Error.Message == "" {
		return &describedAPIError{description: status + " from " + apiError.Request.Method + " " + apiError.Request.URL.Path, cause: err}
	}
	var lines []string
	for _, issue := range payload.Error.Issues {
		lines = append(lines, issue.Path+": "+issue.Message)
	}
	if len(lines) == 0 {
		lines = validationIssueLines(payload.Error.Message)
	}
	if len(lines) == 0 {
		lines = []string{payload.Error.Message}
		if payload.Error.Param != "" {
			lines = []string{payload.Error.Param + ": " + payload.Error.Message}
		}
	}
	return &describedAPIError{
		description: status + "\n" + strings.Join(lines, "\n"),
		cause:       err,
	}
}

// Some endpoints put their validation issues in `message` as a JSON array, alone or after a
// lead-in such as "Invalid Pipeline Stage: ", which would otherwise reach the user as dozens of lines of JSON.
func validationIssueLines(message string) []string {
	var issues []struct {
		Message string `json:"message"`
		Path    []any  `json:"path"`
	}
	start := strings.Index(message, "[")
	if start < 0 || json.Unmarshal([]byte(message[start:]), &issues) != nil {
		return nil
	}
	var lines []string
	if lead := strings.TrimRight(strings.TrimSpace(message[:start]), ":"); lead != "" {
		lines = append(lines, lead+":")
	}
	for _, issue := range issues {
		var at []string
		for _, segment := range issue.Path {
			at = append(at, fmt.Sprint(segment))
		}
		line := issue.Message
		if len(at) > 0 {
			line = strings.Join(at, ".") + ": " + line
		}
		if !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	return lines
}
