# Proposal

## Why

The orchestrator can dispatch work items to opencode and Pi today, but not to a
harness built on the Strands agent harness (strandsagents.com) — the
batteries-included agent framework from AWS, whose harness can run locally or
on AWS Bedrock AgentCore as a managed agent. Operators who want the
orchestrator to drive a Strands agent (with skills, context and a tuned
prompt) have no path today.

## What Changes

- A new registered harness, `strands`, a custom/wrapper harness built on the
  Strands harness: spinloop generates a TypeScript agent file (the wrapper)
  that builds a Strands harness agent from the selection — model and the
  plumbing the selection carries — and the orchestrator can feed a prompt to
  it. Registered alongside opencode, Pi and lucinate; selectable by the same
  runtime precedence; launched as a one-shot agent by the orchestrator.
- A new `agentcore` dispatch backend for the orchestrator, alongside `bare`
  and `docker`: an admitted item is invoked on a deployed Bedrock AgentCore
  harness (via the AgentCore CLI) instead of running a local process.
- A new standalone deploy command, `spinloop runtime deploy`, that deploys
  the strands harness onto an **existing** AgentCore project in an AWS
  account — the operator creates the project with the AgentCore CLI first;
  spinloop drives `agentcore add harness` (which writes `harness.yaml` +
  `system-prompt.md` and registers the harness in `agentcore.json`) and then
  `agentcore deploy`. The deployed harness carries the fleet's gateway as its
  model endpoint — the `lite_llm` provider pointed at the gateway the fleet
  file's `gateway` section names, the gateway's token piped to the CLI on
  stdin — so a cloud-hosted gateway serves the model the harness asks for.
  This is deliberately NOT folded into `spinloop cloud bootstrap`, which is
  scoped to the GPU control plane.

## Capabilities

### New Capabilities
- `strands-harness`: the strands wrapper harness — its generated agent file,
  one-shot form, and registered status as a harness.
- `runtime-deploy`: the standalone `spinloop runtime deploy` command —
  deploying the strands harness into an existing AgentCore project as a
  managed harness.

### Modified Capabilities
- `harness-management`: strands is a registered harness (purpose line and the
  supported-harness set change).
- `agent-dispatch`: `agentcore` is a dispatch backend (the backend set, the
  backend contract and the harness.yaml fields change).

## Impact

- New registered harness in `internal/harness` (a new adapter plus the
  generated wrapper file), new one-shot form in `internal/orchestrator`
  (bare and docker backends), a new dispatch backend
  (`internal/orchestrator`), a new standalone command in `cmd/spinloop`,
  and the AgentCore CLI as an external dependency (invoked via `exec`).
- The orchestrator's dispatch surface gains a fourth backend; its
  `--dispatch` flag, harness.yaml `dispatch` field, and completion all
  learn `agentcore`.
- No changes to the GPU cloud plane, the gateway, or the fleet's topology.
- New docs (`docs/`) and completions for the new command.
