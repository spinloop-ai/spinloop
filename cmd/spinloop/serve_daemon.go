// The daemon side of the CLI: `spinloop daemon` hosts internal/daemon's
// supervisor and control API (never starting an engine on boot). The
// engine-specific knowledge stays in serve.go's engine table; this file only
// wires it into the daemon.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spinloop-ai/spinloop/internal/contextsize"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/metrics"
	"github.com/spinloop-ai/spinloop/internal/opencode"
	"github.com/spinloop-ai/spinloop/internal/resolver"
	"github.com/spinloop-ai/spinloop/internal/serveargv"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

// logLevelUsage is the --log-level flag's help, shared by `spinloop daemon` and
// `spinloop serve` so the two describe the same control the same way.
var logLevelUsage = "log level (" + strings.Join(daemon.LevelNames(), "|") +
	"); overrides " + daemon.LevelEnvVar

// commandLogger builds the logger an API-hosting command writes to, resolving
// the level from the flag, else the environment, else info.
//
// os.Stderr is read here rather than captured in a package variable, for two
// reasons: spinloop's records belong on stderr so a foreground serve keeps
// forwarding the engine's own stdout untouched, and the daemon tests redirect
// the variable before invoking the command — a logger built at init would hold
// the real file and the redirect would capture nothing.
func commandLogger(logLevel string) (*slog.Logger, error) {
	level, err := daemon.ResolveLevel(logLevel)
	if err != nil {
		return nil, err
	}
	return daemon.NewLogger(os.Stderr, level), nil
}

// cmdDaemon is `spinloop daemon`: a long-lived foreground process that
// supervises multiple engine instances and serves the control API — the API is
// the command's whole purpose, so it is always on.
//
// It is a worker: its inputs are its flags and its API, and nothing else. It
// reads no client Spinloop, preset or fleet file. Alias routes resolve only the
// daemon's own registry; explicit starts carry their complete config. Nothing
// starts on boot either: each engine runs only when a start request asks.
const apiSocketDefaultValue = "\x00"

func daemonCmd() *cobra.Command {
	var apiAddr, apiToken, apiTokenFile, logLevel, apiSocket string
	var loopback bool
	c := &cobra.Command{
		Use:   "daemon",
		Short: "supervise an engine via the control API",
		Long: `supervises engine instances behind the control API (list, status,
start, stop, metrics, logs): explicit starts carry a deploy config, while alias
starts resolve the daemon's own registry and return an instance ID. The daemon
takes no Spinloop path.`,
		Args:          cobra.ArbitraryArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			return runDaemonCommand(args, apiAddr, apiToken, apiTokenFile, logLevel, apiSocket, loopback, c.Flags())
		},
	}
	fs := c.Flags()
	fs.StringVar(&apiAddr, "api-addr", daemon.DefaultAPIAddr, "control API listen address")
	fs.StringVar(&apiSocket, "api-socket", "", "control API Unix socket path (bare uses the default in the daemon state directory)")
	fs.Lookup("api-socket").NoOptDefVal = apiSocketDefaultValue
	// pflag prints NoOptDefVal in help. The NUL sentinel is an internal parse
	// marker, not user-facing syntax; hide it while rendering and restore it
	// immediately so bare-flag parsing keeps working.
	defaultHelp := c.HelpFunc()
	c.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		flag := cmd.Flags().Lookup("api-socket")
		if flag == nil {
			defaultHelp(cmd, args)
			return
		}
		noOptDefVal := flag.NoOptDefVal
		flag.NoOptDefVal = ""
		defer func() { flag.NoOptDefVal = noOptDefVal }()
		defaultHelp(cmd, args)
	})
	fs.BoolVarP(&loopback, "loopback", "l", false, "bind the control API to loopback on the default port ("+daemon.LoopbackAPIAddr+"); needs no token")
	fs.StringVar(&apiTokenFile, "api-token-file", "", "read the control API's bearer token from this file")
	fs.StringVar(&apiToken, "api-token", "", "the control API's bearer token")
	fs.StringVar(&logLevel, "log-level", "", logLevelUsage)
	c.ValidArgsFunction = aliasSlot
	compRegister(c, "log-level", compLogLevel)
	return c
}

