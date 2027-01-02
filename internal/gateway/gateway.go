// The fleet gateway: one OpenAI-compatible endpoint in front of a fleet. It
// answers agent requests with the fleet's own selector, holds each node's
// engine key, and wakes a node when nothing is serving what a request asks
// for — so a machine running an agent needs nothing but a URL and one token.
//
// It is a foreground process, the way `spinloop serve` is: it holds the fleet
// file it serves, and a machine that hosts agents names the address it prints
// in that file's gateway section.

package gateway

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/inference"
)

// DefaultListen is where the gateway answers when --listen is not given: a
// fixed port on every interface, so a fleet file's gateway section can name
// one address without knowing the machine it lands on.
const DefaultListen = ":4000"

// DefaultMaxRequestBytes is the largest completion request body the gateway
// reads when --max-request-bytes is not given. A request carries a whole
// conversation, so the figure sits well above a long agent turn.
const DefaultMaxRequestBytes int64 = 64 << 20

// LoopbackListen is where `--loopback` binds the gateway: the default port on
// loopback, the safe bind a local-only gateway wants — one that Listen's token
// check accepts without a token.
const LoopbackListen = "127.0.0.1:4000"

// cacheTTL is how long a fan-out reading stays fresh for routing. A burst of
// requests pays one fan-out, not one each; a request older than this sees the
// fleet as it is now. A variable so tests do not wait.
var cacheTTL = 2 * time.Second

// sourcesTTL is how long the reading of what each node's own source describes
// stays fresh for the models list. A source changes on a deploy, not on a
// request, so this is far longer than the status reading's: the cost is
// reading each node's Spinloop and its preset, which a burst of models
// requests must not pay per request. A variable so tests do not wait.
var sourcesTTL = 30 * time.Second

// pathsServed is the surface the gateway answers, for the 404 that names it.
var pathsServed = []string{
	"/v1/models", "/v1/chat/completions", "/v1/completions", "/v1/fleet", "/health",
}

// Options shapes a handler beyond the fleet it serves.
type Options struct {
	// ConfigFor resolves the deploy config a candidate node would be started
	// with — each node's own Spinloop source. nil disables waking: nothing can
	// be started, and a request nothing is serving fails saying so.
	ConfigFor fleet.ConfigFor
	// Log receives the gateway's log lines; nil discards them.
	Log *slog.Logger
	// Now is the clock the reading cache ages against; nil uses time.Now.
	Now func() time.Time
	// MaxRequestBytes is the largest completion request body the gateway
	// accepts; a larger one is answered 413. Zero or less uses
	// DefaultMaxRequestBytes.
	MaxRequestBytes int64
	// Version is the spinloop binary's build-time version string, reported in
	// the /health response. Empty means "dev", the binary's default.
	Version string
}

// Handler is the gateway: the fleet it serves, the token its callers present,
// and the state a burst of requests shares — the last reading of the fleet,
// and the reading's age.
type Handler struct {
	cfg    *fleet.Config
	token  string
	cfgFor fleet.ConfigFor
	log    *slog.Logger
	now    func() time.Time

	maxRequestBytes int64
	version         string

	mu         sync.Mutex
	results    []fleet.NodeResult
	at         time.Time
	wakeable   map[string]wakeableModel
	wakeableAt time.Time
	standings  map[string]string // each node's standing at the last fan-out; nil until the first
}

// wakeableModel is what a request could start a node with: the model it would
// be started with, under the served-name-first naming, and the context size
// the config it would start with declares.
type wakeableModel struct {
	Name        string
	ContextSize int
}

// New builds a gateway handler over a resolved fleet file. The token is the
// one callers must present — empty on loopback, where none is needed, as the
// daemon's control API allows.
func New(cfg *fleet.Config, token string, opts Options) *Handler {
	log := opts.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	maxBytes := opts.MaxRequestBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxRequestBytes
	}
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	return &Handler{cfg: cfg, token: token, cfgFor: opts.ConfigFor, log: log, now: now, maxRequestBytes: maxBytes, version: version}
}

