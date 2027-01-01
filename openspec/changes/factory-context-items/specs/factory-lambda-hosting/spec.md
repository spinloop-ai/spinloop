# Spec Delta

## ADDED Requirements

### Requirement: Hosted deployment stages context configuration and assets
`spinloop factory deploy` SHALL stage `context.yaml` and the context assets required by hosted workflows under sanitized configuration or an immutable shared artifact store, and SHALL make them available to the hosted API and Fargate supervisors. Hosted execution SHALL NOT rely on the operator's machine-local Git cache.

#### Scenario: Context configuration is staged
- **WHEN** hosted deployment uses a workflow with selected context
- **THEN** context.yaml and the required context assets are staged for the API and supervisors

#### Scenario: A missing context source stops deployment
- **WHEN** a required context asset cannot be staged or fetched
- **THEN** deployment fails before changing hosted resources, naming the context ID and source

#### Scenario: A cold hosted start needs no local Git cache
- **WHEN** a hosted supervisor starts on a fresh host without the operator's Git cache
- **THEN** it uses the staged or immutable remote context source

### Requirement: Hosted supervisors materialise context after workspace mirror-in
Each hosted supervisor SHALL materialise the attempt's selected context after S3 workspace mirror-in and before startup or harness execution, and SHALL exclude context from workspace sync-back.

#### Scenario: A Fargate harness receives context
- **WHEN** a hosted workflow attempt launches with selected context
- **THEN** the harness sees the context in its attempt workspace before startup

#### Scenario: A hosted retry receives context
- **WHEN** a hosted attempt is retried after workspace mirror-in
- **THEN** the selected context is materialised again before the harness starts

#### Scenario: Hosted context is not saved as user work
- **WHEN** a hosted attempt finishes successfully
- **THEN** the synced workspace snapshot does not acquire factory-owned context files

### Requirement: Hosted context staging excludes secrets
Hosted context staging SHALL NOT include factory or gateway tokens, AWS credentials, operator credential files, or credential-bearing source coordinates. Synthesized templates and staged packages SHALL contain only non-secret references.

#### Scenario: Environment tokens do not enter context assets
- **WHEN** hosted deployment stages context while factory and gateway tokens are supplied through the environment
- **THEN** neither token value appears in the ZIP, context assets, or synthesized template

#### Scenario: A credential-bearing context source is refused
- **WHEN** a context source embeds a credential
- **THEN** deployment fails before staging or provisioning, naming the context ID and source
