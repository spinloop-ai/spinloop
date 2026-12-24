package fleet

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/metrics"
)

// cloudNode is one member of the fleet as seen through a remote, scale-to-zero
// cloud node: a `cloud.Config` reached over its cloud control plane rather than a
// machine's daemon. It answers the same operations a local node answers, so the same
// fan-out and rendering pass over both kinds — which is the whole point of routing a
// cloud node through the node contract.
//
// The control-plane state (EC2) and a daemon's engine state are different
// vocabularies. We do not translate one into the other: the status carries the
// control-plane state as the control plane reports it. A cloud node's
// "running" is the instance state, not a claim about the engine.
type cloudNode struct {
	name string
	cfg  cloud.Config
	// logs holds the position a follow of this node's engine log has reached.
	// It is the same cursor `spinloop cloud logs -f` uses, and for the same
	// reason: CloudWatch has no resumable read position of its own, so a poll
	// re-asks a little behind the newest event already seen and this
	// suppresses what the overlap re-reads, by event id.
	logs *cloud.FollowCursor

	// mu guards the facts Metrics retains for the capabilities to answer from.
	// A board refreshing several nodes reads and writes these from different
	// goroutines, so they are not left bare.
	mu sync.Mutex
	// instance is what the replies so far have said about the instance this
	// node runs on, and uptime how long it has been running. They are
	// what Cost and Instance answer from, so neither costs a call of its own:
	// the replies that carried them have already been paid for.
	instance Instance
	uptime   int
	// lifecycle is the control plane's record of a start or stop in flight
	// for this node, from the last reply that carried one — what Lifecycle
	// answers from, the same way Instance answers from the replies above.
	lifecycle Lifecycle

	// The latest relay reply's daemon instances and their metrics. Known is
	// separate from the slice so a successful empty list is not confused with
	// an older control plane that has no instance relay at all.
	engineInstances      []daemon.StatusResponse
	engineMetrics        map[string]metrics.Stats
	engineInstancesKnown bool
}

// NewCloudNode builds the live node for a named cloud node. The config
// must be complete enough to send a signed control call — start, stop and region —
// so a config that cannot be resolved is a configuration error against this node
// rather than a call that fails part-way through.
func NewCloudNode(name string, cfg cloud.Config) (Node, error) {
	if cfg.StartURL == "" || cfg.StopURL == "" || cfg.Region == "" {
		return nil, fmt.Errorf(
			"cloud node %q is not fully configured: start_url, stop_url and region are all required",
			name)
	}
	return &cloudNode{name: name, cfg: cfg, logs: cloud.NewFollowCursor(cloud.FollowOverlap)}, nil
}

func (n *cloudNode) Name() string { return n.name }

func (n *cloudNode) rememberStatus(resp *cloud.Response) {
	n.mu.Lock()
	n.instance.BaseURL = resp.BaseURL
	n.instance.RetainUntil = resp.RetainUntil
	n.lifecycle = Lifecycle{
		Action:            resp.LifecycleAction,
		State:             resp.LifecycleState,
		At:                parseLifecycleAt(resp.LifecycleAt),
		RetryAfterSeconds: resp.LifecycleRetryAfterSeconds,
		SeedID:            resp.LifecycleSeedID,
	}
	n.mu.Unlock()
}

func (n *cloudNode) Status(ctx context.Context) (daemon.StatusResponse, error) {
	resp, err := cloud.Status(ctx, n.cfg)
	if err != nil {
		return daemon.StatusResponse{}, err
	}
	n.rememberStatus(resp)
	// The release is not in this reply — the stats one carries it, read from
	// the daemon on the box — so a running node is asked for it, as the
	// cloud-only status command asked. A stopped one has no daemon to
	// answer, and a failure to reach it leaves the version empty rather than
	// failing a status that otherwise succeeded.
	if resp.State == "running" || resp.State == "ready" {
		if stats, err := cloud.Stats(ctx, n.cfg); err == nil {
			n.mu.Lock()
			n.instance.Version = stats.Version
			n.instance.ID = stats.InstanceID
			n.instance.Type = stats.InstanceType
			n.mu.Unlock()
		}
	}
	// Cache the status reply's list after the optional stats read, so the
	// stats relay cannot overwrite its host-enriched endpoint with a bare one.
	instances := cloudEngineInstances(resp)
	n.mu.Lock()
	n.engineInstances = instances
	n.engineInstancesKnown = resp.EngineInstances != nil
	n.mu.Unlock()
	return statusFromCloud(*resp), nil
}

