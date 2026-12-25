package fleet

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/daemontransport"
	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/metrics"
)

// Outcome classifies how a node call ended. A fleet view renders these as rows
// rather than failing, so one unreachable box never blanks the rest of the
// fleet.
type Outcome string

const (
	// OutcomeOK means the node answered.
	OutcomeOK Outcome = "ok"
	// OutcomeUnreachable means the daemon could not be contacted at all —
	// refused, timed out, no such host.
	OutcomeUnreachable Outcome = "unreachable"
	// OutcomeUnauthorized means the daemon rejected the client's token.
	// Distinct from unreachable: the box is up, the credential is wrong.
	OutcomeUnauthorized Outcome = "unauthorized"
	// OutcomeConfigError means this node could not even be called — most
	// often a tokenEnv naming a variable that is set nowhere. A typo surfaces
	// on that node's row instead of masquerading as an auth failure.
	OutcomeConfigError Outcome = "config-error"
	// OutcomeFailed means the daemon answered with an error (a refused start,
	// an unservable config). The node is healthy; the request was not.
	OutcomeFailed Outcome = "failed"
	// OutcomeUnsupported means the daemon does not serve the endpoint asked
	// for — it predates it. Distinct from failed: the fix is upgrading that
	// node, not retrying or reconfiguring it, and a fleet mid-rollout will
	// legitimately hold a mix.
	OutcomeUnsupported Outcome = "unsupported"
)

// ProgressStarter is an optional node capability: a start whose call reports
// its situation as it works, one phase at a time. A node whose start is a
// single request and a single reply (a daemon that queues the work and
// returns) has no such situation and does not implement it. A caller that can
// show progress (the dashboard) asserts for it and falls back to Start when
// it is absent.
//
// report is called with each phase the start enters, and each call replaces
// the one before it: a start has one situation at a time, so the value a
// caller holds is the whole of what the start is doing.
type ProgressStarter interface {
	StartWithProgress(ctx context.Context, report func(StartPhase)) (daemon.StatusResponse, error)
}

// Keeper is an optional node capability: a node whose instance can be pinned so
// the idle sweep does not terminate it before a stated deadline. Only cloud
// nodes have it — the retention tag lives on a cloud instance — so a
// local daemon node does not implement it. A caller that can offer a keep
// (the dashboard) asserts for it and hides the key when it is absent.
//
// d is how long, from now, to keep the instance. The return is the control
// plane's own deadline, RFC 3339: the absolute instant the instance is kept
// until, as the control plane recorded it — not the caller's clock plus d — so
// what a caller shows matches what the control plane holds.
type Keeper interface {
	Keep(ctx context.Context, d time.Duration) (string, error)
}

// Coster is an optional node capability: a node that can price the time it has
// been running. Only a cloud node can — the price comes from the
// instance type it launched as and the region it launched in, neither of which
// a machine someone already owns has an answer for — so a daemon node does not
// implement it. A caller offering a cost (metrics --cost) asserts for it and
// renders the node as it would without the flag when it is absent.
//
// The lookup crosses the network, so it is made only when a caller asks. A
// price that cannot be fetched is not an error: the node reports no cost, the
// same as a node that cannot be priced at all, because a missing price and an
// unpriceable node read the same in a table.
type Coster interface {
	Cost(ctx context.Context) (Cost, error)
}

// Cost is what a node has spent on the session it is running, and the rate it
// is spending at. Zero means no figure is available — the instance is not
// running, its type is unknown, or the price lookup did not complete.
type Cost struct {
	// SoFar is the estimated spend on the current running session.
	SoFar float64
	// PerHour is the on-demand rate the estimate was computed from.
	PerHour float64
}

// Reported says whether there is a figure to show. A caller renders nothing
// rather than a zero: "$0.00" claims a node cost nothing, which is a different
// statement from having no price for it.
func (c Cost) Reported() bool { return c.PerHour > 0 }

// SourceLogger is an optional node capability: a node whose log is a store that
// can be queried — by which log to read, how far back, and which instance
// produced it. Only a cloud node has one; a daemon's log is a byte
// offset into one file on one machine, where none of the three narrows
// anything. A caller offering those flags asserts for it and reads the node
// through Logs when it is absent.
type SourceLogger interface {
	LogsMatching(ctx context.Context, q LogQuery) (daemon.LogsResponse, error)
}

