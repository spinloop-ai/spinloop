// Package daemonclient is the narrow HTTP boundary used by the CLI's
// daemon-client command. It deliberately does not expose a general-purpose
// daemon API: callers provide an already-resolved deploy request and receive
// only the daemon's response fields.
package daemonclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/metrics"
)

const (
	// DefaultBaseURL is the tokenless loopback daemon used when the caller does
	// not name a control endpoint.
	DefaultBaseURL   = "http://127.0.0.1:4242"
	maxResponseBytes = 1 << 20
	requestTimeout   = 5 * time.Second
)

// StatusResponse is the daemon status shape plus the instance identity used by
// the instance-scoped API. Unknown fields are intentionally not represented:
// a response is never proxied through to stdout verbatim.
type StatusResponse struct {
	daemon.StatusResponse
	InstanceID string `json:"instanceId,omitempty"`
}

// EngineListResponse is the response to GET /v1/engines.
type EngineListResponse struct {
	Instances []StatusResponse `json:"instances"`
}

// MetricsResponse is the metrics shape plus instance identity.
type MetricsResponse struct {
	metrics.Stats
	InstanceID string `json:"instanceId,omitempty"`
}

// StopResponse is the single-instance status reply. Aggregate fields are
// accepted only so the transport can reject them explicitly; a successful
// stop response must identify the requested instance.
type StopResponse struct {
	All bool `json:"all,omitempty"`
	StatusResponse
	Instances []StatusResponse `json:"instances,omitempty"`
}

// StopRequest is deliberately limited to one instance. There is no All field,
// so a caller cannot accidentally turn a stop into stop-all through this type.
type StopRequest struct {
	InstanceID string `json:"instanceId"`
}

// Client calls one daemon control API. Token is used only for Authorization;
// it is never included in a request body or response type.
type Client struct {
	BaseURL string
	Token   string
	// Secrets contains values that must never be reflected by a response. It is
	// transport-only state and is never serialised.
	Secrets []string
	HTTP    *http.Client
}

// New validates baseURL and constructs a client. Credential-bearing URLs are
// rejected rather than being allowed to leak through net/http errors.
func New(baseURL, token string) (*Client, error) {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	secrets := []string{}
	if token != "" {
		secrets = append(secrets, token)
	}
	if err := ValidateURL(baseURL, secrets); err != nil {
		return nil, err
	}
	client := &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token}
	if token != "" {
		client.Secrets = []string{token}
	}
	return client, nil
}

func (c *Client) httpClient() *http.Client {
	client := http.Client{Timeout: requestTimeout}
	if c.HTTP != nil {
		client = *c.HTTP
		if client.Timeout == 0 {
			client.Timeout = requestTimeout
		}
	}
	// Never follow a redirect for any daemon operation. In particular, a
	// cross-origin redirect must not receive Authorization or a start/stop body.
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &client
}

// Start sends one complete start request and returns only the daemon status.
func (c *Client) Start(ctx context.Context, request daemon.StartRequest) (StatusResponse, error) {
	var out StatusResponse
	secrets := append([]string{}, c.Secrets...)
	if request.EngineAPIKey != "" {
		secrets = append(secrets, request.EngineAPIKey)
	}
	err := c.doWithSecrets(ctx, "start", http.MethodPost, "/v1/start", request, &out, secrets)
	return out, err
}

// List returns the daemon's instance envelope.
func (c *Client) List(ctx context.Context) (EngineListResponse, error) {
	var out EngineListResponse
	if err := c.do(ctx, "list", http.MethodGet, "/v1/engines", nil, &out); err != nil {
		return out, err
	}
	if out.Instances == nil {
		return out, fmt.Errorf("daemon client list returned an invalid instance envelope")
	}
	for _, instance := range out.Instances {
		if !c.validInstanceID(instance.InstanceID) {
			return out, fmt.Errorf("daemon client list returned an invalid instance ID")
		}
	}
	return out, nil
}

