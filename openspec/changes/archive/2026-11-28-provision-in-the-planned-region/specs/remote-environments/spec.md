# Spec Delta

## MODIFIED Requirements

### Requirement: Listing nodes

`spinloop cloud ls` SHALL print every node deployed on the resolved
plane with its deployer, what it serves, its address and its state, rather than
what this machine has recorded. With no nodes on the plane it SHALL say
so plainly rather than printing nothing. Where the plane cannot be resolved or
reached it SHALL fail naming where it looked rather than printing a partial
list.

#### Scenario: Listing shows each node

- **WHEN** two nodes are deployed on the plane and the user runs
  `spinloop cloud ls`
- **THEN** both are listed with their deployer, what they serve, their address
  and their state

#### Scenario: A node deployed elsewhere is listed

- **WHEN** a node deployed by another operator is on the plane and the
  user runs `spinloop cloud ls`
- **THEN** it is listed like any other, credited to its deployer

#### Scenario: A missing configuration is marked, not fatal

- **WHEN** a node is deployed but the plane cannot report its state or
  address — its instance was terminated mid-read, or its daemon is unreachable
- **THEN** that node is listed with a marker where the readings are
  missing, and the command still succeeds

#### Scenario: No nodes on the plane

- **WHEN** the plane holds no nodes and the user runs `spinloop cloud ls`
- **THEN** the command says there are none, rather than printing empty output

#### Scenario: An unreadable plane is not an empty one

- **WHEN** `spinloop cloud ls` runs where the plane cannot be reached
- **THEN** the command fails naming where it looked, and prints no list

#### Scenario: No plane in the region searched

- **WHEN** `spinloop cloud ls` runs with a region where the control-plane
  stack is not deployed
- **THEN** the command fails naming the account and region searched and how to
  choose another region, and does not tell the user to re-bootstrap for a
  missing stats endpoint