// cloudEngineInstances copies the daemon statuses out of a control-plane
// reply and attaches only the host addressing facts the control plane knows.
// It never uses resp.InstanceID (the EC2 ID) as a daemon engine ID.
func cloudEngineInstances(resp *cloud.Response) []daemon.StatusResponse {
	if resp.EngineInstances == nil {
		return nil
	}
	base := statusFromCloud(*resp)
	out := append([]daemon.StatusResponse(nil), resp.EngineInstances...)
	for i := range out {
		if out[i].PrivateIP == "" {
			out[i].PrivateIP = base.PrivateIP
		}
		if out[i].Engine != nil && out[i].Engine.Host == "" && base.Engine != nil {
			endpoint := *out[i].Engine
			endpoint.Host = base.Engine.Host
			out[i].Engine = &endpoint
		}
	}
	return out
}

// ListInstances reads the daemon engines through the control plane's relay.
// The relay must name every daemon engine; an absent relay is an unknown
// reading, never permission to invent one implicit engine.
func (n *cloudNode) ListInstances(ctx context.Context) ([]daemon.StatusResponse, error) {
	resp, err := cloud.Status(ctx, n.cfg)
	if err != nil {
		return nil, err
	}
	n.rememberStatus(resp)
	if resp.EngineInstances == nil {
		// The stats Lambda omits the relay when there is no running EC2
		// instance. That is an explicit known-empty reading, not an unknown
		// daemon relay: a stopped node must be able to start. Running and
		// unknown states still fail closed before any start request.
		if resp.State == "stopped" || resp.State == "undeployed" {
			n.mu.Lock()
			n.engineInstances = nil
			n.engineInstancesKnown = true
			n.mu.Unlock()
			return nil, nil
		}
		return nil, fmt.Errorf("cloud control plane returned no daemon engine instance list")
	}
	instances := cloudEngineInstances(resp)
	n.mu.Lock()
	n.engineInstances = instances
	n.engineInstancesKnown = true
	n.mu.Unlock()
	return instances, nil
}

// StatusWithInstances returns the node status and the instance list from the
// same control-plane reply. A known-empty list retains the EC2 lifecycle state;
// one or more engines are selected explicitly or reported as ambiguous.
func (n *cloudNode) StatusWithInstances(ctx context.Context) (daemon.StatusResponse, []daemon.StatusResponse, bool, error) {
	status, err := n.Status(ctx)
	if err != nil {
		return daemon.StatusResponse{}, nil, false, err
	}
	n.mu.Lock()
	instances := append([]daemon.StatusResponse(nil), n.engineInstances...)
	known := n.engineInstancesKnown
	n.mu.Unlock()
	if !known {
		return daemon.StatusResponse{}, nil, false, fmt.Errorf("cloud control plane returned no daemon engine instance list")
	}
	switch len(instances) {
	case 0:
		// Keep the EC2 lifecycle state beside a known-empty engine list.
	case 1:
		status = instances[0]
	default:
		status = daemon.StatusResponse{State: "ambiguous"}
	}
	return status, instances, true, nil
}

// StatusInstance selects one daemon engine by its own ID.
func (n *cloudNode) StatusInstance(ctx context.Context, instanceID string) (daemon.StatusResponse, error) {
	if strings.TrimSpace(instanceID) == "" {
		return daemon.StatusResponse{}, fmt.Errorf("a daemon engine instanceId is required")
	}
	resp, err := cloud.Status(ctx, n.cfg)
	if err != nil {
		return daemon.StatusResponse{}, err
	}
	if resp.EngineInstances == nil {
		return daemon.StatusResponse{}, fmt.Errorf("cloud control plane returned no daemon engine instance list")
	}
	for _, inst := range cloudEngineInstances(resp) {
		if inst.InstanceID == instanceID {
			return inst, nil
		}
	}
	return daemon.StatusResponse{}, fmt.Errorf("unknown daemon engine instance %q on cloud node %q", instanceID, n.name)
}

