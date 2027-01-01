# fleet-factory Specification

## Purpose

Let a backlog of work run against a fleet at a pace the run declares: the
`spinloop factory` command holds the work items, admits them while its
own concurrency limits allow, and runs each admitted item as a one-shot agent
whose inference goes through the fleet's gateway — which routes each request
by the model the item names. The command knows the fleet only as the gateway
it dispatches to.

## Requirements

### Requirement: The factory command

`spinloop factory` SHALL run as a long-running foreground process, the
way `spinloop gateway` and `spinloop serve` do: its lifecycle is the
process's, and it is a top-level command beside them. It SHALL take the
address of a fleet's gateway and the path of its work items file, and
open the state the `state:` section of `factory.yaml` names last
among its startup questions: a backlog another factory holds, or a table
that does not answer, fails the command naming the fix, creating
nothing.

#### Scenario: A gateway and an items file drive the command

- **WHEN** the operator runs the command naming a reachable gateway and an
  items file, with the gateway's token in the environment
- **THEN** it checks the gateway answers and works the items file's backlog

#### Scenario: A fleet file names the gateway

- **WHEN** the operator runs the command naming no gateway, and the fleet
  file — the one the fleet flag or `SPINLOOP_FLEET` names, or the file in the
  working directory — names a gateway in its section
- **THEN** the command works against that gateway, authenticating under the
  section's token variable where the token flag was not given, the token's
  value read from the environment first, then the `.env` beside the file

#### Scenario: An unreachable shared backlog fails startup

- **WHEN** the section names a DynamoDB backlog whose table the identity
  cannot reach
- **THEN** the command fails naming the table and the fix before it works
  an item, having created nothing

### Requirement: The behaviour described here SHALL apply

The behaviour described here SHALL apply. The gateway's address comes from
an explicit flag, or — where no flag is given — from the `gateway` section
of a fleet file, the one an explicit fleet flag or `SPINLOOP_FLEET` names or
the file in the working directory; the flag, where given, wins. The items
file is a flag with a default of `./work.yaml` in the working directory.

#### Scenario: No gateway anywhere stops the command

- **WHEN** the operator names no gateway, and no readable fleet file — or
  none whose section names a gateway — is to hand
- **THEN** the command fails before it works an item, naming the flag and
  the file

### Requirement: It SHALL authenticate to the gateway with

It SHALL authenticate to the gateway with a bearer token resolved the way
the fleet file's gateway section resolves one: a flag naming the environment
variable, defaulting to `OPENAI_API_KEY` — the section's own variable where
the gateway comes from the file and the flag was not given — and, where the
gateway comes from the file, the value read from the process environment
first, then the `.env` beside the fleet file.

#### Scenario: An unreachable gateway stops the command

- **WHEN** the operator runs the command naming a gateway that does not
  answer, or that refuses its token
- **THEN** the command logs a warning naming the gateway and what went
  wrong, works no item until the gateway answers, and ends only where the
  declared patience is outlasted or the operator interrupts

### Requirement: The fleet file, where the command reads

The fleet file, where the command reads it, is read for the gateway's
address and the token's variable and nothing else: no node fact in it
reaches the run, and the gateway is the run's only view of the fleet. Where
neither a flag nor a readable fleet file's section names a gateway, the
command SHALL fail before it works an item, naming the flag and the file.

#### Scenario: A loopback API takes no token

- **WHEN** the operator runs the command with a loopback listen address, and
  no API token set
- **THEN** the work list API serves on that address, and its requests take
  no token

### Requirement: A

A gateway it cannot reach, or will not authenticate it to, SHALL leave the
command running degraded with a warning naming the gateway, unless the
declared patience is outlasted — then the command stops with a message
naming the gateway. The command SHALL take a `--create-item-dirs` flag,
defaulting to false: where it is set, the factory creates an item's missing
directory before launching its agent; where it is not, a missing directory
fails the item.

#### Scenario: A non-loopback API without a token refuses

- **WHEN** the operator runs the command with a non-loopback listen address,
  and no API token set
- **THEN** the command fails before it works an item, naming the token

### Requirement: The command SHALL take a `--listen` flag

The command SHALL take a `--listen` flag, defaulting to loopback port 4010:
where it is set, the factory serves the work list API on that address
for the life of the run.

#### Scenario: The API token is its own

- **WHEN** the operator runs the command against a gateway that has a
  token, with the API token set
- **THEN** the API authenticates on its own token, and the gateway's token
  is not what its requests present

### Requirement: The command SHALL take a `--loopback` flag

The command SHALL take a `--loopback` flag selecting loopback port 4010,
and SHALL refuse to run the API on a non-loopback address unless an API
token is set. It resolves the token from `--api-token`, `--api-token-file`,
the `SPINLOOP_WORK_API_TOKEN` environment, and that variable in the `.env`
beside the factory.yaml the run loaded — the items file's directory where
none was read — and SHALL NOT write the token anywhere.

#### Scenario: A listen address that conflicts is refused

