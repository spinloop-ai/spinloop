# Spec Delta

## ADDED Requirements

### Requirement: Fleet daemon nodes use configured UDS transport
When a daemon node declares `apiSocket`, fleet operations SHALL call the existing control API over that Unix socket with the existing authentication, timeout, JSON, and error-classification behaviour. A configured socket SHALL never silently fall back to TCP.

#### Scenario: UDS node operations use existing API behaviour
- **WHEN** a fleet node declares `apiSocket` and a status, start, stop, metrics, or logs operation is requested
- **THEN** the operation uses the socket and returns the same result as the corresponding TCP operation

#### Scenario: UDS authentication is preserved
- **WHEN** a UDS node has a configured token reference and the daemon rejects a missing or incorrect token
- **THEN** the node is reported as unauthorized rather than unreachable

#### Scenario: Socket failure does not fall back
- **WHEN** a valid configured UDS socket cannot be connected to
- **THEN** the node is reported as unreachable and no TCP request is attempted

#### Scenario: Invalid socket configuration is actionable
- **WHEN** a node's socket configuration is invalid or unsupported on the client platform
- **THEN** the node is reported as a configuration error rather than a daemon response failure

### Requirement: Fleet inference endpoints remain host and port based
A node's `apiSocket` SHALL apply only to its daemon control API. Inference routing, gateway forwarding, and harness launches SHALL continue to use the node host, daemon-reported engine endpoint, and existing engine overrides.

#### Scenario: Control socket does not change inference URL
- **WHEN** a node uses `apiSocket` and a request is routed to its engine
- **THEN** the engine URL is still derived from the existing host, port, path, and engine override rules