// MetricsInstance returns only the selected engine's metrics. EC2 facts stay
// on cloudNode.instance and are never copied into the engine reading.
func (n *cloudNode) MetricsInstance(ctx context.Context, instanceID string) (metrics.Stats, error) {
	if strings.TrimSpace(instanceID) == "" {
		return metrics.Stats{}, fmt.Errorf("a daemon engine instanceId is required")
	}
	resp, err := cloud.Stats(ctx, n.cfg)
	if err != nil {
		return metrics.Stats{}, err
	}
	for _, inst := range resp.EngineInstances {
		if inst.InstanceID == instanceID {
			if inst.Metrics == nil {
				return metrics.Stats{}, fmt.Errorf("daemon engine %q has no metrics reading", instanceID)
			}
			out := *inst.Metrics
			out.InstanceID = instanceID
			return out, nil
		}
	}
	return metrics.Stats{}, fmt.Errorf("unknown daemon engine instance %q on cloud node %q", instanceID, n.name)
}

// LogsInstance relays one daemon engine's log through the stats Lambda.
func (n *cloudNode) LogsInstance(ctx context.Context, instanceID string, offset int64, limit int) (daemon.LogsResponse, error) {
	resp, err := cloud.DaemonLogs(ctx, n.cfg, instanceID, offset, limit)
	if err != nil {
		return daemon.LogsResponse{}, err
	}
	if resp.Logs == nil {
		return daemon.LogsResponse{}, fmt.Errorf("daemon engine %q returned no log reading", instanceID)
	}
	return *resp.Logs, nil
}

// StopInstance stops one daemon engine without stopping the EC2 host.
func (n *cloudNode) StopInstance(ctx context.Context, instanceID string) (daemon.StatusResponse, error) {
	if strings.TrimSpace(instanceID) == "" {
		return daemon.StatusResponse{}, fmt.Errorf("a daemon engine instanceId is required")
	}
	if _, err := cloud.StopDaemon(ctx, n.cfg, instanceID, false); err != nil {
		return daemon.StatusResponse{}, err
	}
	return n.StatusInstance(ctx, instanceID)
}

// StopAll explicitly stops every daemon engine without stopping EC2. The
// node-level Stop method below remains the EC2 lifecycle operation.
func (n *cloudNode) StopAll(ctx context.Context) ([]daemon.StatusResponse, error) {
	if _, err := cloud.StopDaemon(ctx, n.cfg, "", true); err != nil {
		return nil, err
	}
	return n.ListInstances(ctx)
}

func (n *cloudNode) Metrics(ctx context.Context) (metrics.Stats, error) {
	resp, err := cloud.Stats(ctx, n.cfg)
	if err != nil {
		return metrics.Stats{}, err
	}
	var instances []daemon.StatusResponse
	engineMetrics := make(map[string]metrics.Stats)
	for _, reading := range resp.EngineInstances {
		instances = append(instances, reading.StatusResponse)
		if reading.Metrics != nil {
			stats := *reading.Metrics
			stats.InstanceID = reading.InstanceID
			engineMetrics[reading.InstanceID] = stats
		}
	}
	// The reply carries three facts the shared stats shape has no room for.
	// Retaining them here is what lets Cost and Version answer without a
	// second call for a reading already in hand.
	n.mu.Lock()
	n.engineInstances = instances
	n.engineMetrics = engineMetrics
	n.engineInstancesKnown = resp.EngineInstances != nil
	n.uptime = resp.UptimeSeconds
	n.instance.ID = resp.InstanceID
	n.instance.Type = resp.InstanceType
	n.instance.Version = resp.Version
	n.lifecycle = Lifecycle{
		Action:            resp.LifecycleAction,
		State:             resp.LifecycleState,
		At:                parseLifecycleAt(resp.LifecycleAt),
		RetryAfterSeconds: resp.LifecycleRetryAfterSeconds,
		SeedID:            resp.LifecycleSeedID,
	}
	n.mu.Unlock()
	return statsFromCloud(*resp), nil
}

