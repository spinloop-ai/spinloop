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

### Requirement: AgentCore receives context through its attempt workspace
AgentCore dispatch SHALL provide selected context as an attempt-scoped workspace bundle that the runtime extracts into its attempt workspace and SHALL NOT depend on the factory host's local Git cache. The runtime SHALL load selected skills before invoking the agent.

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
