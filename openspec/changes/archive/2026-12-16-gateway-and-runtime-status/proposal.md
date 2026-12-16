# Proposal

## Why

Two commands that answer "what is deployed, and is it healthy?" carry
different names and only one of them exists for each half of the runtime
back end. `spinloop gateway show` reads the deployed gateway, but the harness
deployed onto Bedrock AgentCore has no equivalent: the operator is told to
run `agentcore status --json` and read a tree of JSON by hand. Naming both
verbs `status`, and giving the runtime one, makes the pair of deployment
facts a pair of commands.

## What Changes

- **BREAKING** `spinloop gateway show` is renamed to `spinloop gateway status`.
  Same output, same flags (`--region`, `--fleet`, `--api-token`, `-v/--verbose`),
  same fallback to the fleet file's gateway section. No `show` alias is kept.
- New `spinloop runtime status`: reads the deployed AgentCore harness the way
  `runtime deploy` resolves it (flags, then `factory.yaml`) and prints the
  live deployment — the project, target, region, harness state and ARN —
  alongside the model and gateway endpoint the harness carries. `-v/--verbose`
  adds the harness's own limits and memory setting, its credential provider,
  and every other resource the project deploys with its state.
- `spinloop runtime init`'s getting-started step that says "check the
  deployment" now points at `spinloop runtime status` rather than the raw
  `agentcore status --json`.

## Capabilities

### New Capabilities

_None._

### Modified Capabilities

- `lambda-gateway-hosting`: the "Showing the deployed gateway" requirement,
  its `--verbose` requirement, its version requirement and its scenarios now
  name `spinloop gateway status`; no other behaviour changes.
- `fleet-gateway`: "Showing a non-deployed gateway" (the fleet-file fallback
  path) names `spinloop gateway status`.
- `runtime-deploy`: the group's subcommand list gains `status`; new
  requirements for what `runtime status` resolves, prints, adds under
  `--verbose`, and how it degrades when the AgentCore CLI cannot be read; the
  `init` instructions requirement now names `spinloop runtime status`.

## Impact

- `cmd/spinloop/gateway_hosting.go` — the command builder, its body and the
  fleet-file fallback are renamed; `cmd/spinloop/gateway.go` registers it.
- `cmd/spinloop/runtime_status.go` (new) — the command and its rendering;
  `cmd/spinloop/runtime.go` registers it and its init instructions change.
- `internal/runtime` — parses the `agentcore status --json` document into a
  report (the existing `FindHarnessARN` becomes a case of that read).
- Tests: `cmd/spinloop/gateway_show_test.go` renamed and retargeted, plus new
  `cmd/spinloop/runtime_status_test.go` and `internal/runtime` cases.
- Docs: `docs/commands/gateway.md`, `docs/guides/gateway.md`,
  `docs/commands/runtime.md`, and comments in `internal/cloud` and the fleet
  dashboard that name `gateway show`.
- No fleet file, Spinloop file, gateway HTTP surface or AWS resource changes;
  nothing is renamed outside the CLI's own verbs.
