# Spec Delta

## MODIFIED Requirements

### Requirement: The gateway SHALL reuse node state it

The gateway SHALL reuse node state it has recently read — a reading taken
within the last couple of seconds — rather than query every node on every
request, so a burst of requests does not pay a fan-out each. The freshness
of the reading SHALL NOT matter to the choice: the same fleet in the same
state chooses the same node. Each routed request SHALL be logged as one line
when it completes — model, node, request and reply bytes, stream flag, status
and timings — and SHALL log no request body.

#### Scenario: A routed request leaves one log line

- **WHEN** a request is routed and answered
- **THEN** the gateway's log gains one line naming the model, the node, the
  request's size and the reply's size in bytes, whether it asked to stream,
  and the status the caller received, and carries no part of the request
  body

#### Scenario: A streamed request shows its first byte

- **WHEN** a routed request asks for a streamed reply
- **THEN** its log line marks it as streaming, and reports when the caller's
  first byte arrived beside the total time the gateway held the request

#### Scenario: An engine that fails to answer leaves the same one line

- **WHEN** a routed request's engine fails to answer
- **THEN** the gateway's log gains one line whose outcome is the failure —
  the status the caller received and the error — and no second line

## ADDED Requirements

### Requirement: A refused completion leaves one log line

The gateway SHALL log every completion request it refuses — one line,
written as the refusal is answered, beside the routed line — naming the
status and the reason of the refusal and whatever of the request it parsed
before refusing, and it SHALL log no part of the request body.

#### Scenario: A refused request leaves one line naming its reason

- **WHEN** a completion is refused without being routed — too large, naming
  no model, malformed, or nothing in the fleet serving or startable —
- **THEN** the gateway's log gains one line naming the status and the
  refusal, and carries no part of the request body

#### Scenario: A refusal that read the request describes it

- **WHEN** a completion whose body was read in full is refused for naming no
  model or for the fleet holding nothing to serve it
- **THEN** its line names the model where it parsed one, the request's size
  in bytes, and the status the caller received

### Requirement: A wake is accounted for

When a request starts an engine that was not running, the gateway SHALL
account the wake with one line naming the node, the model brought up, and
how long the wake took.

#### Scenario: A woken node's line names its wait

- **WHEN** a cold request wakes a node and is answered
- **THEN** the log gains a line naming the node, the model, and a wake
  duration greater than zero

### Requirement: The gateway announces its startup

The gateway SHALL log one line when it begins serving — naming its fleet
file, listen address, authentication mode, wake policy and body limit.

#### Scenario: Startup names the configuration being served

- **WHEN** the gateway begins listening
- **THEN** its log gains one line naming the fleet file, the address, the
  authentication mode, the wake policy and the body limit

### Requirement: A node's change of standing is marked

When consecutive fleet readings report a node in a different standing —
becoming unreachable or reachable, starting or stopping its engine, or
changing what it serves — the gateway SHALL mark it with one line naming
the node and both standings. The first reading of a fleet marks nothing,
and a stable fleet is never marked.

#### Scenario: A node losing its engine is marked

- **WHEN** a node reported running is reported idle by a later reading
- **THEN** the log gains one line naming the node and both standings

#### Scenario: A first reading marks nothing

- **WHEN** the gateway takes its first reading of a fleet
- **THEN** no change line is logged whatever the nodes' standings

#### Scenario: A stable fleet marks nothing

- **WHEN** consecutive readings report every node in the standing it held
- **THEN** no change line is logged
