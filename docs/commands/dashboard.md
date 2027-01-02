# spinloop dashboard

The live, interactive view of what you are running: a tile per node, repainted
on an interval, with the keys to drive the one you have selected.

```sh
spinloop dashboard                       # the fleet.yaml in this directory
spinloop dashboard --fleet ./cluster.yaml
spinloop dashboard --node prod            # one cloud node, as a board of one
```

Each tile draws what the gauge format of
[`spinloop metrics`](metrics.md) prints for that node — its state,
what it serves, the resource gauges, the token counters — so the board and the
metrics view cannot word the same reading differently.

## Keys

| key | what it does |
| --- | --- |
| `↑ ↓ ← →` | move the selection |
| `enter` | open the selected tile's detail view |
| `s` | start the selected node's engine |
| `k` | keep a cloud node for a duration you type (asks how long, pre-filled `4h`) |
| `a` | abandon a start still in flight — the wait ends, the node is free; a wake the cloud is already carrying goes on |
| `x` | stop the selected node, after a confirmation |
| `r` | force a refresh |
| `q` / `ctrl-c` | leave |

`s`, `k`, `a` and `x` apply to nodes only. The gateway card — when the fleet
file names one — offers none of them: the card is read-only.

`k` shows only for a node that can be kept — a cloud node — and a kept
node carries its deadline beside the last-active line on both the tile
and the detail view, whatever the engine's state.

In the detail view the engine's log wraps long lines to the pane's width by
default, so none of a line is cut; `w` turns that off and back on, and the
title bar names the state beside the log's follow state.

## The gateway card

A fleet file that names a gateway carries a card for it, drawn first: the address, the gateway's reachability — polled from the gateway's
own `/health` — and the node count, read from the gateway's `/v1/fleet`
endpoint, on the same cadence as the control plane calls behind the node
cards (60 seconds). The card is read-only — there is no
engine to start, stop or keep — but the arrow keys, the format key, refresh
and quit work for it like any other tile, and `enter` opens its own detail
view.

The gateway's detail view shows the same facts, and streams the gateway's log
when it is deployed on the cloud plane — the same log group the deployed
function writes, read through the control plane. New lines appear on the
detail view's own tick; `f` pauses and resumes the follow, `w` turns wrapping
off and back on, and `e` shows or hides the lambda lifecycle lines — the
START/END/REPORT lines the runtime writes for every invocation, and the
INIT_START, INIT_RUNTIME_DONE, INIT_REPORT, RESTORE_START,
RESTORE_RUNTIME_DONE and RESTORE_REPORT lines it writes when an execution
environment initialises or restores — which are hidden by default: the pane
is meant for the gateway's own output, and the footer names the toggle and
its state. The pane trims to what the frame can
show, the same bound the node detail view applies, and wraps long lines the
same way — tabs in a line expand to the columns the terminal draws them in.
A gateway running in the foreground has no log group to stream: the view says
log streaming is only available for cloud-deployed gateways, and leaves the
address and reachability on screen. The same log is readable from the CLI:
[`spinloop logs --node gateway`](logs.md) tails it, and follows it, outside
the board.

## Which target

The four ways every command that acts on a fleet takes one — `--node <name>`,
`--fleet <path>`, `SPINLOOP_FLEET`, or the working directory's `fleet.yaml`.
Beside a fleet, `--node` narrows the board to that node alone; a name a
*discovered* fleet lacks opens a cloud node as a board of one panel, which
needs no
fleet file at all.

A problem with the target itself — a missing or unparseable fleet file, a
cloud node that the plane does not hold — fails before the view opens.
A problem
with any *node* does not: an unreachable node is a tile showing why, and a
node whose token reference cannot be resolved holds its reason for the life of
the view. A gateway whose token reference cannot be resolved is the same —
the card shows the reason and the board still opens.

The board needs a terminal. To stream the same readings into a pipe, use
`spinloop metrics --watch`.

## See also

- [`spinloop status`](status.md) — the same facts as one table, scriptable
- [`spinloop metrics`](metrics.md) — the same readings as text
- [`spinloop fleet`](fleet.md) — the fleet file, and driving nodes from the CLI
