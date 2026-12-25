package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/metrics"
	"github.com/spinloop-ai/spinloop/internal/resolver"
)

// StateDir is where a daemon's own state lives: per-instance logs, keys, and
// legacy internal config helpers. UDS mode enforces one daemon per state
// directory; TCP retains its existing listener-based behaviour, so the
// directory remains unkeyed.
func StateDir() (string, error) {
	home, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "daemon"), nil
}

// Daemon ties one supervisor to what it serves and answers status and metrics.
// The multi-instance manager gives each engine its own Daemon. Legacy internal
// config helpers remain only for older direct callers; the HTTP API never uses
// their stored-config or stored-key paths. Engine-specific knowledge — how a
// deploy config or a Spinloop becomes an argv, and which runners this host can
// serve — is injected by the CLI, which owns the engine table.
type Daemon struct {
	Sup *Supervisor
	// Dir is the daemon's state directory; StateDir() outside tests.
	Dir string
	// BuildArgv turns the source of what to serve into the engine command.
	// dc is the stored deploy config, or nil to serve from the Spinloop.
	// New instance starts always supply a non-nil config; the nil form is kept
	// for the foreground and older internal callers, never for the HTTP API.
	BuildArgv func(dc *inference.DeployConfig) ([]string, error)
	// BuildAliasArgv builds an alias start from its resolved Spinloop snapshot.
	// The CLI supplies the same foreground argv builder used by `spinloop serve`;
	// nil retains the deploy-config builder for tests and older callers.
	BuildAliasArgv func(snapshot resolver.Snapshot) ([]string, error)
	// ScrapeFor and EndpointFor let an instance derive its own observation
	// targets without the command builder mutating the manager's state.
	ScrapeFor   func(dc *inference.DeployConfig, argv []string) metrics.ScrapeTarget
	EndpointFor func(dc *inference.DeployConfig, argv []string) *EngineEndpoint
	// EngineKeyArgs turns the path of the written key file into the
	// arguments that gate this engine, or an error when the engine has no
	// way to be gated by a file. Supplied by the CLI, which owns engine
	// flag spellings; nil means no engine here can be gated.
	EngineKeyArgs func(dc *inference.DeployConfig, keyPath string) ([]string, error)
	// ValidateConfig rejects a pushed deploy config this host cannot serve.
	ValidateConfig func(inference.DeployConfig) error
	// ResolveAlias resolves one daemon-local alias into a single deployment
	// snapshot. Nil uses the production resolver; tests can inject a snapshot or
	// failure without touching the daemon's registry or network.
	ResolveAlias func(string) (resolver.Snapshot, error)
	// ListAliases returns the daemon registry's names in stable order. Nil uses
	// the production resolver; tests can inject names without reading config.
	ListAliases func() ([]string, error)
	// Collector gathers system stats; nil skips them.
	Collector *metrics.Collector
	// SampleInterval is how often SampleActivity reads the engine's
	// counters; zero means DefaultSampleInterval.
	SampleInterval time.Duration
	// Now is the clock idle durations are measured against; nil means
	// time.Now. Injected the same way Collector.Run and BuildArgv are, so a
	// test can age an engine without waiting.
	Now func() time.Time
	// Logger receives the API request summaries and the engine lifecycle
	// records. Nil discards, so a daemon constructed in a test is silent
	// unless it asks not to be; the CLI sets it, and sets Sup.Logger to the
	// same logger alongside.
	Logger *slog.Logger
	// Version is the spinloop binary's build-time version string. Passed by the
	// CLI at construction time.
	Version string

	act      activity
	sample   engineSample
	ready    readiness
	hist     systemHistory
	system   systemSample
	speed    engineSpeed
	progress promptProgress

	mu          sync.Mutex
	runner      string
	model       string
	servedName  string
	contextSize int
	scrape      metrics.ScrapeTarget
	endpoint    *EngineEndpoint

	// Instance manager state is used by the control API. A per-engine Daemon
	// has a nil instances map; the manager has one.
	instanceMu   sync.RWMutex
	instances    map[string]*engineInstance
	nextInstance uint64
	sampleCtx    context.Context
	startMu      sync.Mutex
}

// log reads the daemon's logger, defaulting to discarding.
func (d *Daemon) log() *slog.Logger {
	return loggerOr(d.Logger)
}

