# Tasks

## 1. The strands wrapper harness

- [x] 1.1 Add `internal/strands` — the wrapper generator: builds the TypeScript wrapper file for a provider selection (model, plumbing — the base URL for a custom endpoint), renders it fresh per apply, never carries credentials, and validates the generated file parses; verify with unit tests (`go test ./internal/strands/...`) covering the local (custom endpoint) and deployed (Bedrock) variants.
- [x] 1.2 Register the `strands` harness in `internal/harness` (adapter: Name/Command/ConfigPath/Apply/Remove/State + `RenderProviderConfig`), mirroring the opencode/pi pattern; verify with `go test ./internal/harness/...`.
- [x] 1.3 Add the one-shot form `strands` → `strands --print --agent <wrapper> <instructions>` to the orchestrator's one-shot table; verify with `go test ./internal/orchestrator/...`.
- [x] 1.4 Add the docker backend support: render the wrapper fresh and mount it at `/item/config/agent.ts`, with the launch args built with the container path; add the strands CLI (`ARG STRANDS_VERSION`) to `images/agent/Dockerfile`; verify with `go test ./internal/orchestrator/...` (docker launcher test).

## 2. The agentcore dispatch backend

- [x] 2.1 Add the `agentcore` backend (`internal/orchestrator/dispatch_agentcore.go`): `agentcore invoke --harness <name> --prompt <instructions>` with `cwd` = the project directory, the project configured by `--dispatch-agentcore` (flag) or harness.yaml's `dispatch-agentcore` field, the harness name by `--dispatch-agentcore-harness` (flag) or harness.yaml's `dispatch-agentcore-harness` field, the CLI's output kept as the item's log; verify with `go test ./internal/orchestrator/...` (backend unit tests with a fake CLI). *(superseded by 8.1)*
- [x] 2.2 Wire the backend into `runOrchestratorCommand` (flag > harness.yaml > bare; the project and harness name validated before any item is worked) and into harness.yaml (`dispatch-agentcore` / `dispatch-agentcore-harness` fields) and completions; verify with `go test ./cmd/spinloop/...`.

## 3. The agentcore deploy command

- [x] 3.1 Add `spinloop agentcore` — a command group (bare invocation shows help, deploys nothing) with a `deploy` subcommand; verify with `go test ./cmd/spinloop/...`.
- [x] 3.2 Implement `deploy`: validate `--project` (exists, is an AgentCore project), `--name` and `--model` (required), `--fleet` (a fleet file naming a gateway section); resolve the gateway's URL and token (the section's variable, the environment first then the `.env` beside the file); create (or refresh) the API key credential provider the gateway's token lives in via `agentcore identity api-key-credential-provider create|update --name <harness>-gateway --api-key -`, the token piped to the CLI on stdin; run `agentcore add harness --name <name> --model '{"provider":"lite_llm","modelId":"<alias>","apiBase":"<gateway-url>/v1","apiKeyArn":"<provider-arn>"}' --memory <json> [--system-prompt <instructions>] [--skills <json>] [--max-iterations N] [--max-tokens N] [--timeout-seconds N]` in the project; run `agentcore deploy`; report the deployed harness's name, the gateway it carries, how the dispatcher invokes it, and its ARN where available; verify with unit tests (fake CLI).
- [x] 3.3 Verify the command never creates a project, never passes credentials to the CLI, and never writes credentials into the project; verify with unit tests.
- [x] 3.4 Add `--memory on|off` (default `on`) to `deploy`, mapping to the CLI's memory config — `on` is `{"managedMemoryConfiguration":{}}`, `off` is `{"disabled":{}}` — rejecting any other value before any AWS call is made; verify with unit tests.

## 4. Docs and completion

- [x] 4.1 Document the strands harness and the `agentcore` backend/command in `docs/` (a harness page or section, the dispatch flag, the deploy command); verify the documented commands run as written.
- [x] 4.2 Add completions (`--dispatch agentcore`, the agentcore command group, `--dispatch-agentcore`, `--dispatch-agentcore-harness`); verify with `go test ./cmd/spinloop/...`.
- [x] 4.3 Update `AGENTS.md` (the harness set, the dispatch backends, the new command) and `openspec/specs/harness-management` + `openspec/specs/agent-dispatch` (the delta sync); verify the specs match the implementation.

## 5. Integration

- [x] 5.1 Run the full suite (`go test ./... -cover`) and confirm the total stays ≥ 80%; verify the suite passes.

## 6. One harness.yaml drives the deploy and the dispatch

