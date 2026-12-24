# fleet-routing Specification

## Purpose
Connecting a harness launch to the fleet: choosing which node serves the agent
spinloop is about to launch, waking that node when nothing is serving yet, and
turning the choice into the base URL and key the launched agent authenticates
with — so a machine that can reach the fleet needs no addresses of its own.

## Requirements

### Requirement: Choosing a node

Selection SHALL query every candidate node concurrently, as `spinloop fleet
status` does, and SHALL prefer a node that is already running what is
wanted: a node whose state is `running` and whose served model matches the
Spinloop's `MODEL` (or its `ALIAS`, against the name the node reports
serving). A Spinloop that names no model SHALL match any running node.

#### Scenario: The preference decides between matching nodes

- **WHEN** two nodes are running the wanted model and one reports a longer time
  since it last did work
- **THEN** the one the activity preference favours is chosen, and the same fleet
  in the same state chooses the same node every time

#### Scenario: An unreachable node is skipped

- **WHEN** one node in the fleet cannot be reached and another is running the
  wanted model
- **THEN** the reachable node is chosen and the launch proceeds

### Requirement: A node whose state is `running` but

A node whose state is `running` but whose daemon reports the engine not
ready is not running what is wanted: the state turns running when the
engine's process exists, which is before the weights are fetched and loaded,
and during that window nothing is listening on the engine's port. Such a
node SHALL NOT be selected, and a failure that names it SHALL mark it not
ready, so a refusal does not read as if the node were serving the model it
was asked for.

#### Scenario: A pinned node is used as given

- **WHEN** the user runs `spinloop harness --node gpu-box` and that node is
  running the wanted model
- **THEN** `gpu-box` is chosen without regard to what the other nodes are doing

### Requirement: A node whose