- **WHEN** the operator gives both a loopback flag and a listen address, or
  an address that is not loopback with no token
- **THEN** the command fails before it works an item, naming the conflict

#### Scenario: The .env beside factory.yaml feeds the token

- **WHEN** an operator runs the command on a non-loopback address with
  `SPINLOOP_WORK_API_TOKEN` set in the `.env` beside its factory.yaml and
  nowhere else
- **THEN** the command serves the API with that token, and the same run
  with the `.env` removed is refused

#### Scenario: The environment outranks the file

- **WHEN** the variable is exported and the `.env` beside factory.yaml
  sets it differently
- **THEN** the exported value is the token: the file fills only a gap

### Requirement: The behaviour described here SHALL apply. The API

The behaviour described here SHALL apply. The API token is the
factory's own: it is distinct from the gateway's token and is not
inherited from any environment variable the command itself uses.

#### Scenario: Startup prints the work list on a terminal

- **WHEN** the command starts with standard output a terminal, and the
  items file carries items
- **THEN** after the startup banner, the command prints the work list as a
  table — a heading row and one aligned row per item, id, state, model,
  started and ended — the same table `spinloop work list` prints

### Requirement: Once the work list API is ready

Once the work list API is ready and before the run's first admission pass,
the command SHALL print the startup banner — the items file, the gateway,
the backlog count, and the work list API's address — followed by the work
list itself, in the form `spinloop work list` prints it: a table where
standard output is a terminal, plain tab-separated lines otherwise.

#### Scenario: Startup prints the work list on a pipe

- **WHEN** the command's standard output is piped into another program
- **THEN** after the startup banner, the command prints one plain
  tab-separated line per item, in the items file's order, with no
  decoration

### Requirement: The

The list SHALL be the run's own view of the items, the one the work list API
would answer at that moment, so a restart's recovered state — an item
already recorded done, failed, or running — shows the way it would show to a
caller of the API.

#### Scenario: A restart's recovered state shows at startup

- **WHEN** the command starts against an items file whose state beside it
  already records an item done, failed, or running from a prior run
- **THEN** the startup work list shows that item in its recorded state, not
  backlog

### Requirement: Serving the work list API

The factory SHALL serve a work list API for the life of the run, on the
address its `--listen` flag names.

#### Scenario: The run's view answers the list

- **WHEN** the run's loop admits an item and a request reads the list
- **THEN** the list shows the item running, against the model it runs with

#### Scenario: A new item enters through the API

- **WHEN** a request posts an item to the API
- **THEN** the run's view holds it, the items file holds it, and the loop's
  next pass may admit it

### Requirement: The API's paths SHALL be

The API's paths SHALL be: - `GET /` — the list of the items file's items as
the run holds them: each item's id, state, and the model it runs against. -
`GET /log/<id>` — the output of the item named, where the run keeps it. -
`POST /` — a new item: the run admits it to the backlog, writes it to the
items file, and the items file stays the source of truth. - `DELETE /<id>`

#### Scenario: An item comes out through the API

- **WHEN** a request removes an item from the backlog, or aborts one that is
  running
- **THEN** the run's view no longer holds it in that state, the items file
  no longer holds it where it is removed, and an aborted item's agent is
  stopped and its item back in the backlog
  — an item out of the backlog: the run removes it from the items file and its state. - `POST /abort/<id>` — an item out of the running: the run stops its agent, puts the item back in the backlog, and writes that to the items file and its state.

### Requirement: The API SHALL answer from the run's

The API SHALL answer from the run's in-memory view of the items — the same
view the run's own loop reads and writes — and SHALL NOT re-read the items
file to answer a request. Where the run writes the items file, the write
SHALL carry the run's view, and SHALL NOT drop an item the API added or
remove one it removed.

#### Scenario: A stopped run's API is gone

- **WHEN** the run stops, whatever its cause
- **THEN** the API no longer answers

### Requirement: The run's loop and the API SHALL

The run's loop and the API SHALL share one view of the items: an item the
API adds SHALL be eligible for admission on the loop's next pass, and an
item the loop finishes SHALL show finished to the API. The API SHALL
authenticate its requests with a bearer token: where the run listens on an
address that is not loopback, every request SHALL present the run's API
token or be refused; where it listens on loopback, a request MAY present no
token and be served.

#### Scenario: A request without a token is refused off loopback

- **WHEN** the run listens on an address that is not loopback, and a request
  presents no token, or the wrong one
- **THEN** the request is refused, and no item is read or changed

### Requirement: The factory SHALL log every call the

The factory SHALL log every call the API answers, once the answer is
complete: the method, the path, the status the caller was given, and how
long the call took. A refusal or a fault SHALL be visible in the run's own
log at its default level, not only in the caller's reply.

#### Scenario: The loop and the API see one view

- **WHEN** the API adds an item while the loop's next pass runs
- **THEN** the pass sees the item, and an item the loop finishes shows
  finished to a request that reads it

### Requirement: Work items

