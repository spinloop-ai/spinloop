# Spec Delta

## ADDED Requirements

### Requirement: Explicit stop acknowledges a crashed instance
An explicit stop request SHALL acknowledge a crashed engine instance as `stopped`, for both a named `instanceId` and `{ "all": true }`. It SHALL NOT restart the engine or discard its captured log or activity history.

#### Scenario: A named crashed instance is acknowledged
- **WHEN** an engine instance has crashed and a stop request names its `instanceId`
- **THEN** the response and subsequent status report `stopped`, and the captured log remains readable

#### Scenario: Stop all acknowledges crashed instances
- **WHEN** a stop-all request includes a crashed instance
- **THEN** that instance is reported as `stopped` in the stop-all response and subsequent instance list

#### Scenario: The original crash remains diagnosable
- **WHEN** a crashed instance is explicitly stopped
- **THEN** the original crash record and captured output remain available, and a later start requires an explicit start request
