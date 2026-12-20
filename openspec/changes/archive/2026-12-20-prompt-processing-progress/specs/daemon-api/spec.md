# Spec Delta

## ADDED Requirements

### Requirement: Metrics reports prompt-processing progress

The metrics endpoint SHALL report the engine's last parsed
prompt-processing progress, as a percent, alongside the token counters
while the engine is running and its output has carried a progress figure
since the last sampling tick, and the estimated seconds remaining to
complete the prompt where an estimate exists.

#### Scenario: A processing engine reports its progress

- **WHEN** a metrics request is made against a running engine that has
  emitted prompt-processing progress figures
- **THEN** the response carries the latest parsed progress percent, and
  the estimated seconds remaining once a rate of advance is established

#### Scenario: A stopped engine reports no current progress

- **WHEN** a metrics request is made after an engine that had been
  processing a prompt is stopped
- **THEN** the response carries no current progress figure, while the
  history entries taken during processing still carry their progress
  points

### Requirement: The reading SHALL be absent while

The reading SHALL be absent while the engine is stopped, and absent
while a running engine has processed nothing since the last tick,
rather than reported as zero or as its last known value: the figure
answers "how far through the prompt is it now?", and an engine between
prompts has no answer.

#### Scenario: A quiet engine lets the figure lapse

- **WHEN** a metrics request is made against a running engine whose
  last progress figure predates the last sampling tick
- **THEN** the response omits the current progress figure, the token
  counters remaining as they are

### Requirement: Prompt history entries carry a progress point

The history entries SHALL additionally carry, per entry, an optional
progress point for a tick whose interval saw a progress figure, on the
same retention terms as the entry's other figures — surviving a stop
and cleared by the next engine's start.

#### Scenario: An engine or daemon without the figure omits it

- **WHEN** a metrics request is made against an engine that emits no
  prompt-processing progress figure, or a daemon that predates the
  figure
- **THEN** the response carries no progress field and no history entry
  carries a progress point, and every other figure is reported as
  before
