# spinloop runtime

Deploy the **strands** harness onto an existing AWS Bedrock AgentCore project,
so the [factory](factory.md) can run items on the deployed harness
through the `--dispatch agentcore` backend. The AgentCore CLI is the deploy
mechanism; spinloop never creates a project, a harness or a resource of any
kind.

One `factory.yaml` drives both commands — the deploy and the dispatch:

```sh
spinloop runtime init      # creates factory.yaml and workflows.yaml
spinloop runtime deploy    # deploys per factory.yaml
spinloop runtime status    # reports what is deployed
spinloop factory           # dispatches per factory.yaml
```

`spinloop runtime init` creates `factory.yaml` in the working directory —
the config both `spinloop runtime deploy` and `spinloop factory` read —
carrying commented examples of the harness options (`bare`, `docker`,
`agentcore`), the agentcore flow active, and `workflows.yaml` beside it
carrying a commented design/implement/review workflow — a sequence an
item can name with `workflow:` — and prints the getting-started
instructions: install the CLI, create an empty project scaffold
(`--template empty`, so spinloop can add the harness itself), deploy the
fleet gateway, deploy the harness into the project, check the deployment,
then dispatch through it. The project name must start with a letter and
contain only alphanumeric characters, up to 23 — `agentcore create
--name my-project` is rejected by the CLI, `agentcore create --name
myproject` is not. An existing factory.yaml is refused; `--force` replaces
both files. `spinloop runtime deploy` adds the harness and deploys it, its
configuration resolved from the file where the flags do not, and
`spinloop runtime status` reports what that deployment looks like now. The
project is created first, with the AgentCore CLI — spinloop never creates one.

The deployed harness carries the fleet's **gateway** as its model endpoint:
the harness is configured with the `lite_llm` provider, pointing at the
gateway's OpenAI-compatible base URL — the address the fleet file's
`gateway` section names, with the `/v1` prefix added when it names no path —
asking for the model alias the deploy resolves. The gateway serves the model
and routes it to the node the fleet declares — the harness never carries a
model of its own. The gateway's caller token is read from the variable the
section names (the environment first, then the `.env` beside the fleet file)
and piped to the CLI on stdin — never passed on a command line or written
anywhere spinloop owns. The harness carries the token's credential provider
— a token-vault provider the CLI creates ahead of the harness — as its model
endpoint's credential: the CLI refuses to provision a project credential at
deploy time (the name it synthesizes fails the Harness resource's ARN
pattern), so the deploy creates the provider itself and points the harness
at its ARN.

## The project

