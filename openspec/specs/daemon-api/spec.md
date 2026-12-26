# daemon-api Specification

## Purpose

The daemon's control HTTP API: which endpoints exist, what they accept and
return, how they authenticate, and the rules for exposing them. This is the
surface every remote caller speaks — the control-plane Lambdas that curl it
over SSM, and a fleet client across the network.

Two things shape it. It can start and stop processes, so exposure is guarded:
a non-loopback listen without a bearer token refuses to start outright rather
than serving unauthenticated. And it answers questions rather than handing out
raw material — status reports how long the engine has been idle, not the
counters a caller would have to compare for itself.

## Requirements

### Requirement: API exposure

`spinloop daemon` SHALL always expose the control API — it is the command's
purpose. `spinloop serve` SHALL remain a foreground-only command and SHALL NOT
expose the control API; serve SHALL have no daemon or API flag.

#### Scenario: The daemon exposes the API

- **WHEN** `spinloop daemon` runs with no API flags
- **THEN** the control API listens on the default address

#### Scenario: Loopback shorthand

- **WHEN** `spinloop daemon` runs with `--loopback` and no `--api-addr`
- **THEN** the control API listens on `127.0.0.1:4242` and — being loopback —
  needs no bearer token

### Requirement: The

The listen address SHALL default to port 4242 on all interfaces and SHALL be
overridable by flag; `spinloop daemon` SHALL also offer a `--loopback`
(short `-l`) boolean flag that binds the API to loopback on the default
port, identical to giving `--api-addr 127.0.0.1:4242`. The shorthand applies
to `spinloop daemon` only; `spinloop serve` has no API listen-address flag.

#### Scenario: Loopback with an explicit address is a conflict

- **WHEN** `spinloop daemon` is given both `--loopback` and `--api-addr <addr>`
- **THEN** it fails at startup naming both flags, rather than choosing one

#### Scenario: Foreground serve is API-off by default

- **WHEN** a user runs `spinloop serve` without API flags
- **THEN** no control API listens

### Requirement: Bearer-token authentication

The API SHALL authenticate requests with a bearer token compared against the
token configured for the process. The token MAY be supplied three ways: a
file naming it (`--api-token-file`), the environment (`SPINLOOP_API_TOKEN`),
or literally on the command line (`--api-token`). Giving more than one SHALL
fail naming the conflict rather than picking one. Requests without the
correct token SHALL be rejected with `401` and no state change.

#### Scenario: Wrong token is rejected

- **WHEN** an API request carries a missing or incorrect bearer token
- **THEN** the response is `401` and no engine state changes

#### Scenario: A token file is read

- **WHEN** the daemon is given a file naming its token
- **THEN** requests carrying that token are accepted, and the file's
  surrounding whitespace is not part of it

### Requirement: When no token is configured

When no token is configured, the API SHALL refuse to listen on a
non-loopback address and SHALL say why; listening on loopback without a
token SHALL be allowed. The three are peers.

#### Scenario: A missing token file fails at startup

- **WHEN** the daemon is given a token file that cannot be read
- **THEN** it fails at startup naming the path, rather than listening with no
  token

#### Scenario: Two sources are a conflict

- **WHEN** the daemon is given both a literal token and a token file
- **THEN** it fails naming both, rather than choosing one

### Requirement: The behaviour described here SHALL apply

The behaviour described here SHALL apply. That this token may be given on a
command line while the engine's key may not is a distinction rather than an
inconsistency: this token is configured locally, by whoever runs the daemon,
on a machine they have already decided to trust with it, whereas the
engine's key is set remotely by a client and persists on the node
afterwards. A single "never on a command line" rule covered both and was too
broad for the first.

#### Scenario: Tokenless non-loopback listen refuses to start

- **WHEN** the API would listen on a non-loopback address and no token is
  configured
- **THEN** startup fails with an error explaining a token is required for
  non-loopback exposure, naming every way one can be supplied

### Requirement: The trade-off SHALL be documented with the

