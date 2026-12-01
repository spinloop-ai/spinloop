# Cloud Node Inventory Specification

## Purpose

Makes the control plane the record of which cloud nodes exist, who
deployed each one, and how one is taken apart, so nothing about a shared
deployment lives only on the machine that made it.

## Requirements

### Requirement: The control plane enumerates its nodes

The control plane SHALL answer, for a caller it authorises, the set of nodes
deployed on that plane, each with its name, what it is deployed to serve,
its address when it has one, its instance state, and who deployed it and
when. Enumeration SHALL be answered through the control API with the same
credential a control call already uses, so a caller who can start and stop a
node can list them without any further permission.

#### Scenario: Every deployed node is listed

- **WHEN** three nodes are deployed on a plane and its inventory is read
- **THEN** all three are named, each with what it serves and its state

#### Scenario: A deployment made elsewhere is listed

- **WHEN** a node is deployed from one machine and the inventory is read
  from another with credentials for the same plane
- **THEN** that node is named, with the first machine's operator
  recorded as its deployer

### Requirement: A node on the plane SHALL be

A node on the plane SHALL be identifiable from that answer alone: a name the
inventory does not carry is a node that does not exist on that plane,
whatever any machine remembers about it. Where the plane could not read part
of its own record it SHALL report those failures beside the nodes it did
read, and such a partial answer SHALL NOT settle that a name is absent: the
unread part may be exactly the node asked for.

#### Scenario: An empty plane lists nothing

- **WHEN** the inventory of a bootstrapped plane with no nodes is read
- **THEN** it answers with no nodes rather than an error

#### Scenario: Enumeration asks for no new permission

- **WHEN** a caller whose credential grants only the usual control-call
  permission requests the inventory
- **THEN** it is answered, and no additional AWS permission is needed

### Requirement: A caller deciding

A caller deciding existence from an incomplete answer SHALL treat it as an
error, not as a listing.

#### Scenario: A half-read inventory cannot say "not deployed"

- **WHEN** the inventory answers with nodes and with its own read failures,
  and a name is asked about that the answer does not carry
- **THEN** the caller reports that the plane's record is incomplete, naming
  the failures, rather than concluding the node does not exist

### Requirement: A deploy records who deployed it and when


Each deploy SHALL record with the node the identity of the caller that
deployed it and the time of that deploy, and SHALL report both back to that
caller. A redeploy SHALL record the new deployer and time beside the config it
replaces. Both values SHALL appear in the inventory, so a name that is already
taken can be explained by who took it and what they deployed.


#### Scenario: The deployer is recorded

- **WHEN** an operator deploys a new node
- **THEN** the reply and the inventory both name that operator and the time of
  the deploy

#### Scenario: A redeploy updates the record

- **WHEN** a second operator redeploys that node with `--overwrite`
- **THEN** the inventory credits the second operator and the later time

#### Scenario: A taken name explains itself

- **WHEN** a deploy is refused because the node already exists
- **THEN** the failure names who deployed it, when, and what it serves

### Requirement: cloud ls reports the plane's nodes

`spinloop cloud ls` SHALL list the nodes of the resolved plane — name,
owner, what each serves, address, and state — rather than what this machine
remembers. Where the plane holds no nodes it SHALL say so plainly rather
than printing nothing. Where the plane cannot be resolved or reached it
SHALL fail naming where it looked, and SHALL NOT print a remembered list in
its place.

#### Scenario: Listing shows each node with its owner

- **WHEN** two nodes are deployed on a plane by different operators and
  `spinloop cloud ls` runs
- **THEN** both are listed, each with its deployer, what it serves, its address,
  and its state

#### Scenario: A plane with nothing says so

- **WHEN** `spinloop cloud ls` runs against a bootstrapped plane with no
  nodes
- **THEN** the command says there are none, and succeeds

### Requirement: Where the plane answers but admits it

Where the plane answers but admits it could not read part of its record, the
listing SHALL still print the nodes it was given and say the failures beside
it, so a short list is never mistaken for the whole plane.

#### Scenario: An unreachable plane is not silently empty

- **WHEN** `spinloop cloud ls` runs with credentials for an account that holds
  no control-plane stack
- **THEN** the command fails naming the stack, account and region it looked in,
  rather than reporting no nodes

#### Scenario: A plane with gaps says so beside the list

- **WHEN** `spinloop cloud ls` runs and the plane answers with the nodes it
  could read plus its own read failures
- **THEN** the nodes are listed, and the failures are reported beside them
  rather than swallowed

### Requirement: A node is taken apart on request

`spinloop cloud undeploy` SHALL end a node by destroying the resources that
belong to it alone — its instance, Elastic IP address, security group,
API-key secret, daemon-token secret, schedules, and stored deploy
configuration — so no allocated address, open port, secret, or schedule
survives a node nobody means to use again. It SHALL leave the plane's shared
resources and every other node untouched, and it SHALL report what it
released.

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

### Requirement: An undeployed

An undeployed node SHALL deploy again as one, with no residue of the earlier
one holding its name or address.

#### Scenario: An unknown node is reported as unknown

- **WHEN** `spinloop cloud undeploy --node ghost` names a node the plane
  does not hold
- **THEN** the command fails saying no such node is deployed on that
  plane, and destroys nothing

#### Scenario: The name is free again

- **WHEN** a node is undeployed and that name is then deployed
- **THEN** it deploys as a fresh node, needing its own ingress, and does
  not inherit the earlier deploy config, key, or security group

### Requirement: Undeploy requires explicit consent


Because a node is shared, `spinloop cloud undeploy` SHALL act on exactly
one explicitly named node and SHALL never act on a set: no name SHALL
destroy nothing, and a name given by nothing SHALL be refused rather than
defaulted. Destroying SHALL require explicit consent — a `--yes` flag or an
interactive confirmation — and `--dry-run` SHALL report what would be released
while releasing nothing.


#### Scenario: No name destroys nothing

- **WHEN** `spinloop cloud undeploy` runs with no node named
- **THEN** it fails naming the flag that would say which node, and
  destroys nothing

#### Scenario: Consent is required

- **WHEN** an undeploy is run without consent against an existing node
- **THEN** it stops, naming the node and the flag that confirms it

#### Scenario: A dry run releases nothing

- **WHEN** `spinloop cloud undeploy --dry-run` names an existing node
- **THEN** it lists the resources it would release and contacts no resource for
  deletion

#### Scenario: A plane that predates undeploy is refused

- **WHEN** an undeploy is asked of a plane deployed before the verb existed,
  which would answer by terminating the instance
- **THEN** the command reports that the plane does not understand undeploy and
  names re-bootstrapping as the repair, rather than reporting a completed
  teardown
