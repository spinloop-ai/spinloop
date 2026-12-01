## MODIFIED Requirements

### Requirement: The engine key the client sets

Routing SHALL resolve the engine key from the variable the node's fleet entry
names, supply it to the node when it wakes one, and place it in the launched
agent's environment as `OPENAI_API_KEY` — and, for a harness that reads the key
under its own name, under that name too, as the cloud path already does. A key
already set in spinloop's environment SHALL win.

The client is therefore the one party that holds the key: it decides what the
engine it starts is gated with, and it knows what to give the agent because it
set it. A daemon node whose fleet entry names no key SHALL wake an ungated
engine, which is correct for a node reached over loopback.

A cloud node is the exception: its engine is started by the control plane with
the key the plane stores for that node, not with a key the client supplies. So
the key a cloud node is reached with SHALL be the one the plane holds for it,
read from the plane's environment endpoint — the same read `spinloop code
--node` makes — whether the node was already running or was woken for this
launch. Each cloud node is reached with its own key, so cloud nodes deployed
with different keys can be routed to from one fleet file. The fleet file's
references are the fallback for when that read fails: the node's own
`engineTokenEnv` when it names one, otherwise the fleet file's `apiKeyEnv`.
When the read fails and no reference is named, routing SHALL fail before the
agent launches, naming the node, the plane's failure, and the two places a
reference can be named: a cloud node is never reached ungated. A reference that
is named but set nowhere SHALL fail the same way, naming the variable.

Routing SHALL NOT ask the daemon for a key, and the daemon SHALL NOT return one:
saying a key is required is a fact a router needs, and handing the key out is
not.

Where routing selects a daemon node that is *already running* — one it did not
wake — the engine was gated by whoever started it. When such a node reports that
it requires a key and the fleet entry names none, routing SHALL fail before the
agent launches, naming the node and the variable to set: an agent that cannot
authenticate is worse than a message that says so.

#### Scenario: A woken node is gated with the client's key

- **WHEN** routing wakes a daemon node and its fleet entry names a variable
  holding a key
- **THEN** the node is started gated with that key, and the launched agent's
  environment carries the same value as `OPENAI_API_KEY`

#### Scenario: No key wakes an ungated engine

- **WHEN** routing wakes a daemon node whose fleet entry names no engine key
- **THEN** the engine starts ungated and the agent launches with no key injected
  for it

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

#### Scenario: A cloud node's own key overrides the fleet-wide one

- **WHEN** the plane's environment endpoint fails for a cloud node that names
  its own `engineTokenEnv`, and the fleet file also declares an `apiKeyEnv`
- **THEN** the node's own variable is the key the agent is given, not the
  fleet-wide one

#### Scenario: A cloud node naming no reference needs none while the plane answers

- **WHEN** routing selects a cloud node whose entry names no `engineTokenEnv`,
  the fleet file declares no `apiKeyEnv`, and the plane returns a key for it
- **THEN** routing succeeds and the agent is given the plane's key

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

#### Scenario: An unset variable fails before anything starts

- **WHEN** a node's fleet entry names an engine key variable that is set nowhere
- **THEN** the command fails naming the node and the variable, and no engine is
  started

#### Scenario: An exported key wins

- **WHEN** `OPENAI_API_KEY` is already set in the user's environment and a
  fleet-routed launch runs
- **THEN** the existing value reaches the agent unchanged
