package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/metrics"
)

// ForegroundInstanceID is the stable ID used for the one engine owned by
// `spinloop serve --api`.
const ForegroundInstanceID = "foreground"

// engineInstance is one daemon-owned engine and all of its observation state.
type engineInstance struct {
	id         string
	daemon     *Daemon
	configKey  string
	foreground bool
}

// EngineListResponse is the list endpoint's envelope. Instances are sorted by
// ID so callers and tests see a stable order.
type EngineListResponse struct {
	Instances []StatusResponse `json:"instances"`
}

// StopResponse is returned by stop. A single stop carries the instance's
// flattened status; stop-all carries every resulting instance status instead.
type StopResponse struct {
	All bool `json:"all,omitempty"`
	StatusResponse
	Instances []StatusResponse `json:"instances,omitempty"`
}

// StopRequest is deliberately not optional: an empty request is ambiguous and
// must never become an implicit stop-all.
type StopRequest struct {
	InstanceID string `json:"instanceId"`
	All        bool   `json:"all"`
}

func (d *Daemon) ensureInstances() {
	d.instanceMu.Lock()
	if d.instances == nil {
		d.instances = make(map[string]*engineInstance)
	}
	d.instanceMu.Unlock()
}

func (d *Daemon) instance(id string) (*engineInstance, bool) {
	d.instanceMu.RLock()
	defer d.instanceMu.RUnlock()
	inst, ok := d.instances[id]
	return inst, ok
}

// RegisterForeground exposes an already-running foreground supervisor as one
// instance. It is called only by serve --api after sup.Start succeeds.
func (d *Daemon) RegisterForeground() {
	d.ensureInstances()
	d.instanceMu.Lock()
	d.foreground = true
	d.instances[ForegroundInstanceID] = &engineInstance{
		id: ForegroundInstanceID, daemon: d, foreground: true,
	}
	d.instanceMu.Unlock()
}

func (d *Daemon) isForeground() bool {
	d.instanceMu.RLock()
	defer d.instanceMu.RUnlock()
	return d.foreground
}

// ListInstances returns independent status snapshots in deterministic order.
func (d *Daemon) ListInstances() EngineListResponse {
	d.ensureInstances()
	d.instanceMu.RLock()
	items := make([]*engineInstance, 0, len(d.instances))
	for _, inst := range d.instances {
		items = append(items, inst)
	}
	d.instanceMu.RUnlock()
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })
	out := EngineListResponse{Instances: make([]StatusResponse, 0, len(items))}
	for _, inst := range items {
		status := inst.daemon.Status()
		status.InstanceID = inst.id
		out.Instances = append(out.Instances, status)
	}
	return out
}

// StatusFor returns one instance's status, or an error naming the unknown ID.
func (d *Daemon) StatusFor(id string) (StatusResponse, error) {
	inst, ok := d.instance(id)
	if !ok {
		return StatusResponse{}, fmt.Errorf("unknown engine instance %q; list instances with GET /v1/engines", id)
	}
	status := inst.daemon.Status()
	status.InstanceID = id
	return status, nil
}

// MetricsFor returns metrics for exactly one instance.
func (d *Daemon) MetricsFor(ctx context.Context, id string) (metrics.Stats, error) {
	inst, ok := d.instance(id)
	if !ok {
		return metrics.Stats{}, fmt.Errorf("unknown engine instance %q; list instances with GET /v1/engines", id)
	}
	stats := inst.daemon.Metrics(ctx)
	stats.InstanceID = id
	return stats, nil
}

// LogsFor returns logs for exactly one instance.
func (d *Daemon) LogsFor(id string, offset, limit int64) (LogsResponse, error) {
	inst, ok := d.instance(id)
	if !ok {
		return LogsResponse{}, fmt.Errorf("unknown engine instance %q; list instances with GET /v1/engines", id)
	}
	return ReadLog(inst.daemon.Sup.LogPath, offset, int(limit))
}

