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
