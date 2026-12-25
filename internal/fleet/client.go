package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/daemontransport"
	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/metrics"
)

// RequestTimeout bounds one call to a node. A fleet view has to stay snappy:
// a wedged node must show as unreachable rather than hold up every other
// node's row. A variable so tests can shorten it.
var RequestTimeout = 5 * time.Second

// Client calls one daemon's control API. It is the transport half of a node;
// what a caller wants of a node is the Node interface below.
type Client struct {
	BaseURL string
	Socket  string
	Token   string
	// HTTP is the client used for calls; nil means one with RequestTimeout.
	HTTP *http.Client
}

// configError identifies a node configuration or transport-support failure,
// distinct from a daemon that simply cannot be reached.
type configError struct{ err error }

func (e *configError) Error() string { return e.err.Error() }
func (e *configError) Unwrap() error { return e.err }

func (c *Client) httpClient() (*http.Client, error) {
	if c.HTTP != nil {
		return c.HTTP, nil
	}
	if c.Socket != "" {
		client, err := daemontransport.NewUnixClient(c.Socket, RequestTimeout)
		if err != nil {
			return nil, err
		}
		// Fleet clients historically follow redirects; retain that behaviour
		// rather than inheriting the model client's stricter policy.
		client.CheckRedirect = nil
		return client, nil
	}
	return &http.Client{Timeout: RequestTimeout}, nil
}

// do performs one API call, decoding a JSON reply into out when given.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(data)
	}
	baseURL := c.BaseURL
	if c.Socket != "" {
		if baseURL != "" && baseURL != daemontransport.LogicalBaseURL {
			return &configError{fmt.Errorf("node socket and daemon URL are mutually exclusive")}
		}
		if c.HTTP != nil {
			return &configError{fmt.Errorf("node socket and custom HTTP client are mutually exclusive")}
		}
		baseURL = daemontransport.LogicalBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, payload)
	if err != nil {
		return err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	httpClient, err := c.httpClient()
	if err != nil {
		if c.Socket != "" {
			if errors.Is(err, os.ErrNotExist) {
				return err
			}
			return &configError{err}
		}
		return err
	}
	if c.Socket != "" {
		defer httpClient.CloseIdleConnections()
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &httpError{status: resp.StatusCode, body: data}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decoding %s reply: %w", path, err)
	}
	return nil
}

// httpError carries a non-200 reply so the caller can classify it (401 is a
// token problem, everything else is the daemon refusing) and show the
// daemon's own message.
type httpError struct {
	status int
	body   []byte
}

func conflictError(message string) error {
	return &httpError{status: http.StatusConflict, body: []byte(fmt.Sprintf(`{"error":%q}`, message))}
}

func (e *httpError) Error() string {
	var decoded struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(e.body, &decoded) == nil {
		if decoded.Error != "" {
			return decoded.Error
		}
		if decoded.Message != "" {
			return decoded.Message
		}
	}
	return fmt.Sprintf("HTTP %d", e.status)
}

// AmbiguityError says that a node has several engine instances and the caller
// must choose one. It deliberately lists IDs rather than selecting or merging.
type AmbiguityError struct {
	InstanceIDs []string
}

func (e *AmbiguityError) Error() string {
	return fmt.Sprintf("node has multiple engine instances; choose an instanceId from %s", strings.Join(e.InstanceIDs, ", "))
}

// ListInstances reads every daemon engine instance on the node. The instance
// list is the only discovery operation: there is deliberately no singular-route
// fallback, so an old daemon cannot silently become an implicit engine.
func (c *Client) ListInstances(ctx context.Context) ([]daemon.StatusResponse, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, "/v1/engines", nil, &raw); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("decoding /v1/engines reply: %w", err)
	}
	rawInstances, ok := fields["instances"]
	if !ok || string(rawInstances) == "null" {
		return nil, fmt.Errorf("decoding /v1/engines reply: expected an instances array")
	}
	var instances []daemon.StatusResponse
	if err := json.Unmarshal(rawInstances, &instances); err != nil {
		return nil, fmt.Errorf("decoding /v1/engines reply: expected an instances array: %w", err)
	}
	seen := make(map[string]bool, len(instances))
	for _, inst := range instances {
		inst.InstanceID = strings.TrimSpace(inst.InstanceID)
		if inst.InstanceID == "" {
			return nil, fmt.Errorf("decoding /v1/engines reply: instance is missing instanceId")
		}
		if seen[inst.InstanceID] {
			return nil, fmt.Errorf("decoding /v1/engines reply: duplicate instanceId %q", inst.InstanceID)
		}
		seen[inst.InstanceID] = true
	}
	return instances, nil
}

func (c *Client) onlyInstance(ctx context.Context) (daemon.StatusResponse, error) {
	instances, err := c.ListInstances(ctx)
	if err != nil {
		return daemon.StatusResponse{}, err
	}
	if len(instances) == 0 {
		return daemon.StatusResponse{State: string(daemon.StateIdle)}, nil
	}
	if len(instances) > 1 {
		ids := make([]string, 0, len(instances))
		for _, inst := range instances {
			ids = append(ids, inst.InstanceID)
		}
		sort.Strings(ids)
		return daemon.StatusResponse{}, &AmbiguityError{InstanceIDs: ids}
	}
	return instances[0], nil
}

// Status reads the sole instance's state, or returns an explicit ambiguity when
// the node has multiple instances. Use StatusInstance for an explicit choice.
func (c *Client) Status(ctx context.Context) (daemon.StatusResponse, error) {
	return c.onlyInstance(ctx)
}

