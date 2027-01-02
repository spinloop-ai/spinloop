// The gateway side of `spinloop logs`: `--node gateway` reads the fleet's
// gateway's own output — the deployed function's log group, the same source
// the dashboard's gateway card streams — with the same backlog, follow, limit
// and format discipline a node's engine log gets. The gateway is not a node,
// so nothing here fans out: one source, read as itself, and the lines carry
// no prefix the way a single node's do not.

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// gatewayNodeName is the `--node` value that reads the fleet's gateway: the
// reserved node name, which no fleet file can give a node, so it can only
// mean the gateway the fleet's gateway section names.
const gatewayNodeName = fleet.ReservedNodeName

// runGatewayLogs is the `--node gateway` path through spinloop logs. The fleet
// is resolved without a node name — the gateway is not a node, and the name
// never falls through to the control plane — and the file must name a gateway
// section, the only thing this name can read.
func runGatewayLogs(target fleetTarget, q fleet.LogQuery, follow bool, limit int, format string) error {
	cfg, err := resolveFleetTarget(context.Background(), fleetTarget{fleetPath: target.fleetPath})
	if err != nil {
		return err
	}
	if _, ok := cfg.GatewaySection(); !ok {
		return fmt.Errorf(
			"%s names no gateway section: `spinloop logs --node gateway` reads the gateway the fleet names, so the file needs a `gateway:` section with its url",
			cfg.Path)
	}
	if follow {
		return followGatewayLogs(q, limit, format)
	}
	return gatewayLogsOnce(context.Background(), q, limit, format, os.Stdout)
}

// gatewayLogsOnce prints the gateway's backlog: the most recent events of the
// deployed function's log group within the query's window, up to limit of
// them, oldest first — the tail the dashboard's gateway card shows.
func gatewayLogsOnce(ctx context.Context, q fleet.LogQuery, limit int, format string, w io.Writer) error {
	group, err := probeGatewayStack(ctx)
	if err != nil {
		return gatewayLogUnavailable(err)
	}
	res, err := fetchGatewayLogsFn(ctx, resolveRegion(""), group, limit, gatewayLogStart(q))
	if err != nil {
		return err
	}
	return writeGatewayLogs(w, res, format, true)
}

// followGatewayLogs prints the backlog, then whatever the gateway's log
// group appends: the same follow discipline the dashboard's gateway details
// use — a cursor that resumes from an overlap behind the newest event and
// suppresses what it has already printed.
func followGatewayLogs(q fleet.LogQuery, limit int, format string) error {
	return followUntilInterrupted(func(ctx context.Context) error {
		return followGatewayLogsLoop(ctx, q, limit, format, os.Stdout)
	})
}

