package fleet

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/metrics"
)

// Call is one node operation, as fanned out over the fleet.
type Call func(ctx context.Context, n Node) NodeResult

// StatusCall reads a node's engine state.
func StatusCall(ctx context.Context, n Node) NodeResult {
	var status daemon.StatusResponse
	var instances []daemon.StatusResponse
	var err error
	instancesKnown := false
	if in, ok := n.(InstanceNode); ok {
		if reader, readerOK := n.(InstanceStatusReader); readerOK {
			status, instances, instancesKnown, err = reader.StatusWithInstances(ctx)
		} else {
			instances, err = in.ListInstances(ctx)
			instancesKnown = err == nil
			if err == nil {
				switch len(instances) {
				case 0:
					status = daemon.StatusResponse{State: string(daemon.StateIdle)}
				case 1:
					status = instances[0]
				default:
					// Keep the node observation successful: the instance list is
					// the ambiguity response and lets the gateway consider every
					// engine. Direct Client.Status returns the typed error instead.
					status = daemon.StatusResponse{State: "ambiguous"}
				}
			}
		}
	} else {
		status, err = n.Status(ctx)
	}
	r := result(n.Name(), err)
	r.Status = status
	r.Instances = instances
	r.InstancesKnown = instancesKnown
	// A node that runs on an instance describes it; the status reply alone
	// carries none of that, and asking costs nothing once the call is made.
	if i, ok := n.(InstanceReporter); ok {
		r.Instance = i.Instance()
	}
	// A node that reports the control plane's lifecycle record does so from
	// the reading just taken, the same way Instance answers from it.
	if l, ok := n.(LifecycleReporter); ok {
		r.Lifecycle = l.Lifecycle()
	}
	return r
}

// StatusCallForInstance reads one explicitly selected daemon engine. It does
// not list or choose among the node's other engines.
func StatusCallForInstance(instanceID string) Call {
	return func(ctx context.Context, n Node) NodeResult {
		in, ok := n.(InstanceNode)
		if !ok {
			return result(n.Name(), fmt.Errorf("node %q does not expose daemon engine instances", n.Name()))
		}
		status, err := in.StatusInstance(ctx, instanceID)
		r := result(n.Name(), err)
		r.Status = status
		r.Instances = []daemon.StatusResponse{status}
		r.InstancesKnown = err == nil
		if i, ok := n.(InstanceReporter); ok {
			r.Instance = i.Instance()
		}
		if l, ok := n.(LifecycleReporter); ok {
			r.Lifecycle = l.Lifecycle()
		}
		return r
	}
}

// MetricsCall reads a node's engine and system metrics, and what its kind can
// say about the instance it runs on. The latter costs nothing: a node that
// answers it does so from the reading just taken.
func MetricsCall(ctx context.Context, n Node) NodeResult {
	var stats metrics.Stats
	var instances []daemon.StatusResponse
	var err error
	instancesKnown := false
	if in, ok := n.(InstanceNode); ok {
		if reader, readerOK := n.(InstanceMetricsReader); readerOK {
			stats, instances, instancesKnown, err = reader.MetricsWithInstances(ctx)
		} else {
			instances, err = in.ListInstances(ctx)
			instancesKnown = err == nil
			if err == nil {
				switch len(instances) {
				case 0:
					stats = metrics.Stats{State: string(daemon.StateIdle)}
				case 1:
					stats, err = in.MetricsInstance(ctx, instances[0].InstanceID)
				default:
					stats = metrics.Stats{State: "ambiguous"}
					err = instanceAmbiguity(instances)
				}
			}
		}
	} else {
		stats, err = n.Metrics(ctx)
	}
	r := result(n.Name(), err)
	r.Status = statusFromInstances(instances)
	r.Instances = instances
	r.InstancesKnown = instancesKnown
	r.Metrics = stats
	if i, ok := n.(InstanceReporter); ok {
		r.Instance = i.Instance()
	}
	if l, ok := n.(LifecycleReporter); ok {
		r.Lifecycle = l.Lifecycle()
	}
	return r
}

