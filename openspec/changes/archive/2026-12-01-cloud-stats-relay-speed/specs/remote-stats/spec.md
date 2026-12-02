# Spec Delta

## ADDED Requirements

### Requirement: The stats reply carries the engine's generation speed

When the on-instance daemon's metrics reply carries a current generation speed — the engine's own generation rate in tokens per second, present only while the engine runs and has printed a timing figure since the last sampling tick — the stats reply SHALL carry it through unchanged, the same way the retained history readings ride the relay. The reply SHALL omit the figure when the daemon's reply carries none (an engine that reports no speed, a quiet engine, or a daemon that predates the figure), when the instance is stopped, and when the daemon is unreachable, and no reader SHALL treat an absent figure as a rate of zero. The client SHALL map the figure onto the shared stats shape every fleet and cloud stats surface reads from, so a dashboard panel, a one-shot fleet report, and a one-shot cloud report cannot word the same read differently.

#### Scenario: A generating engine's speed rides the reply

- **WHEN** the user reads the stats of a running instance whose daemon reports a current generation speed
- **THEN** the reply carries that figure, and every surface reading the reply shows it as the speed figure

#### Scenario: A quiet engine reports no current speed

- **WHEN** the user reads the stats of a running instance whose daemon reports no current generation speed (an engine that printed no figure since the last tick, or one that reports none)
- **THEN** the reply omits the figure, and the surfaces reading it omit or zero the speed row per the speed row's own rule

#### Scenario: A stopped instance reports no current speed

- **WHEN** the user reads the stats of a stopped instance
- **THEN** the reply carries no current generation speed, and any history readings it carries keep their own speed points

#### Scenario: An unreachable daemon omits the figure

- **WHEN** the control plane cannot reach the instance's daemon to collect metrics
- **THEN** the reply carries no current generation speed, and the rest of the report renders as it does today
