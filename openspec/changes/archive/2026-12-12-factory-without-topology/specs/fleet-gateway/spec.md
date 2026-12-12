# Spec Delta: fleet-gateway

## MODIFIED Requirements

### Requirement: Serving the fleet's topology

The gateway SHALL serve the fleet's topology over a read endpoint, behind
the same caller authentication as everything else it serves: a caller with
the token gets it, a caller without does not, exactly as on its other paths.

#### Scenario: A caller with the token reads the topology

- **WHEN** a caller sends the gateway's token to the topology endpoint
- **THEN** it gets every node with its tags, state, and serving facts, and
  the file's wake policy and ranking

#### Scenario: A caller without the token is refused

- **WHEN** a caller sends no token, or the wrong one, to the topology
  endpoint
- **THEN** it is refused the way the gateway's other paths refuse it

### Requirement: The reply SHALL carry the fleet file's

The reply SHALL carry the fleet file's
fleet-level settings the way the file declares them: whether the fleet wakes
and how it ranks, each absent where the file declares it not. The gateway's
fleet file remains the single source of truth for the topology: the reply is
what the file says and what the nodes report, and the gateway holds no copy
of either beyond what it already holds.

#### Scenario: Absent settings are absent

- **WHEN** the fleet file declares no preference
- **THEN** the topology names no ranking, rather than one the file never
  declared