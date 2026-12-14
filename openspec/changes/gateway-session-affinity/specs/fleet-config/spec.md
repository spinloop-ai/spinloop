## ADDED Requirements

### Requirement: Fleet-wide session affinity

A fleet file MAY declare a top-level `affinity` value of `session` or `off`,
which decides whether the gateway sends the requests of one session to the
same node. A file that declares nothing SHALL behave as `session`. The setting
belongs to the fleet, not to a node, and it changes only the gateway's
routing. Launches that route through the fleet without a gateway are not
affected.


#### Scenario: A fleet that declares nothing keeps sessions together

- **WHEN** a fleet file declares no `affinity` and its gateway receives chat
  requests of one session while two nodes serve the model
- **THEN** the gateway sends every request of the session to the same node

#### Scenario: A fleet that turns affinity off

- **WHEN** a fleet file declares `affinity: off`
- **THEN** the gateway ranks every request by the activity preference, as if
  no request carried a session

#### Scenario: Launches are unaffected

- **WHEN** a fleet file declares `affinity: session` and names no gateway, and
  a harness launch routes through it
- **THEN** the launch is ranked by the activity preference alone

### Requirement: A file declaring an unknown affinity is refused

A file that declares anything other than `session` or `off` for `affinity`
SHALL fail to parse, and the error SHALL name both accepted values, in keeping
with the file's other validation.


#### Scenario: An unknown value is rejected at parse time

- **WHEN** a fleet file declares `affinity: sticky`
- **THEN** parsing fails naming `session` and `off`
