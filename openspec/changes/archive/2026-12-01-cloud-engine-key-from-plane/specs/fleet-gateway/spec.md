## MODIFIED Requirements

### Requirement: Routing a request to a node

The gateway SHALL serve `POST /v1/chat/completions` and `POST /v1/completions`
by choosing a node and reverse-proxying the request to that node's engine. The
choice SHALL be the fleet's own selection: every node's state is considered, a
node matches when what it reports serving — its model id or its served name —
equals the model the request names, and matching nodes are ranked by the fleet
file's activity preference, ties broken by fleet-file order. A request naming
no model SHALL be refused saying so, not routed at a guess.

A node whose daemon reports the engine not ready SHALL NOT be selected: the
state turns running when the engine's process exists, which is before the
weights are fetched and loaded, and during that window nothing is listening on
the engine's port. A node whose daemon reports no readiness at all SHALL NOT be
disqualified: the absence of a reading is not evidence of not-readiness.

When nothing is serving the model the request names, a node already running it
whose engine has not answered yet SHALL be waited for rather than passed over:
it is loading the weights the request needs, so it serves sooner than anything
a wake would start from cold, and waking a second node would leave two engines
up for one request. The wait SHALL be bounded by the wake timeout, SHALL name
the node it holds the request for, and a node that does not answer in time
SHALL fail the request naming it, leaving its engine running. Waiting is not
waking: a fleet whose wake is off SHALL still hold a request for a node already
loading the model it named, since no engine is being started.

The request's body SHALL reach the chosen engine unmodified, and the engine's
reply SHALL reach the caller unmodified, including a streamed reply, which the
gateway SHALL pass through without holding it back. The gateway SHALL replace
the caller's authorisation with the engine key it holds for that node —
resolved the way every other fleet client resolves it: for a cloud node, the key
the control plane holds for that node, and for a daemon node, the value its fleet
entry names — and SHALL send no authorisation at all to an engine that needs
none. The gateway SHALL NOT retry a failed request at another node: the reply
the chosen engine gives is the reply the caller gets.

The engine's address SHALL be resolved the way routing resolves it: the node's
declared engine override as given, otherwise the node's host with the port and
path the engine reports. Where a node reports its engine's host — a cloud node
environment, whose control plane publishes the instance's address and which the
fleet file names by environment alone — that reported host SHALL be used in
place of the node's host, so the request reaches the instance rather than an
address the fleet file never held. A node that reports its engine bound to
loopback, without an override taking responsibility for reachability, SHALL NOT
be selected: it answers only on its own machine, and where no other node serves
the wanted model the request SHALL fail saying so and naming the fix.

The gateway SHALL reuse node state it has recently read — a reading taken
within the last couple of seconds — rather than query every node on every
request, so a burst of requests does not pay a fan-out each. The freshness of
the reading SHALL NOT matter to the choice: the same fleet in the same state
chooses the same node.

Each routed request SHALL be logged as one line — the model, the node chosen,
and the outcome — and the gateway SHALL log no request body.

#### Scenario: A request goes to the node serving its model

- **WHEN** one node is running the model a request names and another is
  running a different model
- **THEN** the request is proxied to the first node and the engine's reply
  reaches the caller unmodified

#### Scenario: The engine key is swapped, not the caller's token

- **WHEN** a request is routed to a node whose engine is gated, and the node's
  fleet entry names the key
- **THEN** the engine receives the key's value as its authorisation, and the
  caller's token is not sent to the engine

#### Scenario: Each cloud node is reached with its own plane key

- **WHEN** the gateway serves two cloud nodes the control plane holds different
  keys for, and the fleet file's `apiKeyEnv` holds a third value
- **THEN** a request routed to either node reaches its engine with that node's
  own plane key

#### Scenario: A streamed reply passes through

- **WHEN** a streamed completion is requested and the chosen engine streams its
  reply
- **THEN** the caller receives the stream as the engine sent it

#### Scenario: An engine error is the caller's error

- **WHEN** the chosen engine refuses the request
- **THEN** the engine's refusal reaches the caller and no other node is tried

#### Scenario: A request naming no model is refused