The backlog a run works SHALL declare a list of items — by default in
a work items file, or in a shared state's rows — under one grammar
wherever it stands. Each item SHALL carry a unique `id`, `prompt` or
a `workflow`, a directory, and a `model`; it MAY carry tags and a
numeric priority, higher first, defaulting to last among equals by
backlog order. A duplicate id SHALL be an error naming the collision.
The old item-level `instructions` field SHALL NOT be accepted as an alias
for `prompt`.

#### Scenario: A minimal item

- **WHEN** the backlog lists an item with an id, a prompt, a
  working directory, a model, and nothing else
- **THEN** the item enters the backlog at the lowest priority, counting
  only against the total limit

#### Scenario: An item naming a workflow

- **WHEN** the backlog lists an item with an id, a `workflow` naming a
  defined workflow, a working directory, a model, and no prompt
- **THEN** the item enters the backlog, and the factory runs its steps the
  way the work-workflows capability requires

#### Scenario: The old item field is refused

- **WHEN** the backlog lists an item carrying `instructions` instead of `prompt`
- **THEN** the command fails naming the item and the old field, and works no item

#### Scenario: An item's model is what it runs against

- **WHEN** the run admits an item naming a model
- **THEN** its agent's requests to the gateway name that model, and the
  gateway routes them to whichever node serves it

#### Scenario: Duplicate ids are rejected

- **WHEN** a backlog lists two items with the same id
- **THEN** the command fails, naming the duplicated id, and works no
  item

#### Scenario: Priority defaults to file order among equals

- **WHEN** two items carry no priority
- **THEN** the one earlier in the backlog runs first

### Requirement: An item whose instructions or working directory

An item carrying neither `prompt` nor `workflow`, or with no working
directory, SHALL be an error naming the item. A missing model SHALL be
resolved by the run or refused naming both sources. Untagged items count
only against the total. An unparseable file SHALL stop the command naming
the file. An item brief SHALL reach the first subsequent agent step and SHALL
be refused where no such step exists. The old `instructions` field SHALL NOT
satisfy the prompt requirement.

#### Scenario: An item with no model is refused

- **WHEN** an items file lists an item with an id, a prompt, and a
  working directory and no model, and the run's factory.yaml sets no
  default
- **THEN** the command fails, naming the item, its item field, and
  factory.yaml, and works no item

#### Scenario: A new item in the file enters the backlog

- **WHEN** the items file gains an item the factory has not seen, while
  it runs
- **THEN** the item enters the backlog and is eligible for admission on
  the next pass

#### Scenario: An item carrying both runs with its brief on the first step

- **WHEN** an item carries `prompt` and `workflow` at once
- **THEN** the item runs the workflow: the first step's agent is given
  the step's own prompt with the item's appended, and every later
  agent step is given its own alone

#### Scenario: An item brief skips a leading shell step

- **WHEN** an item carries `prompt` and its workflow starts with `run`
- **THEN** the shell step runs unchanged and the next agent receives the
  item's prompt appended to its own

#### Scenario: The old field does not satisfy validation

- **WHEN** an item carries `instructions` and no `prompt` or `workflow`
- **THEN** the command fails naming the item and the old field

### Requirement: Admitting items under the limits

The factory SHALL admit an item only while every limit it counts against has
room: the total the run declares, against items in flight, and each per-tag
limit, against in-flight items carrying that tag. A workflow item counts
against the total and the effective tags of its in-flight step, and only
while that step runs; between steps it counts against nothing, and its next
step is admitted through the same machinery. Where the run declares no
limits it admits without a bound.

#### Scenario: The total bounds the in-flight

- **WHEN** the run's total is three and three items are in flight
- **THEN** no further item is admitted, whatever its tags

#### Scenario: A tag limit bounds its own items

- **WHEN** the limit on `gpu=a100` is two and two in-flight items carry it
- **THEN** a third item carrying it waits, while an item carrying no such
  tag may still be admitted

#### Scenario: A step's own tags pace its step

- **WHEN** a workflow item's step declares tags the item's own tags do not
  name, and the limit on one of them is full
- **THEN** that step waits, paced as a carrying item, while the item's
  untagged steps are paced under the total alone

#### Scenario: A workflow item counts only while its step runs

- **WHEN** a workflow item's step has ended and its next step has not been
  admitted
- **THEN** the item counts against no limit, and another item may be
  admitted in its place

### Requirement: The behaviour described here SHALL apply. Admitted items

The behaviour described here SHALL apply. Admitted items run no further than
the limits allow at once: when an item finishes, another may be admitted on
the next pass.

#### Scenario: Finishing frees a slot

- **WHEN** an in-flight item finishes while others wait
- **THEN** the next eligible item is admitted on the next pass, within the
  limits

#### Scenario: No limits, no bounding

- **WHEN** the run declares no concurrency limits
- **THEN** items are admitted without a declared bound

### Requirement: Running an item

