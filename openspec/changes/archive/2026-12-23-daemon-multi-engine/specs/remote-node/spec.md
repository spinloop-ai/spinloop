# Spec Delta

## ADDED Requirements

### Requirement: Cloud nodes adapt daemon engine instances
A cloud-node fleet adapter SHALL read and drive the daemon engine instances on its EC2 host through the instance-scoped control API. It SHALL preserve explicit instance selection for status, metrics, logs, and stop, and SHALL NOT confuse an EC2 instance ID with a daemon engine `instanceId`.

#### Scenario: EC2 and engine IDs remain distinct
- **WHEN** a cloud node reports its EC2 instance and daemon engine instances
- **THEN** each identifier remains in its own field and no daemon operation uses the EC2 ID as an engine instance ID

#### Scenario: A cloud node observes multiple engines
- **WHEN** the daemon on a cloud host has two engine instances
- **THEN** the adapter can select either instance explicitly and does not merge their status or metrics

### Requirement: Remote gateway consumers use the same instance contract
The Lambda-hosted gateway and its node consumers SHALL use the instance-scoped daemon API with the same all-instance matching, explicit selection, and single-instance proxy behaviour as the foreground gateway.

#### Scenario: Lambda routing selects one engine
- **WHEN** the Lambda gateway routes a request to a node with multiple instances
- **THEN** it selects and proxies to exactly one instance without aggregation or post-proxy retry