// runDaemonCommand is the body of `spinloop daemon`.
func runDaemonCommand(args []string, apiAddr, apiToken, apiTokenFile, logLevel, apiSocket string, loopback bool, flags *pflag.FlagSet) error {
	socketExplicit := flags.Changed("api-socket")
	// Whether --api-addr was typed at all, not whether it differs from the
	// default: --api-addr :4242 --loopback is still a conflict, and a
	// compare-against-default check would let it pass.
	addrExplicit := flags.Changed("api-addr")
	if socketExplicit && addrExplicit {
		return fmt.Errorf("--api-socket and --api-addr both given: pass one")
	}
	if socketExplicit && flags.Changed("loopback") {
		return fmt.Errorf("--api-socket and --loopback both given: pass one")
	}
	if socketExplicit && strings.TrimSpace(apiSocket) == "" {
		return fmt.Errorf("--api-socket requires a path or a bare flag for the default")
	}
	// pflag's optional-value form leaves a following path in args. Consume it
	// here so both --api-socket /path and bare --api-socket work, while any
	// remaining positional argument is still rejected as a Spinloop path.
	if socketExplicit && apiSocket == apiSocketDefaultValue && len(args) > 0 {
		apiSocket = args[0]
		args = args[1:]
	}
	if len(args) > 0 {
		return fmt.Errorf(
			"spinloop daemon takes no Spinloop path (got %q): use POST /v1/aliases/{alias}/start "+
				"or an explicit start request.\n"+
				"Alias starts resolve the daemon's own registry; explicit starts carry a deploy config.",
			args[0])
	}

	if socketExplicit && !daemon.UnixSocketSupported() {
		return fmt.Errorf("--api-socket is unsupported on this platform; use --api-addr or --loopback")
	}

	var err error
	useDefaultSocket := false
	if socketExplicit {
		if apiSocket == apiSocketDefaultValue {
			apiSocket, err = daemon.DefaultAPISocketPath()
			if err != nil {
				return err
			}
			useDefaultSocket = true
		}
	} else {
		apiAddr, err = daemonAPIAddr(apiAddr, addrExplicit, loopback)
		if err != nil {
			return err
		}
	}

	token, err := daemonToken(apiToken, apiTokenFile)
	if err != nil {
		return err
	}
	// The daemon's logging level comes from the flag or process environment,
	// not from an alias's adjacent .env. A level that does not parse fails here —
	// before the listener opens, so nothing is served by a daemon whose logging
	// was misconfigured.
	logger, err := commandLogger(logLevel)
	if err != nil {
		return err
	}

	// The handler goes in before anything starts, so a signal at any point
	// from here on shuts down cleanly rather than killing the process.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	stateDir, err := daemon.StateDir()
	if err != nil {
		return err
	}
	if socketExplicit && useDefaultSocket {
		if err := daemon.EnsurePrivateDir(stateDir); err != nil {
			return err
		}
	}
	if socketExplicit {
		releaseDaemonLock, lockErr := daemon.AcquireDaemonLock(stateDir)
		if lockErr != nil {
			return lockErr
		}
		defer releaseDaemonLock()
	}
	// The manager has no supervisor of its own: every API start creates an
	// instance with its own supervisor and observation state.
	d := &daemon.Daemon{
		Dir:            stateDir,
		Collector:      &metrics.Collector{},
		ValidateConfig: validateDeployConfig,
		Logger:         logger,
		Version:        version,
	}
	d.BuildArgv = func(dc *inference.DeployConfig) ([]string, error) {
		if dc == nil {
			return nil, fmt.Errorf("a deploy config is required for every engine start")
		}
		engine, err := engineFor(dc.Runner)
		if err != nil {
			return nil, err
		}
		argv, err := argvFromDeployConfig(engine, *dc)
		if err != nil {
			return nil, err
		}
		return withMetricsArgs(argv, engine), nil
	}
	d.BuildAliasArgv = func(snapshot resolver.Snapshot) ([]string, error) {
		engine, err := engineFor(snapshot.Selection.Provider)
		if err != nil {
			return nil, err
		}
		argv, err := buildServeArgvWithOptions(io.Discard, engine, snapshot.Selection, snapshot.Source, serveargv.Options{
			Params:          snapshot.ResolvedParams,
			Preset:          snapshot.Preset,
			PresetPath:      snapshot.PresetPath,
			DropCredentials: true,
		})
		if err != nil {
			return nil, err
		}
		return withMetricsArgs(argv, engine), nil
	}
	d.ScrapeFor = func(dc *inference.DeployConfig, argv []string) metrics.ScrapeTarget {
		engine, err := engineFor(dc.Runner)
		if err != nil {
			return metrics.ScrapeTarget{}
		}
		return scrapeTargetFor(engine, "", argv)
	}
	d.EndpointFor = func(dc *inference.DeployConfig, argv []string) *daemon.EngineEndpoint {
		engine, err := engineFor(dc.Runner)
		if err != nil {
			return nil
		}
		return engineEndpointFor(engine, "", argv)
	}
	d.EngineKeyArgs = engineKeyArgs
	// Nothing starts on boot; the listener is the daemon's whole job, so a
	// port conflict, socket error, or tokenless non-loopback refusal fails immediately.
	var ln net.Listener
	if socketExplicit {
		ln, err = daemon.ListenUnix(apiSocket, token)
	} else {
		ln, err = daemon.Listen(apiAddr, token)
	}
	if err != nil {
		return err
	}
	defer ln.Close()
	srv := &http.Server{Handler: d.Handler(token)}
	if socketExplicit {
		srv.ConnContext = daemon.UnixConnContext
	}
	// The daemon is a service, so its startup goes to the log rather than to a
	// terminal nobody is watching. (`spinloop serve`'s narration of the command
	// it is about to run stays on stdout — that is read by a person.) The
	// version rides the record rather than a line of its own: it is the same
	// string /v1/engines/{instanceId} reports, so the log and the API name one build.
	logger.Info("daemon ready: standing by to manage engines over the control API",
		slog.String("api", ln.Addr().String()),
		slog.String("version", d.Version))
	// Activity sampling runs for as long as the daemon does, independently of
	// anyone calling the API — that frequent, unprompted sampling is what
	// makes the idle time in /v1/engines/{instanceId} trustworthy.
	sampleCtx, stopSampling := context.WithCancel(context.Background())
	go d.SampleActivity(sampleCtx)

	// Foreground until signalled or the listener fails; a running engine is
	// stopped before the daemon exits. Backgrounding is the user's business
	// (tmux, systemd, launchd).
	return serveDaemonHTTP(srv, ln, sigCh, stopSampling, func() error {
		_, err := d.StopAllForShutdown()
		return err
	})
}