The trade-off SHALL be documented with the command: a command line is
readable by every local user, so a token given that way is disclosed to
anyone with a shell on that machine, while the file and environment forms
carry no such exposure. The documentation SHALL name the file form as the
one to use from a service manager, where a literal would otherwise sit in a
unit file *and* in the process list.

#### Scenario: Tokenless loopback is permitted

- **WHEN** the API listens on a loopback address with no token configured
- **THEN** the API serves requests without authentication

### Requirement: Control endpoints

The API SHALL provide JSON endpoints to: report status (engine state, what
is being served, the context size the engine was started with, the engine
log path, when the engine was last active, and the daemon's spinloop
version); start the engine; stop the engine; return collected metrics; and
accept a deploy config.

#### Scenario: Status reports the supervised state

- **WHEN** a status request is made
- **THEN** the response reports the engine state, the model/runner being served (when known), the context size the engine was started with (when known), the engine log path, and the spinloop version

#### Scenario: Status reports engine activity

- **WHEN** a status request is made while an engine is running that has served work
- **THEN** the response reports the last-active timestamp and the number of seconds since it

#### Scenario: Status omits activity when there is none to report

- **WHEN** a status request is made on a daemon that has never started an engine
- **THEN** the response carries no last-active timestamp and no idle duration

### Requirement: Status SHALL report the engine's last-active time

Status SHALL report the engine's last-active time as an RFC 3339 timestamp
and the idle duration derived from it in seconds, so a caller can judge
idleness from a decision the daemon has already made rather than from raw
counters it would have to compare itself. Both SHALL be omitted when no
engine has ever run, and neither SHALL be inferred by the caller from any
other field.

#### Scenario: Start body is rejected while running

- **WHEN** a start request carrying a deploy config arrives while an engine is running
- **THEN** the request fails as already-running, the running engine is untouched, and the carried config is not stored

#### Scenario: Stop is idempotent

- **WHEN** a stop request is made while no engine is running
- **THEN** the response succeeds, reporting the engine as not running

### Requirement: Status SHALL also report the daemon's spinloop

Status SHALL also report the daemon's spinloop version as a string, set from
the binary's build-time version variable. This enables remote callers to
verify which spinloop release the node is running without SSH access. The
context size SHALL be reported alongside the model and served name — the
window the engine was started with — and omitted when the engine was not
started from a config that declares one, the same terms the served name is
omitted on.

#### Scenario: Stop never ends the daemon

- **WHEN** a stop request stops the engine under `spinloop daemon`
- **THEN** the daemon and its API keep running, and a later start request succeeds

#### Scenario: Metrics endpoint returns collected stats

- **WHEN** a metrics request is made
- **THEN** the response is the in-process collected metrics in the rendering-compatible stats shape

### Requirement: Metrics reports engine activity

The metrics endpoint SHALL report the engine's last-active time as an RFC
3339 timestamp and the idle duration derived from it in seconds, on exactly
the terms the status endpoint already uses: both present or both absent, and
both absent until an engine has run. The two endpoints SHALL draw on the
same activity record rather than each keeping its own, so a caller cannot
see one answer from status and a different answer from metrics at the same
moment.

#### Scenario: Metrics reports activity for a running engine

- **WHEN** a metrics request is made while an engine is running that has
  served work
- **THEN** the response reports the last-active timestamp and the number of
  seconds since it, alongside the token and system figures

#### Scenario: Metrics and status agree

- **WHEN** a metrics request and a status request are made against the same
  daemon
- **THEN** both report the same last-active time

### Requirement: A metrics request that scrapes the

A metrics request that scrapes the engine's counters SHALL feed that reading
into the record exactly as the background sampler does, so polling metrics
refreshes the shared answer rather than racing it. The activity fields SHALL
be reported whatever the engine's state.

#### Scenario: Metrics omits activity when there is none

- **WHEN** a metrics request is made on a daemon that has never started an
  engine
- **THEN** the response carries no last-active timestamp and no idle duration

### Requirement: Where the

Where the metrics endpoint omits the running-engine figures — the token
counters and the host's GPU, CPU and memory readings — for an engine that is
not running, it SHALL still report last-active and idle, because the record
survives a stop precisely so it can answer after one.

