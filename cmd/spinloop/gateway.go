// spinloop gateway: the fleet's OpenAI-compatible front door. It is the fleet
// client wearing a server — selection, waking, endpoint resolution, and key
// handling all come from internal/fleet, and the HTTP surface lives in
// internal/gateway, so this command resolves the fleet file, resolves its own
// token the way the daemon's is resolved, and serves.

package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-lambda-go/lambdaurl"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/gateway"
	"github.com/spinloop-ai/spinloop/internal/inference"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// resolvedGatewayFleetFile applies the working-directory default for gateway
// commands. The underlying resolvedFleetFile keeps an empty value for callers
// that need to distinguish a discovered fleet from an explicitly named one.
func resolvedGatewayFleetFile() string {
	if path := resolvedFleetFile(); path != "" {
		return path
	}
	return "./" + fleet.DefaultFile
}

func gatewayCmd() *cobra.Command {
	var fleetPath, listen, apiToken, apiTokenFile string
	var wakeTimeout time.Duration
	var maxRequestBytes int64
	var loopback bool
	c := &cobra.Command{
		Use:   "gateway",
		Short: "serve the fleet under one OpenAI-compatible endpoint",
		Long: `runs in the foreground, the way spinloop serve does: it holds the
fleet file it serves (a --fleet path, SPINLOOP_FLEET, or ./fleet.yaml),
answers /v1/models and completion requests by choosing a node with the
fleet's own selector, and wakes a node when nothing is serving what a
request asks for, holding the request until the engine answers. It needs
the same environment a machine running spinloop fleet start would: the
tokens the fleet file names, set here or in the .env beside it.

A fleet file points an agent at it with a gateway section that names its
address:

    gateway:
      url: http://gateway.internal:4000

The agent then needs only the gateway's token, as OPENAI_API_KEY.

The gateway subcommands host the same gateway on AWS Lambda: deploy
stages the function ZIP and deploys the gateway stack, status prints the
deployed gateway's URL and details, and destroy removes the stack. The
gateway's own logs are read by spinloop logs --node gateway; the logs
subcommand points there.`,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			if isLambda() {
				// The hosted function resolves its fleet file through its own
				// chain — SPINLOOP_FLEET_PATH, then the ZIP-baked default —
				// so it takes the raw flag value, never resolvedFleetFile():
				// the function's environment is the stack's, not the
				// operator's shell, and SPINLOOP_FLEET must not reach it.
				return runGatewayLambda(fleetPath, apiToken, apiTokenFile, wakeTimeout, maxRequestBytes)
			}
			return runGatewayCommand(resolvedGatewayFleetFile(), listen, apiToken, apiTokenFile, wakeTimeout, maxRequestBytes, loopback, c.Flags())
		},
	}
	c.AddCommand(gatewayDeployCmd(), gatewayStatusCmd(), gatewayDestroyCmd(), gatewayLogsCmd())
	fs := c.Flags()
	fs.StringVarP(&fleetPath, "fleet", "f", "", fleetFileUsage)
	fs.StringVar(&listen, "listen", gateway.DefaultListen, "the address to listen on")
	fs.BoolVarP(&loopback, "loopback", "l", false, "bind the gateway to loopback on the default port ("+gateway.LoopbackListen+"); needs no token")
	fs.StringVar(&apiTokenFile, "api-token-file", "", "read the gateway's bearer token from this file")
	fs.StringVar(&apiToken, "api-token", "", "the gateway's bearer token")
	fs.DurationVar(&wakeTimeout, "wake-timeout", 0, "how long to wait for a woken engine to answer")
	fs.Int64Var(&maxRequestBytes, "max-request-bytes", gateway.DefaultMaxRequestBytes, "the largest completion request body to accept, in bytes")
	compRegister(c, "fleet", compFiles)
	return c
}

// cmdGateway runs the command through the tree — the seam the suite calls.
func cmdGateway(args []string) error { return execCmd(gatewayCmd(), args) }

// gatewayToken resolves the gateway's own bearer token. Explicit file and
// literal flags come first, then exported SPINLOOP_GATEWAY_API_TOKEN and the
// OPENAI_API_KEY fallback, then the same two variables in the .env beside the
// fleet file. The daemon's SPINLOOP_API_TOKEN is deliberately not a source.
func gatewayToken(literal, file, envDir string) (string, error) {
	token, err := apiTokenFrom(literal, file, fleet.GatewayTokenEnvVar, "")
	if err != nil {
		return "", err
	}
	if token != "" {
		return token, nil
	}
	if v := os.Getenv(fleet.DefaultGatewayTokenEnv); v != "" {
		return v, nil
	}
	if envDir == "" {
		return "", nil
	}
	for _, name := range []string{fleet.GatewayTokenEnvVar, fleet.DefaultGatewayTokenEnv} {
		token, err := apiTokenFrom("", "", name, envDir)
		if err != nil {
			return "", err
		}
		if token != "" {
			return token, nil
		}
	}
	return "", nil
}

