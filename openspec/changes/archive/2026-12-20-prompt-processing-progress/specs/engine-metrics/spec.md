# Spec Delta

## ADDED Requirements

### Requirement: Prompt-processing progress from engine output

The system SHALL parse a prompt-processing progress fraction from the
engine's own captured output lines. An engine that reports the fraction,
llama.cpp's `print_timing` `prompt processing` lines carrying
`progress = 0.03` today, yields it.

#### Scenario: A prompt-processing line yields the progress

- **WHEN** a captured engine line carries `prompt processing` with
  `progress = 0.03`
- **THEN** the collected reading carries a prompt-processing progress of
  3 percent

#### Scenario: A generation line yields no progress

- **WHEN** a captured line carries a generation timing figure (`tg`,
  `tg_3s`) and no `prompt processing` progress
- **THEN** no prompt progress is yielded from that line

### Requirement: The progress figure SHALL be engine-neutral

The system SHALL treat the fraction complete as the engine-independent
figure: each engine's log dialect decodes into it, so an engine
reporting progress in its own line shape yields the same figure as one
reporting it in llama.cpp's. An engine that prints no such line simply
yields no progress — the absent stat, not a zero.

#### Scenario: An unusable progress figure yields nothing

- **WHEN** a captured line carries a `progress` figure outside the range
  0 to 1
- **THEN** no prompt progress is yielded from that line

#### Scenario: An engine without prompt-progress lines reports none

- **WHEN** metrics are collected while the running engine's output
  carries no prompt-processing progress line
- **THEN** the result omits the prompt progress rather than reporting zero

### Requirement: The time remaining is estimated from the rate of advance

The system SHALL estimate the time remaining to complete prompt
processing from how fast the progress fraction advances between
observations, not from a line's own elapsed-time and rate figures — a
cumulative average that lags a rate that has changed. An estimate exists
only once two observations establish a rate of advance.

#### Scenario: Two observations establish an estimate

- **WHEN** two prompt-processing observations arrive with the fraction
  advancing from 3 to 6 percent over 62 seconds
- **THEN** the estimate is about 32 minutes to reach 100 percent

#### Scenario: One observation has no estimate yet

- **WHEN** only one prompt-processing observation has been seen
- **THEN** the progress is reported with no time-remaining estimate

#### Scenario: A falling fraction starts a new run

- **WHEN** a prompt-processing observation arrives with a lower fraction
  than the previous one
- **THEN** the rate of advance is reset, and no estimate is made until
  the new run advances
