# Proposal

## Why

Factory workflows currently run only agent prompts, so deterministic setup, release, and verification commands cannot participate in the same ordered, resumable workflow. The factory also uses `instructions` across several user-facing work and runtime surfaces; standardising those surfaces on `prompt` makes the new step form consistent.

## What Changes

- Add a workflow-step `run` field for multiline shell commands. A step declares exactly one of `prompt` or `run`; the old `instructions` field names are not aliased.
- Execute `run` steps in the same step environment as agent steps through the selected dispatch backend, preserving step order, tags, workspace handoff, logs, retry, abort, and restart behaviour. Expose only non-secret workflow/step metadata to those commands.
- Rename factory work-item and workflow-step `instructions` to `prompt`, including `work add --prompt`, API JSON, `factory.yaml` custom-runtime `prompt`, and `runtime deploy --prompt`.
- Update Spinloop examples and documentation, `~/projects/cloudfleet`, and the `spinloop-ai/spinloop-workflows` catalogue. After verification, update the catalogue directly on `main` as requested.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `work-workflows`: workflow steps use `prompt` or `run`, with deterministic shell execution and the existing step lifecycle.
- `fleet-factory`: work items and dispatched steps use `prompt`, and admitted steps may be agent or shell work.
- `work-commands`: `work add` takes `--prompt` and sends the API's `prompt` field.
- `work-board`: item prompts and add-form labels use `prompt`.
- `factory-state-stores`: the shared items grammar and durable launch data carry `prompt` and shell-step input.
- `agent-dispatch`: each backend executes shell steps in the same workspace and lifecycle environment as agent steps.
- `workspace-store`: shell-step attempts follow the same mirror-in and clean sync-back contract as agent attempts.
- `factory-lambda-hosting`: hosted Fargate supervisors execute and fence shell workflow steps and retain their output.
- `runtime-deploy`: custom-runtime configuration and deployment flags use `prompt`, and the generated runtime can execute shell workflow steps.

## Impact

Affects the Go factory, work-list CLI and API, durable dispatch payloads, container and Fargate supervisors, and the generated AgentCore TypeScript runtime. Updates examples and docs in this repository, the existing work in `~/projects/cloudfleet` without overwriting unrelated changes, and all workflow bundles in `spinloop-ai/spinloop-workflows`. Spinloop file `ENV instructions` are unrelated and remain unchanged.
