// `spinloop dashboard`: the interactive board over whatever the target names —
// a fleet, or a single cloud node on the control plane, which opens as a
// board of one.
// The model and the renderers live in dashboard_model.go and
// dashboard_render.go, and the program in fleet_dashboard.go; this is the
// command.

package main

import (
	"github.com/spf13/cobra"
)

func dashboardCmd() *cobra.Command {
	var path, nodeName, spinloopPath string
	c := &cobra.Command{
		Use:   "dashboard",
		Short: "watch the engines in an interactive tiled view",
		Long: `An interactive live view of the target: a tile per node, each drawing
what the gauge format of fleet metrics prints — state, what it serves, the
resource gauges, the token counters — repainted on an interval. A single
single cloud node on the plane (--node) opens as a board of one.

The view is read-only apart from four keys: s starts the selected node, k
keeps a cloud node for a duration you type — it asks how long,
pre-filled with 4h, and reports the deadline the control plane set when the
keep is done — a abandons a start still in flight on it (the wait ends, the
node is free again — a wake the cloud is carrying goes on), x stops it after
a confirmation. The arrow keys move the selection, r forces a refresh, q or
Ctrl+C leaves. The keep key shows only for a node that can be kept — a cloud
cloud node — and a kept node's tile and detail view carry its
deadline beside the last-active line, whatever the engine's state.

A fleet file that names a gateway also carries a card for it, drawn first:
the address and the gateway's reachability, polled from its own
health endpoint. The card offers no actions — there is no engine to start,
stop or keep — but the arrow keys, the format key, refresh and quit work
for it like any other tile, and Enter opens its own details screen: the same
address and status, and, for a cloud-deployed gateway, the function's own
log group streamed as it is written — paused with f, wrapped or cut with w,
and the lambda START/END/REPORT lifecycle lines hidden by default and
shown or hidden again with e.
A foreground gateway has no log to stream; the details screen says so.

A node that cannot be reached is still a tile, showing why, and a node whose
token reference is unresolvable holds its reason for the life of the view. A
gateway whose token reference is unresolvable does the same: the card shows
the reason and the board still opens.
The board needs a terminal; to stream the metrics into a pipe, use fleet
metrics --watch instead.`,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			if err := applyReadSpinloopEnv(spinloopPath); err != nil {
				return err
			}
			return runFleetDashboard(fleetTarget{nodeName: nodeName, fleetPath: resolvedFleetFile()})
		},
	}
	fs := c.Flags()
	fs.StringVarP(&path, "fleet", "f", "", fleetFileUsage)
	fs.StringVarP(&nodeName, "node", "n", "", nodeFlagTargetUsage)
	registerSpinloopEnvFlag(fs, &spinloopPath)
	c.ValidArgsFunction = noPositionals
	compRegister(c, "fleet", compFiles)
	compRegister(c, "node", compNodes)
	return c
}

// cmdDashboard runs the command through the tree — the seam the suite calls.
func cmdDashboard(args []string) error { return execCmd(dashboardCmd(), args) }