Plain items and agent workflow steps SHALL run one-shot through the active
harness with the item's or step's `prompt`, in the item's `workspace`, with
gateway and model inference. A step with `run` SHALL execute its multiline
shell command in that same workspace and dispatch environment without a
harness. Workflow steps SHALL run one at a time; output SHALL be kept per item
or step, and session IDs SHALL be recorded where launches name them.

#### Scenario: An admitted item runs against the gateway

- **WHEN** the factory admits an item
- **THEN** its agent runs in a `workspace` subdirectory of the item's
  directory, one-shot, with its inference pointed at the gateway and the
  item's model

#### Scenario: A missing directory fails the item alone

- **WHEN** an admitted item's directory does not exist
- **THEN** the item is failed, naming it, and other items still run

#### Scenario: A workflow item's step runs against the gateway

- **WHEN** the factory admits a workflow item's agent step
- **THEN** the step's agent runs in the item's `workspace` subdirectory,
  one-shot, with its inference pointed at the gateway and the item's model

#### Scenario: A workflow item's shell step runs in the same environment

- **WHEN** the factory admits a workflow step carrying `run`
- **THEN** the shell command runs in the item's workspace through the selected
  dispatch backend, and its output is kept with the step

#### Scenario: The session is durable before the next thing that can fail

- **WHEN** an agentcore launch returns a session id
- **THEN** the item's record is saved naming that session before the run
  does anything else that can die

### Requirement: The factory SHALL

The factory SHALL verify the item's directory exists before it launches
the agent; an item whose directory is missing SHALL be failed, naming the
item, and the rest of the backlog SHALL go on. Where the command was given
`--create-item-dirs`, the factory SHALL create the missing directory
instead, and the item SHALL go on to launch; a directory it cannot create
SHALL fail the item, naming the item and the cause.

#### Scenario: A missing directory is created where the command says to

- **WHEN** the command is given `--create-item-dirs` and an admitted item's
  directory does not exist
- **THEN** the factory creates the directory, and the item's agent
  runs in its workspace subdirectory

#### Scenario: An item's output is kept

- **WHEN** an item's agent finishes, whatever its outcome
- **THEN** what the agent said is kept, per item, beside the items file

### Requirement: Item lifecycle and state

Each item SHALL move from the backlog to running to a finished end:
done, or failed. The factory SHALL keep this state in its state's
store, so on starting it sees which items are done or failed and treats
an item left running as failed — not re-run — save that a workflow item
resumes at its first step not done. The recovery SHALL be one wherever
the state stands, naming any session an interrupted item's agent may
still be working.

#### Scenario: An item's ends are recorded

- **WHEN** an item's agent ends successfully, and another's ends in error
- **THEN** the first is recorded done and the second failed, and both stay
  recorded across a factory restart

#### Scenario: A restart does not re-run an item

- **WHEN** the factory starts again and its state says an item naming no
  workflow was running when it last stopped
- **THEN** that item is recorded failed, naming the interruption, and is
  not re-run

#### Scenario: A restart resumes a workflow item

- **WHEN** the factory starts again and its state says an item naming a
  workflow was running when it last stopped
- **THEN** the item resumes at its first step not done, and is not recorded
  failed

#### Scenario: The recovery names a session left working

- **WHEN** a restart recovers a plain item whose record names the session
  it launched under
- **THEN** the failure it records names the interruption and that session,
  so the operator knows where an agent may still be working

### Requirement: An item that fails SHALL NOT be

An item that fails SHALL NOT be retried on its own: it stays failed until
the operator acts. On a clean interrupt, the factory SHALL stop the agents it
launched and put their items back in the backlog, so no work is lost and none
runs twice. Where an item names a workflow, its completed steps stand
recorded: the item returns to the backlog at its first step not done, and no
completed step runs twice, as the work-workflows capability requires.

#### Scenario: A clean interrupt loses no work

- **WHEN** the operator interrupts a running factory
- **THEN** its agents are stopped, their items return to the backlog, and
  the next start picks them up again

#### Scenario: An interrupted workflow item keeps its completed steps

- **WHEN** the operator interrupts a workflow item running a step after its
  first
- **THEN** the item returns to the backlog with its completed steps standing
  done, and the next start runs the step it was on

### Requirement: What the factory does not do

The factory SHALL NOT start an engine on a node — that is the gateway's
behaviour for a request it holds. It SHALL NOT read the fleet's topology or
hold any fact about the fleet's nodes: the gateway routes by model. It SHALL
NOT publish an item's result anywhere beyond keeping the agent's output
beside the items file. It SHALL NOT hold a fleet file or any credential but
the gateway's token. Its limits SHALL bound how many items it admits, not
which node serves each request.

#### Scenario: The factory never starts a node

- **WHEN** an item naming a model nothing is serving is admitted, and the
  fleet wakes
- **THEN** the factory launches the agent and nothing else, and it is
  the gateway, for the agent's first request, that starts the node

#### Scenario: The run holds no node fact

- **WHEN** the factory runs
- **THEN** nothing it holds, records, or logs names a node: the work list
  shows items and the models they run against, and the gateway's routing is
  the gateway's own