#### Scenario: A stopped engine still reports its last activity

- **WHEN** a metrics request is made after the engine has been stopped
- **THEN** the response reports the last-active time and idle duration, even
  though it reports no token or system figures

### Requirement: Engine log endpoint

The API SHALL provide a read-only JSON endpoint returning the supervised
engine's captured output — the same output whose path status reports — so a
caller can read what the engine said without shell access to the machine.
Reading logs SHALL NOT change the engine's state, and SHALL be reachable
whether the engine is running, stopped or crashed: the output of a crash is
wanted precisely when the engine is no longer there to ask.

#### Scenario: Reading a running engine's output

- **WHEN** a logs request is made while the engine is running and has produced
  output
- **THEN** the response carries that output
- **AND** the engine's state is unchanged

#### Scenario: Reading after a crash

- **WHEN** the engine has exited and a logs request is made
- **THEN** the response still carries the output it produced before exiting

### Requirement: Log reads are bounded and resumable

A logs response SHALL be bounded: the endpoint SHALL never return the whole
file merely because no bound was asked for, since an engine's log grows
without limit and the daemon does not rotate it. A caller SHALL be able to
state how much it wants, and the endpoint SHALL cap that at a limit of its
own so a client cannot ask a node to read an unbounded amount into memory.

#### Scenario: An unbounded request is still bounded

- **WHEN** a logs request states no bound
- **THEN** the response carries at most the endpoint's own maximum
- **AND** it is taken from the end of the log, not the beginning

### Requirement: With no position stated, the response SHALL

With no position stated, the response SHALL carry the **end** of the log —
the most recent output — rather than its beginning, because the recent end
is what diagnosis needs. Every response SHALL carry the position immediately
after what it returned, and a caller supplying that position SHALL receive
only what has been appended since.

#### Scenario: A cursor returns only what is new

- **WHEN** a caller repeats a logs request with the position from its previous
  response
- **THEN** the response carries only the output appended since that position
- **AND** it carries a new position for the next request

### Requirement: Following a log SHALL therefore be exact

Following a log SHALL therefore be exact: no overlap window, no duplicate
suppression, no reliance on timestamps the output may not carry.

#### Scenario: Nothing new yields nothing

- **WHEN** a caller supplies the current end position and the engine has
  written nothing since
- **THEN** the response carries no output and the same position

### Requirement: A log that cannot be read is reported, not faked

The endpoint SHALL distinguish the states a caller can act on rather than
returning an empty log for all of them. When no log file exists — no engine
has ever run on this node, or the daemon was configured to forward output to
its own stdio instead of a file — the response SHALL say so distinctly from
a log that exists and is empty.

#### Scenario: No engine has ever run

- **WHEN** a logs request is made on a node whose engine has never started
- **THEN** the response reports that there is no log to read
- **AND** it is distinguishable from an engine that ran and logged nothing

### Requirement: When a supplied position no longer makes

When a supplied position no longer makes sense because the log is shorter
than it — the file was truncated or replaced underneath the caller — the
response SHALL report that rather than silently returning nothing, so the
caller can resume from the end instead of waiting forever on a position that
will never be reached.

#### Scenario: The log was truncated under the caller

- **WHEN** a caller supplies a position beyond the log's current end
- **THEN** the response reports that the position is no longer valid
- **AND** it carries the log's current end so the caller can resume

### Requirement: Status reports the engine's endpoint

Status SHALL report where the supervised engine serves: the port it listens
on, the OpenAI-compatible path prefix under it when that is not the default,
whether the bind is loopback-only, and whether the engine requires an API
key.

#### Scenario: A running engine reports where it serves

- **WHEN** a status request is made while an engine is running
- **THEN** the response reports the engine's port, whether the bind is
  loopback-only, and whether it requires a key

#### Scenario: The engine port is distinct from the API port

- **WHEN** a status request is made on a daemon whose control API and engine
  listen on different ports
- **THEN** the reported engine port is the engine's, not the API's

### Requirement: This is

