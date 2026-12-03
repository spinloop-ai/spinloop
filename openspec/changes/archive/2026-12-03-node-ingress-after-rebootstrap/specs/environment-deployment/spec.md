# Spec Delta

## MODIFIED Requirements

### Requirement: Per-node allowed ingress

Who may reach a node's instance SHALL be scoped per node. Deploy SHALL take
the allowed CIDR from a flag and apply it to that node's security-group
rule. It SHALL NOT be an account-wide setting. Where no CIDR is stated, the
default SHALL depend on whether the node is already deployed on the plane,
as the plane reports it — not on whether this machine has a record of it. A
**new** node SHALL default to the caller's detected public address as a
`/32`. When that address cannot be detected, deploy SHALL send no CIDR, and
the plane SHALL create the node's group admitting the gateway and the control
plane only when a gateway is deployed, and SHALL refuse with a 400 naming
`allowedCidr`, creating nothing, when none is.

Every deploy SHALL bring the node's gateway and control-plane rules up to
date with the security groups the gateway and the control plane hold now,
whether or not a CIDR is stated, so a redeploy re-admits a control plane or
gateway whose security group has changed since the node was first deployed.

#### Scenario: Ingress defaults to the caller's address

- **WHEN** deploy creates a node that the plane does not already hold,
  with no explicit CIDR
- **THEN** the node's ingress is the caller's public IP as a `/32`

#### Scenario: Ingress is per node

- **WHEN** two nodes are deployed with different CIDRs
- **THEN** each instance admits only its own CIDR

#### Scenario: A new node with no CIDR is reached through the gateway

- **WHEN** deploy creates a node, the caller's address cannot be detected,
  and a gateway is deployed
- **THEN** the node's group admits the gateway's and the control plane's
  security groups and no CIDR

#### Scenario: A new node with no CIDR and no gateway is refused

- **WHEN** deploy creates a node with no CIDR and no gateway is deployed
- **THEN** the plane refuses naming `allowedCidr` and creates nothing

#### Scenario: A redeploy re-admits a replaced control plane

- **WHEN** a node's group admits a control-plane security group that no
  longer exists, and the node is redeployed
- **THEN** the group admits the control plane's current security group on
  the engine and daemon ports, and the old one on neither

## REMOVED Requirements

### Requirement: An **existing** node SHALL NOT be

**Reason**: A redeploy without a stated CIDR is no longer refused: it keeps the node's CIDR and brings the gateway and control-plane rules up to date, which is what re-admits a control plane bootstrapped again. Replaced by "An existing node's CIDR is never defaulted".

## ADDED Requirements

### Requirement: An existing node's CIDR is never defaulted

An **existing** node's CIDR SHALL NOT be defaulted: widening a shared node's
ingress to whichever colleague is deploying this minute is not a safe
default. A redeploy without a stated CIDR SHALL keep the CIDRs the node's
group already admits on the engine port, and SHALL say that the ingress is
unchanged.

#### Scenario: An existing node without a stated CIDR keeps its CIDR

- **WHEN** deploy targets a node the plane already holds, with `--overwrite`
  and no CIDR
- **THEN** it deploys, sends no CIDR and detects no address from the caller,
  and the node's group keeps the CIDRs it admitted

#### Scenario: A stated CIDR is applied to the existing node

- **WHEN** deploy targets an existing node with `--overwrite` and an
  explicit CIDR
- **THEN** that node's ingress becomes the stated CIDR and no address is
  detected from the caller
