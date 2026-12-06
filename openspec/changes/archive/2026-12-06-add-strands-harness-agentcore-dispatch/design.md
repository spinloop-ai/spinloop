# Design

## Context

See proposal.md — the orchestrator can dispatch to opencode and Pi; this adds
the Strands wrapper harness and its deployment onto AWS Bedrock AgentCore.

Constraints:

- `internal/harness` owns the harness abstraction (`Harness` interface:
  `Name`/`Command`/`ConfigPath`/`Apply`/`Remove`/`State`, plus
  `ConfigRenderer` for the docker backend). Adding a harness is one adapter
  + one registry entry.
- `internal/orchestrator` dispatches items through a `Launcher` — a bare
  host process (`Dispatcher`), a docker container (`dockerLauncher`), and now
  the `agentcore` backend (`agentcoreLauncher`) — each built from a shared
  `launchPlan`. The one-shot form is a `map[string]func(providerKey, model,
  instructions string) []string`; a harness absent from the map cannot be
  dispatched.
- The Strands CLI (`strands`, from `@strands-agents/cli`) loads an agent file
  via `--agent <path>` and runs it in print mode (`--print`) with a positional
  request. A TypeScript agent file is loaded as-is: the CLI reads the
  top-level `const agent = await createHarness({...})` construction (one
  call, at most one argument — the CLI exports the agent itself) and resolves
  `@strands-agents/harness`, `@strands-agents/sdk` and the provider packages
  from the CLI's own node_modules, so the wrapper needs no project folder,
  no package.json and no npm install. The Strands harness
  (`createHarness`) builds an agent from `model` (a `provider/name` string, a
  bare Bedrock id, or a pre-built `Model` instance), `instructions`,
  `skills`, and the rest.
- The AgentCore CLI (`agentcore`, from `@aws/agentcore`) scaffolds and
  deploys projects. A Harness is a managed agent configured in YAML — model,
  system prompt, tools, skills — that AgentCore runs for the operator.
  `agentcore add harness --name <name> --model <json> --system-prompt <text>
  [--skills <json>] [--max-iterations N] [--max-tokens N] [--timeout-seconds N]`
  writes `app/<name>/harness.yaml` + `system-prompt.md` and registers the
  harness in `agentcore/agentcore.json`; `agentcore deploy` builds and
  provisions it; `agentcore invoke --harness <name> --prompt <text>` invokes
  it from the project. The CLI's invoke is a thin front over the AgentCore
  data plane: it resolves the harness from the project's record of its
  deployment — `agentcore/.cli/deployed-state.json` names the stack the
  project deployed to, and the stack exports the harness's ARN — then makes
  the data plane's `InvokeHarness` call under a fresh session. The data plane
  is reachable directly from the same AgentCore SDK family the repo's cloud
  commands already sign with.
- A project holds either kind of agent — a Harness (managed, YAML-configured)
  or a Runtime (code-owned) — or both. `spinloop runtime deploy` deploys a
  Harness into an existing project.
- The agent image (`images/agent/Dockerfile`) bakes in the harnesses the
  docker backend launches; it currently carries opencode and Pi, so it
  gains the strands CLI.

## Goals / Non-Goals

Goals:

- `strands` is a registered harness: selectable by `--harness`/`-H`,
  `SPINLOOP_HARNESS`, the stored preference, and `harness config --set`;
  launchable with `spinloop harness open`.
- The orchestrator dispatches items to `strands` under the `bare` and
  `docker` backends (the standard local options).
- `spinloop runtime deploy` deploys the strands harness into an existing
  AgentCore project as a managed harness.
- The orchestrator dispatches items to a deployed harness under a new
  `agentcore` backend — the same admission/matching as any other backend.
- One `harness.yaml` drives both the deploy and the dispatch:
  `spinloop runtime deploy` and `spinloop orchestrator` both run bare off
  the file, and `spinloop runtime init` creates it.

Non-goals:

- No code-owned Runtime deployment (the generated-`main.ts` path) — the
  managed Harness is the deployment mechanism, per the AgentCore CLI's own
  Harness approach.
- No managed/created project — spinloop never creates an AgentCore project;
  the operator creates it with the AgentCore CLI first.
- No per-item lifecycle wrapper (startup/shutdown) or env injection for the
  `agentcore` backend — the agent runs remotely; nothing local wraps it.
