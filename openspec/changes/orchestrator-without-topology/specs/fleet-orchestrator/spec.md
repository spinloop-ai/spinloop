# Spec Delta: fleet-orchestrator

## MODIFIED Requirements

### Requirement: The orchestrator command

`spinloop orchestrator` SHALL run as a long-running foreground process, the
way `spinloop gateway` and `spinloop serve` do: its lifecycle is the
process's, and it is a top-level command beside them. It SHALL take the
address of a fleet's gateway and the path of its work items file.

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

### Requirement: The behaviour described here SHALL apply. The API

The behaviour described here SHALL apply. The API token is the
orchestrator's own: it is distinct from the gateway's token and is not
inherited from any environment variable the command itself uses.

#### Scenario: Startup prints the work list on a terminal

- **WHEN** the command starts with standard output a terminal, and the
  items file carries items
- **THEN** after the startup banner, the command prints the work list as a
  table — a heading row and one aligned row per item, id, state, model,
  started and ended — the same table `spinloop work list` prints

### Requirement: Serving the work list API

The orchestrator SHALL serve a work list API for the life of the run, on the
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

### Requirement: Work items

A work items file SHALL declare a list of items. Each item SHALL carry a
unique `id`, the instructions its agent is given, the directory the agent
works in, and the `model` its agent runs against — the name as the fleet's
gateway serves it. An item MAY carry tags — `key=value` pairs the run's
concurrency limits count — and a numeric priority, higher first, defaulting
to last among equals by file order. A duplicate id SHALL be an error naming
the collision.

#### Scenario: A minimal item

- **WHEN** an items file lists an item with an id, instructions, a working
  directory, a model, and nothing else
- **THEN** the item enters the backlog at the lowest priority, counting
  only against the total limit

#### Scenario: An item's model is what it runs against

- **WHEN** the run admits an item naming a model
- **THEN** its agent's requests to the gateway name that model, and the
  gateway routes them to whichever node serves it

#### Scenario: Duplicate ids are rejected

- **WHEN** an items file lists two items with the same id
- **THEN** the command fails, naming the duplicated id, and works no item

### Requirement: An item whose instructions or working directory

An item whose instructions, working directory, or model is missing SHALL be
an error naming the item. An item that names no tags counts only against the
total limit. A file the orchestrator cannot parse SHALL stop the command
naming the file, working no item.

#### Scenario: An item with no model is refused

- **WHEN** an items file lists an item with an id, instructions, and a
  working directory and no model
- **THEN** the command fails, naming the item, and works no item

#### Scenario: A new item in the file enters the backlog

- **WHEN** the items file gains an item the orchestrator has not seen, while
  it runs
- **THEN** the item enters the backlog and is eligible for admission on the
  next pass

### Requirement: Admitting items under the limits

The orchestrator SHALL admit an item to run only while every limit the item
counts against has room: the total the run's own config declares, against
the items it has in flight, and each per-tag limit it declares, against the
items it has in flight that carry that tag. An item counts against every
tag it carries, and against the total. Where the run declares no limits, the
orchestrator admits without a declared bound.

#### Scenario: The total bounds the in-flight

- **WHEN** the run's total is three and three items are in flight
- **THEN** no further item is admitted, whatever its tags

#### Scenario: A tag limit bounds its own items

- **WHEN** the limit on `gpu=a100` is two and two in-flight items carry it
- **THEN** a third item carrying it waits, while an item carrying no such
  tag may still be admitted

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

An admitted item SHALL run as a one-shot agent: the active harness, in its
non-interactive single-task form, given the item's instructions, working in
a `workspace` subdirectory of the item's own directory, with its inference
pointed at the gateway and the model the item names. The agent's output
SHALL be kept, per item, beside the items file, so a finished or failed item
can be read after the fact.

#### Scenario: An admitted item runs against the gateway

- **WHEN** the orchestrator admits an item
- **THEN** its agent runs in a `workspace` subdirectory of the item's
  directory, one-shot, with its inference pointed at the gateway and the
  item's model

#### Scenario: A missing directory fails the item alone

- **WHEN** an admitted item's directory does not exist
- **THEN** the item is failed, naming it, and other items still run

### Requirement: What the orchestrator does not do

The orchestrator SHALL NOT start an engine on a node — that is the gateway's
behaviour for a request it holds. It SHALL NOT read the fleet's topology or
hold any fact about the fleet's nodes: the gateway routes by model. It SHALL
NOT publish an item's result anywhere beyond keeping the agent's output
beside the items file. It SHALL NOT hold a fleet file or any credential but
the gateway's token. Its limits SHALL bound how many items it admits, not
which node serves each request.

#### Scenario: The orchestrator never starts a node

- **WHEN** an item naming a model nothing is serving is admitted, and the
  fleet wakes
- **THEN** the orchestrator launches the agent and nothing else, and it is
  the gateway, for the agent's first request, that starts the node