// LogQuery is what a caller can narrow a queryable log by. A zero field means
// "do not narrow by this".
type LogQuery struct {
	// Source names which of the node's logs to read — its engine's output, its
	// boot record, or both.
	Source string
	// Since bounds how far back to read.
	Since time.Duration
	// Instance restricts a cloud log-store query to one EC2 instance id.
	Instance string
	// EngineInstance restricts a daemon read to one daemon engine instanceId.
	// It is deliberately separate from Instance: the two identifier spaces
	// must never be substituted for one another.
	EngineInstance string
	// Limit caps the events returned, keeping the most recent.
	Limit int
}

// InstanceReporter is an optional node capability: a node running on an
// instance it can describe. A daemon node runs on a machine its operator
// already knows about and does not implement it; a cloud node reports
// the instance it launched, the release on it, the address it answers at and
// how long it is retained — the facts the cloud-only commands used to
// render and the shared engine reply has no room for.
//
// The values come from the replies the node has already received, so asking
// costs nothing. A field the node has not been told is empty.
type InstanceReporter interface {
	Instance() Instance
}

// LifecycleReporter is an optional node capability: a node that reports the
// control plane's lifecycle record for the environment it runs on — the action
// in flight, its phase, the nominal retry time and the seed id. Only a cloud
// node has one; the record lives on the control plane. A caller offering the
// record (the dashboard) asserts for it and reads no record when it is absent.
//
// The values come from the replies the node has already received, so asking
// costs nothing. A field the node has not been told is empty.
type LifecycleReporter interface {
	Lifecycle() Lifecycle
}

// Lifecycle is the control plane's account of a lifecycle action in flight.
// Action is "start" or "stop"; the empty Action means no lifecycle action is
// in flight — the node's own report is all the tile shows.
type Lifecycle struct {
	// Action is the lifecycle action the record names — "start" or "stop".
	Action string
	// State is the record's phase, verbatim — e.g. "starting", "no-capacity", "seeding", "stopping".
	State string
	// At is when the record was written; the zero time for a record that named none.
	At time.Time
	// RetryAfterSeconds is the record's nominal wait, in seconds; zero when the record names no wait.
	RetryAfterSeconds int
	// SeedID is the seed id the record names while the weights seed.
	SeedID string
}

// Abortable is an optional node capability: a node whose start can be cancelled at the control plane. Only a cloud node has one — the abort clears the lifecycle record and deletes the pending retry schedule, which live on the control plane, so a local daemon node does not implement it. A caller offering the abort (the dashboard) asserts for it and drives nothing when it is absent.
//
// The return is whether the control plane aborted a start: the record was
// fresh and named a start. A start that was not in flight is not aborted — the
// reply carries "ignored" and the return is false.
type Abortable interface {
	Abort(ctx context.Context) (bool, error)
}

// Instance is what a node reports about the instance it runs on. Every field
// is optional: a reply that did not carry one leaves it empty, and a renderer
// omits what is empty rather than printing a blank.
type Instance struct {
	// ID is the instance identifier the control plane assigned.
	ID string
	// Type is the instance type it launched as.
	Type string
	// Version is the spinloop release running on it.
	Version string
	// BaseURL is where its engine answers, as the control plane published it.
	BaseURL string
	// RetainUntil is its retention deadline, RFC 3339, while it has one.
	RetainUntil string
}

// Node is one member of the fleet. Only daemonNode implements it today; the
// interface exists so a cloud kind (an `spinloop cloud` node read through its
// stats Lambda, which already yields
// metrics.Stats) can be added without reworking the fan-out or the renderers.
type Node interface {
	// Name is the node's name from the fleet file.
	Name() string
	Status(ctx context.Context) (daemon.StatusResponse, error)
	Metrics(ctx context.Context) (metrics.Stats, error)
	Start(ctx context.Context) (daemon.StatusResponse, error)
	// StartWith starts the engine on a deploy config the caller supplies,
	// gated with the key it supplies — which is how a router wakes a node to
	// serve what it wants, and how that engine comes to be gated at all.
	StartWith(ctx context.Context, dc *inference.DeployConfig, engineKey string) (daemon.StatusResponse, error)
	Stop(ctx context.Context) (daemon.StatusResponse, error)
	Logs(ctx context.Context, offset int64, limit int) (daemon.LogsResponse, error)
}

// InstanceNode is implemented by nodes whose daemon exposes multiple engine
// instances. Cloud node adapters can implement it too; the EC2 identity remains
// in InstanceReporter and is never used as a daemon instance ID.
type InstanceNode interface {
	Node
	ListInstances(ctx context.Context) ([]daemon.StatusResponse, error)
	StatusInstance(ctx context.Context, instanceID string) (daemon.StatusResponse, error)
	MetricsInstance(ctx context.Context, instanceID string) (metrics.Stats, error)
	LogsInstance(ctx context.Context, instanceID string, offset int64, limit int) (daemon.LogsResponse, error)
	StopInstance(ctx context.Context, instanceID string) (daemon.StatusResponse, error)
	StopAll(ctx context.Context) ([]daemon.StatusResponse, error)
}

