## ADDED Requirements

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