- No new GPU cloud-plane machinery; the deploy is a standalone command.
- No static instructions or skills in the local wrapper — the Spinloop file
  and the dispatch carry neither, so the per-item prompt is the item's
  instructions and the wrapper carries only the model and the plumbing.
  Skills and system prompt live in the deployed managed Harness, which the
  deploy command configures.
- No per-item session ids, memory, or interactive mode in the local wrapper —
  the one-shot form is a single prompt, non-interactive.

## Decisions

### D1. The local wrapper harness is a generated TypeScript agent file

The `strands` harness generates a small TypeScript file — the "wrapper" —
that builds a Strands harness agent from the selection. The CLI loads it with
`--agent <path>`; spinloop never shells out to an interactive `strands`
session.

- **TypeScript, not Python**: the repo's other Node-flavoured surface
  (`remote/`, the AgentCore CLI it drives) is TypeScript/Node.js, and the
  Strands CLI loads TypeScript agents natively — no interpreter, no venv,
  no `npm install` for the wrapper (the CLI resolves the harness and provider
  packages from its own node_modules).
- **The file carries the model and the plumbing** — the provider's base URL
  for a custom endpoint — never credentials: the key reaches the agent
  through its environment, exactly as the other harnesses' key variable does.
  A pre-built `Model` instance carries its own key source, and the harness
  ignores effort for a pre-built instance anyway, so the wrapper sets no
  effort.
- **A custom endpoint uses an explicit `Model` instance**, not a
  `provider/name` string: the gateway is an OpenAI-compatible endpoint that
  speaks Chat Completions, and the harness's default `openai` provider builds
  a Responses-API model, which the gateway cannot serve. The wrapper therefore
  builds `OpenAIModel` (`@strands-agents/sdk/models/openai`) with
  `clientConfig: { baseURL: "<base-url>" }`, `api: "chat"`, `apiKey:
  process.env.OPENAI_API_KEY || ""` and a `modelId`, passed verbatim to
  `createHarness`.
- **A Bedrock selection carries a bare Bedrock model id** — the same shape
  the Strands docs' samples use — with no custom endpoint; the standard AWS
  credential chain is used.
- **A provider the wrapper cannot express is rejected** — the wrapper carries
  a model, a base URL and a key, nothing else, so a provider that requires a
  caller-supplied option (a Vertex project, say) is not renderable. The
  rejection names the provider and the missing option rather than writing a
  wrapper that silently renders the wrong plumbing.

### D2. The wrapper's config file is per-provider, at a stable host path

Like opencode/pi, the harness's "config" is a file spinloop writes. The
wrapper file is per-provider (`<configDir>/strands/<providerID>.agent.ts`),
written by `Apply` (and freshly rendered by `RenderProviderConfig` for the
docker backend), never merged: a provider's wrapper carries only that
provider's plumbing. `Remove` deletes the file; `State` reports it. The
wrapper is never committed to the item's working directory or the project.

### D3. One-shot form and the docker backend

The one-shot form is `strands --print --agent <wrapper-path> <instructions>`
— print mode, the generated agent, the item's instructions as the prompt.
For the docker backend, the wrapper is rendered fresh and mounted at
`/item/config/agent.ts` (the same per-launch mount pattern the other
harnesses use); the launch args reference the container path, built by the
docker launcher for this harness (the harness has no env-var redirect, so
the launcher rebuilds the `--agent` arg itself rather than via the redirect
table). The agent image gains the strands CLI (`ARG STRANDS_VERSION`).

### D4. The agentcore backend invokes the deployed harness

The backend is a `Launcher` in `internal/orchestrator` (a new file), built
from the shared `launchPlan` and invoked through the AgentCore data plane —
the same `InvokeHarness` call the AgentCore CLI's own invoke makes:

```
InvokeHarness(harnessArn, runtimeSessionId, messages=[user: instructions], qualifier=DEFAULT)
```

The project is configured by `--dispatch-agentcore-project <dir>` (flag) or
harness.yaml's `dispatch-agentcore-project` field, the way `--dispatch-image`
configures the docker backend; the harness name is configured by
`--dispatch-agentcore-harness <name>` (flag) or harness.yaml's
`dispatch-agentcore-harness` field — the same flag-wins-over-file pattern.
No AgentCore CLI is needed to run an item: the CLI deploys the project (D5),
the data plane runs it.

