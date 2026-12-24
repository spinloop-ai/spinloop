package main

import (
	"os"

	"github.com/spf13/cobra"
)

type modelStatusOptions struct {
	daemonURL    string
	instanceID   string
	apiTokenFile string
	tokenEnv     string
}

type modelLsOptions struct {
	daemonURL    string
	apiTokenFile string
	tokenEnv     string
}

func modelStatusCmd() *cobra.Command {
	var opts modelStatusOptions
	c := &cobra.Command{
		Use:           "status",
		Short:         "show daemon model instance status",
		Long:          `shows all daemon model instances, or one explicitly selected instance.`,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runModelStatus(c, opts)
		},
	}
	c.SetErr(os.Stderr)
	fs := c.Flags()
	fs.StringVar(&opts.daemonURL, "daemon", "", "daemon control API URL (overrides "+modelDaemonEnvVar+")")
	fs.Var(&modelInstanceIDValue{target: &opts.instanceID}, "instance-id", "instance ID to read")
	fs.StringVar(&opts.apiTokenFile, "api-token-file", "", "read the daemon bearer token from this file")
	fs.StringVar(&opts.tokenEnv, "token-env", "", "name the environment variable holding the daemon bearer token")
	return c
}

func modelLsCmd() *cobra.Command {
	var opts modelLsOptions
	c := &cobra.Command{
		Use:           "ls",
		Short:         "list daemon model aliases",
		Long:          `lists aliases registered on the daemon with safe deployment metadata.`,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runModelLs(c, opts)
		},
	}
	c.SetErr(os.Stderr)
	fs := c.Flags()
	fs.StringVar(&opts.daemonURL, "daemon", "", "daemon control API URL (overrides "+modelDaemonEnvVar+")")
	fs.StringVar(&opts.apiTokenFile, "api-token-file", "", "read the daemon bearer token from this file")
	fs.StringVar(&opts.tokenEnv, "token-env", "", "name the environment variable holding the daemon bearer token")
	return c
}
