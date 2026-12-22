# Spec Delta

## MODIFIED Requirements

### Requirement: The factory creates no table and no bucket

The factory run SHALL create no table and no bucket. The table — keys `ns` and `k`, both strings — and the logs bucket SHALL be the operator's to stand up and to grant, except that `spinloop factory deploy` SHALL provision missing hosted-state resources as part of its plan. A startup whose table does not answer or cannot be read and written, or whose bucket refuses the probe, SHALL fail naming the thing and the fix. The run SHALL create nothing.

#### Scenario: An absent table says what to stand up

- **WHEN** the named table does not exist
- **THEN** the command fails naming the table and the key shape
  (`ns`/`k`, both strings), and no table is created

#### Scenario: Other faults stay themselves

- **WHEN** a table call fails for a reason other than the table being
  absent or refusing the identity
- **THEN** the failure carries that reason, and the run does not claim
  the table is missing

#### Scenario: Deploy provisions missing hosted-state resources

- **WHEN** `spinloop factory deploy` names a hosted namespace whose table
  and log bucket are absent
- **THEN** the deploy plan includes them and the deployment creates them
  with the required shape, while every factory run still creates nothing

#### Scenario: Deploy does not replace an incompatible table

- **WHEN** the named table exists with a different key shape
- **THEN** deployment fails naming the table and the required shape and
  leaves the existing table untouched

## ADDED Requirements

### Requirement: The hosted outbox is durable dispatch intent

Hosted factory mutations SHALL write an outbox row in the same DynamoDB table
and namespace as the item or state change, in one transaction. The row SHALL
use string `ns` and `k` keys, with `k` beginning `outbox#`, and SHALL carry the
item id, attempt id, operation, dispatch state and timestamps. The item's state
row SHALL carry the active attempt identity for fencing. The transaction SHALL
complete before the API returns `202 Accepted`.

#### Scenario: An accepted mutation commits its dispatch intent

- **WHEN** the hosted API accepts an add, remove, retry, abort or priority change
- **THEN** the item or state change and its outbox row or removal fence commit
  together and the caller receives `202 Accepted`

#### Scenario: A late dispatch cannot start after removal

- **WHEN** a dispatch event for a removed item is delivered after the removal
  transaction
- **THEN** the durable removal fence prevents a harness from starting

### Requirement: The outbox stream is a fast path

DynamoDB Streams SHALL carry item and attempt ids to the dispatch pipe, but
SHALL NOT be the sole recovery record. Duplicate delivery SHALL be safe through
idempotent execution and per-item fencing or leases.

#### Scenario: A stream event is not the only recovery record

- **WHEN** a dispatch event is missing or arrives after stream retention
- **THEN** the outbox row remains available for the separate reconciler
  follow-up, and duplicate dispatch does not duplicate execution
