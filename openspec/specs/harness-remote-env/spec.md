# harness-remote-env Specification

## Purpose

Making a cloud endpoint's credentials reach the launched agent without the
user doing anything. `spinloop harness --node <name>` fetches the named
environment's endpoint environment variables and injects them into the child
process, so the agent authenticates against a key that only ever existed in
Secrets Manager. The failure mode this replaces is silent: a user who forgets
to `eval` the exports gets an agent that cannot connect, so no way this can
fail is allowed to pass unremarked — and when it leaves the agent with no key
at all, it fails before the harness launches.

## Requirements

### Requirement: harness cloud error is loud

When the named environment's endpoint cannot be fetched during `spinloop
harness`, the command SHALL report the failure on stderr rather than
discarding it, and SHALL bound the attempt with a timeout so an unresponsive
control plane cannot block the launch indefinitely.

#### Scenario: AWS credentials failure surfaces early
- **WHEN** AWS credentials are not available, no API key is set locally, and the user runs `spinloop harness --node dev-2`
- **THEN** the command fails with a clear error before attempting to launch the harness

#### Scenario: cloud not deployed surfaces early
- **WHEN** the environment named by `--node` has no registered configuration (no deploy yet) and the user runs `spinloop harness --node dev-2`
- **THEN** the command fails with a clear error naming the environment and saying to deploy it

### Requirement: The failure SHALL be fatal — before

The failure SHALL be fatal — before the harness is launched and before its
config is written — when no API key is otherwise available to the launched
agent, because the endpoint refuses every request without one. The error
SHALL name the environment, carry the underlying cause, and say how to
resolve it: start the endpoint, or set the key.

#### Scenario: missing env_url in config surfaces early
- **WHEN** the environment's configuration lacks an `env_url` field and the user runs `spinloop harness` for it
- **THEN** the command fails with an error indicating the cloud deployment needs to be updated

#### Scenario: a fatal fetch leaves the harness config untouched
- **WHEN** the fetch fails with no API key available and the user runs `spinloop harness --node dev-2`
- **THEN** the harness config is not written

### Requirement: When an API key is already available

When an API key is already available — exported, in the `.env` beside the
Spinloop, or set by an `ENV` instruction, which overrides both in the
launched agent's environment — the fetch was only a convenience, so the
command SHALL warn and carry on.

#### Scenario: an available key downgrades the failure to a warning
- **WHEN** the fetch fails but `OPENAI_API_KEY` is already set in the environment, in the `.env` beside the Spinloop, or by an `ENV` instruction
- **THEN** the failure is reported on stderr and the harness is launched with the key that is available

### Requirement: harness fails clearly with nothing to auto-configure from

When `spinloop harness --node <name>` is run with no Spinloop applied, and
the environment's fetched response carries no deploy-config — because
nothing has been deployed to it, or because its `env` Lambda predates this
behaviour and the reply simply omits the fields — the command SHALL fail
before launching, rather than launch an unconfigured or misconfigured
harness.

#### Scenario: nothing deployed to the environment
- **WHEN** the user runs `spinloop harness --node dev-3` with no Spinloop applied, and nothing has been deployed to `dev-3`
- **THEN** the command fails saying nothing is deployed to `dev-3` and how to deploy one, and the harness is not launched

### Requirement: The error SHALL name the environment and

The error SHALL name the environment and say what to do: deploy a model to
it (`spinloop cloud deploy <spinloop> --node <name>`), or, when a redeployed
model is plausible but the reply still lacks the fields, run `spinloop cloud
bootstrap` to update the control plane to a version whose `env` Lambda
reports what is deployed.

#### Scenario: an env Lambda predating this behaviour
- **WHEN** the user runs `spinloop harness --node dev-3` with no Spinloop applied, and `dev-3`'s `env` Lambda reply carries no deploy-config fields
- **THEN** the command fails the same way as when nothing is deployed, naming `spinloop cloud bootstrap` as a way to update the control plane, and the harness is not launched

### Requirement: harness --node injects the endpoint's credentials


When `spinloop harness` is given an `--node/-n <name>` flag, it SHALL
automatically obtain the named environment's endpoint environment variables
and inject them into the child process environment, so the agent
authenticates against a key that only ever existed in Secrets Manager.


#### Scenario: harness injects OPENAI_BASE_URL and OPENAI_API_KEY
- **WHEN** the user runs `spinloop harness --node dev-2` and the endpoint is running
- **THEN** the launched harness process receives `OPENAI_BASE_URL` and `OPENAI_API_KEY` in its environment

#### Scenario: harness calls env Lambda to fetch key
- **WHEN** the user runs `spinloop harness --node dev-2`
- **THEN** the command calls the cloud env Lambda (not Start) for `dev-2` to obtain the `api_key` and `base_url` from the response

### Requirement: An unremarked failure to fetch is not allowed


A failed fetch SHALL be reported before the harness launches.

The failure mode this replaces is silent: a user who forgets to `eval` the
exports gets an agent that cannot connect, so no way this can fail is
allowed to pass unremarked — and when it leaves the agent with no key at
all, it fails before the harness launches.


#### Scenario: harness fails when endpoint is stopped
- **WHEN** the cloud instance is stopped, no API key is set locally, and the user runs `spinloop harness --node dev-2`
- **THEN** the command fails with an error telling the user to run `spinloop cloud start` first

#### Scenario: harness informs user it is fetching cloud env
- **WHEN** the user runs `spinloop harness --node dev-2`
- **THEN** a message is printed to stderr naming the environment, so the user knows a network call is happening

### Requirement: The fetch happens before the Spinloop is applied


The fetch SHALL happen before the Spinloop is applied, and the apply SHALL
resolve the provider's API key variable against the fetched key as well as
the local environment. The config the apply writes is therefore complete,
and the apply SHALL NOT warn that no API key is set when the launch is about
to supply one.


#### Scenario: the apply does not warn about a key the launch supplies
- **WHEN** the user runs `spinloop harness --node dev-2`, no `OPENAI_API_KEY` is set locally, and the endpoint is running
- **THEN** the apply reports that the key is read from the environment when the harness runs, and does not warn that no key was set

### Requirement: A fetched key is used only where nothing local supplies one


The fetched key SHALL be used only where nothing local supplies a value, so
an exported key or one in the adjacent `.env` still wins, and it SHALL
satisfy only the API key variable — no other lookup.


#### Scenario: existing env vars are not overridden
- **WHEN** `OPENAI_BASE_URL` or `OPENAI_API_KEY` is already set in the user's shell environment
- **THEN** the existing value is preserved (the cloud value is only injected when the variable is not already set)

### Requirement: The key reaches the agent through its environment alone


The key SHALL reach the agent through its environment alone, and SHALL NOT
be written into any harness config. Where a harness reads the key under its
own name — lucinate's `LUCINATE_OPENAI_API_KEY` — the fetched key SHALL
satisfy that too.


#### Scenario: lucinate receives the fetched key under its own name
- **WHEN** the user runs `spinloop harness -H lucinate --node dev-2` and the endpoint is running
- **THEN** the launched lucinate process receives the fetched key as `LUCINATE_OPENAI_API_KEY`

### Requirement: With a fleet in force, --node names a fleet node


With no fleet in force the flag SHALL name a registered environment (see the
Cloud Environments specification), and its environment name SHALL key the
applied provider and supply the applied base URL exactly as an apply given
the flag does on its own. Alongside a fleet — a `./fleet.yaml` in force, a
`--fleet` flag, or `SPINLOOP_FLEET` — the same flag is not this capability's
at all: it names a node of that fleet, and this fetch never runs (see the
`fleet-routing` specification).


#### Scenario: harness without --node is unaffected
- **WHEN** the user runs `spinloop harness` with no `--node` flag
- **THEN** the command behaves as before with no cloud Lambda calls

#### Scenario: --node with a fleet is a fleet node, not an environment
- **WHEN** the user runs `spinloop harness --node dev-2` in a directory holding a `fleet.yaml` (or `--fleet` or `SPINLOOP_FLEET` is given)
- **THEN** no cloud endpoint is fetched: `dev-2` is sought among the fleet's nodes, and the launch follows the fleet-routing rules for that pin

### Requirement: harness --node auto-configures from a deployed environment


When `spinloop harness --node <name>` is run with no Spinloop applied — no
leading alias or path, and no `--spinloop`/`-O` — and no fleet is in force,
the command SHALL fetch the named environment's live environment response
(the same fetch that supplies `OPENAI_BASE_URL`/`OPENAI_API_KEY`) and, when
it carries a deploy-config, synthesise a provider selection from it rather
than doing nothing with the flag.


#### Scenario: bare --node configures and launches the harness
- **WHEN** the user runs `spinloop harness --node dev-3` with no Spinloop applied, and a model is deployed to `dev-3`
- **THEN** the harness is configured with `dev-3` as the provider, the deployed served model name as the model, the deployed context size as the window, and is launched with the fetched base URL and API key in its environment

### Requirement: A deploy-config's fields become the provider selection


The deploy-config's runner SHALL become the catalogue provider, by the same
mapping `spinloop cloud deploy` uses in reverse (a runner is a catalogue
provider's engine kind). The deploy-config's served model name SHALL become
the model key. The deploy-config's context size, when present, SHALL set the
context window.


#### Scenario: trailing args are still forwarded
- **WHEN** the user runs `spinloop harness --node dev-3 --prompt "hello"` with no Spinloop applied, and a model is deployed to `dev-3`
- **THEN** the harness is auto-configured from `dev-3` and launched with `--prompt hello` forwarded to it
  The harness SHALL then be configured and launched exactly as it would be for a Spinloop stating the same `PROVIDER`, `ALIAS` and `CONTEXT` with the same `--node <name>` — the same environment labelling, base URL, and injected credentials as the existing `--node` behaviour.

### Requirement: An applied Spinloop wins over the deploy-config


A Spinloop applied alongside `--node` — a leading alias or path, or
`--spinloop`/`-O` — SHALL continue to use its own `PROVIDER`, `ALIAS`,
`MODEL` and `CONTEXT` exactly as today; the deploy-config's fields SHALL NOT
override a value the Spinloop states.


#### Scenario: an applied Spinloop still wins
- **WHEN** the user runs `spinloop harness some-alias --node dev-3` (or `--spinloop=<path> --node dev-3`) and the Spinloop states its own `PROVIDER` and `ALIAS`
- **THEN** the Spinloop's values configure the harness; the environment's deploy-config is not consulted for them
