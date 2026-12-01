# engine-activity Specification

## Purpose

How the daemon judges whether the engine it supervises is doing any work: a
background sampler that reads the engine's own counters on the host, the
last-active time it keeps from those samples, and the idle duration derived
from it. This is what makes "is this engine active?" a question spinloop answers
once, on the box, rather than something each caller re-derives from raw
counters at whatever rate it happens to poll.

## Requirements

### Requirement: Background activity sampling

While an engine is running, the daemon SHALL sample that engine's own
token/request counters on a recurring schedule of its own, independently of
any request made to its control API. The interval SHALL be short relative to
the idle thresholds callers apply — on the order of tens of seconds — so
that a quiet moment between two requests cannot be mistaken for idleness.

#### Scenario: Sampling happens without being asked

- **WHEN** an engine is running and no client calls the control API
- **THEN** the daemon still reads the engine's counters repeatedly, at its own
  interval

#### Scenario: Nothing to sample

- **WHEN** no engine is running, or the running engine exposes no metrics
  endpoint
- **THEN** the daemon takes no samples and reports no sampling errors

### Requirement: Sampling SHALL run only while the supervised

Sampling SHALL run only while the supervised engine is running and only when
a scrape target is known; with no engine running, or an engine that exposes
no metrics endpoint, the daemon SHALL sample nothing rather than report
errors. A failed sample SHALL be treated as no observation — it SHALL NOT
count as activity, and SHALL NOT count as evidence of idleness either, so a
transient scrape failure neither extends nor shortens the idle duration.

#### Scenario: A failed sample changes nothing

- **WHEN** one sample fails because the engine's metrics endpoint does not
  answer, and a later sample succeeds showing no change
- **THEN** the last-active time is the same as it would have been had the
  failed sample never been taken

### Requirement: The sampler SHALL start with the daemon

The sampler SHALL start with the daemon and stop when the daemon shuts down,
leaving no goroutine running after shutdown.

#### Scenario: Sampling stops with the daemon

- **WHEN** the daemon shuts down
- **THEN** the sampling loop exits

### Requirement: What counts as activity

A sample SHALL count as activity when it shows requests in flight, or when
its cumulative counter differs from the counter of the previous sample.
"Differs" rather than "increased": an engine restart resets its counters,
and that is a sign of life, not of idleness. The first sample after an
engine starts SHALL establish the baseline counter without being read as a
change.

#### Scenario: Requests in flight are activity

- **WHEN** a sample reports one or more requests in flight
- **THEN** the engine is treated as active at that moment

#### Scenario: Work between two samples is activity

- **WHEN** two consecutive samples both report nothing in flight, but the
  cumulative counter has moved between them
- **THEN** the engine is treated as active

### Requirement: Starting an engine SHALL itself count as

Starting an engine SHALL itself count as activity, so an engine that has
just been started is never reported as having been idle since before it
existed.

#### Scenario: A counter reset is activity

- **WHEN** the cumulative counter is lower than the previous sample's
- **THEN** the engine is treated as active rather than as unchanged

#### Scenario: A freshly started engine is active

- **WHEN** an engine has just started and no sample has been taken yet
- **THEN** the last-active time is the start time, not an earlier time or none

### Requirement: Last-active time and idle duration

The daemon SHALL maintain a **last-active** timestamp, moved forward to the
time of each sample that counts as activity, and SHALL derive from it the
duration for which the engine has been idle. The last-active time SHALL
persist across a stop and a later start of the engine within the same daemon
run: stopping an engine SHALL NOT clear it, so a daemon whose engine is
stopped reports how long it has been since real work, not an absence of
information.

#### Scenario: Activity moves the timestamp forward

- **WHEN** a sample counts as activity
- **THEN** the last-active time becomes the time of that sample

#### Scenario: Idle duration grows while nothing happens

- **WHEN** several consecutive samples show no activity
- **THEN** the reported idle duration grows with elapsed time and the
  last-active time is unchanged

### Requirement: A daemon that has never run an

A daemon that has never run an engine SHALL report no last-active time at
all, rather than reporting the daemon's own start time as activity.

#### Scenario: Stopping the engine preserves the history

- **WHEN** the engine is stopped after a period of activity
- **THEN** the last-active time still reports when that activity happened

#### Scenario: A daemon that has served nothing

- **WHEN** the daemon has been running but no engine has ever been started
- **THEN** no last-active time is reported

### Requirement: System readings for the retained history

While an engine is running, the sampler SHALL take one system reading — the
host's CPU, memory, and GPU figures — on each tick at its own interval,
independently of any request to the control API and independently of whether
a scrape target for the engine's counters is known. Each reading SHALL be
retained in the history the metrics endpoint reports, for at most the last
10 minutes.

#### Scenario: System readings happen without being asked

- **WHEN** an engine is running and no client calls the control API
- **THEN** the daemon still takes a system reading on each sampler tick and
  retains it

#### Scenario: System readings do not depend on a scrape target

- **WHEN** the running engine exposes no metrics endpoint to scrape
- **THEN** the system readings are still taken and retained, since they come
  from the host, not from the engine

### Requirement: One reading SHALL serve both what is

One reading SHALL serve both what is retained and what is reported: the same
collection feeds the retained history and the current reading the metrics
endpoint answers with, so a request never takes a second collection.

#### Scenario: A failed system reading records nothing

- **WHEN** a system reading fails on a tick because a host command is missing
  or fails
- **THEN** no sample is recorded for that tick in the retained history, and
  the reading the metrics endpoint reports is the failed one, its errors
  included

### Requirement: A reading

A reading that yields no figure at all SHALL contribute no sample to the
retained history — a failed sample is a non-observation there as in the
activity record — and SHALL still become the current reading, carrying its
errors: with no collection taken on the request, the reading is the only
place a broken source is reported from.

#### Scenario: Reading stops with the engine, retention does not end

- **WHEN** the engine is stopped
- **THEN** no further system readings are taken, and the readings taken before
  the stop remain retained until the next engine starts

### Requirement: Generation speed rides the sampling tick

While an engine is running, the sampler SHALL record a generation-speed
point in the retained history on each tick whose interval saw the engine
emit a new speed figure, carrying the most recent figure of that interval. A
tick whose interval saw no new figure SHALL carry no speed point: silence
means the engine generated nothing since the last tick, not that it
generated at zero, and a retained speed point is an observation, never a
continuation.

#### Scenario: Steady generation puts a point on every tick

- **WHEN** an engine has been generating for several sampler ticks
- **THEN** the retained history carries a speed point for each of those ticks,
  each the latest figure its interval saw

#### Scenario: A quiet tick carries no speed point

- **WHEN** an engine is running but has emitted no timing line for the last
  tick's interval
- **THEN** that tick's history sample carries no speed point, while its host
  figures, if any, are still retained

### Requirement: A speed point SHALL make a tick's

A speed point SHALL make a tick's sample exist even where the system reading
that tick yielded no host figure at all — a generation rate is an
observation like any other. The speed points retained SHALL follow the
history's existing rules: they cover at most the last 10 minutes at the
sampler's cadence, they survive the engine's stop, and the next engine's
start clears them with the rest of the history.

#### Scenario: Speed alone still makes a sample

- **WHEN** a tick yields a new speed figure while the system reading yields no
  host figure at all
- **THEN** the tick's sample is retained, carrying the speed point

#### Scenario: Speed points survive a stop

- **WHEN** an engine that had been generating is stopped, and the history is
  read
- **THEN** the speed points taken before the stop are still retained, until a
  later engine starts and clears the history