// MetricsWithInstances returns metrics and the instance list from one stats
// reply. A single engine uses its own reading; multiple engines return an
// ambiguity instead of the legacy aggregate-shaped top-level metrics.
func (n *cloudNode) MetricsWithInstances(ctx context.Context) (metrics.Stats, []daemon.StatusResponse, bool, error) {
	stats, err := n.Metrics(ctx)
	if err != nil {
		return metrics.Stats{}, nil, false, err
	}
	n.mu.Lock()
	instances := append([]daemon.StatusResponse(nil), n.engineInstances...)
	engineMetrics := make(map[string]metrics.Stats, len(n.engineMetrics))
	for id, reading := range n.engineMetrics {
		engineMetrics[id] = reading
	}
	known := n.engineInstancesKnown
	n.mu.Unlock()
	if !known {
		return metrics.Stats{}, nil, false, fmt.Errorf("cloud control plane returned no daemon engine instance list")
	}
	if len(instances) == 0 {
		// The EC2 state is host metadata, not an aggregate engine reading.
		return metrics.Stats{State: stats.State, RetainUntil: stats.RetainUntil}, instances, true, nil
	}
	if len(instances) > 1 {
		return metrics.Stats{State: "ambiguous"}, instances, true, instanceAmbiguity(instances)
	}
	id := instances[0].InstanceID
	if reading, ok := engineMetrics[id]; ok {
		return reading, instances, true, nil
	}
	return metrics.Stats{}, instances, true, fmt.Errorf("daemon engine %q has no metrics reading", id)
}

// Cost prices the session this node has been running, from the instance
// type it launched as and the region it launched in. Both come from the last
// metrics reading, so a caller that has already taken one pays only for the
// price lookup.
//
// A reading not yet taken, an instance that is not running, or a price the
// Price List API does not return all yield the zero Cost and no error: a node
// with no price to show reads the same however it came to have none.
func (n *cloudNode) Cost(ctx context.Context) (Cost, error) {
	n.mu.Lock()
	instanceType, uptime := n.instance.Type, n.uptime
	n.mu.Unlock()
	if instanceType == "" || uptime <= 0 {
		return Cost{}, nil
	}
	price, err := cloud.GetOnDemandPrice(ctx, n.cfg.Region, instanceType)
	if err != nil || price <= 0 {
		return Cost{}, nil
	}
	return Cost{SoFar: float64(uptime) / 3600.0 * price, PerHour: price}, nil
}

// Instance is what the replies so far have said about the instance this
// node runs on. Empty fields are ones no reply carried — a stopped
// node has no instance id, and a control plane that could not reach the
// daemon reports no version.
func (n *cloudNode) Instance() Instance {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.instance
}

// parseLifecycleAt parses the record's time written. An absent or unparseable
// value yields the zero time, so a caller that has no clock on the record
// falls back to its own now.
func parseLifecycleAt(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}

// Lifecycle is the control plane's record of a start or stop in flight for
// this node, from the last reply that carried one. The empty Action means no
// lifecycle action is in flight.
func (n *cloudNode) Lifecycle() Lifecycle {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.lifecycle
}

// Abort asks the control plane to cancel a start in flight for this node: the
// record is cleared and the pending retry schedule is deleted, and a running
// start ends on its next poll. It is not a stop — a launched instance is left
// running for the idle sweep. The return is whether the control plane aborted
// a start: the record was fresh and named a start.
func (n *cloudNode) Abort(ctx context.Context) (bool, error) {
	resp, err := cloud.Abort(ctx, n.cfg)
	if err != nil {
		return false, err
	}
	return resp.State == "aborted", nil
}