// MetricsCallForInstance reads one explicitly selected daemon engine's
// metrics, without aggregating any other engine on the node.
func MetricsCallForInstance(instanceID string) Call {
	return func(ctx context.Context, n Node) NodeResult {
		in, ok := n.(InstanceNode)
		if !ok {
			return result(n.Name(), fmt.Errorf("node %q does not expose daemon engine instances", n.Name()))
		}
		stats, err := in.MetricsInstance(ctx, instanceID)
		r := result(n.Name(), err)
		r.Metrics = stats
		r.InstancesKnown = err == nil
		if i, ok := n.(InstanceReporter); ok {
			r.Instance = i.Instance()
		}
		if l, ok := n.(LifecycleReporter); ok {
			r.Lifecycle = l.Lifecycle()
		}
		return r
	}
}

// PricedMetricsCallForInstance is MetricsCallForInstance plus cost when the
// node can price its EC2 host. Cost remains host metadata, not engine data.
func PricedMetricsCallForInstance(instanceID string) Call {
	return func(ctx context.Context, n Node) NodeResult {
		r := MetricsCallForInstance(instanceID)(ctx, n)
		if !r.OK() {
			return r
		}
		if c, ok := n.(Coster); ok {
			if cost, err := c.Cost(ctx); err == nil {
				r.Cost = cost
			}
		}
		return r
	}
}

func instanceAmbiguity(instances []daemon.StatusResponse) error {
	ids := make([]string, 0, len(instances))
	for _, inst := range instances {
		ids = append(ids, inst.InstanceID)
	}
	sort.Strings(ids)
	return &AmbiguityError{InstanceIDs: ids}
}

func statusFromInstances(instances []daemon.StatusResponse) daemon.StatusResponse {
	switch len(instances) {
	case 0:
		return daemon.StatusResponse{State: string(daemon.StateIdle)}
	case 1:
		return instances[0]
	default:
		return daemon.StatusResponse{State: "ambiguous"}
	}
}

// PricedMetricsCall is MetricsCall plus what the node has cost, for a caller
// that asked. A node that cannot be priced is read exactly as MetricsCall
// reads it, and a price that cannot be fetched leaves the cost unreported:
// asking a fleet what it costs is not a command a fleet of unpriceable nodes
// should refuse.
func PricedMetricsCall(ctx context.Context, n Node) NodeResult {
	r := MetricsCall(ctx, n)
	if !r.OK() {
		return r
	}
	if c, ok := n.(Coster); ok {
		if cost, err := c.Cost(ctx); err == nil {
			r.Cost = cost
		}
	}
	return r
}

// LogsCall reads a slice of a node's engine log. offsets says where to resume
// each node from, by node name; a node absent from it is read from the tail.
// The cursor is per node because each node's log is its own file with its own
// position — there is no fleet-wide position to hold.
func LogsCall(offsets map[string]int64, limit int) Call {
	return logsCall("", offsets, limit)
}

// LogsCallForInstance reads one explicitly selected daemon engine. It does
// not list or choose among the node's other engines.
func LogsCallForInstance(instanceID string, offsets map[string]int64, limit int) Call {
	return logsCall(instanceID, offsets, limit)
}

func logsCall(instanceID string, offsets map[string]int64, limit int) Call {
	return func(ctx context.Context, n Node) NodeResult {
		offset, ok := offsets[n.Name()]
		if !ok {
			offset = daemon.TailLog
		}
		var logs daemon.LogsResponse
		var err error
		instancesKnown := false
		if in, ok := n.(InstanceNode); ok {
			if instanceID != "" {
				logs, err = in.LogsInstance(ctx, instanceID, offset, limit)
				instancesKnown = true
			} else {
				instances, listErr := in.ListInstances(ctx)
				err = listErr
				instancesKnown = listErr == nil
				if listErr == nil {
					switch len(instances) {
					case 0:
						logs = daemon.LogsResponse{Missing: true}
					case 1:
						logs, err = in.LogsInstance(ctx, instances[0].InstanceID, offset, limit)
					default:
						err = instanceAmbiguity(instances)
					}
				}
			}
		} else {
			logs, err = n.Logs(ctx, offset, limit)
		}
		r := result(n.Name(), err)
		r.InstancesKnown = instancesKnown
		r.Logs = logs
		return r
	}
}

