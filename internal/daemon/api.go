package daemon

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
)

// TokenEnvVar names the environment variable carrying the control API's
// bearer token. It is read from the environment — reached by the Spinloop's
// adjacent .env — never from a flag, so the secret stays off the command line
// and out of the process table.
const TokenEnvVar = "SPINLOOP_API_TOKEN"

// DefaultAPIPort is the control API's port. A fleet client reaching a node
// that states no port assumes this one, so the two sides share the constant
// rather than repeating the number.
const DefaultAPIPort = 4242

// DefaultAPIAddr is where the control API listens unless --api-addr says
// otherwise: DefaultAPIPort on all interfaces, so fleet clients on the network
// can reach it (which is why a non-loopback listen demands a token).
const DefaultAPIAddr = ":4242"

// LoopbackAPIAddr is where `--loopback` binds the control API: DefaultAPIPort
// on loopback, the safe bind a local-only daemon wants — one that Listen's
// exposure rule admits without a token. It is the shorthand's whole address,
// not a host rewrite of a --api-addr the caller also gave.
const LoopbackAPIAddr = "127.0.0.1:4242"

// Listen opens the control API's listener, enforcing the exposure rule: a
// non-loopback address with no token configured is refused — the API can
// start and stop processes, so exposing it unauthenticated beyond the machine
// is never the right default.
func Listen(addr, token string) (net.Listener, error) {
	if token == "" && !loopbackAddr(addr) {
		return nil, fmt.Errorf(
			"refusing to serve the control API on non-loopback %q without a token: "+
				"pass --api-token-file <path>, set %s, or pass --api-token — "+
				"or bind loopback with --loopback, which needs none",
			addr, TokenEnvVar)
	}
	return net.Listen("tcp", addr)
}

// loopbackAddr reports whether a listen address binds only loopback. An empty
// or wildcard host binds every interface, so it is not loopback.
func loopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Route names one endpoint of the control API: the ServeMux pattern it is
// registered under, and the OpenAPI schema its success reply carries.
type Route struct {
	Pattern        string
	ResponseSchema string
}

// Routes is the control API's surface, in one list. Handler registers from it
// and the OpenAPI drift test checks docs/openapi.yaml against it.
func Routes() []Route {
	return []Route{
		{"GET /v1/aliases/{alias}", "AliasMetadataResponse"},
		{"POST /v1/aliases/{alias}/start", "AliasStartResponse"},
		{"GET /v1/engines", "EngineListResponse"},
		{"GET /v1/engines/{instanceId}", "StatusResponse"},
		{"GET /v1/engines/{instanceId}/metrics", "Stats"},
		{"GET /v1/engines/{instanceId}/logs", "LogsResponse"},
		{"POST /v1/start", "StatusResponse"},
		{"POST /v1/stop", "StopResponse"},
	}
}

// Handler builds the instance-scoped control API. The old singular and global
// routes are deliberately not registered; a small JSON 404 explains their
// replacement without keeping global deploy-config semantics alive.
func (d *Daemon) Handler(token string) http.Handler {
	handlers := map[string]http.HandlerFunc{
		"GET /v1/aliases/{alias}":              d.handleAliasMetadata,
		"POST /v1/aliases/{alias}/start":       d.handleAliasStart,
		"GET /v1/engines":                      d.handleEngines,
		"GET /v1/engines/{instanceId}":         d.handleInstanceStatus,
		"GET /v1/engines/{instanceId}/metrics": d.handleInstanceMetrics,
		"GET /v1/engines/{instanceId}/logs":    d.handleInstanceLogs,
		"POST /v1/start":                       d.handleStart,
		"POST /v1/stop":                        d.handleStop,
	}
	mux := http.NewServeMux()
	for _, route := range Routes() {
		handler, ok := handlers[route.Pattern]
		if !ok {
			panic("daemon: no handler for route " + route.Pattern)
		}
		mux.HandleFunc(route.Pattern, handler)
	}
	// A path-shaped or URL-shaped alias can contain additional slashes and thus
	// miss the single-segment route. Refuse that shape here rather than turning
	// it into a generic mux 404 or attempting a registry lookup.
	mux.HandleFunc("/v1/aliases/", func(w http.ResponseWriter, r *http.Request) {
		if !aliasTransportSecure(r) {
			writeAliasTransportError(w)
			return
		}
		writeInvalidAliasError(w)
	})
	withRetiredRouteGuidance := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if aliasPathHasDotSegment(r) {
			if !aliasTransportSecure(r) {
				writeAliasTransportError(w)
				return
			}
			writeInvalidAliasError(w)
			return
		}
		switch r.URL.Path {
		case "/v1/status", "/v1/metrics", "/v1/logs", "/v1/deploy-config":
			writeError(w, http.StatusNotFound, fmt.Errorf("this route was retired in the multi-engine API; use GET /v1/engines and /v1/engines/{instanceId}"))
			return
		}
		mux.ServeHTTP(w, r)
	})
	// The summariser is outermost, so a 401 from the auth layer, a transport
	// refusal, and a 404 from the mux are all recorded. Authentication stays
	// outside the transport gate so an unauthenticated caller is refused first;
	// loopback HTTP remains available to local clients and reverse proxies.
	return summarize(d.Logger, authenticated(token, secureTransport(withRetiredRouteGuidance)))
}