#### Scenario: A finished item is not published

- **WHEN** an item's agent ends successfully
- **THEN** the record of it is the item's state and kept output, and nothing
  is posted, opened, or committed on the item's behalf

### Requirement: The run drops a record the file no longer carries

The items file is the set of items the run works, so a record the file no
longer carries SHALL NOT stand: where an item has gone out of the file — by
an external edit, or by `spinloop work remove` — and is not in flight, the
run SHALL drop its record from the state on its pass, so the state holds no
record of an item the file has let go, and an id the file has let go can be
worked again where its record has stood ended.

#### Scenario: A removed item's record goes

- **WHEN** an item that is backlog, done or failed goes out of the items file
  while the run works it
- **THEN** the run's pass drops its record from the state, and the state
  holds no record of it

#### Scenario: An in-flight item the file has let go

- **WHEN** an item that is running goes out of the items file while the run
  works it
- **THEN** the agent runs to its end, and the record is dropped from the
  state once the item is no longer in flight

### Requirement: A record of an item still in

A record of an item still in flight SHALL stand until the item ends, even
where the file has let it go in the meantime: the agent that is running runs
to its end, and its record goes with it out of the state once it is no
longer in flight.

#### Scenario: A let-go id can be worked again

- **WHEN** the state records an item failed, the item goes out of the file,
  and the run drops the record
- **THEN** the id can enter the file again and be worked

### Requirement: An abort marker stops a running item

Where an ask stands on the state for an item — a marker beside the
items file, or a row of the shared backlog — the run SHALL take it up on
its pass: the item's agent stopped the way a clean interrupt stops it,
the record removed from the state, and the ask consumed, so the item is
back in the backlog. A workflow item's step progress stands: its
in-flight step is back to pending. The run SHALL NOT admit the item
again on the pass that took the ask up.

#### Scenario: A marker stops the item

- **WHEN** a marker for a running item stands beside the file, and the run's
  pass comes
- **THEN** the item's agent is stopped, its record is gone from the state,
  and the marker is taken up

#### Scenario: The pass that aborts does not re-admit

- **WHEN** the run takes up a marker for an item on a pass
- **THEN** the item is not admitted on that pass, and is eligible on the
  next

#### Scenario: An aborted workflow item keeps its completed steps

- **WHEN** a marker stops a workflow item running a step after its first
- **THEN** the item is back in the backlog with its completed steps standing
  done, and the marker's item is eligible again at the step it was on

#### Scenario: A shared backlog carries the ask across machines

- **WHEN** the ask was asked from a machine that runs no factory
- **THEN** the run that holds the lease takes it up on its pass as though
  the marker had been written beside its own files

### Requirement: A marker for an item that is not

A marker for an item that is not in flight SHALL be taken up without further
action — the marker goes, and nothing else changes.

#### Scenario: A marker for an item not in flight

- **WHEN** a marker stands beside the file for an item that is not running
- **THEN** the marker is taken up, and nothing else changes

### Requirement: Retrying a failed item through the work list API

The work list API SHALL serve `POST /v1/items/{id}/retry`, which puts a
failed item back in the backlog: the item's record is removed from the run's
view and the state, so the item is backlog, and the run's loop admits it on
a later pass the way it admits any backlog item. Where the item names a
workflow, its record is not removed: the failed step is back to pending, the
steps before it stand done, and the item is back in the backlog at the failed
step, as the work-workflows capability requires.

#### Scenario: A failed item returns to the backlog

- **WHEN** a request retries an item the run records failed
- **THEN** the item shows backlog to a request that reads the list, and the
  loop's next pass may admit it

#### Scenario: An item that has not failed is refused

- **WHEN** a request retries an item that is running, done, or backlog
- **THEN** the API answers a conflict naming the item and its state, and the
  run's view is unchanged

#### Scenario: A retried workflow item resumes its failed step

- **WHEN** a request retries a workflow item the run records failed at a
  step after its first
- **THEN** the item shows backlog to a request that reads the list, its
  completed steps stand done, and the next admission runs the failed step

### Requirement: Only a failed item SHALL be

Only a failed item SHALL be retried: an item recorded done, running, or with
no record SHALL be refused with a conflict naming the item and its state,
and an id the items file does not carry SHALL be refused as not found,
naming it. The item's fields in the items file SHALL NOT change. The pass
that handles the request SHALL NOT admit the item before the record is gone,
and a retried item SHALL be subject to the same matching and limits as any
backlog item.

#### Scenario: An unknown id is refused

- **WHEN** a request retries an id the items file does not carry
- **THEN** the API answers not found, naming the id

#### Scenario: The items file is untouched

- **WHEN** a failed item is retried
- **THEN** the items file is byte-for-byte what it was before

### Requirement: Setting an item's priority through the work list API

The work list API SHALL serve `POST /v1/items/{id}/priority`, which sets the
priority of the item named: the item's priority is the number the request
carries — a whole number, negative where the request says so — and the items
file is re-written with the new priority, carrying the run's view of every
other item unchanged, the way the add and remove paths rewrite it.