This is the one thing about a node a remote caller cannot work out for
itself — the engine's port is not the control API's, and nothing in the
reply implies it — so a router asking "where do I send inference?" gets an
answer rather than a guess. The engine endpoint SHALL be omitted when no
engine is running: an address for a process that does not exist is worse
than no address. The reported key requirement SHALL say only whether a key
is needed.

#### Scenario: A gated engine says so without saying what

- **WHEN** a status request is made while an engine started with an API key is
  running
- **THEN** the response says a key is required and carries no key value

### Requirement: The API

The API SHALL NOT return the engine's key under any endpoint: a caller
authorised to drive a node is not thereby authorised to be handed its
engine's credential.

#### Scenario: No engine, no endpoint

- **WHEN** a status request is made while the engine is idle, stopped, or
  crashed
- **THEN** the response carries no engine endpoint

### Requirement: Status and metrics report engine readiness

While an engine is running, and its runner has a known way to check, the
daemon SHALL background-check whether the engine can actually answer
inference requests, distinct from the supervisor's own `running` state,
which the process reaching a `running` supervisor state does not guarantee —
the process can be alive while still loading weights.

#### Scenario: A freshly started engine is not yet ready

- **WHEN** a status or metrics request is made while an engine has just
  started and has not yet answered its own health check successfully
- **THEN** the response reports the engine not ready

#### Scenario: A warmed-up engine reports ready

- **WHEN** a status or metrics request is made while the engine has answered
  its own health check successfully
- **THEN** the response reports the engine ready

### Requirement: The check SHALL be a health request

The check SHALL be a health request against the engine's own endpoint,
accepting an authenticated response the same as an unauthenticated healthy
one, so a key-gated engine is not reported unready merely for being gated.

#### Scenario: Status and metrics agree

- **WHEN** a status request and a metrics request are made against the same
  daemon at the same moment
- **THEN** both report the same readiness

#### Scenario: A gated engine is not penalised for requiring a key

- **WHEN** the running engine was started with an API key and its health
  check answers unauthenticated
- **THEN** the daemon still reports it ready, not unready

### Requirement: The result SHALL be reported on both

The result SHALL be reported on both `/v1/status` and `/v1/metrics`, on the
same terms `lastActiveAt`/`idleSeconds` already are: drawn from one shared
record, so a caller cannot see one answer from status and a different one
from metrics at the same moment. The readiness field SHALL be absent — not
`false` — when it does not apply: the engine is not running, the runner has
no known health-check convention, or the daemon predates this check.

#### Scenario: A runner with no known health check reports no readiness

- **WHEN** the running engine's runner has no established health-check
  convention
- **THEN** the response carries no readiness field, rather than a false
  "not ready"

### Requirement: A caller SHALL treat an absent field

A caller SHALL treat an absent field as unknown, not as unready, so an older
daemon or an unsupported runner is not mistaken for a stuck one.

#### Scenario: An idle daemon reports no readiness

- **WHEN** a status or metrics request is made while no engine is running
- **THEN** the response carries no readiness field

### Requirement: Metrics endpoint reports the system-reading history

The metrics endpoint SHALL include, alongside the current readings, the
history of system readings the daemon retains: one entry per sampler tick
while an engine was running, each carrying its time and that tick's CPU,
memory, and per-GPU utilisation and memory readings. The history SHALL cover
at most the last 10 minutes at the sampler's cadence.

#### Scenario: History grows while the engine runs

- **WHEN** an engine has been running for several sampler ticks and a metrics
  request is made
- **THEN** the response includes one history entry per tick, each stamped with
  its time, covering up to the last 10 minutes

#### Scenario: A stopped engine still reports its history

- **WHEN** a metrics request is made after the engine has been stopped
- **THEN** the response still includes the readings taken before the stop,
  though the current running-engine figures are omitted

### Requirement: It SHALL persist when

It SHALL persist when the engine stops — the readings taken before the stop
remain, so a caller can see what the engine was doing until it stopped — and
SHALL be cleared when the next engine starts, so one engine's readings are
never reported against another. Where no engine has run in this daemon's
life, or no reading has been taken, the field SHALL be omitted rather than
empty.

#### Scenario: A new engine clears the previous history

