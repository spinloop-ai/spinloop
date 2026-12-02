# Spec Delta

## MODIFIED Requirements

### Requirement: A node is taken apart on request

`spinloop cloud undeploy` SHALL end a node by destroying the resources
that belong to it alone — its instance, Elastic IP address, security group,
API-key secret, daemon-token secret, schedules, and stored deploy
configuration — so no allocated
address, open port, secret, or schedule survives a node nobody means to
use again. It SHALL leave the plane's shared resources and every other
node untouched, and it SHALL report what it released. An undeployed
node SHALL deploy again as one, with no residue of the earlier one
holding its name or address.

#### Scenario: Everything node-owned is released

- **WHEN** a node with an instance, an address, a key, a schedule and a
  deploy config is undeployed
- **THEN** the instance is terminated, the address released, the security group
  deleted, the secrets deleted, the schedules removed, and the deploy config
  deleted

#### Scenario: Other nodes are untouched

- **WHEN** one node on a plane holding three is undeployed
- **THEN** the other two keep their addresses, keys and schedules, and the
  plane's shared resources remain

#### Scenario: An unknown node is reported as unknown

- **WHEN** `spinloop cloud undeploy --node ghost` names a node the plane
  does not hold
- **THEN** the command fails saying no such node is deployed on that
  plane, and destroys nothing

#### Scenario: The name is free again

- **WHEN** a node is undeployed and that name is then deployed
- **THEN** it deploys as a fresh node, needing its own ingress, and does
  not inherit the earlier deploy config, key, or security group
