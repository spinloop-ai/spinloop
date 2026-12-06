# Spec Delta

## MODIFIED Requirements

### Requirement: The gateway card's details screen SHALL hide the lambda lifecycle lines by default

The pane SHALL hide the lambda lifecycle lines the runtime writes by default,
showing the gateway's own output: the START/END/REPORT lines written for each
invocation, and the environment-lifecycle lines written when an execution
environment initialises or restores — INIT_START, INIT_RUNTIME_DONE,
INIT_REPORT, RESTORE_START, RESTORE_RUNTIME_DONE and RESTORE_REPORT. An app
line that merely begins with one of those words but is not a lifecycle line
SHALL NOT be hidden. An override key SHALL show the lifecycle lines and hide
them again, and the footer SHALL name the toggle and its state.

#### Scenario: The lifecycle lines are hidden by default

- **WHEN** the operator opens the details screen of a cloud-deployed gateway
- **THEN** the pane shows the gateway's own output, and the lambda lifecycle
  lines the runtime wrote are hidden

#### Scenario: An init-phase lifecycle line is hidden

- **WHEN** the function's log holds an init-phase lifecycle line — an
  INIT_START, INIT_RUNTIME_DONE, INIT_REPORT or RESTORE_REPORT line the
  runtime wrote when an execution environment initialised
- **THEN** the pane hides it along with the per-invocation lines

#### Scenario: An app line that is not a lifecycle line is kept

- **WHEN** the gateway writes its own line that happens to begin with a
  lifecycle keyword but carries none of the fields the runtime writes with it
- **THEN** the pane keeps showing it

#### Scenario: Toggling the lifecycle lines

- **WHEN** the operator presses the events toggle in the gateway's details screen
- **THEN** the lifecycle lines the buffer holds are shown, and the footer names
  the toggle and its state
- **AND** pressing the key again hides them