- **WHEN** an engine is stopped and a later engine is started, and a metrics
  request is made
- **THEN** the history holds only the later engine's readings

#### Scenario: No history yet is absent, not empty

- **WHEN** a metrics request is made on a daemon that has never run an engine
- **THEN** the response carries no history field

### Requirement: Status reports the name the model is served under

Status SHALL report, beside the model id it already reports, the name the
engine serves the model under — the deploy config's served name — when the
stored config names one. A router that sees only status needs the name a
request will carry: a client that started the engine under an alias
addresses it by that alias, and matching a request only against the model id
would not recognise the node.

#### Scenario: An aliased engine reports both names

- **WHEN** an engine was started from a config that names both a model and a
  served name, and a status request is made
- **THEN** the response reports the model id and the served name

### Requirement: The served name SHALL be omitted when

The served name SHALL be omitted when the stored config names none, and the
model id SHALL be reported on the same terms it is today whatever the served
name is.

#### Scenario: No served name, no field

- **WHEN** an engine was started from a config that names no served name, and a
  status request is made
- **THEN** the response reports the model id and carries no served name

### Requirement: Metrics reports the host's last sampled reading

The metrics endpoint's host figures — the GPU, CPU and memory readings —
SHALL be the background sampler's last reading, not a collection taken on
the request: one collection per tick serves the retained history and the
reported reading together, and reading the host's CPU costs a command that
takes longer the busier the host is, so a request that collected inline
would block on exactly the machine a caller is watching.

#### Scenario: A running engine's metrics report the sampled reading

- **WHEN** an engine has been running long enough for a sampling tick, and a
  metrics request is made
- **THEN** the response's host figures are the sampler's last reading, at most
  one sampling interval old

#### Scenario: No reading yet, no figures

- **WHEN** an engine has just started and no sampling tick has landed a
  reading, and a metrics request is made
- **THEN** the response carries no host figures

### Requirement: A reported figure SHALL be at most

A reported figure SHALL be at most one sampling interval stale. Before the
first reading has landed, the host figures SHALL be absent rather than zero
or a fresh collection. A start after a stop SHALL drop the previous engine's
reading, so a new engine does not report the host's figures as they stood
for the last one.

#### Scenario: A failed reading reports its errors

- **WHEN** the sampler's last system reading failed, and a metrics request is
  made
- **THEN** the response reports the failure among its errors, naming the
  source, and carries no figures the reading did not yield

### Requirement: A reading's collection failures SHALL be reported

A reading's collection failures SHALL be reported among the response's
errors, naming the source: with no collection taken on the request, the
reading is the only place a broken source is reported from.

#### Scenario: A start after a stop drops the previous reading

- **WHEN** an engine is stopped and a new engine is started, and a metrics
  request is made before the new engine's first tick
- **THEN** the response carries no host figures from the previous engine

### Requirement: Metrics reports generation speed

The metrics endpoint SHALL report the engine's last parsed generation speed,
in tokens per second, alongside the token counters while the engine is
running and its output has carried a timing figure since the last sampling
tick.

#### Scenario: A generating engine reports its speed

- **WHEN** a metrics request is made against a running engine that has emitted
  timing figures
- **THEN** the response carries the latest parsed tokens-per-second figure

### Requirement: The reading SHALL be absent while the

The reading SHALL be absent while the engine is stopped, and absent while a
running engine has generated nothing since the last tick, rather than
reported as zero or as its last known value: the figure answers "how fast is
it generating right now", and a stopped or quiet engine has no answer.

#### Scenario: A stopped engine reports no current speed but keeps the history

- **WHEN** a metrics request is made after an engine that had been generating
  is stopped
- **THEN** the response carries no current speed figure, while the history
  entries taken during generation still carry their speed points

### Requirement: The history entries SHALL additionally carry, per

The history entries SHALL additionally carry, per entry, an optional speed
point for a tick whose interval saw a timing figure, on the same retention
terms as the entry's other figures — surviving a stop and cleared by the
next engine's start.

#### Scenario: A quiet engine lets the figure lapse

