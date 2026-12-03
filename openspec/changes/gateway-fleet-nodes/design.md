# Design

## Context

See proposal.md — Why. The two surfaces this change touches:

- `spinloop gateway show` (`cmd/spinloop/gateway_hosting.go`): reads the
  gateway stack live (`stackInfoFn` → the Function URL, the stack state, the
  region) and, with `--verbose`, the function's own config (`functionInfoFn`).
  It currently never reads the fleet — no `--fleet` flag, no fleet file — and
  prints no account of the fleet behind the gateway.
- The dashboard's gateway card (`cmd/spinloop/dashboard_gateway.go`): built
  from the resolved fleet file at board open (`gatewayCardFor`), drawn first
  ahead of the node panels, polled from the gateway's `/health` on the board's
  own tick, and shown with an address and a reachability line. The health poll
  is the card's only gateway API call.

The gateway already answers `GET /v1/fleet` with its topology — the fleet's
nodes in file order, each with its kind, tags, state and detail — and
`internal/gateway` already carries the `Topology` type the orchestrator
reads through the same endpoint. `internal/orchestrator` is the pattern to
mirror: an authenticated GET, a bounded body, a decode, an error naming the
gateway.

## Goals / Non-Goals

**Goals:**

- `gateway show` prints the configured node names from the gateway's
  `/v1/fleet`, alongside the URL, stack state and region.
- The dashboard gateway card reports the node count from the same endpoint,
  on the card and in the details screen.
- The card's gateway API calls refresh at the cloud-node cadence (60s), the
  same as the control plane calls behind the node cards.

**Non-Goals:**

- No `--fleet` flag on `gateway show`: the node list comes from the gateway,
  not from a file the command reads — the gateway is the fleet's own source of
  truth, and the file it serves is baked into the function.
- No change to the cloud-node cadence or the local cadence: 60s and 5s stay.
- No change to the health poll's client timeout or the `/health` endpoint.
- No new dependency: the probe is a plain authenticated GET against an
  endpoint the gateway already serves.

## Decisions

**The show command probes the deployed gateway at `/v1/fleet`.** The node
list is a property of the gateway the operator is checking, so the probe
addresses the Function URL the stack already reports — the same address
`gateway show` prints. The topology's `Nodes` are in the fleet's file order,
so the node list is those names joined with `, ` — no reordering, no filtering.
Alternatives: reading the fleet file (rejected — `show` is a cloud command
that reads no file, and the file baked into the function is not the one the
operator's checkout holds); reading the function's environment (rejected —
the function's env carries the token and the plane's URLs, not the fleet).

**The token is resolved exactly as the deploy resolves it.** The deployed
function holds `SPINLOOP_API_TOKEN`; the show command presents it the same
way the deploy does — `--api-token` flag, else the `SPINLOOP_API_TOKEN`
environment variable. A token that resolves nothing does not fail the
command: the deploy facts print, the version and node list probes are
omitted, and the reason is noted to stderr — the show command is read-only,
and the facts stand without the probes. The fleet-file path presents the
token the file's gateway section names (`tokenEnv`), the way the dashboard
resolves it. Alternative: refusing on a missing token, like the deploy does
(rejected — the facts are still useful, and the deploy's refusal exists to
protect an ungated deploy, not a read).

**The probe fails the command naming the gateway — in the deployed path.**
A stack that is not deployed falls back to the fleet file; a gateway that
deploys but answers nothing at `/v1/fleet` — unreachable, non-200, an
undecodable body — fails naming the gateway and the reason, the same shape
the orchestrator's topology read uses. The URL, stack state and region print
before the probe, so a failure still shows the deploy facts, matching the
verbose-function-read precedent. The node list never prints silently as
empty: an unreachable gateway is a failure, not a zero-node fleet.

**The fleet-file path is best-effort.** When no gateway stack is deployed
(or no AWS credentials resolve), the fleet file's gateway section is read
instead — the address it names, and the version and node names that gateway
reports, with no AWS. The path probes the same `/v1/fleet` endpoint with the
token the section names, best-effort like the version line: an unanswering
gateway omits the node list with the reason noted to stderr, leaving the
address printed and the command exiting successfully. Alternative: failing
the fallback on a probe failure (rejected — the fallback's design is the
address plus the version, both best-effort, with no AWS at all).

**The card's topology read is one combined round with the health poll.** The
card has exactly one gateway API round per refresh — `/health` and `/v1/fleet`
together — because the two facts are the same card's two lines and the two
endpoints answer in the same burst. The round is never started over one still
in flight, and the card shows the reachability and the count from one
message. Alternative: a separate topology round (rejected — two rounds, two
busy flags, and a second `/v1/fleet` per tick where the board tick is 5s and
the cadence is 60s).

**The cadence is `dashboardCloudRefreshInterval` (60s).** The card is
refreshed at the same interval as the control plane calls behind the node
cards — the cloud-node cadence, not the board's own tick. The card carries a
per-card next-read deadline spent at round start, mirroring the nodes'
`nextReadAt` pattern: the board tick still drives the local and cloud groups
and the tick chain, and the card starts only when due. The health fetch keeps
its 5s client timeout; the topology fetch carries its own 30s bound (the
orchestrator's topology-read budget) so a wedged gateway cannot hold the
board.

**The count is the topology's node count, never a file count.** `len(topology.Nodes)`
names the fleet the gateway serves — every configured node, including one the
board is narrowed to — so the card reports the fleet the gateway fronts, not
the slice of it this board is showing. The count line is drawn on the tile
(`nodes: 5`) and in the details screen's status section (`nodes:   5`), before
the first poll lands and while the probe is in flight the line reads
`waiting for first refresh…` in place of the count, matching the reachability
line's treatment.

**The tile and the details screen stay consistent.** The count is a third
content line on the card — name, address, reachability, count — and a third
status line in the details screen, so the two always carry the same facts, the
same way the address and reachability are shared between them.

## Risks / Trade-offs

- [The `/v1/fleet` probe does a fan-out on the gateway's side, per call] →
  the gateway caches its reading for 2s and the card refreshes every 60s, so
  the fleet sees at most one cold fan-out per interval; the topology read is
  bounded (30s) so a wedged gateway cannot hold the board.
- [The node list could be empty when the gateway is deployed but the fleet
  has no nodes] → the topology's `Nodes` is the fleet's own list; an empty
  list prints as an empty `nodes:` line, not as an error — a gateway serving
  a nodeless fleet is a healthy, if unusual, state. (The show command's
  zero-node fleet is printed, not failed.)
- [A narrowed board (`--node`) shows the whole fleet's count] → deliberate:
  the count is the gateway's account of the fleet it serves, not of the
  narrowed view; the show command lists the same whole fleet.

## Migration Plan

No migration. The change is additive to two read surfaces; the deploy's
function configuration is untouched, and the gateway's own surface is
untouched.

## Open Questions

None — the token source, the probe target, the cadence and the display
placement are all settled above.
