# Spec Delta

## MODIFIED Requirements

### Requirement: A cloud node is a fleet node

A cloud node deployed on the plane the caller's credentials and region
resolve SHALL be representable as one member of the fleet's node set, answering
the same operations a local node answers: its status, its metrics, and being
started, stopped, and read for logs. The control plane's replies SHALL be mapped
onto the same status and metrics shapes a local node yields, so downstream
fan-out and rendering treat the two identically. A running node's status
SHALL in particular carry what its engine is serving — the model it runs, the
served name the deploy gave it beside the model id when there is one, and the
context size the stored deploy config recorded — so a client choosing a node
by model matches it the way it matches a local node, and the fleet view and
the cloud view name it the same. It SHALL also carry where its engine answers
— the instance's published address, which the control plane knows and a
daemon on the instance cannot — so a client can reach the engine, not only
name it; a stopped or undeployed node reports none.

Whether a node exists at all SHALL be settled by the plane — its
inventory of deployed nodes — rather than inferred from a control call
that failed for another reason. A cloud node that cannot be reached, or
whose control call is rejected — including a rejected AWS credential — SHALL be
reported as a typed outcome against that node, the same way an
unreachable or unauthorized node is, rather than failing the command or being
silently dropped.

A node deployed on the plane — one whose stored deploy config already
describes what to serve — SHALL answer a node-level start the same way a local
node does: the instance is booted and the call waits for it, without deploying a
new configuration. Any deploy configuration a caller supplies to the start SHALL
NOT be pushed onto the node: it already knows what to run, and choosing
what it runs is `spinloop cloud deploy`'s job, not a node start's. An
node the plane does not hold — one with no deploy config stored there —
SHALL still refuse a node-level start, with a message naming the deployment
path, rather than attempted: starting one would mean choosing what to serve and
paying for provisioning and weights, a heavier decision a node start must not
make on a caller's behalf.

#### Scenario: A cloud node answers status like any node

- **WHEN** a cloud node is asked for its status as a member of a node set
- **THEN** it returns a status carrying the endpoint's state, what its engine is
  serving (the model, the served name beside it when the deploy gave one, and
  the context size the deploy recorded), where its engine answers (the
  instance's published address), and, when the engine has done work, its
  last-active time, in the same shape a local node's status carries

#### Scenario: A freshly loaded engine shows its model before it has done work

- **WHEN** a cloud node's engine is serving a model but has not yet
  answered a request, so it reports no last-active time
- **THEN** its status still carries the model it is serving, so a router can
  match a request to it before the first request has landed

#### Scenario: A cloud node answers metrics like any node

- **WHEN** a running cloud node is asked for its metrics as a member of a
  node set
- **THEN** it returns the token and system figures in the same stats shape a
  local node returns, carrying the context size the stored deploy config
  recorded

#### Scenario: A rejected control call is a typed outcome

- **WHEN** a cloud node's status or metrics call is rejected, for example
  because the caller's credentials are not valid
- **THEN** the node is reported with a failure outcome and the reason, and
  it does not abort or blank the rest of the node set

#### Scenario: A deployed cloud node is started

- **WHEN** a node-level start is requested for a stopped cloud node whose
  stored deploy config already describes what to serve
- **THEN** the node's instance is booted, the call waits for it the way a
  local node's start does, and the node serves what its own stored config
  names, not any config the start call carried

#### Scenario: Waking a cloud node is refused

- **WHEN** a node-level start is requested for a cloud node with no
  deploy config stored on the plane
- **THEN** it is refused with a message naming the deployment path, and the
  node is not started

#### Scenario: A node deployed by someone else is a node like any other

- **WHEN** a fleet node names a node deployed by another operator on the
  resolved plane
- **THEN** it is observed and driven exactly as one deployed on this machine
  would have been, with no local record consulted