// InstanceStatusReader is implemented by node adapters that can return a
// status and its instance list from one control-plane reply. It avoids a second
// legacy request on older cloud nodes.
type InstanceStatusReader interface {
	StatusWithInstances(ctx context.Context) (daemon.StatusResponse, []daemon.StatusResponse, bool, error)
}

// InstanceMetricsReader is the metrics counterpart of InstanceStatusReader.
type InstanceMetricsReader interface {
	MetricsWithInstances(ctx context.Context) (metrics.Stats, []daemon.StatusResponse, bool, error)
}

// daemonNode is a machine running `spinloop daemon`, reached over its control
// API.
type daemonNode struct {
	name   string
	client *Client
}

func (n *daemonNode) Name() string { return n.name }

func (n *daemonNode) Status(ctx context.Context) (daemon.StatusResponse, error) {
	return n.client.Status(ctx)
}

func (n *daemonNode) ListInstances(ctx context.Context) ([]daemon.StatusResponse, error) {
	return n.client.ListInstances(ctx)
}

func (n *daemonNode) StatusInstance(ctx context.Context, instanceID string) (daemon.StatusResponse, error) {
	return n.client.StatusInstance(ctx, instanceID)
}

func (n *daemonNode) Metrics(ctx context.Context) (metrics.Stats, error) {
	return n.client.Metrics(ctx)
}

func (n *daemonNode) MetricsInstance(ctx context.Context, instanceID string) (metrics.Stats, error) {
	return n.client.MetricsInstance(ctx, instanceID)
}

func (n *daemonNode) Start(ctx context.Context) (daemon.StatusResponse, error) {
	return n.client.Start(ctx)
}

func (n *daemonNode) StartWith(ctx context.Context, dc *inference.DeployConfig, engineKey string) (daemon.StatusResponse, error) {
	instances, err := n.client.ListInstances(ctx)
	if err != nil {
		return daemon.StatusResponse{}, err
	}
	for _, inst := range instances {
		if inst.State == string(daemon.StateRunning) {
			return daemon.StatusResponse{}, conflictError(fmt.Sprintf("an engine is already running on node %q (%s); node-level start will not displace it", n.name, inst.InstanceID))
		}
	}
	return n.client.StartWith(ctx, dc, engineKey)
}

func (n *daemonNode) Stop(ctx context.Context) (daemon.StatusResponse, error) {
	return n.client.Stop(ctx)
}

func (n *daemonNode) StopInstance(ctx context.Context, instanceID string) (daemon.StatusResponse, error) {
	return n.client.StopInstance(ctx, instanceID)
}

func (n *daemonNode) StopAll(ctx context.Context) ([]daemon.StatusResponse, error) {
	return n.client.StopAll(ctx)
}

func (n *daemonNode) Logs(ctx context.Context, offset int64, limit int) (daemon.LogsResponse, error) {
	return n.client.Logs(ctx, offset, limit)
}

func (n *daemonNode) LogsInstance(ctx context.Context, instanceID string, offset int64, limit int) (daemon.LogsResponse, error) {
	return n.client.LogsInstance(ctx, instanceID, offset, limit)
}

// NewDaemonNode builds a daemon node from an already validated control API
// endpoint, optional Unix socket, and token. It is used for explicit daemon
// targets that do not have a fleet-file entry; the caller supplies the stable
// display name. A socket is never replaced by a TCP fallback.
func NewDaemonNode(name, baseURL, socket, token string) Node {
	return &daemonNode{
		name: name,
		client: &Client{
			BaseURL: baseURL,
			Socket:  socket,
			Token:   token,
		},
	}
}

