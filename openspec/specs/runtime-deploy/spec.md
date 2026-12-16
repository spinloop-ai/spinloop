# runtime-deploy Specification

## Purpose

Deploy the strands harness onto an existing AWS Bedrock AgentCore project in
an AWS account, via the AgentCore CLI's managed-harness approach, so the
dispatcher can run items on the deployed harness.

## Requirements

### Requirement: The runtime command group

`spinloop runtime` SHALL be a command group that does nothing on its own: a
bare `spinloop runtime`, and any invocation whose first word is not one of
its subcommands, SHALL show the group's help or fail with the
unknown-command error naming them. Its subcommands SHALL be:

- `init` — create factory.yaml and print the getting-started instructions.
- `deploy` — deploy the strands harness into an existing AgentCore project.
- `status` — report the deployed harness's state.

#### Scenario: A bare runtime shows help and deploys nothing

- **WHEN** the user runs `spinloop runtime` with no other words
- **THEN** the group's help is shown and nothing is deployed

### Requirement: runtime init

`spinloop runtime init` SHALL create `factory.yaml` in the working
directory — the config both `spinloop runtime deploy` and
`spinloop factory` read — carrying commented examples of the harness
options, and SHALL create `workflows.yaml` beside it carrying a
commented workflow example. The command SHALL NOT deploy anything or
invoke the AgentCore CLI.

#### Scenario: init creates factory.yaml

- **WHEN** the user runs `spinloop runtime init` in a directory with no
  factory.yaml
- **THEN** factory.yaml is created — parsing as a factory.yaml, with the
  agentcore flow active, the other harness options commented examples,
  and no `workflows` section — and workflows.yaml is created beside it,
  holding a commented design/implement/review workflow example the first
  item can uncomment

#### Scenario: init deploys nothing

- **WHEN** the user runs `spinloop runtime init`
- **THEN** nothing is deployed and the AgentCore CLI is never invoked

### Requirement: runtime init prints the getting-started instructions

The command SHALL then print the instructions for getting started with the
runtime backend: the AgentCore CLI commands to run (install the CLI, create
an empty project scaffold), the fleet gateway the harness carries as its
model endpoint, the deploy that puts the harness in the project, the command
that checks the deployment, and the factory command that runs items on the
deployed harness.

#### Scenario: init prints the getting-started instructions

- **WHEN** the user runs `spinloop runtime init`
- **THEN** the instructions are printed, naming the CLI commands to run, the
  gateway deploy, the harness deploy, `spinloop runtime status`, and the
  dispatch

### Requirement: An existing factory.yaml is refused unless --force

A `factory.yaml` that already exists SHALL be refused, naming `--force`;
`--force` SHALL replace it, and replacing it rewrites the
`workflows.yaml` the command stands beside it.

#### Scenario: An existing factory.yaml is refused

- **WHEN** the user runs `spinloop runtime init` and factory.yaml already
  exists
- **THEN** the command fails naming `--force`, and the existing file is
  left untouched

#### Scenario: --force replaces an existing factory.yaml

- **WHEN** the user runs `spinloop runtime init --force` and factory.yaml
  already exists
- **THEN** factory.yaml is replaced with the template, and workflows.yaml
  beside it is written from its template too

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

### Requirement: The deploy's configuration is resolved from factory.yaml

The deploy's configuration SHALL be resolved field by field from
`factory.yaml` — the file `--factory-config` names, else `./factory.yaml` —
a directory with no factory.yaml proceeding on the flags alone. An explicit
flag SHALL win over the file's field.

#### Scenario: The deploy reads factory.yaml where the flags do not

- **WHEN** the user runs `spinloop runtime deploy` with no project, name or
  model given, and factory.yaml — the file `--factory-config` names, else
  `./factory.yaml` — carries `dispatch-agentcore-project`,
  `dispatch-agentcore-harness` and `model`
- **THEN** the deploy runs against the file's project, under the file's
  harness name, carrying the file's model — and the file's memory,
  instructions, skills and limits, where it carries them

#### Scenario: An explicit flag wins over factory.yaml

- **WHEN** the user runs `spinloop runtime deploy` with a flag factory.yaml
  also carries a field for
- **THEN** the flag's value is used, field by field

### Requirement: The deploy takes the project and the harness name

`spinloop runtime deploy` SHALL take `--project <dir>`, the existing
AgentCore project to deploy into, and `--name <harness-name>`, the harness
to add to the project — each required unless factory.yaml's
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
required unless factory.yaml's `model` names it.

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
carries — each resolved from factory.yaml's own field where the flag is not
given.

#### Scenario: The resolved prompt, skills and limits are carried

- **WHEN** the deploy resolves an instructions text, skills or
  per-invocation limits, from a flag or factory.yaml
- **THEN** the harness is added carrying them

### Requirement: The deploy carries the harness's memory

`--memory on|off` (optional) sets the harness's agent memory: `on` uses the
service-managed memory — `{"mode":"managed"}`, the configuration the CLI
scaffolds by default; `off` disables it — `{"mode":"disabled"}`, so the
harness runs stateless. A value other than `on` or `off` SHALL fail the
command naming the two values. The setting is resolved from factory.yaml's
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
  credential of any kind as an argument, and the factory.yaml it produces
  carries no key

### Requirement: The deploy carries the workspace contract

