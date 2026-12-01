## ADDED Requirements

### Requirement: strands is a registered harness

strands SHALL be a registered harness alongside opencode, Pi and lucinate,
selectable by the same runtime precedence (`--harness`/`-H` flag, then
`SPINLOOP_HARNESS`, then the stored preference), and settable as the stored
default. Registering it SHALL NOT change the default harness (`opencode`)
used when nothing selects one, and SHALL NOT change how opencode, Pi or
lucinate behave.

#### Scenario: strands is available

- **WHEN** the user lists or selects harnesses
- **THEN** strands appears among the available harnesses and `-H strands`
  resolves to it

#### Scenario: strands can be the stored default

- **WHEN** the user sets strands as the stored default harness and then runs
  a command with no `-H` flag and no `SPINLOOP_HARNESS`
- **THEN** the strands harness is used and the source is reported as the
  stored preference