// daemonRequestTracker prevents new requests from entering during shutdown
// and waits for handlers that were already active. The mutex makes the
// closing transition and WaitGroup.Add mutually exclusive with Wait.
type daemonRequestTracker struct {
	mu      sync.Mutex
	wg      sync.WaitGroup
	closing bool
}

func (t *daemonRequestTracker) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.mu.Lock()
		if t.closing {
			t.mu.Unlock()
			next.ServeHTTP(w, r.WithContext(daemon.WithShutdown(r.Context())))
			return
		}
		t.wg.Add(1)
		t.mu.Unlock()
		defer t.wg.Done()
		next.ServeHTTP(w, r)
	})
}

func (t *daemonRequestTracker) close() {
	t.mu.Lock()
	t.closing = true
	t.mu.Unlock()
}

func (t *daemonRequestTracker) wait() { t.wg.Wait() }

// serveDaemonHTTP runs the API until a signal or listener failure. Shutdown
// stops accepting new requests and drains active ones before the final engine
// stop, so a concurrent start cannot race the final engine stop.
func serveDaemonHTTP(srv *http.Server, ln net.Listener, sigCh <-chan os.Signal, stopSampling context.CancelFunc, stopAll func() error) error {
	tracker := &daemonRequestTracker{}
	handler := srv.Handler
	if handler == nil {
		handler = http.DefaultServeMux
	}
	srv.Handler = tracker.wrap(handler)
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case <-sigCh:
		tracker.close()
		stopSampling()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		shutdownErr := srv.Shutdown(shutdownCtx)
		_ = srv.Close()
		serveErrValue := <-serveErr
		// A shutdown timeout does not mean handlers have finished. Wait for
		// them before stopping engines; otherwise a start could race StopAll.
		tracker.wait()
		stopErr := stopAll()
		var result error
		// The previous TCP lifecycle ignored a shutdown deadline after closing
		// the server. Preserve that behaviour, but never skip the drain above.
		if shutdownErr != nil && !errors.Is(shutdownErr, context.DeadlineExceeded) {
			result = shutdownErr
		}
		if serveErrValue != nil && !errors.Is(serveErrValue, http.ErrServerClosed) && !errors.Is(serveErrValue, net.ErrClosed) {
			result = errors.Join(result, serveErrValue)
		}
		if stopErr != nil {
			result = errors.Join(result, fmt.Errorf("stopping engines: %w", stopErr))
		}
		return result
	case err := <-serveErr:
		tracker.close()
		stopSampling()
		_ = srv.Close()
		tracker.wait()
		stopErr := stopAll()
		if err == nil {
			err = errors.New("control API listener stopped")
		}
		listenerErr := fmt.Errorf("control API listener stopped: %w", err)
		if stopErr != nil {
			return errors.Join(listenerErr, fmt.Errorf("stopping engines: %w", stopErr))
		}
		return listenerErr
	}
}

