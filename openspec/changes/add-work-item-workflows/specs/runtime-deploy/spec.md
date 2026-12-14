# runtime-deploy delta

## MODIFIED Requirements

### Requirement: runtime init

`spinloop runtime init` SHALL create `factory.yaml` in the working
directory — the config both `spinloop runtime deploy` and
`spinloop factory` read — carrying commented examples of the harness
options and of a `workflows` section. The command SHALL NOT deploy
anything or invoke the AgentCore CLI.

#### Scenario: init creates factory.yaml

- **WHEN** the user runs `spinloop runtime init` in a directory with no
  factory.yaml
- **THEN** factory.yaml is created — parsing as a factory.yaml, with the
  agentcore flow active, the other harness options commented examples,
  and a commented design/implement/review workflow example the first
  item can uncomment

#### Scenario: init deploys nothing

- **WHEN** the user runs `spinloop runtime init`
- **THEN** nothing is deployed and the AgentCore CLI is never invoked
