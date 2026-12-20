# Cloud Stats Specification

## Purpose

Define the `spinloop metrics` command's reading of a cloud environment's
instance: token usage, resource consumption, and GPU information from a
running cloud inference instance.

## Requirements

### Requirement: An environment's metrics are reported

The system SHALL provide a `metrics` command (`spinloop metrics --node
<name>`) that reports the current state of a cloud inference instance. It
SHALL select which environment it reports on using the same `--node <name>`
flag every other read verb uses. A Spinloop given as an argument is read
only for its `ENV` instructions and adjacent `.env`, never to select the
environment.

#### Scenario: Stats with a running instance

- **WHEN** the user runs `spinloop metrics --node <name>` with a running instance
- **THEN** the command reports the instance state, runner, model, spinloop version, GPU info, CPU/RAM usage, token counts, and request counts

#### Scenario: Stats with a stopped instance

- **WHEN** the user runs `spinloop metrics --node <name>` and the instance is stopped
- **THEN** the command reports `state: stopped` and no metrics

#### Scenario: Stats names the environment with the flag

- **WHEN** the user runs `spinloop metrics --node dev-2`
- **THEN** the command reports on the `dev-2` environment's instance

### Requirement: When the instance is running, the report

When the instance is running, the report SHALL include the spinloop version
from the daemon, carried by the stats Lambda reply.

#### Scenario: Version is shown in stats output

- **WHEN** the user runs `spinloop metrics --node <name>` with a running instance
- **THEN** the output includes the spinloop version

#### Scenario: The cloud spelling names its replacement

- **WHEN** the operator runs `spinloop cloud metrics`
- **THEN** it fails naming `spinloop metrics --node <name>` as the command that
  replaced it

### Requirement: An environment's cost is reported on request


When the user passes `--cost`, the stats report SHALL include an estimated on-demand cost for the current running session. The cost SHALL be computed from the instance type's on-demand price (fetched from the AWS Price List API for the deployed region) multiplied by the elapsed time since launch. Without `--cost`, no price lookup is performed and no cost is shown.


#### Scenario: Cost is shown with flag

- **WHEN** the user runs `spinloop metrics --node <name> --cost` with a running instance
- **THEN** the report includes the estimated cost for the current session

#### Scenario: Cost is not shown by default

- **WHEN** the user runs `spinloop metrics --node <name>` without `--cost`
- **THEN** the report does not include a cost line

### Requirement: The metrics report's tabular display

The stats output SHALL support four formats via the `--format` flag: `gauge`
(default), `bar`, `table`, and `json`. The `gauge` format SHALL produce a
compact display with horizontal progress gauges for the current reading,
colour-coded by utilization level. The `bar` format SHALL produce a compact
display drawing each resource series as a sparkline of the daemon's retained
history, with each point colour-coded by its own utilization level.

#### Scenario: Clean output

- **WHEN** the command succeeds
- **THEN** standard output contains only the stats data with no progress or debug lines

#### Scenario: Default format is gauge

- **WHEN** the user runs `spinloop metrics --node <name>` without `--format`
- **THEN** the output is in gauge format

#### Scenario: Table format is explicit

- **WHEN** the user runs `spinloop metrics --node <name> --format=table`
- **THEN** the output is in table format

#### Scenario: Bar format is explicit

- **WHEN** the user runs `spinloop metrics --node <name> --format=bar`
- **THEN** the output is in bar format, drawing each resource series as a sparkline of the daemon's retained history

### Requirement: The `table` format SHALL produce a tab-separated

The `table` format SHALL produce a tab-separated key-value table, one line
per metric, with the key column left-aligned and values right of it. The
`json` format SHALL output the response as a JSON object to standard output.
Progress and error messages SHALL go to standard error regardless of format.

#### Scenario: Gauge format is explicit

- **WHEN** the user runs `spinloop metrics --node <name> --format=gauge`
- **THEN** the output is in gauge format with progress gauges for the current reading

#### Scenario: JSON format

