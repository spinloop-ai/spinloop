# fleet-routing — Delta

## MODIFIED Requirements

### Requirement: A launch through a fleet's gateway needs no Spinloop

A launch routed through a fleet SHALL NOT require a Spinloop when the
effective fleet file declares a `gateway` section. A gateway resolves the
model per request rather than by matching a node against one, so there is no
model for a Spinloop to name; requiring one would ask for a file whose
contents the launch then ignores. Where the section names a `defaultModel`,
the launch SHALL configure the harness with that model as its default model —
so the agent runs against it out of the box — when the gateway reports the
model among the ones its `GET /v1/models` lists; where the gateway reports no
such model, or reports no list at all, the launch SHALL warn and leave the
harness's default model unset, as it does today. A selection that names a
model or an alias of its own keeps it: the section's default sets no default
over an explicit one.

#### Scenario: No Spinloop, a gateway routes anyway

- **WHEN** the user runs `spinloop code --fleet ./fleet.yaml` in a directory
  holding no Spinloop, and that fleet file names a gateway with its token set
  and models to list, and the section names no default model
- **THEN** the launch does not fail: the active harness is configured with a
  provider at the gateway's address, its model list populated from the
  gateway's `GET /v1/models`, no single default model set, and the harness
  launches against the gateway

#### Scenario: The section's default model becomes the harness's

- **WHEN** the user runs `spinloop code --fleet ./fleet.yaml` in a directory
  holding no Spinloop, the fleet file's `gateway` section names a
  `defaultModel`, and the gateway reports that model among its models
- **THEN** the harness is configured with the gateway's model list and with
  the section's model as its default model, and the launch says so

#### Scenario: A default the gateway does not report warns

- **WHEN** the section names a `defaultModel` the gateway's `GET /v1/models`
  does not list
- **THEN** the launch warns naming the model and what the gateway does report,
  leaves the harness's default model unset, and still launches

#### Scenario: A single-model harness carries the default

- **WHEN** the active harness's configuration holds one model per provider,
  and the section names a `defaultModel` the gateway reports
- **THEN** the configured connection carries the default model

#### Scenario: An explicit model still wins

- **WHEN** a launch routed at the gateway wears a Spinloop naming a model, and
  the fleet file's `gateway` section names a different `defaultModel`
- **THEN** the Spinloop's model is the harness's default model, and the
  section's is not applied