The project is a directory the AgentCore CLI recognises: it carries
`agentcore/agentcore.json` (the CLI's registry) or `pyproject.toml`. spinloop
validates the directory before anything is run and fails naming the markers
where neither is present — it never creates one.

## The fleet

The harness carries the fleet's gateway, so the deploy reads the fleet file
the way the factory does: `--fleet <path>` (default `./fleet.yaml`)
must name a `gateway` section — the URL the gateway serves on, with a
scheme, plus the variable holding its caller token. A file with no `gateway`
section fails naming the fix. The URL is the gateway's own address — the
Function URL `spinloop gateway deploy` prints when the gateway is hosted on
AWS Lambda — not an engine's. The harness's apiBase is the gateway's
OpenAI-compatible base URL: the value as given when it names a path, the
`/v1` prefix added when it does not.

## The configuration

The deploy's configuration resolves field by field: an explicit flag wins,
then `factory.yaml`'s own field — the file `--factory-config` names, else
`./factory.yaml` — then the default. A directory with no factory.yaml at all
proceeds on the flags alone, as the command always has. The fields the file
carries:

| factory.yaml field | What it configures |
| ------------------ | ------------------ |
| `dispatch-agentcore-project` | The AgentCore project to deploy into — `--project`. |
| `dispatch-agentcore-harness` | The harness name to deploy under — `--name`. |
| `model` | The model alias the harness asks the gateway for — `--model`. This is also the run's default model for items naming none ([`factory`](factory.md#factoryyaml-environment-and-lifecycle-scripts)); an agentcore run without it is refused. |
| `memory` | The harness's agent memory, `on` or `off` — `--memory`. |
| `instructions` | The system prompt the harness carries — `--instructions`. Where factory.yaml's `workspace` store is `s3`, the deploy appends the workspace contract to it — the agent works in the directory its task names, where the session mirrors and stores its files ([the workspace store](factory.md#the-workspace-store)). |
| `skills` | A JSON string of skill sources — `--skills`. |
| `max-iterations`, `max-tokens`, `timeout-seconds` | The per-invocation limits — the matching flags. |

The same file's `dispatch`, `harness`, `env`, `baseDir`, `startup` and
`shutdown` fields configure the [factory's](factory.md#where-an-items-agent-runs-dispatch)
run — the deploy ignores them, and the factory ignores the deploy's
fields. One file, both commands.

## What the deploy does

1. Resolves the configuration — flag, then factory.yaml's field, then the
   default, field by field — and validates the project and the harness name
   (a letter followed by letters, numbers or underscores) before anything is
   run.
2. Loads the fleet file and resolves the gateway's URL and token — the
   variable the section names, from the environment first, then the `.env`
   beside the file — failing naming the variable where it is set nowhere.
3. Creates the credential provider the gateway's token lives in —
   `agentcore identity api-key-credential-provider create --name <harness>-gateway --api-key -`
   — or, where the provider already exists, refreshes its secret with
   `agentcore identity api-key-credential-provider update --name <harness>-gateway --api-key -`.
   The token is piped to the CLI on stdin in both cases, and never appears
   on a command line or in the arguments.
4. Checks whether the project already carries a harness under the same
   name. On a first deploy the CLI adds it (step 5). On a redeploy the
   harness is updated in place — the flow AWS documents for changing a
   deployed project harness: the scaffold spinloop generated is rewritten
   from the deploy's resolved configuration (`app/<name>/harness.yaml`,
   and `system-prompt.md` where the deploy resolved a system prompt), the
   registry entry in `agentcore/agentcore.json` is untouched, and
   `agentcore deploy` reconciles the change. The CLI is never asked to add
   or remove the harness, and the scaffold — carrying a "managed by
   spinloop, do not edit" header — is a generated artifact: hand edits to
   it are overwritten by the next deploy.
5. On a first deploy, runs `agentcore add harness --name <name> --model
   '{"provider":"lite_llm","modelId":"<alias>","apiBase":"<gateway-url>/v1","apiKeyArn":"<provider-arn>"}'
   --memory <json>` — the CLI writes `app/<name>/harness.yaml` and, where
   the deploy resolved one, `system-prompt.md`, and registers the harness in
   `agentcore/agentcore.json`. The harness carries the credential provider's
   ARN directly — a resource address, not a secret — so no key is piped to
   the add invocation. The `--memory` value is the memory setting above: `on`
   (the default) is `{"mode":"managed"}`, the service-managed
   memory the CLI scaffolds by default; `off` is `{"mode":"disabled"}`, so the
   harness runs stateless. On a redeploy this step is skipped: the scaffold
   rewritten in step 4 carries the same configuration.
6. Runs `agentcore deploy`, which packages and provisions the harness.
7. Reports the harness name, the gateway it carries, how to dispatch through
   it, and — where `agentcore status --json` answers — the ARN of the
   deployed harness.

The managed harness uses the execution role the AgentCore CLI provisions. The
harness's model, system prompt, skills and memory setting — the only plumbing
it carries — come from the deploy, and nothing else.

## Flags

The deploy's flags:

| Flag | Meaning |
| ---- | ------- |
| `--factory-config <path>` | The factory.yaml to read, defaulting to `./factory.yaml`, where one exists. |
| `--project <dir>` | The existing AgentCore project to deploy into; factory.yaml's `dispatch-agentcore-project` where not given. Required either way. |
| `--name <name>` | The name of the harness to add to the project; factory.yaml's `dispatch-agentcore-harness` where not given. Required either way. |
| `--fleet <path>` | The fleet file whose gateway the harness carries, defaulting to `./fleet.yaml`. Required in effect — a file naming no `gateway` section fails. |
| `--model <alias>` | The model alias the harness asks the gateway for — the served name of the model the fleet serves, e.g. `qwen3.6-27b`; factory.yaml's `model` where not given. Required either way. |
| `--instructions <text>` | The system prompt the harness carries; factory.yaml's `instructions` where not given. |
| `--memory on\|off` | The harness's agent memory: `on` uses the service-managed memory — the harness persists its turns and retrieves context across invocations; `off` disables it, so the harness runs stateless; factory.yaml's `memory` where not given, `on` where neither says. |
| `--skills <json>` | A JSON string of skill sources, passed through to the CLI unchanged; factory.yaml's `skills` where not given. |
| `--max-iterations <n>` | Max agent loop iterations per invocation; factory.yaml's `max-iterations` where not given. |
| `--max-tokens <n>` | Max total output tokens per invocation; factory.yaml's `max-tokens` where not given. |
| `--timeout-seconds <n>` | Max duration in seconds per invocation; factory.yaml's `timeout-seconds` where not given. |

## After the deploy

The command prints the gateway the harness carries, and the dispatch command
that runs items on the deployed harness:

```sh
spinloop factory --dispatch agentcore \
  --dispatch-agentcore-project ./myproject \
  --dispatch-agentcore-harness strands
```

Or — with the same values in `factory.yaml`, as `spinloop runtime init`
creates it — simply:

```sh
spinloop factory
```

The deployed harness carries its own model endpoint and tools — the node the
fleet declares is used for admission accounting only, and its model is never
applied to the deployed harness. The [factory](factory.md#where-an-items-agent-runs-dispatch)
documents the backend.

Where the run's [workspace store](factory.md#the-workspace-store) is `s3`,
the deploy first checks its bucket, before standing up any credential
provider or harness: a missing bucket is created only where
`workspace.create-if-not-exists` is true — this is the one command in
spinloop that creates a bucket, and the default is false, so the refusal
names both fixes (create it, or set the flag) and costs nothing. The
factory, which works that bucket every day, never creates it: it verifies
at startup that it can read and write the items' snapshots instead.
The same store carries the run: the harness's prompt carries the workspace
contract, and the factory brackets every session with the pull and push
that move the item's files — the store is what makes work survive between
steps on a machine the factory never sees. Because the contract rides the
deployed prompt, changing factory.yaml's `workspace` section means
redeploying the harness for it to take effect: run
`spinloop runtime deploy` again, and it regenerates the harness with the
new prompt. A factory started with `dispatch: agentcore` and no `s3` store
is refused at startup, naming `workspace.store` and the fix.
## Status of the deployment

```sh
spinloop runtime status
```

reports the harness the deploy configured. The project and the harness
resolve the way `deploy` resolves them — `--project` and `--name`, else
factory.yaml's `dispatch-agentcore-project` and
`dispatch-agentcore-harness` — so a bare `status` in the directory `init`
prepared answers about the same harness `deploy` put there:

```
project:     ./myproject
harness:     strands
target:      default
region:      us-east-1
state:       deployed
arn:         arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/myproject-default-strands
model:       qwen3.6-27b
endpoint:    https://abc123.lambda-url.us-east-1.on.aws/v1
```

`state` and `arn` are read live, from `agentcore status --json`: `deployed`
means the stack published the harness, `local-only` that the project carries
it with nothing deployed behind it. The second prints its state as such and
notes `spinloop runtime deploy` on stderr, and the command still succeeds —
"not yet" is the answer, not a failure. `model` and `endpoint` are what the
harness carries, read from the scaffold the deploy wrote
(`app/<name>/harness.yaml`), so a line the project does not carry is simply
absent.

Where the AgentCore CLI cannot answer — not on `PATH`, credentials that do
not resolve, no stack — the reason is noted to stderr and what the project
carries itself is still printed. A project that carries no such harness fails
naming `spinloop runtime deploy`.

`--verbose`/`-v` adds the harness's own configuration and the resources
deployed beside it:

```
memory:      on
max iterations: 25
max tokens:  4096
timeout:     600 s
skills:      1
credential:  arn:aws:bedrock-agentcore:us-east-1:123456789012:token-vault/default/apikeycredentialprovider/strands-gateway
resources:
  harness        strands              deployed
  memory         agent-memory         local-only
```

The credential is the provider's ARN — an address to look up. The token inside
it is never printed by anything: spinloop pipes it to the CLI on stdin and
writes it nowhere.

| Flag | Meaning |
| ---- | ------- |
| `--factory-config <path>` | The factory.yaml to read, defaulting to `./factory.yaml`, where one exists. |
| `--project <dir>` | The AgentCore project to report on; factory.yaml's `dispatch-agentcore-project` where not given. Required either way. |
| `--name <name>` | The harness to report on; factory.yaml's `dispatch-agentcore-harness` where not given. Required either way. |
| `-v`, `--verbose` | Add the memory setting, the per-invocation limits, the skills, the credential provider and every other resource the project deploys. |