// configKey is a stable representation used only to coalesce equivalent
// concurrent starts. It never persists the config or its key.
func configKey(dc inference.DeployConfig) string {
	data, err := json.Marshal(dc)
	if err != nil {
		return fmt.Sprintf("%+v", dc)
	}
	return string(data)
}

func (d *Daemon) instanceDir(id string) string {
	if d.Dir == "" {
		return filepath.Join(os.TempDir(), "spinloop-daemon", id)
	}
	return filepath.Join(d.Dir, "instances", id)
}

func (d *Daemon) newInstanceDaemon(id string) *Daemon {
	dir := d.instanceDir(id)
	child := &Daemon{
		Sup:            NewSupervisor(filepath.Join(dir, "engine.log")),
		Dir:            dir,
		BuildArgv:      d.BuildArgv,
		ScrapeFor:      d.ScrapeFor,
		EndpointFor:    d.EndpointFor,
		EngineKeyArgs:  d.EngineKeyArgs,
		ValidateConfig: d.ValidateConfig,
		Collector:      d.Collector,
		SampleInterval: d.SampleInterval,
		Now:            d.Now,
		Logger:         d.Logger,
		Version:        d.Version,
	}
	child.Sup.Logger = d.Logger
	return child
}

// allocateInstanceLocked reserves a fresh on-disk directory and returns its
// child daemon. The caller holds instanceMu. A daemon restart starts with an
// empty in-memory counter, so an existing engine-N directory is a tombstone or
// live state from the previous process, not a reason to reuse its key or log.
// mkdir is atomic and also protects against two daemon processes choosing the
// same ID.
func (d *Daemon) allocateInstanceLocked() (string, *Daemon, error) {
	for {
		d.nextInstance++
		id := fmt.Sprintf("engine-%d", d.nextInstance)
		dir := d.instanceDir(id)
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			return "", nil, err
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			if os.IsExist(err) {
				continue
			}
			return "", nil, err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return "", nil, err
		}
		return id, d.newInstanceDaemon(id), nil
	}
}

// StartInstance validates and builds a request before allocating an instance.
// Equivalent running starts are idempotent; different configs create independent
// instances. No stored config or key is consulted.
func (d *Daemon) StartInstance(req StartRequest) (StatusResponse, error) {
	// Stops use the same lock. Holding it from before validation through the
	// supervisor start means a stop arriving during allocation waits for the
	// instance to exist, then stops it instead of returning a no-op.
	d.startMu.Lock()
	defer d.startMu.Unlock()
	if d.isForeground() {
		return StatusResponse{}, fmt.Errorf("the foreground engine is managed by spinloop serve; API start is not allowed")
	}
	if strings.TrimSpace(req.DeployConfig.Runner) == "" {
		return StatusResponse{}, fmt.Errorf("deploy config requires a runner")
	}
	if d.ValidateConfig != nil {
		if err := d.ValidateConfig(req.DeployConfig); err != nil {
			return StatusResponse{}, err
		}
	}
	if d.BuildArgv == nil {
		return StatusResponse{}, fmt.Errorf("deploy config cannot be built: no engine command builder is configured")
	}
	// Build argv before allocating an ID, log, key file, or supervisor. The CLI
	// builder is pure; observation targets are attached to the child afterwards.
	argv, err := d.BuildArgv(&req.DeployConfig)
	if err != nil {
		return StatusResponse{}, err
	}
	if req.EngineAPIKey != "" {
		if d.EngineKeyArgs == nil {
			return StatusResponse{}, fmt.Errorf("this engine cannot be gated: no key-file option is known for it")
		}
		if _, err := d.EngineKeyArgs(&req.DeployConfig, filepath.Join(d.Dir, "validation-engine-key")); err != nil {
			return StatusResponse{}, err
		}
	}

	// Credentials are part of coalescing identity: the same model with a
	// different key must not silently reuse the first instance's gate.
	key := configKey(req.DeployConfig) + "\x00" + req.EngineAPIKey
	d.ensureInstances()
	d.instanceMu.RLock()
	for _, inst := range d.instances {
		if inst.configKey == key && !inst.foreground {
			state, _, _ := inst.daemon.Sup.Status()
			if state == StateRunning {
				d.instanceMu.RUnlock()
				status := inst.daemon.Status()
				status.InstanceID = inst.id
				return status, nil
			}
		}
	}
	d.instanceMu.RUnlock()

	d.instanceMu.Lock()
	id, child, err := d.allocateInstanceLocked()
	if err != nil {
		d.instanceMu.Unlock()
		return StatusResponse{}, err
	}
	inst := &engineInstance{id: id, daemon: child, configKey: key}
	d.instances[id] = inst
	d.instanceMu.Unlock()

	keyPath := ""
	if req.EngineAPIKey != "" {
		if err := child.SetEngineKey(req.EngineAPIKey); err != nil {
			d.removeInstance(id)
			return StatusResponse{}, err
		}
		keyPath = child.engineKeyFile()
	}
	if err := child.startEngine(&req.DeployConfig, keyPath, argv); err != nil {
		if keyPath != "" {
			_ = child.SetEngineKey("")
		}
		d.removeInstance(id)
		return StatusResponse{}, err
	}
	d.instanceMu.RLock()
	ctx := d.sampleCtx
	d.instanceMu.RUnlock()
	if ctx != nil {
		go child.SampleActivity(ctx)
	}
	status := child.Status()
	status.InstanceID = id
	return status, nil
}

