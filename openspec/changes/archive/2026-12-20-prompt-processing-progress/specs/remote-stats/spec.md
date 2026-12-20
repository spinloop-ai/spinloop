# Spec Delta

## ADDED Requirements

### Requirement: The stats reply carries the engine's prompt progress

When the on-instance daemon's metrics reply carries a current
prompt-processing progress — the engine's fraction through a prompt,
present only while the engine runs and has printed a progress figure
since the last sampling tick — the stats reply SHALL carry it through
unchanged, the same way the retained history readings ride the relay,
alongside the estimated seconds remaining where the daemon's reply
carries one.

#### Scenario: A processing engine's progress rides the reply

- **WHEN** the user reads the stats of a running instance whose daemon
  reports a current prompt-processing progress
- **THEN** the reply carries that figure, and every surface reading the
  reply shows it as the prompt progress

#### Scenario: A quiet engine reports no current progress

- **WHEN** the user reads the stats of a running instance whose daemon
  reports no current prompt-processing progress (an engine that printed
  no figure since the last tick, or one that reports none)
- **THEN** the reply omits the figure, and the surfaces reading it omit
  the prompt row

### Requirement: The reply SHALL omit the progress figure when

The reply SHALL omit the progress figure when the daemon's reply carries none
(an engine that reports no progress, a quiet engine, or a daemon that
predates the figure), when the instance is stopped, and when the daemon
is unreachable, and no reader SHALL treat an absent figure as a
progress of zero.

#### Scenario: A stopped instance reports no current progress

- **WHEN** the user reads the stats of a stopped instance
- **THEN** the reply carries no current prompt-processing progress, and
  any history readings it carries keep their own progress points

### Requirement: The client SHALL map the progress figure onto

The client SHALL map the figure onto the shared stats shape every fleet
and cloud stats surface reads from, so a dashboard panel, a one-shot
fleet report, and a one-shot cloud report cannot word the same read
differently.

#### Scenario: An unreachable daemon omits the figure

- **WHEN** the control plane cannot reach the instance's daemon to
  collect metrics
- **THEN** the reply carries no current prompt-processing progress, and
  the rest of the report renders as it does today
