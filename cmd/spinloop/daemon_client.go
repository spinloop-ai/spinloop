package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/daemonclient"
)

// daemonClientOptions are the explicit inputs to the narrow daemon boundary.
// No option accepts a literal daemon token: credentials arrive by file,
// environment reference, or an explicitly selected authentication alias.
type daemonClientOptions struct {
	daemonURL    string
	authAlias    string
	apiTokenFile string
	tokenEnv     string
	engineKeyEnv string
	instanceID   string
}

func daemonClientCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "daemon-client",
		Short: "drive a daemon through a JSON client boundary",
		Long: `drives a daemon without exporting deploy configs, environment values, or tokens.
start resolves a Spinloop alias and sends one start request; list reads the
instance envelope; metrics and stop require an explicit instance ID. Successful
stdout is only the daemon's JSON response.`,
		Args:          groupArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          groupFallback,
	}
	c.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return errors.New("daemon client invalid flag or flag value")
	})
	c.AddCommand(
		daemonClientStartCmd(),
		daemonClientListCmd(),
		daemonClientMetricsCmd(),
		daemonClientStopCmd(),
	)
	return c
}

func daemonClientStartCmd() *cobra.Command {
	var opts daemonClientOptions
	c := &cobra.Command{
		Use:   "start [spinloop-alias]",
		Short: "resolve a Spinloop and start one daemon engine",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 1 {
				return errors.New("daemon client start takes at most one Spinloop alias")
			}
			return nil
		},
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			return runDaemonClientStart(c, args, opts)
		},
		ValidArgsFunction: aliasSlot,
	}
	addDaemonClientFlags(c, &opts, true)
	return c
}

func daemonClientListCmd() *cobra.Command {
	var opts daemonClientOptions
	c := &cobra.Command{
		Use:   "list",
		Short: "list daemon engine instances as JSON",
		Args:  daemonClientNoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runDaemonClientList(c, opts)
		},
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	addDaemonClientFlags(c, &opts, false)
	return c
}

func daemonClientMetricsCmd() *cobra.Command {
	var opts daemonClientOptions
	c := &cobra.Command{
		Use:   "metrics",
		Short: "read metrics for one explicit daemon instance",
		Args:  daemonClientNoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runDaemonClientMetrics(c, opts)
		},
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	addDaemonClientFlags(c, &opts, false)
	c.Flags().Var(&daemonClientInstanceIDFlag{target: &opts.instanceID}, "instance-id", "instance ID to read metrics for (required)")
	return c
}

func daemonClientStopCmd() *cobra.Command {
	var opts daemonClientOptions
	c := &cobra.Command{
		Use:   "stop",
		Short: "stop one explicit daemon instance",
		Args:  daemonClientNoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runDaemonClientStop(c, opts)
		},
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	addDaemonClientFlags(c, &opts, false)
	c.Flags().Var(&daemonClientInstanceIDFlag{target: &opts.instanceID}, "instance-id", "instance ID to stop (required; never all)")
	return c
}

// daemonClientInstanceIDFlag rejects repetition at parse time. Cobra's ordinary
// string flag would otherwise silently keep the last value.
type daemonClientInstanceIDFlag struct {
	target *string
	set    bool
}

func (f *daemonClientInstanceIDFlag) Set(value string) error {
	if f.set {
		return errors.New("daemon client instance ID may be supplied only once")
	}
	f.set = true
	*f.target = value
	return nil
}

func (f *daemonClientInstanceIDFlag) String() string {
	if f.target == nil {
		return ""
	}
	return *f.target
}

func (f *daemonClientInstanceIDFlag) Type() string { return "string" }

func daemonClientNoArgs(_ *cobra.Command, args []string) error {
	if len(args) != 0 {
		return errors.New("daemon client operation takes no positional arguments")
	}
	return nil
}

func addDaemonClientFlags(c *cobra.Command, opts *daemonClientOptions, start bool) {
	c.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return errors.New("daemon client invalid flag or flag value")
	})
	fs := c.Flags()
	fs.StringVar(&opts.daemonURL, "daemon-url", daemonclient.DefaultBaseURL, "daemon control API base URL")
	fs.StringVar(&opts.authAlias, "auth-alias", "", "registered alias whose environment supplies the daemon bearer token")
	fs.StringVar(&opts.apiTokenFile, "api-token-file", "", "read the daemon bearer token from this file")
	fs.StringVar(&opts.tokenEnv, "token-env", "", "name the environment variable holding the daemon bearer token")
	if start {
		fs.StringVar(&opts.engineKeyEnv, "engine-key-env", "", "name the environment variable holding the engine API key")
	}
}

func runDaemonClientStart(c *cobra.Command, args []string, opts daemonClientOptions) error {
	if err := preflightDaemonClientOptions(opts); err != nil {
		return err
	}
	explicitToken, err := readExplicitDaemonToken(opts)
	if err != nil {
		return err
	}
	initialSecrets := appendDaemonEnvironmentSecrets([]string{explicitToken}, opts)
	if err := validateDaemonURLWithSecrets(opts.daemonURL, initialSecrets); err != nil {
		return err
	}
	source := ""
	if len(args) == 1 {
		source = args[0]
	}
	plan, err := resolveDaemonStartPlan(source, opts, explicitToken, initialSecrets...)
	if err != nil {
		return err
	}
	status, err := plan.client.Start(c.Context(), plan.request)
	if err != nil {
		return err
	}
	return writeDaemonClientJSON(c, status)
}

func runDaemonClientList(c *cobra.Command, opts daemonClientOptions) error {
	client, err := daemonClientForRead(opts)
	if err != nil {
		return err
	}
	response, err := client.List(c.Context())
	if err != nil {
		return err
	}
	return writeDaemonClientJSON(c, response)
}

func runDaemonClientMetrics(c *cobra.Command, opts daemonClientOptions) error {
	if err := requireDaemonClientInstanceID(opts.instanceID, "metrics"); err != nil {
		return err
	}
	client, err := daemonClientForRead(opts)
	if err != nil {
		return err
	}
	response, err := client.Metrics(c.Context(), opts.instanceID)
	if err != nil {
		return err
	}
	return writeDaemonClientJSON(c, response)
}

func runDaemonClientStop(c *cobra.Command, opts daemonClientOptions) error {
	if err := requireDaemonClientInstanceID(opts.instanceID, "stop"); err != nil {
		return err
	}
	client, err := daemonClientForRead(opts)
	if err != nil {
		return err
	}
	response, err := client.Stop(c.Context(), opts.instanceID)
	if err != nil {
		return err
	}
	return writeDaemonClientJSON(c, response)
}

func requireDaemonClientInstanceID(id, operation string) error {
	if !daemonclient.ValidInstanceID(id) || daemonclient.ValidateURLReference(id, nil) != nil {
		return fmt.Errorf("daemon client %s requires one explicit instance ID", operation)
	}
	return nil
}

func writeDaemonClientJSON(c *cobra.Command, value any) error {
	if err := json.NewEncoder(c.OutOrStdout()).Encode(value); err != nil {
		return errors.New("daemon client could not encode the response")
	}
	return nil
}