// supervisedForeground is one foreground engine serve supervises — the view
// run's daemon and supervisor, the stop that ends it gracefully, and the wait
// that reports its exit as the run's result.
type supervisedForeground struct {
	d    *daemon.Daemon
	stop func()       // stop the engine gracefully, escalating as a stop does elsewhere; blocks until it is down
	wait func() error // block until the engine exits and the run is wound down; nil where a stop on request or a clean exit counts as success
}

// startSupervisedForeground is the supervised-foreground construction shared
// by the serve view: the supervisor, daemon observation state, metrics switch,
// sampler, signal relay, graceful stop, and exit-status rule. The control API
// belongs to `spinloop daemon`, not to this foreground path.
func startSupervisedForeground(sel spinloop.Selection, spinloopPath string, engine serveEngine, argv []string, logLevel, logPath string) (*supervisedForeground, error) {
	if err := applySpinloopEnv(sel, spinloopPath); err != nil {
		return nil, err
	}
	// Resolve the log level after the Spinloop's environment is in place, so a
	// level set in the adjacent .env is honoured. Invalid values fail before the
	// engine starts.
	logger, err := commandLogger(logLevel)
	if err != nil {
		return nil, err
	}

	stateDir, err := daemon.StateDir()
	if err != nil {
		return nil, err
	}
	sup := daemon.NewSupervisor(logPath)
	sup.Logger = logger
	d := &daemon.Daemon{
		Sup: sup,
		Dir: stateDir,
		BuildArgv: func(*inference.DeployConfig) ([]string, error) {
			return nil, fmt.Errorf("the engine is foreground-managed by this serve; restart `spinloop serve` to change it")
		},
		ValidateConfig: validateDeployConfig,
		Collector:      &metrics.Collector{},
		Logger:         logger,
		Version:        version,
	}
	model := sel.Model
	if model == "" {
		model = sel.Alias
	}
	// The window the engine is started with, parsed from the Spinloop's own
	// CONTEXT so status and metrics report the same fact the engine was given.
	var contextSize int
	if sel.Context != "" {
		n, err := contextsize.Parse(sel.Context)
		if err != nil {
			return nil, err
		}
		contextSize = n
	}
	d.SetServed(sel.Provider, model, sel.Alias, contextSize)
	// The engine starts through the supervisor directly, so the output hook
	// that reads its self-reported generation rate is wired here rather than
	// in StartEngine. A forward-stdio run (empty LogPath) never captures a
	// line, so the hook simply never fires.
	sup.OnOutput = d.ObserveEngineLine
	// A supervised engine gets its metrics endpoint switched on, exactly as
	// the cloud path does for a deployed one; an engine with no metrics
	// dialect gets no added switch and the host's series.
	argv = withMetricsArgs(argv, engine)
	d.SetScrape(scrapeTargetFor(engine, sel.BaseURL, argv))
	d.SetEngineEndpoint(engineEndpointFor(engine, sel.BaseURL, argv))

	// The engine sits in its own process group, so Ctrl+C reaches only this
	// process — relay it as a stop. Installed before the engine starts so no
	// window exists where a signal kills serve and orphans it.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	stop := func() { sup.Stop() }
	go func() {
		<-sigCh
		stop()
	}()

	if err := sup.Start(argv); err != nil {
		signal.Stop(sigCh)
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s not found — %s", argv[0], engine.installHint)
		}
		return nil, err
	}
	// The engine started through the supervisor directly rather than through
	// StartEngine, so the activity record is stamped here instead.
	d.MarkActive()
	sampleCtx, stopSampling := context.WithCancel(context.Background())
	go d.SampleActivity(sampleCtx)

	wait := func() error {
		waitErr := sup.Wait()
		stopSampling()
		signal.Stop(sigCh)
		// A stop requested by the view or a signal lands here while the
		// supervisor is winding down.
		if state, _, _ := sup.Status(); state == daemon.StateStopped {
			// Stopped on request (signal or API) or exited cleanly: not an error.
			return nil
		}
		return waitErr
	}
	return &supervisedForeground{d: d, stop: stop, wait: wait}, nil
}

