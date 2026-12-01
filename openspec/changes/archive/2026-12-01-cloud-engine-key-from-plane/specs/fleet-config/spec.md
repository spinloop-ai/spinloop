## MODIFIED Requirements

### Requirement: Fleet-wide API key reference

A `fleet.yaml` MAY declare a top-level `apiKeyEnv` naming the environment
variable that holds an API key for the fleet's cloud nodes. The file SHALL hold
the variable's *name*, never the value — the same discipline as the daemon and
engine-token references — and the reference SHALL be resolved exactly the way
those are: the process environment first, then the `.env` beside the fleet file.

A cloud node's engine is started by the control plane with the key the plane
stores for that node, so the key a fleet client reaches it with SHALL be the one
the plane holds. The fleet-wide reference, and a cloud node's own
`engineTokenEnv`, are the fallback for when the plane cannot supply that key.
Within the fallback, a cloud node whose own entry names no `engineTokenEnv`
takes the fleet-wide key, and a node's own `engineTokenEnv` SHALL override the
fleet-wide reference. A cloud node SHALL NOT be required to name either: with
the plane reachable, neither is needed. A daemon node SHALL NOT take the
fleet-wide reference: it is gated only by its own `engineTokenEnv`, exactly as
it is today.

A reference that is named but resolves to nothing SHALL be a configuration error
naming the variable, in the same way a missing engine-token variable is.

#### Scenario: The plane's key beats the fleet-wide one

- **WHEN** a `fleet.yaml` declares `apiKeyEnv: SHARED_KEY`, that variable is
  set, and it lists two `kind: cloud` nodes the plane holds different keys for
- **THEN** each node is reached with the key the plane holds for it, not with
  the value of `SHARED_KEY`

#### Scenario: A fleet shares one key across its remotes

- **WHEN** a `fleet.yaml` declares `apiKeyEnv: SHARED_KEY`, that variable is
  set, it lists two `kind: cloud` nodes that name no `engineTokenEnv`, and the
  plane's environment endpoint fails for both
- **THEN** the value of `SHARED_KEY` is the key both remotes are reached with

#### Scenario: A per-node reference overrides the fleet-wide one

- **WHEN** a `fleet.yaml` declares `apiKeyEnv: SHARED_KEY`, one cloud node
  names `engineTokenEnv: SPECIAL_KEY`, and the plane's environment endpoint
  fails
- **THEN** that node is reached with the value of `SPECIAL_KEY` and the other
  remotes with the value of `SHARED_KEY`

#### Scenario: A cloud node may name no key

- **WHEN** a `fleet.yaml` declares no `apiKeyEnv` and lists a cloud node naming
  no `engineTokenEnv`
- **THEN** the file is valid, and the node is reached with the key the plane
  holds for it

#### Scenario: The fleet file holds no key value

- **WHEN** a `fleet.yaml` declaring `apiKeyEnv` is parsed
- **THEN** it carries only the reference, never a literal key value

#### Scenario: An unset fleet-wide variable names itself

- **WHEN** a `fleet.yaml` declares an `apiKeyEnv` that is set nowhere, and a
  cloud node naming no key of its own is reached for its key while the plane's
  environment endpoint fails
- **THEN** the failure names that variable, and no agent is launched without a
  key

#### Scenario: A daemon node is not gated by the fleet-wide key

- **WHEN** a `fleet.yaml` declares `apiKeyEnv` and a daemon node names no
  `engineTokenEnv`
- **THEN** the daemon node is started ungated, as it is today
