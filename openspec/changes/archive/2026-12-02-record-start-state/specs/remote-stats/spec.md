# Spec Delta

## ADDED Requirements

### Requirement: The stats reply shows a lifecycle in progress

While a start or stop is in progress — a lock held or a lifecycle record fresh — and the instance is absent, stopped or still pending, the stats reply SHALL report the state as `starting` for a start or `stopping` for a stop rather than the instance's own state, so the metrics view and the dashboard report the same lifecycle state as the status view. While the instance is running, the stats reply SHALL report the instance's own state, as it does today. While a lifecycle action is in progress, the stats reply SHALL carry the record's phase, its time written, its nominal retry time and its seed id when one is present, so every client reads the same situation the triggering client sees.

#### Scenario: A capacity-waiting start reads as starting

- **WHEN** the launch was refused for want of capacity, the client is waiting to retry, and a client reads the environment's stats
- **THEN** the reported state is `starting` and the reply carries the phase, the time the record was written and the nominal retry time

#### Scenario: A seeding start carries the seed id

- **WHEN** the start is waiting for the weights to seed and a client reads the environment's stats
- **THEN** the reply carries the seed id

#### Scenario: A running instance reports its own state

- **WHEN** the instance is running
- **THEN** the reported state is the instance's own (`running`)

#### Scenario: A stop reads as stopping

- **WHEN** a stop is in flight and a client reads the environment's stats
- **THEN** the reported state is `stopping`

#### Scenario: No lifecycle action reports the instance's own state

- **WHEN** no start holds the lock and no lifecycle record is fresh
- **THEN** the reported state is the instance's own, and the reply carries no lifecycle fields