// buildGatewayHandler resolves the fleet file and the gateway's token, checks
// the file's token references the way a startup must, and builds the handler.
// Everything that can fail without serving fails here, before anything listens
// or serves — the foreground command, the Lambda host and their tests all share
// it, so a failure reads the same whichever way the gateway is served.
func buildGatewayHandler(fleetPath, apiToken, apiTokenFile string, maxRequestBytes int64) (*gateway.Handler, string, *fleet.Config, error) {
	cfg, err := fleet.Resolve(fleetPath)
	if err != nil {
		return nil, "", nil, err
	}
	token, err := gatewayToken(apiToken, apiTokenFile, cfg.Dir)
	if err != nil {
		return nil, "", nil, err
	}
	logger, err := commandLogger("")
	if err != nil {
		return nil, "", nil, err
	}
	// The gateway's own startup failures are the fleet file's: a token variable
	// it names that is set nowhere fails here, naming the node, rather than
	// surfacing later as a per-request authentication failure. A cloud node
	// naming no key variable is valid — its key is read from the control
	// plane — so only a variable that is named is checked.
	for _, entry := range cfg.Nodes {
		if _, err := cfg.Token(entry); err != nil {
			return nil, "", nil, err
		}
		if entry.Kind == fleet.KindCloud {
			if cfg.CloudEngineKeyReference(entry) == "" {
				continue
			}
			if _, err := cfg.CloudEngineToken(entry); err != nil {
				return nil, "", nil, err
			}
		} else if _, err := cfg.EngineToken(entry); err != nil {
			return nil, "", nil, err
		}
	}
	// The gateway is the client that wakes a node, so it resolves what each
	// node runs the way `spinloop fleet start` does: the node's own source,
	// never a config invented for the request.
	cfgFor := func(entry fleet.NodeConfig) (inference.DeployConfig, error) {
		return nodeDeployConfig(cfg, entry)
	}
	h := gateway.New(cfg, token, gateway.Options{ConfigFor: cfgFor, Log: logger, MaxRequestBytes: maxRequestBytes, Version: version})
	return h, token, cfg, nil
}

// runGatewayCommand is the body of `spinloop gateway`: the server, and the
// signal handling that shuts it down cleanly.
func runGatewayCommand(fleetPath, listen, apiToken, apiTokenFile string, wakeTimeout time.Duration, maxRequestBytes int64, loopback bool, flags *pflag.FlagSet) error {
	// Whether --listen was typed at all, not whether it differs from the
	// default: --listen :4000 --loopback is still a conflict, and a
	// compare-against-default check would let it pass.
	listenExplicit := flags.Changed("listen")
	listen, err := gatewayListenAddr(listen, listenExplicit, loopback)
	if err != nil {
		return err
	}
	// The override lives as long as the server serves, not as long as the
	// setup takes.
	var restore func()
	if wakeTimeout > 0 {
		prev := fleet.WakeTimeout
		fleet.WakeTimeout = wakeTimeout
		restore = func() { fleet.WakeTimeout = prev }
		defer restore()
	}
	if maxRequestBytes < 1 {
		return fmt.Errorf("--max-request-bytes must be at least 1, got %d", maxRequestBytes)
	}
	srv, ln, err := newGatewayServer(fleetPath, listen, apiToken, apiTokenFile, maxRequestBytes)
	if err != nil {
		return err
	}
	defer ln.Close()

	// The handler goes in before a signal can arrive, so a signal at any point
	// from here on shuts the server down rather than killing the process.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go srv.Serve(ln)

	// Foreground until signalled, the way the daemon waits: the signal is the
	// only exit, so the command returns nil when a clean shutdown ends Serve's
	// http.ErrServerClosed with it.
	<-sigCh
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	srv.Shutdown(ctx)
	cancel()
	return nil
}

// gatewayListenAddr resolves the address the gateway listens on: --loopback
// takes the default, and an explicit address and --loopback are two answers
// to one question.
func gatewayListenAddr(listen string, listenExplicit, loopback bool) (string, error) {
	if loopback && listenExplicit {
		return "", fmt.Errorf("--loopback and --listen both given: pass one")
	}
	if loopback {
		return gateway.LoopbackListen, nil
	}
	return listen, nil
}

