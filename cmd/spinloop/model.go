package main

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/daemon"
)

const modelDaemonEnvVar = "SPINLOOP_DAEMON_URL"

type modelServeOptions struct {
	daemonURL    string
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

func modelServeCmd() *cobra.Command {
	var opts modelServeOptions
	c := &cobra.Command{
		Use:           "serve",
		Short:         "start a model instance through a daemon",
		Long:          `starts one model instance through a daemon using explicit deployment options.`,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runModelServe(c, opts)
		},
	}
	c.SetErr(os.Stderr)
	fs := c.Flags()
	fs.StringVar(&opts.daemonURL, "daemon", "", "daemon control API URL (overrides "+modelDaemonEnvVar+")")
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
	return c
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
	fs.StringVar(&opts.daemonURL, "daemon", "", "daemon control API URL (overrides "+modelDaemonEnvVar+")")
	fs.Var(&modelInstanceIDValue{target: &opts.instanceID}, "instance-id", "instance ID to stop")
	fs.BoolVar(&opts.all, "all", false, "stop all instances on the daemon")
	fs.BoolVar(&opts.yes, "yes", false, "stop without asking for confirmation")
	fs.StringVar(&opts.apiTokenFile, "api-token-file", "", "read the daemon bearer token from this file")
	fs.StringVar(&opts.tokenEnv, "token-env", "", "name the environment variable holding the daemon bearer token")
	return c
}

// modelDaemonURL resolves the command's daemon endpoint. This variable has an
// explicit URL suffix, so it is read directly rather than through Viper's
// automatic SPINLOOP_<flag> mapping.
func modelDaemonURL(c *cobra.Command) (string, error) {
	raw := os.Getenv(modelDaemonEnvVar)
	if flag := c.Flags().Lookup("daemon"); flag != nil && flag.Changed {
		raw = flag.Value.String()
		if raw == "" {
			return "", fmt.Errorf("daemon URL must not be empty")
		}
	}
	if raw == "" {
		raw = "http://" + daemon.LoopbackAPIAddr
	}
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
