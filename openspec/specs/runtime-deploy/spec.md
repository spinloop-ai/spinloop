# runtime-deploy Specification

## Purpose

Deploy the strands harness onto an existing AWS Bedrock AgentCore project in
an AWS account, via the AgentCore CLI's managed-harness approach, so the
dispatcher can run items on the deployed harness.

## Requirements

### Requirement: The runtime command group

`spinloop runtime` SHALL be a command group that does nothing on its own:
a bare `spinloop runtime`, and any invocation whose first word does not
name one of its subcommands, SHALL show the group's help or fail with the
unknown-command error naming its subcommands — it SHALL NOT deploy anything.
Its subcommands SHALL be:

- `init` — create harness.yaml and print the instructions for getting
  started.
- `deploy` — deploy the strands harness into an existing AgentCore project.

#### Scenario: A bare runtime shows help and deploys nothing

- **WHEN** the user runs `spinloop runtime` with no other words
- **THEN** the group's help is shown and nothing is deployed

### Requirement: runtime init

`spinloop runtime init` SHALL create `harness.yaml` in the working
directory — the config both `spinloop runtime deploy` and
`spinloop orchestrator` read: the harness the agents run with, how an
admitted item's agent runs, and what the deploy puts on the AgentCore
harness — carrying commented examples of the harness options (`bare`,
`docker`, `agentcore`). The command SHALL NOT deploy anything or invoke the
AgentCore CLI.

#### Scenario: init creates harness.yaml

- **WHEN** the user runs `spinloop runtime init` in a directory with no
  harness.yaml
- **THEN** harness.yaml is created — parsing as a harness.yaml, with the
  agentcore flow active and the other options commented examples

#### Scenario: init deploys nothing

- **WHEN** the user runs `spinloop runtime init`
- **THEN** nothing is deployed and the AgentCore CLI is never invoked

### Requirement: runtime init prints the getting-started instructions

The command SHALL then print the instructions for getting started with the
runtime backend: the AgentCore CLI commands to run (install the CLI, create
an empty project scaffold), the fleet gateway the harness carries as its
model endpoint, the deploy that puts the harness in the project, and the
orchestrator command that runs items on the deployed harness.

#### Scenario: init prints the getting-started instructions

- **WHEN** the user runs `spinloop runtime init`
- **THEN** the instructions are printed, naming the CLI commands to run, the
  gateway deploy, the harness deploy, and the dispatch

### Requirement: An existing harness.yaml is refused unless --force

A `harness.yaml` that already exists SHALL be refused, naming `--force`;
`--force` SHALL replace it.

#### Scenario: An existing harness.yaml is refused

- **WHEN** the user runs `spinloop runtime init` and harness.yaml already
  exists
- **THEN** the command fails naming `--force`, and the existing file is
  left untouched

#### Scenario: --force replaces an existing harness.yaml

- **WHEN** the user runs `spinloop runtime init --force` and harness.yaml
  already exists
- **THEN** harness.yaml is replaced with the template

### Requirement: runtime deploy

`spinloop runtime deploy` SHALL deploy the strands harness into an
existing AgentCore project, via the AgentCore CLI. The deployed harness
carries the fleet's gateway as its model endpoint — the gateway serves the
model the harness asks for and routes it to the node the fleet declares —
not a model of its own.

#### Scenario: The harness is deployed into the project

- **WHEN** the user runs `spinloop runtime deploy --project ./MyAgent
  --name strands --fleet ./fleet.yaml --model qwen3.6-27b` against an
  existing AgentCore project and a fleet file naming a gateway section
- **THEN** the credential provider is created (or refreshed) via the CLI,
  the project's harness is added via the CLI with the lite_llm model config
  carrying the gateway's address and the provider's ARN, and `agentcore
  deploy` runs in the project

### Requirement: The deploy's configuration is resolved from harness.yaml

The deploy's configuration SHALL be resolved field by field from
`harness.yaml` — the file `--harness-config` names, else `./harness.yaml` —
a directory with no harness.yaml proceeding on the flags alone. An explicit
flag SHALL win over the file's field.

#### Scenario: The deploy reads harness.yaml where the flags do not

- **WHEN** the user runs `spinloop runtime deploy` with no project, name or
  model given, and harness.yaml — the file `--harness-config` names, else
  `./harness.yaml` — carries `dispatch-agentcore-project`,
  `dispatch-agentcore-harness` and `model`