- **WHEN** the user runs `spinloop metrics --node <name> --format=json`
- **THEN** the output is valid JSON containing the instance state, runner, model, GPU info, CPU/RAM usage, and token counts

#### Scenario: JSON format with cost

- **WHEN** the user runs `spinloop metrics --node <name> --format=json --cost`
- **THEN** the JSON output includes a cost estimate field

#### Scenario: Invalid format errors

- **WHEN** the user runs `spinloop metrics --node <name> --format=csv`
- **THEN** the command exits with an error and usage message

### Requirement: The metrics report refreshes on request

The system SHALL support a `--watch`/`-w` flag that repeatedly queries
metrics every 60 seconds. When enabled, the command SHALL clear the screen
and redraw the output in place for each refresh, producing no scrollback
accumulation. Each refresh SHALL pre-render the metrics output into a buffer
before clearing the screen, so the redisplay is instantaneous after the
network round-trip.

#### Scenario: Watch mode repeats output

- **WHEN** the user runs `spinloop metrics --node <name> --watch`
- **THEN** the command prints metrics, waits 60 seconds, clears the screen, and prints updated metrics

#### Scenario: Watch redraws in place

- **WHEN** the user runs `spinloop metrics --node <name> -w`
- **THEN** each refresh after the first clears the screen before displaying new output, with no separator lines

#### Scenario: Watch with JSON format

- **WHEN** the user runs `spinloop metrics --node <name> --watch --format=json`
- **THEN** each refresh clears the screen and outputs a JSON object

### Requirement: The command SHALL continue until the user

The command SHALL continue until the user sends `SIGINT` (Ctrl+C) or
`SIGTERM`, at which point it SHALL exit cleanly.

#### Scenario: Watch with cost

- **WHEN** the user runs `spinloop metrics --node <name> --watch --cost`
- **THEN** each refresh includes the cost estimate

#### Scenario: Watch stops on interrupt

- **WHEN** the user runs `spinloop metrics --node <name> -w` and presses Ctrl+C
- **THEN** the command exits cleanly without error

### Requirement: An environment's metrics report when it last did work

The metrics report SHALL include how long it has been since the endpoint's
engine last did any work, taken from the activity the on-instance daemon
tracks, in every format the command supports. The figure exists to answer
"is this endpoint doing anything?" at a glance, without the reader having to
infer it from the running-request count.

#### Scenario: A working endpoint reports its last activity

- **WHEN** the user runs `spinloop metrics --node <name>` against a running endpoint
  whose engine has served work
- **THEN** the report shows how long ago that work happened, labelled "last
  active"

#### Scenario: Every format carries the figure

- **WHEN** the user runs `spinloop metrics --node <name>` with `--format=bar`,
  `--format=table`, or `--format=json`
- **THEN** each output carries the last-active figure in its own idiom

### Requirement: The figure SHALL be labelled "last active"

The figure SHALL be labelled "last active" rather than "idle": `idle` is
already an engine *state* meaning nothing has been started, and one report
SHALL NOT carry two meanings of the word. The elapsed time SHALL be rendered
the same way the command's other durations are, so an uptime and a
last-active figure read alike.

#### Scenario: An endpoint that has done nothing omits the figure

- **WHEN** the user runs `spinloop metrics --node <name>` against an endpoint whose
  engine has not yet done any work
- **THEN** the report shows no last-active figure

### Requirement: An endpoint whose daemon reports no activity

An endpoint whose daemon reports no activity — because no engine has run
yet, or because the daemon could not be reached — SHALL omit the figure
rather than show one implying the endpoint has been quiet since it started.

#### Scenario: An unreachable daemon omits the figure

- **WHEN** the control plane cannot reach the instance's daemon to collect
  metrics
- **THEN** the report shows no last-active figure, and the rest of the report
  renders as it does today

### Requirement: History in the metrics report


When the on-instance daemon's metrics reply carries a history of system readings, the report SHALL carry it through to the command's output: the `json` format SHALL include the readings, and the `bar` format SHALL draw them. Where the daemon's reply carries no history, the report SHALL omit the field and the `bar` format SHALL fall back per the bar format specification. The control plane's relay of the daemon's reply SHALL NOT alter the readings it carries.


