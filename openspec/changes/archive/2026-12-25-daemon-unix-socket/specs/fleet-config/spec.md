# Spec Delta

## ADDED Requirements

### Requirement: Fleet node control socket configuration
A `kind: daemon` node SHALL be able to declare `apiSocket` as its control API transport. The field SHALL identify a filesystem socket on the client machine; a relative path SHALL resolve beside the fleet file. It SHALL NOT replace the node's `host`, which remains required for inference routing; `port` remains the TCP control API port and is not used for inference routing. An explicitly empty value SHALL be a configuration error.

#### Scenario: Relative socket path resolves beside fleet file
- **WHEN** a daemon node declares a relative `apiSocket` path
- **THEN** the client resolves that path relative to the fleet file's directory

#### Scenario: Socket does not remove routing host
- **WHEN** a daemon node declares `apiSocket` but no `host`
- **THEN** fleet configuration fails with an actionable missing-host error

#### Scenario: Empty socket is refused
- **WHEN** a daemon node declares an explicitly empty `apiSocket`
- **THEN** fleet configuration fails instead of silently selecting TCP