#### Scenario: An item's priority is set

- **WHEN** a request sets the priority of an item the items file carries
- **THEN** the items file carries the new priority for that item, the
  run's view holds the new priority, and the API answers with the new
  priority

#### Scenario: The other fields are untouched

- **WHEN** a request sets an item's priority
- **THEN** the item's id, instructions, directory and tags are unchanged
  in the file, and the other items are unchanged

### Requirement: The run's view SHALL carry the new

The run's view SHALL carry the new priority too, so the loop's next
admission pass reads the item at the rank the request set. Only the priority
SHALL change: the item's id, instructions, working directory and tags SHALL
NOT change, and the item's record, kept output and position in the file
SHALL NOT change. The pass that handles the request SHALL NOT admit the item
before the file and the view carry the change.

#### Scenario: A negative priority is set

- **WHEN** a request sets an item's priority to a negative number
- **THEN** the items file carries the negative priority and the run's view
  holds it

### Requirement: An id the items file does not

An id the items file does not carry SHALL be refused as not found, naming
the id; an id that is carried SHALL be answered where the file carries the
item regardless of its state — a backlog item, a running one, a done or
failed one — because the priority is the item's own field, and the admission
sort reads it wherever the item is backlog again.

#### Scenario: An unknown id is refused

- **WHEN** a request sets the priority of an id the items file does not
  carry
- **THEN** the API answers not found, naming the id

### Requirement: The run notes an item's state changes in its kept log

While working an item, every state change the factory makes SHALL be
appended to the item's kept log as a timestamped `spinloop: ` line,
interleaved with the step's output. Notes SHALL include launch, launch
failure, end, abort, retry, backlog return, restart recovery, and workflow
step launch and end. Agent launches note the model; shell launches note the
step and command without claiming model use. Notes SHALL go through the store.

#### Scenario: A launched item's log notes the launch

- **WHEN** an item is admitted and its agent launched
- **THEN** the item's log carries a `spinloop: ` line noting it runs
  against the model it names

#### Scenario: A finished item's log notes its end

- **WHEN** an item's agent ends successfully
- **THEN** the item's log carries a `spinloop: ` line noting it is done

#### Scenario: A failed item's log notes its failure and why

- **WHEN** an item's agent ends in error
- **THEN** the item's log carries a `spinloop: ` line noting it failed, with
  the reason

#### Scenario: A failed launch is noted

- **WHEN** an admitted item cannot be launched
- **THEN** the item's log carries a `spinloop: ` line noting the launch
  failed, with the cause

#### Scenario: An item back in the backlog is noted

- **WHEN** an item is aborted, retried, or put back in the backlog by a
  clean interrupt
- **THEN** the item's log carries a `spinloop: ` line noting it is back in
  the backlog

#### Scenario: A restart's recovery is noted

- **WHEN** a restarted run records an item it left running as failed
- **THEN** the item's log carries a `spinloop: ` line naming the interruption

#### Scenario: The prefix tells the run's lines from the agent's

- **WHEN** the factory notes a state change in an item's log
- **THEN** the line begins with `spinloop: ` and a timestamp, telling it from
  the agent's own output in the same file

#### Scenario: A workflow item's launch is noted with its step

- **WHEN** a workflow item's step is admitted and its agent launched
- **THEN** the item's log carries a `spinloop: ` line naming the step, and
  the model it runs against

#### Scenario: A shell workflow launch does not claim a model

- **WHEN** a workflow item's shell step is admitted
- **THEN** the launch note names the step and command without saying the
  step runs against a model

#### Scenario: A workflow item's step end is noted with the step

- **WHEN** a workflow item's step's agent ends
- **THEN** the item's log carries a `spinloop: ` line naming the step, and
  whether it is done or failed, with the reason where it failed

#### Scenario: A mirrored log carries the notes too

- **WHEN** a shared run notes a change and the state is saved
- **THEN** the log's durable mirror carries the note, after the agent's
  words and not over them

### Requirement: The notes' placement is best-effort and in step

Where the item's own directory copy of the log exists, the notes made while
the run works the item SHALL be appended to it too, so the two stay in step;
the restart's recovery note is appended to the canonical log beside the items
file, best-effort, before the run's own log exists. A note that cannot be
written SHALL NOT change the item's recorded outcome or stop the run: where
the run is logging, the failure is carried in the run's own log.

#### Scenario: The item's own copy stays in step

- **WHEN** a note is appended and the item's own directory copy of the log
  exists
- **THEN** the copy carries the same line

#### Scenario: A note that cannot be written fails nothing

- **WHEN** appending a note fails
- **THEN** the item's recorded outcome is unchanged, and the run's own log
  carries the failure where the run is logging

### Requirement: A dispatch under a session carries its session ID