func (c *Client) StatusInstance(ctx context.Context, instanceID string) (daemon.StatusResponse, error) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return daemon.StatusResponse{}, fmt.Errorf("instanceId is required")
	}
	var out daemon.StatusResponse
	path := "/v1/engines/" + url.PathEscape(instanceID)
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return daemon.StatusResponse{}, err
	}
	if out.InstanceID != instanceID {
		return daemon.StatusResponse{}, fmt.Errorf("decoding %s reply: expected instanceId %q, got %q", path, instanceID, out.InstanceID)
	}
	return out, nil
}

// Metrics reads the sole instance's metrics, or returns an ambiguity rather
// than aggregating multiple engines. An empty list is an idle node, not a
// reason to contact a retired singular metrics route.
func (c *Client) Metrics(ctx context.Context) (metrics.Stats, error) {
	inst, err := c.onlyInstance(ctx)
	if err != nil {
		return metrics.Stats{}, err
	}
	if inst.InstanceID == "" {
		return metrics.Stats{State: string(daemon.StateIdle)}, nil
	}
	return c.MetricsInstance(ctx, inst.InstanceID)
}

func (c *Client) MetricsInstance(ctx context.Context, instanceID string) (metrics.Stats, error) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return metrics.Stats{}, fmt.Errorf("instanceId is required")
	}
	var out metrics.Stats
	path := "/v1/engines/" + url.PathEscape(instanceID) + "/metrics"
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return metrics.Stats{}, err
	}
	if out.InstanceID != instanceID {
		return metrics.Stats{}, fmt.Errorf("decoding %s reply: expected instanceId %q, got %q", path, instanceID, out.InstanceID)
	}
	return out, nil
}

// Logs reads the sole instance's log, or returns an ambiguity rather than
// choosing an arbitrary engine's output.
func (c *Client) Logs(ctx context.Context, offset int64, limit int) (daemon.LogsResponse, error) {
	inst, err := c.onlyInstance(ctx)
	if err != nil {
		return daemon.LogsResponse{}, err
	}
	if inst.InstanceID == "" {
		return daemon.LogsResponse{Missing: true}, nil
	}
	return c.LogsInstance(ctx, inst.InstanceID, offset, limit)
}

func (c *Client) LogsInstance(ctx context.Context, instanceID string, offset int64, limit int) (daemon.LogsResponse, error) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return daemon.LogsResponse{}, fmt.Errorf("instanceId is required")
	}
	q := url.Values{}
	if offset != daemon.TailLog {
		q.Set("offset", strconv.FormatInt(offset, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/v1/engines/" + url.PathEscape(instanceID) + "/logs"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out daemon.LogsResponse
	err := c.do(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

// Start is retained for interface compatibility but cannot perform a bare
// start: every daemon start requires a deploy config.
func (c *Client) Start(ctx context.Context) (daemon.StatusResponse, error) {
	return daemon.StatusResponse{}, fmt.Errorf("a deploy config is required for every daemon start; use StartWith")
}

// StartWith starts one new instance from the supplied config and key. It never
// falls back to stored daemon state.
func (c *Client) StartWith(ctx context.Context, dc *inference.DeployConfig, engineKey string) (daemon.StatusResponse, error) {
	if dc == nil {
		return daemon.StatusResponse{}, fmt.Errorf("a deploy config is required for every daemon start")
	}
	var out daemon.StatusResponse
	body := daemon.StartRequest{DeployConfig: *dc, EngineAPIKey: engineKey}
	if err := c.do(ctx, http.MethodPost, "/v1/start", body, &out); err != nil {
		return daemon.StatusResponse{}, err
	}
	if out.InstanceID == "" {
		return daemon.StatusResponse{}, fmt.Errorf("decoding /v1/start reply: missing instanceId")
	}
	return out, nil
}

// StopInstance stops one explicitly selected instance.
func (c *Client) StopInstance(ctx context.Context, instanceID string) (daemon.StatusResponse, error) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return daemon.StatusResponse{}, fmt.Errorf("instanceId is required; use StopAll for an explicit whole-node stop")
	}
	var out daemon.StopResponse
	request := daemon.StopRequest{InstanceID: instanceID}
	if err := c.do(ctx, http.MethodPost, "/v1/stop", request, &out); err != nil {
		return daemon.StatusResponse{}, err
	}
	if out.InstanceID != instanceID {
		return daemon.StatusResponse{}, fmt.Errorf("decoding /v1/stop reply: expected instanceId %q, got %q", instanceID, out.InstanceID)
	}
	return out.StatusResponse, nil
}

// StopAll explicitly stops every engine instance on the node.
func (c *Client) StopAll(ctx context.Context) ([]daemon.StatusResponse, error) {
	var out daemon.StopResponse
	err := c.do(ctx, http.MethodPost, "/v1/stop", daemon.StopRequest{All: true}, &out)
	if err == nil && len(out.Instances) == 0 && out.State == "" && !out.All {
		return nil, fmt.Errorf("decoding /v1/stop reply: missing instance statuses")
	}
	return out.Instances, err
}

// Stop is the node-level whole-node operation. It always sends all:true; an
// empty stop request is never sent implicitly.
func (c *Client) Stop(ctx context.Context) (daemon.StatusResponse, error) {
	instances, err := c.StopAll(ctx)
	if err != nil {
		return daemon.StatusResponse{}, err
	}
	if len(instances) == 1 {
		return instances[0], nil
	}
	return daemon.StatusResponse{State: string(daemon.StateStopped)}, nil
}