Where factory.yaml's `workspace` section names the S3 store, the system
prompt the deploy builds SHALL carry the workspace contract: the agent
works in the directory its task names. Without the S3 store the prompt
carries no contract.

#### Scenario: The workspace contract rides the prompt

- **WHEN** the deploy resolves a factory.yaml naming an S3 workspace store
- **THEN** the harness's system prompt carries the workspace contract, and
  a deploy without one does not

### Requirement: The init scaffold carries the workspace store

The factory.yaml `spinloop runtime init` creates SHALL name the workspace
store its own active dispatch requires: with `dispatch: agentcore` active,
an active `workspace` section of store `s3` with a bucket placeholder and
`create-if-not-exists: true` — never the local default the command then
refuses. The getting-started instructions SHALL lead the operator to the
bucket the deploy stands up, and to the alternative for identities that
must not create buckets.

#### Scenario: A fresh scaffold runs its own first command

- **WHEN** `spinloop runtime init` creates factory.yaml and the operator
  starts `spinloop factory` reading it
- **THEN** the workspace combination starts: no refusal, because the
  scaffold names `store: s3` where its agentcore dispatch requires it

### Requirement: The deploy checks the workspace bucket before deploying

Where the resolved store is `s3`, `spinloop runtime deploy` SHALL check
the named bucket exists before it stands up anything else. Where the
bucket is missing it SHALL create it in the region the credential chain
resolved — the deploy is the only command in spinloop that creates a
bucket — only where the `workspace` section says
`create-if-not-exists: true`, and refuse naming both fixes where it does
not. A bucket that refuses inspection but permits reads and writes SHALL
pass the check.

#### Scenario: Deploy creates where the file said

- **WHEN** `spinloop runtime deploy` finds the bucket missing and
  `create-if-not-exists: true`
- **THEN** it creates the bucket in the region the chain resolved and
  proceeds, narrating the creation with the versioning hint

#### Scenario: Default creates nothing

- **WHEN** a deploy finds the bucket missing and the file says nothing
- **THEN** the deploy fails naming the bucket and both fixes, having
  stood up nothing — no provider, no harness

### Requirement: runtime status

`spinloop runtime status` SHALL report the deployment of the AgentCore
harness it resolves: the project, the harness name, the deployment target,
the region, and the harness's deployment state and ARN, read live from the
AgentCore CLI. It SHALL resolve the project and the harness name the way
`runtime deploy` does — a flag wins, then `factory.yaml`, then a failure
naming the missing flag and the `factory.yaml` field.

#### Scenario: A deployed harness is reported

- **WHEN** the user runs `spinloop runtime status` against a project whose
  harness is deployed
- **THEN** the output names the project, the harness, the target, the region,
  the state and the harness's ARN

#### Scenario: Nothing names the project

- **WHEN** the user runs `spinloop runtime status` with no `--project` and no
  `factory.yaml` carrying `dispatch-agentcore-project`
- **THEN** the command fails naming `--project` and the `factory.yaml` field

#### Scenario: A harness the project does not carry fails naming the deploy

- **WHEN** the user runs `spinloop runtime status` for a harness the project
  does not carry
- **THEN** the command fails naming `spinloop runtime deploy`

### Requirement: Status prints the harness's model and endpoint

The command SHALL also print the model the harness asks the gateway for and
the gateway endpoint it carries, read from the harness configuration the
deploy wrote into the project. A line whose value the project does not carry
is omitted.

#### Scenario: The model and endpoint the deploy carried

- **WHEN** the user runs `spinloop runtime status` against a project deployed
  by `spinloop runtime deploy`
- **THEN** the output names the model and the gateway endpoint the harness
  carries

#### Scenario: A project spinloop never deployed still reports its state

- **WHEN** the user runs `spinloop runtime status` against a harness whose
  configuration spinloop did not write
- **THEN** the state is still reported and the missing lines are omitted

### Requirement: An unreadable live state still prints what the project carries

Where the AgentCore CLI cannot be run or answers nothing — the CLI is not on
`PATH`, credentials do not resolve, or the project has no deployed stack —
the command SHALL note the reason to stderr and still print the facts the
project carries itself, exiting successfully.

#### Scenario: No AgentCore CLI

- **WHEN** the user runs `spinloop runtime status` with the AgentCore CLI not
  on `PATH`
- **THEN** the reason is noted to stderr and the project's own facts — the
  project, the harness, the model, the endpoint — are still printed

#### Scenario: A registered harness that is not deployed says so

- **WHEN** the user runs `spinloop runtime status` for a harness the project
  carries but has not deployed
- **THEN** the state is reported as not deployed, naming `spinloop runtime
  deploy`, and the command exits successfully

### Requirement: Verbose adds the harness's configuration and the project's resources

With `--verbose`/`-v`, `spinloop runtime status` SHALL also print the
per-invocation limits and the memory setting the deploy resolved, the
credential provider the harness carries as its model endpoint's credential,
and one line per other resource the project deploys with its state. The
credential itself is never printed.

#### Scenario: Verbose adds the configuration and the resources

- **WHEN** the user runs `spinloop runtime status --verbose`
- **THEN** the output also names the memory setting, the iteration, token and
  timeout limits, the credential provider, and every other deployed resource
  with its state

#### Scenario: Plain status omits them

- **WHEN** the user runs `spinloop runtime status` with no `--verbose`
- **THEN** the limits, the credential provider and the other resources are
  not printed