// NewNode builds the live Node for one fleet-file entry. A daemon node resolves
// its bearer token here — a reference that resolves to nothing fails before any
// call is attempted, naming the variable rather than surfacing later as a 401.
// A cloud node resolves the control plane the caller's credentials and region
// point at, and the plane's inventory says whether its cloud node is deployed
// there: a node the plane does not hold fails as a per-node
// configuration error naming the plane it was looked for on, which the fan-out
// renders as one row rather than blanking the view.
func (c *Config) NewNode(ctx context.Context, entry NodeConfig) (Node, error) {
	if entry.Kind == KindCloud {
		// The node's name is the cloud node's key, and every cloud node
		// resolves the one way: by name, on the plane this machine's
		// credentials reach — whoever deployed it, from whatever machine. A
		// name that could never be one fails for that reason rather than as a
		// name the plane happens not to hold.
		if !cloud.IsNodeName(entry.Name) {
			return nil, cloud.NotNodeName(entry.Name)
		}
		if _, found, err := c.planeNode(ctx, entry.Name); err != nil {
			return nil, err
		} else if !found {
			return nil, c.notDeployedError(entry.Name, c.planeRegion(ctx))
		}
		cfg, err := c.planeConfig(ctx, entry.Name)
		if err != nil {
			return nil, err
		}
		return NewCloudNode(entry.Name, cfg)
	}
	token, err := c.Token(entry)
	if err != nil {
		return nil, err
	}
	client := &Client{BaseURL: entry.BaseURL(), Token: token}
	if entry.hasAPISocket() {
		socket := ""
		if entry.APISocket != nil {
			socket = *entry.APISocket
		}
		if err := daemon.ValidateSocketPath(socket); err != nil {
			return nil, fmt.Errorf("node %q: %w", entry.Name, err)
		}
		client.Socket = socket
		client.BaseURL = daemontransport.LogicalBaseURL
	}
	return &daemonNode{
		name:   entry.Name,
		client: client,
	}, nil
}

// NodeResult is one node's outcome, as a value: either the answer or a typed
// failure. Fan-out returns these rather than errors, so a bad node is a
// rendered row and the command still succeeds.
type NodeResult struct {
	// Name is the node this describes.
	Name string
	// Outcome says how the call ended; Err carries the detail when it is not
	// OutcomeOK.
	Outcome Outcome
	Err     error

	// Status, Metrics and Logs hold the answer, whichever the call asked for.
	Status    daemon.StatusResponse
	Instances []daemon.StatusResponse
	// InstancesKnown distinguishes a successful empty instance list from a
	// node that has no instance list at all. Gateway routing must not turn an
	// empty list into one implicit engine.
	InstancesKnown bool
	Metrics        metrics.Stats
	Logs           daemon.LogsResponse

	// Cost is what this node has spent on its running session. Filled only by
	// a call that asked for it, and only for a node that can be priced; see
	// Cost.Reported for the difference between "nothing" and "no figure".
	Cost Cost
	// Instance describes the instance this node runs on, for a node that runs
	// on one it can describe. The zero value means the node reported none,
	// which is every node that is a machine rather than an instance.
	Instance Instance

	// Lifecycle is the control plane's account of a start or stop in flight
	// for this node, from the reading just taken. The zero value means no
	// lifecycle action is in flight — the node's own report is the whole
	// picture.
	Lifecycle Lifecycle

	// At is when this reading was taken — set by the fan-out as the call
	// returns. Reads are concurrent and of uneven duration, so a reading can
	// land after one taken later than it; a caller that draws the newest
	// reading orders them by this rather than by arrival. It is also the
	// reading's age, which is what tells a display an answer no longer
	// describes the node now. Zero on a result built outside the fan-out.
	At time.Time
}

// OK reports whether the node answered.
func (r NodeResult) OK() bool { return r.Outcome == OutcomeOK }

// Detail is the failure text for a row, or "" when the node answered.
func (r NodeResult) Detail() string {
	if r.Err == nil {
		return ""
	}
	return r.Err.Error()
}

// classify turns a call error into the outcome a row shows. A 401 is the
// token; any other daemon reply is a refused request; anything that never got
// an answer is unreachable.
func classify(err error) Outcome {
	if err == nil {
		return OutcomeOK
	}
	var ce *configError
	if errors.As(err, &ce) {
		return OutcomeConfigError
	}
	var he *httpError
	if errors.As(err, &he) {
		if he.status == http.StatusUnauthorized {
			return OutcomeUnauthorized
		}
		if he.status == http.StatusNotFound {
			// The daemon answered, but has no such endpoint: it is older than
			// the client. Naming that beats reporting a bare 404.
			return OutcomeUnsupported
		}
		return OutcomeFailed
	}
	return OutcomeUnreachable
}

// result builds a NodeResult from a call's error.
func result(name string, err error) NodeResult {
	return NodeResult{Name: name, Outcome: classify(err), Err: err}
}

// Result builds a NodeResult carrying a status reply, classifying the error
// the same way fan-out does. It is how a caller outside this package (the
// fleet command's start/stop) turns one node call into a result.
func Result(name string, err error, status daemon.StatusResponse) NodeResult {
	r := result(name, err)
	r.Status = status
	return r
}