// QueriedLogsCall reads each node's log narrowed by what the caller asked for,
// where the node's kind can narrow it. A node whose log is a byte offset into
// one file cannot, and is read exactly as LogsCall reads it — so a query
// against a fleet of such nodes returns their output rather than nothing.
//
// limit doubles as the byte budget for a node read by offset and the event cap
// for a node read by query, because it means the same thing to a caller either
// way: how much to bring back.
func QueriedLogsCall(q LogQuery, limit int) Call {
	return func(ctx context.Context, n Node) NodeResult {
		if q.EngineInstance != "" {
			if in, ok := n.(InstanceNode); ok {
				logs, err := in.LogsInstance(ctx, q.EngineInstance, daemon.TailLog, limit)
				r := result(n.Name(), err)
				r.InstancesKnown = true
				r.Logs = logs
				return r
			}
			r := result(n.Name(), fmt.Errorf("node %q does not expose daemon engine instances", n.Name()))
			return r
		}
		// Cloud nodes implement both InstanceNode and SourceLogger. A query
		// without an explicit daemon engine ID must use the cloud log store;
		// otherwise the instance-aware fallback would incorrectly ask the
		// control plane for daemon instance discovery instead of fetching logs.
		if s, ok := n.(SourceLogger); ok {
			query := q
			query.Limit = limit
			logs, err := s.LogsMatching(ctx, query)
			r := result(n.Name(), err)
			r.Logs = logs
			return r
		}
		return logsCall("", map[string]int64{}, limit)(ctx, n)
	}
}

// fanOutEach runs one result producer per position concurrently and returns one
// result per position, in the order given, so the rendering is stable between
// refreshes. It never returns an error: a producer that fails is a typed
// NodeResult, so one bad position is a row rather than a blanked view.
//
// Each result is stamped with the time its own call returned, not the time the
// round did: the calls run concurrently and take differing times, so a round's
// results are readings of different moments, and a display that orders them
// needs each one's own.
func fanOutEach(producers []func() NodeResult) []NodeResult {
	results := make([]NodeResult, len(producers))
	var wg sync.WaitGroup
	for i, produce := range producers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := produce()
			r.At = time.Now()
			results[i] = r
		}(i)
	}
	wg.Wait()
	return results
}

// FanOut runs call against every node in the fleet file concurrently and returns
// one result per node, in fleet-file order. A node that cannot be built (an
// unresolved token) or cannot be reached is a typed NodeResult rather than an
// error: one bad node is a row, not a blanked view. Only a problem with the fleet
// file itself — resolved before this — fails a command.
func (c *Config) FanOut(ctx context.Context, call Call) []NodeResult {
	producers := make([]func() NodeResult, len(c.Nodes))
	for i, entry := range c.Nodes {
		producers[i] = func() NodeResult {
			node, err := c.NewNode(ctx, entry)
			if err != nil {
				// The node could not even be built — an unresolved token
				// reference. Say so against this node, not as an auth failure.
				return NodeResult{Name: entry.Name, Outcome: OutcomeConfigError, Err: err}
			}
			return call(ctx, node)
		}
	}
	return fanOutEach(producers)
}

// FanOutNodes runs call over an explicit set of nodes concurrently and returns
// one result per node, in the order the set is given. It is the seam that lets an
// observable be driven regardless of where its nodes come from — a fleet file's
// daemon nodes, a cloud node, or a mix — through the one fan-out the rest
// of the client already shares.
//
// As with Config.FanOut it never returns an error: a node that cannot be reached
// is a typed NodeResult, so one bad node is a row rather than a blanked view.
func FanOutNodes(ctx context.Context, call Call, nodes []Node) []NodeResult {
	producers := make([]func() NodeResult, len(nodes))
	for i, node := range nodes {
		producers[i] = func() NodeResult { return call(ctx, node) }
	}
	return fanOutEach(producers)
}
