# fleet-config — Delta

## ADDED Requirements

### Requirement: The node name `gateway` is reserved

A `fleet.yaml` SHALL NOT name a node `gateway`: the name belongs to the fleet's
`gateway` section, and `spinloop logs --node gateway` reads that gateway's
logs, so a node wearing the name would make the name mean two things. A file
that lists a node named `gateway` SHALL fail to parse, and the failure SHALL
name the reservation and the fix — giving the node another name. The
reservation is on the exact name: names that contain it are not refused by it.

#### Scenario: A node named gateway is rejected

- **WHEN** a `fleet.yaml` lists a node named `gateway`
- **THEN** parsing fails with an error naming that the name is reserved for
  the fleet's gateway, and that the node needs another name

#### Scenario: A name containing gateway is not refused by the reservation

- **WHEN** a `fleet.yaml` lists a node named `gateway-box`
- **THEN** parsing succeeds — the reservation covers the exact name `gateway`