// Listen opens the gateway's listener, applying the daemon's exposure rule:
// a non-loopback address is refused without a token, because it would put an
// engine's full output on the network for anyone to read.
func Listen(addr, token string) (net.Listener, error) {
	if token == "" && !loopbackAddr(addr) {
		return nil, fmt.Errorf(
			"refusing to listen on non-loopback %q without a token: "+
				"pass --api-token-file <path>, set %s or %s, or pass --api-token — "+
				"or bind loopback, e.g. --listen 127.0.0.1:4000, which needs none",
			addr, fleet.GatewayTokenEnvVar, fleet.DefaultGatewayTokenEnv)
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

// Topology is what the gateway reports the fleet to be: its nodes, with the
// tags the file gives them and the serving facts they report, and the
// file's fleet-level settings. It is how a process that holds no fleet file
// learns what the fleet is: the gateway's file is the single source of truth,
// and this is that truth, joined with what the nodes say.
type Topology struct {
	// Wake is whether the fleet starts an engine on a node that is not
	// running one: the file's policy, with its default made visible.
	Wake bool `json:"wake"`
	// Prefer is how the fleet ranks several matching nodes, as the file
	// declares it: absent where the file declares nothing.
	Prefer string `json:"prefer,omitempty"`
	// Nodes is the fleet, in the file's order.
	Nodes []NodeTopology `json:"nodes"`
}

// NodeTopology is one node as the topology reports it: the file's claims
// about it and the facts it reports, or the failure of reaching it.
type NodeTopology struct {
	// Name and Kind are the file's: the node's identity and how the fleet
	// reaches it.
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Tags is what the file gives the node: its description of what work the
	// node takes on. Absent where the file gives it none.
	Tags map[string]string `json:"tags,omitempty"`
	// State is the node's state — the daemon's, where it answers, and the
	// way the call to it ended, where it does not: a node that does not
	// answer is reported, not an error. "ambiguous" means multiple instances
	// are present; Instances carries their explicit identities.
	State     string                  `json:"state"`
	Instances []daemon.StatusResponse `json:"instances,omitempty"`
	// Detail is the failure's text where the node did not answer; empty
	// where it did.
	Detail string `json:"detail,omitempty"`
	// Model and ServedName are what the running engine serves: the model id
	// and the name it answers under where it reports one. Absent where
	// nothing is running.
	Model      string `json:"model,omitempty"`
	ServedName string `json:"servedName,omitempty"`
	// Ready is whether the running engine has answered its own health
	// check: "ready" or "not-ready", absent where it does not apply.
	Ready string `json:"ready,omitempty"`
	// LastActiveAt is when the engine last did work, RFC 3339, absent until
	// it has.
	LastActiveAt string `json:"lastActiveAt,omitempty"`
	// WakeableModel is the model a request would start a node that is not
	// running with, from its own source: named where the source describes
	// one and the fleet wakes, and absent for a running node, a node whose
	// source describes no model, and a fleet that does not wake.
	WakeableModel string `json:"wakeableModel,omitempty"`
}

// ServeHTTP is the gateway's whole surface: the paths it serves, a health
// check that touches no node, and a 404 that names the rest.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var handler http.HandlerFunc
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/health":
		handler = h.handleHealth
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		handler = h.handleModels
	case r.Method == http.MethodGet && r.URL.Path == "/v1/fleet":
		handler = h.handleTopology
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/v1/completions"):
		handler = h.handleCompletion
	default:
		handler = func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusNotFound, fmt.Errorf(
				"the gateway serves %s, not %s %s", strings.Join(pathsServed, ", "), r.Method, r.URL.Path))
		}
	}
	h.authenticate(handler)(w, r)
}

// authenticate gates every request behind the bearer token, on the daemon's
// terms: an empty token means no auth, which Listen permits on loopback only.
func (h *Handler) authenticate(next http.HandlerFunc) http.HandlerFunc {
	if h.token == "" {
		return next
	}
	want := []byte("Bearer " + h.token)
	return func(w http.ResponseWriter, r *http.Request) {
		got := []byte(r.Header.Get("Authorization"))
		if subtle.ConstantTimeCompare(got, want) != 1 {
			writeError(w, http.StatusUnauthorized, fmt.Errorf("missing or invalid bearer token"))
			return
		}
		next(w, r)
	}
}

// handleHealth answers that the gateway is up, and reports the gateway's own
// build-time version string. It contacts no node on purpose: it is how an
// operator tells the gateway down from the fleet down and answers "is this
// gateway on the release I expect?" without SSH access.
func (h *Handler) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": h.version})
}

func resultInstances(res fleet.NodeResult) []daemon.StatusResponse {
	if res.InstancesKnown || len(res.Instances) > 0 {
		return res.Instances
	}
	if res.Status.InstanceID != "" || res.Status.State == string(daemon.StateRunning) {
		return []daemon.StatusResponse{res.Status}
	}
	return nil
}

func nodeHasRunningInstance(res fleet.NodeResult) bool {
	for _, inst := range resultInstances(res) {
		if inst.State == string(daemon.StateRunning) {
			return true
		}
	}
	return false
}

