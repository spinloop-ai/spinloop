package main

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/daemontransport"
)

const (
	modelDaemonEnvVar       = "SPINLOOP_DAEMON_URL"
	modelDaemonSocketEnvVar = "SPINLOOP_DAEMON_SOCKET"
)

type modelServeOptions struct {
	daemonURL    string
	daemonSocket string
	alias        string
	aliasSet     bool
	runner       string
	model        string
	context      string
	parallel     string
	servedName   string
	baseURL      string
	engineKeyEnv string
	params       []string
	apiTokenFile string
	tokenEnv     string
}

type modelStopOptions struct {
	daemonURL    string
	daemonSocket string
	instanceID   string
	all          bool
	yes          bool
	apiTokenFile string
	tokenEnv     string
}

// modelCmd is the daemon-only model command group. It deliberately has no
// foreground executor: top-level serve remains the foreground launch path.
func modelCmd() *cobra.Command {
	c := &cobra.Command{
		Use:           "model",
		Short:         "start and stop daemon model instances",
		Long:          `starts and stops model instances through a daemon's control API.`,
		Args:          groupArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          groupFallback,
	}
	c.SetErr(os.Stderr)
	c.AddCommand(modelServeCmd(), modelStopCmd(), modelStatusCmd(), modelLsCmd())
	return c
}

func addModelDaemonEndpointFlags(c *cobra.Command, daemonURL, daemonSocket *string) {
	fs := c.Flags()
	fs.StringVar(daemonURL, "daemon", "", "daemon control API URL (HTTP(S), unix://<path>, or unix:<path>; overrides "+modelDaemonEnvVar+")")
	fs.StringVar(daemonSocket, "daemon-socket", "", "daemon control API Unix socket path (overrides "+modelDaemonSocketEnvVar+")")
	// Keep the original socket setting working for existing configurations, but
	// present the single --daemon endpoint option in help.
	_ = fs.MarkHidden("daemon-socket")
}

func modelServeCmd() *cobra.Command {
	var opts modelServeOptions
	c := &cobra.Command{
		Use:           "serve [alias]",
		Short:         "start a model instance through a daemon",
		Long:          `starts one model instance through a daemon using a daemon-local alias or explicit deployment options.`,
		Args:          cobra.MaximumNArgs(1),
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			if len(args) == 1 {
				if opts.aliasSet {
					return fmt.Errorf("alias supplied both positionally and with --alias")
				}
				opts.alias = args[0]
				opts.aliasSet = true
			}
			return runModelServe(c, opts)
		},
	}
	c.SetErr(os.Stderr)
	fs := c.Flags()
	addModelDaemonEndpointFlags(c, &opts.daemonURL, &opts.daemonSocket)
	fs.Var(&modelAliasValue{target: &opts.alias, set: &opts.aliasSet}, "alias", "daemon-local alias to start")
	fs.StringVar(&opts.runner, "runner", "", "local inference runner")
	fs.StringVar(&opts.model, "model", "", "model reference")
	fs.StringVar(&opts.context, "context", "", "context size")
	fs.StringVar(&opts.parallel, "parallel", "", "concurrent request slots")
	fs.StringVar(&opts.servedName, "served-name", "", "name the model is served under")
	fs.StringVar(&opts.baseURL, "base-url", "", "engine bind URL")
	fs.StringVar(&opts.engineKeyEnv, "engine-key-env", "", "environment variable holding the per-start engine key")
	fs.StringArrayVar(&opts.params, "param", nil, "runner parameter as key=value or a bare key")
	fs.StringVar(&opts.apiTokenFile, "api-token-file", "", "read the daemon bearer token from this file")
	fs.StringVar(&opts.tokenEnv, "token-env", "", "name the environment variable holding the daemon bearer token")
	c.SetFlagErrorFunc(modelServeFlagError)
	return c
}

// A positional alias beginning with a dash is parsed as a flag before alias
// validation. Do not echo that untrusted value in a flag-parse error.
func modelServeFlagError(_ *cobra.Command, err error) error {
	message := err.Error()
	if strings.Contains(message, "unknown flag") || strings.Contains(message, "unknown shorthand flag") {
		return fmt.Errorf("invalid model serve arguments; use a registered alias or explicit deployment flags")
	}
	if strings.Contains(message, "alias may be supplied only once") {
		return fmt.Errorf("alias may be supplied only once")
	}
	return err
}

func modelStopCmd() *cobra.Command {
	var opts modelStopOptions
	c := &cobra.Command{
		Use:           "stop",
		Short:         "stop daemon model instances",
		Long:          `stops one explicitly selected model instance or all instances through a daemon.`,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runModelStop(c, opts)
		},
	}
	c.SetErr(os.Stderr)
	fs := c.Flags()
	addModelDaemonEndpointFlags(c, &opts.daemonURL, &opts.daemonSocket)
	fs.Var(&modelInstanceIDValue{target: &opts.instanceID}, "instance-id", "instance ID to stop")
	fs.BoolVar(&opts.all, "all", false, "stop all instances on the daemon")
	fs.BoolVar(&opts.yes, "yes", false, "stop without asking for confirmation")
	fs.StringVar(&opts.apiTokenFile, "api-token-file", "", "read the daemon bearer token from this file")
	fs.StringVar(&opts.tokenEnv, "token-env", "", "name the environment variable holding the daemon bearer token")
	return c
}

