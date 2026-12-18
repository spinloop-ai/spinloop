# Code Command Specification

## Purpose

`spinloop code`: the one-word command that launches the active harness — a
shortcut for `spinloop harness open` — so the most common action, "start my
configured coding agent", is as short as `spinloop up`. It takes the same
arguments, applies a Spinloop the same way, and launches the same harness,
dispatching to `harness open` rather than reimplementing it.

## Requirements

### Requirement: Completion offers the Spinloop slot

`code`'s tab completion SHALL offer the Spinloop slot — registered alias names
plus paths — exactly as `spinloop harness open`'s first positional slot does.
An unreadable config, an unloadable catalogue, or nonsense input SHALL leave it
silent: no candidates, no error, and nothing written to stderr.

#### Scenario: The Spinloop slot completes

- **WHEN** the user completes `spinloop code <TAB>`
- **THEN** registered alias names and paths are offered, as on
  `spinloop harness open <TAB>`

#### Scenario: A broken config stays quiet

- **WHEN** spinloop's config file is unreadable and completion is attempted on
  `spinloop code`
- **THEN** no candidates are offered, the command exits zero, and nothing is
  written to stderr

### Requirement: A shortcut for harness open with node targeting

`spinloop code` SHALL launch the active harness exactly as `spinloop harness
open` does: it SHALL accept the same flags — `-O`/`--spinloop`,
`-n`/`--node`, `--fleet`, `--prefer`, `--no-wake`, `--wake-timeout`,
`-H`/`--harness`, and `--providers` — apply a Spinloop the same way, and
forward every argument it does not consume to the harness untouched.

#### Scenario: the removed --env spelling names its replacement

- **WHEN** the user runs `spinloop code --env dev-2`
- **THEN** the command fails naming `--env` and `--node` as its replacement,
  and the harness is not launched with `--env` among its arguments

#### Scenario: A bare code launches unconfigured

- **WHEN** the user runs `spinloop code` with no arguments
- **THEN** the active harness is launched with no Spinloop applied, exactly as
  `spinloop harness open` would launch it

### Requirement: A leading argument

A leading argument naming a registered alias or a path, the
`-O`/`--spinloop` flag, and the `--node` target all drive the same Spinloop
application as on `harness open`. `spinloop code <args>` SHALL therefore
produce the same harness config, launch the same process, and print the same
output and errors as `spinloop harness open <args>`. `code` SHALL NOT change
what `harness open` does; it is a new spelling of it, not a replacement.

#### Scenario: A leading alias configures then launches

- **WHEN** the user runs `spinloop code qwen3.6-27b -- --agent-flag` and
  `qwen3.6-27b` is a registered alias
- **THEN** the aliased Spinloop is applied first and the harness is launched,
  forwarding `--agent-flag`, as `spinloop harness open qwen3.6-27b -- --agent-flag`
  would do

#### Scenario: A valueless -O wears the directory's Spinloop

- **WHEN** the user runs `spinloop code -O` in a directory holding a `Spinloop`
- **THEN** `./Spinloop` is applied and the harness launches, as
  `spinloop harness open -O` would do

### Requirement: A word on the command

A word on the command line that is neither a consumed Spinloop name nor a
known flag forwards to the harness as ever — except the removed
`--env`/`-e`, which the command SHALL reject naming `--node` as its
replacement, since forwarding the launch's own former flag would hand the
harness a word it never owned.

#### Scenario: --node configures from a deployed environment

- **WHEN** the user runs `spinloop code --node dev-2` with no Spinloop
- **THEN** the harness is configured from what is deployed to `dev-2` and
  launched, as `spinloop harness open --node dev-2` would do

#### Scenario: Trailing arguments are forwarded untouched

- **WHEN** the user runs `spinloop code -- --agent-flag`
- **THEN** the harness is launched and `--agent-flag` is forwarded to it, as
  `spinloop harness open -- --agent-flag` would do

### Requirement: opencode is launched with a private server

When the launched harness is opencode at major version 2 or later, the launch
SHALL put `--standalone` ahead of the forwarded arguments. opencode then runs
its server in the launched process, so the `{env:VAR}` key references in its
config resolve in the environment the launch builds, rather than in the
environment of opencode's shared background service.

#### Scenario: A key from the .env reaches opencode

- **WHEN** a Spinloop whose provider key is set only in the `.env` beside it is
  launched with opencode 2
- **THEN** opencode is run with `--standalone` followed by the forwarded
  arguments, its environment carries the key, and the config references the
  key variable without holding its value

#### Scenario: A forwarded server choice is kept

- **WHEN** the forwarded arguments already include `--standalone` or `--server`
- **THEN** opencode is run with the forwarded arguments unchanged

#### Scenario: An opencode without a background service is unchanged

- **WHEN** the opencode on the path reports a major version below 2, or its
  version cannot be read
- **THEN** opencode is run with the forwarded arguments unchanged

#### Scenario: Other harnesses are unchanged

- **WHEN** the launched harness is Pi, lucinate or strands
- **THEN** it is run with the forwarded arguments unchanged
