# Proposal

## Why

`spinloop logs --node gateway` reads the fleet's gateway logs, but tab
completion on `logs --node` never offers `gateway`: the operator has to know
the reserved name already and type it, while every ordinary node completes
from the fleet file. The one name the command accepts that its own fleet
declares is the one name that does not complete.

## What Changes

- `spinloop logs --node <TAB>` (and `-n`) additionally offers the reserved
  name `gateway` when the fleet file in force names a `gateway` section,
  among the fleet's own node names and before the resolved plane's nodes.
- No other surface changes: `gateway` is offered nowhere else, because
  `logs` is the only command that reads it — offering it on `fleet status`
  or a launch would complete a name those commands can only reject.
- No new commands, flags, or output.

## Capabilities

### New Capabilities

_None._

### Modified Capabilities

- `shell-completion`: the `--node` value completion for `spinloop logs`
  includes the reserved name `gateway` when the fleet file in force names a
  `gateway` section; other commands' `--node` completion is unchanged.

## Impact

- `cmd/spinloop/complete.go` — the shared `--node` completion gains a
  logs-only variant that reads the resolved fleet's gateway section.
- `cmd/spinloop/logs.go` — registers that variant for its `--node`.
- Tests in `cmd/spinloop` (completion suite); the `fleet-client` spec's
  `--node gateway` read requirements are untouched.