// handleModels lists what a request can reach, in the OpenAI list shape: what
// the running nodes report, and — when the fleet allows waking — what a
// stopped node's own source describes, so a client sees the models it can ask
// for. Served name first, duplicates once. Nothing reachable is an empty
// list, not an error.
func (h *Handler) handleModels(w http.ResponseWriter, r *http.Request) {
	results := h.reading(r.Context())
	wakeable := h.wakeableModels(r.Context())
	seen := map[string]bool{}
	data := []map[string]any{}
	add := func(name string, contextSize int) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		item := map[string]any{"id": name, "object": "model"}
		if contextSize > 0 {
			item["contextSize"] = contextSize
		}
		data = append(data, item)
	}
	for _, res := range results {
		if !res.OK() {
			continue
		}
		for _, inst := range resultInstances(res) {
			if inst.State != string(daemon.StateRunning) {
				continue
			}
			name := inst.ServedName
			if name == "" {
				name = inst.Model
			}
			add(name, inst.ContextSize)
		}
	}
	for _, res := range results {
		if !res.OK() || nodeHasRunningInstance(res) {
			// A running engine is never displaced to make room, so a running
			// node's source's model is not one this gateway would answer; a
			// node that does not answer its status cannot be started either.
			continue
		}
		wk, ok := wakeable[res.Name]
		if ok {
			add(wk.Name, wk.ContextSize)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// wakeableModels is what a request could start: for each node for which
// waking is allowed (its own `wake` setting, or the fleet's when it names
// none), the model it would be started with, under the served-name-first
// naming a running node reports. A daemon node's model comes from its own
// Spinloop source; a cloud node's comes from its own stats reply. It is
// resolved at most once per sourcesTTL, shared by every models request —
// which bounds how often a cloud node's resolution pays a live control-
// plane call, the same way it bounds how often a daemon node's pays a
// Spinloop file read.
func (h *Handler) wakeableModels(ctx context.Context) map[string]wakeableModel {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.wakeable != nil && h.now().Sub(h.wakeableAt) < sourcesTTL {
		return h.wakeable
	}
	cfgFor := h.combinedConfigFor(ctx)
	m := map[string]wakeableModel{}
	for _, entry := range h.cfg.Nodes {
		if !h.cfg.NodeWakes(entry) {
			continue
		}
		dc, err := cfgFor(entry)
		if err != nil {
			continue
		}
		name := dc.ServedModelName
		if name == "" {
			name = dc.ModelID
		}
		if name != "" {
			m[entry.Name] = wakeableModel{Name: name, ContextSize: dc.ContextSize}
		}
	}
	h.wakeable = m
	h.wakeableAt = h.now()
	return m
}

// cloudConfigFor resolves what a kind: cloud node would be started with:
// the node's stored deploy config, read from its stats reply. The
// status reply a fan-out already holds is no good for this — the control
// plane only relays deploy facts on the status reply while the node
// is running (see the status-relay requirement in remote-node's spec), so
// a stopped node's status names nothing served even
// though it is deployed. The stats reply carries the runner and model id
// unconditionally, since the stats Lambda reads the deploy config directly
// rather than relaying it alongside instance state; an undeployed
// node's stats read fails outright (no config to read), which is
// what "nothing deployed" looks like here. It carries the served name
// alongside the model id too, the same field the deploy config's ALIAS
// sets, so a stopped cloud node's wakeable name matches what it reported
// while running rather than falling back to the bare model id.
func (h *Handler) cloudConfigFor(ctx context.Context) fleet.ConfigFor {
	return func(entry fleet.NodeConfig) (inference.DeployConfig, error) {
		node, err := h.cfg.NewNode(ctx, entry)
		if err != nil {
			return inference.DeployConfig{}, err
		}
		stats, err := node.Metrics(ctx)
		if err != nil {
			return inference.DeployConfig{}, fmt.Errorf("%s: %w (run `spinloop cloud deploy` if nothing is deployed)", entry.Name, err)
		}
		return inference.DeployConfig{ModelID: stats.ModelID, ServedModelName: stats.ServedName, ContextSize: stats.ContextSize}, nil
	}
}

// combinedConfigFor resolves what any node — daemon or remote — would be
// started with: a daemon node through the gateway's own cfgFor (its
// Spinloop source), a cloud node through its own stats reply
// (cloudConfigFor). A daemon node fails the way it always has when the
// gateway holds no cfgFor at all; a cloud node's resolution does not
// depend on cfgFor, so it still works when the gateway was built with none.
func (h *Handler) combinedConfigFor(ctx context.Context) fleet.ConfigFor {
	cloudFor := h.cloudConfigFor(ctx)
	return func(entry fleet.NodeConfig) (inference.DeployConfig, error) {
		if entry.Kind == fleet.KindCloud {
			return cloudFor(entry)
		}
		if h.cfgFor == nil {
			return inference.DeployConfig{}, fmt.Errorf(
				"this gateway can wake no node: it has no way to resolve a node's Spinloop source")
		}
		return h.cfgFor(entry)
	}
}

// handleTopology answers with the fleet's topology: the reading the models
// list and the routing take, joined with the file's claims about each node
// and its fleet-level settings. A node that does not answer is reported in
// its place, the way the fleet's own views report it, rather than failing
// the whole reply.
func (h *Handler) handleTopology(w http.ResponseWriter, r *http.Request) {
	results := h.reading(r.Context())
	wakeable := h.wakeableModels(r.Context())

	topo := Topology{Wake: h.cfg.Wakes(), Prefer: string(h.cfg.Prefer)}
	topo.Nodes = make([]NodeTopology, 0, len(results))
	for _, res := range results {
		entry, ok := h.cfg.Node(res.Name)
		nt := NodeTopology{Name: res.Name}
		if ok {
			nt.Kind = entry.Kind
			nt.Tags = entry.Tags
		}
		if !res.OK() {
			nt.State = string(res.Outcome)
			nt.Detail = res.Detail()
		} else {
			st := res.Status
			nt.State = st.State
			nt.Instances = res.Instances
			if len(res.Instances) > 1 {
				nt.State = "ambiguous"
			}
			nt.Model = st.Model
			nt.ServedName = st.ServedName
			nt.Ready = st.Ready
			nt.LastActiveAt = st.LastActiveAt
			// A running engine is never displaced to make room, so only a
			// node that is not running reports what a request would start it
			// with — and wakeableModels already holds nothing when the fleet
			// does not wake or no source can be resolved.
			if st.State != string(daemon.StateRunning) {
				if wk, ok := wakeable[res.Name]; ok {
					nt.WakeableModel = wk.Name
				}
			}
		}
		topo.Nodes = append(topo.Nodes, nt)
	}
	writeJSON(w, http.StatusOK, topo)
}

// reading returns the fleet's last fan-out, taking one when the last is stale.
// It is the whole freshness story: a burst of requests shares one reading,
// and a request older than cacheTTL sees the fleet as it is now. The mutex is
// held for the fan-out, so requests that arrive mid-fan-out wait for it and
// take its result rather than fanning out again.
func (h *Handler) reading(ctx context.Context) []fleet.NodeResult {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.results != nil && h.now().Sub(h.at) < cacheTTL {
		return h.results
	}
	h.results = h.cfg.FanOut(ctx, fleet.StatusCall)
	h.at = h.now()
	h.markChanges(h.results)
	return h.results
}

// standing is a node's position as one reading reports it: whether it
// answers, its engine's state, and — while running — what it serves.
// Readiness is deliberately absent: a starting engine answering is the wake
// path's story, told by the waiting and woke lines, not a change of standing.
func standing(res fleet.NodeResult) string {
	if !res.OK() {
		return string(res.Outcome)
	}
	if res.Status.State == string(daemon.StateRunning) {
		name := res.Status.ServedName
		if name == "" {
			name = res.Status.Model
		}
		if name != "" {
			return res.Status.State + ":" + name
		}
	}
	return res.Status.State
}

// markChanges compares a fresh fan-out against the standings of the last
// and logs one line per node whose standing moved. The first reading only
// seeds: a gateway that starts against a half-up fleet found those standings
// as they were — it watched nothing change. Holds h.mu, the fan-out's own
// lock; the diff is per-node string comparisons and the log call it makes
// is at most one per changed node, at most once per cache window.
func (h *Handler) markChanges(results []fleet.NodeResult) {
	if h.standings == nil {
		h.standings = make(map[string]string, len(results))
		for _, res := range results {
			h.standings[res.Name] = standing(res)
		}
		return
	}
	for _, res := range results {
		now := standing(res)
		if was, seen := h.standings[res.Name]; seen && was != now {
			h.log.Info("topology",
				slog.String("node", res.Name),
				slog.String("was", was),
				slog.String("now", now))
		}
		h.standings[res.Name] = now
	}
}

// LogStart speaks the gateway's startup banner: which fleet file this
// process serves, where it listens, whether it demands a token, its wake
// policy and body limit, its build. It is the answer to "did this start
// from the file and the flags I think it did?" without shell access — and
// on Lambda, where every cold start re-reads the bundled fleet, it is the
// one line saying what that start was. The handler composes it from what
// it already holds, so foreground and cloud say the same facts the same way.
func (h *Handler) LogStart(listen string) {
	auth := "none"
	if h.token != "" {
		auth = "token"
	}
	attrs := []any{
		slog.String("fleet", h.cfg.Path),
		slog.String("listen", listen),
		slog.String("auth", auth),
		slog.Bool("wake", h.cfg.Wakes()),
		slog.Int64("max-request-bytes", h.maxRequestBytes),
		slog.Int("nodes", len(h.cfg.Nodes)),
		// New defaults an unnamed build to "dev", so the banner always
		// knows what it is; only a preference the file never names is
		// left off rather than guessed at.
		slog.String("version", h.version),
	}
	if prefer := string(h.cfg.Prefer); prefer != "" {
		attrs = append(attrs, slog.String("prefer", prefer))
	}
	h.log.Info("starting", attrs...)
}

// handleCompletion routes a completion request to the node serving its model,
// waking one when nothing is and the fleet file allows it. The request's one
// log line is written when its response has ended — see logRouted — so the
// line's outcome is what the caller actually received, not a hope.
func (h *Handler) handleCompletion(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	ctx := r.Context()
	model, stream, body, err := requestModel(w, r, h.maxRequestBytes)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			reason := fmt.Errorf(
				"the request body is larger than the gateway's limit of %d bytes: raise it with --max-request-bytes",
				tooLarge.Limit)
			writeError(w, http.StatusRequestEntityTooLarge, reason)
			h.logRefused(ctx, "", -1, http.StatusRequestEntityTooLarge, reason, start)
			return
		}
		writeError(w, http.StatusBadRequest, err)
		h.logRefused(ctx, "", len(body), http.StatusBadRequest, err, start)
		return
	}
	if model == "" {
		reason := fmt.Errorf("the request names no model: completion requests need a `model` field")
		writeError(w, http.StatusBadRequest, reason)
		h.logRefused(ctx, "", len(body), http.StatusBadRequest, reason, start)
		return
	}
	prefer, err := h.cfg.Preference("")
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		h.logRefused(ctx, model, len(body), http.StatusBadRequest, err, start)
		return
	}
	want := fleet.Want{Model: model, Prefer: prefer}

	results := h.reading(ctx)
	choice, err := h.cfg.Choose(ctx, h.reachable(results), want)
	if err != nil {
		var none *fleet.ErrNoneServing
		if !errors.As(err, &none) {
			writeError(w, http.StatusBadGateway, err)
			h.logRefused(ctx, model, len(body), http.StatusBadGateway, err, start)
			return
		}
		choice, err = h.routeNothingServing(ctx, want, none)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, err)
			h.logRefused(ctx, model, len(body), http.StatusServiceUnavailable, err, start)
			return
		}
	}

	rec := &statusRecorder{ResponseWriter: w, start: start}
	h.proxy(rec, r, body, choice)
	h.logRouted(ctx, model, stream, body, choice, rec)
}

