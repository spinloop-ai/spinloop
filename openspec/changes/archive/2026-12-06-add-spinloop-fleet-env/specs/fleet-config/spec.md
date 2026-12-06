# Spec Delta

## ADDED Requirements

### Requirement: Naming the fleet file in the environment

The `SPINLOOP_FLEET` environment variable SHALL name the fleet file for every
command that takes a `--fleet` flag but was given none. It SHALL rank below an
explicit `--fleet`/`-f` flag and above the working directory's `./fleet.yaml`,
so a command given the flag is unaffected, and the variable changes which
fleet file the command acts on — it never changes whether a fleet is required.

The variable SHALL count as naming the fleet file explicitly, the way
`SPINLOOP_ALIAS`'s Spinloop is: it SHALL beat a `fleet.yaml` discovered in the
working directory, and `--node` SHALL narrow within the file it names, with no
fall-through to the control plane — only a discovered `fleet.yaml` answers to
the plane. A command that would fail for want of a fleet SHALL name the
variable among the ways to give one.

An empty or unset `SPINLOOP_FLEET` SHALL have no effect.

#### Scenario: The variable names the fleet

- **WHEN** `SPINLOOP_FLEET=./cluster.yaml` is set and a command that acts on a
  fleet runs with no `--fleet`, in a directory holding a different `fleet.yaml`
- **THEN** `./cluster.yaml` is the fleet the command acts on

#### Scenario: The flag beats the variable

- **WHEN** `SPINLOOP_FLEET=./cluster.yaml` is set and the command is given
  `--fleet ./other.yaml`
- **THEN** `./other.yaml` is the fleet the command acts on, and the variable is
  ignored

#### Scenario: The variable counts as a stated fleet for --node

- **WHEN** `SPINLOOP_FLEET=./cluster.yaml` is set and the command runs with
  `--node ghost`, a name `./cluster.yaml` does not hold, while the resolved
  plane holds a node named `ghost`
- **THEN** the command fails naming `./cluster.yaml` and its known nodes, and
  does not resolve `ghost` on the plane

#### Scenario: Unset changes nothing

- **WHEN** `SPINLOOP_FLEET` is unset or empty and a command that acts on a
  fleet runs with no `--fleet`
- **THEN** the working directory's `fleet.yaml` is used, exactly as before

## MODIFIED Requirements

### Requirement: Resolution of fleet and node targets

Every command that acts on a fleet — the `spinloop fleet` group, and the
top-level verbs that read one — SHALL resolve the fleet the same way, from
the flags and the environment given: `--node <name>` names a single cloud node
on the plane the caller's credentials and region resolve, `--fleet <path>`
names a fleet file, `SPINLOOP_FLEET` names one where the flag is absent, and
with neither the fleet file is `./fleet.yaml` in the working directory. One
rule serves every such command, so a target means the same thing wherever it
is given.

#### Scenario: Default resolution

- **WHEN** a `spinloop fleet` command runs in a directory containing
  `fleet.yaml` with no `--fleet` or `--node` flag
- **THEN** that file is used

#### Scenario: --node narrows the discovered fleet

- **WHEN** `spinloop status -n gpu-box` runs in a directory whose
  `fleet.yaml` holds a node named `gpu-box`, passing no `--fleet`
- **THEN** the command reads only that node: its row alone, its log alone,
  its engine alone

#### Scenario: A discovered fleet without the node falls back to the registry

- **WHEN** `spinloop status --node prod` runs in a directory whose
  `fleet.yaml` holds no node named `prod` and the resolved plane holds a
  node named `prod`
- **THEN** the command acts on that node's fleet of one

### Requirement: Where no target resolves — no `--node`

Where no target resolves — no `--node`, no `--fleet`, no `SPINLOOP_FLEET`, and
no fleet file at the expected path — the command SHALL fail naming every way
to give one: the expected path, `--fleet <path>`, `SPINLOOP_FLEET`, and
`--node <name>`. It SHALL NOT look for an engine on the machine it is running
on. A local engine is already shown by the command that runs it, and a machine
whose engines are to be read this way names them in a fleet file like any
other.

#### Scenario: A name nothing answers names the fleet it was checked against

- **WHEN** `spinloop status --node ghost` runs in a directory whose
  `fleet.yaml` holds no node named `ghost` and no node named `ghost`
  is deployed on the resolved plane
- **THEN** the failure names `ghost`, the `fleet.yaml` it was not found in,
  the fleet's known node names, and the plane it was not found on

#### Scenario: A drive command takes -n as the node name

- **WHEN** `spinloop fleet start -n gpu-box` runs in a directory whose
  `fleet.yaml` holds a node named `gpu-box`, naming no node positionally
- **THEN** that node alone is started, and the command does not ask for the
  name to be repeated

#### Scenario: Explicit path

- **WHEN** `spinloop fleet status --fleet ./cluster.yaml` runs
- **THEN** that file is used

### Requirement: `--fleet` SHALL carry a `-f` short form

`--fleet` SHALL carry a `-f` short form on every `spinloop fleet` subcommand
except `fleet logs`, where `-f` is the short form of `--follow`; on `fleet
logs` the fleet file SHALL be named by the long form `--fleet` only.
`--node` SHALL carry the `-n` short form everywhere it appears, including
`fleet deploy` and `cloud deploy`, where `--dry-run` SHALL have no short
form so that `-n` means one thing across the whole surface.

#### Scenario: A path is not a node name

- **WHEN** `spinloop fleet status --node ./cloud.json` runs
- **THEN** it fails saying a node name is a plain identifier with no
  path

#### Scenario: No target at all names every way to give one

- **WHEN** a command that acts on a fleet runs with no `--node`, no `--fleet`,
  no `SPINLOOP_FLEET`, and no fleet file at the expected path
- **THEN** it fails naming the expected path, `--fleet <path>`, `SPINLOOP_FLEET`
  and `--node <name>`, and contacts nothing

#### Scenario: No engine on this machine is looked for

- **WHEN** a read verb runs with no target resolvable on a machine that is
  running an engine with its control API up
- **THEN** it fails as above rather than reporting that engine: a local engine
  is read through the command that runs it, or by naming the machine in a fleet
  file