- **The harness ARN is resolved from the project's own record of its
  deployment**, exactly the way the CLI's invoke resolves it: the project's
  `agentcore/.cli/deployed-state.json` names the stack the project deployed
  to (the target's `stackArn`, or its `resources.stackName`), and the stack
  exports the harness's ARN under the name the AgentCore CDK gives it
  (`<StackName>-Harness-<name>-Arn`); the region comes from the project's
  `agentcore/aws-targets.json`. Resolution happens once per run and is cached
  for every item — the deployment does not change under a run. A failure is
  not cached: a later launch tries again, the way a retried item retries
  everything else.
- **The startup check stays local** — project markers, harness name, and the
  recorded deployment (`CheckAgentcoreDeployment`), the same "refuse before
  any item is worked, naming the fix" role the docker backend's daemon check
  plays. The ARN's own lookup waits for the first item, where a failure names
  the item rather than stopping the run.
- **Each item runs under a fresh session** — a random v4 UUID, the shape the
  CLI gives each of its invocations, inside the service's 33-to-100-character
  bounds. One item's work never continues another's conversation.
- **The item's kept log is the invocation's JSON** — the session, how the
  turn ended, its usage and latency, and the turn's transcript (the user's
  prompt first, then the agent's text, reasoning, and tool calls with their
  inputs and results) — the shape the CLI's own invoke renders, gathered from
  the stream the way the CLI gathers it. A log reads the same whichever
  backend ran the item.
- **The node is still used for admission accounting** (the gateway topology,
  tags, and limits are unchanged); the deployed harness carries its own model
  and tools, so the node's model is not applied to it.
- **The lifecycle wrapper and harness.yaml env do not apply** — there is no
  local process to wrap, and the deployed harness carries its own
  configuration. Startup/shutdown scripts would have nothing meaningful to
  wrap; env injection would be meaningless against a remote harness.
- **The Child is the invocation's local side** — a goroutine reading the
  event stream under a cancellable context; Stop and Kill alike end it
  promptly. Stopping the invocation does not end the agent's turn
  server-side — the service holds it — but the item is recorded as
  aborted/failed per the loop's own contract, and the kept log keeps
  whatever the turn had reached.

### D5. `spinloop runtime deploy` is a standalone command driving the CLI

A new top-level `spinloop runtime` command group with `init` and `deploy`
subcommands (the same shape as `spinloop cloud`), not folded into the GPU
cloud bootstrap — the bootstrap is scoped to the GPU control plane.

```
spinloop runtime deploy --project <dir> --name <harness-name> \
  --fleet <fleet-file> --model <model-alias> \
  [--instructions <text>] [--skills <json>] \
  [--max-iterations <n>] [--max-tokens <n>] [--timeout-seconds <n>]
```

- `--project`: the existing AgentCore project to deploy into. Required
  unless harness.yaml's `dispatch-agentcore-project` names it. Validated:
  the directory exists and is an agentcore project (it carries
  `agentcore/agentcore.json` or `pyproject.toml`). The project is never
  created by spinloop.
- `--name`: the harness name to add to the project. Required unless
  harness.yaml's `dispatch-agentcore-harness` names it.
- `--fleet` (default `./fleet.yaml`): the fleet file whose gateway the
  harness carries. The file must name a `gateway` section with a URL
  carrying a scheme — the address the deployed harness carries as its
  model endpoint (the Function URL `spinloop gateway deploy` prints when
  the gateway is hosted on AWS Lambda). The gateway's token — the variable
  the section names, read from the environment first, then the `.env`
  beside the file — is piped to the CLI to create (or refresh) the
  credential provider the harness carries.
- `--model`: the model alias the harness asks the gateway for — the served
  name of the model the fleet serves (e.g. `qwen3.6-27b`). Required unless
  harness.yaml's `model` names it.
- `--instructions` (optional): the system prompt the harness carries;
  harness.yaml's `instructions` where the flag is not given.
- `--memory on|off` (optional): the harness's agent memory.
  `on` is `{"mode":"managed"}` — the service-managed memory
  the CLI scaffolds by default, so the harness persists its turns and
  retrieves context across invocations; `off` is `{"mode":"disabled"}`, so the
  harness runs stateless. Passed to the CLI's `--memory` flag. harness.yaml's
  `memory` where the flag is not given, `on` where neither says.