// logRouted writes the routed request's one line, once its response has
// ended: what was asked for (model, size, stream flag), who served it and
// whether this request woke them, and how the exchange ended (status, the
// caller's first byte, the span the gateway held the request — a cold
// request's wait behind a starting engine or a wake is inside that
// duration, which is the number an operator chasing a slow request wants).
// An engine the gateway could not reach at all is an Error with the failure
// named: this is that request's only line, so the failure rides here rather
// than in a second one. An engine's own 4xx or 5xx is an Info line with its
// status — the gateway served that exchange; the engine owns its error. No
// part of the body ever reaches the log: bytes is its length, nothing more.
func (h *Handler) logRouted(ctx context.Context, model string, stream bool, body []byte, choice *fleet.Choice, rec *statusRecorder) {
	status, first := rec.result()
	attrs := []any{
		slog.String("model", model),
		slog.String("node", choice.Node.Name),
		slog.Bool("woken", choice.Woken),
		slog.Int("bytes", len(body)),
		slog.Int("resp_bytes", rec.written),
		slog.Bool("stream", stream),
		slog.Int("status", status),
		slog.Duration("ttfb", first.Sub(rec.start)),
		slog.Duration("duration", time.Since(rec.start)),
	}
	level := slog.LevelInfo
	if rec.proxyErr != nil {
		level = slog.LevelError
		attrs = append(attrs, slog.String("error", rec.proxyErr.Error()))
	}
	h.log.Log(ctx, level, "routed", attrs...)
}

