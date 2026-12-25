package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spinloop-ai/spinloop/internal/fleet"
)

const directDaemonNodeName = "daemon"

// daemonTargetOptions are the flags shared by the top-level observation
// commands when they address one daemon directly.
type daemonTargetOptions struct {
	daemonURL    string
	daemonSocket string
	apiTokenFile string
	tokenEnv     string
}

func registerDaemonTargetFlags(fs *pflag.FlagSet, opts *daemonTargetOptions) {
	fs.StringVar(&opts.daemonURL, "daemon", "", "daemon control API endpoint (HTTP(S) or unix:<path>; overrides "+modelDaemonEnvVar+")")
	fs.StringVar(&opts.daemonSocket, "daemon-socket", "", "daemon control API Unix socket path (overrides "+modelDaemonSocketEnvVar+")")
	_ = fs.MarkHidden("daemon-socket")
	fs.StringVar(&opts.apiTokenFile, "api-token-file", "", "read the daemon bearer token from this file")
	fs.StringVar(&opts.tokenEnv, "token-env", "", "name the environment variable holding the daemon bearer token")
}

// directDaemonRequested reports whether the operator explicitly selected a
// direct daemon target. In particular, SPINLOOP_DAEMON_URL and
// SPINLOOP_DAEMON_SOCKET alone do not change the established fleet-target
// behaviour of observation commands.
func directDaemonRequested(c *cobra.Command) bool {
	for _, name := range []string{"daemon", "daemon-socket"} {
		if flag := c.Flags().Lookup(name); flag != nil && flag.Changed {
			return true
		}
	}
	return false
}

// validateDirectDaemonTarget rejects ambiguous target selection before any
// fleet file, Spinloop environment, or daemon request is resolved.
func validateDirectDaemonTarget(c *cobra.Command, nodeName string, args []string) error {
	if !directDaemonRequested(c) {
		return nil
	}
	var conflicts []string
	if c.Flags().Changed("fleet") {
		conflicts = append(conflicts, "--fleet")
	}
	if c.Flags().Changed("node") || nodeName != "" {
		conflicts = append(conflicts, "--node")
	}
	if len(args) > 0 {
		conflicts = append(conflicts, "a positional node")
	}
	if len(conflicts) > 0 {
		endpointFlag := "--daemon"
		if !c.Flags().Changed("daemon") && c.Flags().Changed("daemon-socket") {
			endpointFlag = "--daemon-socket"
		}
		return fmt.Errorf("%s cannot be combined with %s", endpointFlag, strings.Join(conflicts, ", "))
	}
	return nil
}

func validateDirectInstanceID(c *cobra.Command, instanceID string) error {
	if directDaemonRequested(c) && c.Flags().Changed("instance-id") && strings.TrimSpace(instanceID) == "" {
		return fmt.Errorf("instance ID must not be blank")
	}
	return nil
}

// observationFanOut is implemented by both a fleet config and a directly
// addressed set of nodes. It lets the existing observation pipelines share
// their calls, cursors, watches, and renderers.
type observationFanOut interface {
	FanOut(context.Context, fleet.Call) []fleet.NodeResult
}

type directObservationTarget struct {
	node fleet.Node
}

func (t directObservationTarget) FanOut(ctx context.Context, call fleet.Call) []fleet.NodeResult {
	return fleet.FanOutNodes(ctx, call, []fleet.Node{t.node})
}

func newDirectObservationTarget(c *cobra.Command, opts daemonTargetOptions) (directObservationTarget, error) {
	baseURL, socket, token, err := daemonEndpointConfig(c, opts.apiTokenFile, opts.tokenEnv)
	if err != nil {
		return directObservationTarget{}, err
	}
	return directObservationTarget{node: fleet.NewDaemonNode(directDaemonNodeName, baseURL, socket, token)}, nil
}