// secureTransport applies the same transport policy to every control route,
// not just aliases. A reverse proxy that terminates TLS and forwards to the
// daemon over loopback HTTP is deliberately allowed: RemoteAddr, rather than
// an untrusted forwarding header, identifies that proxy.
func secureTransport(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requestTransportSecure(r) {
			writeTransportError(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (d *Daemon) handleEngines(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, d.ListInstances())
}

func (d *Daemon) handleInstanceStatus(w http.ResponseWriter, r *http.Request) {
	status, err := d.StatusFor(r.PathValue("instanceId"))
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

const maxAPIRequestBytes = 1 << 20

// readAPIRequestBody reads a complete bounded body. LimitReader alone would
// silently truncate at the limit: a valid JSON value at the truncation point
// could then hide another target beyond it. The extra byte makes overflow
// observable before any JSON decoding or instance operation.
func readAPIRequestBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxAPIRequestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxAPIRequestBytes {
		return nil, fmt.Errorf("request body exceeds the %d-byte limit", maxAPIRequestBytes)
	}
	return body, nil
}

// decodeAPIJSON accepts exactly one JSON value. Decoding a second value also
// rejects trailing garbage, rather than relying on a caller to remember to
// check for EOF after the first Decode.
func decodeAPIJSON(body []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("request body must contain exactly one JSON value")
		}
		return fmt.Errorf("invalid trailing data: %w", err)
	}
	return nil
}

