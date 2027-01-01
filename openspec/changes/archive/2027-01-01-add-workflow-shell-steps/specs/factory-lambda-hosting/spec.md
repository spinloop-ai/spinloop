# Spec Delta

## MODIFIED Requirements

### Requirement: Dispatch starts item supervisors

DynamoDB outbox changes SHALL flow through DynamoDB Streams and an EventBridge Pipe to start the selected ECS Fargate or AgentCore dispatcher. The pipe SHALL pass only the attempt ID; each dispatcher SHALL read the full durable row. Fargate supervisors SHALL own the step's agent or shell output, workspace mirror-in/sync-back and conditional state updates. The API Lambda SHALL NOT run the foreground loop or launch local subprocesses.

#### Scenario: One dispatch starts one supervisor
- **WHEN** an outbox record names an eligible item or step
- **THEN** the pipe starts an ECS Fargate supervisor and the API does not start a loop or local agent

#### Scenario: One AgentCore dispatch starts one dispatcher
- **WHEN** an outbox record names an eligible AgentCore attempt
- **THEN** the pipe starts one AgentCore dispatcher and the API does not start a loop or local agent

#### Scenario: A second attempt is refused by fencing
- **WHEN** another attempt holds the item's dispatch claim when a supervisor opens
- **THEN** the supervisor fails naming the holder and works no item

#### Scenario: Duplicate AgentCore delivery is fenced
- **WHEN** two dispatcher deliveries name the same AgentCore attempt
- **THEN** only the delivery that wins the conditional invocation claim calls `InvokeAgentRuntime`

#### Scenario: AgentCore abort control is dispatched
- **WHEN** a pending async abort-control row names an AgentCore attempt
- **THEN** the pipe starts the dispatcher for exact-session stop and durable confirmation

#### Scenario: A clean workflow step dispatches the next step
- **WHEN** a supervisor finishes a workflow step successfully
- **THEN** the next step's dispatch intent is committed with the step completion and runs with that step's effective input

#### Scenario: A shell workflow step runs in its supervisor
- **WHEN** an outbox record names a workflow step carrying multiline `run`
- **THEN** the Fargate supervisor executes the commands with the S3 workspace contract and keeps their output

#### Scenario: An agent launch cannot hide a shell behind an exec wrapper
- **WHEN** a durable agent launch uses `env`, another exec wrapper, or a busybox applet to reach a shell interpreter
- **THEN** the supervisor refuses the ambiguous command instead of selecting the credential-bearing harness environment

#### Scenario: Hosted workflow logs retain every attempt
- **WHEN** a workflow step is aborted or retried and its step is pending again
- **THEN** the durable item log assembles the canonical log and all attempt-specific objects in step and attempt order, including the pending step's earlier output, with legacy fixed-key objects as fallback

#### Scenario: An interrupted supervisor preserves recovery information
- **WHEN** a supervisor is interrupted while an item is in flight
- **THEN** the durable record and outbox claim remain running with their session id and workflow step progress intact, no terminal completion is written, and the next opener applies the existing interrupted-item recovery rule

### Requirement: Hosted supervisors fence attempts

A hosted supervisor SHALL record its ECS task ARN in the dispatch intent before
starting the harness or shell command. An abort intent SHALL carry the target attempt and task
ARN. The item record SHALL carry the active attempt identity. State claim and
completion SHALL be conditional on both that identity and the attempt's outbox
claim, so a duplicate delivery, a distinct concurrent attempt or a late
completion cannot start or overwrite work twice.

#### Scenario: Duplicate delivery does not run the harness twice
- **WHEN** two supervisors receive the same pending dispatch intent
- **THEN** only the attempt that wins the conditional claim executes the agent or shell step

#### Scenario: A duplicate shell delivery does not repeat commands
- **WHEN** two supervisors receive the same pending `run` step intent
- **THEN** only the winning attempt executes the commands, and the other performs no workspace or command side effects

#### Scenario: An abort fences the original attempt
- **WHEN** an abort stops the target ECS task and `DescribeTasks` observes `STOPPED` before its dispatch is marked aborted
- **THEN** a late completion cannot overwrite the item's backlog state

#### Scenario: An ambiguous abort is refused without losing recovery
- **WHEN** another non-terminal dispatch exists for the item
- **THEN** the API refuses a new abort before changing its record, marker or outbox, and the supervisor does not stop a task, consume the marker or create a replacement behind the other attempt

#### Scenario: A legacy ambiguous abort remains retryable
- **WHEN** an already-written abort finds another running dispatch
- **THEN** the target is fenced and the control intent and marker remain pending for later recovery, without stopping or requeueing
