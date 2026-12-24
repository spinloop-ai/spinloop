# Spec Delta

## MODIFIED Requirements

### Requirement: A request summary for every API request

Under `spinloop daemon`, which always exposes the control API, spinloop SHALL
emit one log record per request it serves, after the response is complete.
The record SHALL identify the request method, the request path, the response
status, how long the request took, how many bytes the response body carried,
and the address the request came from.

#### Scenario: A served request is summarised

- **WHEN** a status request is served successfully
- **THEN** one log record is emitted naming the method, path, status, duration,
  response size and caller address
- **AND** the response the caller receives is unchanged

#### Scenario: A rejected request is summarised

- **WHEN** a request arrives with a missing or incorrect bearer token
- **THEN** it is rejected as it always was, and a summary recording the
  unauthorised status is emitted

### Requirement: The human-facing narration the serve commands already

The human-facing narration the serve and daemon commands already print — the
command being run and the preset selected, and for the daemon the address the
API listens on — SHALL remain readable output rather than becoming records the
level control can hide, except where a line is purely operational and belongs
in the log.

#### Scenario: A dry run is unaffected

- **WHEN** `spinloop serve --dry-run` prints the command it would run
- **THEN** that output is unchanged at every level
