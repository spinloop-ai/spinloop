# Spec Delta

## MODIFIED Requirements

### Requirement: Custom runtime configuration resolution

Deployment SHALL resolve the custom runtime project, runtime name, model and
gateway endpoint, `prompt`, workspace and invocation limits from `--prompt`
and `factory.yaml`’s `prompt`, with an explicit flag winning field by field.
Missing required configuration SHALL fail before resources are changed. The
old `instructions` field and `--instructions` flag SHALL NOT be accepted as
aliases for `prompt`.

#### Scenario: Configuration is resolved field by field
- **WHEN** flags and factory.yaml both provide custom runtime settings
- **THEN** each explicit flag wins and the remaining values come from the file

#### Scenario: The old flag is refused
- **WHEN** the operator supplies `runtime deploy --instructions` instead of `--prompt`
- **THEN** the command fails naming the old flag and creates no resources

#### Scenario: Missing configuration fails before deployment
- **WHEN** the custom runtime project or required model configuration is missing
- **THEN** the command names the missing setting and creates no resources

## ADDED Requirements

### Requirement: The generated runtime executes shell workflow steps

The generated custom runtime SHALL execute a workflow step carrying `run` with
`/bin/sh -c` in its staged workspace after obtaining the durable execution
claim. It SHALL stream the command's output to the attempt log, sync the
workspace only after a clean exit, and report completion through the factory
API; agent steps continue to use the runtime's prompt and agent loop.

#### Scenario: A shell step runs after the execution claim
- **WHEN** the runtime receives a workflow step with multiline `run`
- **THEN** it obtains the claim, executes every command in order in the staged workspace, and reports the resulting log and workspace evidence

#### Scenario: A failed shell step does not commit the workspace
- **WHEN** a command in a runtime shell step exits non-zero
- **THEN** the runtime reports failure and does not promote the partial workspace

### Requirement: AgentCore shell execution is isolated

Shell execution SHALL use root UID isolation or a Linux user/PID/mount
namespace with `unshare` and `setpriv`. Before operator input runs, the
non-root wrapper SHALL drop and lock all namespace capabilities and verify
that no capability sets or new-privilege elevation remain. A runtime without a
working isolation and capability-drop probe SHALL refuse the step with
redeploy/isolation guidance.

#### Scenario: An unisolated runtime refuses a shell step
- **WHEN** the runtime is neither root nor able to create a Linux user/PID/mount namespace with `unshare` and drop its capabilities with `setpriv`
- **THEN** it refuses the step instead of exposing same-UID supervisor credentials through `/proc` or allowing mount protection to be reversed

### Requirement: AgentCore shell staging is not replaceable

For root execution, the private staging parent SHALL remain root-owned and
traverse-only, and the snapshot archive SHALL NOT be writable by the shell. A
symlink or non-directory workspace root SHALL be refused before workspace sync.

#### Scenario: The shell cannot replace the staging root
- **WHEN** a root shell step attempts to rename the workspace root or replace the snapshot archive
- **THEN** the runtime refuses the operation instead of allowing root-side archive tampering
