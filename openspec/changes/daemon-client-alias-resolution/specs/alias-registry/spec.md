# Spec Delta

## ADDED Requirements

### Requirement: Daemon-client alias selection is explicit
The daemon client SHALL resolve a start alias through the existing registry using the explicit `SPINLOOP_CONFIG_DIR`, and SHALL resolve an authentication alias only when the caller names it. It SHALL NOT infer an authentication alias from a daemon's previously reported instances or from a same-named file in the working directory.

#### Scenario: An authentication alias must be named
- **WHEN** `list`, `metrics`, or `stop` is called without `--auth-alias` and without an explicit token source
- **THEN** the command does not select an alias from daemon status and reports that authentication must be selected explicitly

#### Scenario: The registry uses the explicit directory
- **WHEN** `SPINLOOP_CONFIG_DIR` names a registry containing the requested alias and the process has another registry available
- **THEN** the explicit directory's entry is resolved

#### Scenario: Ambient read token does not select an alias
- **WHEN** `list`, `metrics`, or `stop` has ambient `SPINLOOP_API_TOKEN` but no explicit token-source flag
- **THEN** no authentication alias is inferred and the command requires an explicit credential source before any request