- `--skills` (optional): a JSON string of skill sources (git/s3/awsSkills)
  passed through to the CLI — the same shape the harness.yaml carries;
  harness.yaml's `skills` where the flag is not given.
- `--max-iterations` / `--max-tokens` / `--timeout-seconds` (optional): the
  per-invocation limits the harness carries; harness.yaml's own fields
  where the flags are not given.
- `--harness-config <path>`: the harness.yaml to read (default:
  `./harness.yaml`, where one exists).

The deploy's configuration resolves field by field: an explicit flag wins,
then harness.yaml's own field — the file `--harness-config` names, else
`./harness.yaml` — then the default. A directory with no harness.yaml at
all proceeds on the flags alone, as the command always has. harness.yaml
carries the deploy's configuration alongside the dispatch fields the
orchestrator reads, so one file drives both commands (see D7).

The command:

1. Resolves the configuration — flag, then harness.yaml's field, then the
   default, field by field — and validates the project.
2. Loads the fleet file and resolves the gateway's URL and token — the
   variable the section names, read from the environment first, then the
   `.env` beside the file — failing naming the variable where it is set
   nowhere.
3. Creates the API key credential provider the gateway's token lives in —
   `agentcore identity api-key-credential-provider create --name
   <harness>-gateway --api-key -` (the token piped to stdin) — or, where
   the provider already exists, refreshes its secret with
   `agentcore identity api-key-credential-provider update --name
   <harness>-gateway --api-key -`. The name is the harness name with
   underscores replaced by hyphens plus `-gateway`, so it fits the Harness
   resource's ARN pattern. The token is never passed as an argument.
   This step exists because the CLI's own `add harness --api-key -` flow
   synthesizes a provider name under the project — `<project>_<harness>_
   <credential>` with literal underscores — which the Harness resource's
   ARN pattern rejects; the deploy therefore creates the provider itself
   and points the harness at its ARN.
4. Checks whether the project already carries a harness under the same
   name. On a first deploy the CLI adds it (step 5). On a redeploy the
   harness is updated in place — the flow AWS documents for changing a
   deployed project harness: the scaffold spinloop generated is rewritten
   from the deploy's resolved configuration (`app/<name>/harness.yaml`,
   and `system-prompt.md` where the deploy resolved a system prompt), the
   registry entry in `agentcore/agentcore.json` is untouched, and
   `agentcore deploy` reconciles the change. The scaffold carries a header
   marking it as managed by spinloop and not to be edited; the CLI is
   never asked to add or remove the harness.
5. On a first deploy, runs `agentcore add harness --name <name> --model
   '{"provider":"lite_llm","modelId":"<alias>","apiBase":"<gateway-url>/v1","apiKeyArn":"<provider-arn>"}'
   --memory <json> [--system-prompt <instructions>] [--skills <json>]
   [--max-iterations N] [--max-tokens N] [--timeout-seconds N]` in the
   project. The CLI writes `app/<name>/harness.yaml` + `system-prompt.md`
   and registers the harness in `agentcore.json`. The harness carries the
   credential provider's ARN directly — a resource address, not a secret —
   so no key is piped to the add invocation. The `--memory` value is the memory setting: `on` (the default) is `{"mode":"managed"}`, `off` is `{"mode":"disabled"}`.
   On a redeploy this step is skipped: the scaffold rewritten in step 4
   carries the same configuration.
6. Runs `agentcore deploy` in the project (the CLI packages and provisions
   the harness).
7. Reports the deployed harness's name, the gateway it carries, how the
   dispatcher invokes it (`spinloop orchestrator --dispatch agentcore
   --dispatch-agentcore-project <dir> --dispatch-agentcore-harness <name>`),
   and the harness's ARN from `agentcore status` where available.

The command never creates a project — the operator creates it with the
AgentCore CLI first — and never writes credentials: the managed harness
uses the execution role the CLI provisions, the gateway's token is piped to
the CLI on stdin (never passed as an argument), and the harness carries the
credential provider's ARN, a resource address, not a secret. The harness's model, system prompt and skills — the only plumbing
it carries — come from this command, and nothing else.

### D6. The agentcore backend reuses the orchestrator's admission loop

The backend is chosen like the other backends (flag > harness.yaml > `bare`),
fails the command before any item is worked where the project or harness
name is missing or the AgentCore CLI is absent, and fails an item alone
(naming it) where the invocation fails. The items file, the state, the work
list, and the kept logs are unchanged; the item's directory still holds the
kept log and `workspace` (created but unused — nothing runs there; the agent
runs on the deployed harness).