// LogsMatching reads this node's log store, narrowed by what the caller
// asked for. Unlike Logs it is a query rather than a cursor: the caller states
// the window it wants, so nothing is retained between calls.
func (n *cloudNode) LogsMatching(ctx context.Context, q LogQuery) (daemon.LogsResponse, error) {
	source := q.Source
	if source == "" {
		source = cloud.LogSourceEngine
	}
	limit := q.Limit
	if limit <= 0 {
		limit = cloudEngineTail
	}
	rq := cloud.LogQuery{
		Node:     n.cfg.Node,
		Source:   source,
		Limit:    limit,
		Instance: q.Instance,
	}
	if q.Since > 0 {
		rq.Start = time.Now().Add(-q.Since)
	}
	res, err := FetchLogsFn(ctx, n.cfg, rq)
	if err != nil {
		return daemon.LogsResponse{}, err
	}
	// A query is not a follow, so every event it returns is fresh to it.
	return logsFromCloud(res.Events, len(res.Events) == 0), nil
}

func (n *cloudNode) Start(ctx context.Context) (daemon.StatusResponse, error) {
	return n.StartWithProgress(ctx, func(StartPhase) {})
}

// StartWithProgress is Start with each phase of the boot passed to report as
// the start enters it: the attempt going out, a refusal for want of capacity
// and when the next attempt is due, the instance coming up, a dropped
// connection. Each phase replaces the one before it. Callers may render or
// discard them.
func (n *cloudNode) StartWithProgress(ctx context.Context, report func(StartPhase)) (daemon.StatusResponse, error) {
	status, err := n.runningStartStatus(ctx, nil)
	if err != nil {
		return daemon.StatusResponse{}, err
	}
	if status != nil {
		return *status, nil
	}
	return n.startWithProgress(ctx, report)
}

// runningStartStatus applies the node-level no-displacement rule before a
// cloud boot. A matching single engine is returned as an idempotent result;
// any other running engine is a conflict or an explicit ambiguity.
func (n *cloudNode) runningStartStatus(ctx context.Context, dc *inference.DeployConfig) (*daemon.StatusResponse, error) {
	instances, err := n.ListInstances(ctx)
	if err != nil {
		// Starting blindly could displace an engine that the control plane
		// could not describe. Fail closed instead.
		return nil, err
	}
	var running []daemon.StatusResponse
	for _, inst := range instances {
		if inst.State == string(daemon.StateRunning) {
			running = append(running, inst)
		}
	}
	if len(running) == 0 {
		return nil, nil
	}
	if dc == nil {
		if len(running) == 1 {
			return &running[0], nil
		}
		ids := make([]string, 0, len(running))
		for _, inst := range running {
			ids = append(ids, inst.InstanceID)
		}
		return nil, &AmbiguityError{InstanceIDs: ids}
	}
	if len(running) == 1 {
		want := Want{Model: dc.ModelID, Alias: dc.ServedModelName, ModelID: dc.ModelID}
		if want.matches(servingNames(running[0])...) {
			return &running[0], nil
		}
	}
	return nil, conflictError(fmt.Sprintf("an engine is already running on cloud node %q; node-level start will not displace it", n.name))
}

func (n *cloudNode) startWithProgress(ctx context.Context, report func(StartPhase)) (daemon.StatusResponse, error) {
	if report == nil {
		// cloud.Start invokes its callbacks on every retry path, so nil is
		// substituted with a no-op here rather than left to whichever paths a
		// given start takes.
		report = func(StartPhase) {}
	}
	progress, onPhase := StartPhases(report)
	resp, err := cloud.Start(ctx, n.cfg, progress, onPhase, nil)
	if err != nil {
		return daemon.StatusResponse{}, err
	}
	return statusFromCloud(*resp), nil
}

