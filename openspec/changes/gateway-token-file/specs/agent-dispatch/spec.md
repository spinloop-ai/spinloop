# Spec Delta

## MODIFIED Requirements

### Requirement: The bare backend

The bare backend SHALL run an admitted item's harness as a process on the
orchestrator's own host, in its own process group, working in a
`workspace` subdirectory of the item's own directory (created fresh on
every launch, if it is not already there), its config the harness's own
host config file, written with the gateway's provider before the launch the
way it always has been. Stopping the item SHALL stop the process group:
the polite signal first, then, where the grace runs out, the hard end.

#### Scenario: An item runs as a bare process

- **WHEN** the run admits an item under the bare backend
- **THEN** the harness runs as a process on the orchestrator's host,
  working in the item's own `workspace` subdirectory, its inference
  pointed at the gateway

### Requirement: The token the provider needs SHALL reach

The token the provider needs SHALL reach the agent in a form the agent's own
config loader resolves — never in the assumption that the process loading
the agent's config shares the dispatch's environment. Under the docker
backend the token SHALL reach the container through its environment, which
the container's own harness config resolves there. Under the bare backend
the token SHALL reach the agent through the provider block's reference to
the managed token file (see the provider catalogue), so a harness config
loaded by a process started without the token — opencode's background
service, typically — still authenticates. Stopping the item SHALL stop the
container: the polite signal first, then, where the grace runs out, the
hard end. A docker failure — the daemon unreachable, the image missing, the
container refusing to start — SHALL fail the item alone, naming the item and
the cause, the rest of the backlog going on.

#### Scenario: A docker failure fails the item alone

- **WHEN** the docker daemon does not answer, or the agent image is not
  present, when the run tries to launch an item under the docker backend
- **THEN** the item is failed, naming the item and the cause, and the rest
  of the backlog goes on

#### Scenario: The token reaches the agent whatever loads its config

- **WHEN** the run admits an item under the bare backend, and the process
  that loads the harness's config holds no gateway token in its environment
- **THEN** the agent's requests still carry the gateway's token, because the
  provider block references the managed token file the loader reads itself

## ADDED Requirements

### Requirement: The dispatch block SHALL be keyed and named by the gateway

The provider block a dispatch writes SHALL be keyed and named by the
gateway, not by the node the item matched to: its display name SHALL lead
with "Gateway", followed by the gateway's `name` where the fleet file's
`gateway` section gives one, or the gateway's address otherwise — the same
shape and key a launch routed through the same gateway is configured under,
so a second gateway gets its own block and no dispatch leaves a per-node
block behind. The block's model SHALL remain the matched node's model: the
node decides what the agent asks for, and the gateway routes.

#### Scenario: A dispatch is configured under its gateway

- **WHEN** the run admits an item under the bare backend, matched to a node
- **THEN** the harness config's provider block is keyed and named for the
  gateway — "Gateway (<label>)", the label the fleet file's `gateway`
  section gives by `name`, or the gateway's address where it gives none —
  carrying the matched node's model, and no per-node block is written

#### Scenario: A second gateway keeps its own block

- **WHEN** a run against a second gateway dispatches an item
- **THEN** the second gateway's block is written alongside the first's, and
  neither overwrites the other