// followGatewayLogsLoop is the polling itself, with the interrupt wiring left
// to its caller so it can be driven directly.
func followGatewayLogsLoop(ctx context.Context, q fleet.LogQuery, limit int, format string, w io.Writer) error {
	group, err := probeGatewayStack(ctx)
	if err != nil {
		return gatewayLogUnavailable(err)
	}
	cursor := cloud.NewFollowCursor(cloud.FollowOverlap)
	start := gatewayLogStart(q)
	for first := true; ; first = false {
		// The first pass is the backlog the operator asked for; later passes
		// take the tail the cursor's overlap points at, capped at the same
		// bound the dashboard's follow uses, so a chatty gateway cannot page
		// an unbounded window.
		tail := limit
		if !first {
			tail = cloud.GatewayLogTail
			start = cursor.Start()
		}
		res, err := fetchGatewayLogsFn(ctx, resolveRegion(""), group, tail, start)
		if err != nil {
			// A cancelled context is the user stopping the follow, not a
			// failed read.
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		result := gatewayNodeResult(cloud.LogResult{Events: cursor.Advance(res.Events)})
		if format == "json" {
			if err := writeFleetLogsJSON(w, []fleet.NodeResult{result}); err != nil {
				return err
			}
		} else {
			// Only the first pass reports the quiet state; afterwards silence
			// is the normal state and repeating it every few seconds is noise.
			writeFleetLogsText(w, quietened([]fleet.NodeResult{result}, first), false)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(fleetLogsInterval):
		}
	}
}

// gatewayLogStart turns the query's --since into the window's start: a window
// that cannot be named bounds the read from the beginning of the log instead.
func gatewayLogStart(q fleet.LogQuery) time.Time {
	if q.Since <= 0 {
		return time.Time{}
	}
	return time.Now().Add(-q.Since)
}

// gatewayNodeResult folds one read's events into the shape the logs command's
// output already speaks: a single source under the gateway's name, its events
// as the lines of its content.
func gatewayNodeResult(res cloud.LogResult) fleet.NodeResult {
	var b strings.Builder
	for _, e := range res.Events {
		b.WriteString(e.Message)
		b.WriteByte('\n')
	}
	return fleet.NodeResult{
		Name:    gatewayNodeName,
		Outcome: fleet.OutcomeOK,
		Logs:    daemon.LogsResponse{Content: b.String()},
	}
}

// writeGatewayLogs prints one read in the command's format: the lines
// themselves for text, one entry of the machine-readable shape for json. The
// note is the first pass's only — a read that found nothing says so, and a
// follow's quiet passes say nothing.
func writeGatewayLogs(w io.Writer, res cloud.LogResult, format string, first bool) error {
	result := gatewayNodeResult(res)
	if format == "json" {
		return writeFleetLogsJSON(w, []fleet.NodeResult{result})
	}
	writeFleetLogsText(w, quietened([]fleet.NodeResult{result}, first), false)
	return nil
}

// gatewayLogUnavailable words the stack probe's failure. The gateway's log is
// the deployed function's, so a gateway that is not cloud-deployed — the
// ordinary foreground case — has no log to stream, and the read says so
// rather than reporting the probe's own words for a missing stack. Any other
// probe failure is the read's failure, passed through as it came.
func gatewayLogUnavailable(err error) error {
	if !strings.Contains(err.Error(), "is not deployed") {
		return err
	}
	return fmt.Errorf(
		"the gateway's logs are only streamable for a cloud-deployed gateway: %w — `spinloop gateway deploy` deploys one",
		err)
}

// gatewayLogsCmd builds `spinloop gateway logs`: a signpost, not a reader.
// The gateway's logs are read by `spinloop logs --node gateway`, and this
// subcommand exists so that whoever looks here is pointed there — with the
// fleet file in play, so the command it names can be run verbatim. It does no
// I/O: the pointer is built from the flag alone, and the command fails with
// it, the way a moved spelling fails naming its replacement.
func gatewayLogsCmd() *cobra.Command {
	var fleetPath string
	c := &cobra.Command{
		Use:   "logs",
		Short: "point at where the gateway's logs are read",
		Long: `the gateway's logs are not read here: spinloop logs --node gateway
reads the fleet's gateway's own output — the deployed gateway function's
log group, the same log the dashboard's gateway card streams. This
subcommand fails naming that command, with the fleet file in play so it
can be run verbatim.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return gatewayLogsSignpost(resolvedGatewayFleetFile())
		},
	}
	c.Flags().StringVarP(&fleetPath, "fleet", "f", "", fleetFileUsage)
	compRegister(c, "fleet", compFiles)
	return c
}

// gatewayLogsSignpost words the pointer: the command that reads the
// gateway's logs, and the fleet file in play — the given --fleet value, or
// SPINLOOP_FLEET where the flag was absent, or the working directory's
// default when neither is given.
func gatewayLogsSignpost(fleetPath string) error {
	inPlay := fleetPath
	if inPlay == "" {
		inPlay = "./" + fleet.DefaultFile
	}
	return fmt.Errorf(
		"the gateway's logs are read by spinloop logs, not a gateway subcommand: run spinloop logs --node gateway --fleet %s",
		inPlay)
}