#### Scenario: JSON carries the daemon's history

- **WHEN** the instance's daemon reports a retained history and the user runs `spinloop metrics --node <name> --format=json`
- **THEN** the JSON output includes the history's readings

#### Scenario: Bar draws the relayed history

- **WHEN** the instance's daemon reports a retained history and the user runs `spinloop metrics --node <name> --format=bar`
- **THEN** each resource series is drawn as a sparkline from the readings the control plane relayed

#### Scenario: A daemon without history degrades

- **WHEN** the instance runs a daemon whose reply carries no history and the user runs `spinloop metrics --node <name> --format=bar`
- **THEN**    the report omits the history field and bar format draws the current reading in the gauge's filled style

### Requirement: The stats reply carries the retention deadline

The stats Lambda's reply SHALL carry the instance's retention deadline — the
time until which the idle sweep leaves the instance alone, parsed from the
instance's Retain-Until tag, which the Lambda already reads — when that tag
is a time in the future, and SHALL omit it when the tag is absent or a time
that has passed.

#### Scenario: A retained instance's stats carry the deadline

- **WHEN** the user reads the stats of an environment whose instance carries a
  Retain-Until tag at a time in the future
- **THEN** the reply carries that deadline

#### Scenario: A passed tag carries no deadline

- **WHEN** the user reads the stats of an instance whose Retain-Until tag is a
  time that has passed
- **THEN** the reply carries no deadline: a passed tag holds no active
  retention

### Requirement: The deadline is a fact the control

The deadline is a fact the control plane holds about the instance, not one
the on-instance daemon reports: it SHALL be present for a stopped instance
the sweep would otherwise terminate, and absent for an environment with no
instance at all. A control plane that predates the field SHALL simply omit
it, with no error: every reader of the reply treats an absent deadline as
"no active retention" rather than as a failure.

#### Scenario: An untagged or instance-less environment carries no deadline

- **WHEN** the user reads the stats of an instance with no Retain-Until tag,
  or of an environment with no instance
- **THEN** the reply carries no deadline

#### Scenario: An older control plane is read without error

- **WHEN** the user reads the stats of an environment whose control plane
  predates the field
- **THEN** the read succeeds, the deadline is simply absent, and the rest of
  the report renders as before

### Requirement: The client SHALL map the deadline onto

The client SHALL map the deadline onto the shared stats shape every fleet
and cloud stats surface reads from, so a dashboard panel, a one-shot fleet
report, and a one-shot cloud report cannot word the same read differently.

#### Scenario: Every format carries the deadline

- **WHEN** the user reads the stats of a retained environment with `bar`,
  `table`, or `json` output
- **THEN** each output carries the deadline in its own idiom on the active
   figure's line, and each omits it when the read carries none

### Requirement: The deadline SHALL be reported on the

The deadline SHALL be reported on the report's active-figure line — rendered
by the client as a relative remaining time, e.g. `keep for 2h`, not the
absolute timestamp — in every format the command supports, and omitted in
every format when the read carries none, following the same omission rule
the active figure uses for a figure it does not have.

#### Scenario: The relative time carries no seconds

- **WHEN** the user reads the stats of a retained environment whose deadline
  is two hours, five minutes, and thirty seconds away
- **THEN** the report's active-figure line renders `keep for 2h 5m`

### Requirement: The relative remaining time SHALL be worded

The relative remaining time SHALL be worded in hours and minutes only, with
any zero unit dropped — `keep for 2h`, `keep for 1h 30m`, `keep for 24m` —
and SHALL NOT carry a seconds component: a keep is set in minutes or hours,
and in a panel that re-renders, a seconds figure changes on every refresh
without changing what the operator can do about it.

#### Scenario: A whole-hour or whole-minute deadline drops zero units

- **WHEN** the user reads the stats of a retained environment whose deadline
  is exactly two hours away, and later of one that is exactly twenty-four
  minutes away