Where the active harness's one-shot form runs under a session, the run SHALL
mint a session ID for the launch and dispatch under it — one per launch, so
a retry runs as a new session — and the launch's note SHALL carry it. A
dispatch to such a harness SHALL NOT run without its session ID. opencode's
form runs `--session <id>`, creating the session if it does not exist;
strands' `--session-id <id>` starts a fresh session under a fresh ID. The
agentcore backend mints its own per invocation.

#### Scenario: An opencode launch runs under its session

- **WHEN** the active harness is opencode and an item is dispatched
- **THEN** the launch carries the session ID the run minted, and the
  launch's note carries that ID

#### Scenario: A strands launch runs under its session

- **WHEN** the active harness is strands and an item is dispatched
- **THEN** the launch carries the session ID the run minted as its
  `--session-id`, and the launch's note carries that ID

#### Scenario: A retry runs as a new session

- **WHEN** an item launched once has ended and is launched again
- **THEN** the second launch carries a session ID of its own

#### Scenario: A harness that takes no session dispatches as before

- **WHEN** the active harness's one-shot form takes no session
- **THEN** the launch carries no session ID, and the launch's note names
  none

#### Scenario: A session that cannot be minted fails the launch

- **WHEN** minting the session ID for a launch under a session fails
- **THEN** the item is failed, naming the item and the cause, and no agent
  is launched

### Requirement: The run's knowledge of the fleet

The run SHALL know the fleet only as the gateway it dispatches to: it SHALL
read no topology from it, hold no fleet file, node token, or engine key, and
contact no node. The gateway is checked only for whether it answers — at
startup, before the run's first pass, and on each pass after — and the
agents' requests are the only other traffic the fleet sees from the run. The
command may read a fleet file to find the gateway, and nothing else from it
reaches the run.

#### Scenario: The gateway is the run's only fleet contact

- **WHEN** the factory runs
- **THEN** every fact it acts on — an item's model, the run's limits — came
  from the items file and its own config, and the gateway is contacted only
  to check that it answers

#### Scenario: A changing fleet is the gateway's business

- **WHEN** a node starts, stops, or changes what it serves while the run
  works
- **THEN** nothing the run does changes: items are admitted against the
  run's own limits, and the gateway routes each agent's requests to
  whichever node serves the model it names

### Requirement: A gateway outage degrades the run

Where the gateway does not answer — at startup or on a pass — and the stop
is not the operator's interrupt, the run SHALL continue rather than end: it
admits no new item while the gateway is down, and its running agents are
not stopped. It SHALL keep checking and resume admission by itself when the
gateway answers, and SHALL say out loud when it enters and leaves the
degraded state, naming the gateway.

#### Scenario: Startup against a silent gateway warns and waits

- **WHEN** the operator starts the command against a gateway that does not
  answer
- **THEN** the command logs a warning naming the gateway and what the check
  answered, still prints its banner and serves the work list API, works no
  item while the gateway stays silent, and begins admitting once it
  answers

#### Scenario: A blip pauses admission and recovers

- **WHEN** the gateway stops answering for a few passes and then answers
  again
- **THEN** the run admits nothing while it is down, admits backlog items
  again once it answers, and the command never exits

#### Scenario: In-flight agents ride out the outage

- **WHEN** the gateway stops answering while items are in flight
- **THEN** their agents keep running untouched, and no item is stopped for
  the outage

#### Scenario: The outage is visible

- **WHEN** the run is in the degraded state
- **THEN** the run's log carries the gateway's name and what the check
  answered, and the work list API's `/health` says the gateway is down and
  since when, beside its own being up

#### Scenario: A worked backlog survives a gateway restart

- **WHEN** the gateway process is restarted while the run works a backlog
- **THEN** the run waits out the restart, admits nothing during it, and
  works the backlog on without the operator doing anything

### Requirement: The run's patience with an outage is bounded by the operator

Where the operator declares no patience, the run SHALL wait for the gateway
as long as it takes. Where a declared patience — the `--gateway-patience`
flag over factory.yaml's `gateway-patience` — is outlasted by an outage,
the run SHALL end the way a clean interrupt does, naming the gateway and
its silence, and the command SHALL exit non-zero.

#### Scenario: No patience, no end

- **WHEN** the operator sets no patience and the gateway is down longer
  than any bound
- **THEN** the run waits, degraded, and does not end

#### Scenario: Patience outlasted ends the run

- **WHEN** the run declares a patience and the gateway stays silent past
  it
- **THEN** the run ends naming the gateway and the duration of its silence,
  its agents are stopped, their items are back in the backlog, and the
  command exits non-zero

#### Scenario: Patience also bounds a startup outage

- **WHEN** the gateway never answers from startup and the run declares a
  patience that the silence outlasts
- **THEN** the run ends naming the gateway and the duration of its silence,
  works no item, and the command exits non-zero

#### Scenario: The flag outranks the file

- **WHEN** factory.yaml sets a patience and the flag names another
- **THEN** the flag's patience is the run's

### Requirement: An item that ends in error while the gateway is down returns to the backlog