- **THEN** the deploy runs against the file's project, under the file's
  harness name, carrying the file's model — and the file's memory,
  instructions, skills and limits, where it carries them

#### Scenario: An explicit flag wins over harness.yaml

- **WHEN** the user runs `spinloop runtime deploy` with a flag harness.yaml
  also carries a field for
- **THEN** the flag's value is used, field by field

### Requirement: The deploy takes the project and the harness name

`spinloop runtime deploy` SHALL take `--project <dir>`, the existing
AgentCore project to deploy into, and `--name <harness-name>`, the harness
to add to the project — each required unless harness.yaml's
`dispatch-agentcore-project` or `dispatch-agentcore-harness` names it. The
project SHALL exist and be an AgentCore project (carrying
`agentcore/agentcore.json` or `pyproject.toml`); a missing or non-project
directory SHALL fail the command before anything is written or deployed.

#### Scenario: A missing project fails before anything is written

- **WHEN** `--project` names a directory that does not exist, or that is not
  an AgentCore project
- **THEN** the command fails naming the directory, and nothing is written
  or deployed

### Requirement: The deploy takes the fleet file and the model

The command SHALL take `--fleet <path>` (default `./fleet.yaml`), the fleet
file whose gateway the harness carries — the file SHALL name a `gateway`
section with a URL carrying a scheme, and a file that does not SHALL fail
the command naming the fix — and `--model <alias>`, the model alias the
harness asks the gateway for, the served name of the model the fleet serves,
required unless harness.yaml's `model` names it.

#### Scenario: A fleet file naming no gateway fails before anything is written

- **WHEN** the fleet file names no `gateway` section, or names one whose
  URL carries no scheme
- **THEN** the command fails naming the file and the fix, and nothing is
  written or deployed

### Requirement: The deploy carries the harness's prompt, skills and limits

The command SHALL take `--instructions <text>` (optional), the system prompt
the harness carries; `--skills <json>` (optional), a JSON string of skill
sources; and `--max-iterations <n>`, `--max-tokens <n>` and
`--timeout-seconds <n>` (optional), the per-invocation limits the harness
carries — each resolved from harness.yaml's own field where the flag is not
given.

#### Scenario: The resolved prompt, skills and limits are carried

- **WHEN** the deploy resolves an instructions text, skills or
  per-invocation limits, from a flag or harness.yaml
- **THEN** the harness is added carrying them

### Requirement: The deploy carries the harness's memory

`--memory on|off` (optional) sets the harness's agent memory: `on` uses the
service-managed memory — `{"mode":"managed"}`, the configuration the CLI
scaffolds by default; `off` disables it — `{"mode":"disabled"}`, so the
harness runs stateless. A value other than `on` or `off` SHALL fail the
command naming the two values. The setting is resolved from harness.yaml's
`memory` where the flag is not given, `on` where neither says.

#### Scenario: The memory setting is carried by the harness

- **WHEN** the user runs `spinloop runtime deploy` with `--memory off`
- **THEN** the harness is added carrying `--memory {"mode":"disabled"}`, so it
  runs stateless; with `--memory on` (or no `--memory`) the harness is added
  carrying `--memory {"mode":"managed"}`

#### Scenario: An invalid memory value fails before anything is written

- **WHEN** `--memory` names a value other than `on` or `off`
- **THEN** the command fails naming the two values, and the credential
  provider is not created and nothing is deployed

### Requirement: The gateway's token is resolved from the fleet file

The command SHALL load the fleet file, resolve the gateway's URL and token —
the variable the section names, read from the environment first, then the
`.env` beside the file — and fail naming the variable where it is set
nowhere.

#### Scenario: A token set nowhere fails before anything is written

- **WHEN** the variable the gateway section names is set nowhere — neither
  in the environment nor in the `.env` beside the file
- **THEN** the command fails naming the variable, and nothing is written or
  deployed

### Requirement: The gateway's credential provider is created or refreshed

The command SHALL create the API key credential provider the gateway's token
lives in — `agentcore identity api-key-credential-provider create
--name <harness>-gateway --api-key -`, with the token piped to the CLI on
stdin — or, where one already exists, refresh its secret with
`agentcore identity api-key-credential-provider update --name
<harness>-gateway --api-key -`. Its name — the harness name with underscores
replaced by hyphens, plus `-gateway` — fits the Harness resource's ARN
pattern.

