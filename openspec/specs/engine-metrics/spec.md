# engine-metrics Specification

## Purpose

Collecting what a serving host knows about itself, in process: the engine's own
token and request counters scraped from its Prometheus endpoint, plus the
host's GPU, CPU and memory figures.

It is the Go home of collection that first shipped as a TypeScript Lambda
shelling `nvidia-smi`, `vmstat` and `free` onto an instance over SSM — which
worked only for the cloud, and only from outside. Every stat is optional by
design: a host with no source for one omits it rather than erroring, which is
how a machine without `nvidia-smi` reports engine stats and no GPU figures. The
shape is kept value-for-value compatible with what the existing
`spinloop cloud metrics` formatters render.

## Requirements

### Requirement: Engine stats collection

The system SHALL collect token and request statistics from a running engine
by querying the engine's own metrics endpoint over HTTP on the engine's
serving address. The collected statistics SHALL include the prompt and
generated token counts as the engine exposes them, and the engine's
cumulative request count where the engine exposes one.

#### Scenario: Running engine yields token stats

- **WHEN** metrics are collected while a supervised engine is running and
  serving requests
- **THEN** the result includes the engine's prompt token and generated token
  counts, and its request count where the engine's metrics expose one

#### Scenario: An engine without a request counter omits the figure

- **WHEN** metrics are collected from an engine whose metrics expose no
  cumulative request count
- **THEN** the result omits the request count rather than reporting zero, and
  the figures the engine does expose are present

### Requirement: A request count the engine's metrics do

A request count the engine's metrics do not expose SHALL be absent from the
collected statistics rather than reported as zero: every stat is optional by
design, and a figure no source produced is not a zero. When the engine
requires API-key authentication for its metrics endpoint, the collector
SHALL authenticate with the key the engine was started with.

#### Scenario: The engine's own arguments locate it

- **WHEN** an engine is started on a port other than its default, and no base
  URL is configured
- **THEN** the collector queries the port the engine was given, not the
  engine's default

### Requirement: The serving address SHALL be the one

The serving address SHALL be the one the engine was actually told to bind:
when the engine's command states a host or port, those SHALL determine where
the collector looks, in preference to any address configured elsewhere or
compiled in as that engine's default. An engine started on a non-default
port is the ordinary case, not an exception — a deployment that describes
what to serve without stating a base URL still binds wherever its arguments
say.

#### Scenario: A wildcard bind is collected over loopback

- **WHEN** an engine is started bound to every interface
- **THEN** the collector queries it on loopback

### Requirement: A bind naming every interface SHALL be

A bind naming every interface SHALL be read as loopback for collection
purposes. Collection is always to an engine on the same host, and a wildcard
is not an address to dial. Where the engine's command states no address at
all, the collector SHALL fall back to a configured base URL, and failing
that to the engine's default.

#### Scenario: Unreachable engine does not fail collection

- **WHEN** metrics are collected and the engine's metrics endpoint cannot be
  reached
- **THEN** the result omits engine stats, reports the rest, and the collection
  as a whole does not error

### Requirement: System stats collection

The system SHALL collect system statistics from the host: GPU utilization,
GPU memory used/total, CPU utilization, and RAM used/total. On hosts with
NVIDIA GPUs the GPU figures SHALL be sourced from `nvidia-smi`.

#### Scenario: NVIDIA host reports GPU stats

- **WHEN** metrics are collected on a host where `nvidia-smi` is available
- **THEN** the result includes GPU utilization and GPU memory used/total in
  bytes

### Requirement: On macOS

On macOS hosts the GPU SHALL be sourced from the host's I/O Kit accelerator
service, which yields GPU utilization and the GPU's name; where that service
reports no memory total or no temperature — the ordinary case on a host with
unified memory — those figures SHALL be absent rather than reported as zero.

#### Scenario: macOS host reports GPU utilisation

- **WHEN** metrics are collected on a macOS host whose accelerator service
  reports device utilization
- **THEN** the result includes a GPU with that utilization percentage and
  the accelerator's model name, and omits GPU memory and temperature rather
  than reporting them as zero

### Requirement: The collected values SHALL use the same

The collected values SHALL use the same units as the existing remote stats
pipeline (bytes for memory, percentages for utilization) so existing
rendering applies unchanged.

#### Scenario: CPU and RAM are always attempted

- **WHEN** metrics are collected on any supported host
- **THEN** the result includes CPU utilization and RAM used/total when the
  platform provides them

### Requirement: Graceful platform degradation

When a system stat's source is unavailable on the host (for example
`nvidia-smi` on a machine without NVIDIA tooling, or no accelerator service
at all on a virtualized guest), the collector SHALL omit that stat and
return the remainder, rather than failing the collection. The absence SHALL
be distinguishable from a zero value in the collected result. A source that
is *present and failing* SHALL be distinguished from one that is absent.

#### Scenario: macOS host lacks GPU stats

- **WHEN** metrics are collected on a macOS host that names no I/O Kit
  accelerator service, such as a virtualized guest
- **THEN** the result includes engine stats and available CPU/RAM figures,
  omits GPU stats, and reports no error

#### Scenario: Missing command omits only its section

- **WHEN** one system stat source is missing but others are present
- **THEN** only the missing stat is absent from the result

### Requirement: Where the collector has an address to

Where the collector has an address to query and the query fails, it SHALL
report that failure among the collected errors, naming what it tried, so a
misdirected or broken collector is visible rather than presenting as an
engine that has simply served nothing. An absent source SHALL remain silent:
reporting the routine absence of a source as an error would bury the
failures worth seeing.

#### Scenario: A failing scrape is reported, not hidden

