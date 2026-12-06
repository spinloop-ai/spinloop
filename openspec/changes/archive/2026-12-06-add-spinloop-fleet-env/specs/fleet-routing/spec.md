# Spec Delta

## MODIFIED Requirements

### Requirement: A fleet file naming a gateway routes the launch at it

A launch whose effective fleet file — one given by `--fleet`/`-f` or by
`SPINLOOP_FLEET`, or the `./fleet.yaml` in the working directory where the worn
Spinloop was not named explicitly — declares a `gateway` section SHALL route at
that gateway the way a launch routes at an endpoint: the section's address
SHALL be written as the applied provider's base URL, with the OpenAI-compatible
prefix appended when it carries no path, and SHALL be placed in the launched
agent's environment as `OPENAI_BASE_URL`.

#### Scenario: A launch is pointed at the fleet's gateway

- **WHEN** the user runs a launch against a fleet file whose `gateway` section
  names an address, and the section's token variable is set
- **THEN** the launched agent's environment carries `OPENAI_BASE_URL` at the
  section's address with the OpenAI-compatible prefix, the applied provider's
  base URL is the same address, and no node is contacted

### Requirement: Where the fleet file names no gateway

Where the fleet file names no gateway, a launch with no Spinloop SHALL fail
before launching, saying that `--fleet` or `SPINLOOP_FLEET` needs a Spinloop
because it is the Spinloop's model that decides which node can serve you: a
node can only be matched by the model a Spinloop names. Where the named fleet
file cannot be read at all, the failure SHALL name that file rather than the
missing Spinloop — the file is the thing the launch was pointed at.

#### Scenario: Models are configured with the gateway's reported limits

- **WHEN** a launch routes at a gateway and the gateway's `GET /v1/models`
  reports a context size for a model
- **THEN** the harness is configured with that model carrying its context and
  output limits from the gateway's report, not the harness's own default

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
directory on its own: the user pointed at that file deliberately, and routing
happens only when `--fleet` or `SPINLOOP_FLEET` is also given.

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