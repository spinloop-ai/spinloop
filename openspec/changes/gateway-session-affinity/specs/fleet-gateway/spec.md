## MODIFIED Requirements

### Requirement: Routing a request to a node


The gateway SHALL serve `POST /v1/chat/completions` and `POST
/v1/completions` by choosing a node and reverse-proxying the request to that
node's engine. The choice SHALL be the fleet's own selection: every node's
state is considered, a node matches when what it reports serving — its model
id or its served name — equals the model the request names, and matching
nodes are ordered by session affinity where it applies, else ranked by the
fleet file's activity preference, ties by fleet-file order.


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

#### Scenario: A request with no session is ranked by preference

- **WHEN** two nodes serve the model, the fleet declares `prefer: idle`, and a
  `/v1/completions` request carries no `X-Spinloop-Session` header
- **THEN** the request goes to the longer-idle node, as it would with no
  affinity

#### Scenario: Affinity off restores ranking by preference

- **WHEN** the fleet file declares `affinity: off` and two chat requests of
  the same conversation arrive while two nodes serve the model
- **THEN** each request is ranked by the activity preference alone

### Requirement: The gateway SHALL reuse node state it


The gateway SHALL reuse node state it has recently read — a reading taken
within the last couple of seconds — rather than query every node on every
request, so a burst of requests does not pay a fan-out each. The freshness
of the reading SHALL NOT matter to the choice: the same fleet in the same
state chooses the same node for the same session. Each routed request SHALL
be logged as one line — the model, the node chosen, and the outcome — and the
gateway SHALL log no request body.


#### Scenario: A routed request leaves one log line

- **WHEN** a request is routed and answered
- **THEN** the gateway's log gains one line naming the model, the node, and the
  outcome, and carries no part of the request body

### Requirement: The reply SHALL carry the fleet file's


The reply SHALL carry the fleet file's fleet-level settings the way the file
declares them: whether the fleet wakes, how it ranks and its affinity, each
absent where the file does not declare it. The gateway's fleet file remains the single source
of truth for the topology: the reply is what the file says and what the
nodes report, and the gateway holds no copy of either beyond what it already
holds.


#### Scenario: Absent settings are absent

- **WHEN** the fleet file declares no preference and no affinity
- **THEN** the topology names no ranking and no affinity, rather than values
  the file never declared

#### Scenario: A declared affinity is reported

- **WHEN** the fleet file declares `affinity: off`
- **THEN** the topology reports the affinity as `off`

## ADDED Requirements

### Requirement: Session affinity

When the fleet's affinity is `session` and a request carries a session, the
gateway SHALL send every request of that session to the same node, as long as
that node remains a candidate. Affinity SHALL only order the nodes that could
already serve the request. It SHALL NOT make a node that is not ready, not
serving the model or unreachable a candidate, and it SHALL NOT make a request
fail that would otherwise succeed.


#### Scenario: A session's turns stay on one node

- **WHEN** two nodes serve the model and successive chat requests of one
  conversation arrive, each a turn longer than the last
- **THEN** every request is proxied to the same node, whatever each node's
  idle time

#### Scenario: A session's node that stops serving is passed over

- **WHEN** a session's requests have been going to one node, and that node
  stops serving the model while another still does
- **THEN** the session's next request is proxied to the other node rather
  than failing

#### Scenario: Nothing serving still wakes

- **WHEN** a request carries a session and no node serves its model, and the
  fleet's wake allows starting one
- **THEN** the gateway wakes a node exactly as it would for a request with no
  session

### Requirement: Identifying a request's session

A request's session SHALL be the value of its `X-Spinloop-Session` header when
the header is present and non-empty. Otherwise, for `POST
/v1/chat/completions`, it SHALL be derived from the request's model, its tools,
and its messages up to and including the first user message. A request with
neither SHALL have no session. The OpenAI `user` field SHALL NOT identify a
session.


#### Scenario: The header names the session

- **WHEN** two requests with different conversations carry the same
  `X-Spinloop-Session` value while two nodes serve the model
- **THEN** both are proxied to the same node

#### Scenario: Later turns do not change a derived session

- **WHEN** a chat request is followed by one that carries the same model,
  tools, system message and first user message, plus further messages
- **THEN** both requests have the same session

#### Scenario: Formatting does not change a derived session

- **WHEN** two chat requests carry the same model, tools and opening messages,
  but differ in whitespace or in the order of keys within their JSON objects
- **THEN** both requests have the same session

#### Scenario: A different opening is a different session

- **WHEN** two chat requests share a system message but differ in their first
  user message
- **THEN** they have different sessions

#### Scenario: A completions request without the header has no session

- **WHEN** a `/v1/completions` request carries no `X-Spinloop-Session` header
- **THEN** it has no session and is ranked by the activity preference

#### Scenario: An unusual body still routes

- **WHEN** a chat request names a served model but its `messages` or `tools`
  is not in the shape the session is derived from
- **THEN** the request has no session and is routed and forwarded as it would
  be without affinity, rather than refused

#### Scenario: The user field is not a session

- **WHEN** two chat requests with different opening messages carry the same
  `user` value and no header
- **THEN** they have different sessions

### Requirement: Affinity needs no shared state

The node chosen for a session SHALL depend only on the session and on the
names of the nodes that are candidates for the request. It SHALL NOT depend on
the requests the gateway has seen before, on the gateway process that
answers, or on the order of nodes in the fleet file. When a node joins or
leaves the candidates, only sessions whose node changed membership SHALL move.


#### Scenario: Two gateways agree

- **WHEN** two gateway processes serve the same fleet file and receive
  requests of the same session while the same nodes serve the model
- **THEN** both send the session to the same node

#### Scenario: A restarted gateway keeps sessions where they were

- **WHEN** the gateway restarts between two requests of one session, and the
  candidates are unchanged
- **THEN** the second request goes to the node the first went to

#### Scenario: Reordering the fleet file does not move sessions

- **WHEN** the nodes of a fleet file are listed in a different order and the
  candidates are unchanged
- **THEN** every session goes to the node it went to before

#### Scenario: A new candidate moves only some sessions

- **WHEN** a third node starts serving a model that two nodes already serve
- **THEN** a session either stays on its node or moves to the new node, and
  no session moves between the original two

### Requirement: Logging a request's session

The routed-request log line SHALL name where the request's session came from:
`header`, `conversation`, or `none`. It SHALL NOT contain the session's value,
whether that value came from the header or was derived from the body.


#### Scenario: The source is logged, the value is not

- **WHEN** a request carrying an `X-Spinloop-Session` header is routed
- **THEN** the log line names `header` as the session's source and does not
  contain the header's value

#### Scenario: A derived session is logged as such

- **WHEN** a chat request without the header is routed
- **THEN** the log line names `conversation` as the session's source