// StartWith is how a router wakes a node to serve something. A cloud
// node's engine is not reconfigured by a start: what it serves and the
// key that gates it are fixed by `spinloop cloud deploy`, a heavier flow
// (provisioning, weight seeding, ingress) that a node start must not
// conflate. The config is used only to recognize an already matching engine;
// a different running engine is refused rather than displaced.
//
// Whether the node exists at all is settled by the plane's inventory,
// where a fleet's membership is built (see Config.NewNode) and where the
// gateway chooses a candidate — not by a status read, which cannot tell a
// stopped-but-deployed node from an undeployed one, since the control
// plane only relays what a node serves while it is running. A caller
// that skips that check and hands the plane a node it does not hold
// straight to StartWith gets the boot call's own answer instead, whatever that
// turns out to be.
func (n *cloudNode) StartWith(ctx context.Context, dc *inference.DeployConfig, engineKey string) (daemon.StatusResponse, error) {
	_ = engineKey
	status, err := n.runningStartStatus(ctx, dc)
	if err != nil {
		return daemon.StatusResponse{}, err
	}
	if status != nil {
		return *status, nil
	}
	return n.startWithProgress(ctx, func(StartPhase) {})
}

func (n *cloudNode) Stop(ctx context.Context) (daemon.StatusResponse, error) {
	resp, err := cloud.Stop(ctx, n.cfg)
	if err != nil {
		return daemon.StatusResponse{}, err
	}
	return statusFromCloud(*resp), nil
}

// Keep pins this node's instance so the idle sweep does not terminate it
// before now plus d. The deadline is computed here and passed as an absolute
// time, the way the CLI computes it; a keep is what keeps the instance, not
// what the engine is doing, so the call needs no engine or deploy context. If
// the control plane's reply names the deadline it recorded, that is returned
// verbatim; when the reply omits it — a control plane that predates keep
// echoing the value back — the requested deadline is returned instead, so a
// caller always holds something to show.
func (n *cloudNode) Keep(ctx context.Context, d time.Duration) (string, error) {
	deadline := time.Now().Add(d)
	resp, err := cloud.Keep(ctx, n.cfg, deadline)
	if err != nil {
		return "", err
	}
	if resp.RetainUntil != "" {
		return resp.RetainUntil, nil
	}
	return deadline.UTC().Format(time.RFC3339), nil
}

// FetchLogsFn is exported so a test in this package or in cmd/spinloop can
// substitute it. The read goes to the cloud's log store through the AWS SDK
// rather than an HTTP Function URL, so there is no HTTP test server that can
// stand in for it.
var FetchLogsFn = cloud.FetchLogs

// cloudEngineTail caps how many engine log events a node read pulls. Cloud logs
// are a bounded tail pulled from the log store, not a byte cursor, so a follow of
// a chatty engine must not page through an unbounded window.
const cloudEngineTail = 1000

func (n *cloudNode) Logs(ctx context.Context, offset int64, limit int) (daemon.LogsResponse, error) {
	// daemon.TailLog means a fresh open of the view: start the cursor over,
	// so this open shows its own tail rather than having it suppressed as
	// already seen by whatever this node last followed.
	if offset == daemon.TailLog {
		n.logs.Reset()
	}
	start := n.logs.Start()
	res, err := FetchLogsFn(ctx, n.cfg, cloud.LogQuery{
		Node:   n.cfg.Node,
		Source: cloud.LogSourceEngine,
		Limit:  cloudEngineTail,
		Start:  start,
	})
	if err != nil {
		return daemon.LogsResponse{}, err
	}
	fresh := n.logs.Advance(res.Events)
	// Missing only on the read that had no lower bound yet finding nothing:
	// that is genuinely no log, ever. A later poll with nothing new is a
	// quiet log, not a missing one.
	missing := start.IsZero() && len(res.Events) == 0
	return logsFromCloud(fresh, missing), nil
}