- **WHEN** a metrics request is made against a running engine whose last
  timing figure predates the last sampling tick
- **THEN** the response omits the current speed figure, the token counters
  remaining as they are

### Requirement: The behaviour described here SHALL apply. Both the

The behaviour described here SHALL apply. Both the current reading and the
history points are optional on the wire: an engine that reports no speed,
and a daemon that predates the figure, simply omit them, and a consumer
treats their absence as "not reported", never as zero.

#### Scenario: An engine or daemon without the figure omits it

- **WHEN** a metrics request is made against an engine that emits no timing
  figure, or a daemon that predates the figure
- **THEN** the response carries no speed field and no history entry carries a
  speed point, and every other figure is reported as before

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

### Requirement: Engine instances are explicitly addressable
The daemon SHALL list every engine instance and expose status, metrics, and logs for one instance at a time under `/v1/engines/{instanceId}`. Each successful start SHALL return its new `instanceId`.

#### Scenario: List and inspect instances
- **WHEN** two starts have created engine instances
- **THEN** `GET /v1/engines` lists both IDs and `GET /v1/engines/{instanceId}` returns the requested instance's status

#### Scenario: Metrics and logs stay with their instance
- **WHEN** metrics or logs are requested for one instance
- **THEN** the response contains only that instance's metrics or captured output

### Requirement: Start requires a deploy config
`POST /v1/start` SHALL require a non-empty deploy-config JSON body and SHALL validate it before allocating an instance. It SHALL NOT use a stored config or stored key as a fallback.

#### Scenario: Empty start is actionable
- **WHEN** a start body is empty or whitespace
- **THEN** the response is 400 and names the required deploy-config body

#### Scenario: Invalid start allocates nothing
- **WHEN** a start body fails validation
- **THEN** no engine instance is created and no config or key is persisted

### Requirement: Stop requires exactly one explicit target
`POST /v1/stop` SHALL accept exactly one non-empty `instanceId` or `{ "all": true }`. It SHALL NOT stop all instances by default and SHALL reject empty, ambiguous, or unknown targets.

#### Scenario: Stop all is explicit
- **WHEN** a stop request carries `{ "all": true }`
- **THEN** every engine instance on that node is stopped

#### Scenario: Empty stop is refused
- **WHEN** a stop request has neither an instance ID nor `all: true`
- **THEN** the response is 400 and no engine is stopped

### Requirement: Explicit stop acknowledges a crashed instance
An explicit stop request SHALL acknowledge a crashed engine instance as `stopped`, for both a named `instanceId` and `{ "all": true }`. It SHALL NOT restart the engine or discard its captured log or activity history.

#### Scenario: A named crashed instance is acknowledged
- **WHEN** an engine instance has crashed and a stop request names its `instanceId`
- **THEN** the response and subsequent status report `stopped`, and the captured log remains readable

#### Scenario: Stop all acknowledges crashed instances
- **WHEN** a stop-all request includes a crashed instance
- **THEN** that instance is reported as `stopped` in the stop-all response and subsequent instance list

#### Scenario: The original crash remains diagnosable
- **WHEN** a crashed instance is explicitly stopped
- **THEN** the original crash record and captured output remain available, and a later start requires an explicit start request

### Requirement: Singular control routes are retired
The `/v1/status`, `/v1/metrics`, `/v1/logs`, and global `/v1/deploy-config` routes SHALL NOT be served by this alpha API revision.

#### Scenario: Old route is absent
- **WHEN** a caller uses a retired singular or global deploy-config route
- **THEN** the daemon returns 404 and directs the caller to the instance routes

### Requirement: Alias metadata and start routes
The daemon SHALL expose `GET /v1/aliases/{alias}` for safe alias metadata and `POST /v1/aliases/{alias}/start` for an alias-derived start. The start response SHALL include the new `instanceId`; an unknown alias SHALL produce an actionable not-found response and allocate nothing.

#### Scenario: Metadata route is available
- **WHEN** a caller requests metadata for a registered alias
- **THEN** the daemon returns the alias metadata without requiring a CLI subprocess

#### Scenario: Alias start returns an instance
- **WHEN** an alias start succeeds
- **THEN** the response contains the new instance ID and the instance's initial status

