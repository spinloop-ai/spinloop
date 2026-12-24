# Design

## Context

`Supervisor.Stop()` currently returns immediately for every non-running state, including `crashed`. The daemon's explicit instance stop paths use that method, while foreground `serve` also calls it directly. Changing the shared method unconditionally would make a foreground crash look like a successful stop and could hide its exit error.

The daemon also calls `StopAll()` during signal-driven shutdown, which is cleanup rather than an API stop request.

## Goals / Non-Goals

**Goals:**

- Make explicit daemon instance stops visibly acknowledge crashed instances as `stopped`.
- Preserve captured logs, activity history, crash diagnostics, and `Wait` errors.
- Keep foreground and shutdown behavior unchanged.

**Non-Goals:**

- No automatic restart or implicit replacement of a crashed engine.
- No instance deletion, new endpoint, or desktop protocol change.

## Decisions

- Add an internal explicit-stop path on `Supervisor` that holds the existing lifecycle lock. If the state is `crashed`, it changes the state to `stopped` and emits an informational lifecycle record naming the previous state; it does not signal a process. Other states follow the existing stop logic. The ordinary `Stop()` path remains unchanged for foreground use.
- Use the explicit path from `Daemon.StopInstance` and `Daemon.StopAll`. Add a separate shutdown stop-all path that uses ordinary `Stop()`, and call it from the daemon's signal cleanup. This keeps cleanup from rewriting crash state.
- Build stop responses after the state transition so both single-stop and stop-all replies, and subsequent status/list requests, report `stopped`.
- Leave log files, activity/history records, and the stored wait error untouched. A later start remains an explicit API operation.
- Update the HTTP API prose and add supervisor and API regression tests for single stop, stop-all, log retention, and foreground behavior.

## Risks / Trade-offs

- An explicit stop intentionally replaces `crashed` as the current state with `stopped`; the original crash remains in the error log and `Wait` result rather than being erased.
- Stop-all can acknowledge several crashed instances in one request; each instance is handled independently under the existing lifecycle lock.
- Rolling back the daemon binary restores the old no-op behavior, but instances already acknowledged as `stopped` are not migrated back to `crashed`.

## Migration Plan

Deploy the updated daemon binary. Existing crashed instances remain `crashed` until their next explicit stop; no data migration is required. Rollback restores the previous binary without deleting logs or instance state.