// Metrics returns metrics for exactly one explicitly selected instance.
func (c *Client) Metrics(ctx context.Context, instanceID string) (MetricsResponse, error) {
	var out MetricsResponse
	if !c.validInstanceID(instanceID) {
		return out, fmt.Errorf("daemon client metrics requires one explicit instance ID")
	}
	err := c.do(ctx, "metrics", http.MethodGet, "/v1/engines/"+url.PathEscape(instanceID)+"/metrics", nil, &out)
	if err != nil {
		return out, err
	}
	if out.InstanceID == "" {
		return out, fmt.Errorf("daemon client metrics returned a missing instance ID")
	}
	if out.InstanceID != instanceID {
		return out, fmt.Errorf("daemon client metrics returned a different instance")
	}
	return out, nil
}

// Stop stops exactly one explicitly selected instance. The instance envelope
// is checked first: origin/main's singular /v1/stop ignores the body and can
// mutate an engine even when the response cannot identify the requested target.
func (c *Client) Stop(ctx context.Context, instanceID string) (StopResponse, error) {
	var out StopResponse
	if !c.validInstanceID(instanceID) {
		return out, fmt.Errorf("daemon client stop requires one explicit instance ID")
	}
	list, err := c.List(ctx)
	if err != nil {
		return out, fmt.Errorf("daemon client stop instance contract is unavailable")
	}
	found := false
	for _, instance := range list.Instances {
		if instance.InstanceID == instanceID {
			found = true
			break
		}
	}
	if !found {
		return out, fmt.Errorf("daemon client stop target is not present in the instance envelope")
	}
	err = c.do(ctx, "stop", http.MethodPost, "/v1/stop", StopRequest{InstanceID: instanceID}, &out)
	if err != nil {
		return out, err
	}
	if out.InstanceID == "" {
		return out, fmt.Errorf("daemon client stop returned a missing instance ID")
	}
	if out.InstanceID != instanceID || out.All || len(out.Instances) > 0 {
		return out, fmt.Errorf("daemon client stop returned an ambiguous response")
	}
	return out, nil
}

func (c *Client) validInstanceID(id string) bool {
	if !ValidInstanceID(id) || ValueContainsSecret(id, c.Secrets) {
		return false
	}
	return ValidateURLReference(id, c.Secrets) == nil
}

func (c *Client) requestURL(path string, secrets []string) (string, error) {
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("invalid daemon request path")
	}
	raw := strings.TrimRight(c.BaseURL, "/") + path
	if err := ValidateURL(raw, secrets); err != nil {
		return "", err
	}
	return raw, nil
}

// do performs one call without retaining or logging the request body. In
// particular, a start body can contain an engine key, and an error body can
// contain a daemon token; neither is ever included in an error.
func (c *Client) do(ctx context.Context, operation, method, path string, body, out any) error {
	return c.doWithSecrets(ctx, operation, method, path, body, out, c.Secrets)
}

func (c *Client) doWithSecrets(ctx context.Context, operation, method, path string, body, out any, secrets []string) error {
	requestURL, err := c.requestURL(path, secrets)
	if err != nil {
		return fmt.Errorf("daemon client %s has an unsafe target", operation)
	}
	var payload []byte
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("daemon client %s could not encode the request", operation)
		}
		if err := validateRequestBody(operation, payload, body, secrets, c.Token); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, requestURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("daemon client %s could not create the request", operation)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("daemon client %s could not reach the daemon", operation)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return fmt.Errorf("daemon client %s returned an unreadable response", operation)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("daemon client %s authentication failed; select an explicit daemon credential", operation)
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("daemon client %s is not supported by this daemon", operation)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("daemon client %s failed with HTTP %d", operation, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("daemon client %s returned an empty response", operation)
	}
	raw, err := decodeJSON(data)
	if err != nil {
		return fmt.Errorf("daemon client %s returned an invalid JSON response", operation)
	}
	if err := validateResponseShape(operation, raw, secrets); err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("daemon client %s returned an invalid JSON response", operation)
	}
	// Metrics errors are diagnostics, not a safe machine-readable result. Drop
	// them before checking the allow-listed DTO for reflected credentials.
	if metricsResponse, ok := out.(*MetricsResponse); ok {
		metricsResponse.Errors = nil
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return fmt.Errorf("daemon client %s returned an unreadable response", operation)
	}
	contains, err := JSONContainsSecret(encoded, secrets)
	if err != nil || contains {
		return fmt.Errorf("daemon client %s returned a response containing credentials", operation)
	}
	var decoded any
	if decoded, err = decodeJSON(encoded); err != nil || sensitiveResponseValue(decoded) {
		return fmt.Errorf("daemon client %s returned a response containing credentials", operation)
	}
	return nil
}