#### Scenario: The run holds no node fact

- **WHEN** the orchestrator runs
- **THEN** nothing it holds, records, or logs names a node: the work list
  shows items and the models they run against, and the gateway's routing is
  the gateway's own

#### Scenario: A finished item is not published

- **WHEN** an item's agent ends successfully
- **THEN** the record of it is the item's state and kept output, and nothing
  is posted, opened, or committed on the item's behalf

### Requirement: The run notes an item's state changes in its kept log

While working an item, every state change the orchestrator makes SHALL be
appended to the item's kept log as one line prefixed `spinloop: ` and
timestamped, interleaved with the agent's own output. The noted changes
SHALL include: the item launched, against the model it names; the item
failed to launch, with the cause; the item ended, done or failed with its
reason; the item aborted, retried, or put back in the backlog; and a
restart's recovery recording a left-running item failed.

#### Scenario: A launched item's log notes the launch

- **WHEN** an item is admitted and its agent launched
- **THEN** the item's log carries a `spinloop: ` line noting it runs against
  the model it names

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

- **WHEN** the orchestrator notes a state change in an item's log
- **THEN** the line begins with `spinloop: ` and a timestamp, telling it from
  the agent's own output in the same file

## ADDED Requirements

### Requirement: The run's knowledge of the fleet

The run SHALL know the fleet only as the gateway it dispatches to: it SHALL
read no topology from it, hold no fleet file, node token, or engine key, and
contact no node. The gateway is checked only for whether it answers — at
startup, before the run's first pass, and on each pass after — and the
agents' requests are the only other traffic the fleet sees from the run. The
command may read a fleet file to find the gateway, and nothing else from it
reaches the run.

#### Scenario: The gateway is the run's only fleet contact

- **WHEN** the orchestrator runs
- **THEN** every fact it acts on — an item's model, the run's limits — came
  from the items file and its own config, and the gateway is contacted only
  to check that it answers

#### Scenario: A changing fleet is the gateway's business

- **WHEN** a node starts, stops, or changes what it serves while the run
  works
- **THEN** nothing the run does changes: items are admitted against the
  run's own limits, and the gateway routes each agent's requests to
  whichever node serves the model it names

### Requirement: A gateway that stops answering ends the run

Where the gateway stops answering on a pass, and the stop is not the
operator's interrupt, the run SHALL end naming the gateway, stopping the
agents it launched and putting their items back in the backlog, the way a
clean interrupt does — no work lost, none run twice.

#### Scenario: A gateway gone mid-run loses no work

- **WHEN** the gateway stops answering while items are in flight
- **THEN** the run ends, naming the gateway, its agents are stopped, and
  their items are back in the backlog for a restarted run to pick up

#### Scenario: The interrupt is not the gateway's fault

- **WHEN** the operator interrupts the run and the gateway's health check
  fails as the run ends
- **THEN** the run takes the clean end the interrupt asks for, and does not
  report the gateway as stopped answering

## REMOVED Requirements

### Requirement: Reading the fleet's topology

**Reason**: The orchestrator now knows the fleet's topology not at all. The
node facts it read were used only to match, rank and filter candidates that
the gateway's own model routing supersedes; what remains of the run's
knowledge of the fleet is the gateway it dispatches to and the limits its
own config declares.

**Migration**: The run's limits come from harness.yaml's `concurrency`
section or the `--concurrency` flag instead of the gateway's topology — see
agent-dispatch's "The concurrency the run works at". The run holds no node
facts at all; the fleet's nodes, states and serving facts are the gateway's
to report, over its topology endpoint, to the commands that display them.

### Requirement: It SHALL re-read

**Reason**: There is no topology left to re-read: the run reads no fleet
state from the gateway, and a changing fleet changes nothing the run does —
the gateway routes each request as the fleet is, at the moment of the
request.

**Migration**: None needed: the run re-reads the items file as before, and
checks the gateway's health on each pass where it once read the topology.

### Requirement: Matching an item to a node

**Reason**: Items name the model they run against and the gateway routes by
that model, so there is nothing for the orchestrator to match: no node is
chosen, ranked or offered, and the recorded node in a launch was always an
illusion of the matching — the gateway may route the request anywhere that
serves the model.

**Migration**: Replace the tags that described the nodes an item could run
on with the item's `model`. Tags that remain on an item are pacing labels
for the run's per-tag concurrency limits, and match no node.

### Requirement: A node that is not running SHALL

**Reason**: Waking is the gateway's behaviour for a request it holds, not
the orchestrator's candidate filtering: the run no longer knows which nodes
are running, so it no longer offers stopped ones or the models that would
start them.

**Migration**: None needed: the gateway wakes a node on the agent's first
request where the fleet allows, and refuses the request where it does not —
the refusal is kept in the item's output and fails the item.