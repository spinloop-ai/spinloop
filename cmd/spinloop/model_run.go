package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/modelclient"
)

// modelAliasValue rejects repeated alias flags instead of silently keeping the
// last value, which would make a mutating start target ambiguous.
type modelAliasValue struct {
	target *string
	set    *bool
}

func (v *modelAliasValue) Set(value string) error {
	if *v.set {
		return fmt.Errorf("alias may be supplied only once")
	}
	*v.set = true
	*v.target = value
	return nil
}

func (v *modelAliasValue) String() string {
	if v.target == nil {
		return ""
	}
	return *v.target
}

func (v *modelAliasValue) Type() string { return "string" }

// modelInstanceIDValue rejects repeated instance flags instead of silently
// keeping the last value.
type modelInstanceIDValue struct {
	target *string
	set    bool
}

func (v *modelInstanceIDValue) Set(value string) error {
	if v.set {
		return fmt.Errorf("instance ID may be supplied only once")
	}
	v.set = true
	*v.target = value
	return nil
}

func (v *modelInstanceIDValue) String() string {
	if v.target == nil {
		return ""
	}
	return *v.target
}

func (v *modelInstanceIDValue) Type() string { return "string" }

func modelClientForCommand(c *cobra.Command, file, envName string) (modelclient.Client, error) {
	baseURL, token, err := modelClientConfig(c, file, envName)
	if err != nil {
		return modelclient.Client{}, err
	}
	socket, err := modelDaemonSocket(c)
	if err != nil {
		return modelclient.Client{}, err
	}
	return modelclient.Client{BaseURL: baseURL, Socket: socket, Token: token}, nil
}

func runModelServe(c *cobra.Command, opts modelServeOptions) error {
	aliasMode := opts.aliasSet || opts.alias != "" || c.Flags().Changed("alias")
	var request daemon.StartRequest
	if aliasMode {
		if err := validateModelAliasStart(c); err != nil {
			return err
		}
	} else {
		var err error
		request, err = modelStartRequest(opts)
		if err != nil {
			return err
		}
	}
	client, err := modelClientForCommand(c, opts.apiTokenFile, opts.tokenEnv)
	if err != nil {
		return err
	}
	if aliasMode {
		fmt.Fprintln(c.ErrOrStderr(), "starting daemon model alias")
	} else {
		fmt.Fprintln(c.ErrOrStderr(), "starting model instance")
	}
	var data []byte
	if aliasMode {
		data, err = client.StartAlias(c.Context(), opts.alias)
	} else {
		data, err = client.Start(c.Context(), request)
	}
	if err != nil {
		return modelRequestError(err)
	}
	return writeModelResult(c, data)
}

// Alias starts resolve entirely on the daemon. Explicit deployment flags have
// no meaning in that mode and must not be silently ignored.
func validateModelAliasStart(c *cobra.Command) error {
	for _, name := range []string{
		"runner", "model", "context", "parallel", "served-name", "base-url", "param", "engine-key-env",
	} {
		if c.Flags().Changed(name) {
			return fmt.Errorf("--%s cannot be combined with an alias start; use an alias or explicit deployment flags", name)
		}
	}
	return nil
}

func runModelStop(c *cobra.Command, opts modelStopOptions) error {
	request, err := modelStopRequest(c, opts)
	if err != nil {
		return err
	}
	confirmed, err := confirmModelStop(c, opts.all, opts.yes)
	if err != nil {
		return err
	}
	if !confirmed {
		return nil
	}
	client, err := modelClientForCommand(c, opts.apiTokenFile, opts.tokenEnv)
	if err != nil {
		return err
	}
	if opts.all {
		fmt.Fprintln(c.ErrOrStderr(), "stopping all model instances")
	} else {
		fmt.Fprintln(c.ErrOrStderr(), "stopping the selected model instance")
	}
	data, err := client.Stop(c.Context(), request)
	if err != nil {
		return modelRequestError(err)
	}
	return writeModelResult(c, data)
}

func modelStopRequest(c *cobra.Command, opts modelStopOptions) (daemon.StopRequest, error) {
	id := strings.TrimSpace(opts.instanceID)
	if id != "" && opts.all {
		return daemon.StopRequest{}, fmt.Errorf("stop requires exactly one of --instance-id or --all")
	}
	if id == "" && !opts.all {
		return daemon.StopRequest{}, fmt.Errorf("stop requires --instance-id or --all")
	}
	// --all=false is not a target. It is valid only alongside an explicit ID.
	if c.Flags().Changed("all") && !opts.all && id == "" {
		return daemon.StopRequest{}, fmt.Errorf("stop requires --instance-id or --all")
	}
	return daemon.StopRequest{InstanceID: id, All: opts.all}, nil
}

func confirmModelStop(c *cobra.Command, all, yes bool) (bool, error) {
	if yes {
		return true, nil
	}
	if all {
		fmt.Fprintln(c.ErrOrStderr(), "stop all model instances? [y/N]")
	} else {
		fmt.Fprintln(c.ErrOrStderr(), "stop the selected model instance? [y/N]")
	}
	answer, err := bufio.NewReader(c.InOrStdin()).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("reading stop confirmation: %w", err)
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	if answer == "y" || answer == "yes" {
		return true, nil
	}
	fmt.Fprintln(c.ErrOrStderr(), "nothing was done")
	return false, nil
}

func modelRequestError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || os.IsTimeout(err) {
		return fmt.Errorf("daemon request outcome is uncertain: %w", err)
	}
	return err
}

func writeModelResult(c *cobra.Command, data []byte) error {
	if _, err := io.Copy(c.OutOrStdout(), bytes.NewReader(data)); err != nil {
		return fmt.Errorf("writing daemon result: %w", err)
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		if _, err := fmt.Fprintln(c.OutOrStdout()); err != nil {
			return fmt.Errorf("writing daemon result: %w", err)
		}
	}
	return nil
}

func runModelStatus(c *cobra.Command, opts modelStatusOptions) error {
	instanceID := strings.TrimSpace(opts.instanceID)
	if c.Flags().Changed("instance-id") && instanceID == "" {
		return fmt.Errorf("instance ID must not be blank")
	}
	client, err := modelClientForCommand(c, opts.apiTokenFile, opts.tokenEnv)
	if err != nil {
		return err
	}
	if instanceID == "" {
		fmt.Fprintln(c.ErrOrStderr(), "reading model instances")
	} else {
		fmt.Fprintln(c.ErrOrStderr(), "reading the selected model instance")
	}
	data, err := client.Status(c.Context(), instanceID)
	if err != nil {
		return modelRequestError(err)
	}
	return writeModelResult(c, data)
}

func runModelLs(c *cobra.Command, opts modelLsOptions) error {
	client, err := modelClientForCommand(c, opts.apiTokenFile, opts.tokenEnv)
	if err != nil {
		return err
	}
	fmt.Fprintln(c.ErrOrStderr(), "listing daemon model aliases")
	data, err := client.ListAliases(c.Context())
	if err != nil {
		return modelRequestError(err)
	}
	return writeModelResult(c, data)
}