// daemonAPIAddr resolves the daemon's listen address from its two flags.
// --loopback is the shorthand for the loopback bind on the default port —
// the one Listen's exposure rule admits without a token — and giving it
// together with a typed --api-addr is a conflict, the same rule the token
// sources follow: a silent winner between two bind addresses is one you find
// out about from ps, not before the daemon starts.
func daemonAPIAddr(apiAddr string, addrExplicit, loopback bool) (string, error) {
	if loopback && addrExplicit {
		return "", fmt.Errorf("--loopback and --api-addr both given: pass one")
	}
	if loopback {
		return daemon.LoopbackAPIAddr, nil
	}
	return apiAddr, nil
}

// daemonToken resolves the control API's bearer token: the daemon's own
// variable over the shared resolution. The work list API and the gateway's
// callers resolve theirs the same way, each over its own variable, through
// apiTokenFrom. The daemon runs as a service and names no project, so it
// reads no .env: an empty envDir.
func daemonToken(literal, file string) (string, error) {
	return apiTokenFrom(literal, file, daemon.TokenEnvVar, "")
}

// apiTokenFrom resolves an API's bearer token: a file, the environment, or
// the command line — the environment variable's name given, the API's own:
// the daemon's control API, the gateway's callers and the work list API each
// resolve over their own, and none reads another's.
//
// Where the caller names a directory — factory.yaml's for the factory run,
// the working directory for the work commands — a variable already exported
// wins and the `.env` beside that file fills only the gap, the precedence
// spinloop uses everywhere (see the fleet file's token resolution). The
// daemon names no directory and so reads no .env: a service has no project
// directory to mean.
//
// The literal flag is offered here and refused for the *engine's* key, which
// looks inconsistent until you notice they are different kinds of secret. This
// token is configured locally by whoever runs the daemon, on a machine they
// have already decided to trust with it; the engine's key is set remotely by a
// client and persists on the node afterwards. A blanket "never on a command
// line" covered both and was too broad for the first. The trade-off — a command
// line is readable by every local user — belongs in the documentation rather
// than in this flag's one-line help, which would otherwise argue with itself.
//
// Two sources at once is a conflict rather than a precedence: a silent winner
// between two credentials is how an afternoon disappears into a 401 against the
// wrong value.
func apiTokenFrom(literal, file, envVar, envDir string) (string, error) {
	if literal != "" && file != "" {
		return "", fmt.Errorf("--api-token and --api-token-file both given: pass one")
	}
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("reading the API token from %s: %w", file, err)
		}
		token := strings.TrimSpace(string(data))
		if token == "" {
			return "", fmt.Errorf("the API token file %s is empty", file)
		}
		return token, nil
	}
	if literal != "" {
		return literal, nil
	}
	if v := os.Getenv(envVar); v != "" {
		return v, nil
	}
	if envDir == "" {
		return "", nil
	}
	vars, err := opencode.ParseEnvFile(filepath.Join(envDir, ".env"))
	if err != nil {
		return "", fmt.Errorf("reading %s from the .env beside %s: %w", envVar, envDir, err)
	}
	return vars[envVar], nil
}

