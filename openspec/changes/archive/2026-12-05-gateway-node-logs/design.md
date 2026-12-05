# Design

## Context

See proposal.md — Why. The pieces this change leans on all exist:

- The dashboard's gateway card already streams the deployed gateway's log
  group: `probeGatewayStack` (dashboard_gateway.go) finds the function's log
  group via the same stack probe `gateway show` uses, and
  `cloud.FetchGatewayLogs` reads the group with the caller's AWS credentials;
  the follow discipline is `cloud.FollowCursor` (overlap window, seen-event
  suppression).
- `spinloop logs` resolves its target through `resolveFleetTarget` and narrows
  with `cfg.Only(name)` (target.go, fleet_logs.go), then fans out or follows.
- The CLI's precedent for "that spelling lives elsewhere" is an error naming
  the replacement (`movedSubcommands` in commands.go; `spinloop cloud logs`
  → `spinloop logs --node <name>` in remote-logs).
- Fleet files are validated in `Config.validate()` (internal/fleet/config.go),
  reached by both `Load` and `ForCloudNode`.

## Goals / Non-Goals

**Goals:**

- `gateway` becomes unambiguous: reserved as a node name, meaningful as the
  `--node` value that reads the fleet's gateway logs.
- One implementation of "read the gateway's log", shared by the CLI path and
  consistent with what the dashboard already shows.
- The signpost is copy-pasteable: it names the exact command, with the fleet
  file in play.

**Non-Goals:**

- No change to how the dashboard reads or draws the gateway log.
- No log source for a *foreground* gateway (its output goes to its own
  terminal; the command says so and stops).
- No new flags on `spinloop logs`; `--source`/`--instance` keep their
  "ignored where they cannot narrow" behaviour.
- No plane-side reservation of the name for cloud deploys (`cloud deploy
  --node gateway` is untouched); the fleet-file reservation plus the logs
  intercept make the name unambiguous where it matters.

## Decisions

### 1. The reserved name lives in `internal/fleet`, checked in `validate()`

Export `fleet.ReservedNodeName = "gateway"` and refuse it in
`Config.validate()`, next to the empty/duplicate name checks, so every path
that parses or assembles a fleet (`Load`, `ForCloudNode`) gets it. Error
wording names the reservation and the fix, per cli-ux ("an error names what
to do about it").

Alternative — reject only at the `--node gateway` intercept: leaves files able
to carry a node that the logs command can never address. Rejected.

### 2. The intercept sits in `runLogs`, before target resolution

`runLogs` learns `only == fleet.ReservedNodeName` and takes a different path:

- Resolve the fleet *without* a node name — `resolveFleetTarget(ctx,
  fleetTarget{fleetPath: target.fleetPath})` — so `--node gateway` never
  reaches `cfg.Only` or the plane. With no `--fleet`, this resolves the
  working directory's `fleet.yaml` through the ordinary path; a missing file
  fails with the existing "no fleet at fleet.yaml…" message, which already
  names the file. The plane is never consulted: `gateway` names the fleet's
  gateway section, never a cloud node.
- Require `cfg.GatewaySection()`; a file without one fails naming the missing
  section.
- Hand off to the gateway log reader.

The `--node`/positional agreement check stays as it is; `spinloop logs
gateway` (positional) takes the same path as `--node gateway`.

Alternative — special-case inside `resolveFleetTarget`/`Only`: the gateway is
not a node, and making the node-resolution machinery carry a non-node name
would bend every other caller's contract. Rejected.

### 3. The gateway log reader reuses the dashboard's seams

New `cmd/spinloop/gateway_logs.go`:

- **Probe**: the existing `probeGatewayStack` seam (same package) finds the
  log group. A probe failure — the stack is not deployed, which is the
  ordinary answer for a foreground gateway — fails with
  "the gateway's logs are only streamable for a cloud-deployed gateway" plus
  the probe's reason, mirroring the dashboard's note.
- **One-shot**: `cloud.FetchGatewayLogs(ctx, region, group, limit, start)`
  with `start = now − --since` (the default 1h window, like cloud nodes).
  Text output prints the events' messages, one per line, unlabelled (a single
  source reads like its own log — the existing attribution rule). JSON output
  reuses `fleetLogJSON` with `node: "gateway"`, `outcome: "ok"`, so scripts
  parsing `spinloop logs --format json` see one more shape they already
  handle.
- **Follow**: `followUntilInterrupted` + `cloud.NewFollowCursor(cloud.FollowOverlap)`,
  polling at `fleetLogsInterval` — the same discipline the dashboard's
  gateway details use, so a followed gateway behaves like a followed node.
- `--source` and `--instance` are ignored for the gateway, the existing rule
  for a log that cannot be narrowed; `--since` is the one narrowing that
  means something here (the window's start).
- Region: `resolveRegion("")`, as the dashboard probe does.

All lines are printed, Lambda lifecycle lines included: the dashboard hides
them by default because its pane is small and it offers an `e` toggle; the
CLI's log is the raw source, and dropping lines there with no way to see them
would lose data. `--limit` and `--since` bound the noise.

### 4. `spinloop gateway logs` is a signpost subcommand that fails

A real subcommand on `gateway` (visible in its help, so the signpost is
discoverable) with its own `--fleet` flag, which fails naming
`spinloop logs --node gateway` and the fleet file in play — the `--fleet`
value given, else the working directory's `fleet.yaml`. This matches the
`movedSubcommands` precedent: "run X instead" is an error, so scripts never
mistake it for data. No fleet file is read and no I/O happens: the hint is
built from the flag alone.

Alternative — print the hint on stdout and exit 0: kinder, but inconsistent
with every other "that lives elsewhere" surface in the CLI, and a zero exit
with no data invites silent misuse in scripts. Rejected.

## Risks / Trade-offs

- **BREAKING for files with a node named `gateway`** → the error names the
  reservation and the fix (rename the node); such a node could never have been
  usefully named before either, since `gateway` is the fleet's front door.
- **Lambda lifecycle lines dominate a followed gateway's log** → the raw log
  is the point; `--since`/`--limit` bound the backlog, and the dashboard
  remains the filtered view.
- **A fleet file naming a gateway whose stack was never deployed gets a probe
  failure, not a friendly "no gateway here"** → the failure carries the
  probe's reason and the streaming-limit line, the same facts the dashboard
  shows; accepted as consistent with `gateway show`'s behaviour.