// now reads the daemon's clock, defaulting to the wall clock.
func (d *Daemon) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// SetScrape records where the running engine's own endpoint lives; an empty
// BaseURL means the address could not be determined. The Engine names the
// metrics dialect to scrape — empty for an engine with no /metrics — while
// the BaseURL is still used to probe /health for readiness. It is set
// alongside each start, so it always describes the engine that runs.
func (d *Daemon) SetScrape(target metrics.ScrapeTarget) {
	d.mu.Lock()
	d.scrape = target
	d.mu.Unlock()
}

// SetEngineEndpoint records where the engine about to run serves inference,
// for status to report. Set alongside each start, beside SetScrape, so it
// always describes the engine that runs; nil means the endpoint could not be
// determined, and status then reports none rather than guessing one.
func (d *Daemon) SetEngineEndpoint(ep *EngineEndpoint) {
	d.mu.Lock()
	d.endpoint = ep
	d.mu.Unlock()
}

func (d *Daemon) engineEndpoint() *EngineEndpoint {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.endpoint
}

// SetServed records what the daemon is serving, for status and metrics. The
// served name is the name the engine answers to — an alias when one is set —
// and is empty when the engine answers only to the model. The context size is
// the window the engine was started with; zero means the engine was not started
// from a config that declares one.
func (d *Daemon) SetServed(runner, model, servedName string, contextSize int) {
	d.mu.Lock()
	d.runner, d.model, d.servedName, d.contextSize = runner, model, servedName, contextSize
	d.mu.Unlock()
}

func (d *Daemon) served() (string, string, string, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.runner, d.model, d.servedName, d.contextSize
}

// configPath is the stored deploy config's location in the state directory.
func (d *Daemon) configPath() string {
	return filepath.Join(d.Dir, "deploy-config.json")
}

// StoredConfig reads the persisted deploy config; nil with no error when none
// has ever been pushed.
func (d *Daemon) StoredConfig() (*inference.DeployConfig, error) {
	data, err := os.ReadFile(d.configPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dc inference.DeployConfig
	if err := json.Unmarshal(data, &dc); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", d.configPath(), err)
	}
	return &dc, nil
}

