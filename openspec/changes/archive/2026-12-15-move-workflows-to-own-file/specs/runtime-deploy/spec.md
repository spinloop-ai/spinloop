# Spec Delta

## MODIFIED Requirements

### Requirement: runtime init

`spinloop runtime init` SHALL create `factory.yaml` in the working
directory — the config both `spinloop runtime deploy` and
`spinloop factory` read — carrying commented examples of the harness
options, and SHALL create `workflows.yaml` beside it carrying a
commented workflow example. The command SHALL NOT deploy anything or
invoke the AgentCore CLI.

#### Scenario: init creates factory.yaml

- **WHEN** the user runs `spinloop runtime init` in a directory with no
  factory.yaml
- **THEN** factory.yaml is created — parsing as a factory.yaml, with the
  agentcore flow active, the other harness options commented examples,
  and no `workflows` section — and workflows.yaml is created beside it,
  holding a commented design/implement/review workflow example the first
  item can uncomment

#### Scenario: init deploys nothing

- **WHEN** the user runs `spinloop runtime init`
- **THEN** nothing is deployed and the AgentCore CLI is never invoked

### Requirement: An existing factory.yaml is refused unless --force

A `factory.yaml` that already exists SHALL be refused, naming `--force`;
`--force` SHALL replace it, and replacing it rewrites the
`workflows.yaml` the command stands beside it.

#### Scenario: An existing factory.yaml is refused

- **WHEN** the user runs `spinloop runtime init` and factory.yaml already
  exists
- **THEN** the command fails naming `--force`, and the existing file is
  left untouched

#### Scenario: --force replaces an existing factory.yaml

- **WHEN** the user runs `spinloop runtime init --force` and factory.yaml
  already exists
- **THEN** factory.yaml is replaced with the template, and workflows.yaml
  beside it is written from its template too