- [x] 6.1 Rename the orchestrator's `--dispatch-agentcore` flag and the harness.yaml `dispatch-agentcore` field to `--dispatch-agentcore-project` / `dispatch-agentcore-project`; update completions, error messages and tests; verify with `go test ./cmd/spinloop/...`.
- [x] 6.2 Extend the harness.yaml schema with the agentcore deploy fields — `model`, `memory`, `instructions`, `skills`, `max-iterations`, `max-tokens`, `timeout-seconds` — read by `spinloop runtime deploy` and ignored by the orchestrator; verify with `go test ./internal/orchestrator/...`.
- [x] 6.3 Make `spinloop runtime deploy` read harness.yaml (`--harness-config`, else `./harness.yaml`), resolving field by field — flag, then the file, then the default — so a bare deploy runs off the file alone; verify with unit tests (fake CLI).
- [x] 6.4 Make `spinloop runtime init` create harness.yaml — refusing an existing file unless `--force` — carrying commented examples of the bare, docker and agentcore options, and printing the getting-started instructions; verify with unit tests.
- [x] 6.5 Update the docs (`docs/commands/runtime.md`, `docs/commands/orchestrator.md`), `AGENTS.md`, and the openspec deltas (`agent-dispatch`, `runtime-deploy`); verify the documented commands run as written.
- [x] 6.6 Drop the change's stale `strands-harness` delta — the capability's main spec (`openspec/specs/strands-harness/spec.md`) was written on this branch and is a superset of the delta (which also predated the lucinate wording and the rejects-providers requirement), so the delta would have made the archive refuse; verify with `openspec validate --strict`.

## 7. Redeploy fixes (found in live use)

- [x] 7.1 Carry the CLI's mode-tagged memory configuration: the installed AgentCore CLI's harness memory is a tagged union on `mode` (`managed`, `existing`, `disabled`), so `--memory on` maps to `{"mode":"managed"}` and `off` to `{"mode":"disabled"}` — the old `{"managedMemoryConfiguration":{}}` shape was read as an existing-memory reference and failed `agentcore add harness`; verified against the installed CLI's schema and unit tests.
- [x] 7.2 Replace an existing harness on redeploy: the CLI refuses to re-add a name the project carries, and the scaffold it leaves in `app/<name>/` blocks the fresh add — so `spinloop runtime deploy` removes the existing harness from the project and clears its scaffold before adding, letting a bare redeploy run off the edited harness.yaml; verify with unit tests and the CLI's own remove/add cycle. *(superseded by 7.3)*
- [x] 7.3 Update an existing harness in place on redeploy — the flow AWS documents for changing a deployed project harness (edit the scaffold, `agentcore deploy` reconciles; there is no project-plane update command and `agentcore.json` is a bare registry, nothing to refresh from the deployed state): `spinloop runtime deploy` rewrites the scaffold it generated (`app/<name>/harness.yaml` + `system-prompt.md`) from the resolved configuration, carries a "managed by spinloop, do not edit" header, leaves the registry entry untouched, and never asks the CLI to add or remove the harness; the scaffold's shape (nested API fields, `litellm_proxy/` prefix, memory in its API form, the CLI template's defaults) was verified once by parsing a scaffold the CLI's own scaffolder generates and comparing — identical — and is pinned going forward by unit tests. Supersedes 7.2.

## 8. Invoke through the data plane, not the CLI

- [x] 8.1 Replace the orchestrator's `agentcore invoke` CLI shell-out with the AgentCore data plane SDK (`InvokeHarness`): resolve the harness ARN from the project's recorded deployment — `agentcore/.cli/deployed-state.json` names the deployed stack, the stack exports the harness's ARN, the region comes from `agentcore/aws-targets.json` — once per run and cached; invoke each item under a fresh v4-UUID session with the default qualifier; gather the streamed turn into the item's kept log as the CLI's own invoke JSON (session, stop reason, usage, latency, transcript); verify with unit tests (fake resolve and stream seams).
- [x] 8.2 Replace the startup CLI check with a local deployment check (`CheckAgentcoreDeployment`): a project with no recorded deployment is refused before any item is worked, naming the deploy; the ARN's own lookup waits for the first item, where a failure names the item rather than stopping the run; verify with unit tests at both levels.
- [x] 8.3 Update the specs (`agent-dispatch` delta and main), `design.md` (context, D4, risks), and `docs/commands/orchestrator.md`; verify with `openspec validate --strict` and the full suite.
