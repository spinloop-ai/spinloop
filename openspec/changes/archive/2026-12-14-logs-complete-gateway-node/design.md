# Design

## Approach

Completion for a `--node` value runs through `compNodeNames` in
`cmd/spinloop/complete.go`: it resolves the fleet file in force (a
`--fleet`/`-f` value on the line, else `SPINLOOP_FLEET`, else `./fleet.yaml`)
and offers its node names, then the resolved plane's nodes. `logs` is the
one command where the reserved name `gateway` reads something
(`fleet.ReservedNodeName`, intercepted in `runLogs` before target
resolution), so only its `--node` slot should offer it.

Split the shared body so the gateway name is an option of the slot, not a
branch on command identity scattered through it:

- `compNodeNames(args)` keeps its current signature and behaviour — fleet
  names, then plane names — and delegates to a core that takes
  `withGateway bool`.
- The core loads the fleet config once (as it does today); when
  `withGateway` is set and the loaded config has a `Gateway` section, the
  reserved name is added after the fleet's node names and before the
  plane's. A fleet that fails to load yields no gateway name, like its node
  names — completion never grows a candidate from a file it cannot read.
- A `compLogNodes` wrapper (the flag-completion signature, appending the
  parsed `--fleet` value the way `compNodes` does) calls the core with
  `withGateway` on, and `logs.go` registers it for `--node` instead of
  `compNodes`. Registering under the long name covers `-n` too.

## Decisions

- Offer the name whenever the fleet file declares a `gateway` section, not
  only when that gateway is cloud-deployed: completion must stay fast and
  offline-ish, probing CloudWatch to decide a candidate contradicts that,
  and the read itself already explains an undeployed gateway's absence.
- Order: fleet node names, then `gateway`, then plane nodes — the name
  belongs to the fleet file, and the file leads because `logs --node`
  acting on a fleet acts on it first.
- Other `--node` surfaces (fleet start/stop/drive, `status`, `metrics`,
  `dashboard`, the launch slot) keep `compNodes` unchanged: they reject the
  reserved name, so offering it there would complete a guaranteed failure.
- `logs`' positional node slot stays as it is (`noPositionals`) — the
  request is about node-name completion, which lives on the flag.

## Verification

Completion tests in `cmd/spinloop`: drive `__complete` through the real
tree (the `complete(t, …)` seam) beside a temp `fleet.yaml` with and
without a `gateway` section, asserting the three spec scenarios —
`logs --node` offers it with a section, not without; `fleet status --node`
never offers it; the directive stays `:4` (no file paths). Existing
completion and gateway-log suites must stay green.
