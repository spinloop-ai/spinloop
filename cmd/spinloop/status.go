// `spinloop status`: what every engine in the target is doing, one row each.
// The target is whatever names one — a cloud node on the control plane,
// a fleet file, or the fleet file in the working directory — so a cloud node
// and a fleet holding that same node read identically. The rendering
// the fleet's other views in fleet.go; this is the command.

package main

import (
	"os"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/fleet"
)

func statusCmd() *cobra.Command {
	var path, nodeName, spinloopPath, instanceID string
	var daemonOpts daemonTargetOptions
	c := &cobra.Command{
		Use:   "status",
		Short: "report every engine's state",
		Long: `reports what each engine in the target is doing: its state, what it
serves, how long since it last did work, and the spinloop version of the
daemon running it. One row per node, queried concurrently, so the command
takes as long as the slowest node rather than all of them added up.

The target is a cloud node on the control plane (--node), a fleet file
(--fleet or SPINLOOP_FLEET), or
the fleet.yaml in the working directory. A node that cannot be reached is a
row saying so, not a failure: one unreachable machine never blanks the rest.

A cloud node's endpoint address is spinloop cloud env, and its retention
deadline spinloop fleet metrics — neither is a column here, because neither
applies to every node.`,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			if err := validateDirectDaemonTarget(c, nodeName, args); err != nil {
				return err
			}
			if err := validateDirectInstanceID(c, instanceID); err != nil {
				return err
			}
			var target observationFanOut
			if directDaemonRequested(c) {
				direct, err := newDirectObservationTarget(c, daemonOpts)
				if err != nil {
					return err
				}
				target = direct
			} else {
				if err := applyReadSpinloopEnv(spinloopPath); err != nil {
					return err
				}
				cfg, err := resolveFleetTarget(c.Context(), fleetTarget{nodeName: nodeName, fleetPath: resolvedFleetFile()})
				if err != nil {
					return err
				}
				target = narrowedTarget(cfg, nodeName)
			}
			call := fleet.StatusCall
			if instanceID != "" {
				call = fleet.StatusCallForInstance(instanceID)
			}
			results := target.FanOut(c.Context(), call)
			renderFleetStatus(os.Stdout, results)
			return nil
		},
	}
	fs := c.Flags()
	fs.StringVarP(&path, "fleet", "f", "", fleetFileUsage)
	fs.StringVarP(&nodeName, "node", "n", "", nodeFlagTargetUsage)
	fs.StringVar(&instanceID, "instance-id", "", "read one daemon engine instanceId (multiple instances otherwise require a selection)")
	registerDaemonTargetFlags(fs, &daemonOpts)
	registerSpinloopEnvFlag(fs, &spinloopPath)
	c.ValidArgsFunction = noPositionals
	compRegister(c, "fleet", compFiles)
	compRegister(c, "node", compNodes)
	return c
}

// cmdStatus runs the command through the tree — the seam the suite calls.
func cmdStatus(args []string) error { return execCmd(statusCmd(), args) }
