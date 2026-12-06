# Spec Delta

## ADDED Requirements

### Requirement: The board shows a failing read in red

Where the work list API answers a read with a failure, the board SHALL
show the failure on screen in red — the colour that reports failure —
worded the way the API states it, from the failing read until the API
answers again, while it keeps drawing its last reading and keeps
re-reading.

#### Scenario: A failing read is shown in red

- **WHEN** the work list API answers a read with a failure — a refused
  token, a stopped orchestrator
- **THEN** the board shows the failure in red, worded the way the API
  states it, while it keeps drawing, and the red goes once the API
  answers again

#### Scenario: The red stands from the first failing read

- **WHEN** the board is opened against an API that refuses it, before any
  read has succeeded
- **THEN** the failure stands on screen at once, without waiting for the
  reading to age, and the board keeps drawing