// statusFromCloud maps the control plane's status reply onto the node's status.
// It carries what a status reply can honestly be mapped across: the state, what
// the engine is serving (runner, model, served name) and its last-active record.
// The version is not in this reply — the stats reply carries it — so it is empty
// here. The serving fields are empty when the daemon reports none: an engine that
// is not running one, or a daemon the control plane could not reach.
//
// A running node's reply also names where its engine answers — the
// instance's published address, which a daemon on the instance cannot know for
// itself but the control plane can. It is carried as the engine's host, so
// routing resolves a cloud node's address the way it resolves any node's.
// Absent (a stopped or undeployed node reports none) means no engine
// address, exactly as the parts would be.
//
// Healthy is the control plane's own readiness reading — the same health
// check (hitting the engine's /health, excluding the 503 it answers while
// still loading weights) a running cloud view already carries — mapped
// onto Ready the way a local daemon's own reading is, so a router waiting
// for a cloud engine to answer trusts this instead of falling back to
// whether its port merely accepts a connection, which it can do well before
// the model has loaded. Absent (an older control plane, or the SSM agent
// not yet reachable) leaves Ready empty, the same "no reading yet" a local
// daemon reports before its own first check lands.
func statusFromCloud(resp cloud.Response) daemon.StatusResponse {
	s := daemon.StatusResponse{
		State:        resp.State,
		Runner:       resp.Runner,
		Model:        resp.ModelID,
		ServedName:   resp.ServedName,
		ContextSize:  resp.ContextSize,
		LastActiveAt: resp.LastActiveAt,
		IdleSeconds:  resp.IdleSeconds,
		PrivateIP:    resp.PrivateIP,
	}
	if resp.Healthy != nil {
		if *resp.Healthy {
			s.Ready = daemon.ReadyYes
		} else {
			s.Ready = daemon.ReadyNo
		}
	}
	if u, err := url.Parse(resp.BaseURL); resp.BaseURL != "" && err == nil && u.Host != "" {
		port, _ := strconv.Atoi(u.Port())
		s.Engine = &daemon.EngineEndpoint{
			Host: u.Hostname(),
			Port: port,
			Path: u.Path,
		}
	}
	return s
}

// statsFromCloud maps the stats Lambda's reply onto the shared stats shape. The
// per-stat fields already alias the metrics types the collector produces, so the
// mapping is a field-for-field copy. The reply's version and instance facts are
// deliberately not among them: they describe a cloud node and nothing
// else, so putting them on the shape every node answers with would leave a
// field every daemon reports empty. Metrics retains them on the node instead,
// where Cost and Version answer from them.
func statsFromCloud(resp cloud.StatsResponse) metrics.Stats {
	return metrics.Stats{
		State:            resp.State,
		Runner:           resp.Runner,
		ModelID:          resp.ModelID,
		ServedName:       resp.ServedName,
		ContextSize:      resp.ContextSize,
		UptimeSeconds:    resp.UptimeSeconds,
		Tokens:           resp.Tokens,
		GPUs:             resp.GPUs,
		CPU:              resp.CPU,
		Memory:           resp.Memory,
		History:          resp.History,
		Speed:            resp.Speed,
		PromptProgress:   resp.PromptProgress,
		PromptEtaSeconds: resp.PromptEtaSeconds,
		Errors:           resp.Errors,
		LastActiveAt:     resp.LastActiveAt,
		IdleSeconds:      resp.IdleSeconds,
		RetainUntil:      resp.RetainUntil,
	}
}

// logsFromCloud maps one poll's fresh events — the ones cloudNode.Logs's
// FollowCursor has not already returned — onto the node's log reply. Events
// arrive oldest first, so the content reads top to bottom. missing reports
// that this was a from-the-beginning read that found nothing: the state a
// reader can act on (the engine has not run here, or has sent nothing),
// distinct from a later poll simply having nothing new to add. NextOffset
// only needs to say "not a fresh open" to the next call — the real position
// lives in the node's own cursor — so it carries the newest event shown for
// whoever finds that useful to see, and 0 has the same effect when there is
// none.
func logsFromCloud(fresh []cloud.LogEvent, missing bool) daemon.LogsResponse {
	if len(fresh) == 0 {
		return daemon.LogsResponse{Missing: missing}
	}
	msgs := make([]string, len(fresh))
	for i, e := range fresh {
		msgs[i] = e.Message
	}
	// Each event is already one complete, discrete line — unlike a byte-stream
	// tail, there is never a trailing partial line to leave unterminated — so
	// the join ends in a newline the same way a local engine log's lines do.
	content := strings.Join(msgs, "\n") + "\n"
	return daemon.LogsResponse{
		Content:    content,
		NextOffset: fresh[len(fresh)-1].Timestamp.UnixMilli(),
		Size:       int64(len(content)),
	}
}
