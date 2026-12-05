# Proposal

## Why

The work commands name the work list API's address only through `--url`, so
an operator working against the same orchestrator — or a script wrapping the
commands — must repeat the address on every call. The API's token already has
an environment counterpart, `SPINLOOP_API_TOKEN`, but that variable is not the
work list API's alone: it is also the daemon control API's and the gateway's
callers' token, so the work family has no environment pair of its own. Naming
the pair `SPINLOOP_WORK_API_URL` and `SPINLOOP_WORK_API_TOKEN` gives the work
list API — the orchestrator's own surface — its own environment, the way the
tool's other addresses do (`SPINLOOP_BASE_URL` for a provider's API,
`SPINLOOP_FLEET_PATH` for the fleet file), without renaming the token the
daemon and the gateway serve by.

## What Changes

- Every `spinloop work` subcommand (`add`, `list`/`ls`, `abort`, `retry`,
  `remove`, `logs`, `board`, `priority`) resolves the work list API's base
  address from `--url`, falling back to the `SPINLOOP_WORK_API_URL`
  environment variable, and presents the API's token from `--api-token`, else
  `--api-token-file`, else the `SPINLOOP_WORK_API_TOKEN` environment variable.
- `spinloop orchestrator` — the command that serves the work list API — takes
  its API token from the same three sources, so the run it serves and the
  commands that call it read the same pair.
- Where flag and environment both name the address, `--url` wins — the
  precedence the tool's other flag/env pairs use.
- Where neither names the address, the command fails before it calls the API,
  naming both `--url` and `SPINLOOP_WORK_API_URL`.
- The daemon control API and the gateway keep `SPINLOOP_API_TOKEN` untouched:
  it remains their token, and the work list API's token is no longer inherited
  from it. An orchestrator started with `SPINLOOP_API_TOKEN` set and nothing
  else stops serving a non-loopback address without a token, the refusal
  naming `SPINLOOP_WORK_API_TOKEN`.
- Help text and the docs pick up the pair.

No breaking change to the daemon or the gateway. For the work family the
switch is clean rather than a fallback chain: the work list API's token has one
environment variable, as its address has one.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `work-commands`: the requirement that every subcommand takes a `--url`
  flag, and its scenarios for naming the API's address, naming no address and
  the token's coming from the environment, change to carry the
  `SPINLOOP_WORK_API_URL` and `SPINLOOP_WORK_API_TOKEN` environment sources.

## Impact

- `internal/orchestrator` — the work list API's own `TokenEnvVar`
  (`SPINLOOP_WORK_API_TOKEN`), which its non-loopback refusal names.
- `cmd/spinloop/work.go`, `cmd/spinloop/work_board.go` — the address fallback
  and the token's environment source in the work family; the help text that
  words them.
- `cmd/spinloop/orchestrator.go`, `cmd/spinloop/serve_daemon.go` — the
  orchestrator command resolves the API token from the work API's variable;
  the token resolution the daemon's uses is generalised over the environment
  variable's name rather than duplicated.
- Tests in `cmd/spinloop` cover the fallback, the precedence, the failure
  wording, the orchestrator's new source, and that the daemon's token no
  longer feeds the work family.
- `docs/commands/work.md`, `docs/commands/orchestrator.md`,
  `docs/env-vars.md`, `docs/guides/work-items.md` document the pair.
- No change to the work list API's paths or answers, to the daemon control
  API, to the gateway, or to any command outside the work family and the
  orchestrator.