// validateRequestBody compares decoded request values, not encoded JSON
// bytes. Start has one deliberate exception: EngineAPIKey is the only field
// allowed to carry the engine key. Every other field, including nested values
// and map keys, is checked against every known credential.
func validateRequestBody(operation string, data []byte, body any, secrets []string, daemonToken string) error {
	raw, err := decodeJSON(data)
	if err != nil {
		return fmt.Errorf("daemon client %s could not encode the request", operation)
	}
	if object, ok := raw.(map[string]any); ok {
		if rawArgs, exists := object["serveArgs"]; exists && rawArgs != nil {
			items, ok := rawArgs.([]any)
			if !ok {
				return fmt.Errorf("daemon client %s request contains an invalid serveArgs value", operation)
			}
			args := make([]string, len(items))
			for index, item := range items {
				arg, ok := item.(string)
				if !ok {
					return fmt.Errorf("daemon client %s request contains an invalid serveArgs value", operation)
				}
				args[index] = arg
			}
			if err := ValidateServeArgs(args, secrets); err != nil {
				return fmt.Errorf("daemon client %s request contains credentials or an unsafe URL", operation)
			}
		}
	}
	if operation != "start" {
		if ValueContainsSecret(raw, secrets) || sensitiveRequestValue(raw, false) {
			return fmt.Errorf("daemon client %s request contains credentials", operation)
		}
		if err := validateRequestStrings(raw, false, secrets); err != nil {
			return fmt.Errorf("daemon client %s request contains credentials", operation)
		}
		return nil
	}

	request, ok := body.(daemon.StartRequest)
	if !ok {
		return fmt.Errorf("daemon client start could not encode the request")
	}
	engineKey := request.EngineAPIKey
	requestSecrets := append([]string{}, secrets...)
	if engineKey != "" {
		requestSecrets = append(requestSecrets, engineKey)
	}
	// The daemon token is forbidden even in the designated engine-key field.
	if daemonToken != "" && ValueContainsSecret(raw, []string{daemonToken}) {
		return fmt.Errorf("daemon client start request contains credentials")
	}
	for _, secret := range requestSecrets {
		if secret == "" || secret == engineKey {
			continue
		}
		if ValueContainsSecret(raw, []string{secret}) {
			return fmt.Errorf("daemon client start request contains credentials")
		}
	}
	if object, ok := raw.(map[string]any); ok {
		withoutEngineKey := make(map[string]any, len(object))
		for key, value := range object {
			if key != "engineApiKey" {
				withoutEngineKey[key] = value
			}
		}
		if ValueContainsSecret(withoutEngineKey, requestSecrets) {
			return fmt.Errorf("daemon client start request contains credentials")
		}
	}
	if sensitiveRequestValue(raw, true) {
		return fmt.Errorf("daemon client start request contains credentials")
	}
	if err := validateRequestStrings(raw, true, requestSecrets); err != nil {
		return fmt.Errorf("daemon client start request contains credentials")
	}
	return nil
}

func sensitiveRequestValue(value any, allowEngineKey bool) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if allowEngineKey && key == "engineApiKey" {
				continue
			}
			if sensitiveKey(key) || sensitiveRequestValue(child, false) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if sensitiveRequestValue(child, false) {
				return true
			}
		}
	}
	return false
}

