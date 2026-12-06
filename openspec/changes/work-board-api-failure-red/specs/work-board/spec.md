# Spec Delta

## MODIFIED Requirements

### Requirement: The board keeps the run's company

While the board stands open it SHALL re-read the work list at a fixed
cadence, and `r` SHALL ask for a read at once. Where an API call fails,
the board SHALL NOT exit: it shall keep drawing its last reading, marked
with its age and no longer presented as the present state of anything,
and keep asking until the API answers again. The failure itself SHALL
be shown on the board in red — the colour that reports failure — worded
the way the failure states it, from the failing read until the API
answers again. The operator's interrupt, or quit, SHALL end the board
cleanly, restoring the terminal.

#### Scenario: A dropped API does not drop the board

- **WHEN** the orchestrator stops answering while the board stands open
- **THEN** the board keeps drawing its last reading, shown with its age,
  and recovers without a key press once the API answers again

#### Scenario: A failing read is shown in red

- **WHEN** the work list API answers a read with a failure — a refused
  token, a stopped orchestrator
- **THEN** the board shows the failure in red, worded the way the API
  states it, while it keeps drawing, and the red goes once the API
  answers again

#### Scenario: Refresh now

- **WHEN** the operator presses `r`
- **THEN** the board asks the API again at once, without waiting for the
  next tick

#### Scenario: Quit restores the terminal

- **WHEN** the operator quits the board
- **THEN** the command ends cleanly and the terminal is the terminal that
  was there before