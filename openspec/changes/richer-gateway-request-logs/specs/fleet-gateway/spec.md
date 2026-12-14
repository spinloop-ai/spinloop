# Spec Delta

## MODIFIED Requirements

### Requirement: The gateway SHALL reuse node state it

The gateway SHALL reuse node state it has recently read — a reading taken
within the last couple of seconds — rather than query every node on every
request, so a burst of requests does not pay a fan-out each. The freshness
of the reading SHALL NOT matter to the choice: the same fleet in the same
state chooses the same node. Each routed request SHALL be logged as one line
when it completes — model, node, request bytes, stream flag, status and
timings — and SHALL log no request body.

#### Scenario: A routed request leaves one log line

- **WHEN** a request is routed and answered
- **THEN** the gateway's log gains one line naming the model, the node, the
  request's size in bytes, whether it asked to stream, and the status the
  caller received, and carries no part of the request body

#### Scenario: A streamed request shows its first byte

- **WHEN** a routed request asks for a streamed reply
- **THEN** its log line marks it as streaming, and reports when the caller's
  first byte arrived beside the total time the gateway held the request

#### Scenario: An engine that fails to answer leaves the same one line

- **WHEN** a routed request's engine fails to answer
- **THEN** the gateway's log gains one line whose outcome is the failure —
  the status the caller received and the error — and no second line