func sensitiveKey(key string) bool {
	normalised := strings.ToLower(key)
	normalised = strings.NewReplacer("-", "", "_", "", ".", "").Replace(normalised)
	switch normalised {
	case "token", "apikey", "engineapikey", "authorization", "password", "secret", "deployconfig", "environment", "env", "hftoken", "apikeyfile":
		return true
	}
	return false
}

func validateRequestStrings(value any, allowEngineKey bool, secrets []string) error {
	return validateRequestStringsWithKey(value, allowEngineKey, secrets, "")
}

func validateRequestStringsWithKey(value any, allowEngineKey bool, secrets []string, key string) error {
	switch typed := value.(type) {
	case map[string]any:
		for childKey, child := range typed {
			if allowEngineKey && childKey == "engineApiKey" {
				continue
			}
			if ContainsCredentialReference(childKey) {
				return fmt.Errorf("credential reference")
			}
			if err := validateRequestStringsWithKey(child, false, secrets, childKey); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range typed {
			if err := validateRequestStringsWithKey(child, false, secrets, ""); err != nil {
				return err
			}
		}
	case string:
		if ContainsCredentialReference(typed) || credentialArgument(typed) {
			return fmt.Errorf("credential reference")
		}
		if err := ValidateURLParameter(key, typed, secrets); err != nil {
			return err
		}
	}
	return nil
}

func credentialArgument(value string) bool {
	if !strings.HasPrefix(value, "-") {
		return false
	}
	name := strings.TrimLeft(value, "-")
	if before, _, found := strings.Cut(name, "="); found {
		name = before
	}
	name = strings.ToLower(strings.ReplaceAll(name, "_", "-"))
	switch name {
	case "api-key", "hf-token", "api-key-file", "hft":
		return true
	}
	return false
}

// validateResponseShape rejects null/empty envelopes and missing or null
// instance identities before they can be mistaken for a successful mutation.
func validateResponseShape(operation string, value any, secrets []string) error {
	object, ok := value.(map[string]any)
	if !ok || len(object) == 0 {
		return fmt.Errorf("daemon client %s returned an invalid JSON response", operation)
	}
	if operation == "stop" {
		if all, exists := object["all"]; exists {
			allowed, ok := all.(bool)
			if !ok || allowed {
				return fmt.Errorf("daemon client stop returned an ambiguous response")
			}
		}
		if _, exists := object["instances"]; exists {
			return fmt.Errorf("daemon client stop returned an ambiguous response")
		}
	}
	rawID, hasID := object["instanceId"]
	if hasID {
		id, ok := rawID.(string)
		if !ok || !ValidInstanceID(id) || ValueContainsSecret(id, secrets) {
			return fmt.Errorf("daemon client %s returned an invalid instance ID", operation)
		}
	}
	if (operation == "metrics" || operation == "stop") && !hasID {
		return fmt.Errorf("daemon client %s returned a missing instance ID", operation)
	}
	switch operation {
	case "list":
		rawInstances, exists := object["instances"]
		if !exists || rawInstances == nil {
			return fmt.Errorf("daemon client list returned an invalid instance envelope")
		}
		instances, ok := rawInstances.([]any)
		if !ok {
			return fmt.Errorf("daemon client list returned an invalid instance envelope")
		}
		for _, item := range instances {
			instance, ok := item.(map[string]any)
			if !ok {
				return fmt.Errorf("daemon client list returned an invalid instance envelope")
			}
			id, ok := instance["instanceId"].(string)
			if !ok || !ValidInstanceID(id) || ValueContainsSecret(id, secrets) {
				return fmt.Errorf("daemon client list returned an invalid instance ID")
			}
		}
	}
	return nil
}

// sensitiveResponseValue checks the allow-listed response after unknown fields
// have been discarded. Both exact secret values and credential-shaped field
// names are refused rather than forwarded.
func sensitiveResponseValue(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if sensitiveKey(key) || sensitiveResponseValue(child) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if sensitiveResponseValue(child) {
				return true
			}
		}
	}
	return false
}
