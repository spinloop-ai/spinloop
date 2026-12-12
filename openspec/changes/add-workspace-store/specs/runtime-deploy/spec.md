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
