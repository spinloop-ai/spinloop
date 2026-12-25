# Spec Delta

## ADDED Requirements

### Requirement: Unix socket request caller logging
A request summary for a UDS connection SHALL identify the caller with a fixed transport label such as `unix` and SHALL preserve the existing method, sanitised route, status, duration, response-size, and severity rules. It SHALL NOT log a peer-controlled socket name, bearer token, headers, request or response body, or raw query string.

#### Scenario: UDS summary has a safe caller label
- **WHEN** a control request is served over UDS
- **THEN** its summary identifies the transport as `unix` and retains the existing request-summary fields

#### Scenario: UDS peer details are not disclosed
- **WHEN** a UDS client supplies a peer name or request data containing sensitive text
- **THEN** the summary contains neither that peer name nor any credential or payload
