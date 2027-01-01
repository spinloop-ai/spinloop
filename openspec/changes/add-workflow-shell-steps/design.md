# Design

## Context

The factory currently resolves a workflow step to an agent prompt and launches the active harness. The same launch path already owns workspace mirroring, lifecycle scripts, logs, process/container stopping, and durable attempt state. Hosted Fargate and AgentCore have separate supervisors, so they need the same step-input contract rather than a host-only shell shortcut.

The rename reaches work-item YAML and API JSON, workflow definitions, `work add`, the board, `factory.yaml` custom-runtime configuration, and `runtime deploy`. Spinloop file `ENV instructions` are a different feature and are not changed.

## Goals / Non-Goals

**Goals:**

- Give each workflow step exactly one input: an agent `prompt` or a multiline shell `run`.
- Reuse the existing ordered step, workspace, tag, log, retry, abort, and recovery machinery for both input kinds.
- Use `prompt` consistently at the confirmed factory boundaries, without accepting the old field or flag names as aliases.
- Keep bare, Docker, Fargate, hosted Fargate, and AgentCore execution in their respective environments.

**Non-Goals:**

- Do not add GitHub Actions workflow parsing or a new workflow catalogue feature.
- Do not change unrelated Spinloop `ENV`/`PARAM` instructions.
- Do not feed step output into another step's prompt; workspace files remain the handoff.
- Do not add backward-compatibility aliases for the old names.

## Decisions

### 1. One strict step-input model

`WorkflowStep` carries `name`, `prompt`, `run`, and `tags`. Validation requires exactly one non-empty input. YAML and JSON decoding explicitly detects the old `instructions` key before ordinary unmarshalling, because unknown keys would otherwise be silently ignored. Work items use `prompt`; plain items always use it, while workflow items may use it as the lead-in to the first subsequent agent step. Shell steps do not consume it, and a brief with no subsequent agent step is rejected.

The resolved launch carries `prompt` or `run` plus the existing step identity and index. Durable intents retain that resolved input so recovery and hosted supervisors do not depend on re-reading a changed definitions file. New intents also carry the authored model separately from the effective model, preserving default inheritance while allowing an authored model removal or change to be fenced exactly. Record and compare the step kind and an input fingerprint as well as its name, so prompt/run changes and script edits cannot pass as an unchanged definition. The old JSON and DynamoDB field names are not aliases; old durable rows are rejected with a migration error rather than silently reinterpreted. A workflow launch must always carry complete resolved-step metadata, even if a malformed document makes it resemble an authored item.

**Alternative considered:** keep an internal `instructions` field and translate only at the API boundary. Rejected because it leaves two vocabularies in dispatch, durable state, and the generated runtime and makes the no-alias rule easy to violate.

### 2. Shell is an alternative launch command, not an agent prompt

For bare execution, run `/bin/sh -c` with the step's workspace as `Dir`. Generalise the existing startup/shutdown wrapper so it brackets either the harness command or the shell command, preserving output order and process-group stopping. Skip harness provider configuration and agent session creation for shell steps.

For Docker and Fargate, pass the shell command to the same container/supervisor launch path with the workspace mount, log streaming, and stop lifecycle. Do not render or mount harness provider configuration. The Fargate image keeps `/item` root-owned and only the workspace/config trees agent-owned; the supervisor rejects a symlink or non-directory workspace root before mirroring, execution, and sync. The existing workspace wrapper remains outside the launch so a successful step syncs back and a failed, stopped, or interrupted step does not.

For AgentCore, add `run` to the invocation payload. After the existing atomic execution claim, the generated TypeScript runtime executes the command in its staged workspace, streams output, and uses the existing workspace and completion evidence paths. A prompt step continues through the agent loop. Root runtimes drop the shell to `nobody`; non-root Linux runtimes use a user/PID/mount namespace with `unshare` and drop all namespace capabilities with `setpriv` before executing the shell. A runtime without a working isolation and capability-drop probe refuses the step with redeploy/isolation guidance rather than exposing same-UID supervisor credentials through `/proc` or allowing the shell to undo its mount protection. Root shell execution keeps the private staging parent root-owned and traverse-only and the snapshot archive root-only, so the shell cannot replace the workspace root or archive. An older deployed runtime that does not understand `run` must fail with a redeploy instruction, not invoke an agent with the command as text.

Shell commands receive a fixed metadata allowlist: `SPINLOOP_WORKFLOW`, `SPINLOOP_STEP`, `SPINLOOP_ITEM_ID`, `SPINLOOP_WORKSPACE`, `SPINLOOP_STEP_INDEX` (1-based), `SPINLOOP_STEP_COUNT`, and `SPINLOOP_DISPATCH`. Construct the environment explicitly; do not dump the factory or backend process environment. Provider, gateway, AWS, factory, and other credentials and harness configuration are never forwarded. Shell-only workflows retain the existing item model and gateway prerequisites, but shell execution makes no inference request and launch notes must not claim a model was used.

**Alternative considered:** implement shell steps only on the factory host. Rejected because it would break the workspace handoff and isolation guarantees of remote backends.

### 3. Rename at every confirmed boundary

Update the internal item, workflow, dispatch, API, CLI, board, factory-config, and runtime models to `prompt` consistently. `work add` uses `--prompt`; API requests and views use `prompt`; `factory.yaml` uses top-level `prompt`; `runtime deploy` uses `--prompt`. Old external names are rejected explicitly. Unrelated harness and Spinloop-file uses of the word “instructions” remain.

### 4. Update the external repositories without disturbing local work

For `~/projects/cloudfleet`, change only the relevant work-item example/configuration and preserve the existing modified and untracked files. Do not commit or push that repository as part of this change.

For `spinloop-ai/spinloop-workflows`, update every bundle's `workflow.yaml` and the bundle-format documentation from `instructions` to `prompt`, adding a `run` example where useful. After the Spinloop tests pass, clone or fetch the latest `main`, apply the same rename without force-pushing, and push directly to `main` as requested. If `main` has moved, stop and reconcile with the latest remote rather than overwriting it.

## Risks / Trade-offs

- [Shell commands are operator-authored arbitrary code] → Treat them with the same trust as `factory.yaml` startup scripts; retain the selected backend's isolation and do not log credentials or secret values.
- [Multiline commands may assume bash or host tools] → Specify POSIX `/bin/sh`; document required tools such as `gh` and use the existing agent image where containers are selected.
- [Existing AgentCore deployments predate shell steps] → Require a runtime redeploy and fail clearly on an unsupported payload rather than silently running the command through an agent.
- [The rename affects durable rows] → Back up and explicitly rewrite old item/workflow/config/state fields before starting the new binary; rollback restores the backup because the old binary cannot read the new fields.
- [Direct catalogue pushes can race another update] → Fetch immediately before editing and require a fast-forward push; never force-push.

## Migration Plan

1. Back up the affected items, workflow definitions, factory configuration, and durable state.
2. Rewrite old `instructions` fields and flags to `prompt`; add `run` only where deterministic commands are wanted.
3. Deploy the updated AgentCore runtime before using `run` steps with `agentcore` dispatch.
4. Run the Go and generated-runtime tests, then update the examples, docs, cloudfleet, and catalogue.
5. Push the catalogue to `main` only after verification and a fresh remote check.