// logRefused writes the one line for a completion the gateway answered
// without routing: the refusal is the whole exchange, so the line names its
// status and reason, and describes the request as far as the refusal
// reached it — a model only where one parsed, bytes only where the body was
// read in full (a 413 read no further than the limit, and its reason names
// that number instead). Refused is `Warn`, not `Error`: nothing the gateway
// failed — a caller sent something unusable, or the fleet has nothing to
// serve and nothing to wake — but either is worth an operator's eye, and a
// flood of these lines is exactly the signal of a misconfigured agent.
// No part of the body travels here either.
func (h *Handler) logRefused(ctx context.Context, model string, size, status int, reason error, start time.Time) {
	attrs := make([]any, 0, 5)
	if model != "" {
		attrs = append(attrs, slog.String("model", model))
	}
	if size >= 0 {
		attrs = append(attrs, slog.Int("bytes", size))
	}
	attrs = append(attrs,
		slog.Int("status", status),
		slog.Duration("duration", time.Since(start)),
		slog.String("error", reason.Error()),
	)
	h.log.Log(ctx, slog.LevelWarn, "refused", attrs...)
}

// requestModel pulls the model and stream flags out of a completion request
// and returns them with the full body, which the proxy must forward
// unmodified. A body larger than limit returns an error wrapping
// *http.MaxBytesError with no body, and any other failed read returns an
// error, so a body that was not read in full is never returned — a body
// that was read in full but parses badly still travels with its error. A
// body that is not a JSON object fails saying so, rather than being routed
// at a guess. A body that carries no stream key asks to stream nothing: the
// flag is the caller's request, not the reply's shape.
func requestModel(w http.ResponseWriter, r *http.Request, limit int64) (string, bool, []byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return "", false, nil, fmt.Errorf("reading the request: %w", err)
	}
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			// The body came in full — only its JSON failed — so it travels
			// with the error, and the refusal line can name its size. The
			// body-limit path above, which read no such thing, returns none.
			return "", false, body, fmt.Errorf("the request is not a JSON body: %v", err)
		}
	}
	return req.Model, req.Stream, body, nil
}

