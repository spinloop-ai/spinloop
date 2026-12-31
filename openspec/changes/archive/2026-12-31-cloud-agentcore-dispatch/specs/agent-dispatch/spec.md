# Spec Delta

## MODIFIED Requirements

### Requirement: The custom AgentCore runtime backend

`agentcore` SHALL run each admitted item on the spinloop-deployed AgentCore Runtime V2 using the custom agent and its own tools. It SHALL use the runtime ARN, region and deployment target recorded by `spinloop factory deploy`, not a managed harness ARN.

#### Scenario: An item runs on the custom runtime
- **WHEN** the run admits an item under `agentcore`
- **THEN** the item runs on the deployed custom AgentCore Runtime V2 with its own agent loop and tools

#### Scenario: A missing runtime deployment fails before admission
- **WHEN** the custom runtime project has no recorded deployment
- **THEN** the command fails naming the project and the `factory deploy` fix before working an item
