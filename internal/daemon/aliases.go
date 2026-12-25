package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/resolver"
)

// maxAliasStartRequestBytes bounds the small, optional alias-start request.
// Alias start derives its deployment from the daemon-local snapshot; callers
// do not send a deploy config or an engine credential.
const maxAliasStartRequestBytes = 4096

const (
	// AliasStatusOK marks a successfully resolved list entry.
	AliasStatusOK = "ok"
	// AliasStatusMissing marks a list entry whose alias could not be resolved.
	AliasStatusMissing = "missing"
)

// AliasMetadataResponse is the allow-listed metadata reply for an alias. It
// deliberately contains neither the resolver snapshot nor its environment,
// selection, source reference, serve arguments, or credentials.
type AliasMetadataResponse struct {
	Alias       string              `json:"alias"`
	SourceKind  resolver.SourceKind `json:"sourceKind"`
	Provider    string              `json:"provider"`
	Model       string              `json:"model"`
	ServedName  string              `json:"servedName,omitempty"`
	ContextSize int                 `json:"contextSize,omitempty"`
}

// AliasListEntry is one entry in GET /v1/aliases. Every entry has a status:
// AliasStatusOK for resolved aliases and AliasStatusMissing for failures.
// Resolved entries also carry the same safe metadata as AliasMetadataResponse;
// failed resolutions carry only Alias and Status=missing.
type AliasListEntry struct {
	Alias       string              `json:"alias"`
	Status      string              `json:"status"`
	SourceKind  resolver.SourceKind `json:"sourceKind,omitempty"`
	Provider    string              `json:"provider,omitempty"`
	Model       string              `json:"model,omitempty"`
	ServedName  string              `json:"servedName,omitempty"`
	ContextSize int                 `json:"contextSize,omitempty"`
}

// AliasListResponse is the allow-listed envelope returned by GET /v1/aliases.
// Aliases is always an array, including when the registry is empty.
type AliasListResponse struct {
	Aliases []AliasListEntry `json:"aliases"`
}

// AliasStartResponse is the allow-listed initial status returned by alias
// start. In particular, it does not expose the derived deploy config, serve
// arguments, local environment, log path, or engine credential state beyond
// the ordinary instance identity and deployment fields.
type AliasStartResponse struct {
	InstanceID  string `json:"instanceId"`
	State       string `json:"state"`
	Runner      string `json:"runner,omitempty"`
	Model       string `json:"model,omitempty"`
	ServedName  string `json:"servedName,omitempty"`
	ContextSize int    `json:"contextSize,omitempty"`
}

func (d *Daemon) resolveAlias(name string) (resolver.Snapshot, error) {
	if d.ResolveAlias != nil {
		return d.ResolveAlias(name)
	}
	return resolver.ResolveAlias(name)
}

func (d *Daemon) aliasNames() ([]string, error) {
	if d.ListAliases != nil {
		return d.ListAliases()
	}
	return resolver.ListAliases()
}

func aliasMetadata(name string, snapshot resolver.Snapshot) AliasMetadataResponse {
	provider := snapshot.Selection.Provider
	if provider == "" {
		provider = snapshot.DeployConfig.Runner
	}
	return AliasMetadataResponse{
		Alias:       name,
		SourceKind:  snapshot.SourceKind,
		Provider:    provider,
		Model:       sanitiseDeploymentValue(snapshot.DeployConfig.ModelID),
		ServedName:  sanitiseDeploymentValue(snapshot.DeployConfig.ServedModelName),
		ContextSize: snapshot.DeployConfig.ContextSize,
	}
}

func aliasListEntry(name string, snapshot resolver.Snapshot) AliasListEntry {
	metadata := aliasMetadata(name, snapshot)
	return AliasListEntry{
		Alias:       metadata.Alias,
		Status:      AliasStatusOK,
		SourceKind:  metadata.SourceKind,
		Provider:    metadata.Provider,
		Model:       metadata.Model,
		ServedName:  metadata.ServedName,
		ContextSize: metadata.ContextSize,
	}
}

