# Spec Delta

## MODIFIED Requirements

### Requirement: Custom runtime configuration

`factory.yaml` and its flags SHALL configure the custom runtime project,
runtime name, model and gateway endpoint, `prompt`, workspace and
per-invocation limits. Managed harness configuration, including
`dispatch-agentcore-harness`, SHALL be refused as unknown rather than aliased;
`dispatch: agentcore` selects the custom runtime. The old `instructions`
configuration field and deployment flag SHALL NOT be accepted as aliases for
`prompt`.

#### Scenario: Custom runtime configuration is resolved
- **WHEN** the operator supplies the custom runtime project, name, model and gateway settings
- **THEN** deployment and dispatch use those values field by field

#### Scenario: The old configuration field is refused
- **WHEN** factory.yaml carries `instructions` instead of `prompt` for the custom runtime
- **THEN** the command fails naming the old field and the `prompt` replacement

#### Scenario: Managed configuration is not silently accepted
- **WHEN** factory.yaml carries removed managed harness configuration such as `dispatch-agentcore-harness`
- **THEN** the command fails naming the custom runtime configuration instead of invoking a managed harness

## ADDED Requirements

### Requirement: Deterministic steps use the dispatch environment

A workflow step with `run` SHALL execute through the selected dispatch backend
in the item's workspace, using the existing process, container, supervisor or
custom-runtime lifecycle, logs and stop fencing. Startup and shutdown scripts
SHALL apply where the backend applies them to agent steps.

#### Scenario: Bare shell steps use the host workspace
- **WHEN** a bare workflow step carries a multiline `run`
- **THEN** its commands run in the item's workspace with the metadata environment and lifecycle scripts, and stopping the step stops its process group

#### Scenario: Docker shell steps use the container workspace
- **WHEN** a Docker workflow step carries a multiline `run`
- **THEN** its commands run in the mounted container workspace with the metadata environment and lifecycle wrappers, and stopping the step stops the container

#### Scenario: Fargate shell steps use the supervisor
- **WHEN** a Fargate workflow step carries a multiline `run`
- **THEN** the supervisor executes the commands with the S3 workspace contract and durable logs, and aborts them through the ECS task lifecycle

#### Scenario: AgentCore shell steps use the custom runtime
- **WHEN** an AgentCore workflow step carries a multiline `run`
- **THEN** the custom runtime executes the commands in its staged workspace after the same execution claim and reports completion through the factory API

#### Scenario: An unisolated AgentCore runtime refuses a shell step
- **WHEN** the runtime is neither root nor able to create a Linux user/PID/mount namespace with `unshare` and drop its capabilities with `setpriv`
- **THEN** it refuses the step with redeploy/isolation guidance instead of executing a same-UID shell that could read supervisor credentials through `/proc` or reverse its mount protection

#### Scenario: A shell cannot replace the workspace root
- **WHEN** a shell step renames its workspace root or replaces it with a symbolic link
- **THEN** the backend refuses the workspace commit instead of reading or archiving a tree outside the staged workspace

### Requirement: Shell steps receive only non-secret metadata

Shell steps SHALL receive `SPINLOOP_WORKFLOW`, `SPINLOOP_STEP`,
`SPINLOOP_ITEM_ID`, `SPINLOOP_WORKSPACE`, `SPINLOOP_STEP_INDEX` (1-based),
`SPINLOOP_STEP_COUNT`, and `SPINLOOP_DISPATCH`. They SHALL NOT receive
credentials, tokens, AWS or factory secrets, harness configuration, or an
unfiltered factory or process environment.

#### Scenario: Workflow metadata is available to commands
- **WHEN** a shell step runs in workflow `release`, step `create-pr`, item `pr-1`, step 2 of 3, under Docker
- **THEN** the command environment carries the corresponding workflow, step, item, workspace, index, count and dispatch values

#### Scenario: Credentials are not forwarded
- **WHEN** the factory or backend environment contains provider, gateway, AWS or factory credentials
- **THEN** the shell step receives none of those values or an unfiltered copy of that environment
