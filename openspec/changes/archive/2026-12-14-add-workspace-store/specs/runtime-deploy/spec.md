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
