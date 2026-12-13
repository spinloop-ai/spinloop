# Spec Delta

## ADDED Requirements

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
an active `workspace` section of store `s3` with a bucket placeholder —
never the local default the command then refuses. The getting-started
instructions SHALL lead the operator to create or point at that bucket
before the first item runs.

#### Scenario: A fresh scaffold runs its own first command

- **WHEN** `spinloop runtime init` creates factory.yaml and the operator
  starts `spinloop factory` reading it
- **THEN** the workspace combination starts: no refusal, because the
  scaffold names `store: s3` where its agentcore dispatch requires it