- **WHEN** a completion request carries no model
- **THEN** it is refused saying the request names no model, and no node is
  contacted

#### Scenario: A loopback-bound engine is not selected

- **WHEN** the only node serving the wanted model reports its engine bound to
  loopback and names no engine override, and the node is not reached over
  loopback
- **THEN** the request fails saying the engine answers only on that machine,
  naming the bind and the override as the fixes

#### Scenario: A not-ready engine is not selected

- **WHEN** the only node running the model a request names reports its engine
  not ready, and the fleet's wake is off
- **THEN** the request fails naming that node marked not ready, and nothing is
  started

#### Scenario: A request waits for an engine that is still starting

- **WHEN** no node is serving the model a request names, one node is running
  it but its engine has not answered yet, and no other node is running it
- **THEN** the request is held for that node and answered when its engine
  answers, and no other node is started

#### Scenario: A still-starting engine that does not answer fails the request

- **WHEN** a node is running the model a request names, its engine has not
  answered yet, and it does not answer within the wake timeout
- **THEN** the request fails saying so, naming the node, and the engine is left
  running

#### Scenario: Wake off still waits for an engine already starting

- **WHEN** the fleet file declares the wake policy off and the only node
  running the model a request names has not answered its engine yet
- **THEN** the request is held for that node and answered when the engine
  answers, since waiting starts nothing

#### Scenario: A burst of requests does not fan out per request

- **WHEN** several requests arrive within a couple of seconds of each other
- **THEN** the fleet is queried once for the burst, and the requests are
  answered from that reading

#### Scenario: A routed request leaves one log line

- **WHEN** a request is routed and answered
- **THEN** the gateway's log gains one line naming the model, the node, and the
  outcome, and carries no part of the request body


## ADDED Requirements

### Requirement: Refreshing a cloud node's engine key

The gateway SHALL keep each cloud node's engine key, as read from the control
plane, in memory for the life of the process and never write it to disk. When a
cloud node's engine answers a request with `401` and the key sent came from the
plane, the gateway SHALL read the key from the plane again and, if it differs,
send the same request once more to the same node with the new key. This is not
a retry at another node.

#### Scenario: A key changed since it was read is picked up

- **WHEN** a cloud node is redeployed with a new key after the gateway read its
  old one, and a request is then routed to it
- **THEN** the engine's first `401` leads the gateway to read the new key and
  send the request again, and the caller receives the engine's answer to that
  second attempt

#### Scenario: An unchanged key is not retried

- **WHEN** a cloud node's engine answers `401` and reading the key from the
  plane again returns the same key
- **THEN** the engine's `401` reaches the caller unchanged, and the request is
  not sent again

#### Scenario: At most one resend per request

- **WHEN** a request is resent with a newly read key and the engine answers
  `401` again
- **THEN** that `401` reaches the caller, and the request is not sent a third
  time

#### Scenario: A fallback key is not refreshed

- **WHEN** a cloud node's key came from the fleet file's references because
  the plane could not be read, and its engine answers `401`
- **THEN** the `401` reaches the caller unchanged

#### Scenario: Deployment order does not matter

- **WHEN** the gateway is started before its cloud nodes are deployed, and the
  nodes are then deployed each with its own generated key
- **THEN** requests routed to each node are answered, without restarting the
  gateway or changing its environment

### Requirement: A cloud node needs no key reference at gateway startup

The gateway SHALL NOT fail at startup because a cloud node, and the fleet file,
name no engine key reference: the key comes from the control plane. A key
reference that is named but set nowhere SHALL still fail startup naming the node
and the variable.

#### Scenario: A cloud fleet with no key references starts

- **WHEN** the gateway's fleet file lists cloud nodes and declares no
  `apiKeyEnv`, and no cloud node names an `engineTokenEnv`
- **THEN** the gateway starts and listens

#### Scenario: A named but unset reference still fails startup

- **WHEN** the gateway's fleet file declares an `apiKeyEnv` that is set nowhere
  and lists a cloud node naming no `engineTokenEnv`
- **THEN** the gateway fails at startup naming the variable, rather than
  listening