func (d *Daemon) handleAliasList(w http.ResponseWriter, r *http.Request) {
	if !aliasTransportSecure(r) {
		writeAliasTransportError(w)
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("alias requests do not accept query parameters"))
		return
	}
	names, err := d.aliasNames()
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("reading the daemon alias registry"))
		return
	}
	sort.Strings(names)
	aliases := make([]AliasListEntry, 0, len(names))
	for _, name := range names {
		snapshot, err := d.resolveAlias(name)
		if err != nil {
			aliases = append(aliases, AliasListEntry{Alias: name, Status: AliasStatusMissing})
			continue
		}
		aliases = append(aliases, aliasListEntry(name, snapshot))
	}
	writeJSON(w, http.StatusOK, AliasListResponse{Aliases: aliases})
}

func (d *Daemon) handleAliasMetadata(w http.ResponseWriter, r *http.Request) {
	if !aliasTransportSecure(r) {
		writeAliasTransportError(w)
		return
	}
	name, ok := aliasPathValue(w, r)
	if !ok {
		return
	}
	snapshot, err := d.resolveAlias(name)
	if err != nil {
		writeAliasResolutionError(w, name, err)
		return
	}
	writeJSON(w, http.StatusOK, aliasMetadata(name, snapshot))
}

func (d *Daemon) handleAliasStart(w http.ResponseWriter, r *http.Request) {
	if !aliasTransportSecure(r) {
		writeAliasTransportError(w)
		return
	}
	name, ok := aliasPathValue(w, r)
	if !ok {
		return
	}
	if !validAliasStartRequest(r) {
		writeError(w, http.StatusBadRequest, fmt.Errorf(
			"alias start request must be empty or an empty JSON object; deploy configs and credentials are not accepted"))
		return
	}
	snapshot, err := d.resolveAlias(name)
	if err != nil {
		writeAliasResolutionError(w, name, err)
		return
	}
	var argv []string
	if d.BuildAliasArgv != nil {
		var err error
		argv, err = d.BuildAliasArgv(snapshot)
		if err == nil && len(argv) == 0 {
			err = fmt.Errorf("alias command builder returned no command")
		}
		if err != nil {
			writeAliasStartError(w, d, err)
			return
		}
	}
	status, err := d.startInstance(StartRequest{
		DeployConfig: snapshot.DeployConfig,
		EngineAPIKey: snapshot.EngineAPIKey,
	}, argv)
	if err != nil {
		writeAliasStartError(w, d, err)
		return
	}
	writeJSON(w, http.StatusOK, AliasStartResponse{
		InstanceID:  status.InstanceID,
		State:       status.State,
		Runner:      status.Runner,
		Model:       sanitiseDeploymentValue(status.Model),
		ServedName:  sanitiseDeploymentValue(status.ServedName),
		ContextSize: status.ContextSize,
	})
}

// aliasPathValue validates the path value before the resolver can read the
// registry. The error is fixed rather than echoing the value: a malformed
// value can itself contain a credential-bearing URL.
func aliasPathValue(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf(
			"alias requests do not accept query parameters"))
		return "", false
	}
	name := r.PathValue("alias")
	if err := resolver.ValidateAlias(name); err != nil {
		writeInvalidAliasError(w)
		return "", false
	}
	return name, true
}

// validAliasStartRequest accepts no body or an empty JSON object only. Unknown
// fields, deploy configs, credentials, arrays, null, and trailing JSON values
// are all rejected without including any request content in the diagnostic.
func validAliasStartRequest(r *http.Request) bool {
	if r.Body == nil {
		return true
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxAliasStartRequestBytes+1))
	if err != nil || len(body) > maxAliasStartRequestBytes {
		return false
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return true
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil || len(fields) != 0 {
		return false
	}
	return true
}

// requestTransportSecure permits loopback HTTP for local clients and requires
// TLS for every non-loopback alias request. Other control routes retain the
// multi-engine base's transport behaviour.
func requestTransportSecure(r *http.Request) bool {
	return r.TLS != nil || requestLocal(r)
}

// aliasTransportSecure is retained for the alias handlers' defence in depth.
func aliasTransportSecure(r *http.Request) bool {
	return requestTransportSecure(r)
}

