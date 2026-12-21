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

// StopResponse accepts both the singular status reply and the instance API's
// optional all/instances envelope. The client never sends All:true.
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
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("daemon URL must be an HTTP(S) URL without userinfo, query, or fragment")
	}
	client := &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token}
	if token != "" {
		client.Secrets = []string{token}
	}
	return client, nil
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: requestTimeout}
}

// Start sends one complete start request and returns only the daemon status.
func (c *Client) Start(ctx context.Context, request daemon.StartRequest) (StatusResponse, error) {
	var out StatusResponse
	err := c.do(ctx, "start", http.MethodPost, "/v1/start", request, &out)
	return out, err
}

// List returns the daemon's instance envelope.
func (c *Client) List(ctx context.Context) (EngineListResponse, error) {
	var out EngineListResponse
	err := c.do(ctx, "list", http.MethodGet, "/v1/engines", nil, &out)
	return out, err
}

// Metrics returns metrics for exactly one explicitly selected instance.
func (c *Client) Metrics(ctx context.Context, instanceID string) (MetricsResponse, error) {
	var out MetricsResponse
	if !validInstanceID(instanceID) {
		return out, fmt.Errorf("daemon client metrics requires one explicit instance ID")
	}
	err := c.do(ctx, "metrics", http.MethodGet, "/v1/engines/"+url.PathEscape(instanceID)+"/metrics", nil, &out)
	if err == nil && out.InstanceID != "" && out.InstanceID != instanceID {
		return out, fmt.Errorf("daemon client metrics returned a different instance")
	}
	return out, err
}

// Stop stops exactly one explicitly selected instance.
func (c *Client) Stop(ctx context.Context, instanceID string) (StopResponse, error) {
	var out StopResponse
	if !validInstanceID(instanceID) {
		return out, fmt.Errorf("daemon client stop requires one explicit instance ID")
	}
	err := c.do(ctx, "stop", http.MethodPost, "/v1/stop", StopRequest{InstanceID: instanceID}, &out)
	if err == nil && (out.All || len(out.Instances) > 0 || out.InstanceID != "" && out.InstanceID != instanceID) {
		return out, fmt.Errorf("daemon client stop returned an ambiguous response")
	}
	return out, err
}

func validInstanceID(id string) bool {
	return id != "" && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "/\\?#")
}

// do performs one call without retaining or logging the request body. In
// particular, a start body can contain an engine key, and an error body can
// contain a daemon token; neither is ever included in an error.
func (c *Client) do(ctx context.Context, operation, method, path string, body, out any) error {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("daemon client %s could not encode the request", operation)
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, payload)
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
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("daemon client %s returned an invalid JSON response", operation)
	}
	// Metrics errors are diagnostics, not a safe machine-readable result. Drop
	// them before checking the allow-listed DTO for reflected credentials.
	if metricsResponse, ok := out.(*MetricsResponse); ok {
		metricsResponse.Errors = nil
	}
	encoded, err := json.Marshal(out)
	if err != nil || c.responseContainsSecret(encoded) {
		return fmt.Errorf("daemon client %s returned a response containing credentials", operation)
	}
	return nil
}

// responseContainsSecret checks the allow-listed response, not the raw body:
// unknown fields have already been discarded. Both exact secret values and
// credential-shaped field names are refused rather than forwarded.
func (c *Client) responseContainsSecret(data []byte) bool {
	for _, secret := range c.Secrets {
		if secret != "" && bytes.Contains(data, []byte(secret)) {
			return true
		}
	}
	var value any
	if json.Unmarshal(data, &value) != nil {
		return true
	}
	return sensitiveResponseValue(value)
}

func sensitiveResponseValue(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			normalised := strings.ToLower(strings.ReplaceAll(key, "_", ""))
			switch normalised {
			case "token", "apikey", "engineapikey", "authorization", "password", "secret", "deployconfig", "environment", "env":
				return true
			}
			if sensitiveResponseValue(child) {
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