Where an item's agent ends in error while the run is in the degraded state,
the item SHALL return to the backlog rather than be recorded failed: the
outage is the environment's fault, not the item's. The return SHALL be
noted in the item's log naming the gateway outage, and the item SHALL be
eligible for admission the way any backlog item is once the gateway answers
again. This SHALL NOT apply to a shell step: a `run` command's non-zero exit
SHALL fail the item even while the gateway is down.

#### Scenario: A gateway-blamed failure is not the item's

- **WHEN** the gateway is down and an in-flight item's agent ends in error
- **THEN** the item shows backlog, not failed, its log notes the gateway
  outage, and the recovered run works it again by itself

#### Scenario: A workflow step dies in the outage and keeps its progress

- **WHEN** a workflow item's step's agent ends in error while the gateway
  is down
- **THEN** the item is back in the backlog at that step, its completed
  steps stand done, and the recovered run resumes it at the step it died on

#### Scenario: A shell failure is not blamed on the gateway

- **WHEN** the gateway is down and a workflow shell command exits non-zero
- **THEN** the item is recorded failed at that step rather than returned to
  the backlog as a gateway outage

#### Scenario: An ordinary failure still stands failed

- **WHEN** an item's agent ends in error while the gateway answers its
  health check
- **THEN** the item is recorded failed with its reason, as always

### Requirement: An added item carries its instructions

The work list API's add path SHALL carry plain items: an item added through
the API carries its `prompt`. A request naming a workflow SHALL be
refused as a bad request, naming that an item naming a workflow enters
through the items file. The old JSON `instructions` field SHALL NOT be accepted
as an alias for `prompt`.

#### Scenario: A request naming a workflow is refused

- **WHEN** a request posts an item that names a workflow
- **THEN** the API refuses it as a bad request, naming that workflow items
  enter through the items file, and no item is added

#### Scenario: A plain item is added as before

- **WHEN** a request posts an item carrying its prompt
- **THEN** the item is added the way the add path has always added it

#### Scenario: The old JSON field is refused

- **WHEN** a request posts a plain item carrying `instructions` instead of `prompt`
- **THEN** the API refuses it as a bad request naming the old field, and no item is added

### Requirement: The run's model default

factory.yaml's `model:` SHALL be the run's default: an item naming no
model SHALL run under it, and an item neither source can name SHALL be
refused at intake. The items file SHALL keep a model-less item
model-less: the run's rewrites of the file carry the authored words, so
a default another run sets still takes the item.

#### Scenario: An item inherits the run's default

- **WHEN** a run whose factory.yaml sets `model: qwen3-27b` admits an
  item naming no model
- **THEN** the item is admitted, listed, and worked under `qwen3-27b`,
  and the items file on disk still names no model for it

#### Scenario: The default never pins the file

- **WHEN** the run rewrites the items file — an add, a priority change —
  while a model-less item is resolved under its default
- **THEN** the file's copy of that item still names no model, and a
  later run with a different default resolves it under the new one

#### Scenario: No source names one

- **WHEN** an item names no model and the run's factory.yaml sets none
- **THEN** the item is refused at intake — at startup for a file's item,
  in the refusal for an added one — naming the item, the item field, and
  factory.yaml

### Requirement: Work items accept repository workflow IDs

The backlog item grammar SHALL accept a qualified repository/path workflow ID as a `workflow` value, in addition to a local `workflows.yaml` name. Validation and admission SHALL use the same workflow resolver as the work-workflows capability.

#### Scenario: Qualified ID enters the backlog

- **WHEN** a backlog item names `spinloop-ai/spinloop-workflows/openspec` and carries the other required item fields
- **THEN** the item enters the backlog and runs the referenced workflow's steps

#### Scenario: Qualified ID added while running

- **WHEN** a running factory's backlog gains an item with an unavailable qualified workflow ID
- **THEN** that item fails on admission naming the ID, while other items continue

#### Scenario: Local workflow validation is unchanged

- **WHEN** a backlog item names an undefined local workflow
- **THEN** the existing validation failure and item-level behaviour are preserved

### Requirement: Factory workflow default is dispatch configuration

The `workflow.default` value in `factory.yaml` SHALL be read as workflow configuration, not as an item field. Foreground and durable hosted dispatch SHALL apply it only when dispatching an item with no explicit workflow, and SHALL preserve the authored item when writing backlog state. Local names and qualified IDs SHALL use the same resolver as explicit item workflows.

#### Scenario: Durable backlog retains the authored item

- **WHEN** a durable hosted factory dispatches an item with instructions but no workflow under a configured default
- **THEN** the item row remains without a workflow while the dispatch carries the default workflow and its step launch

#### Scenario: Default-only durable item is valid with a default

- **WHEN** a durable backlog contains an item with neither instructions nor a workflow and `workflow.default` is configured
- **THEN** the item can be loaded and dispatched through that default

#### Scenario: Default-only durable item remains invalid without a default

- **WHEN** a durable backlog contains an item with neither instructions nor a workflow and no default is configured
- **THEN** loading the backlog retains the existing validation error
