# Spec Delta

## ADDED Requirements

### Requirement: The stats reply shows a start in progress

While a start is in progress — a lock held or a start's record fresh — and the instance is absent, stopped or still pending, the stats reply SHALL report the state as `starting` rather than the instance's own state, so the metrics view and the dashboard report the same start state as the status view. While the instance is running, the stats reply SHALL report the instance's own state, as it does today.

#### Scenario: A capacity-waiting start reads as starting

- **WHEN** the launch was refused for want of capacity, the client is waiting to retry, and a client reads the environment's stats
- **THEN** the reported state is `starting`

#### Scenario: A running instance reports its own state

- **WHEN** the instance is running
- **THEN** the reported state is the instance's own (`running`)