// statusRecorder wraps the caller's ResponseWriter for one proxied
// completion to record what the caller actually received: the status, and
// when its first byte arrived. A proxy failure is recorded here too, so the
// request's one log line can carry the whole outcome the caller never sees
// in any other line. It must not disturb the proxying it observes: Flush
// passes through so the reverse proxy's per-write flushing keeps a streamed
// reply moving, and Unwrap lets http.ResponseController reach the writer
// underneath.
type statusRecorder struct {
	http.ResponseWriter
	start      time.Time // when the request entered the gateway
	status     int       // the first status written; zero until one is
	firstWrite time.Time // when the caller's first byte went out; zero until one did
	written    int       // bytes handed to the caller; a count, never a peek
	proxyErr   error     // a failure to reach the engine, if the proxy reported one
}

// Write counts the reply flowing past to the caller. It reads nothing: the
// gateway stays indifferent to the reply's shape, and the routed line gains
// only a length.
func (s *statusRecorder) Write(p []byte) (int, error) {
	if s.firstWrite.IsZero() {
		s.firstWrite = time.Now()
	}
	n, err := s.ResponseWriter.Write(p)
	s.written += n
	return n, err
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
		if s.firstWrite.IsZero() {
			s.firstWrite = time.Now()
		}
		s.ResponseWriter.WriteHeader(code)
	}
}