// Push validates and persists a deploy config, which subsequent starts serve.
// A running engine is deliberately untouched — the config takes effect on the
// next start. The file is 0600: serve args can carry sensitive flags.
func (d *Daemon) Push(dc inference.DeployConfig) error {
	if d.ValidateConfig != nil {
		if err := d.ValidateConfig(dc); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(d.Dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(dc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(d.configPath(), append(data, '\n'), 0o600); err != nil {
		return err
	}
	d.SetServed(dc.Runner, dc.ModelID, dc.ServedModelName, dc.ContextSize)
	return nil
}

// StartRequest is the body of a start call: what to run, and the key the
// engine is gated with. One definition so the client that sends it and the
// daemon that reads it cannot drift.
type StartRequest struct {
	inference.DeployConfig
	// EngineAPIKey gates this one start. Explicit API callers supply it; alias
	// starts may supply the credential resolved from their daemon-local
	// Spinloop. A later start never inherits it, and a start carrying a config
	// and no key opens an ungated instance.
	EngineAPIKey string `json:"engineApiKey,omitempty"`
}

// engineKeyFile is where one instance's supplied key is kept for that engine
// to read. It is never consulted as a fallback by a later start.
func (d *Daemon) engineKeyFile() string {
	return filepath.Join(d.Dir, "engine-api-key")
}

// SetEngineKey stores the key the engine is to be gated with, or clears it
// when given none. The file is 0600 and replaced rather than appended: one
// key, never an accumulation.
func (d *Daemon) SetEngineKey(key string) error {
	if key == "" {
		if err := os.Remove(d.engineKeyFile()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(d.Dir, 0o700); err != nil {
		return err
	}
	// MkdirAll and WriteFile only apply their modes when creating something.
	// Existing instance directories and key files may have been left by an
	// older daemon with broader permissions, so repair them on every write.
	if err := os.Chmod(d.Dir, 0o700); err != nil {
		return err
	}
	path := d.engineKeyFile()
	// Repair an existing file before opening it for writing as well: a
	// read-only old key file must not make a credential rotation fail.
	if err := os.Chmod(path, 0o600); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// storedEngineKeyPath reports whether this instance has a key file, so status
// can say that a key is required. It is not a start fallback.
func (d *Daemon) storedEngineKeyPath() string {
	if _, err := os.Stat(d.engineKeyFile()); err != nil {
		return ""
	}
	return d.engineKeyFile()
}

// StartEngine starts the engine from the stored deploy config, gated with the
// stored key when there is one. This is the legacy internal/foreground helper;
// the HTTP start path never calls it because it has no stored-config fallback.
func (d *Daemon) StartEngine() error {
	dc, err := d.StoredConfig()
	if err != nil {
		d.log().Error("engine start failed", slog.String("error", err.Error()))
		return err
	}
	return d.startEngine(dc, d.storedEngineKeyPath(), nil)
}

// startEngine starts one engine from an explicit config and optional key file.
// argv may be supplied after validation so the API can reject an invalid request
// before allocating an instance. A nil argv builds it from dc here.
func (d *Daemon) startEngine(dc *inference.DeployConfig, keyPath string, argv []string) error {
	source := "spinloop"
	if dc != nil {
		source = "deploy-config"
	}
	var err error
	if argv == nil {
		argv, err = d.BuildArgv(dc)
		if err != nil {
			d.log().Error("engine start failed",
				slog.String("source", source), slog.String("error", err.Error()))
			return err
		}
	}
	// The key reaches the engine as a path, never a value: a command line is
	// readable by every local user, and the key exists to exclude them.
	if keyPath != "" {
		if d.EngineKeyArgs == nil {
			return fmt.Errorf("this engine cannot be gated: no key-file option is known for it")
		}
		keyArgs, err := d.EngineKeyArgs(dc, keyPath)
		if err != nil {
			return err
		}
		argv = append(argv, keyArgs...)
	}
	// Derive observation targets from the complete command. In particular, the
	// scraper reads an --api-key-file from argv, so doing this before the key
	// arguments are appended would silently produce an ungated scrape target.
	if d.ScrapeFor != nil && dc != nil {
		d.SetScrape(d.ScrapeFor(dc, argv))
	}
	if d.EndpointFor != nil && dc != nil {
		d.SetEngineEndpoint(d.EndpointFor(dc, argv))
	}
	if dc != nil {
		d.SetServed(dc.Runner, dc.ModelID, dc.ServedModelName, dc.ContextSize)
	}
	runner, model, _, _ := d.served()
	d.log().Info("starting engine",
		slog.String("source", source),
		slog.String("runner", runner),
		slog.String("model", model))
	// The previous engine's counters and system readings must not be reported
	// against this one, for the same reason its counter baseline is dropped.
	d.sample.forget()
	d.ready.forget()
	d.system.forget()
	d.hist.clear()
	d.speed.forget()
	d.progress.forget()
	// The engine's account of itself — its generation rate — is read from
	// the output the supervisor is about to capture. Wired before the start:
	// the supervisor builds its capture sink as it launches, and a hook set
	// afterwards would describe an engine whose first lines are already lost.
	// The no-capture path (LogPath empty) never calls it.
	d.Sup.OnOutput = d.ObserveEngineLine
	if err := d.Sup.Start(argv); err != nil {
		d.log().Error("engine start failed",
			slog.String("source", source), slog.String("error", err.Error()))
		return err
	}
	// A start is activity in its own right. It is what stops a freshly woken
	// instance from reporting that it has been idle since before its engine
	// existed — the race the control plane used to close with a last-wake
	// timestamp of its own.
	d.act.markActive(d.now())
	return nil
}

// StatusResponse is the control API's status reply.
type StatusResponse struct {
	// InstanceID identifies this daemon engine instance. It is distinct from
	// any EC2 instance ID reported by a cloud control plane.
	InstanceID string `json:"instanceId,omitempty"`
	State      string `json:"state"`
	Runner     string `json:"runner,omitempty"`
	Model      string `json:"model,omitempty"`
	// ContextSize is the window the engine was started with. Empty when the
	// engine was not started from a config that declares one — the same terms
	// the served name is omitted on.
	ContextSize int `json:"contextSize,omitempty"`
	// ServedName is the name the running engine answers to — the served name
	// its deploy config or Spinloop set — reported beside the model id when
	// set: an aliased engine answers to both, and a caller may know either.
	ServedName    string `json:"servedName,omitempty"`
	UptimeSeconds int    `json:"uptimeSeconds,omitempty"`
	LogPath       string `json:"logPath,omitempty"`
	// LastActiveAt is when the engine last did any work, RFC 3339. Empty
	// until an engine has run: a daemon that has served nothing reports no
	// activity rather than claiming its own start time as some.
	LastActiveAt string `json:"lastActiveAt,omitempty"`
	// IdleSeconds is how long it has been since LastActiveAt. Derived at
	// read time, so it is a convenience for a caller that would otherwise
	// parse a timestamp in a shell pipeline — LastActiveAt is the fact.
	IdleSeconds int `json:"idleSeconds,omitempty"`
	// PrivateIP is the node's private address in the network it runs on — a
	// cloud node's instance, in the control plane's VPC. Empty for a node that
	// has no such address (a local daemon, an instance with none reported).
	// A caller running on the same network reaches the engine there; a caller
	// outside it uses the address Engine carries.
	PrivateIP string `json:"privateIp,omitempty"`
	// Engine says where the running engine serves inference. Absent unless
	// an engine is running: an address for a process that does not exist is
	// worse than no address.
	Engine *EngineEndpoint `json:"engine,omitempty"`
	// Ready is "ready" or "not-ready": whether the running engine has last
	// answered its own health check, distinct from State reaching "running" —
	// the process can be alive while still loading weights. Absent, not
	// "not-ready", when it does not apply: no engine is running, the
	// running engine's runner has no known health-check convention, or this
	// daemon predates the check. Mirrored on metrics.Stats.Ready, from the
	// same record.
	Ready string `json:"ready,omitempty"`
	// Version is the spinloop binary's build-time version string. Set from the
	// daemon's Version field, which the CLI passes at construction time.
	Version string `json:"version"`
}

// EngineEndpoint is where the supervised engine answers inference requests.
// It reports parts rather than a URL on purpose: a daemon knows its engine
// binds 127.0.0.1:9931, which is useless to anyone else, and it cannot know
// the name a client reaches this host by — a LAN name, a tailscale name, a
// published container port. The caller composes these against the host it
// already has. A node that does know that name — a cloud node, whose
// control plane publishes the instance's address — reports it in Host, and the
// caller uses it in place of the host it would otherwise supply.
type EngineEndpoint struct {
	// Host is the name or address a client reaches the engine by, when the
	// node knows it. A daemon leaves it empty — it cannot know a client-facing
	// name — but a cloud node's status fills it with the instance's
	// published address, which is all a caller needs.
	Host string `json:"host,omitempty"`
	// Port is the port the engine listens on — the engine's, never the
	// control API's.
	Port int `json:"port"`
	// Path is the OpenAI-compatible path prefix, when it is not the usual
	// /v1. Empty means the default.
	Path string `json:"path,omitempty"`
	// LoopbackOnly marks an engine bound to loopback, which therefore
	// answers only on this machine. It turns a remote caller's connection
	// refused into something it can explain.
	LoopbackOnly bool `json:"loopbackOnly,omitempty"`
	// RequiresKey says the engine was started with an API key, so a caller
	// needs one. The key itself is never reported: a caller authorised to
	// drive this node is not thereby authorised to be handed its engine's
	// credential.
	RequiresKey bool `json:"requiresKey,omitempty"`
}

// Status reports the supervised state, what is being served, where the
// engine's log lives, and how long the engine has been idle.
func (d *Daemon) Status() StatusResponse {
	if d.Sup == nil {
		return StatusResponse{State: string(StateIdle), Version: d.Version}
	}
	state, _, uptime := d.Sup.Status()
	runner, model, servedName, contextSize := d.served()
	resp := StatusResponse{
		State:         string(state),
		Runner:        runner,
		Model:         sanitiseDeploymentValue(model),
		ServedName:    sanitiseDeploymentValue(servedName),
		ContextSize:   contextSize,
		UptimeSeconds: uptime,
		LogPath:       d.Sup.LogPath,
		Version:       d.Version,
	}
	resp.LastActiveAt, resp.IdleSeconds = d.activity()
	// Only a running engine has an address worth reporting.
	if state == StateRunning {
		if ep := d.engineEndpoint(); ep != nil {
			// Whether a key is required is the daemon's own fact, not something
			// to guess from an endpoint supplied before key arguments were
			// appended. A caller that picks up an already-running node has
			// nothing else to go on.
			reported := *ep
			if d.storedEngineKeyPath() != "" {
				reported.RequiresKey = true
			}
			resp.Engine = &reported
		}
		resp.Ready = d.readinessField()
	}
	return resp
}

// ReadyYes and ReadyNo are the two values StatusResponse.Ready and
// metrics.Stats.Ready take when a readiness reading applies. An empty Ready is
// neither of them: no reading has landed, so readiness is unknown rather than
// false, and a caller that gates on ReadyNo passes an unknown through.
const (
	ReadyYes = "ready"
	ReadyNo  = "not-ready"
)

// readinessField renders the shared readiness record as the string
// /v1/status and /v1/metrics both report: ReadyYes, ReadyNo, or "" when
// readiness does not apply. A known runner with a health target is not-ready
// until its first check lands: that pending state must not look unknown and
// let a router accept a TCP listener while the engine is still loading. With
// no target or no known health-check convention, the field stays unknown so
// older daemons and unchecked runners retain their existing fallback.
// Callers gate this on the engine running; it does not check that itself,
// since both callers already have.
func (d *Daemon) readinessField() string {
	ready, have := d.ready.read()
	if !have {
		d.mu.Lock()
		runner, baseURL := d.runner, d.scrape.BaseURL
		d.mu.Unlock()
		if baseURL != "" && readinessCheckedRunners[runner] {
			return ReadyNo
		}
		return ""
	}
	if ready {
		return ReadyYes
	}
	return ReadyNo
}

// activity renders the activity record as the pair both /v1/status and
// /v1/metrics report: an RFC 3339 timestamp and the seconds since it. Zero
// values mean "no engine has run", which both endpoints turn into absent
// fields. It lives in one place so the two replies cannot drift apart.
func (d *Daemon) activity() (lastActiveAt string, idleSeconds int) {
	lastActive, ok := d.act.snapshot()
	if !ok {
		return "", 0
	}
	// Idle stays zero when it rounds to nothing: an engine working right now
	// reports the timestamp and no duration, and callers gate on the former.
	if idle := int(d.now().Sub(lastActive) / time.Second); idle > 0 {
		idleSeconds = idle
	}
	return lastActive.UTC().Format(time.RFC3339), idleSeconds
}

// Metrics collects the full picture: supervised state, system stats, and —
// while the engine runs — its own token counters. Collection failures land in
// Errors; an absent source is simply omitted, per the engine-metrics spec.
func (d *Daemon) Metrics(ctx context.Context) metrics.Stats {
	if d.Sup == nil {
		return metrics.Stats{State: string(StateIdle)}
	}
	state, _, uptime := d.Sup.Status()
	runner, model, servedName, contextSize := d.served()
	stats := metrics.Stats{
		State:         string(state),
		Runner:        runner,
		ModelID:       sanitiseDeploymentValue(model),
		ServedName:    sanitiseDeploymentValue(servedName),
		ContextSize:   contextSize,
		UptimeSeconds: uptime,
	}
	if state == StateRunning {
		// The host's figures come from the background sampler, never from a
		// collection taken here. Reading CPU costs a host command — `top -l 1`
		// on macOS — that takes longer the busier the host is, so collecting
		// inline made this handler block for seconds on exactly the machine
		// someone had opened the dashboard to watch, past the fleet client's
		// timeout, and the node rendered as unreachable.
		d.system.apply(&stats)
		// The engine's counters come from the background sampler, never from
		// a scrape taken here. A busy engine does not answer its own metrics
		// endpoint — llama.cpp serves it from the queue it serves inference
		// from — so scraping inline made this handler block for as long as
		// the engine had work, which is precisely when a caller is watching.
		tokens, err, baseURL := d.sample.read()
		if err != nil {
			// Reported, not swallowed. A silent omission here once hid a
			// scraper pointed at the wrong port for every cloud llama.cpp
			// deployment: the token block simply never appeared, and with
			// no observation to make, the activity record never moved.
			// An absent *source* is omitted quietly; a source that is
			// there and failing is an error worth showing.
			stats.Errors = append(stats.Errors,
				fmt.Sprintf("engine metrics scrape (%s): %v", baseURL, err))
		}
		stats.Tokens = tokens
		// The engine's self-reported rate, if it has printed one this close
		// to now. An engine that has gone quiet lapses the figure — the
		// counter block says how much it has generated; this line answers
		// how fast, and a quiet engine has no answer.
		stats.Speed = d.speed.current(d.now(), d.speedStaleAfter())
		// The engine's account of how far through its prompt it is, if it
		// has printed one this close to now. A finished prompt lapses the
		// figure just as a quiet engine lapses the speed: the counters
		// say how much it has done; this line answers how far through it
		// is, and an engine between prompts has no answer.
		stats.PromptProgress, stats.PromptEtaSeconds = d.progress.current(d.now(), d.speedStaleAfter())
		stats.Ready = d.readinessField()
	}
	// Outside the running branch, so a stopped or crashed engine still reports
	// when work last happened — the record survives a stop precisely so it can
	// answer that once every other figure here has nothing to say. And after
	// the scrape, so a poll reports the activity its own reading just
	// established rather than the record as it stood one call ago.
	stats.LastActiveAt, stats.IdleSeconds = d.activity()
	// The same survival rule: the readings up to the stop say what the engine
	// was doing until it stopped, so they are reported while the running-
	// engine figures above are absent.
	stats.History = d.hist.snapshot()
	return stats
}