### D7. One harness.yaml drives the deploy and the dispatch

`spinloop runtime deploy` and `spinloop orchestrator` read the same
harness.yaml: the deploy's configuration — the project, the harness name,
the model, the memory setting, the system prompt, the skills and the
limits — resolves from the file where the flags do not, an explicit flag
winning field by field. The file's agentcore dispatch fields
(`dispatch-agentcore-project`, `dispatch-agentcore-harness`) name the same
project and harness the deploy targets, so both commands run bare off the
file:

    spinloop runtime init        # creates harness.yaml
    spinloop runtime deploy      # deploys per harness.yaml
    spinloop orchestrator        # dispatches per harness.yaml

- **The deploy's fields ride in the orchestrator's `HarnessConfig`**: the
  file is one schema, read through the one loader
  (`orchestrator.LoadHarnessConfig`); the orchestrator ignores the
  deploy-only fields and `runtime deploy` reads them through the same
  struct, so there is one reader of the file's shape and no drift between
  the two commands' views. `runtime deploy` passes an empty items path,
  which reads harness.yaml from the working directory in place of beside
  an items file.
- **The fleet file is not a harness.yaml field**: the gateway the harness
  carries is named by `--fleet` (default `./fleet.yaml`), the way every
  fleet command names it — the file stays where it has always been
  resolved.
- **`spinloop runtime init` creates the file**: harness.yaml in the
  working directory, refusing an existing file unless `--force` names a
  replacement, carrying commented examples of the harness options (bare,
  docker, agentcore) — the agentcore flow active, what `spinloop runtime`
  is for — and then printing the getting-started instructions. init
  deploys nothing and never invokes the CLI.
- **The orchestrator's `--dispatch-agentcore` is renamed
  `--dispatch-agentcore-project`**, and the harness.yaml field of the same
  name with it: the flag names a project directory, and the old spelling
  read like it named the harness. The rename is clean — the feature is
  unmerged, nothing depends on the old spelling.

## Risks / Trade-offs

- [Risk] The data-plane invocation contract (payload shape, harness
  resolution) may differ from what the docs say. → The backend makes the same
  `InvokeHarness` call the CLI's own invoke makes — verified against the CLI's
  published bundle — and resolves the ARN the same way (deployed-state.json →
  the stack's exported ARN); the spec tests the call contract against a fake
  stream, not the real one. A real deploy is verified manually by the
  operator (the docs say so).
- [Risk] `agentcore add harness` refuses a name the project already carries,
  so a redeploy cannot simply re-add. → A redeploy updates the harness in
  place instead — the flow AWS documents for changing a deployed project
  harness: spinloop rewrites the scaffold it generated and `agentcore
  deploy` reconciles the change. The cost is that spinloop owns the scaffold
  YAML's shape (the nested API fields, the `litellm_proxy/` prefix, the
  memory configuration in its API form, the CLI template's defaults); the
  shape was verified once by parsing a scaffold the CLI's own scaffolder
  generates — identical — and unit tests pin it going forward.
- [Risk] The CLI's own `add harness --api-key -` flow fails against the
  Harness resource's ARN pattern (it synthesizes a provider name with
  literal underscores). → The deploy creates the credential provider itself
  and passes its ARN in the model JSON instead; the token is piped to the
  create/update call, never to the add.
- [Risk] Stopping a remote invocation is not possible — Stop ends the local
  invocation (the stream stops being read, the log keeps what reached),
  leaving the harness's turn to finish server-side. → Accepted: the item is
  recorded aborted per the loop's own contract; the harness is the
  operator's resource and may continue.
- [Risk] The local wrapper file is generated TypeScript run by the CLI's
  runtime — a syntax error fails the launch. → `Apply` and the docker backend
  validate the generated file (parse-check) before the launch; the bare
  backend surfaces the failure as a failed item.
- [Risk] The agent image must carry the strands CLI for the docker backend;
  an image built before this change lacks it. → The image is rebuilt on the
  next release (`ARG STRANDS_VERSION`); the docs say the docker backend
  needs the updated image.

## Migration Plan

Additive only — no changes to existing harnesses, backends, or commands.
Rollback: remove the adapter, the backend, and the command; nothing else
changes.

## Open Questions

None that change the specs or the task breakdown.
