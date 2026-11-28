# agentcore-deploy Specification

## Purpose

Deploy the strands harness onto an existing AWS Bedrock AgentCore project in
an AWS account, via the AgentCore CLI's managed-harness approach, so the
dispatcher can run items on the deployed harness.

## Requirements

### Requirement: The agentcore command group

`spinloop agentcore` SHALL be a command group that does nothing on its own:
a bare `spinloop agentcore`, and any invocation whose first word does not
name one of its subcommands, SHALL show the group's help or fail with the
unknown-command error naming its subcommands — it SHALL NOT deploy anything.
Its subcommands SHALL be:

- `deploy` — deploy the strands harness into an existing AgentCore project.

#### Scenario: A bare agentcore shows help and deploys nothing

- **WHEN** the user runs `spinloop agentcore` with no other words
- **THEN** the group's help is shown and nothing is deployed

### Requirement: agentcore deploy

`spinloop agentcore deploy` SHALL deploy the strands harness into an
existing AgentCore project, via the AgentCore CLI. The command SHALL take:

- `--project <dir>` (required) — the existing AgentCore project to deploy
  into. The command SHALL validate the directory exists and is an AgentCore
  project (it carries `agentcore/agentcore.json` or `pyproject.toml`); a
  missing or non-project directory SHALL fail the command before anything
  is written or deployed.
- `--name <harness-name>` (required) — the name of the harness to add to the
  project.
- `--model <bedrock-model-id>` (required) — the Bedrock model id the harness
  carries (e.g. `global.anthropic.claude-opus-5-5`).
- `--instructions <text>` (optional) — the system prompt the harness carries.
- `--skills <json>` (optional) — a JSON string of skill sources the harness
  carries, passed through to the CLI.
- `--max-iterations <n>` / `--max-tokens <n>` / `--timeout-seconds <n>`
  (optional) — the per-invocation limits the harness carries.

The command SHALL run `agentcore add harness` in the project with the harness
name, the Bedrock model config (`{"provider":"bedrock","modelId": "<model>"}`),
the system prompt and any optional skills and limits — the CLI writes
`app/<name>/harness.yaml` + `system-prompt.md` and registers the harness in
`agentcore.json` — then SHALL run `agentcore deploy` in the project. The
command SHALL report the deployed harness's name, how the dispatcher invokes
it, and the harness's ARN where available.

#### Scenario: The harness is deployed into the project

- **WHEN** the user runs `spinloop agentcore deploy --project ./MyAgent
  --name strands --model global.anthropic.claude-opus-5-5` against an
  existing AgentCore project
- **THEN** the project's harness is added via the CLI and `agentcore deploy`
  runs in the project

#### Scenario: A missing project fails before anything is written

- **WHEN** `--project` names a directory that does not exist, or that is not
  an AgentCore project
- **THEN** the command fails naming the directory, and nothing is written
  or deployed

#### Scenario: The deployed harness is reported

- **WHEN** the deploy succeeds
- **THEN** the command reports the deployed harness's name, how the
  dispatcher invokes it, and the harness's ARN where available

### Requirement: Deployment never creates a project or writes credentials

`spinloop agentcore deploy` SHALL NOT create a project, a harness, a
runtime, or a resource of any kind in the AWS account — the operator
creates the project with the AgentCore CLI first. The command SHALL NOT
write credentials into the project or the wrapper: the managed harness uses
the execution role the CLI provisions, and the Bedrock model path needs no
key.

#### Scenario: A project is not created

- **WHEN** the user runs `spinloop agentcore deploy --project ./MyAgent
  --name strands --model ...`
- **THEN** the command never runs `agentcore create` or any other project
  or resource creation

#### Scenario: No credentials are written

- **WHEN** the harness is added for deployment
- **THEN** the command never passes an API key, a bearer token, or a
  credential of any kind to the CLI, and the harness.yaml it produces carries
  no key
