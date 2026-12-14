# Spec Delta

## MODIFIED Requirements

### Requirement: Completion surface coverage

Completion SHALL cover the full visible command surface, derived from the
registered command tree rather than a separate hand-maintained table:
command names (the hidden `__complete` excluded), each command's flags in
both their long and short forms, its subcommands where it has them, and
context-aware values

#### Scenario: Unalias offers exactly the registered names

- **WHEN** the user completes `spinloop unalias <TAB>`
- **THEN** the registered alias names are offered with no file paths

#### Scenario: New commands cannot be forgotten

- **WHEN** a new subcommand is added to the CLI's command tree
- **THEN** it is part of the completion surface automatically, and the guard
  test walks the command tree itself to verify, so there is no second table
  that could drift from the dispatch

#### Scenario: A nested command offers its subcommands

- **WHEN** the user completes `spinloop cloud <TAB>`
- **THEN** its subcommands are offered, with no file paths

#### Scenario: After a subcommand, the Spinloop slot completes

- **WHEN** the user completes `spinloop cloud deploy <TAB>`
- **THEN** registered alias names and paths are offered

#### Scenario: Providers complete from the catalogue

- **WHEN** the user completes `spinloop harness add -p <TAB>`
- **THEN** the catalogue's provider names are offered
  — provider names from the resolved catalogue (honouring a `--providers` override already on the line), harness names, registered alias names where a Spinloop path is accepted, directories (and only directories) for the launch commands' `--working-dir`/`-w`, the node names of the fleet file in force followed by the resolved plane's nodes where a `--node` value is accepted, and the supported shells for `completion`. Where `spinloop logs` completes a `--node` value and the fleet file in force names a `gateway` section, the reserved name `gateway` SHALL be offered alongside the fleet's node names, since `logs` is the one command that reads the gateway; no other command's `--node` completion SHALL offer it.

#### Scenario: logs --node offers the gateway the fleet declares

- **WHEN** the user completes `spinloop logs --node <TAB>` beside a
  `fleet.yaml` naming `gpu-box` and a `gateway` section
- **THEN** `gpu-box` and `gateway` are offered together, before the resolved
  plane's nodes, with no file paths

#### Scenario: A fleet without a gateway section offers no gateway name

- **WHEN** the user completes `spinloop logs --node <TAB>` beside a
  `fleet.yaml` naming `gpu-box` and no `gateway` section
- **THEN** `gpu-box` is offered and `gateway` is not

#### Scenario: Only logs offers the gateway name

- **WHEN** the user completes `spinloop fleet status --node <TAB>` beside a
  `fleet.yaml` naming `gpu-box` and a `gateway` section
- **THEN** `gpu-box` is offered and `gateway` is not, since only `logs` can
  act on that name