A node whose daemon reports no readiness at all — an older build, or a
runner with no health-check convention — SHALL NOT be disqualified: the
absence of a reading is not evidence of not-readiness. Matching nodes SHALL
be ranked by the activity preference in force (see "Preferring an idle or an
active node"). Ties SHALL be broken by fleet-file order, so the same fleet
in the same state chooses the same node.

#### Scenario: A pinned node that cannot be reached fails

- **WHEN** the user pins a node whose daemon is unreachable
- **THEN** the command fails naming that node, and no other node is selected

### Requirement: A node that does not answer —

A node that does not answer — unreachable, unauthorized, or a configuration
error — SHALL be skipped rather than aborting the selection, exactly as it
is a row rather than a failure in `spinloop fleet status`. `--node <name>` —
or its `-n <name>` short form — SHALL pin the selection to one node,
skipping the search.

#### Scenario: A not-ready engine is not a match

- **WHEN** the only node running the wanted model reports its engine not ready,
  and no other node is running it
- **THEN** the selection reports that nothing is serving the model, and the
  failure names the node marked not ready

### Requirement: The behaviour described here SHALL apply

The behaviour described here SHALL apply. It is the one name a launch gives
for the node its agent talks to: with a fleet in force the name is a node of
that fleet; with no fleet in force the same flag instead names a registered
environment, which is a fleet of one (see the cloud-environment
capabilities), and this selection never runs for it.

#### Scenario: A missing readiness reading still routes

- **WHEN** a node is running the wanted model and its daemon reports no
  readiness at all
- **THEN** the node is chosen, as if its engine had answered

### Requirement: An unknown name SHALL fail naming the

An unknown name SHALL fail naming the known nodes, and a pinned node that
cannot be reached SHALL fail rather than falling back to another node — a
pin is an instruction, not a preference.

#### Scenario: A pinned node that is still starting names its state

- **WHEN** the user pins a node whose engine is running the wanted model but has
  not answered yet
- **THEN** the command fails saying the node is still starting the model, that
  it may be fetching or loading weights, and names the command for the node's
  log, without restarting the node

### Requirement: A pinned node that is running the

A pinned node that is running the wanted model but has not answered yet
SHALL fail saying it is still starting it — it may be fetching or loading
weights — and naming the command for the node's log, rather than saying that
nothing serves the model or restarting the node: this node is about to serve
it. A running engine SHALL NEVER be stopped or restarted to make room,
including a pinned one: another person may be using it.

#### Scenario: A busy node is left alone

- **WHEN** every reachable node is running a model other than the one wanted
- **THEN** no running engine is stopped, and selection falls through to waking
  an idle node

### Requirement: A node running a different model is

A node running a different model is therefore not a candidate, and pinning
one SHALL fail saying what it is serving.

#### Scenario: Pinning a node serving something else fails

- **WHEN** the user pins a node that is running a different model
- **THEN** the command fails saying what that node is serving, and the engine is
  untouched

### Requirement: Preferring an idle or an active node

Which of several matching nodes wins SHALL be a setting with two values,
because the right answer depends on the fleet rather than on the code: -
`idle` — the node inactive longest wins, using the idle figure the daemon
reports; a node reporting no activity counts as the most idle. Work is
spread, and a node currently mid-request is the last one chosen, since it is
the least idle of all. - `active` — the most recently active node wins.

#### Scenario: Idle spreads the work

- **WHEN** two nodes are running the wanted model, one active seconds ago and
  one inactive for an hour, and the preference is `idle`
- **THEN** the node inactive for an hour is chosen

#### Scenario: Active consolidates the work

- **WHEN** the same two nodes are available and the preference is `active`
- **THEN** the node active seconds ago is chosen

#### Scenario: A busy engine is the last resort under idle

- **WHEN** one matching node is mid-request and another has been quiet, under
  the default preference
- **THEN** the quiet node is chosen

### Requirement: Sessions consolidate onto one

Sessions consolidate onto one engine, leaving the other nodes free to be
woken for another model or left alone to save power. The default SHALL be
`idle`: piling a second agent onto the engine that is already working is the
failure worth avoiding by default, and a fleet exists to have somewhere else
to put the work. The setting SHALL resolve with the precedence `--prefer
<idle|active>`, then the fleet file's own `prefer`, then the default.

#### Scenario: The flag beats the fleet file

- **WHEN** a fleet file sets `prefer: active` and the user passes `--prefer idle`
- **THEN** nodes are ranked as `idle`

#### Scenario: The default is idle

- **WHEN** neither the flag nor the fleet file sets a preference
- **THEN** nodes are ranked as `idle`

### Requirement: A value that is neither SHALL fail

A value that is neither SHALL fail naming both accepted values. The
preference in force SHALL be named wherever the choice is explained, so a
surprising selection is traceable to the setting that caused it rather than
looking arbitrary. The setting SHALL rank matching nodes only. It SHALL NOT
decide whether to wake a node, override a pin, or make a node running a
different model eligible — those rules hold whichever value is in force.

#### Scenario: An unknown preference is refused

- **WHEN** a preference is set to anything other than `idle` or `active`
- **THEN** the command fails naming both accepted values, and no node is
  selected

#### Scenario: The preference is named in the explanation

- **WHEN** a launch reports the node it chose
- **THEN** the report names the preference that ranked it

### Requirement: Waking a node

When no running node is serving what is wanted, routing SHALL wake one: it
SHALL choose a node that is not running, push what the Spinloop asks for as
that node's deploy config, start it through the daemon's start endpoint, and
wait before launching the agent — not merely until the node reports
`running`, which says only that a process exists, but until its engine
endpoint answers.

#### Scenario: An idle node is woken and used

- **WHEN** a fleet-routed launch finds no node serving the wanted model and one
  node is idle and able to serve it
- **THEN** that node is given the Spinloop's model as its deploy config, started,
  and the agent launches against it once its engine answers

#### Scenario: A node is woken for a Mac-only engine

- **WHEN** a fleet-routed launch finds no node serving the wanted model, and an
  idle node's daemon can run MTPLX
- **THEN** that node is woken with a config that runs the wanted model under
  `mtplx serve`, and the agent launches against it once its engine answers

### Requirement: The behaviour described here SHALL apply. A node

The behaviour described here SHALL apply. A node may be woken for an engine
that binds its model at launch — `llamacpp`, `vllm`, and `mtplx` — and a
`MODEL` that names a file on the node's own disk is a valid wake for it: the
node has the file, and only a destination that fetches its weights itself
refuses a local path.

#### Scenario: A started engine that is not yet loaded is waited for

- **WHEN** a woken node reports `running` while its engine is still loading
  weights and not yet answering
- **THEN** the launch waits for the engine to answer rather than launching the
  agent against an endpoint that refuses connections

#### Scenario: A node that cannot serve the model is passed over

- **WHEN** the first idle candidate rejects the pushed config as unservable and
  a second idle node accepts it
- **THEN** the second node is started and used

### Requirement: A node that refuses the config —

A node that refuses the config — a runner or model it cannot serve — SHALL
NOT fail the launch while other candidates remain: the next candidate SHALL
be tried, and the refusals SHALL be reported when none succeeds. Two clients
may wake the same node at once.

#### Scenario: No node can serve it

- **WHEN** every idle node rejects the config
- **THEN** the command fails, naming each node and the reason it refused

### Requirement: Losing that race

Losing that race is another route to the same place, not an error. The wait
SHALL be bounded by a timeout and SHALL report what it is waiting for,
because a cold node loads weights before it answers. Exceeding the timeout
SHALL fail naming the node and the endpoint that did not come up; the
started engine SHALL be left running rather than stopped, so a slow load is
not thrown away.

#### Scenario: A node that never comes up

- **WHEN** a woken node does not report running within the timeout
- **THEN** the command fails naming the node, and the engine it started is left
  running rather than stopped

### Requirement: `--no-wake` SHALL turn waking off: with no

`--no-wake` SHALL turn waking off: with no running node serving what is
wanted the command SHALL then fail, listing the nodes and their states and
naming the command that would start one.

#### Scenario: Waking is refused

- **WHEN** `--no-wake` is passed and no node is serving the wanted model
- **THEN** the command fails, listing the nodes with their states and naming the
  `spinloop fleet start` command that would start one, and nothing is started

### Requirement: Resolving the chosen node's endpoint

The address the agent is given SHALL be built from what the fleet file says
and what the node reports, in that order: a node's explicit engine override
in `fleet.yaml` SHALL be used as given, otherwise the host is the node's
`host` from the fleet file and the port and path come from the engine
endpoint the node's daemon reports. The node's daemon host SHALL NOT be
assumed to be the engine's: they are different ports, and one is not
derivable from the other.

#### Scenario: The endpoint is the node's host and the engine's port

- **WHEN** a node at `gpu-box` reports its engine serving on port 8080
- **THEN** the agent is given that node's engine at `gpu-box` on port 8080, not
  the daemon's control API port

#### Scenario: An explicit override wins

- **WHEN** a node's fleet entry sets an engine host and port
- **THEN** those are used, whatever the daemon reports

### Requirement: When a node reports its engine bound

When a node reports its engine bound to loopback only, and the node is not
reached over loopback, routing SHALL fail with a message saying the engine
answers only on that machine and naming both ways out — bind the engine to a
reachable address, or set the node's engine override — rather than handing
the agent an address that cannot connect.

#### Scenario: A node that reports no endpoint is named

- **WHEN** the chosen node is running but its daemon reports no engine endpoint,
  because it predates this field
- **THEN** the command fails naming that node and saying to upgrade its daemon
  or set the node's engine override in the fleet file

#### Scenario: A loopback-bound engine is refused, not guessed

- **WHEN** the chosen node reports its engine bound to loopback and the node is
  reached over the network
- **THEN** the command fails explaining the engine answers only on that machine,
  and names both the engine bind and the fleet-file override as remedies

### Requirement: Routing failures are loud and early

A fleet-routed launch that cannot resolve an endpoint SHALL fail before the
harness config is written and before the agent is launched, so a failed route
never leaves a half-applied config or an agent pointed at nothing. Every failure
SHALL name the fleet file it read, and — where the fleet was reached — the state
of each node it considered.

#### Scenario: A failed route leaves the config untouched

- **WHEN** routing fails because no node can serve the Spinloop's model
- **THEN** the harness config is not written and no agent is launched

#### Scenario: A whole fleet that cannot be reached

- **WHEN** no node in the fleet answers
- **THEN** the command fails naming the fleet file and each node's failure, not
  a single generic error

### Requirement: The engine key the client sets

Routing SHALL resolve the engine key from the variable the node's fleet
entry names, supply it to the node when it wakes one, and place it in the
launched agent's environment as `OPENAI_API_KEY` — and, for a harness that
reads the key under its own name, under that name too, as the cloud path
already does. A key already set in spinloop's environment SHALL win.

#### Scenario: A woken node is gated with the client's key

- **WHEN** routing wakes a daemon node and its fleet entry names a variable
  holding a key
- **THEN** the node is started gated with that key, and the launched agent's
  environment carries the same value as `OPENAI_API_KEY`

#### Scenario: No key wakes an ungated engine

- **WHEN** routing wakes a daemon node whose fleet entry names no engine key
- **THEN** the engine starts ungated and the agent launches with no key injected
  for it

### Requirement: The client is therefore the one party

The client is therefore the one party that holds the key: it decides what
the engine it starts is gated with, and it knows what to give the agent
because it set it. A daemon node whose fleet entry names no key SHALL wake
an ungated engine, which is correct for a node reached over loopback. A
cloud node is the exception: its engine is started by the control plane with
the key the plane stores for that node, not with a key the client supplies.

#### Scenario: A cloud node is reached with the key the plane holds

- **WHEN** routing selects a cloud node, the control plane's environment
  endpoint returns a key for it, and spinloop's environment sets no
  `OPENAI_API_KEY` of its own
- **THEN** the launched agent's environment carries the plane's key as
  `OPENAI_API_KEY`, whatever value the variable named by the fleet file's
  `apiKeyEnv` or the node's `engineTokenEnv` holds

#### Scenario: Two cloud nodes are each reached with their own key

- **WHEN** a fleet file lists two cloud nodes whose plane keys differ, and the
  file declares an `apiKeyEnv` holding a third value
- **THEN** each node is reached with its own plane key, and neither with the
  `apiKeyEnv` value

### Requirement: So

So the key a cloud node is reached with SHALL be the one the plane holds for
it, read from the plane's environment endpoint — the same read `spinloop
code --node` makes — whether the node was already running or was woken for
this launch. Each cloud node is reached with its own key, so cloud nodes
deployed with different keys can be routed to from one fleet file.

#### Scenario: A woken cloud node is reached with its plane key

- **WHEN** routing wakes a stopped cloud node
- **THEN** once its engine answers, the node is reached with the key the plane
  holds for it, not with no key

#### Scenario: A cloud node takes the fleet-wide key

- **WHEN** routing selects a cloud node whose entry names no `engineTokenEnv`,
  the plane's environment endpoint fails, and the fleet file declares an
  `apiKeyEnv` that is set
- **THEN** the launched agent's environment carries the `apiKeyEnv` value as
  `OPENAI_API_KEY`

### Requirement: The fleet file's

The fleet file's references are the fallback for when that read fails: the
node's own `engineTokenEnv` when it names one, otherwise the fleet file's
`apiKeyEnv`. When the read fails and no reference is named, routing SHALL
fail before the agent launches, naming the node, the plane's failure, and
the two places a reference can be named: a cloud node is never reached
ungated. A reference that is named but set nowhere SHALL fail the same way,
naming the variable.

#### Scenario: A cloud node's own key overrides the fleet-wide one

- **WHEN** the plane's environment endpoint fails for a cloud node that names
  its own `engineTokenEnv`, and the fleet file also declares an `apiKeyEnv`
- **THEN** the node's own variable is the key the agent is given, not the
  fleet-wide one

#### Scenario: A cloud node naming no reference needs none while the plane answers

- **WHEN** routing selects a cloud node whose entry names no `engineTokenEnv`,
  the fleet file declares no `apiKeyEnv`, and the plane returns a key for it
- **THEN** routing succeeds and the agent is given the plane's key

### Requirement: Routing SHALL NOT ask the daemon for

Routing SHALL NOT ask the daemon for a key, and the daemon SHALL NOT return
one: saying a key is required is a fact a router needs, and handing the key
out is not. Where routing selects a daemon node that is *already running* —
one it did not wake — the engine was gated by whoever started it.

#### Scenario: A cloud node with no key fails early

- **WHEN** the plane's environment endpoint fails for a cloud node whose entry
  names no `engineTokenEnv`, and the fleet file declares no `apiKeyEnv`
- **THEN** the command fails naming the node, the plane's failure, and both
  places a reference can be named, and no agent is launched

#### Scenario: An already-running gated node with no key fails early

- **WHEN** routing selects a daemon node that is already running a gated engine
  and the node's fleet entry names no key
- **THEN** the command fails naming the node and what to set, and no agent is
  launched

### Requirement: When such a node reports that

When such a node reports that it requires a key and the fleet entry names
none, routing SHALL fail before the agent launches, naming the node and the
variable to set: an agent that cannot authenticate is worse than a message
that says so.

#### Scenario: An unset variable fails before anything starts

- **WHEN** a node's fleet entry names an engine key variable that is set nowhere
- **THEN** the command fails naming the node and the variable, and no engine is
  started

#### Scenario: An exported key wins

- **WHEN** `OPENAI_API_KEY` is already set in the user's environment and a
  fleet-routed launch runs
- **THEN** the existing value reaches the agent unchanged

### Requirement: A fleet file naming a gateway routes the launch at it

A launch whose effective fleet file — one given by `--fleet`/`-f` or by
`SPINLOOP_FLEET`, or the `./fleet.yaml` in the working directory where the worn
Spinloop was not named explicitly — declares a `gateway` section SHALL route at
that gateway as a launch routes at an endpoint: the section's address SHALL be
written as the applied provider's base URL, with the OpenAI-compatible
prefix appended when it carries no path, and SHALL be placed in the launched
agent's environment as `OPENAI_BASE_URL`.

#### Scenario: A launch is pointed at the fleet's gateway

- **WHEN** the user runs a launch against a fleet file whose `gateway` section
  names an address, and the section's token variable is set
- **THEN** the launched agent's environment carries `OPENAI_BASE_URL` at the
  section's address with the OpenAI-compatible prefix, the applied provider's
  base URL is the same address, and no node is contacted

### Requirement: No node SHALL be contacted and none

No node SHALL be contacted and none SHALL be woken: the gateway has already
done the choosing. The gateway's token SHALL be resolved from the variable
the section names — or from `OPENAI_API_KEY` where the section names none —
through the client's existing key chain, with a variable already set in
spinloop's environment winning. When the variable is set nowhere, the launch
SHALL fail before the harness config is written, naming the variable to set.

#### Scenario: A missing gateway token fails early

- **WHEN** a launch routes at a fleet file's `gateway` section and the
  variable the section names is set nowhere
- **THEN** the launch fails before the harness config is written, naming the
  variable to set

### Requirement: A Spinloop that pins a `BASEURL` SHALL

A Spinloop that pins a `BASEURL` SHALL NOT be routed at the section: the
pinned address wins, as it wins over an endpoint.

#### Scenario: A pinned BASEURL still wins over the section

- **WHEN** a Spinloop pins a `BASEURL` and its fleet file names a gateway
- **THEN** the `BASEURL` is used, the gateway is not, and the launch says it
  is not routing

### Requirement: fleet route answers a fleet file naming a gateway

`spinloop fleet route` on a Spinloop whose fleet file declares a `gateway`
section SHALL report that the gateway has already chosen: it SHALL name the
address the launch will be given, SHALL NOT query any node, and SHALL NOT wake
one.

#### Scenario: A route against a file naming a gateway names it

- **WHEN** the user runs `spinloop fleet route` on a Spinloop whose fleet file
  declares a `gateway` section
- **THEN** the output names the section's address as the one the launch will
  use, no node is queried, and nothing is started

### Requirement: A launch through a fleet's gateway needs no Spinloop

A launch routed through a fleet SHALL NOT require a Spinloop when the
effective fleet file declares a `gateway` section. A gateway resolves the
model per request rather than by matching a node against one, so there is no
model for a Spinloop to name; requiring one would ask for a file whose
contents the launch then ignores.

#### Scenario: No Spinloop, a gateway routes anyway

- **WHEN** the user runs `spinloop code --fleet ./fleet.yaml` in a directory
  holding no Spinloop, and that fleet file names a gateway with its token set
  and models to list
- **THEN** the launch does not fail: the active harness is configured with a
  provider at the gateway's address, its model list populated from the
  gateway's `GET /v1/models`, no single default model set, and the harness
  launches against the gateway

### Requirement: Where the fleet file names no gateway

Where the fleet file names no gateway, a launch with no Spinloop SHALL fail
before launching, saying that `--fleet` or `SPINLOOP_FLEET` needs a Spinloop
because it is the
Spinloop's model that decides which node can serve you: a node can only be
matched by the model a Spinloop names. Where the named fleet file cannot be
read at all, the failure SHALL name that file rather than the missing
Spinloop — the file is the thing the launch was pointed at.

#### Scenario: Models are configured with the gateway's reported limits

- **WHEN** a launch routes at a gateway and the gateway's `GET /v1/models`
  reports a context size for a model
- **THEN** the harness is configured with that model carrying its context and
  output limits from the gateway's report, not the harness's own default

### Requirement: The same applies to a Spinloop that

The same applies to a Spinloop that is given but names neither a model nor
an alias, when routed at a gateway: the launch SHALL NOT fail on that
account either, for the same reason. Whenever the harness is configured this
way — routed at a gateway, with no model or alias to apply — the launch
SHALL query the gateway's `GET /v1/models` and use the result as the
harness's model list, so the harness has something to choose from instead of
an empty one.

#### Scenario: An unreported model is configured unlimited

- **WHEN** a launch routes at a gateway and the gateway's `GET /v1/models`
  reports no context size for a model
- **THEN** the harness is configured with that model listed, carrying no
  limits

### Requirement: Where the gateway reports a context size

Where the gateway reports a context size for a model, the harness SHALL
configure that model with its context and output limits set to the gateway's
report — the output limit derived from the model's context the same way the
Spinloop apply derives it — rather than leaving the model unlimited, so the
harness's view of the model is the window the engine actually serves.

#### Scenario: No Spinloop and no gateway still fails

- **WHEN** the user runs `spinloop code --fleet ./fleet.yaml` in a directory
  holding no Spinloop, and that fleet file names no gateway
- **THEN** the launch fails saying `--fleet` or `SPINLOOP_FLEET` needs a
  Spinloop, and no harness is launched

### Requirement: Where the gateway reports no context size

Where the gateway reports no context size for a model, that model SHALL be
listed unlimited, the same terms an unreported model is today. A failure to
complete that query (the gateway unreachable, timed out, or answering
something unusable) SHALL NOT fail the launch: it SHALL warn and configure
the harness with an empty model list, on the same terms a launch already
warns and carries on when it cannot refresh a cloud endpoint's key.

#### Scenario: A named fleet file that cannot be read names itself

- **WHEN** the user runs `spinloop code --fleet ./fleet.yaml` where that file
  does not exist
- **THEN** the launch fails naming the fleet file it could not read, rather
  than the Spinloop it also lacks

### Requirement: The behaviour described here SHALL apply. This model-list

The behaviour described here SHALL apply. This model-list population is a
capability of harnesses whose config format holds more than one model per
provider; a harness with no such concept is configured with no model or
alias.

#### Scenario: A Spinloop naming no model routes at a gateway

- **WHEN** a launch routes at a gateway with a Spinloop that names neither a
  model nor an alias
- **THEN** the launch does not fail on that account, and the harness's model
  list is populated from the gateway

### Requirement: The provider such a launch configures SHALL

The provider such a launch configures SHALL be named and keyed by the
gateway, not by the catalogue's shared generic id: its display name SHALL
lead with "Gateway" — not the catalogue engine's own generic label —
followed by the gateway's `name` where the fleet file's `gateway` section
gives one, or its address otherwise (e.g. "Gateway (dev-2)" or "Gateway
(localhost:4000)"), the same "<label> (<qualifier>)" shape a cloud
environment already reads as (e.g. "llama.cpp (dev-2)").

#### Scenario: An unreachable gateway warns rather than failing

- **WHEN** a launch is configured against a gateway whose `GET /v1/models`
  cannot be completed
- **THEN** the launch warns, configures the harness with an empty model list,
  and still launches

### Requirement: The behaviour described here SHALL apply. This keeps

The behaviour described here SHALL apply. This keeps a second gateway from
overwriting the first's configured block, and — since the word a user
actually searches a model picker for is "gateway" — lets them find it at
all.

#### Scenario: The configured provider is named for its gateway

- **WHEN** a launch is configured against a fleet file's gateway
- **THEN** the provider's display name leads with "Gateway" and is qualified by
  the section's `name` where it gives one, or by the gateway's address
  otherwise, so a second gateway does not overwrite the first's block

### Requirement: A launch routed through a fleet or pinned to a node

`spinloop harness` SHALL route a worn Spinloop through a fleet when `--fleet
<path>` — or its `-f <path>` short form — is given, or when `SPINLOOP_FLEET` is
set, and, when the worn Spinloop was not named explicitly, through a
`./fleet.yaml` in the working directory. A worn Spinloop is named explicitly
when the user gives its path — a leading positional argument or a
`--spinloop`/`-O` value — or when `SPINLOOP_ALIAS` is set; a valueless
`--spinloop` wears the default Spinloop and is not named.

#### Scenario: A running node becomes the agent's endpoint

- **WHEN** the user runs `spinloop harness -O` in a directory holding a
  `Spinloop` and a `fleet.yaml`, and a node in that fleet is running the model
  the Spinloop names
- **THEN** the launched agent's environment carries `OPENAI_BASE_URL` pointing
  at that node's engine, and the applied provider's base URL is the same
  address

#### Scenario: The flag overrides the directory's fleet file

- **WHEN** the user runs `spinloop harness -O --fleet=./cluster.yaml` in a
  directory holding a `Spinloop` and a `fleet.yaml`
- **THEN** the nodes in `./cluster.yaml` are the candidates, not the ones in
  the directory's `fleet.yaml`

### Requirement: An explicitly named Spinloop SHALL NOT pick

An explicitly named Spinloop SHALL NOT pick up a fleet file from the working
directory on its own: the user pointed at that file deliberately, and
routing happens only when `--fleet` or `SPINLOOP_FLEET` is also given.

#### Scenario: The short form overrides the directory's fleet file

- **WHEN** the user runs `spinloop harness -O -f ./cluster.yaml` in a directory
  holding a `Spinloop` and a `fleet.yaml`
- **THEN** the nodes in `./cluster.yaml` are the candidates, not the ones in
  the directory's `fleet.yaml`

#### Scenario: No fleet file in force leaves the launch local

- **WHEN** the user runs `spinloop harness -O` in a directory holding a
  `Spinloop` and no `fleet.yaml`, passing no `--fleet` and setting no
  `SPINLOOP_FLEET`
- **THEN** no fleet file is read, no node is contacted, and the launch behaves
  as it did before

#### Scenario: The environment routes an explicitly named Spinloop

- **WHEN** `SPINLOOP_FLEET=./cluster.yaml` is set and the user runs
  `spinloop harness ./elsewhere/Spinloop` in a directory holding a different
  `fleet.yaml`
- **THEN** the nodes in `./cluster.yaml` are the candidates, and the
  directory's `fleet.yaml` is not read

### Requirement: The behaviour described here SHALL apply. A launch

The behaviour described here SHALL apply. A launch that wears no Spinloop
applies nothing and routes nothing, in a directory holding a `fleet.yaml` or
not — unless `--node` names a target alongside a fleet in force, which
routes: it is served by the fleet's gateway where one is declared, and
otherwise fails saying the Spinloop is what decides which node can serve.

#### Scenario: An explicitly named Spinloop does not route

- **WHEN** the user runs `spinloop harness ./elsewhere/Spinloop` in a directory
  holding a `fleet.yaml`, and passes no `--fleet`
- **THEN** no fleet file is read, no node is contacted, and the launch applies
  the Spinloop locally

#### Scenario: The flag routes an explicitly named Spinloop

- **WHEN** the user runs `spinloop harness ./elsewhere/Spinloop --fleet
  ./cluster.yaml`
- **THEN** the nodes in `./cluster.yaml` are the candidates

### Requirement: Where a Spinloop is worn and neither

Where a Spinloop is worn and neither a flag, nor `SPINLOOP_FLEET`, nor a
directory `./fleet.yaml` is in force, the launch SHALL behave exactly as it
does without routing. Routing SHALL choose one node and give the launched agent
that node's engine as its OpenAI-compatible endpoint: the chosen base URL SHALL
be written as the applied provider's base URL, in the same place an
environment's address is written, and SHALL also be placed in the launched
agent's environment as `OPENAI_BASE_URL`.

#### Scenario: An aliased Spinloop does not route

- **WHEN** `SPINLOOP_ALIAS` is set and the user runs `spinloop harness -O` in
  a directory holding a `fleet.yaml`, passing no `--fleet` and setting no
  `SPINLOOP_FLEET`
- **THEN** no fleet file is read, and the launch applies the aliased Spinloop
  locally

#### Scenario: A pinned BASEURL is not routed

- **WHEN** a `Spinloop` beside a `fleet.yaml` names a `BASEURL`, and the user
  runs `spinloop harness -O`
- **THEN** the `BASEURL` is used, no node is selected, and spinloop reports
  that it is not routing through the fleet

### Requirement: A variable already set in spinloop's environment

A variable already set in spinloop's environment SHALL win, as it does on
the cloud path — routing fills what is unset, it does not override an
explicit choice. A Spinloop that pins a `BASEURL` SHALL NOT be routed: the
pinned address wins and spinloop SHALL say it is not routing through the
fleet, rather than silently selecting a node whose address it then discards.

#### Scenario: An exported base URL wins

- **WHEN** `OPENAI_BASE_URL` is already set in the user's environment and a
  fleet-routed launch runs
- **THEN** the existing value reaches the agent unchanged

### Requirement: A launch given `--node <name>` — or

A launch given `--node <name>` — or its `-n <name>` short form — alongside a
fleet, whether the directory's `fleet.yaml`, a `--fleet` flag, or
`SPINLOOP_FLEET`, SHALL pin the selection to that fleet's node of that name, as
above: naming a node and the fleet it belongs to is one answer, not a conflict.

#### Scenario: --node with a fleet pins that fleet's node

- **WHEN** the user runs `spinloop harness --node dev-2` in a directory holding
  a `fleet.yaml` that has no node named `dev-2`
- **THEN** the launch fails naming `dev-2` and the fleet's known nodes, and does
  not fall back to a registered environment named `dev-2`

### Requirement: A `--node` whose name is not

A `--node` whose name is not a node of the fleet in force SHALL fail naming
that fleet's known nodes rather than resolving the name as a registered
environment — with a fleet in force the name is a fleet node's, always.
Where no fleet is in force the same flag names a registered environment
instead.

#### Scenario: --node with no fleet names a registered environment

- **WHEN** the user runs `spinloop harness -O --node dev-2` in a directory
  holding a `Spinloop` and no `fleet.yaml`, passing no `--fleet`
- **THEN** the launch is applied against the registered environment `dev-2`, as
  the same launch formerly given `--env dev-2` was

### Requirement: The chosen node and the reason it

The chosen node and the reason it was chosen SHALL be reported on stderr
before the agent launches, so a launch that lands somewhere unexpected says
so at the time rather than at the first request.

#### Scenario: The choice is announced

- **WHEN** a fleet-routed launch selects a node
- **THEN** the node's name, the resolved endpoint, and why it was chosen are
  written to stderr before the harness is launched

### Requirement: Routing selects one explicit instance per node
Routing SHALL consider every engine instance reported on each candidate node, match model or served name per instance, and carry the selected `instanceId` into endpoint resolution. It SHALL select exactly one instance per node and request, using the fleet activity preference and then deterministic `instanceId` order; it SHALL NOT aggregate instances or pick an arbitrary one.

#### Scenario: Instances on one node are ranked individually
- **WHEN** two instances on one node match the wanted model
- **THEN** the activity preference chooses one and equal activity falls back to the lexicographically smaller instance ID

#### Scenario: The chosen endpoint belongs to the chosen instance
- **WHEN** a route is resolved
- **THEN** the endpoint and engine key come from the selected instance, never another instance on the node

### Requirement: Equivalent wakes are coalesced
Concurrent wakes SHALL be coalesced by node plus model and deploy config, or the daemon SHALL make the equivalent start idempotent, so a race creates at most one equivalent engine instance. A wake SHALL use the returned instance ID and wait for that instance to become ready.

#### Scenario: Concurrent equivalent wakes share one instance
- **WHEN** two requests wake the same node for the same model and config
- **THEN** one instance is created and both callers wait on that same instance

### Requirement: Node wake never displaces a running engine
A node-level wake SHALL start only when no engine is already running on that node. If any instance is running, the start SHALL conflict and routing SHALL NOT stop it or create a replacement implicitly; only an explicitly matching existing instance may be used.

#### Scenario: A running different-model instance blocks wake
- **WHEN** a node has a running instance serving another model and the requested model is absent
- **THEN** no new engine is started and the running instance is untouched

#### Scenario: A stopped cloud node has no daemon relay
- **WHEN** a stopped cloud node's control-plane reply omits `engineInstances` because there is no running EC2 instance
- **THEN** the client treats the instance list as known empty and allows the cloud start API to boot the node
- **AND** a running or unknown state with no instance list still fails closed without sending a start request
