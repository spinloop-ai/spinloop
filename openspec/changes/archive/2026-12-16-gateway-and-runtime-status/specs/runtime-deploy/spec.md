# Spec Delta

## MODIFIED Requirements

### Requirement: The runtime command group

`spinloop runtime` SHALL be a command group that does nothing on its own: a
bare `spinloop runtime`, and any invocation whose first word is not one of
its subcommands, SHALL show the group's help or fail with the
unknown-command error naming them. Its subcommands SHALL be:

- `init` — create factory.yaml and print the getting-started instructions.
- `deploy` — deploy the strands harness into an existing AgentCore project.
- `status` — report the deployed harness's state.

#### Scenario: A bare runtime shows help and deploys nothing

- **WHEN** the user runs `spinloop runtime` with no other words
- **THEN** the group's help is shown and nothing is deployed

### Requirement: runtime init prints the getting-started instructions

The command SHALL then print the instructions for getting started with the
runtime backend: the AgentCore CLI commands to run (install the CLI, create
an empty project scaffold), the fleet gateway the harness carries as its
model endpoint, the deploy that puts the harness in the project, the command
that checks the deployment, and the factory command that runs items on the
deployed harness.

#### Scenario: init prints the getting-started instructions

- **WHEN** the user runs `spinloop runtime init`
- **THEN** the instructions are printed, naming the CLI commands to run, the
  gateway deploy, the harness deploy, `spinloop runtime status`, and the
  dispatch

## ADDED Requirements

### Requirement: runtime status

`spinloop runtime status` SHALL report the deployment of the AgentCore
harness it resolves: the project, the harness name, the deployment target,
the region, and the harness's deployment state and ARN, read live from the
AgentCore CLI. It SHALL resolve the project and the harness name the way
`runtime deploy` does — a flag wins, then `factory.yaml`, then a failure
naming the missing flag and the `factory.yaml` field.

#### Scenario: A deployed harness is reported

- **WHEN** the user runs `spinloop runtime status` against a project whose
  harness is deployed
- **THEN** the output names the project, the harness, the target, the region,
  the state and the harness's ARN

#### Scenario: Nothing names the project

- **WHEN** the user runs `spinloop runtime status` with no `--project` and no
  `factory.yaml` carrying `dispatch-agentcore-project`
- **THEN** the command fails naming `--project` and the `factory.yaml` field

#### Scenario: A harness the project does not carry fails naming the deploy

- **WHEN** the user runs `spinloop runtime status` for a harness the project
  does not carry
- **THEN** the command fails naming `spinloop runtime deploy`

### Requirement: Status prints the harness's model and endpoint

The command SHALL also print the model the harness asks the gateway for and
the gateway endpoint it carries, read from the harness configuration the
deploy wrote into the project. A line whose value the project does not carry
is omitted.

#### Scenario: The model and endpoint the deploy carried

- **WHEN** the user runs `spinloop runtime status` against a project deployed
  by `spinloop runtime deploy`
- **THEN** the output names the model and the gateway endpoint the harness
  carries

#### Scenario: A project spinloop never deployed still reports its state

- **WHEN** the user runs `spinloop runtime status` against a harness whose
  configuration spinloop did not write
- **THEN** the state is still reported and the missing lines are omitted

### Requirement: An unreadable live state still prints what the project carries

Where the AgentCore CLI cannot be run or answers nothing — the CLI is not on
`PATH`, credentials do not resolve, or the project has no deployed stack —
the command SHALL note the reason to stderr and still print the facts the
project carries itself, exiting successfully.

#### Scenario: No AgentCore CLI

- **WHEN** the user runs `spinloop runtime status` with the AgentCore CLI not
  on `PATH`
- **THEN** the reason is noted to stderr and the project's own facts — the
  project, the harness, the model, the endpoint — are still printed

#### Scenario: A registered harness that is not deployed says so

- **WHEN** the user runs `spinloop runtime status` for a harness the project
  carries but has not deployed
- **THEN** the state is reported as not deployed, naming `spinloop runtime
  deploy`, and the command exits successfully

### Requirement: Verbose adds the harness's configuration and the project's resources

With `--verbose`/`-v`, `spinloop runtime status` SHALL also print the
per-invocation limits and the memory setting the deploy resolved, the
credential provider the harness carries as its model endpoint's credential,
and one line per other resource the project deploys with its state. The
credential itself is never printed.

#### Scenario: Verbose adds the configuration and the resources

- **WHEN** the user runs `spinloop runtime status --verbose`
- **THEN** the output also names the memory setting, the iteration, token and
  timeout limits, the credential provider, and every other deployed resource
  with its state

#### Scenario: Plain status omits them

- **WHEN** the user runs `spinloop runtime status` with no `--verbose`
- **THEN** the limits, the credential provider and the other resources are
  not printed