func (d *Daemon) handleStart(w http.ResponseWriter, r *http.Request) {
	body, err := readAPIRequestBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if len(bytes.TrimSpace(body)) == 0 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("request body must contain a deploy config (runner and modelId); no stored config fallback is available"))
		return
	}
	var req StartRequest
	if err := decodeAPIJSON(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("decoding deploy config: %w", err))
		return
	}
	status, err := d.StartInstance(req)
	if err != nil {
		statusCode := http.StatusBadRequest
		message := err.Error()
		if d.isForeground() || strings.Contains(strings.ToLower(message), "already running") || strings.Contains(strings.ToLower(message), "foreground engine") {
			statusCode = http.StatusConflict
		}
		writeError(w, statusCode, fmt.Errorf("%s", message))
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (d *Daemon) handleStop(w http.ResponseWriter, r *http.Request) {
	body, err := readAPIRequestBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if len(bytes.TrimSpace(body)) == 0 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("stop requires exactly one of instanceId or {\"all\":true}; refusing to stop by default"))
		return
	}
	var req StopRequest
	if err := decodeAPIJSON(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("decoding stop request: %w", err))
		return
	}
	req.InstanceID = strings.TrimSpace(req.InstanceID)
	if req.InstanceID != "" && req.All {
		writeError(w, http.StatusBadRequest, fmt.Errorf("stop accepts exactly one of instanceId or {\"all\":true}, not both"))
		return
	}
	if req.InstanceID == "" && !req.All {
		writeError(w, http.StatusBadRequest, fmt.Errorf("stop requires a non-empty instanceId or {\"all\":true}"))
		return
	}
	if req.All {
		instances, err := d.StopAll()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		response := StopResponse{All: true, Instances: instances}
		if len(instances) > 0 {
			response.StatusResponse = instances[0]
		} else {
			// StopResponse embeds StatusResponse, so even an empty stop-all
			// needs a real state rather than the zero value "", which is not in
			// the published state enum. There is no instance to identify.
			response.StatusResponse = StatusResponse{State: string(StateStopped), Version: d.Version}
		}
		writeJSON(w, http.StatusOK, response)
		return
	}
	// StopInstance takes the lifecycle lock before looking up the ID. Do not
	// pre-check the map here: an instance may be allocated while this request
	// is waiting for an in-flight start.
	status, err := d.StopInstance(req.InstanceID)
	if err != nil {
		if _, ok := d.instance(req.InstanceID); !ok {
			writeError(w, http.StatusNotFound, fmt.Errorf("unknown engine instance %q; list instances with GET /v1/engines", req.InstanceID))
		} else {
			writeError(w, http.StatusInternalServerError, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, StopResponse{StatusResponse: status})
}

func (d *Daemon) handleInstanceMetrics(w http.ResponseWriter, r *http.Request) {
	stats, err := d.MetricsFor(r.Context(), r.PathValue("instanceId"))
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

// handleInstanceLogs serves a bounded slice of one engine's captured output.
func (d *Daemon) handleInstanceLogs(w http.ResponseWriter, r *http.Request) {
	offset, err := int64Param(r, "offset", TailLog)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	limit, err := int64Param(r, "limit", 0)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if offset < 0 && offset != TailLog {
		writeError(w, http.StatusBadRequest, fmt.Errorf("offset cannot be negative"))
		return
	}
	id := r.PathValue("instanceId")
	inst, ok := d.instance(id)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Errorf("unknown engine instance %q; list instances with GET /v1/engines", id))
		return
	}
	out, err := ReadLog(inst.daemon.Sup.LogPath, offset, int(limit))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// int64Param reads an optional integer query parameter, reporting a
// non-numeric value rather than silently treating it as the default.
func int64Param(r *http.Request, name string, missing int64) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return missing, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a whole number, got %q", name, raw)
	}
	return v, nil
}

// Message is retained for API consumers that use a plain acknowledgement.
type Message struct {
	Message string `json:"message"`
}

// Error is the control API's failure reply. Every non-2xx status carries one.
type Error struct {
	Error string `json:"error"`
}

// authenticated gates every request behind the bearer token. An empty token
// means no auth — allowed only on loopback, which Listen enforces. Keep the
// check here as well as in Listen so a directly constructed Handler cannot
// expose any remote control operation without configured bearer auth.
func authenticated(token string, next http.Handler) http.Handler {
	if token == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !requestLoopback(r) {
				writeError(w, http.StatusUnauthorized, fmt.Errorf("missing or invalid bearer token"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(r.Header.Get("Authorization"))
		if subtle.ConstantTimeCompare(got, want) != 1 {
			writeError(w, http.StatusUnauthorized, fmt.Errorf("missing or invalid bearer token"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// MarshalJSON keeps the stop wire contract true even for an empty stop-all.
// The struct's omitempty tag is useful to Go callers, but on the wire an
// all:true reply must carry instances: [] rather than silently dropping the
// array. A single-stop reply retains its flattened status and omits instances.
func (s StopResponse) MarshalJSON() ([]byte, error) {
	if s.All && s.State == "" {
		s.State = string(StateStopped)
	}
	type wireStopResponse struct {
		All bool `json:"all,omitempty"`
		StatusResponse
		Instances *[]StatusResponse `json:"instances,omitempty"`
	}
	out := wireStopResponse{All: s.All, StatusResponse: s.StatusResponse}
	if s.All || len(s.Instances) > 0 {
		instances := s.Instances
		if instances == nil {
			instances = make([]StatusResponse, 0)
		}
		out.Instances = &instances
	}
	return json.Marshal(out)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, Error{Error: err.Error()})
}