// aliasAuthenticated closes the tokenless remote-alias path without changing
// authentication for any other control route. A configured token is already
// enforced by authenticated in Handler; this middleware only covers the
// tokenless case and only for alias paths.
func aliasAuthenticated(token string, next http.Handler) http.Handler {
	if token != "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.URL.Path == "/v1/aliases" || strings.HasPrefix(r.URL.Path, "/v1/aliases/")) && !requestLocal(r) {
			writeError(w, http.StatusUnauthorized, fmt.Errorf("missing or invalid bearer token"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func requestLoopback(r *http.Request) bool {
	if requestFromUnix(r) {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// aliasRequestLoopback is kept as a small compatibility wrapper for tests and
// callers that used the alias-specific helper.
func aliasRequestLoopback(r *http.Request) bool {
	return requestLoopback(r)
}

func writeInvalidAliasError(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, fmt.Errorf(
		"invalid alias: use a registered alias name, not a path or URL"))
}

// aliasPathHasDotSegment rejects dot segments before ServeMux can clean them
// into a different, valid alias path. URL.Path is decoded, so this also covers
// percent-encoded dot segments.
func aliasPathHasDotSegment(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/v1/aliases/") {
		return false
	}
	for _, segment := range strings.Split(r.URL.Path, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

const unmatchedRequestPath = "/unmatched"

// requestLogPath returns only a registered route template or a fixed
// placeholder. In particular, it never returns URL.Path, RawPath, RequestURI,
// or a path value: those can contain queries, credentials, or an unmatched raw
// URI. ServeMux's Pattern is itself one of our constant registrations; the
// whitelist keeps that guarantee even if a handler is used unusually.
func requestLogPath(r *http.Request) string {
	if r.URL == nil {
		return unmatchedRequestPath
	}
	pattern := r.Pattern
	if pattern != "" {
		if method, path, ok := strings.Cut(pattern, " "); ok {
			if method != r.Method {
				return unmatchedRequestPath
			}
			pattern = path
		}
		for _, route := range Routes() {
			_, routePath, _ := strings.Cut(route.Pattern, " ")
			if pattern == routePath {
				return routePath
			}
		}
		// The subtree fallback handles path-shaped aliases that do not match the
		// single-segment route. Its name is safe even when the alias is not.
		if pattern == "/v1/aliases/" {
			if r.Method == http.MethodPost {
				return "/v1/aliases/{alias}/start"
			}
			return "/v1/aliases/{alias}"
		}
		return unmatchedRequestPath
	}

	// Authentication and transport refusals happen before the mux, so Pattern
	// is empty there. Match only to choose a constant template; the raw path is
	// never returned. This also keeps direct uses of requestLogPath safe.
	for _, route := range Routes() {
		method, routePath, _ := strings.Cut(route.Pattern, " ")
		if method == r.Method && routePathMatches(routePath, r.URL.Path) {
			return routePath
		}
	}
	if strings.HasPrefix(r.URL.Path, "/v1/aliases/") {
		if r.Method == http.MethodPost {
			return "/v1/aliases/{alias}/start"
		}
		return "/v1/aliases/{alias}"
	}
	return unmatchedRequestPath
}

// routePathMatches recognizes the shape of a registered route without exposing
// any of its concrete values. Dynamic segments must be non-empty.
func routePathMatches(template, path string) bool {
	want := strings.Split(strings.TrimPrefix(template, "/"), "/")
	got := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(want) != len(got) {
		return false
	}
	for i, segment := range want {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			if got[i] == "" {
				return false
			}
			continue
		}
		if segment != got[i] {
			return false
		}
	}
	return true
}

func writeTransportError(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, fmt.Errorf(
		"remote control API requires TLS; use an HTTPS endpoint"))
}

func writeAliasTransportError(w http.ResponseWriter) {
	writeTransportError(w)
}

func writeAliasResolutionError(w http.ResponseWriter, name string, err error) {
	switch {
	case errors.Is(err, resolver.ErrAliasNotFound):
		writeError(w, http.StatusNotFound, fmt.Errorf(
			"alias %q not found; register it with `spinloop alias`", name))
	case errors.Is(err, resolver.ErrInvalidAlias):
		writeInvalidAliasError(w)
	default:
		// Resolver errors can contain local paths or remote references. Do not
		// echo them here: either can carry a credential or credential-bearing URL.
		writeError(w, http.StatusBadRequest, fmt.Errorf(
			"alias resolution failed; check the daemon-local Spinloop, .env, ENV, and preset configuration"))
	}
}

func writeAliasStartError(w http.ResponseWriter, _ *Daemon, _ error) {
	// StartInstance errors can include engine arguments or local paths. Keep
	// alias diagnostics sanitised; the explicit /v1/start route retains its
	// existing error behaviour.
	writeError(w, http.StatusBadRequest, fmt.Errorf(
		"alias start failed; check the derived deployment and daemon engine configuration"))
}
