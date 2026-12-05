# Proposal

## Why

Every `spinloop work` subcommand demands `--url` on every invocation, so an
operator working against the same orchestrator — or a script wrapping the
commands — must repeat the API's address each time. The API's token already
has an environment counterpart (`SPINLOOP_API_TOKEN`); its address should
have one too, the way the tool's other addresses do (`SPINLOOP_BASE_URL`
for a provider's API, `SPINLOOP_FLEET_PATH` for the fleet file).

## What Changes

- Every `spinloop work` subcommand (`add`, `list`/`ls`, `abort`, `retry`,
  `remove`, `logs`, `board`, `priority`) resolves the work list API's base
  address from `--url`, falling back to the `SPINLOOP_API_URL` environment
  variable when the flag is not given.
- Where both are given, `--url` wins — the flag over the environment, the
  precedence the tool's other flag/env pairs use.
- Where neither is given, the command fails before it calls the API, naming
  both `--url` and `SPINLOOP_API_URL`.
- Help text and the docs pick up the environment variable.

No breaking change: `--url` keeps working exactly as it does, and the
commands' answers are untouched.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `work-commands`: the requirement that every subcommand takes a `--url`
  flag, and its scenarios for naming the API's address and naming no address,
  change to carry the `SPINLOOP_API_URL` fallback — the address is named by
  `--url` else `SPINLOOP_API_URL`, and the no-address failure names both.

## Impact

- `cmd/spinloop/work.go` — `workTarget` gains the environment fallback; the
  `work` group's long help and the `--url` flag's help name the variable.
- `cmd/spinloop/work_board.go` — the board's long help, which words the
  `--url` naming, picks up the variable.
- Tests in `cmd/spinloop` (`work_test.go`, `work_logs_test.go`,
  `work_board_test.go`) cover the fallback and the failure wording; the
  existing no-address tests keep passing because the failure still names
  `--url`.
- `docs/commands/work.md` (and `docs/commands/orchestrator.md` where it
  words the commands' address) document the variable.
- No change to the work list API itself, the orchestrator, or any other
  command.