// Package modelclient is the narrow HTTP boundary used by spinloop model.
// It intentionally exposes only explicit model operations and returns the
// daemon's raw JSON response for the CLI to write to stdout.
package modelclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/daemontransport"
	"github.com/spinloop-ai/spinloop/internal/resolver"
)

const (
	// MaxResponseBytes bounds a daemon response before it is decoded or printed.
	MaxResponseBytes = 1 << 20
	// DefaultTimeout allows for the daemon's stop grace period and process drain.
	DefaultTimeout = 30 * time.Second
)

// Client calls one daemon's explicit model operations. Token is used only in
// the Authorization header; HTTP is optional and primarily a test seam.
type Client struct {
	BaseURL string
	Socket  string
	Token   string
	HTTP    *http.Client
	Timeout time.Duration
}

// Start sends an explicit deploy config to POST /v1/start.
func (c *Client) Start(ctx context.Context, request daemon.StartRequest) ([]byte, error) {
	return c.do(ctx, http.MethodPost, "/v1/start", request)
}

// StartAlias asks the daemon to resolve and start one of its own aliases. The
// client validates the name before transport, but deliberately does not read
// the client's registry or send a deploy config or credential. Successful
// responses are decoded against the allow-listed alias-start contract before
// they can be printed by the CLI.
func (c *Client) StartAlias(ctx context.Context, name string) ([]byte, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("alias must not be empty")
	}
	if err := resolver.ValidateAlias(name); err != nil {
		return nil, fmt.Errorf("invalid alias: use a registered alias name, not a path or URL")
	}
	// Validate the decoded form too. Otherwise an encoded URL or path can look
	// like a plain registry name at this boundary and leak its text in a
	// transport error. PathEscape still preserves a literal valid name on the
	// wire; encoded path/URL forms are rejected rather than reinterpreted.
	decoded, err := url.PathUnescape(name)
	if err != nil || resolver.ValidateAlias(decoded) != nil {
		return nil, fmt.Errorf("invalid alias: use a registered alias name, not a path or URL")
	}
	data, err := c.do(ctx, http.MethodPost, "/v1/aliases/"+url.PathEscape(name)+"/start", nil)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var response daemon.AliasStartResponse
	if err := decoder.Decode(&response); err != nil || response.InstanceID == "" || response.State == "" {
		return nil, fmt.Errorf("daemon returned invalid alias start response")
	}
	return data, nil
}

// Stop sends one explicit target to POST /v1/stop.
func (c *Client) Stop(ctx context.Context, request daemon.StopRequest) ([]byte, error) {
	request.InstanceID = strings.TrimSpace(request.InstanceID)
	if request.InstanceID != "" && request.All {
		return nil, fmt.Errorf("stop requires exactly one of instance ID or all")
	}
	if request.InstanceID == "" && !request.All {
		return nil, fmt.Errorf("stop requires an instance ID or all")
	}
	return c.do(ctx, http.MethodPost, "/v1/stop", request)
}

// Status reads all instances or one explicitly selected instance.
func (c *Client) Status(ctx context.Context, instanceID string) ([]byte, error) {
	instanceID = strings.TrimSpace(instanceID)
	path := "/v1/engines"
	if instanceID != "" {
		path += "/" + url.PathEscape(instanceID)
	}
	data, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if instanceID != "" {
		var status daemon.StatusResponse
		if err := json.Unmarshal(data, &status); err != nil || status.InstanceID != instanceID {
			return nil, fmt.Errorf("daemon returned status for a different instance")
		}
		return data, nil
	}
	var list daemon.EngineListResponse
	if err := json.Unmarshal(data, &list); err != nil || list.Instances == nil {
		return nil, fmt.Errorf("daemon returned invalid instance list")
	}
	return data, nil
}

// ListAliases reads the daemon's allow-listed alias metadata. Unknown response
// fields are rejected rather than printed, so a malformed daemon cannot expose
// credentials through the CLI's raw JSON output.
func (c *Client) ListAliases(ctx context.Context) ([]byte, error) {
	data, err := c.do(ctx, http.MethodGet, "/v1/aliases", nil)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var list daemon.AliasListResponse
	if err := decoder.Decode(&list); err != nil || list.Aliases == nil {
		return nil, fmt.Errorf("daemon returned invalid alias list")
	}
	for _, alias := range list.Aliases {
		if alias.Alias == "" {
			return nil, fmt.Errorf("daemon returned an alias without a name")
		}
	}
	return data, nil
}

func (c *Client) do(ctx context.Context, method, path string, body any) ([]byte, error) {
	baseURL := daemontransport.LogicalBaseURL
	if c.Socket != "" {
		if c.BaseURL != "" && c.BaseURL != daemontransport.LogicalBaseURL {
			return nil, fmt.Errorf("daemon socket and daemon URL are mutually exclusive")
		}
		if c.HTTP != nil {
			return nil, fmt.Errorf("daemon socket and custom HTTP client are mutually exclusive")
		}
	} else {
		var err error
		baseURL, err = validateBaseURL(c.BaseURL)
		if err != nil {
			return nil, err
		}
	}
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encoding daemon request: %w", err)
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, payload)
	if err != nil {
		return nil, fmt.Errorf("building daemon request: %w", err)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	httpClient, err := c.httpClient()
	if err != nil {
		return nil, err
	}
	if c.Socket != "" {
		defer httpClient.CloseIdleConnections()
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("daemon request failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading daemon response: %w", err)
	}
	if len(data) > MaxResponseBytes {
		return nil, fmt.Errorf("daemon response exceeds %d bytes", MaxResponseBytes)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("daemon returned HTTP %d", resp.StatusCode)
	}
	if !json.Valid(data) {
		return nil, fmt.Errorf("daemon returned invalid JSON")
	}
	return data, nil
}

func (c *Client) httpClient() (*http.Client, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if c.HTTP != nil {
		client := *c.HTTP
		if c.Timeout > 0 {
			client.Timeout = c.Timeout
		} else if client.Timeout == 0 {
			client.Timeout = DefaultTimeout
		}
		client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}
		return &client, nil
	}
	if c.Socket != "" {
		return daemontransport.NewUnixClient(c.Socket, timeout)
	}
	client := http.Client{Timeout: timeout}
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &client, nil
}

func validateBaseURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("daemon URL must be an absolute HTTP(S) URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("daemon URL must use HTTP or HTTPS")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("daemon URL must not contain userinfo, query, or fragment")
	}
	if u.Scheme == "http" && !loopbackHost(u.Hostname()) {
		return "", fmt.Errorf("non-loopback daemon URLs must use HTTPS")
	}
	return strings.TrimRight(raw, "/"), nil
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