// argvFromDeployConfig builds the engine command from a pushed deploy config:
// the config's model, alias and context go through the same per-engine param
// mapping a Spinloop's would, and its serveArgs — the preset already resolved
// by the pusher — are appended as-is.
func argvFromDeployConfig(engine serveEngine, dc inference.DeployConfig) ([]string, error) {
	model := dc.ModelID
	if dc.Quant != "" {
		model += ":" + dc.Quant
	}
	sel := spinloop.Selection{Provider: dc.Runner, Model: model, Alias: dc.ServedModelName}
	if dc.ContextSize > 0 {
		sel.Context = strconv.Itoa(dc.ContextSize)
	}
	if dc.Parallel > 0 {
		sel.Parallel = strconv.Itoa(dc.Parallel)
	}
	params, err := engine.params(sel)
	if err != nil {
		return nil, err
	}
	// llamacppServeParams scales a reconstructed CONTEXT by PARALLEL. A
	// preset/PARAM-supplied context was already unscaled in the stored config;
	// restore that value without changing the normal explicit-CONTEXT path.
	if dc.ContextFromPreset && dc.ContextSize > 0 {
		for i := range params {
			if engine.dialect.CanonicalKey(params[i].Key) == "ctx-size" {
				params[i].Value = strconv.Itoa(dc.ContextSize)
			}
		}
	}
	// No printf here: this runs inside a start request, and the daemon records
	// the same fact — source, runner and model — as a log record with a
	// timestamp and a level, rather than a bare line on the daemon's stdout.
	return assembleEngineArgv(engine, subcommandFor(engine, sel), params, dc.ServeArgs), nil
}

// validateDeployConfig rejects a pushed deploy config this host cannot serve:
// a runner that is not a local engine, or a model-less config for an engine
// that needs one.
func validateDeployConfig(dc inference.DeployConfig) error {
	engine, err := engineFor(dc.Runner)
	if err != nil {
		return err
	}
	if engine.needsModel && dc.ModelID == "" {
		return fmt.Errorf("deploy config names no model: set modelId")
	}
	return nil
}

// withMetricsArgs appends the engine's metrics-endpoint switch, unless the
// command already carries it (a preset may set it itself).
func withMetricsArgs(argv []string, engine serveEngine) []string {
	if len(engine.metricsArgs) == 0 {
		return argv
	}
	for _, a := range argv {
		if a == engine.metricsArgs[0] {
			return argv
		}
	}
	return append(argv, engine.metricsArgs...)
}

// scrapeTargetFor locates the engine's own endpoint for the collector, with
// the API key lifted from the command — a literal --api-key, or the contents
// of an --api-key-file (how the cloud delivers it) — so a gated /metrics still
// answers. The address is always resolved, even for an engine with no metrics
// dialect: the readiness check probes the engine's own /health there, and an
// engine with no /metrics to parse simply has an empty Engine.
//
// The address is taken from the engine's own --host/--port when it states
// them, because that is where the process actually binds. Only then the
// Spinloop's BASEURL, and only then the engine's compiled-in default. Getting
// this order wrong is not hypothetical: a cloud llama.cpp instance is driven
// by a deploy config rather than a Spinloop, so it stated no BASEURL, and the
// scraper fell back to llama.cpp's default 9931 while the engine sat on the
// deploy config's --port 8000. Every scrape was refused, silently, and the
// activity record — derived from those counters — never moved.
func scrapeTargetFor(engine serveEngine, baseURL string, argv []string) metrics.ScrapeTarget {
	bind := engineBindFrom(argv)
	if b := bindBaseURL(bind.host, bind.port); b != "" {
		baseURL = b
	}
	if baseURL == "" {
		baseURL = engine.defaultBaseURL
	}
	return metrics.ScrapeTarget{BaseURL: baseURL, Engine: engine.metricsEngine, APIKey: bind.key}
}

