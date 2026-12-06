# spinloop runtime

Deploy the **strands** harness onto an existing AWS Bedrock AgentCore project,
so the [orchestrator](orchestrator.md) can run items on the deployed harness
through the `--dispatch agentcore` backend. The AgentCore CLI is the deploy
mechanism; spinloop never creates a project, a harness or a resource of any
kind.

```sh
spinloop runtime init
spinloop runtime deploy \
  --project ./myproject \
  --name strands \
  --fleet ./fleet.yaml \
  --model qwen3.6-27b
```

The command is a group of two: `init` prints the getting-started instructions
(nothing is created, deployed or invoked), and `deploy` adds the harness and
deploys it. The project is created first, with the AgentCore CLI — spinloop
never creates one.

The deployed harness carries the fleet's **gateway** as its model endpoint:
the harness is configured with the `lite_llm` provider, pointing at the
gateway's OpenAI-compatible base URL — the address the fleet file's
`gateway` section names, with the `/v1` prefix added when it names no path —
asking for the model alias you pass. The gateway serves the model and routes it to the node the fleet
declares — the harness never carries a model of its own. The gateway's
caller token is read from the variable the section names (the environment
first, then the `.env` beside the fleet file) and piped to the CLI on stdin —
never passed on a command line or written anywhere spinloop owns. The harness
carries the token's credential provider — a token-vault provider the CLI
creates ahead of the harness — as its model endpoint's credential: the CLI
refuses to provision a project credential at deploy time (the name it
synthesizes fails the Harness resource's ARN pattern), so the deploy creates
the provider itself and points the harness at its ARN.

`spinloop runtime init` prints the full flow — install the CLI, create an
empty project scaffold (`--template empty`, so spinloop can add the harness
itself), deploy the fleet gateway, deploy the harness into the project, check
the deployment, then dispatch through it. The project name must start with a
letter and contain only alphanumeric characters, up to 23 —
`agentcore create --name my-project` is rejected by the CLI,
`agentcore create --name myproject` is not.

## The project

The project is a directory the AgentCore CLI recognises: it carries
`agentcore/agentcore.json` (the CLI's registry) or `pyproject.toml`. spinloop
validates the directory before anything is run and fails naming the markers
where neither is present — it never creates one.

## The fleet

The harness carries the fleet's gateway, so the deploy reads the fleet file
the way the orchestrator does: `--fleet <path>` (default `./fleet.yaml`)
must name a `gateway` section — the URL the gateway serves on, with a
scheme, plus the variable holding its caller token. A file with no `gateway`
section fails naming the fix. The URL is the gateway's own address — the
Function URL `spinloop gateway deploy` prints when the gateway is hosted on
AWS Lambda — not an engine's. The harness's apiBase is the gateway's
OpenAI-compatible base URL: the value as given when it names a path, the
`/v1` prefix added when it does not.

## What the deploy does

1. Validates the project and the harness name — a letter followed by letters,
   numbers or underscores — before anything is run.
2. Loads the fleet file and resolves the gateway's URL and token — the
   variable the section names, from the environment first, then the `.env`
   beside the file — failing naming the variable where it is set nowhere.
3. Creates the credential provider the gateway's token lives in —
   `agentcore identity api-key-credential-provider create --name <harness>-gateway --api-key -`
   — or, where the provider already exists, refreshes its secret with
   `agentcore identity api-key-credential-provider update --name <harness>-gateway --api-key -`.
   The token is piped to the CLI on stdin in both cases, and never appears
   on a command line or in the arguments.
4. Runs `agentcore add harness --name <name> --model
   '{"provider":"lite_llm","modelId":"<alias>","apiBase":"<gateway-url>/v1","apiKeyArn":"<provider-arn>"}'
   --memory <json>` — the CLI writes `app/<name>/harness.yaml` and, where you
   passed it, `system-prompt.md`, and registers the harness in
   `agentcore/agentcore.json`. The harness carries the credential provider's
   ARN directly — a resource address, not a secret — so no key is piped to the
   add invocation. The `--memory` value is the memory setting below: `on`
   (the default) is `{"managedMemoryConfiguration":{}}`, the service-managed
   memory the CLI scaffolds by default; `off` is `{"disabled":{}}`, so the
   harness runs stateless.
5. Runs `agentcore deploy`, which packages and provisions the harness.
6. Reports the harness name, the gateway it carries, how to dispatch through
   it, and — where `agentcore status --json` answers — the ARN of the
   deployed harness.

The managed harness uses the execution role the AgentCore CLI provisions. The
harness's model, system prompt, skills and memory setting — the only plumbing
it carries — come from this command, and nothing else.

## Flags

| Flag | Meaning |
| ---- | ------- |
| `--project <dir>` | The existing AgentCore project to deploy into. Required. |
| `--name <name>` | The name of the harness to add to the project. Required. |
| `--fleet <path>` | The fleet file whose gateway the harness carries, defaulting to `./fleet.yaml`. Required in effect — a file naming no `gateway` section fails. |
| `--model <alias>` | The model alias the harness asks the gateway for — the served name of the model the fleet serves, e.g. `qwen3.6-27b`. Required. |
| `--instructions <text>` | The system prompt the harness carries. |
| `--memory on\|off` | The harness's agent memory: `on` (the default) uses the service-managed memory — the harness persists its turns and retrieves context across invocations; `off` disables it, so the harness runs stateless. |
| `--skills <json>` | A JSON string of skill sources, passed through to the CLI unchanged. |
| `--max-iterations <n>` | Max agent loop iterations per invocation. |
| `--max-tokens <n>` | Max total output tokens per invocation. |
| `--timeout-seconds <n>` | Max duration in seconds per invocation. |

## After the deploy

The command prints the gateway the harness carries, and the dispatch command
that runs items on the deployed harness:

```sh
spinloop orchestrator --dispatch agentcore \
  --dispatch-agentcore ./myproject \
  --dispatch-agentcore-harness strands
```

The deployed harness carries its own model endpoint and tools — the node the
fleet declares is used for admission accounting only, and its model is never
applied to the deployed harness. The [orchestrator](orchestrator.md#where-an-items-agent-runs-dispatch)
documents the backend.