func (s *statusRecorder) Flush() {
	if fl, ok := s.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// result is the exchange as recorded: the status Go itself would have
// written had none been (200), and the first byte's arrival, which is the
// request's end for a caller that received nothing.
func (s *statusRecorder) result() (int, time.Time) {
	status, first := s.status, s.firstWrite
	if status == 0 {
		status = http.StatusOK
	}
	if first.IsZero() {
		first = time.Now()
	}
	return status, first
}

// reachable marks the running engines the gateway cannot reach as not
// candidates: a node whose engine is bound to loopback, without an override
// taking responsibility for reachability, answers only on its own machine, so
// selecting it would hold a request for the wake timeout at best. The mark
// carries the daemon's own explanation, which names the bind and the fix, so
// a fleet where that is the only match fails saying so.
func (h *Handler) reachable(results []fleet.NodeResult) []fleet.NodeResult {
	out := make([]fleet.NodeResult, len(results))
	for i, res := range results {
		out[i] = res
		if !res.OK() {
			continue
		}
		entry, ok := h.cfg.Node(res.Name)
		if !ok {
			continue
		}
		if res.InstancesKnown || len(res.Instances) > 0 {
			filtered := make([]daemon.StatusResponse, 0, len(res.Instances))
			var firstErr error
			for _, inst := range res.Instances {
				if inst.State != string(daemon.StateRunning) {
					filtered = append(filtered, inst)
					continue
				}
				if _, err := h.cfg.EngineBaseURL(entry, inst); err != nil {
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				filtered = append(filtered, inst)
			}
			out[i].Instances = filtered
			if firstErr != nil && !nodeHasRunningInstance(fleet.NodeResult{Instances: filtered}) {
				out[i].Outcome = fleet.OutcomeUnreachable
				out[i].Err = firstErr
			}
			continue
		}
		if res.Status.State != string(daemon.StateRunning) {
			continue
		}
		if _, err := h.cfg.EngineBaseURL(entry, res.Status); err != nil {
			out[i] = fleet.NodeResult{
				Name:    res.Name,
				Outcome: fleet.OutcomeUnreachable,
				Err:     err,
				Status:  res.Status,
				At:      res.At,
			}
		}
	}
	return out
}

// routeNothingServing answers a request that nothing in the fleet is serving.
// A node already running the wanted model whose engine has not answered yet is
// waited for rather than passed over: it is loading the weights this request
// needs, so it serves sooner than a node started from cold, and waking a
// second node would leave two engines up for one request.
func (h *Handler) routeNothingServing(ctx context.Context, want fleet.Want, none *fleet.ErrNoneServing) (*fleet.Choice, error) {
	if starting := h.cfg.Loading(none.Results, want); len(starting) > 0 {
		h.log.Info("waiting for a starting engine",
			slog.String("model", want.Model),
			slog.String("node", starting[0].Name))
		return h.cfg.WaitLoading(ctx, want, none.Results, h.progress())
	}
	return h.wakeFor(ctx, want, none.Results)
}

// progress adapts the fleet's progress reporting to the gateway's log, which
// is where a held request's waiting has to be visible: the caller is given
// nothing until the request completes.
func (h *Handler) progress() fleet.Waker {
	return func(format string, args ...any) {
		h.log.Info(strings.TrimSuffix(fmt.Sprintf(format, args...), "\n"))
	}
}

// wakeFor starts a node for a request nothing is serving, when waking is
// allowed for at least one node in the fleet, and holds the request until
// the engine answers. A concurrent request waking the same node loses its
// start to a 409 and takes the node the other one started — the same
// engine, the same wait.
//
// A node whose resolved config matches the request but whose own waking is
// disabled is left for Wake to refuse itself, the same way it refuses a node
// whose config does not match: Wake's per-candidate loop already names it
// ("waking is disabled for this node") in the refusal it reports when
// nothing else can serve the request either.
func (h *Handler) wakeFor(ctx context.Context, want fleet.Want, results []fleet.NodeResult) (*fleet.Choice, error) {
	none := &fleet.ErrNoneServing{Results: results, Want: want, Path: h.cfg.Path}
	matching := h.matchingConfigFor(want.Model, h.combinedConfigFor(ctx))
	if !h.cfg.AnyNodeWakes() {
		return nil, h.refuseWake(want, none, matching)
	}
	// The wake keeps its own clock: the routed line's duration spans the
	// caller's whole wait, while this line answers the narrower question —
	// how long bringing this engine up took. Only a wake that actually
	// started a node speaks; a request that merely waited behind one
	// already loading told its story in the waiting line.
	started := time.Now()
	choice, err := h.cfg.Wake(ctx, want, matching, results, h.progress())
	if err == nil && choice.Woken {
		h.log.Info("woke",
			slog.String("node", choice.Node.Name),
			slog.String("model", want.Model),
			slog.Duration("waited", time.Since(started)))
	}
	return choice, err
}

// refuseWake is the no-node-wakes answer: nothing is started, and the
// failure names the node whose source describes the model and the command
// that would start it — or, when no source describes it, that there is
// nothing to start.
func (h *Handler) refuseWake(want fleet.Want, none error, cfgFor fleet.ConfigFor) error {
	for _, entry := range h.cfg.Nodes {
		if _, err := cfgFor(entry); err == nil {
			return fmt.Errorf("%s\nwake is off in %s: %q's source describes %s; start it with `spinloop fleet start %s`",
				none, h.cfg.Path, entry.Name, want.Model, entry.Name)
		}
	}
	return fmt.Errorf("%s\nwake is off in %s, and no node's source describes %s", none, h.cfg.Path, want.Model)
}

// matchingConfigFor wraps a resolver with the one condition a wake has to
// meet: the resolved config is the model the request asks for. A node whose
// config describes a different model is not a candidate — it would be
// started with the wrong engine — and its refusal says so.
func (h *Handler) matchingConfigFor(model string, base fleet.ConfigFor) fleet.ConfigFor {
	return func(entry fleet.NodeConfig) (inference.DeployConfig, error) {
		dc, err := base(entry)
		if err != nil {
			return dc, err
		}
		if dc.ModelID != model && dc.ServedModelName != model {
			described := dc.ServedModelName
			if described == "" {
				described = dc.ModelID
			}
			return dc, fmt.Errorf("its source describes %s, not %s", described, model)
		}
		return dc, nil
	}
}

// proxy forwards the request to the chosen engine and the engine's reply back
// to the caller, unmodified: the body goes out as it came in, a streamed
// reply passes through as it is produced, and the reply the engine gives is
// the reply the caller gets — the gateway never retries another node. The one
// resend is to the same node, after a 401 on a key read from the control
// plane: see keyRefreshTransport. The recorder it is handed observes the
// exchange for the completion line; its Flush is the proxy's flush path.
func (h *Handler) proxy(rec *statusRecorder, r *http.Request, body []byte, choice *fleet.Choice) {
	w := http.ResponseWriter(rec)
	target, err := url.Parse(choice.BaseURL)
	if err != nil {
		rec.proxyErr = err
		writeError(w, http.StatusBadGateway, fmt.Errorf("node %q's engine address is not a URL: %v", choice.Node.Name, err))
		return
	}
	p := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// The caller asks the gateway for /v1/<rest>; the engine's base
			// URL already carries its own prefix, so /v1 comes off the
			// request and the rest goes on the base.
			pr.Out.URL.Path = joinPath(target.Path, strings.TrimPrefix(pr.In.URL.Path, "/v1"))
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
		},
		// -1 flushes after every write: a streamed reply reaches the caller
		// as the engine produces it, not when a buffer fills.
		FlushInterval: -1,
		// The default transport, with its connection pooling and no overall
		// request timeout: a completion may take as long as the model takes.
		Transport: h.transportFor(body, choice),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// The failure is the completion line's outcome, not a line of
			// its own: record it and answer with the 502 the caller sees.
			rec.proxyErr = err
			writeError(w, http.StatusBadGateway, fmt.Errorf(
				"the engine on %s failed to answer: %v", choice.Node.Name, err))
		},
	}

	out := r.Clone(r.Context())
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.ContentLength = int64(len(body))
	if choice.APIKey != "" {
		// The caller's authoriser never travels past the gateway: the engine
		// is reached with the key resolved for its node the way every other
		// fleet client resolves it — a cloud node's from the control plane,
		// a daemon node's from the variable its fleet entry names.
		out.Header.Set("Authorization", "Bearer "+choice.APIKey)
	} else {
		out.Header.Del("Authorization")
	}
	p.ServeHTTP(w, out)
}

