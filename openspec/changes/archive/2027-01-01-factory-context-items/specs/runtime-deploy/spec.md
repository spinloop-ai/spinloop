# Spec Delta

## ADDED Requirements

### Requirement: Custom runtime loads workspace skills
The generated custom AgentCore application SHALL discover agentskills.io skills beneath `.agents/skills/` in the attempt workspace after workspace mirror-in and before `agent.invoke`, and SHALL include their instructions and supported skill tools in the invocation.

#### Scenario: A selected skill is loaded
- **WHEN** an AgentCore attempt's mirrored workspace contains a selected skill
- **THEN** the runtime loads that skill before invoking the agent

#### Scenario: An invalid skill stops the attempt
- **WHEN** a discovered skill has invalid agentskills.io frontmatter or a symlink escape
- **THEN** the runtime fails the attempt before agent invocation, naming the skill and fault

#### Scenario: No skills preserves existing behavior
- **WHEN** an attempt workspace contains no `.agents/skills/` directory
- **THEN** the runtime invokes the agent exactly as it did before context support

### Requirement: Custom runtime context repositories remain confined
The generated runtime SHALL leave materialised context repositories under `.spinloop/context/` in the attempt workspace and SHALL NOT fetch them from the factory host or require operator-local Git credentials. Workspace tools SHALL remain confined to the attempt workspace.

#### Scenario: Context files are readable by workspace tools
- **WHEN** an AgentCore attempt selects a context repository
- **THEN** workspace tools can read that repository beneath `.spinloop/context/`

#### Scenario: A context symlink cannot escape
- **WHEN** a context repository contains a symlink or archive path outside the attempt workspace
- **THEN** the runtime refuses the workspace content rather than reading or writing the external target

#### Scenario: No factory-local Git cache is required
- **WHEN** the runtime receives a context-enabled attempt on a host without the factory's Git cache
- **THEN** it uses the mirrored attempt workspace rather than depending on local cache state

### Requirement: Context delivery preserves invocation compatibility
Context SHALL be delivered through an attempt-scoped workspace bundle. The invocation MAY carry a non-secret bundle location and content hash, but SHALL NOT carry credentials or inline repository contents. An invocation without selected context SHALL continue to use the existing payload and runtime behavior.

#### Scenario: An existing invocation remains valid
- **WHEN** a client invokes the runtime with the existing prompt and attempt fields and no context selection
- **THEN** the invocation is accepted and runs without context

#### Scenario: Context requires no payload credential
- **WHEN** a context-enabled attempt is invoked
- **THEN** the invocation carries only a non-secret bundle location and hash, and the runtime obtains context from that bundle

#### Scenario: An older runtime is not silently used for context
- **WHEN** a context-enabled attempt is sent to a runtime without context-bundle support
- **THEN** dispatch fails with redeployment guidance before invocation

### Requirement: Factory init boilerplate includes context examples
`spinloop factory init <project-name>` SHALL include commented context registry guidance in the generated `factory.yaml` and a commented context-enabled object-form example in the generated `workflows.yaml`. The examples SHALL remain inert, and init SHALL NOT create `context.yaml` or enable context implicitly.

#### Scenario: Init shows context without enabling it
- **WHEN** the operator runs `spinloop factory init myproject` in a directory with no configuration files
- **THEN** both generated files contain context examples, no `context.yaml` is created, and the generated configuration still parses with no active workflows or context selection
