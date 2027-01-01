# Spec Delta

## ADDED Requirements

### Requirement: Context is materialised before every backend launch
For bare, Docker, and Fargate dispatch, the factory SHALL materialise selected context repositories under `.spinloop/context/` and skills under `.agents/skills/` in the attempt workspace after workspace mirror-in and before startup or harness execution. Retries and later workflow steps SHALL receive the selected context without syncing it back as user work.

#### Scenario: A bare harness sees the context
- **WHEN** a workflow item launches under the bare backend with selected context
- **THEN** the harness working directory contains the context repository and selected skills

#### Scenario: A container harness sees the same context
- **WHEN** a workflow item launches under Docker or Fargate with selected context
- **THEN** the mounted attempt workspace contains the same context before the harness starts

#### Scenario: A retry receives context again
- **WHEN** an attempt is retried after its workspace is mirrored
- **THEN** the selected context is materialised before startup or harness execution

### Requirement: Harness adapters load selected skills
Each supported one-shot harness SHALL load the selected agentskills.io skills from `.agents/skills/` through its supported discovery mechanism or an equivalent launch-scoped adapter. Prompt text alone SHALL NOT be the only skill delivery mechanism.

#### Scenario: Opencode receives skills
- **WHEN** an opencode launch selects a skill context item
- **THEN** the launch makes that skill available to opencode

#### Scenario: Pi receives skills
- **WHEN** a Pi launch selects a skill context item
- **THEN** the launch makes that skill available to Pi

#### Scenario: Strands receives skills
- **WHEN** a Strands launch selects a skill context item
- **THEN** the launch makes that skill available to the generated Strands agent

#### Scenario: Strands on Fargate receives skills
- **WHEN** a foreground or hosted Fargate Strands launch selects a skill context item
- **THEN** the launch supplies the workspace skill-discovery directory so the generated agent loads the selected skill

### Requirement: AgentCore receives context through its attempt workspace
AgentCore dispatch SHALL provide selected context as an attempt-scoped workspace bundle that the runtime extracts into its attempt workspace and SHALL NOT depend on the factory host's local Git cache. Hosted dispatch SHALL reattach staged assets during replay and invocation, and SHALL preserve that context through workflow recovery. The runtime SHALL load selected skills before invoking the agent.

#### Scenario: A remote runtime sees context repositories
- **WHEN** an AgentCore attempt selects a context repository
- **THEN** the runtime extracts that repository into its attempt workspace without using the factory host's Git cache

#### Scenario: A remote runtime loads skills
- **WHEN** an AgentCore attempt selects a skill context item
- **THEN** the runtime loads the skill before the agent invocation

### Requirement: Context failures do not silently launch without context
An unavailable or invalid selected context SHALL fail the affected attempt before startup or harness execution, naming the context ID and source. The launch SHALL NOT silently continue without the selected context.

#### Scenario: A context repository cannot be fetched
- **WHEN** a selected context repository cannot be fetched or cloned
- **THEN** the affected attempt fails before the harness starts, naming the context ID and source

#### Scenario: A selected skill is invalid
- **WHEN** a selected skill fails agentskills.io validation
- **THEN** the affected attempt fails before the harness starts, naming the skill and fault

#### Scenario: Other backlog items retain their failure policy
- **WHEN** one attempt fails because its context is unavailable
- **THEN** other items continue according to the existing backlog failure policy

### Requirement: Large foreground Fargate launches use an S3 reference
Foreground Fargate launches SHALL inline credential-free launch JSON while the complete ECS override fits 8192 characters. Larger launches SHALL require S3 workspace storage at the attempt-scoped launch key and a version 1 `SPINLOOP_FARGATE_LAUNCH_REF` carrying `bucket`, `prefix`, relative `key`, and SHA-256; the inline variable SHALL be empty. Small launches SHALL not upload, and ambiguous `RunTask` results SHALL NOT delete the object.

#### Scenario: A large valid context uses a small ECS reference
- **WHEN** a foreground launch with valid context makes its complete ECS override exceed 8192 characters
- **THEN** the exact credential-free launch JSON is stored at `<workspace-prefix>/attempts/<url.PathEscape(attemptID)>/launch.json` and the rebuilt ECS override carries only the hashed reference

#### Scenario: A small foreground launch remains inline
- **WHEN** a foreground launch's complete ECS override fits the limit
- **THEN** its launch JSON remains in `SPINLOOP_FARGATE_LAUNCH`, its reference override is empty, and no launch object is uploaded

### Requirement: Referenced Fargate launches are verified and bound
The supervisor SHALL fetch the exact referenced bytes, verify their SHA-256 digest, and reject attempt-key or workspace-destination mismatches before executing the harness.

#### Scenario: A referenced launch cannot be retargeted
- **WHEN** a reference names a different attempt key or workspace destination than the fetched launch
- **THEN** the supervisor refuses it before executing the harness