// modelLegacyDaemonSocket resolves the original socket flag/environment. It is
// kept for compatibility; new configurations can use a unix: endpoint on
// --daemon instead.
func modelLegacyDaemonSocket(c *cobra.Command) (string, error) {
	raw := os.Getenv(modelDaemonSocketEnvVar)
	if flag := c.Flags().Lookup("daemon-socket"); flag != nil && flag.Changed {
		raw = flag.Value.String()
		if raw == "" {
			return "", fmt.Errorf("daemon socket must not be empty")
		}
	}
	if raw == "" {
		return "", nil
	}
	if err := daemon.ValidateSocketPath(raw); err != nil {
		return "", err
	}
	return raw, nil
}

// modelDaemonRaw resolves the daemon endpoint in the same precedence order as
// the original URL setting: flag, environment, then loopback default.
func modelDaemonRaw(c *cobra.Command) (raw string, configured bool, err error) {
	raw = os.Getenv(modelDaemonEnvVar)
	configured = raw != ""
	if flag := c.Flags().Lookup("daemon"); flag != nil && flag.Changed {
		raw = flag.Value.String()
		configured = true
		if raw == "" {
			return "", false, fmt.Errorf("daemon URL must not be empty")
		}
	}
	if raw == "" {
		raw = "http://" + daemon.LoopbackAPIAddr
	}
	return raw, configured, nil
}

// modelUnixSocketPath recognises the two UDS endpoint forms accepted by
// --daemon. The authority form treats everything after unix:// as the path;
// the opaque form treats everything after unix: as the path. Thus unix:///tmp/a
// and unix:/tmp/a both name /tmp/a, while unix://socket/a and unix:socket/a
// name socket/a relative to the working directory.
func modelUnixSocketPath(raw string) (path string, ok bool, err error) {
	if !strings.HasPrefix(raw, "unix:") {
		return "", false, nil
	}
	if strings.ContainsAny(raw, "?#") {
		return "", true, fmt.Errorf("daemon Unix socket URL must not contain a query or fragment")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "unix" {
		return "", true, fmt.Errorf("invalid daemon Unix socket URL")
	}
	if u.User != nil {
		return "", true, fmt.Errorf("daemon Unix socket URL must not contain userinfo")
	}
	path = u.Path
	if u.Opaque != "" {
		path = u.Opaque
	}
	if u.Host != "" {
		path = u.Host + u.Path
	}
	if path == "" {
		return "", true, fmt.Errorf("daemon Unix socket URL must include a socket path")
	}
	if err := daemon.ValidateSocketPath(path); err != nil {
		return "", true, err
	}
	return path, true, nil
}

// modelDaemonEndpoint resolves both the logical HTTP URL and, when requested,
// the actual UDS path. A UDS endpoint never falls back to TCP.
func modelDaemonEndpoint(c *cobra.Command) (baseURL, socket string, err error) {
	legacySocket, err := modelLegacyDaemonSocket(c)
	if err != nil {
		return "", "", err
	}
	raw, configured, err := modelDaemonRaw(c)
	if err != nil {
		return "", "", err
	}
	if socket, ok, err := modelUnixSocketPath(raw); err != nil {
		return "", "", err
	} else if ok {
		if legacySocket != "" {
			return "", "", fmt.Errorf("daemon URL and daemon socket are mutually exclusive")
		}
		return daemontransport.LogicalBaseURL, socket, nil
	}
	if legacySocket != "" {
		if configured {
			return "", "", fmt.Errorf("daemon URL and daemon socket are mutually exclusive")
		}
		return daemontransport.LogicalBaseURL, legacySocket, nil
	}
	baseURL, err = validateModelHTTPURL(raw)
	if err != nil {
		return "", "", err
	}
	return baseURL, "", nil
}

// modelDaemonSocket returns the UDS path selected by either the original socket
// setting or a unix: endpoint on --daemon.
func modelDaemonSocket(c *cobra.Command) (string, error) {
	_, socket, err := modelDaemonEndpoint(c)
	return socket, err
}

// modelDaemonURL returns the logical HTTP URL used by the shared transport.
func modelDaemonURL(c *cobra.Command) (string, error) {
	baseURL, _, err := modelDaemonEndpoint(c)
	return baseURL, err
}

func validateModelHTTPURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("daemon URL must be an absolute HTTP(S) URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("daemon URL must use HTTP or HTTPS")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("daemon URL must not contain userinfo, query, or fragment")
	}
	if u.Scheme == "http" && !modelLoopbackHost(u.Hostname()) {
		return "", fmt.Errorf("non-loopback daemon URLs must use HTTPS")
	}
	return strings.TrimRight(raw, "/"), nil
}

func modelLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
