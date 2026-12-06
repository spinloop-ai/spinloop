# fleet-gateway — Delta

## ADDED Requirements

### Requirement: The gateway's default model

The gateway SHALL have a default model — the model a completion request is
answered with when it names none — resolved from `--default-model` when it is
given, otherwise from the served fleet file's `gateway` section's
`defaultModel` where it names one, and otherwise from none. The default
applies only to a request naming no model — no `model` field, or an empty
one; a request naming a model is routed exactly as it is today. A request
answered with the default SHALL be routed to the node serving it the way a
request naming it is: a running node preferred over a wake, a node already
loading it waited for within the wake timeout, and the failure that names the
nodes and what they could serve when nothing can serve it, start nothing. The
request's body SHALL reach the engine with its `model` field set to the
default, and the gateway's log line for the request SHALL record that the
model was the gateway's default rather than the request's.

#### Scenario: A request naming no model is answered with the default

- **WHEN** a gateway whose fleet file's `gateway` section names a
  `defaultModel` receives a completion request naming no model, and a node is
  running it
- **THEN** the request is routed to that node, the engine's reply reaches the
  caller unmodified, and the engine receives the request's body with its
  `model` field set to the default

#### Scenario: A cold request wakes a node for the default

- **WHEN** no node is running the fleet's default model, one node's Spinloop
  source describes it, and waking is allowed for it, and a request naming no
  model arrives
- **THEN** that node is woken with its own config the way a request naming
  the model would wake it, and the request is answered once the engine
  answers

#### Scenario: The flag overrides the file

- **WHEN** the gateway is started with `--default-model` and the fleet file's
  `gateway` section names a different `defaultModel`, and a request naming no
  model arrives
- **THEN** the request is routed to the flag's model, not the file's

#### Scenario: Nothing can serve the default

- **WHEN** a request naming no model arrives, a default model is in force,
  and no node is running it, no node's source describes it, and no cloud node
  is deployed with it
- **THEN** the request fails naming each node and why it cannot serve the
  model, exactly as a request naming that model does, and nothing is started

#### Scenario: A request with no body at all is answered with the default

- **WHEN** a completion request arrives with an empty body, a default model is
  in force, and a node is running it
- **THEN** the request is routed to that node, and the engine receives a body
  carrying the default as its model

## MODIFIED Requirements

### Requirement: A request naming

A request naming no model SHALL be refused saying so, not routed at a guess,
unless the gateway has a default model — one `--default-model` or the served
fleet file's `gateway` section declares — in which case it SHALL be answered
with that default the way the default-model requirement describes. A node
whose daemon reports the engine not ready SHALL NOT be selected: the state
turns running when the engine's process exists, which is before the weights
are fetched and loaded, and during that window nothing is listening on the
engine's port. A node whose daemon reports no readiness at all SHALL NOT be
disqualified: the absence of a reading is not evidence of not-readiness.

#### Scenario: Each cloud node is reached with its own plane key

- **WHEN** the gateway serves two cloud nodes the control plane holds different
  keys for, and the fleet file's `apiKeyEnv` holds a third value
- **THEN** a request routed to either node reaches its engine with that node's
  own plane key

#### Scenario: A streamed reply passes through

- **WHEN** a streamed completion is requested and the chosen engine streams its
  reply
- **THEN** the caller receives the stream as the engine sent it

### Requirement: When nothing is serving the model the

When nothing is serving the model the request names, a node already running
it whose engine has not answered yet SHALL be waited for rather than passed
over: it is loading the weights the request needs, so it serves sooner than
anything a wake would start from cold, and waking a second node would leave
two engines up for one request. A request answered with the gateway's default
model is a request naming the default for this purpose: a node already
loading the default is waited for the same way.

#### Scenario: An engine error is the caller's error

- **WHEN** the chosen engine refuses the request
- **THEN** the engine's refusal reaches the caller and no other node is tried

#### Scenario: A request naming no model is refused

- **WHEN** a completion request carries no model, and the gateway resolves no
  default model
- **THEN** it is refused saying the request names no model, and no node is
  contacted

### Requirement: The request's body SHALL reach the chosen

The request's body SHALL reach the chosen engine unmodified, and the engine's
reply SHALL reach the caller unmodified, including a streamed reply, which the
gateway SHALL pass through without holding it back. The one exception is a
request naming no model answered with the gateway's default model: its body
SHALL reach the engine with the `model` field set to the default, and nothing
else in it altered.

#### Scenario: A not-ready engine is not selected

- **WHEN** the only node running the model a request names reports its engine
  not ready, and the fleet's wake is off
- **THEN** the request fails naming that node marked not ready, and nothing is
  started

#### Scenario: A defaulted request's body carries the model

- **WHEN** a request naming no model is answered with the gateway's default
  model
- **THEN** the engine receives the request's body with its `model` field set
  to the default, and nothing else in the body altered