#### Scenario: Unknown alias allocates nothing
- **WHEN** the requested alias is not registered
- **THEN** the daemon returns 404 with a repair hint and creates no instance or credential file

### Requirement: Explicit deploy-config start is preserved
`POST /v1/start` SHALL continue to accept a complete deploy-config request body and SHALL NOT resolve an alias or use a stored config or stored key as a fallback. Alias-derived start SHALL be available only through the alias start route; the metadata route SHALL be read-only and SHALL NOT start an engine.

#### Scenario: Explicit start still works
- **WHEN** a caller sends a valid deploy config to `POST /v1/start`
- **THEN** the daemon validates and starts that explicit workload and returns its instance ID

#### Scenario: Bare explicit start remains actionable
- **WHEN** a caller sends an empty body to `POST /v1/start`
- **THEN** the daemon returns 400 naming the required deploy-config body and starts nothing

### Requirement: Remote alias API requires transport security
Remote daemon access to alias metadata or start SHALL require TLS and the configured bearer authentication. A request that fails authentication or transport validation SHALL be rejected before alias resolution, source fetching, or engine allocation. Other control API routes retain the `daemon-multi-engine` transport and authentication behaviour; optional daemon TLS is tracked in spinloop#368.

#### Scenario: Plain remote HTTP is refused
- **WHEN** a remote caller uses plaintext HTTP for an alias route
- **THEN** the daemon refuses the connection without resolving the alias or starting an engine

#### Scenario: Missing authentication has no side effects
- **WHEN** an alias request lacks the configured bearer token
- **THEN** the daemon returns 401 and performs no source fetch or engine allocation

### Requirement: Alias request preflight is sanitised
Before network I/O, the daemon SHALL validate the alias name, request body, and source-reference policy. Errors and request summaries SHALL contain only sanitised diagnostics and SHALL NOT contain credentials, credential-bearing URLs, or request or response bodies.

#### Scenario: Malformed alias request does not fetch
- **WHEN** an alias request has an invalid name or body
- **THEN** the daemon returns a sanitised 400 response and makes no network request

#### Scenario: Diagnostics do not echo secrets
- **WHEN** source resolution fails after a credential-bearing reference was supplied
- **THEN** the API error and log summary redact the credential and credential-bearing URL

### Requirement: Alias list route

The daemon SHALL expose `GET /v1/aliases` for safe alias listing, returning an `aliases` array in deterministic alias-name order and an empty array for an empty registry. Every entry SHALL have `status: "ok"` or `"missing"`. Resolved entries SHALL contain allow-listed metadata without credentials or source contents; failed entries SHALL contain only `alias` and `status`. Registry-read failures SHALL return a sanitised error.

#### Scenario: List aliases
- **WHEN** a caller requests `GET /v1/aliases` with registered aliases
- **THEN** the response contains every alias in deterministic order with `status: "ok"` for resolved entries and no credentials or source contents

#### Scenario: Empty alias registry
- **WHEN** the daemon has no registered aliases
- **THEN** the response contains an empty `aliases` array

#### Scenario: Resolution failure is sanitised
- **WHEN** any registered alias cannot be resolved
- **THEN** the response is a complete list with that alias marked `status: "missing"` and no resolver details, while other aliases remain listed

#### Scenario: Registry read failure is sanitised
- **WHEN** the daemon cannot read its alias registry
- **THEN** the response is a sanitised error and contains no partial alias list

### Requirement: Unix socket API exposure
`spinloop daemon --api-socket [<path>]` SHALL serve the existing control API over a filesystem Unix domain socket instead of a TCP listener. The socket flag SHALL be mutually exclusive with `--api-addr` and `--loopback`; existing TCP behaviour SHALL remain unchanged when it is absent.

#### Scenario: Existing routes are served over UDS
- **WHEN** a daemon is started with `--api-socket` and a client calls an existing control route over that socket
- **THEN** the route returns the same JSON response and status behaviour as it does over TCP