// engineKeyArgs gates an engine with a key the caller supplied, by pointing the
// engine at the file the daemon wrote. An engine with no key-file option is
// refused rather than gated with a literal argument: a command line is readable
// by every local user, which is the population the key exists to exclude.
func engineKeyArgs(dc *inference.DeployConfig, keyPath string) ([]string, error) {
	if dc == nil {
		return nil, fmt.Errorf("cannot gate an engine without knowing which one it is")
	}
	engine, err := engineFor(dc.Runner)
	if err != nil {
		return nil, err
	}
	if engine.apiKeyFileFlag == "" {
		return nil, fmt.Errorf(
			"%s cannot be gated with an API key: it has no option to read one from a file, "+
				"and spinloop will not pass a key on a command line where any local user can read it",
			dc.Runner)
	}
	return []string{engine.apiKeyFileFlag, keyPath}, nil
}

// engineBind is what the engine's own command line says about where it listens
// and whether it is gated. Both the metrics scrape and the endpoint status
// reports read it, so the two cannot disagree about the same engine.
type engineBind struct {
	host string
	port string
	key  string
}

// engineBindFrom reads the bind and key out of an engine command. The key is a
// literal --api-key or the contents of an --api-key-file (how the cloud
// delivers it).
func engineBindFrom(argv []string) engineBind {
	var b engineBind
	for i, a := range argv {
		if i+1 >= len(argv) {
			break
		}
		switch a {
		case "--api-key":
			b.key = argv[i+1]
		case "--api-key-file":
			if data, err := os.ReadFile(argv[i+1]); err == nil {
				b.key = strings.TrimSpace(string(data))
			}
		case "--host":
			b.host = argv[i+1]
		case "--port":
			b.port = argv[i+1]
		}
	}
	return b
}

// engineEndpointFor describes where an engine serves inference, for the
// daemon's status to report to a router. It reads the same command line the
// scrape target does, so a node cannot advertise one address and be scraped on
// another.
//
// The port follows the same precedence as the scrape: the engine's own --port,
// then the Spinloop's BASEURL, then the engine's compiled-in default. When none
// of those yields a port, nil is returned — a router is told nothing rather
// than a guess, and the fleet file's per-node override is the way through.
func engineEndpointFor(engine serveEngine, baseURL string, argv []string) *daemon.EngineEndpoint {
	bind := engineBindFrom(argv)
	port := bind.port
	path := ""
	if port == "" && baseURL != "" {
		if u, err := url.Parse(baseURL); err == nil {
			port, path = u.Port(), u.Path
		}
	}
	if port == "" && engine.defaultBaseURL != "" {
		if u, err := url.Parse(engine.defaultBaseURL); err == nil {
			port = u.Port()
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n <= 0 {
		return nil
	}
	// "/v1" is what an OpenAI-compatible client appends for itself, so
	// reporting it would be noise; anything else is a real prefix.
	if path == "/" || path == "/v1" {
		path = ""
	}
	return &daemon.EngineEndpoint{
		Port:         n,
		Path:         path,
		LoopbackOnly: bindIsLoopback(bind.host, engine.defaultBindLoopback),
		RequiresKey:  bind.key != "",
	}
}

// bindIsLoopback reports whether an engine bound to host answers only on this
// machine. An engine that states no --host falls back to whether its own
// default bind is loopback, which differs by engine: llama.cpp binds 127.0.0.1
// unless told otherwise, vLLM binds every interface.
func bindIsLoopback(host string, byDefault bool) bool {
	switch host {
	case "":
		return byDefault
	case "0.0.0.0", "::", "[::]", "*":
		return false
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		return ip.IsLoopback()
	}
	return host == "localhost"
}

// bindBaseURL turns the engine's --host/--port into the URL to scrape it on,
// or "" when the command says neither and there is nothing to improve on.
//
// A wildcard bind is rewritten to loopback: the scrape is always to an engine
// on this host, and 0.0.0.0 names every interface rather than one to dial.
func bindBaseURL(host, port string) string {
	if host == "" && port == "" {
		return ""
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]", "*":
		host = "127.0.0.1"
	}
	if port == "" {
		return "http://" + host
	}
	return "http://" + net.JoinHostPort(host, port)
}

// cmdDaemon runs the command through the tree — the seam the suite calls.
func cmdDaemon(args []string) error { return execCmd(daemonCmd(), args) }
