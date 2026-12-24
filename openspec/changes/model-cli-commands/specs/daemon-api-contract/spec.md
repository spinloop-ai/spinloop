# Spec Delta

## MODIFIED Requirements

### Requirement: Alias routes are in the published contract
The OpenAPI description SHALL cover `GET /v1/aliases`, `GET /v1/aliases/{alias}`, and `POST /v1/aliases/{alias}/start`, including authentication, request bodies where applicable, successful responses, error responses, and response schemas.

#### Scenario: Alias routes are described
- **WHEN** a consumer reads the daemon OpenAPI description
- **THEN** all alias routes and their authentication and response schemas are present

#### Scenario: Alias route drift fails verification
- **WHEN** an alias route is added without its OpenAPI description or response schema
- **THEN** the contract test fails and names the route or field that disagrees

### Requirement: Alias contract schemas exclude credentials
The alias list, metadata, and start schemas SHALL describe only non-secret deployment and instance fields, SHALL NOT define credential values or credential-bearing source URLs as returned fields, and SHALL use sanitised error responses. Remote alias operations SHALL document TLS and bearer authentication requirements. Other control API routes retain the `daemon-multi-engine` transport and authentication behaviour; optional daemon TLS is tracked in spinloop#368.

#### Scenario: Metadata schema is safe
- **WHEN** a client generates or validates alias metadata from the contract
- **THEN** no credential value or credential-bearing URL field is part of the response schema

#### Scenario: Remote security is documented
- **WHEN** a remote client reads the alias route contract
- **THEN** TLS and bearer authentication are required and documented before use