- **THEN** the report's active-figure line renders `keep for 2h`, and later
  `keep for 24m`

### Requirement: A remaining time of less than a

A remaining time of less than a minute SHALL still render — as `keep for 1m`
— so the figure is present for any future deadline and absent only once the
deadline has passed.

#### Scenario: A sub-minute keep still renders

- **WHEN** the user reads the stats of a retained environment whose deadline
  is forty-five seconds away
- **THEN** the report's active-figure line renders `keep for 1m`

### Requirement: The stats reply carries the engine's generation speed

When the on-instance daemon's metrics reply carries a current generation
speed — the engine's own generation rate in tokens per second, present only
while the engine runs and has printed a timing figure since the last
sampling tick — the stats reply SHALL carry it through unchanged, the same
way the retained history readings ride the relay.

#### Scenario: A generating engine's speed rides the reply

- **WHEN** the user reads the stats of a running instance whose daemon reports a current generation speed
- **THEN** the reply carries that figure, and every surface reading the reply shows it as the speed figure

#### Scenario: A quiet engine reports no current speed

- **WHEN** the user reads the stats of a running instance whose daemon reports no current generation speed (an engine that printed no figure since the last tick, or one that reports none)
- **THEN** the reply omits the figure, and the surfaces reading it omit or zero the speed row per the speed row's own rule

### Requirement: The reply SHALL omit the figure when

The reply SHALL omit the figure when the daemon's reply carries none (an
engine that reports no speed, a quiet engine, or a daemon that predates the
figure), when the instance is stopped, and when the daemon is unreachable,
and no reader SHALL treat an absent figure as a rate of zero.

#### Scenario: A stopped instance reports no current speed

- **WHEN** the user reads the stats of a stopped instance
- **THEN** the reply carries no current generation speed, and any history readings it carries keep their own speed points

### Requirement: The client SHALL map the figure onto

The client SHALL map the figure onto the shared stats shape every fleet and
cloud stats surface reads from, so a dashboard panel, a one-shot fleet
report, and a one-shot cloud report cannot word the same read differently.

#### Scenario: An unreachable daemon omits the figure

- **WHEN** the control plane cannot reach the instance's daemon to collect metrics
- **THEN** the reply carries no current generation speed, and the rest of the report renders as it does today

### Requirement: The stats reply shows a lifecycle in progress

While a start or stop is in progress — a lock held or a lifecycle record
fresh — and the instance is absent, stopped or still pending, the stats reply
SHALL report the state as `starting` for a start or `stopping` for a stop
rather than the instance's own state, so the metrics view and the dashboard
report the same lifecycle state as the status view. While the instance is
running, the stats reply SHALL report the instance's own state, as it does
today.

#### Scenario: A capacity-waiting start reads as starting

- **WHEN** the launch was refused for want of capacity, the client is waiting to retry, and a client reads the environment's stats
- **THEN** the reported state is `starting`

#### Scenario: A running instance reports its own state

- **WHEN** the instance is running
- **THEN** the reported state is the instance's own (`running`)

#### Scenario: A stop reads as stopping

- **WHEN** a stop is in flight and a client reads the environment's stats
- **THEN** the reported state is `stopping`

#### Scenario: No lifecycle action reports the instance's own state

- **WHEN** no start holds the lock and no lifecycle record is fresh
- **THEN** the reported state is the instance's own

### Requirement: An in-progress stats reply carries the record

While a lifecycle action is in progress, the stats reply SHALL carry the
record's phase, its time written, its nominal retry time and its seed id when
one is present, so every client reads the same situation the triggering
client sees.

#### Scenario: A seeding start carries the seed id

- **WHEN** the start is waiting for the weights to seed and a client reads the environment's stats
- **THEN** the reply carries the seed id

#### Scenario: A capacity-waiting reply carries the phase, time and retry time

- **WHEN** the launch was refused for want of capacity, the client is waiting to retry, and a client reads the environment's stats
- **THEN** the reply carries the phase, the time the record was written and the nominal retry time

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