// transportFor returns the transport a proxied request is sent with: the
// default one, wrapped to refresh a cloud node's key on a 401 when the key
// sent was read from the control plane. A key that did not come from the
// plane cannot be read again, so its 401 passes straight through.
func (h *Handler) transportFor(body []byte, choice *fleet.Choice) http.RoundTripper {
	if !choice.KeyFromPlane {
		return http.DefaultTransport
	}
	node := choice.Node
	return &keyRefreshTransport{
		base: http.DefaultTransport,
		body: body,
		sent: choice.APIKey,
		refresh: func(ctx context.Context) (string, error) {
			return h.cfg.RefreshCloudEngineKey(ctx, node)
		},
		onRefresh: func(err error, changed bool) {
			if err != nil {
				h.log.Warn("engine key refresh failed",
					slog.String("node", node.Name),
					slog.String("error", err.Error()))
				return
			}
			h.log.Info("engine key refreshed",
				slog.String("node", node.Name),
				slog.Bool("changed", changed))
		},
	}
}

// keyRefreshTransport sends a request once and, when the engine answers 401,
// reads the node's key again; if the key has changed it sends the request a
// second time with the new key and returns that reply, whatever it is.
// Otherwise the first reply is returned unchanged. llama-server refuses a key
// before writing any body, so a resend never follows partial output. body is
// the buffered request body, replayed for the second attempt.
type keyRefreshTransport struct {
	base      http.RoundTripper
	body      []byte
	sent      string
	refresh   func(context.Context) (string, error)
	onRefresh func(err error, changed bool)
}

func (t *keyRefreshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	fresh, rerr := t.refresh(req.Context())
	changed := rerr == nil && fresh != "" && fresh != t.sent
	if t.onRefresh != nil {
		t.onRefresh(rerr, changed)
	}
	if !changed {
		return resp, nil
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	again := req.Clone(req.Context())
	again.Body = io.NopCloser(bytes.NewReader(t.body))
	again.ContentLength = int64(len(t.body))
	again.Header.Set("Authorization", "Bearer "+fresh)
	return t.base.RoundTrip(again)
}

// joinPath joins a base path and a request path with at most one slash
// between them, either piece absent.
func joinPath(base, rest string) string {
	base = strings.TrimRight(base, "/")
	rest = "/" + strings.TrimLeft(rest, "/")
	return base + rest
}

// writeJSON sends a JSON reply.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// writeError sends a JSON error in the shape the OpenAI surface uses.
func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": err.Error(), "type": "gateway_error"}})
}