#### Scenario: Conflicting listener flags are refused
- **WHEN** `--api-socket` is supplied with either `--api-addr` or `--loopback`
- **THEN** startup fails naming the conflicting flags and no listener is opened

#### Scenario: TCP remains the default
- **WHEN** no socket flag is supplied
- **THEN** the existing `--api-addr` and `--loopback` behaviour is unchanged

### Requirement: Default Unix socket path
A bare `--api-socket` SHALL use `<resolved-config-dir>/daemon/spinloop.sock`, honouring `SPINLOOP_CONFIG_DIR` and `XDG_CONFIG_HOME`. An explicitly empty `--api-socket=` value SHALL be rejected rather than treated as the default.

#### Scenario: Bare flag uses the default path
- **WHEN** a daemon is started with bare `--api-socket` and no path
- **THEN** it listens at `<resolved-config-dir>/daemon/spinloop.sock`

#### Scenario: Config directory overrides the default
- **WHEN** `SPINLOOP_CONFIG_DIR` or `XDG_CONFIG_HOME` changes the resolved config directory
- **THEN** the default socket path is resolved beneath that directory's `daemon` subdirectory

#### Scenario: Explicit empty value is rejected
- **WHEN** the daemon is given `--api-socket=`
- **THEN** startup fails naming the flag and no listener is opened

### Requirement: Tokenless Unix socket exposure
Tokenless UDS SHALL be permitted only when the socket and its parent directory are owner-only. A tokenless socket in a shared or otherwise unsafe location SHALL be refused at startup. A configured bearer token SHALL continue to be enforced on UDS requests.

#### Scenario: Private tokenless socket is allowed
- **WHEN** no bearer token is configured and the UDS socket and parent directory have owner-only permissions
- **THEN** the daemon serves requests without requiring an Authorization header

#### Scenario: Unsafe tokenless socket is refused
- **WHEN** no bearer token is configured and the socket or parent directory is accessible to another user
- **THEN** startup fails with an actionable permission error and no API is exposed

#### Scenario: Configured token is still required
- **WHEN** a bearer token is configured and a UDS request omits it or supplies an incorrect one
- **THEN** the request is rejected with `401` and no engine state changes

### Requirement: Local Unix socket alias transport
Local alias operations over a UDS connection SHALL be treated as local only under the UDS security policy; they SHALL NOT be treated as TLS. Tokenless alias operations SHALL be refused before resolution or allocation when the connection is not a permitted local UDS connection, while existing remote TLS and bearer requirements SHALL remain unchanged.

#### Scenario: Private tokenless UDS alias operation is local
- **WHEN** a tokenless alias request arrives over a permitted owner-only UDS connection
- **THEN** alias metadata or start processing may proceed without TLS or a bearer token

#### Scenario: Peer text does not establish locality
- **WHEN** a UDS request carries a peer name that resembles a TCP loopback address
- **THEN** locality is determined from the actual UDS transport and its security policy, not from that peer name

#### Scenario: Remote alias security is unchanged
- **WHEN** a non-local alias request lacks the required TLS or bearer authentication
- **THEN** it is refused before alias resolution, source fetching, or engine allocation

### Requirement: Daemon ping endpoint
The daemon SHALL expose `GET /v1/ping` as a lightweight liveness endpoint returning `status` and the daemon `version`, without changing engine state or returning credentials, configuration, or source contents.

#### Scenario: Successful ping
- **WHEN** a client requests `GET /v1/ping` with the required authentication and transport
- **THEN** the daemon returns `200` with a JSON body containing `status: "ok"` and the daemon's `version`

#### Scenario: Authentication is enforced
- **WHEN** a ping request lacks the configured bearer token or supplies an incorrect token
- **THEN** the daemon returns `401` and performs no engine or alias operation

#### Scenario: Ping works over existing transports
- **WHEN** a permitted client requests ping over TCP or a permitted Unix domain socket
- **THEN** the same liveness response and authentication policy apply without changing listener behaviour

#### Scenario: Ping is read-only
- **WHEN** a ping request is made while engines are running, stopped, or crashed
- **THEN** the response reports daemon liveness only and does not start, stop, restart, or inspect an engine or alias
