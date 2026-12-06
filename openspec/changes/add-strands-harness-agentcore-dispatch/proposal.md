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
- One `harness.yaml` drives both the deploy and the dispatch: the deploy's
  configuration (the project, the harness name, the model, the memory
  setting, the system prompt, the skills and the limits) resolves from the
  same file the orchestrator reads the dispatch from — an explicit flag wins
  over the file, field by field — so `spinloop runtime deploy` and
  `spinloop orchestrator` both run bare off the file. `spinloop runtime
  init` creates it (refusing an existing file unless `--force`), carrying
  commented examples of the harness options, and prints the getting-started
  instructions. The orchestrator's `--dispatch-agentcore` flag and the
  harness.yaml field of the same name are renamed `--dispatch-agentcore-
  project` / `dispatch-agentcore-project` to disambiguate them from the
  harness name.

## Capabilities

### New Capabilities
- `strands-harness`: the strands wrapper harness — its generated agent file,
  one-shot form, and registered status as a harness. Its main spec
  (`openspec/specs/strands-harness/spec.md`) was written on this branch
  directly; the change carries no delta for it.
- `runtime-deploy`: the standalone `spinloop runtime` command group —
  `init` creating harness.yaml and printing the getting-started
  instructions, `deploy` deploying the strands harness into an existing
  AgentCore project as a managed harness, its configuration resolved from
  harness.yaml where the flags do not.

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