// nodeDeployConfig is what one fleet node runs, derived from its own Spinloop
// source (a `file`, a registered alias, or a subdirectory beside the fleet
// file): read, its environment layered first, then its value references
// resolved against that environment. It is the chain `spinloop fleet start`
// runs per node, shared with the gateway's wake so a node woken for a request
// loads exactly what its own file says, on the machine that file's references
// speak for.
func nodeDeployConfig(cfg *fleet.Config, entry fleet.NodeConfig) (inference.DeployConfig, error) {
	arg, _, err := resolveNodeSpinloop(entry, cfg.Dir)
	if err != nil {
		return inference.DeployConfig{}, err
	}
	sel, path, err := readSpinloop("the Spinloop of node "+entry.Name, arg)
	if err != nil {
		return inference.DeployConfig{}, err
	}
	if err := applySpinloopEnv(sel, path); err != nil {
		return inference.DeployConfig{}, err
	}
	if sel, err = resolveSelection(sel); err != nil {
		return inference.DeployConfig{}, err
	}
	return deployConfigForNode(sel, path)
}

// newGatewayServer resolves the fleet file and the gateway's token, checks the
// file's token references the way a startup must, opens the listener, and
// prints the address a fleet file's gateway section names. Everything that can
// fail without serving fails here, before a listener exists.
func newGatewayServer(fleetPath, listen, apiToken, apiTokenFile string, maxRequestBytes int64) (*http.Server, net.Listener, error) {
	h, token, cfg, err := buildGatewayHandler(fleetPath, apiToken, apiTokenFile, maxRequestBytes)
	if err != nil {
		return nil, nil, err
	}
	ln, err := gateway.Listen(listen, token)
	if err != nil {
		return nil, nil, err
	}
	h.LogStart(ln.Addr().String())

	fmt.Printf("Gateway for %s is listening on %s\n", cfg.Path, ln.Addr().String())
	fmt.Printf("Name %s in the fleet file's gateway section\n\n", fleetURL(ln.Addr().String()))
	return &http.Server{Handler: h}, ln, nil
}

// isLambda reports whether this process is the gateway hosted on AWS Lambda:
// the function's own environment marks it, so the same binary serves the
// foreground gateway on a machine and the Function URL in the cloud.
func isLambda() bool { return os.Getenv(lambdaEnvVar) == "1" }

// lambdaEnvVar marks the process as the Lambda-hosted gateway. The gateway
// stack sets it on the function; nothing else does.
const lambdaEnvVar = "SPINLOOP_LAMBDA"

// lambdaFleetPathDefault is where the function ZIP carries the fleet file: the
// gateway's working directory is /var/task, and the fleet lives beneath it in
// config/, beside the Spinloop sources the file names.
const lambdaFleetPathDefault = "/var/task/config/fleet.yaml"

// runGatewayLambda is the body of the Lambda-hosted gateway: the same handler,
// registered with the AWS Lambda adapter instead of a listener. The handler is
// built exactly as the foreground path builds it — the same startup checks,
// the same failures, the same fleet resolution — and then blocks in the
// adapter: it never returns, and the wake timeout it applied never resets.
func runGatewayLambda(fleetPath, apiToken, apiTokenFile string, wakeTimeout time.Duration, maxRequestBytes int64) error {
	if maxRequestBytes < 1 {
		return fmt.Errorf("--max-request-bytes must be at least 1, got %d", maxRequestBytes)
	}
	if wakeTimeout > 0 {
		fleet.WakeTimeout = wakeTimeout
	}
	// The function runs in the control plane's VPC, on the engines' own
	// network: a cloud node is reached at its VPC-private address, not at the
	// public one the control plane publishes. The foreground gateway, on a
	// machine outside that network, leaves this false and reaches the engine
	// at the published address.
	fleet.PreferPrivateHost = true
	// The runtime invokes the binary with no arguments: the fleet file is the
	// one the function ZIP baked in, beside the sources the file names.
	if fleetPath == "" {
		fleetPath = os.Getenv("SPINLOOP_FLEET_PATH")
		if fleetPath == "" {
			fleetPath = lambdaFleetPathDefault
		}
	}
	h, _, _, err := buildGatewayHandler(fleetPath, apiToken, apiTokenFile, maxRequestBytes)
	if err != nil {
		return err
	}
	// The banner still speaks: on Lambda every cold start re-reads the baked
	// fleet, and this is the one line naming what that start served. There is
	// no bound address to name — the Function URL lives outside the process —
	// so the address it names is the hosting itself.
	h.LogStart("lambda")
	lambdaurl.Start(h)
	return nil
}

// fleetURL turns the address the gateway listens on into the URL a fleet file's
// gateway section names: an http URL the agent's machine can reach. The host it
// can know is the one it was told to bind; for a wildcard bind the host is
// whatever this machine is called from the other side, which only the operator
// knows.
func fleetURL(listenAddr string) string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return listenAddr
	}
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		host = "<this-machine>"
	}
	return "http://" + net.JoinHostPort(host, port)
}