- **WHEN** the collector has an engine address to query and the query fails
- **THEN** the result omits the engine's counters and reports an error naming
  the address it tried

#### Scenario: An engine with no metrics endpoint stays silent

- **WHEN** the engine exposes no metrics endpoint, so there is no address to
  query
- **THEN** the result omits the engine's counters and reports no error

### Requirement: Rendering-compatible stats shape

The collected metrics SHALL be expressible in the same stats shape the
`spinloop cloud metrics` formatters render (state, runner, model, GPU, CPU,
RAM, token stats, and the engine's last-active time with the idle duration
derived from it), so the existing bar, table, and JSON formats display
in-process metrics without format-specific changes. The last-active time
SHALL be carried as an RFC 3339 timestamp and the idle duration as whole
seconds.

#### Scenario: Collected metrics render with existing formats

- **WHEN** in-process metrics are rendered
- **THEN** the bar, table, and JSON formats produce output with the same
  structure as remote metrics for the same data

#### Scenario: Activity travels with the stats

- **WHEN** metrics are collected for an engine that has done work
- **THEN** the result carries the last-active timestamp and the seconds since
  it, alongside the token and system figures

### Requirement: The two SHALL travel together: either both

The two SHALL travel together: either both are present or neither is. They
SHALL be absent — rather than zero or empty — when no engine has run, so a
consumer can tell "nothing has happened yet" from "activity happened at the
epoch".

#### Scenario: No activity yet is absent, not zero

- **WHEN** metrics are collected and no engine has ever run
- **THEN** the result carries neither a last-active time nor an idle duration

### Requirement: Unlike the system and token figures, which

Unlike the system and token figures, which describe a running engine, the
last-active pair SHALL be carried whatever the engine's state, including a
stopped or crashed one — the value of keeping the record across a stop is
that it still answers when work last happened.

#### Scenario: A stopped engine still reports when it last worked

- **WHEN** metrics are collected for an engine that has been stopped after
  doing work
- **THEN** the result carries the last-active time and idle duration even
  though the running-engine figures are absent

### Requirement: Absent GPU figures render as absent

A GPU reading that carries no memory total or no temperature SHALL render
without those figures, rather than as zeros: a resource-series view SHALL
draw no memory series for a GPU whose current reading and retained history
both report no memory total, and a table GPU line SHALL omit its memory and
temperature segments when the reading carries none. The GPU's utilization
SHALL still render.

#### Scenario: A utilisation-only GPU draws one series

- **WHEN** a bar or gauge view renders a GPU whose readings never carry a
  memory total
- **THEN** the output includes the GPU utilization series and no GPU memory
  series

#### Scenario: A GPU with memory still draws both series

- **WHEN** a bar or gauge view renders a GPU whose current reading or any
  retained sample carries a memory total
- **THEN** the output includes both the utilization and the memory series,
  as before

### Requirement: The behaviour described here SHALL apply

The behaviour described here SHALL apply. This keeps the shape's own rule —
an absent figure is not a zero — true of the rendered output as it is of the
collected one.

#### Scenario: Table omits the segments a reading lacks

- **WHEN** the table format renders a GPU line whose reading carries no
  memory total and no temperature
- **THEN** the line shows the GPU's name and utilization with no `mem=` and
  no `temp=` segment, and a GPU reading that does carry them shows them as
  before

### Requirement: Generation speed from engine output

The system SHALL parse a generation speed — tokens per second — from the
engine's own captured output lines. An engine that reports the figure in its
structured log, llama.cpp's `print_timing` lines carrying `tg = 3.87 t/s`
and `tg_3s = 5.29 t/s` today, yields it.

#### Scenario: A timing line yields the speed

- **WHEN** a captured engine line carries `tg =  12.34 t/s` and no `tg_3s` figure
- **THEN** the collected reading carries a generation speed of 12.34 tokens per second

#### Scenario: An average is not the current rate

- **WHEN** a captured line carries both `tg = 3.87 t/s` and `tg_3s = 5.29 t/s`
- **THEN** the collected reading carries 5.29 tokens per second — the three-second rate, and not the whole-task average `tg` names

### Requirement: The figure read SHALL be the line's

The figure read SHALL be the line's three-second rate (`tg_3s`) where the
line carries a usable one, and SHALL fall back to the instantaneous rate
(`tg`) where it carries none or the three-second figure is not usable — the
shorter window answers "how fast is it generating now", which is the figure
the speed is for, while `tg` averages the whole task and lags a rate that
has changed.

#### Scenario: An engine without timing lines reports none

- **WHEN** metrics are collected while the running engine's output carries no timing line
- **THEN** the result omits the generation speed rather than reporting zero

#### Scenario: A line without an instantaneous rate still yields the speed

- **WHEN** a captured line carries only a `tg_3s = 5.29 t/s` figure
- **THEN** the collected reading carries a generation speed of 5.29 tokens per second

### Requirement: Rates the line carries under other labels

Rates the line carries under other labels — prompt-evaluation speed among
them — SHALL not be read as it. The speed is an optional stat on the same
terms as every other: an engine whose metrics carry no such figure and whose
output carries no timing line, and an engine run where its output is not
captured, report the speed absent rather than reported as zero.

#### Scenario: An unusable three-second figure falls back

- **WHEN** a captured line carries an unusable `tg_3s` figure — zero or an unparsable number — beside a usable `tg` figure
- **THEN** the collected reading carries the `tg` rate

#### Scenario: Other rates yield nothing

- **WHEN** a captured line carries a prompt-evaluation rate with no `tg` or `tg_3s` figure
- **THEN** no speed is yielded from that line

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
