# Spec Delta

## MODIFIED Requirements

### Requirement: Hosted credentials use secret references

The API token and, for Fargate, supervisor environment SHALL use
namespace-scoped Secrets Manager objects; CDK SHALL receive only ARNs with exact
read grants. The supervisor's gateway credential SHALL be staged and read as
`SPINLOOP_GATEWAY_API_TOKEN`, with `OPENAI_API_KEY` as the fallback when that
variable is absent. `SPINLOOP_FACTORY_GATEWAY_TOKEN` SHALL NOT be used. AgentCore
bootstrap SHALL NOT create an unused supervisor secret. Secret values SHALL NOT
enter the staged ZIP or template. Pre-CDK failures SHALL roll back only new
secrets; after CDK deploy starts, secrets SHALL be retained for diagnosis and
retry.

#### Scenario: A token cannot enter the template

- **WHEN** the factory is deployed with API, gateway and provider credentials
- **THEN** the complete synthesized template contains only secret ARNs and no credential values

#### Scenario: The harness cannot inherit supervisor credentials

- **WHEN** a Fargate supervisor launches its harness with AWS task-role, factory secret environment, and `SPINLOOP_GATEWAY_API_TOKEN` present
- **THEN** the child receives no AWS credential/metadata, factory secret/entrypoint variables, or `SPINLOOP_GATEWAY_API_TOKEN`, and has EC2 metadata credential lookup disabled

#### Scenario: The supervisor uses the gateway fallback

- **WHEN** a Fargate supervisor starts with `SPINLOOP_GATEWAY_API_TOKEN` absent and `OPENAI_API_KEY` set
- **THEN** the supervisor uses the `OPENAI_API_KEY` value as its gateway credential

#### Scenario: A failed CDK deploy preserves secrets

- **WHEN** CDK deploy is attempted but fails after new secret objects are created
- **THEN** those secrets remain available for diagnosis and retry because a partial stack may reference them
