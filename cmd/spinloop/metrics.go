// `spinloop metrics`: what every engine in the target is doing with its
// hardware. The target is whatever names one — a cloud node on the plane, a
// fleet file, or the fleet file in the working directory — so a cloud node
// and a fleet holding it are read by the one command. The formats live beside
// the fleet's other views in fleet.go and metrics_render.go; this is the
// command.

package main

import (
	"os"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/fleet"
)

func metricsCmd() *cobra.Command {
	var (
		path         string
		nodeName     string
		format       string
		spinloopPath string
		watch        bool
		withCost     bool
		instanceID   string
		daemonOpts   daemonTargetOptions
	)
	c := &cobra.Command{
		Use:   "metrics",
		Short: "sample every engine's metrics",
		Long: `samples what each engine in the target is doing with its hardware: its
resource use, its token and request counters, and the release the node is
running. One block per node, queried concurrently.

The target is a cloud node on the control plane (--node), a fleet file
(--fleet or SPINLOOP_FLEET), or
the fleet.yaml in the working directory. A node that cannot be reached is
reported rather than omitted, and never fails the command.

--cost adds what a node has spent on its running session, priced from the
instance type it launched as. Only a cloud node can be priced — a
machine you already own has no hourly rate — so nodes that cannot be read
as they are without the flag, and a target with none succeeds showing no
cost at all.`,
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
			if err := validateMetricsFormat(format); err != nil {
				return err
			}
			direct := directDaemonRequested(c)
			var target observationFanOut
			if direct {
				directTarget, err := newDirectObservationTarget(c, daemonOpts)
				if err != nil {
					return err
				}
				target = directTarget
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
			call := fleet.MetricsCall
			if instanceID != "" {
				call = fleet.MetricsCallForInstance(instanceID)
				if withCost && !direct {
					call = fleet.PricedMetricsCallForInstance(instanceID)
				}
			} else if withCost && !direct {
				call = fleet.PricedMetricsCall
			}
			if watch {
				return runFleetMetricsWatch(target, format, call)
			}
			results := target.FanOut(c.Context(), call)
			return renderFleetMetrics(os.Stdout, results, format)
		},
	}
	fs := c.Flags()
	fs.StringVarP(&path, "fleet", "f", "", fleetFileUsage)
	fs.StringVarP(&nodeName, "node", "n", "", nodeFlagTargetUsage)
	fs.StringVar(&instanceID, "instance-id", "", "read one daemon engine instanceId (multiple instances otherwise require a selection)")
	registerDaemonTargetFlags(fs, &daemonOpts)
	registerSpinloopEnvFlag(fs, &spinloopPath)
	fs.StringVar(&format, "format", "gauge", "output format: gauge (default), bar, table or json")
	fs.BoolVarP(&watch, "watch", "w", false, "redraw every 60 seconds")
	fs.BoolVar(&withCost, "cost", false, "include what each priceable node has cost so far")
	c.ValidArgsFunction = noPositionals
	compRegister(c, "fleet", compFiles)
	compRegister(c, "node", compNodes)
	return c
}

// cmdMetrics runs the command through the tree — the seam the suite calls.
func cmdMetrics(args []string) error { return execCmd(metricsCmd(), args) }
