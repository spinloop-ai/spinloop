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
  --model global.anthropic.claude-opus-5-5
```

The command is a group of two: `init` prints the getting-started instructions
(nothing is created, deployed or invoked), and `deploy` adds the harness and
deploys it. The project is created first, with the AgentCore CLI — spinloop
never creates one.

`spinloop runtime init` prints the full flow — install the CLI, create an
empty project scaffold (`--template empty`, so spinloop can add the harness
itself), deploy the harness into it, check the deployment, then dispatch
through it. The project name must start with a letter and contain only
alphanumeric characters, up to 23 — `agentcore create --name my-project` is
rejected by the CLI, `agentcore create --name myproject` is not.

## The project

The project is a directory the AgentCore CLI recognises: it carries
`agentcore/agentcore.json` (the CLI's registry) or `pyproject.toml`. spinloop
validates the directory before anything is run and fails naming the markers
where neither is present — it never creates one.

## What the deploy does

1. Validates the project and the harness name — a letter followed by letters,
   numbers or underscores — before anything is run.
2. Runs `agentcore add harness --name <name> --model '{"provider":"bedrock","modelId":"<id>"}'` — the CLI writes `app/<name>/harness.yaml` and, where you passed it, `system-prompt.md`, and registers the harness in `agentcore/agentcore.json`.
3. Runs `agentcore deploy`, which packages and provisions the harness.
4. Reports the harness name, how to dispatch through it, and — where
   `agentcore status --json` answers — the ARN of the deployed harness.

The managed harness uses the execution role the AgentCore CLI provisions, so
the deploy never carries a key of any kind: no `--api-key`, no credential
written to the project. The harness's model, system prompt and skills — the
only plumbing it carries — come from this command, and nothing else.

## Flags

| Flag | Meaning |
| ---- | ------- |
| `--project <dir>` | The existing AgentCore project to deploy into. Required. |
| `--name <name>` | The name of the harness to add to the project. Required. |
| `--model <id>` | The Bedrock model id the harness carries, e.g. `global.anthropic.claude-opus-5-5`. Required. |
| `--instructions <text>` | The system prompt the harness carries. |
| `--skills <json>` | A JSON string of skill sources, passed through to the CLI unchanged. |
| `--max-iterations <n>` | Max agent loop iterations per invocation. |
| `--max-tokens <n>` | Max total output tokens per invocation. |
| `--timeout-seconds <n>` | Max duration in seconds per invocation. |

## After the deploy

The command prints the dispatch command that runs items on the deployed
harness:

```sh
spinloop orchestrator --dispatch agentcore \
  --dispatch-agentcore ./myproject \
  --dispatch-agentcore-harness strands
```

The deployed harness carries its own model and tools — the node the fleet
declares is used for admission accounting only, and its model is never applied
to the deployed harness. The [orchestrator](orchestrator.md#where-an-items-agent-runs-dispatch)
documents the backend.
