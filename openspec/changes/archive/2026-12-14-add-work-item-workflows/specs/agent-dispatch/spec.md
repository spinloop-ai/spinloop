# Spec Delta

## MODIFIED Requirements

### Requirement: An agentcore item runs as one invocation

Each admitted item SHALL run as one `InvokeHarness` on the data plane per
step it runs: the step's instructions as the prompt — the item's, where it
names no workflow — under a fresh session, under the harness's own deployed
configuration. A workflow item runs one invocation per step, in order, one
at a time. The node's model is NOT applied, and the item's workspace is NOT
used as the agent's working directory. The startup and shutdown scripts and
the factory.yaml `env` SHALL NOT apply.

#### Scenario: An item runs on the deployed harness

- **WHEN** the run admits an item under the agentcore backend
- **THEN** the item runs as one `InvokeHarness` with the item's instructions
  as the prompt, under a fresh session, and the invocation's transcript is
  the item's kept log

#### Scenario: A workflow item's steps each invoke the harness

- **WHEN** the run admits an item naming a workflow under the agentcore
  backend
- **THEN** each step runs as its own `InvokeHarness` with that step's
  instructions as the prompt, under a fresh session of its own, and the
  steps run in order, one at a time

### Requirement: The agentcore item's log is the invocation's JSON

Each step's kept output SHALL be the invocation's JSON — the session, how
the agent's turn ended, its usage and latency, and the turn's transcript —
the shape the AgentCore CLI's own invoke renders. The item's kept log — the
one the work list API answers, as the work-workflows capability requires —
shows the steps' invocations' JSON in step order, where the item names a
workflow.

#### Scenario: The kept log is the invocation's JSON

- **WHEN** an item's invocation completes
- **THEN** the item's kept log carries the invocation's JSON: the session,
  how the agent's turn ended, its usage and latency, and the turn's
  transcript

#### Scenario: A workflow item's log shows each step's JSON in order

- **WHEN** a workflow item has run two steps under the agentcore backend
- **THEN** the item's kept log carries the first step's invocation's JSON
  followed by the second's

### Requirement: An item's own copy of its log

Once an admitted item's agent has ended — whatever the outcome — its kept
log SHALL also be carried into the item's own directory, under every backend
alike. This copy is not live: while the agent runs, the item's kept log
beside the items file is the one that streams; for a plain item the copy is
written once, after the agent ends. Where the item names a workflow, the
copy carries the workflow's output in step order, rewritten each time a
step's agent ends.

#### Scenario: The log is copied once the agent ends

- **WHEN** an admitted item naming no workflow's agent ends, under any
  backend
- **THEN** the item's own directory carries a copy of the item's kept log,
  matching it

#### Scenario: A workflow item's copy carries every finished step's output

- **WHEN** a workflow item's first step ends, under any backend
- **THEN** the item's own directory carries a copy of the item's kept log
  holding the first step's output, and after the second step ends the copy
  holds both steps' output in order
