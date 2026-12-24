# Spec Delta

## MODIFIED Requirements

### Requirement: Engine output capture under the serve view

When serve runs the view, the engine's stdout and stderr SHALL be captured
to the daemon's state-dir engine log — the same file `spinloop daemon`
writes — rather than forwarded to serve's stdio. The capture SHALL hold the
engine's whole output from its first line, so the log the view tails is
complete.

#### Scenario: The engine's output lands in the log

- **WHEN** the engine writes to stdout or stderr while the view is open
- **THEN** the output is appended to the view's engine log file and appears in the view's log section

## ADDED Requirements

### Requirement: The serve view captures normalised terminal output

The serve view SHALL present engine stdout through a pseudo-terminal and normalise captured terminal output into log lines. Terminal escape sequences SHALL NOT reach the log, and redrawn lines SHALL be recorded as distinct states with the first and final state always retained.

#### Scenario: The serve view shows captured output

- **WHEN** `spinloop serve` runs under the view and the engine writes output
- **THEN** the view's log carries the engine's output, including normalised download progress

## REMOVED Requirements

### Requirement: Control API flag

**Reason**: The alpha `serve --api` mode is removed; control-API ownership belongs to `spinloop daemon`.
**Migration**: Run `spinloop daemon` for control-API access.

### Requirement: With

**Reason**: The alpha `serve --api` log endpoint is removed with the foreground API mode.
**Migration**: Use the daemon's instance-scoped log route.

### Requirement: The engine's stdout SHALL be presented to

**Reason**: Its only scenario was the alpha `serve --api` log endpoint; normalised foreground view capture is replaced by `The serve view captures normalised terminal output`.
**Migration**: Use the serve view's log or the daemon's instance-scoped log route.