func (d *Daemon) removeInstance(id string) {
	d.instanceMu.Lock()
	delete(d.instances, id)
	d.instanceMu.Unlock()
}

// StopInstance stops one explicitly selected instance. Stopping an already
// stopped instance is idempotent, but an unknown ID is an error.
func (d *Daemon) StopInstance(id string) (StatusResponse, error) {
	d.startMu.Lock()
	defer d.startMu.Unlock()
	inst, ok := d.instance(id)
	if !ok {
		return StatusResponse{}, fmt.Errorf("unknown engine instance %q; list instances with GET /v1/engines", id)
	}
	if err := inst.daemon.Sup.Stop(); err != nil {
		return StatusResponse{}, err
	}
	status := inst.daemon.Status()
	status.InstanceID = id
	return status, nil
}

// StopAll stops every instance on the node. The caller must have explicitly
// requested all:true; this method is never used as a default.
func (d *Daemon) StopAll() ([]StatusResponse, error) {
	d.startMu.Lock()
	defer d.startMu.Unlock()
	d.ensureInstances()
	d.instanceMu.RLock()
	items := make([]*engineInstance, 0, len(d.instances))
	for _, inst := range d.instances {
		items = append(items, inst)
	}
	d.instanceMu.RUnlock()
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })
	out := make([]StatusResponse, 0, len(items))
	for _, inst := range items {
		if err := inst.daemon.Sup.Stop(); err != nil {
			return nil, err
		}
		status := inst.daemon.Status()
		status.InstanceID = inst.id
		out = append(out, status)
	}
	return out, nil
}

// AnyRunning reports whether any instance on the node is running. Fleet and
// gateway node-level starts use this to preserve no-displacement.
func (d *Daemon) AnyRunning() bool {
	d.ensureInstances()
	d.instanceMu.RLock()
	items := make([]*engineInstance, 0, len(d.instances))
	for _, inst := range d.instances {
		items = append(items, inst)
	}
	d.instanceMu.RUnlock()
	for _, inst := range items {
		state, _, _ := inst.daemon.Sup.Status()
		if state == StateRunning {
			return true
		}
	}
	return false
}

// InstanceIDs is useful to consumers that need to explain an ambiguity without
// exposing any engine state.
func (d *Daemon) InstanceIDs() []string {
	list := d.ListInstances()
	ids := make([]string, 0, len(list.Instances))
	for _, status := range list.Instances {
		ids = append(ids, status.InstanceID)
	}
	return ids
}

// canonicalConfigKey is exported for fleet/gateway wake coalescing without
// sharing mutable config state.
func CanonicalConfigKey(dc inference.DeployConfig) string { return configKey(dc) }
