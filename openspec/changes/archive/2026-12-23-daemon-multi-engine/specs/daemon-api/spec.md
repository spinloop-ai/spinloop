# Spec Delta

## ADDED Requirements

### Requirement: Engine instances are explicitly addressable
The daemon SHALL list every engine instance and expose status, metrics, and logs for one instance at a time under `/v1/engines/{instanceId}`. Each successful start SHALL return its new `instanceId`.

#### Scenario: List and inspect instances
- **WHEN** two starts have created engine instances
- **THEN** `GET /v1/engines` lists both IDs and `GET /v1/engines/{instanceId}` returns the requested instance's status

#### Scenario: Metrics and logs stay with their instance
- **WHEN** metrics or logs are requested for one instance
- **THEN** the response contains only that instance's metrics or captured output

### Requirement: Start requires a deploy config
`POST /v1/start` SHALL require a non-empty deploy-config JSON body and SHALL validate it before allocating an instance. It SHALL NOT use a stored config or stored key as a fallback.

#### Scenario: Empty start is actionable
- **WHEN** a start body is empty or whitespace
- **THEN** the response is 400 and names the required deploy-config body

#### Scenario: Invalid start allocates nothing
- **WHEN** a start body fails validation
- **THEN** no engine instance is created and no config or key is persisted

### Requirement: Stop requires exactly one explicit target
`POST /v1/stop` SHALL accept exactly one non-empty `instanceId` or `{ "all": true }`. It SHALL NOT stop all instances by default and SHALL reject empty, ambiguous, or unknown targets.

#### Scenario: Stop all is explicit
- **WHEN** a stop request carries `{ "all": true }`
- **THEN** every engine instance on that node is stopped

#### Scenario: Empty stop is refused
- **WHEN** a stop request has neither an instance ID nor `all: true`
- **THEN** the response is 400 and no engine is stopped

### Requirement: Singular control routes are retired
The `/v1/status`, `/v1/metrics`, `/v1/logs`, and global `/v1/deploy-config` routes SHALL NOT be served by this alpha API revision.

#### Scenario: Old route is absent
- **WHEN** a caller uses a retired singular or global deploy-config route
- **THEN** the daemon returns 404 and directs the caller to the instance routes

## REMOVED Requirements

### Requirement: Start SHALL accept an optional deploy config
**Reason**: Start now requires a deploy config and creates a distinct instance.
**Migration**: Send the complete deploy config in every `POST /v1/start` body and use the returned `instanceId`.

### Requirement: Deploy config push
**Reason**: Global deploy-config persistence is retired for this alpha revision.
**Migration**: Put the deploy config directly in each start request; do not call `PUT /v1/deploy-config`.

### Requirement: Stop SHALL succeed when nothing is running
**Reason**: Stop now requires an explicit instance or whole-node target.
**Migration**: Send `instanceId`, or `{ "all": true }` when the whole node is intended.

### Requirement: Start carries the engine's key
**Reason**: Stored-key fallback is retired; keys belong only to the start that supplies them.
**Migration**: Supply `engineApiKey` with each start that needs one and never expect a later start to inherit it.