#### Scenario: An existing credential provider is refreshed, not created

- **WHEN** the credential provider already exists in the project
- **THEN** the provider is refreshed via the CLI's update, the harness is
  added carrying its ARN, and no create is made

### Requirement: A new harness is added with the gateway as its model endpoint

Where the project carries no harness of the same name, the command SHALL run
`agentcore add harness` in the project with the harness name, the lite_llm
model config (`{"provider":"lite_llm","modelId":"<alias>","apiBase":"<gateway-url>/v1",
"apiKeyArn":"<provider-arn>"}`), the memory config, the system prompt and any
optional skills and limits — the CLI writes `app/<name>/harness.yaml` +
`system-prompt.md` and registers the harness in `agentcore.json`.

#### Scenario: The added harness carries the gateway as its model endpoint

- **WHEN** the project carries no harness of the name and the deploy adds one
- **THEN** the harness's lite_llm model config points at the gateway's
  address plus `/v1`, under the credential provider's ARN

### Requirement: An existing harness is updated in place

Where the project already carries a harness of the same name, the command
SHALL update it in place — the flow AWS documents for changing a deployed
project harness: the scaffold spinloop generated
(`app/<name>/harness.yaml`, and `system-prompt.md` where the deploy resolved
a system prompt) is rewritten from the resolved configuration, carrying a
header marking it as managed by spinloop; the registry entry in
`agentcore.json` is untouched; the CLI is never asked to add or remove the
harness.

#### Scenario: A redeploy updates an existing harness in place

- **WHEN** the user runs `spinloop runtime deploy` and the project already
  carries a harness of the same name
- **THEN** the scaffold spinloop generated (`app/<name>/harness.yaml`, and
  `system-prompt.md` where the deploy resolved a system prompt) is rewritten
  from the resolved configuration, the harness's registry entry in
  `agentcore.json` is untouched, the CLI is never asked to add or remove the
  harness, and `agentcore deploy` reconciles the change

#### Scenario: The regenerated scaffold is marked as managed

- **WHEN** a redeploy rewrites `app/<name>/harness.yaml`
- **THEN** the scaffold carries a header marking it as managed by spinloop,
  regenerated on every deploy, and not to be edited

### Requirement: The deploy runs and reports

The command SHALL then run `agentcore deploy` in the project. The command
SHALL report the deployed harness's name, the gateway it carries, how the
dispatcher invokes it, and the harness's ARN where available.

#### Scenario: The deployed harness is reported

- **WHEN** the deploy succeeds
- **THEN** the command reports the deployed harness's name, the gateway it
  carries, how the dispatcher invokes it, and the harness's ARN where
  available

### Requirement: The token is never on a command line or in the arguments

`spinloop runtime deploy` SHALL pass the gateway's token to the CLI only on
stdin, never as an argument — the CLI reads `--api-key -` from stdin. The
token SHALL never appear in the arguments, the output, or any file spinloop
writes.

#### Scenario: The token is piped on stdin

- **WHEN** the credential provider is created or refreshed for deployment
- **THEN** the CLI's invocation carries `--api-key -`, and the gateway's
  token is piped to the CLI's stdin — never passed as a flag value

### Requirement: Deployment never creates a project or writes credentials

`spinloop runtime deploy` SHALL NOT create a project, a harness, a
runtime, or a resource of any kind in the AWS account — the operator
creates the project with the AgentCore CLI first. The command SHALL NOT
write credentials into the project or the wrapper: the managed harness uses
the execution role the CLI provisions, and the gateway's token is piped to
the CLI on stdin, never written by spinloop.

#### Scenario: A project is not created

- **WHEN** the user runs `spinloop runtime deploy --project ./MyAgent
  --name strands --fleet ./fleet.yaml --model ...`
- **THEN** the command never runs `agentcore create` or any other project
  or resource creation

#### Scenario: No credentials are written

- **WHEN** the credential provider is created or refreshed for deployment
- **THEN** the command never passes an API key, a bearer token, or a
  credential of any kind as an argument, and the harness.yaml it produces
  carries no key
