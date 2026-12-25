# Proposal

## Why

An explicit stop of an engine that has already crashed currently succeeds without changing its reported state. Desktop and other API clients therefore see a stop control that appears to do nothing, while the crashed instance remains stale in the instance list. The engine's captured log must remain available for diagnosis.

## What Changes

- An explicit instance stop or stop-all acknowledges a crashed supervisor as `stopped`, without signalling a process or discarding its logs and activity history.
- Running, idle, and already-stopped behavior remains unchanged. Crash reporting and the error returned by `Wait` are preserved.
- The daemon API documentation and regression tests cover single-instance and stop-all requests, including a later explicit start.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `daemon-api`: an explicit stop of a crashed instance changes its reported state to `stopped`; non-running stops remain idempotent.

## Impact

The daemon supervisor and instance stop paths, daemon API tests, and HTTP API documentation are affected. The desktop app needs no protocol change: its next refresh will observe `stopped` instead of `crashed`.
